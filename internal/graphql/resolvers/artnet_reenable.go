package resolvers

// defaultArtNetBroadcastAddress is the address used when Art-Net is turned
// back on and neither Settings nor the DMX service has an address.
const defaultArtNetBroadcastAddress = "255.255.255.255"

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
