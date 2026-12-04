package dmx

import (
	"io"
	"log"
	"net"
	"sync"
	"testing"
	"time"
)

// These tests cover hard-off mode (ARTNET_ENABLED=false). They only ever send
// to the loopback address 127.0.0.1, where a local UDP listener counts packets.

// listenLoopback opens a UDP listener on a free loopback port and returns it
// with its port. The listener is closed when the test ends.
func listenLoopback(t *testing.T) (*net.UDPConn, int) {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatalf("listen on loopback: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn, conn.LocalAddr().(*net.UDPAddr).Port
}

// countUDPPackets reads from conn until nothing arrives for the wait time and
// returns how many packets it read.
func countUDPPackets(conn *net.UDPConn, wait time.Duration) int {
	buf := make([]byte, 2048)
	count := 0
	for {
		if err := conn.SetReadDeadline(time.Now().Add(wait)); err != nil {
			return count
		}
		if _, _, err := conn.ReadFromUDP(buf); err != nil {
			return count
		}
		count++
	}
}

func TestHardOff_NewServiceStartsOff(t *testing.T) {
	s := NewService(Config{Enabled: true, HardOff: true})
	if s.IsEnabled() {
		t.Error("expected IsEnabled() to be false when HardOff is set, even with Enabled: true")
	}
	if !s.IsHardOff() {
		t.Error("expected IsHardOff() to be true when HardOff is set")
	}

	normal := NewService(Config{Enabled: true})
	if normal.IsHardOff() {
		t.Error("expected IsHardOff() to be false when HardOff is not set")
	}
}

func TestHardOff_ReloadStoresAddressButSendsNothing(t *testing.T) {
	listener, port := listenLoopback(t)

	s := NewService(Config{
		Enabled:          false,
		HardOff:          true,
		Port:             port,
		RefreshRateHz:    100,
		IdleRateHz:       1,
		HighRateDuration: time.Second,
	})
	if err := s.Initialize(); err != nil {
		t.Fatalf("Initialize() error: %v", err)
	}

	if err := s.ReloadBroadcastAddress("127.0.0.1"); err != nil {
		t.Fatalf("ReloadBroadcastAddress() error = %v, want nil", err)
	}
	if s.IsEnabled() {
		t.Error("expected IsEnabled() to stay false after reload in hard-off mode")
	}
	if got := s.GetBroadcastAddress(); got != "127.0.0.1" {
		t.Errorf("GetBroadcastAddress() = %q, want %q", got, "127.0.0.1")
	}

	s.mu.RLock()
	connOpen := s.conn != nil
	retrying := s.retryInProgress
	s.mu.RUnlock()
	if connOpen {
		t.Error("expected no UDP socket to be opened in hard-off mode")
	}
	if retrying {
		t.Error("expected no retry loop to be started in hard-off mode")
	}

	s.SetChannelValue(1, 1, 200)
	s.TriggerChangeDetection()
	s.ForceImmediateTransmission()
	s.Stop()

	if n := countUDPPackets(listener, 300*time.Millisecond); n != 0 {
		t.Errorf("listener received %d packets, want 0 in hard-off mode", n)
	}
}

func TestHardOff_ReloadBadAddressStartsNoRetry(t *testing.T) {
	s := NewService(Config{HardOff: true})
	if err := s.Initialize(); err != nil {
		t.Fatalf("Initialize() error: %v", err)
	}

	if err := s.ReloadBroadcastAddress("999.999.999.999"); err != nil {
		t.Errorf("ReloadBroadcastAddress() error = %v, want nil in hard-off mode", err)
	}

	s.mu.RLock()
	retrying := s.retryInProgress
	s.mu.RUnlock()
	if retrying {
		t.Error("expected no retry loop to be started in hard-off mode")
	}
	if got := s.GetBroadcastAddress(); got != "999.999.999.999" {
		t.Errorf("GetBroadcastAddress() = %q, want %q", got, "999.999.999.999")
	}

	s.Stop()
}

func TestHardOff_RetryLoopCannotTurnOutputOn(t *testing.T) {
	listener, port := listenLoopback(t)

	s := NewService(Config{
		HardOff:       true,
		Port:          port,
		RetryInterval: 10 * time.Millisecond,
		MaxRetries:    5,
	})
	if err := s.Initialize(); err != nil {
		t.Fatalf("Initialize() error: %v", err)
	}

	// Set up the retry state by hand, as if a reload had failed earlier.
	s.mu.Lock()
	s.pendingBroadcastAddr = "127.0.0.1"
	s.retryStopChan = make(chan struct{})
	s.retryInProgress = true
	s.mu.Unlock()

	done := make(chan struct{})
	go func() {
		s.retryLoop()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("retry loop did not return in hard-off mode")
	}

	if s.IsEnabled() {
		t.Error("expected the retry loop to leave output off in hard-off mode")
	}

	s.mu.RLock()
	connOpen := s.conn != nil
	retrying := s.retryInProgress
	pending := s.pendingBroadcastAddr
	s.mu.RUnlock()
	if connOpen {
		t.Error("expected the retry loop not to open a UDP socket in hard-off mode")
	}
	if retrying {
		t.Error("expected retryInProgress to be false after the retry loop returned")
	}
	if pending != "" {
		t.Errorf("pendingBroadcastAddr = %q, want empty", pending)
	}

	s.SetChannelValue(1, 1, 200)
	s.Stop()

	if n := countUDPPackets(listener, 300*time.Millisecond); n != 0 {
		t.Errorf("listener received %d packets, want 0 in hard-off mode", n)
	}
}

func TestConfigFromEnv_ArtNetDisabledIsHardOff(t *testing.T) {
	t.Setenv("ARTNET_ENABLED", "false")
	cfg := ConfigFromEnv()
	if cfg.Enabled {
		t.Error("expected Enabled to be false when ARTNET_ENABLED=false")
	}
	if !cfg.HardOff {
		t.Error("expected HardOff to be true when ARTNET_ENABLED=false")
	}

	t.Setenv("ARTNET_ENABLED", "true")
	if ConfigFromEnv().HardOff {
		t.Error("expected HardOff to be false when ARTNET_ENABLED=true")
	}
}

func TestErrArtNetHardOff_Text(t *testing.T) {
	want := "Art-Net output is turned off by the server setting ARTNET_ENABLED=false"
	if ErrArtNetHardOff == nil || ErrArtNetHardOff.Error() != want {
		t.Errorf("ErrArtNetHardOff = %v, want %q", ErrArtNetHardOff, want)
	}
}

// TestHardOff_GettersAreSafeDuringChanges reads the address and the on/off
// state while another goroutine changes them. In hard-off mode a reload only
// stores the address, so nothing is sent. Run with -race: each getter must take
// the lock, or the race detector fails this test. Each case reads only one
// getter, so the other getter's lock cannot hide a missing lock.
func TestHardOff_GettersAreSafeDuringChanges(t *testing.T) {
	prev := log.Writer()
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(prev) })

	tests := []struct {
		name   string
		change func(s *Service)
		read   func(s *Service)
	}{
		{
			name:   "GetBroadcastAddress during ReloadBroadcastAddress",
			change: func(s *Service) { _ = s.ReloadBroadcastAddress("127.0.0.1") },
			read:   func(s *Service) { _ = s.GetBroadcastAddress() },
		},
		{
			name:   "IsEnabled during DisableArtNet",
			change: func(s *Service) { s.DisableArtNet() },
			read:   func(s *Service) { _ = s.IsEnabled() },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := NewService(Config{HardOff: true, Port: 1})
			t.Cleanup(s.Stop)

			const rounds = 500
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < rounds; i++ {
					tt.change(s)
				}
			}()
			for i := 0; i < rounds; i++ {
				tt.read(s)
			}
			wg.Wait()

			if s.IsEnabled() {
				t.Error("expected Art-Net output to stay off in hard-off mode")
			}
		})
	}
}
