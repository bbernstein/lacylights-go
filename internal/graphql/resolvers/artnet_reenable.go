package resolvers

import "time"

// defaultArtNetBroadcastAddress is the address used when Art-Net is turned
// back on and neither Settings nor the DMX service has an address.
const defaultArtNetBroadcastAddress = "255.255.255.255"

// artNetOffFadeMargin is how long output stays open after a turn-off fade should
// have ended, so the fade engine's last frames go out. Output closes with an
// all-zero frame, so the lights go dark even if a frame is later than this.
const artNetOffFadeMargin = 100 * time.Millisecond

// reenableBroadcastAddress picks the address used when Art-Net is turned back
// on with setArtNetEnabled(enabled: true). The order is:
//  1. saved, the artnet_broadcast_address value from Settings, if not "";
//  2. held, the address the DMX service already holds, if not "";
//  3. defaultArtNetBroadcastAddress.
//
// The held address comes before the default because it may come from
// ARTNET_BROADCAST at start-up, and DisableArtNet keeps it, so turning
// Art-Net off and on again does not lose it.
func reenableBroadcastAddress(saved, held string) string {
	if saved != "" {
		return saved
	}
	if held != "" {
		return held
	}
	return defaultArtNetBroadcastAddress
}
