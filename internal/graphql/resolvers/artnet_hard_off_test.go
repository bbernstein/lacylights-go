package resolvers

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/bbernstein/lacylights-go/internal/services/dmx"
)

// These tests cover the GraphQL mutations while the server runs with
// ARTNET_ENABLED=false (the DMX service is in hard-off mode). They only ever
// use the loopback address 127.0.0.1, where a local UDP listener counts packets.

const hardOffErrText = "Art-Net output is turned off by the server setting ARTNET_ENABLED=false"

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

// useHardOffDMX swaps the resolver's DMX service for one in hard-off mode that
// would send to the given loopback port. It is stopped when the test ends.
func useHardOffDMX(t *testing.T, resolver *Resolver, port int) *dmx.Service {
	t.Helper()
	hard := dmx.NewService(dmx.Config{HardOff: true, Port: port})
	if err := hard.Initialize(); err != nil {
		t.Fatalf("Initialize() error: %v", err)
	}
	t.Cleanup(hard.Stop)
	resolver.DMXService = hard
	return hard
}

func TestSetArtNetEnabled_HardOff_EnableReturnsError(t *testing.T) {
	c, resolver, cleanup := testSetup(t)
	defer cleanup()

	listener, port := listenLoopback(t)
	hard := useHardOffDMX(t, resolver, port)

	ctx := context.Background()
	if _, err := resolver.SettingRepo.Upsert(ctx, "artnet_broadcast_address", "127.0.0.1"); err != nil {
		t.Fatalf("save broadcast address: %v", err)
	}

	var resp struct {
		SetArtNetEnabled struct {
			Enabled          bool   `json:"enabled"`
			BroadcastAddress string `json:"broadcastAddress"`
		} `json:"setArtNetEnabled"`
	}
	err := c.Post(`mutation { setArtNetEnabled(enabled: true) { enabled broadcastAddress } }`, &resp)
	if err == nil {
		t.Fatal("setArtNetEnabled(true) returned no error, want the hard-off error")
	}
	if !strings.Contains(err.Error(), hardOffErrText) {
		t.Errorf("error = %q, want it to contain %q", err.Error(), hardOffErrText)
	}

	if hard.IsEnabled() {
		t.Error("expected Art-Net output to stay off")
	}

	setting, err := resolver.SettingRepo.FindByKey(ctx, "artnet_enabled")
	if err != nil {
		t.Fatalf("FindByKey(artnet_enabled) error: %v", err)
	}
	if setting != nil {
		t.Errorf("artnet_enabled setting was written (value %q), want nothing written", setting.Value)
	}

	hard.SetChannelValue(1, 1, 200)
	hard.Stop()
	if n := countUDPPackets(listener, 300*time.Millisecond); n != 0 {
		t.Errorf("received %d Art-Net packets, want 0", n)
	}
}

func TestSetArtNetEnabled_HardOff_DisableStillWorks(t *testing.T) {
	c, resolver, cleanup := testSetup(t)
	defer cleanup()

	_, port := listenLoopback(t)
	useHardOffDMX(t, resolver, port)

	var resp struct {
		SetArtNetEnabled struct {
			Enabled bool `json:"enabled"`
		} `json:"setArtNetEnabled"`
	}
	if err := c.Post(`mutation { setArtNetEnabled(enabled: false) { enabled } }`, &resp); err != nil {
		t.Fatalf("setArtNetEnabled(false) error: %v", err)
	}
	if resp.SetArtNetEnabled.Enabled {
		t.Error("expected enabled=false after turning output off")
	}

	setting, err := resolver.SettingRepo.FindByKey(context.Background(), "artnet_enabled")
	if err != nil {
		t.Fatalf("FindByKey(artnet_enabled) error: %v", err)
	}
	if setting == nil || setting.Value != "false" {
		t.Errorf("artnet_enabled setting = %v, want value \"false\"", setting)
	}
}

func TestUpdateSetting_HardOff_SavesAddressButStaysOff(t *testing.T) {
	c, resolver, cleanup := testSetup(t)
	defer cleanup()

	listener, port := listenLoopback(t)
	hard := useHardOffDMX(t, resolver, port)

	var resp struct {
		UpdateSetting struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		} `json:"updateSetting"`
	}
	err := c.Post(`mutation { updateSetting(input: {key: "artnet_broadcast_address", value: "127.0.0.1"}) { key value } }`, &resp)
	if err != nil {
		t.Fatalf("updateSetting error: %v", err)
	}
	if resp.UpdateSetting.Value != "127.0.0.1" {
		t.Errorf("returned value = %q, want %q", resp.UpdateSetting.Value, "127.0.0.1")
	}

	setting, err := resolver.SettingRepo.FindByKey(context.Background(), "artnet_broadcast_address")
	if err != nil {
		t.Fatalf("FindByKey(artnet_broadcast_address) error: %v", err)
	}
	if setting == nil || setting.Value != "127.0.0.1" {
		t.Errorf("saved broadcast address = %v, want value \"127.0.0.1\"", setting)
	}

	if hard.IsEnabled() {
		t.Error("expected Art-Net output to stay off after saving the address")
	}
	if got := hard.GetBroadcastAddress(); got != "127.0.0.1" {
		t.Errorf("GetBroadcastAddress() = %q, want %q", got, "127.0.0.1")
	}

	hard.SetChannelValue(1, 1, 200)
	hard.Stop()
	if n := countUDPPackets(listener, 300*time.Millisecond); n != 0 {
		t.Errorf("received %d Art-Net packets, want 0", n)
	}
}
