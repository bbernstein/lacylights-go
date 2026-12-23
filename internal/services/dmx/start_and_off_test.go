package dmx

import (
	"errors"
	"net"
	"testing"
	"time"
)

// These tests cover starting output when the first connection fails (go#156)
// and turning output off so the lights really go dark (go#166). They only ever
// send to the loopback address 127.0.0.1.

const (
	badTestAddr = "999.999.999.999" // never resolves, so connecting always fails
	// artNetDataOffset is where the channel values start in an ArtDmx packet.
	artNetDataOffset = 18
)

// waitUntil polls cond until it is true, or fails the test after 3 seconds.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting: %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// readChannelOne reads packets until nothing arrives for the wait time and
// returns the channel 1 value of every packet for the first universe.
func readChannelOne(t *testing.T, conn *net.UDPConn, wait time.Duration) []byte {
	t.Helper()
	buf := make([]byte, 2048)
	var values []byte
	for {
		if err := conn.SetReadDeadline(time.Now().Add(wait)); err != nil {
			t.Fatalf("SetReadDeadline: %v", err)
		}
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			return values
		}
		if n > artNetDataOffset && buf[14] == 0 { // byte 14 is the 0-based universe
			values = append(values, buf[artNetDataOffset])
		}
	}
}

func hasConn(s *Service) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.conn != nil
}

func isRetrying(s *Service) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.retryInProgress
}

// startedService returns a running service sending to the loopback port. The
// idle rate is 1 Hz and the loop starts idle, so for the first second only an
// explicit send (or a change) puts a packet on the wire.
func startedService(t *testing.T, addr string, port int) (*Service, error) {
	t.Helper()
	s := NewService(Config{
		Enabled:          true,
		BroadcastAddr:    addr,
		Port:             port,
		RefreshRateHz:    100,
		IdleRateHz:       1,
		HighRateDuration: time.Second,
		RetryInterval:    10 * time.Millisecond,
		MaxRetries:       100000,
	})
	err := s.Initialize()
	t.Cleanup(s.Stop)
	return s, err
}

func TestInitialize_FirstConnectionFails_RetriesThenSends(t *testing.T) {
	listener, port := listenLoopback(t)

	s, err := startedService(t, badTestAddr, port)
	if err == nil {
		t.Fatal("Initialize() returned no error, want the connection error so it can be logged")
	}
	if !isRetrying(s) {
		t.Fatal("expected a retry loop after the first connection failed")
	}

	// The network comes up: the retry loop's next attempt works.
	s.mu.Lock()
	s.pendingBroadcastAddr = "127.0.0.1"
	s.mu.Unlock()
	waitUntil(t, "retry loop connects", func() bool { return hasConn(s) })

	s.SetChannelValue(1, 1, 200)
	values := readChannelOne(t, listener, 300*time.Millisecond)
	if len(values) == 0 || values[len(values)-1] != 200 {
		t.Errorf("channel 1 values received = %v, want the last to be 200", values)
	}
}

func TestInitialize_FirstConnectionFails_SavingAnAddressSends(t *testing.T) {
	listener, port := listenLoopback(t)

	s, err := startedService(t, badTestAddr, port)
	if err == nil {
		t.Fatal("Initialize() returned no error, want the connection error")
	}
	if err := s.ReloadBroadcastAddress("127.0.0.1"); err != nil {
		t.Fatalf("ReloadBroadcastAddress() error: %v", err)
	}

	s.SetChannelValue(1, 1, 200)
	values := readChannelOne(t, listener, 300*time.Millisecond)
	if len(values) == 0 || values[len(values)-1] != 200 {
		t.Errorf("channel 1 values received = %v, want the last to be 200", values)
	}
}

