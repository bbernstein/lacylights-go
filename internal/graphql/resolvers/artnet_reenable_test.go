package resolvers

import (
	"context"
	"testing"
	"time"

	"github.com/bbernstein/lacylights-go/internal/services/dmx"
)

// These tests cover the address used when Art-Net is turned back on with
// setArtNetEnabled(enabled: true). Anything that touches the network uses only
// the loopback address 127.0.0.1, where a local UDP listener counts packets.

func TestReenableBroadcastAddress(t *testing.T) {
	if defaultArtNetBroadcastAddress != "255.255.255.255" {
		t.Errorf("defaultArtNetBroadcastAddress = %q, want %q", defaultArtNetBroadcastAddress, "255.255.255.255")
	}

	rows := []struct {
		name  string
		saved string
		held  string
		want  string
	}{
		{name: "saved wins", saved: "127.0.0.2", held: "127.0.0.1", want: "127.0.0.2"},
		// The resolver passes "" both when no Settings row exists and when the
		// row's value is "", so this row covers both cases.
		{name: "empty saved uses held", saved: "", held: "127.0.0.1", want: "127.0.0.1"},
		{name: "saved equals held", saved: "127.0.0.1", held: "127.0.0.1", want: "127.0.0.1"},
		{name: "nothing held", saved: "", held: "", want: defaultArtNetBroadcastAddress},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if got := reenableBroadcastAddress(row.saved, row.held); got != row.want {
				t.Errorf("reenableBroadcastAddress(%q, %q) = %q, want %q", row.saved, row.held, got, row.want)
			}
		})
	}
}

// useLoopbackDMX swaps the resolver's DMX service for one that holds the
// loopback address 127.0.0.1 and starts with output off. It is never
// initialized, so no transmit loop runs: packets go out only when the test
// calls ForceImmediateTransmission.
func useLoopbackDMX(t *testing.T, resolver *Resolver, port int) *dmx.Service {
	t.Helper()
	svc := dmx.NewService(dmx.Config{Enabled: false, BroadcastAddr: "127.0.0.1", Port: port})
	t.Cleanup(svc.DisableArtNet)
	resolver.DMXService = svc
	return svc
}

// TestSetArtNetEnabled_ReenableKeepsHeldAddress starts like a server that was
// started with ARTNET_BROADCAST=127.0.0.1 and output off, with no address
// saved in Settings. Turning Art-Net off and back on must keep 127.0.0.1.
func TestSetArtNetEnabled_ReenableKeepsHeldAddress(t *testing.T) {
	c, resolver, cleanup := testSetup(t)
	defer cleanup()

	listener, port := listenLoopback(t)
	svc := useLoopbackDMX(t, resolver, port)

	var offResp struct {
		SetArtNetEnabled struct {
			Enabled bool `json:"enabled"`
		} `json:"setArtNetEnabled"`
	}
	if err := c.Post(`mutation { setArtNetEnabled(enabled: false) { enabled } }`, &offResp); err != nil {
		t.Fatalf("setArtNetEnabled(false) error: %v", err)
	}
	if offResp.SetArtNetEnabled.Enabled || svc.IsEnabled() {
		t.Fatalf("after setArtNetEnabled(false): enabled = %v (service %v), want false", offResp.SetArtNetEnabled.Enabled, svc.IsEnabled())
	}

	var resp struct {
		SetArtNetEnabled struct {
			Enabled          bool   `json:"enabled"`
			BroadcastAddress string `json:"broadcastAddress"`
		} `json:"setArtNetEnabled"`
	}
	if err := c.Post(`mutation { setArtNetEnabled(enabled: true) { enabled broadcastAddress } }`, &resp); err != nil {
		t.Fatalf("setArtNetEnabled(true) error: %v", err)
	}
	// This guard must come before anything sends, so a wrong address never
	// gets a packet.
	if got := svc.GetBroadcastAddress(); got != "127.0.0.1" {
		t.Fatalf("GetBroadcastAddress() = %q after re-enable, want %q", got, "127.0.0.1")
	}
	if resp.SetArtNetEnabled.BroadcastAddress != "127.0.0.1" {
		t.Errorf("broadcastAddress = %q, want %q", resp.SetArtNetEnabled.BroadcastAddress, "127.0.0.1")
	}
	if !resp.SetArtNetEnabled.Enabled || !svc.IsEnabled() {
		t.Errorf("enabled = %v (service %v), want true", resp.SetArtNetEnabled.Enabled, svc.IsEnabled())
	}

	ctx := context.Background()
	setting, err := resolver.SettingRepo.FindByKey(ctx, "artnet_broadcast_address")
	if err != nil {
		t.Fatalf("FindByKey(artnet_broadcast_address): %v", err)
	}
	if setting != nil {
		t.Errorf("artnet_broadcast_address was saved (%q), want nothing saved", setting.Value)
	}
	enabledSetting, err := resolver.SettingRepo.FindByKey(ctx, "artnet_enabled")
	if err != nil {
		t.Fatalf("FindByKey(artnet_enabled): %v", err)
	}
	if enabledSetting == nil || enabledSetting.Value != "true" {
		t.Errorf("artnet_enabled setting = %+v, want saved as %q", enabledSetting, "true")
	}

	svc.SetChannelValue(1, 1, 200)
	svc.ForceImmediateTransmission()
	if n := countUDPPackets(listener, 300*time.Millisecond); n < 1 {
		t.Errorf("received %d Art-Net packets on 127.0.0.1, want at least 1", n)
	}
}

