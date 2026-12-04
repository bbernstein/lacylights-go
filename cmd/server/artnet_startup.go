package main

import (
	"context"
	"log"

	"github.com/bbernstein/lacylights-go/internal/config"
	"github.com/bbernstein/lacylights-go/internal/database/repositories"
	"github.com/bbernstein/lacylights-go/internal/services/dmx"
)

// newDMXConfig builds the DMX service settings from the server settings.
// ARTNET_ENABLED=false turns on hard-off mode, so nothing can turn Art-Net
// output on while the server runs.
func newDMXConfig(cfg *config.Config) dmx.Config {
	return dmx.Config{
		Enabled:          cfg.ArtNetEnabled,
		HardOff:          !cfg.ArtNetEnabled,
		BroadcastAddr:    cfg.ArtNetBroadcast,
		Port:             cfg.ArtNetPort,
		RefreshRateHz:    cfg.DMXRefreshRate,
		IdleRateHz:       cfg.DMXIdleRate,
		HighRateDuration: cfg.DMXHighRateDuration,
	}
}

// applySavedArtNetSettings applies the Art-Net settings saved in the database
// at start-up. With ARTNET_ENABLED=false (artNetEnabled is false) the saved
// broadcast address is ignored and output stays off. Otherwise a saved
// artnet_enabled=false keeps output off (blackout mode), and a saved broadcast
// address is loaded.
func applySavedArtNetSettings(ctx context.Context, artNetEnabled bool, settingRepo *repositories.SettingRepository, dmxService *dmx.Service) {
	if !artNetEnabled {
		if savedAddr, err := settingRepo.FindByKey(ctx, "artnet_broadcast_address"); err == nil && savedAddr != nil && savedAddr.Value != "" {
			log.Printf("📡 Ignoring saved Art-Net broadcast address %s because ARTNET_ENABLED=false (Art-Net output stays off)", savedAddr.Value)
		}
		return
	}

	// First check if ArtNet was disabled (blackout mode) before shutdown.
	// We check this BEFORE loading the broadcast address to avoid a brief
	// transmission on startup.
	if savedEnabled, err := settingRepo.FindByKey(ctx, "artnet_enabled"); err == nil && savedEnabled != nil && savedEnabled.Value == "false" {
		log.Printf("🔌 Art-Net will start disabled based on saved setting (blackout mode)")
		dmxService.DisableArtNet()
		return
	}

	// Load the saved broadcast address from the database.
	if savedAddr, err := settingRepo.FindByKey(ctx, "artnet_broadcast_address"); err == nil && savedAddr != nil && savedAddr.Value != "" {
		log.Printf("📡 Loading saved Art-Net broadcast address: %s", savedAddr.Value)
		if err := dmxService.ReloadBroadcastAddress(savedAddr.Value); err != nil {
			log.Printf("Warning: failed to load saved broadcast address: %v", err)
		}
	}
}
