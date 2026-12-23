package main

import (
	"bytes"
	"context"
	"log"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bbernstein/lacylights-go/internal/config"
	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/bbernstein/lacylights-go/internal/database/repositories"
	"github.com/bbernstein/lacylights-go/internal/services/dmx"
)

// These tests cover how start-up applies the saved Art-Net settings. They only
// ever send to the loopback address (127.0.0.1, or localhost), where a local
// UDP listener on a free port counts packets.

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

// lockedBuffer is a bytes.Buffer that is safe to use from several goroutines.
// The DMX send loop can log from its own goroutine while a test reads the log,
// so the tests can keep logging into it until they end.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureArtNetLog sends the standard logger to a buffer until the test ends.
func captureArtNetLog(t *testing.T) *lockedBuffer {
	t.Helper()
	buf := &lockedBuffer{}
	prev := log.Writer()
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return buf
}

// newSettingRepo returns a setting repository backed by an empty in-memory
// database, with the given settings saved.
func newSettingRepo(t *testing.T, saved map[string]string) *repositories.SettingRepository {
	t.Helper()
	db := setupInMemoryDB(t)
	if err := db.AutoMigrate(&models.Setting{}); err != nil {
		t.Fatalf("migrate settings: %v", err)
	}
	repo := repositories.NewSettingRepository(db)
	for key, value := range saved {
		if _, err := repo.Upsert(context.Background(), key, value); err != nil {
			t.Fatalf("save setting %s: %v", key, err)
		}
	}
	return repo
}

func TestNewDMXConfig_ArtNetEnabledMapsToHardOff(t *testing.T) {
	off := newDMXConfig(&config.Config{ArtNetEnabled: false, ArtNetPort: 7000})
	if off.Enabled {
		t.Error("Enabled = true, want false when ARTNET_ENABLED=false")
	}
	if !off.HardOff {
		t.Error("HardOff = false, want true when ARTNET_ENABLED=false")
	}
	if off.Port != 7000 {
		t.Errorf("Port = %d, want 7000", off.Port)
	}

	on := newDMXConfig(&config.Config{ArtNetEnabled: true, ArtNetBroadcast: "127.0.0.1"})
	if !on.Enabled {
		t.Error("Enabled = false, want true when ARTNET_ENABLED is on")
	}
	if on.HardOff {
		t.Error("HardOff = true, want false when ARTNET_ENABLED is on")
	}
	if on.BroadcastAddr != "127.0.0.1" {
		t.Errorf("BroadcastAddr = %q, want %q", on.BroadcastAddr, "127.0.0.1")
	}
}

// checkEnvDisabledStartup runs start-up with ARTNET_ENABLED=false and the given
// saved settings, then checks that nothing is ever sent.
func checkEnvDisabledStartup(t *testing.T, saved map[string]string) {
	t.Helper()
	listener, port := listenLoopback(t)
	repo := newSettingRepo(t, saved)
	logBuf := captureArtNetLog(t)

	// Build the service the same way main does.
	svc := dmx.NewService(newDMXConfig(&config.Config{ArtNetEnabled: false, ArtNetPort: port}))
	if err := svc.Initialize(); err != nil {
		t.Fatalf("Initialize() error: %v", err)
	}
	defer svc.Stop()

	applySavedArtNetSettings(context.Background(), false, repo, svc)

	logged := logBuf.String()

	if svc.IsEnabled() {
		t.Error("IsEnabled() = true, want false when ARTNET_ENABLED=false")
	}
	if got := svc.GetBroadcastAddress(); got != "" {
		t.Errorf("GetBroadcastAddress() = %q, want \"\" (saved address must not be loaded)", got)
	}
	if n := strings.Count(logged, "ARTNET_ENABLED=false"); n != 1 {
		t.Errorf("log mentions ARTNET_ENABLED=false %d times, want 1; log:\n%s", n, logged)
	}

	// A later Settings change only stores the address.
	if err := svc.ReloadBroadcastAddress("127.0.0.1"); err != nil {
		t.Errorf("ReloadBroadcastAddress() error = %v, want nil", err)
	}
	if svc.IsEnabled() {
		t.Error("IsEnabled() = true after ReloadBroadcastAddress, want false")
	}

	svc.SetChannelValue(1, 1, 200)
	svc.TriggerChangeDetection()
	svc.ForceImmediateTransmission()
	svc.Stop()

	if n := countUDPPackets(listener, 300*time.Millisecond); n != 0 {
		t.Errorf("received %d Art-Net packets, want 0", n)
	}
}