// TestSetArtNetEnabled_ReenableSavedAddressBeatsHeld holds 127.0.0.1 in the
// service but saves 127.0.0.2 in Settings. Re-enabling must use the saved one.
func TestSetArtNetEnabled_ReenableSavedAddressBeatsHeld(t *testing.T) {
	c, resolver, cleanup := testSetup(t)
	defer cleanup()

	_, port := listenLoopback(t)
	svc := useLoopbackDMX(t, resolver, port)

	if _, err := resolver.SettingRepo.Upsert(context.Background(), "artnet_broadcast_address", "127.0.0.2"); err != nil {
		t.Fatalf("save broadcast address: %v", err)
	}

	var resp struct {
		SetArtNetEnabled struct {
			Enabled          bool   `json:"enabled"`
			BroadcastAddress string `json:"broadcastAddress"`
		} `json:"setArtNetEnabled"`
	}
	if err := c.Post(`mutation { setArtNetEnabled(enabled: true) { enabled broadcastAddress } }`, &resp); err != nil {
		t.Fatalf("setArtNetEnabled(true) error: %v", err)
	}
	if got := svc.GetBroadcastAddress(); got != "127.0.0.2" {
		t.Errorf("GetBroadcastAddress() = %q, want the saved %q", got, "127.0.0.2")
	}
	if resp.SetArtNetEnabled.BroadcastAddress != "127.0.0.2" {
		t.Errorf("broadcastAddress = %q, want %q", resp.SetArtNetEnabled.BroadcastAddress, "127.0.0.2")
	}
}

// TestSetArtNetEnabled_HardOffReenableKeepsAddress checks the order rule for
// ARTNET_ENABLED=false: the enable call is refused before anything changes,
// so the saved 127.0.0.1 is never applied and the DMX service's address stays
// empty (the hard-off service starts with no address).
func TestSetArtNetEnabled_HardOffReenableKeepsAddress(t *testing.T) {
	c, resolver, cleanup := testSetup(t)
	defer cleanup()

	_, port := listenLoopback(t)
	hard := useHardOffDMX(t, resolver, port)

	if _, err := resolver.SettingRepo.Upsert(context.Background(), "artnet_broadcast_address", "127.0.0.1"); err != nil {
		t.Fatalf("save broadcast address: %v", err)
	}

	var resp struct {
		SetArtNetEnabled struct {
			Enabled bool `json:"enabled"`
		} `json:"setArtNetEnabled"`
	}
	if err := c.Post(`mutation { setArtNetEnabled(enabled: true) { enabled } }`, &resp); err == nil {
		t.Fatal("setArtNetEnabled(true) returned no error, want the hard-off error")
	}
	if got := hard.GetBroadcastAddress(); got != "" {
		t.Errorf(`GetBroadcastAddress() = %q after the refused enable, want "" (the hard-off check must come before anything changes)`, got)
	}
}