// Turning output off must also stop a retry loop. Otherwise the loop turns
// output back on when the network comes up.
func TestTurningOff_StopsTheRetryLoop(t *testing.T) {
	offs := map[string]func(*Service){
		"DisableArtNet":            func(s *Service) { s.DisableArtNet() },
		"BlackoutAndDisableArtNet": func(s *Service) { s.BlackoutAndDisableArtNet(0) },
		"with a fade":              func(s *Service) { s.BlackoutAndDisableArtNet(time.Hour) },
	}
	for name, off := range offs {
		t.Run(name, func(t *testing.T) {
			_, port := listenLoopback(t)
			s, _ := startedService(t, badTestAddr, port)

			off(s)

			if isRetrying(s) {
				t.Error("expected the retry loop to be stopped")
			}
			s.mu.Lock()
			if s.pendingBroadcastAddr != "" {
				t.Errorf("pendingBroadcastAddr = %q, want it cleared", s.pendingBroadcastAddr)
			}
			s.pendingBroadcastAddr = "127.0.0.1" // an attempt would now work
			s.mu.Unlock()
			time.Sleep(60 * time.Millisecond) // several retry intervals
			if s.IsEnabled() || hasConn(s) {
				t.Error("output came back on by itself after it was turned off")
			}
		})
	}
}

func TestBlackoutAndDisable_SendsAZeroFrameForEveryUniverseBeforeClosing(t *testing.T) {
	listener, port := listenLoopback(t)
	s, err := startedService(t, "127.0.0.1", port)
	if err != nil {
		t.Fatalf("Initialize() error: %v", err)
	}
	// Hold the values in the service (as a running effect would): the last
	// frame must be dark whatever the buffer and the overrides say.
	s.mu.Lock()
	s.universes[1][0] = 200
	s.channelOverrides["2:1"] = 200
	universeCount := len(s.universes)
	s.mu.Unlock()

	s.BlackoutAndDisableArtNet(0)

	if s.IsEnabled() || hasConn(s) {
		t.Error("expected output to be off and the socket closed at once")
	}

	seen := map[byte]bool{}
	buf := make([]byte, 2048)
	for {
		_ = listener.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		n, _, err := listener.ReadFromUDP(buf)
		if err != nil {
			break
		}
		seen[buf[14]] = true
		for i, v := range buf[artNetDataOffset:n] {
			if v != 0 {
				t.Fatalf("universe %d channel %d = %d, want an all-zero frame", buf[14]+1, i+1, v)
			}
		}
	}
	if len(seen) != universeCount {
		t.Errorf("got zero frames for %d universes, want %d", len(seen), universeCount)
	}
}

func TestBlackoutAndDisable_KeepsSendingUntilTheFadeEnds(t *testing.T) {
	listener, port := listenLoopback(t)
	s, err := startedService(t, "127.0.0.1", port)
	if err != nil {
		t.Fatalf("Initialize() error: %v", err)
	}
	s.SetChannelValue(1, 1, 200)

	s.BlackoutAndDisableArtNet(300 * time.Millisecond)

	if s.IsEnabled() {
		t.Error("IsEnabled() = true during the fade, want false: the operator turned output off")
	}
	if !hasConn(s) {
		t.Fatal("socket closed before the fade ended")
	}
	// Whatever changes during the fade is still sent: a frame of the fade, or a
	// look someone activates. Output goes dark when the fade ends either way.
	s.SetChannelValue(1, 1, 90)

	waitUntil(t, "socket closes after the fade", func() bool { return !hasConn(s) })

	values := readChannelOne(t, listener, 200*time.Millisecond)
	saw90 := false
	for _, v := range values {
		saw90 = saw90 || v == 90
	}
	if !saw90 {
		t.Errorf("channel 1 values = %v, want the fade frame (90) to be sent", values)
	}
	if len(values) == 0 || values[len(values)-1] != 0 {
		t.Errorf("channel 1 values = %v, want the last frame to be 0", values)
	}
}