func TestApplySavedArtNetSettings_EnvDisabledIgnoresSavedAddress(t *testing.T) {
	checkEnvDisabledStartup(t, map[string]string{
		"artnet_broadcast_address": "127.0.0.1",
	})
}

func TestApplySavedArtNetSettings_EnvDisabledWithSavedEnabledTrue(t *testing.T) {
	checkEnvDisabledStartup(t, map[string]string{
		"artnet_broadcast_address": "127.0.0.1",
		"artnet_enabled":           "true",
	})
}

func TestApplySavedArtNetSettings_EnvEnabledLoadsSavedAddress(t *testing.T) {
	_, port := listenLoopback(t)
	repo := newSettingRepo(t, map[string]string{
		"artnet_broadcast_address": "localhost",
	})

	svc := dmx.NewService(dmx.Config{Enabled: true, BroadcastAddr: "127.0.0.1", Port: port})
	if err := svc.Initialize(); err != nil {
		t.Fatalf("Initialize() error: %v", err)
	}
	defer svc.Stop()

	applySavedArtNetSettings(context.Background(), true, repo, svc)

	if !svc.IsEnabled() {
		t.Error("IsEnabled() = false, want true when ARTNET_ENABLED is on")
	}
	if got := svc.GetBroadcastAddress(); got != "localhost" {
		t.Errorf("GetBroadcastAddress() = %q, want %q (saved address must load)", got, "localhost")
	}
}

func TestApplySavedArtNetSettings_EnvEnabledSavedDisabledStaysOff(t *testing.T) {
	_, port := listenLoopback(t)
	repo := newSettingRepo(t, map[string]string{
		"artnet_enabled":           "false",
		"artnet_broadcast_address": "127.0.0.1",
	})

	svc := dmx.NewService(dmx.Config{Enabled: true, BroadcastAddr: "127.0.0.1", Port: port})
	if err := svc.Initialize(); err != nil {
		t.Fatalf("Initialize() error: %v", err)
	}
	defer svc.Stop()

	applySavedArtNetSettings(context.Background(), true, repo, svc)

	if svc.IsEnabled() {
		t.Error("IsEnabled() = true, want false when the saved setting turned output off")
	}
	if got := svc.GetBroadcastAddress(); got != "127.0.0.1" {
		t.Errorf("GetBroadcastAddress() = %q, want %q", got, "127.0.0.1")
	}
}

// Output saved as off must stay off even when the first connection fails at
// start-up, which starts a retry loop (go#156).
func TestApplySavedArtNetSettings_SavedDisabledStopsStartupRetry(t *testing.T) {
	_, port := listenLoopback(t)
	s := dmx.NewService(dmx.Config{
		Enabled:       true,
		BroadcastAddr: "999.999.999.999",
		Port:          port,
		RetryInterval: 20 * time.Millisecond,
		MaxRetries:    100000,
	})
	t.Cleanup(s.Stop)
	logs := captureArtNetLog(t)
	if err := s.Initialize(); err == nil {
		t.Fatal("Initialize() returned no error, want the connection error")
	}

	applySavedArtNetSettings(context.Background(), true, newSettingRepo(t, map[string]string{"artnet_enabled": "false"}), s)

	if s.IsEnabled() {
		t.Error("expected output to stay off")
	}
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(logs.String(), "retry loop stopped") {
		if time.Now().After(deadline) {
			t.Fatal("the start-up retry loop kept running after output was turned off")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