func TestBlackoutAndDisable_TurningOnDuringTheFadeKeepsOutputOn(t *testing.T) {
	_, port := listenLoopback(t)
	s, err := startedService(t, "127.0.0.1", port)
	if err != nil {
		t.Fatalf("Initialize() error: %v", err)
	}

	s.BlackoutAndDisableArtNet(50 * time.Millisecond)
	if err := s.ReloadBroadcastAddress("127.0.0.1"); err != nil {
		t.Fatalf("ReloadBroadcastAddress() error: %v", err)
	}
	time.Sleep(150 * time.Millisecond)

	if !s.IsEnabled() || !hasConn(s) {
		t.Error("the earlier turn-off closed output that was turned back on")
	}
}

// A timer that has already fired but is waiting for the lock must not close
// output for a newer request.
func TestFinishDisable_IgnoresAnOldRequest(t *testing.T) {
	_, port := listenLoopback(t)
	s, err := startedService(t, "127.0.0.1", port)
	if err != nil {
		t.Fatalf("Initialize() error: %v", err)
	}

	s.BlackoutAndDisableArtNet(time.Hour)
	s.mu.RLock()
	old := s.disableRequest
	s.mu.RUnlock()

	s.BlackoutAndDisableArtNet(time.Hour) // a second fade replaces the first
	s.finishDisable(old)
	if !hasConn(s) {
		t.Error("an old turn-off request closed the socket during a newer fade")
	}

	if err := s.ReloadBroadcastAddress("127.0.0.1"); err != nil {
		t.Fatalf("ReloadBroadcastAddress() error: %v", err)
	}
	s.finishDisable(old + 1)
	if !s.IsEnabled() || !hasConn(s) {
		t.Error("an old turn-off request closed output that was turned back on")
	}
}

func TestStop_DuringTheFadeSendsTheFinalBlackout(t *testing.T) {
	listener, port := listenLoopback(t)
	s, err := startedService(t, "127.0.0.1", port)
	if err != nil {
		t.Fatalf("Initialize() error: %v", err)
	}
	s.SetChannelValue(1, 1, 200)
	s.BlackoutAndDisableArtNet(time.Hour)

	s.Stop()

	if hasConn(s) {
		t.Error("expected Stop() to close the socket")
	}
	values := readChannelOne(t, listener, 200*time.Millisecond)
	if len(values) == 0 || values[len(values)-1] != 0 {
		t.Errorf("channel 1 values = %v, want the last frame to be 0", values)
	}
}

// Connecting to a new address cancels the turn-off. If that fails during the
// fade, the lights must not be left part way down.
func TestReload_FailsDuringTheFade_LeavesTheLightsDark(t *testing.T) {
	listener, port := listenLoopback(t)
	s, err := startedService(t, "127.0.0.1", port)
	if err != nil {
		t.Fatalf("Initialize() error: %v", err)
	}
	s.SetChannelValue(1, 1, 200)
	s.BlackoutAndDisableArtNet(time.Hour)

	if err := s.ReloadBroadcastAddress(badTestAddr); err == nil {
		t.Fatal("ReloadBroadcastAddress() returned no error, want the connection error")
	}

	if s.IsEnabled() || hasConn(s) {
		t.Error("expected output to be off and the old socket closed")
	}
	if !isRetrying(s) {
		t.Error("expected a retry loop for the new address")
	}
	values := readChannelOne(t, listener, 200*time.Millisecond)
	if len(values) == 0 || values[len(values)-1] != 0 {
		t.Errorf("channel 1 values = %v, want the last frame to be 0", values)
	}
}

// Every reload replaces the socket, so the old one must be closed or it leaks.
func TestReload_ClosesTheOldSocket(t *testing.T) {
	for name, addr := range map[string]string{"connects": "127.0.0.1", "fails": badTestAddr} {
		t.Run(name, func(t *testing.T) {
			_, port := listenLoopback(t)
			s, err := startedService(t, "127.0.0.1", port)
			if err != nil {
				t.Fatalf("Initialize() error: %v", err)
			}
			s.mu.RLock()
			old := s.conn
			s.mu.RUnlock()

			_ = s.ReloadBroadcastAddress(addr)

			if err := old.Close(); !errors.Is(err, net.ErrClosed) {
				t.Errorf("closing the old socket again: err = %v, want net.ErrClosed", err)
			}
		})
	}
}
