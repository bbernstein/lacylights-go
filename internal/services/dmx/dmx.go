// Package dmx provides DMX output management and Art-Net communication.
package dmx

import (
	"errors"
	"log"
	"net"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/bbernstein/lacylights-go/pkg/artnet"
)

const (
	// UniverseSize is the number of channels per DMX universe.
	UniverseSize = 512
	// MaxUniverses is the maximum number of supported universes.
	MaxUniverses = 4
)

// ErrArtNetHardOff is returned when something asks to turn Art-Net output on
// while the server runs with ARTNET_ENABLED=false (hard-off mode).
var ErrArtNetHardOff = errors.New("Art-Net output is turned off by the server setting ARTNET_ENABLED=false")

// Service manages DMX channel values and Art-Net output.
type Service struct {
	mu sync.RWMutex

	// Channel values for each universe (1-indexed in the map, 0-indexed channels)
	universes map[int][]byte

	// Channel overrides (key: "universe:channel", 1-indexed)
	channelOverrides map[string]byte

	// Active look tracking
	activeLookID *string

	// Configuration
	enabled         bool
	broadcastAddr   string
	port            int
	refreshRateHz   int
	idleRateHz      int
	highRateDuration time.Duration

	// Adaptive transmission rate state
	currentRate      int
	isInHighRateMode bool
	lastChangeTime   time.Time

	// Dirty flag system for efficient transmission
	isDirty        bool
	dirtyUniverses map[int]bool

	// Timing tracking
	lastTransmissionTime time.Time

	// Art-Net sequence number (increments for each packet, wraps at 255)
	sequence byte

	// UDP socket
	conn *net.UDPConn
	addr *net.UDPAddr

	// Control
	stopChan       chan struct{}
	resetTickerChan chan struct{} // Signal to reset ticker immediately when rate changes
	running        bool

	// Network retry state for handling startup when network isn't ready
	pendingBroadcastAddr string         // Address to retry connecting to
	retryStopChan        chan struct{}  // Signal to stop retry loop
	retryInProgress      bool           // Flag to track if retry is active

	// disableTimer is set while output is being turned off with a fade: enabled
	// is already false, but the socket stays open and frames are still sent
	// until the timer closes it. disableRequest numbers the requests, so a timer
	// that fired late cannot close output for a newer one.
	disableTimer   *time.Timer
	disableRequest uint64

	// Retry configuration (for testability)
	retryInterval time.Duration
	maxRetries    int

	// hardOff is true when the server runs with ARTNET_ENABLED=false.
	// Output can then never be turned on. It is set once in NewService and
	// never changed, so it is safe to read without holding mu.
	hardOff bool
}

// Config holds DMX service configuration.
type Config struct {
	Enabled          bool
	BroadcastAddr    string
	Port             int
	RefreshRateHz    int
	IdleRateHz       int
	HighRateDuration time.Duration
	// Retry configuration for network connection attempts
	RetryInterval time.Duration // How often to retry (default: 5s)
	MaxRetries    int           // Maximum retry attempts (default: 60)
	// HardOff is set when ARTNET_ENABLED=false. While the server runs, Art-Net
	// output can never be turned on: loading a broadcast address only stores
	// it, and the retry loop never connects. This is separate from Enabled,
	// which is only the state output starts in.
	HardOff bool
}

// Default retry configuration
const (
	DefaultRetryInterval = 5 * time.Second
	DefaultMaxRetries    = 60 // 5 minutes of retries at 5s intervals
)

// DefaultConfig returns a configuration with default values.
func DefaultConfig() Config {
	return Config{
		Enabled:          true,
		BroadcastAddr:    "255.255.255.255",
		Port:             artnet.DefaultPort,
		RefreshRateHz:    60, // Match fade engine default (60Hz)
		IdleRateHz:       1,
		HighRateDuration: 2 * time.Second,
		RetryInterval:    DefaultRetryInterval,
		MaxRetries:       DefaultMaxRetries,
	}
}

// ConfigFromEnv loads configuration from environment variables.
func ConfigFromEnv() Config {
	cfg := DefaultConfig()

	if enabled := os.Getenv("ARTNET_ENABLED"); enabled == "false" {
		cfg.Enabled = false
		cfg.HardOff = true
	}

	if addr := os.Getenv("ARTNET_BROADCAST"); addr != "" {
		cfg.BroadcastAddr = addr
	}

	if port := os.Getenv("ARTNET_PORT"); port != "" {
		if p, err := strconv.Atoi(port); err == nil && p > 0 {
			cfg.Port = p
		}
	}

	if rate := os.Getenv("DMX_REFRESH_RATE"); rate != "" {
		if r, err := strconv.Atoi(rate); err == nil && r > 0 {
			cfg.RefreshRateHz = r
		}
	}

	if rate := os.Getenv("DMX_IDLE_RATE"); rate != "" {
		if r, err := strconv.Atoi(rate); err == nil && r > 0 {
			cfg.IdleRateHz = r
		}
	}

	if dur := os.Getenv("DMX_HIGH_RATE_DURATION"); dur != "" {
		if d, err := strconv.Atoi(dur); err == nil && d > 0 {
			cfg.HighRateDuration = time.Duration(d) * time.Millisecond
		}
	}

	return cfg
}

// NewService creates a new DMX service.
func NewService(cfg Config) *Service {
	// Apply defaults for zero values
	refreshRate := cfg.RefreshRateHz
	if refreshRate <= 0 {
		refreshRate = 60 // Default refresh rate (matches fade engine)
	}
	idleRate := cfg.IdleRateHz
	if idleRate <= 0 {
		idleRate = 1 // Default idle rate
	}
	highRateDuration := cfg.HighRateDuration
	if highRateDuration <= 0 {
		highRateDuration = 2 * time.Second
	}
	port := cfg.Port
	if port <= 0 {
		port = 6454 // Default Art-Net port
	}
	retryInterval := cfg.RetryInterval
	if retryInterval <= 0 {
		retryInterval = DefaultRetryInterval
	}
	maxRetries := cfg.MaxRetries
	if maxRetries <= 0 {
		maxRetries = DefaultMaxRetries
	}

	s := &Service{
		universes:        make(map[int][]byte),
		channelOverrides: make(map[string]byte),
		dirtyUniverses:   make(map[int]bool),
		enabled:          cfg.Enabled && !cfg.HardOff,
		hardOff:          cfg.HardOff,
		broadcastAddr:    cfg.BroadcastAddr,
		port:             port,
		refreshRateHz:    refreshRate,
		idleRateHz:       idleRate,
		highRateDuration: highRateDuration,
		currentRate:      idleRate, // Start at idle rate until first change
		isInHighRateMode: false,
		stopChan:         make(chan struct{}),
		resetTickerChan:  make(chan struct{}, 1), // Buffered to avoid blocking
		retryInterval:    retryInterval,
		maxRetries:       maxRetries,
	}

	// Initialize universes with 512 channels each, all set to 0
	universeCount := 4
	if envCount := os.Getenv("DMX_UNIVERSE_COUNT"); envCount != "" {
		if c, err := strconv.Atoi(envCount); err == nil && c > 0 && c <= MaxUniverses {
			universeCount = c
		}
	}

	for i := 1; i <= universeCount; i++ {
		s.universes[i] = make([]byte, UniverseSize)
	}

	return s
}

// Initialize starts the DMX service and Art-Net transmission.
// The transmit loop always starts. If the first connection fails (e.g., network
// not ready), Initialize returns the error, but the service is running and a
// background retry loop keeps trying to connect.
func (s *Service) Initialize() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.running {
		return nil
	}

	// Start the transmission loop even if connecting fails below: it sends
	// nothing without a connection and picks one up when a retry succeeds.
	s.running = true
	go s.transmitLoop()

	if s.enabled {
		// Create UDP socket for Art-Net broadcast
		addr, err := net.ResolveUDPAddr("udp4", s.broadcastAddr+":"+strconv.Itoa(s.port))
		if err != nil {
			s.startRetryLoopLocked(s.broadcastAddr)
			return err
		}
		s.addr = addr

		conn, err := net.DialUDP("udp4", nil, addr)
		if err != nil {
			s.startRetryLoopLocked(s.broadcastAddr)
			return err
		}
		s.conn = conn

		log.Printf("🎭 DMX Service initialized with %d universes", len(s.universes))
		log.Printf("📡 Adaptive transmission: %dHz (active) / %dHz (idle), %v high-rate duration",
			s.refreshRateHz, s.idleRateHz, s.highRateDuration)
		log.Printf("📡 Art-Net output enabled, broadcasting to %s:%d", s.broadcastAddr, s.port)
	} else {
		log.Printf("🎭 DMX Service initialized with %d universes (simulation mode)", len(s.universes))
	}

	return nil
}

// transmitLoop runs the adaptive rate transmission loop.
func (s *Service) transmitLoop() {
	// Use Ticker instead of Timer to maintain consistent timing without drift
	s.mu.RLock()
	interval := time.Second / time.Duration(s.currentRate)
	s.mu.RUnlock()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	lastRate := 0

	for {
		select {
		case <-s.stopChan:
			return
		case <-s.resetTickerChan:
			// Immediately reset ticker when rate changes (sent by triggerHighRate on
			// the idle-to-high switch, and by ForceImmediateTransmission)
			s.mu.RLock()
			currentRate := s.currentRate
			s.mu.RUnlock()

			if currentRate != lastRate {
				oldTicker := ticker
				newInterval := time.Second / time.Duration(currentRate)
				ticker = time.NewTicker(newInterval)
				oldTicker.Stop()
				lastRate = currentRate
				log.Printf("📡 DMX transmitLoop: ticker reset to %dHz immediately", currentRate)
			}
		case <-ticker.C:
			s.processTransmission()

			// Check if rate changed and recreate ticker if needed
			s.mu.RLock()
			currentRate := s.currentRate
			s.mu.RUnlock()

			if currentRate != lastRate {
				// Rate changed, recreate ticker with new interval
				// Stop old ticker before creating new one to avoid leaks
				oldTicker := ticker
				newInterval := time.Second / time.Duration(currentRate)
				ticker = time.NewTicker(newInterval)
				oldTicker.Stop()
				lastRate = currentRate
			}
		}
	}
}

// processTransmission handles a single transmission cycle.
func (s *Service) processTransmission() {
	s.mu.Lock()
	defer s.mu.Unlock()

	currentTime := time.Now()
	hasChanges := s.isDirty

	// Update transmission rate based on changes
	if hasChanges {
		s.lastChangeTime = currentTime
		if !s.isInHighRateMode {
			s.isInHighRateMode = true
			s.currentRate = s.refreshRateHz
			log.Printf("📡 DMX transmission: switching to high rate (%dHz) - changes detected", s.refreshRateHz)
		}
	} else {
		// Check if we should switch to idle rate
		timeSinceLastChange := currentTime.Sub(s.lastChangeTime)
		if s.isInHighRateMode && !s.lastChangeTime.IsZero() && timeSinceLastChange > s.highRateDuration {
			s.isInHighRateMode = false
			s.currentRate = s.idleRateHz
			log.Printf("📡 DMX transmission: switching to idle rate (%dHz) - no changes for %v", s.idleRateHz, timeSinceLastChange)
		}
	}

	// Always transmit in both high-rate and idle modes
	// High-rate mode: transmit at 60Hz for smooth fades/transitions
	// Idle mode: transmit at 1Hz for keep-alive
	// This ensures DMX output stays fresh and responsive
	// While output is being turned off with a fade, keep sending its frames.
	if (s.enabled || s.disableTimer != nil) && s.conn != nil {
		s.outputDMX()
	}
}

// outputDMX sends Art-Net packets for dirty or all universes.
func (s *Service) outputDMX() {
	var universesToTransmit []int

	if s.isDirty && len(s.dirtyUniverses) > 0 {
		// Only transmit changed universes
		for u := range s.dirtyUniverses {
			universesToTransmit = append(universesToTransmit, u)
		}
	} else {
		// In idle mode, transmit all universes for keep-alive
		for u := range s.universes {
			universesToTransmit = append(universesToTransmit, u)
		}
	}

	// Send Art-Net packets
	for _, universe := range universesToTransmit {
		channels := s.getUniverseOutputChannels(universe)

		// Increment sequence number for each packet (wraps at 255)
		s.sequence++
		packet := artnet.BuildDMXPacket(universe, channels, s.sequence)

		_, err := s.conn.Write(packet)
		if err != nil {
			log.Printf("Art-Net send error for universe %d: %v", universe, err)
		}
	}

	// Clear dirty flags after transmission
	s.isDirty = false
	s.dirtyUniverses = make(map[int]bool)
	s.lastTransmissionTime = time.Now()
}

// getUniverseOutputChannels returns the channel values with overrides applied.
func (s *Service) getUniverseOutputChannels(universe int) []byte {
	baseChannels := s.universes[universe]
	if baseChannels == nil {
		return make([]byte, UniverseSize)
	}

	outputChannels := make([]byte, UniverseSize)
	copy(outputChannels, baseChannels)

	// Apply overrides
	for i := 0; i < UniverseSize; i++ {
		key := strconv.Itoa(universe) + ":" + strconv.Itoa(i+1)
		if val, ok := s.channelOverrides[key]; ok {
			outputChannels[i] = val
		}
	}

	return outputChannels
}

// markDirty marks a universe as having changes.
func (s *Service) markDirty(universe int) {
	s.isDirty = true
	s.dirtyUniverses[universe] = true
}

// SetChannelValue sets a channel value.
func (s *Service) SetChannelValue(universe, channel int, value byte) {
	s.mu.Lock()
	defer s.mu.Unlock()

	universeData := s.universes[universe]
	if universeData == nil || channel < 1 || channel > UniverseSize {
		return
	}

	currentValue := universeData[channel-1]
	if currentValue != value {
		universeData[channel-1] = value
		s.markDirty(universe)
		s.triggerHighRate()
	}
}

// SetChannelOverride sets a channel override value.
func (s *Service) SetChannelOverride(universe, channel int, value byte) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if channel < 1 || channel > UniverseSize {
		return
	}

	key := strconv.Itoa(universe) + ":" + strconv.Itoa(channel)
	currentValue, exists := s.channelOverrides[key]

	if !exists || currentValue != value {
		s.channelOverrides[key] = value
		s.markDirty(universe)
		s.triggerHighRate()
	}
}

// ClearChannelOverride removes a channel override.
func (s *Service) ClearChannelOverride(universe, channel int) {
	s.mu.Lock()
	defer s.mu.Unlock()

	key := strconv.Itoa(universe) + ":" + strconv.Itoa(channel)
	if _, exists := s.channelOverrides[key]; exists {
		delete(s.channelOverrides, key)
		s.markDirty(universe)
		s.triggerHighRate()
	}
}

// ClearAllOverrides removes all channel overrides.
func (s *Service) ClearAllOverrides() {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.channelOverrides) > 0 {
		// Mark affected universes as dirty
		affectedUniverses := make(map[int]bool)
		for key := range s.channelOverrides {
			// Parse universe from key "universe:channel"
			for i, c := range key {
				if c == ':' {
					if u, err := strconv.Atoi(key[:i]); err == nil {
						affectedUniverses[u] = true
					}
					break
				}
			}
		}

		s.channelOverrides = make(map[string]byte)

		for u := range affectedUniverses {
			s.markDirty(u)
		}
		s.triggerHighRate()
	}
}

// triggerHighRate immediately switches to high rate mode.
// When it switches from idle to high rate, it also wakes transmitLoop, so the
// next frame goes out at the high rate and not on the slow idle tick (go#171).
// It must be called with s.mu held.
func (s *Service) triggerHighRate() {
	s.lastChangeTime = time.Now()
	if !s.isInHighRateMode {
		s.isInHighRateMode = true
		s.currentRate = s.refreshRateHz
		log.Printf("📡 DMX transmission: switching to high rate (%dHz) - active fade/transition", s.refreshRateHz)
		s.signalTickerReset()
	}
}

// signalTickerReset asks transmitLoop to rebuild its ticker from currentRate.
// It is a non-blocking send on resetTickerChan: if a signal is already
// pending, the loop will pick up the new rate anyway. The send must never
// block, because callers hold s.mu.
func (s *Service) signalTickerReset() {
	select {
	case s.resetTickerChan <- struct{}{}:
	default:
	}
}

// TriggerChangeDetection manually triggers high-rate mode (useful for fades).
// This switches to high-rate transmission mode but lets the transmitLoop
// handle actual packet sending to avoid race conditions and duplicate transmissions.
func (s *Service) TriggerChangeDetection() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.triggerHighRate()

	// Note: We do NOT immediately transmit here to avoid race conditions
	// with the transmitLoop. The transmitLoop will pick up changes on its
	// next scheduled transmission at the high refresh rate.
}

// ForceImmediateTransmission forces an immediate Art-Net transmission.
// This is used when we need to ensure the first frame of a fade is sent
// immediately without waiting for the next transmitLoop tick.
// When the service was idle, triggerHighRate also wakes transmitLoop, so the
// following frames go out at the high rate.
func (s *Service) ForceImmediateTransmission() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.triggerHighRate()

	// Immediately send Art-Net packets for any pending changes
	// Note: We don't mark all universes dirty here - only universes with actual
	// pending changes (already marked dirty by SetChannelValue, etc.) are transmitted
	if s.enabled && s.conn != nil && s.isDirty {
		s.outputDMX()
	}
}

// GetChannelValue returns the current value of a channel.
func (s *Service) GetChannelValue(universe, channel int) byte {
	s.mu.RLock()
	defer s.mu.RUnlock()

	universeData := s.universes[universe]
	if universeData == nil || channel < 1 || channel > UniverseSize {
		return 0
	}

	return universeData[channel-1]
}

// GetUniverse returns all channel values for a universe (as ints for API compatibility).
func (s *Service) GetUniverse(universe int) []int {
	s.mu.RLock()
	defer s.mu.RUnlock()

	channels := s.getUniverseOutputChannels(universe)
	result := make([]int, UniverseSize)
	for i, v := range channels {
		result[i] = int(v)
	}
	return result
}

// GetAllUniverses returns all universes with channel values (1-indexed).
func (s *Service) GetAllUniverses() map[int][]int {
	s.mu.RLock()
	defer s.mu.RUnlock()

	result := make(map[int][]int)
	for universe := range s.universes {
		channels := s.getUniverseOutputChannels(universe)
		intChannels := make([]int, UniverseSize)
		for i, v := range channels {
			intChannels[i] = int(v)
		}
		result[universe] = intChannels
	}
	return result
}

// SetAllChannels sets all channels in a universe.
func (s *Service) SetAllChannels(universe int, values []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()

	universeData := s.universes[universe]
	if universeData == nil {
		return
	}

	changed := false
	for i := 0; i < UniverseSize && i < len(values); i++ {
		if universeData[i] != values[i] {
			universeData[i] = values[i]
			changed = true
		}
	}

	if changed {
		s.markDirty(universe)
		s.triggerHighRate()
	}
}

// FadeToBlack sets all channels to 0 (immediate, no fade).
func (s *Service) FadeToBlack() {
	s.mu.Lock()
	defer s.mu.Unlock()

	for universe, channels := range s.universes {
		changed := false
		for i := range channels {
			if channels[i] != 0 {
				channels[i] = 0
				changed = true
			}
		}
		if changed {
			s.markDirty(universe)
		}
	}

	// Clear active look
	s.activeLookID = nil

	// Clear all overrides
	s.channelOverrides = make(map[string]byte)

	s.triggerHighRate()
}

// SetActiveLook sets the currently active look ID.
func (s *Service) SetActiveLook(lookID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.activeLookID = &lookID
}

// GetActiveLookID returns the currently active look ID.
func (s *Service) GetActiveLookID() *string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.activeLookID
}

// ClearActiveLook clears the active look.
func (s *Service) ClearActiveLook() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.activeLookID = nil
}

// IsEnabled returns whether DMX output is enabled.
func (s *Service) IsEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.enabled
}

// IsHardOff reports whether the server runs with ARTNET_ENABLED=false, so
// Art-Net output can never be turned on.
func (s *Service) IsHardOff() bool {
	return s.hardOff
}

// GetBroadcastAddress returns the Art-Net broadcast address.
func (s *Service) GetBroadcastAddress() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.broadcastAddr
}

// IsActive returns whether DMX output is currently active.
func (s *Service) IsActive() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.isInHighRateMode
}

// GetCurrentRate returns the current transmission rate in Hz.
func (s *Service) GetCurrentRate() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.currentRate
}

// CountActiveChannels returns the number of non-zero channels.
func (s *Service) CountActiveChannels() int {
	s.mu.RLock()
	defer s.mu.RUnlock()

	count := 0
	for universe := range s.universes {
		channels := s.getUniverseOutputChannels(universe)
		for _, v := range channels {
			if v > 0 {
				count++
			}
		}
	}
	return count
}

// Stop stops the DMX service and closes the socket.
func (s *Service) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.running {
		return
	}

	// Stop any active retry loop and any pending turn-off
	s.stopRetryLoopLocked()
	s.cancelPendingDisableLocked()

	// Signal the transmission loop to stop
	close(s.stopChan)
	s.running = false

	// Send final blackout packet. The socket can be open with enabled false:
	// that is a turn-off whose fade has not ended yet.
	if s.conn != nil {
		for universe := range s.universes {
			s.universes[universe] = make([]byte, UniverseSize) // All zeros
		}
		s.sendBlackoutLocked()

		_ = s.conn.Close()
		s.conn = nil
	}

	log.Printf("🎭 DMX Service stopped")
}

// ReloadBroadcastAddress updates the broadcast address and reconnects.
// If Art-Net was disabled, this will enable it.
// If the connection fails (e.g., network not ready), it starts a background
// retry loop that will keep trying until successful.
// In hard-off mode (ARTNET_ENABLED=false) it only stores the address so it
// can be shown, and returns nil: it does not connect, does not start a retry
// loop and never turns output on.
func (s *Service) ReloadBroadcastAddress(newAddress string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.reloadBroadcastAddressLocked(newAddress)
}

// reloadBroadcastAddressLocked performs the actual reload (must hold mutex).
// Returns nil on success, error on failure.
func (s *Service) reloadBroadcastAddressLocked(newAddress string) error {
	if s.hardOff {
		s.stopRetryLoopLocked()
		s.broadcastAddr = newAddress
		s.pendingBroadcastAddr = ""
		log.Printf("📡 Art-Net broadcast address set to %s; output stays off because ARTNET_ENABLED=false", newAddress)
		return nil
	}

	// Output is wanted again, so a turn-off still waiting for its fade must not
	// close the new connection.
	turnOffPending := s.disableTimer != nil
	s.cancelPendingDisableLocked()

	wasEnabled := s.enabled
	log.Printf("🔄 Reloading Art-Net broadcast address from %s to %s (was enabled: %v)", s.broadcastAddr, newAddress, wasEnabled)

	// Stop any existing retry loop since we're trying a new address
	s.stopRetryLoopLocked()

	// Update address
	s.broadcastAddr = newAddress

	// Connect to the new address before closing the old connection
	addr, conn, err := s.dialLocked(newAddress)
	if err != nil && turnOffPending {
		// Nothing more will be sent, so finish the turn-off: don't leave the
		// lights part way through the fade.
		s.sendBlackoutLocked()
	}
	if s.conn != nil {
		_ = s.conn.Close()
	}
	s.conn = conn
	if err != nil {
		// Start retry loop for this address
		s.startRetryLoopLocked(newAddress)
		return err
	}
	s.addr = addr

	// Clear pending address since we connected successfully
	s.pendingBroadcastAddr = ""

	// Enable Art-Net output now that we have a valid broadcast address
	if !wasEnabled {
		s.enabled = true
		log.Printf("✅ Art-Net enabled with broadcast address %s:%d", s.broadcastAddr, s.port)
	} else {
		log.Printf("✅ Art-Net broadcast address updated to %s:%d", s.broadcastAddr, s.port)
	}
	return nil
}

// dialLocked opens a UDP socket to the address on the service's port.
// Must be called with mutex held.
func (s *Service) dialLocked(address string) (*net.UDPAddr, *net.UDPConn, error) {
	addr, err := net.ResolveUDPAddr("udp4", address+":"+strconv.Itoa(s.port))
	if err != nil {
		return nil, nil, err
	}
	conn, err := net.DialUDP("udp4", nil, addr)
	if err != nil {
		return nil, nil, err
	}
	return addr, conn, nil
}

// startRetryLoopLocked starts a background retry loop for connecting to the broadcast address.
// Must be called with mutex held.
func (s *Service) startRetryLoopLocked(address string) {
	if s.retryInProgress {
		return // Already retrying
	}

	s.pendingBroadcastAddr = address
	s.retryStopChan = make(chan struct{})
	s.retryInProgress = true

	go s.retryLoop()
}

// stopRetryLoopLocked stops any active retry loop.
// Must be called with mutex held.
// Safe to call multiple times - uses select to avoid double-close panic.
func (s *Service) stopRetryLoopLocked() {
	if s.retryInProgress {
		if s.retryStopChan != nil {
			// Use select to check if channel is already closed to avoid panic
			select {
			case <-s.retryStopChan:
				// Already closed
			default:
				close(s.retryStopChan)
			}
		}
		s.retryStopChan = nil
		s.retryInProgress = false
	}
}

// retryLoop periodically attempts to connect to the pending broadcast address.
func (s *Service) retryLoop() {
	// Get retry config from service (set at initialization, thread-safe to read)
	retryInterval := s.retryInterval
	maxRetries := s.maxRetries

	// Capture the stop channel while holding the lock to avoid race conditions
	s.mu.RLock()
	retryStopChan := s.retryStopChan
	s.mu.RUnlock()

	log.Printf("🔄 Starting network retry loop for Art-Net broadcast address (will retry every %v, max %d attempts)", retryInterval, maxRetries)

	ticker := time.NewTicker(retryInterval)
	defer ticker.Stop()

	retryCount := 0

	for {
		select {
		case <-retryStopChan:
			log.Printf("🛑 Art-Net network retry loop stopped")
			return
		case <-s.stopChan:
			log.Printf("🛑 Art-Net network retry loop stopped (service shutdown)")
			return
		case <-ticker.C:
			retryCount++
			s.mu.Lock()

			// In hard-off mode output can never be turned on, so stop without connecting.
			if s.hardOff {
				s.retryInProgress = false
				s.pendingBroadcastAddr = ""
				s.mu.Unlock()
				log.Printf("🛑 Art-Net network retry loop stopped: output is off because ARTNET_ENABLED=false")
				return
			}

			// Check if we should still retry
			if !s.retryInProgress {
				s.mu.Unlock()
				return
			}

			address := s.pendingBroadcastAddr
			if address == "" {
				log.Printf("⚠️ No pending broadcast address to retry")
				s.retryInProgress = false
				s.mu.Unlock()
				return
			}

			log.Printf("🔄 Retry %d/%d: Attempting to connect to Art-Net broadcast address %s", retryCount, maxRetries, address)

			// Try to connect
			addr, err := net.ResolveUDPAddr("udp4", address+":"+strconv.Itoa(s.port))
			if err != nil {
				log.Printf("⚠️ Retry failed: address resolution error: %v", err)
				if retryCount >= maxRetries {
					log.Printf("❌ Giving up on Art-Net connection after %d retries", maxRetries)
					s.retryInProgress = false
					s.mu.Unlock()
					return
				}
				s.mu.Unlock()
				continue
			}

			conn, err := net.DialUDP("udp4", nil, addr)
			if err != nil {
				log.Printf("⚠️ Retry failed: dial error: %v", err)
				if retryCount >= maxRetries {
					log.Printf("❌ Giving up on Art-Net connection after %d retries", maxRetries)
					s.retryInProgress = false
					s.mu.Unlock()
					return
				}
				s.mu.Unlock()
				continue
			}

			// Success! Close any existing connection before replacing
			if s.conn != nil {
				_ = s.conn.Close()
			}
			s.addr = addr
			s.conn = conn
			s.enabled = true
			s.retryInProgress = false
			s.pendingBroadcastAddr = ""

			log.Printf("✅ Art-Net connection established after %d retries: broadcasting to %s:%d", retryCount, address, s.port)
			s.mu.Unlock()
			return
		}
	}
}

// DisableArtNet disables Art-Net output and closes the connection at once,
// without sending anything. It is for start-up, when output was saved as off.
// Use BlackoutAndDisableArtNet to turn off output that may have lights on.
// The broadcast address is preserved so it can be displayed in status
// and used when re-enabling without needing to reload from settings.
func (s *Service) DisableArtNet() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.disableLocked()
}

// BlackoutAndDisableArtNet turns Art-Net output off and leaves the lights dark:
// it sends an all-zero frame for every universe right before it closes the
// connection, because many Art-Net nodes hold the last frame they received.
//
// With fadeTime > 0 it returns at once and IsEnabled reports false, but frames
// are still sent for that long, so a fade the caller has started reaches the
// lights. Turning output on again before then cancels the turn-off.
func (s *Service) BlackoutAndDisableArtNet(fadeTime time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if fadeTime <= 0 || s.conn == nil {
		s.sendBlackoutLocked()
		s.disableLocked()
		return
	}

	s.cancelPendingDisableLocked()
	s.enabled = false
	request := s.disableRequest
	s.disableTimer = time.AfterFunc(fadeTime, func() { s.finishDisable(request) })
	log.Printf("🔌 Art-Net output turning off after a %v fade", fadeTime)
}

// finishDisable ends the turn-off that BlackoutAndDisableArtNet started with a
// fade, unless a newer request replaced or cancelled it.
func (s *Service) finishDisable(request uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.disableTimer == nil || request != s.disableRequest {
		return
	}
	s.sendBlackoutLocked()
	s.disableLocked()
}

// cancelPendingDisableLocked cancels a turn-off that is waiting for its fade.
// Must be called with mutex held.
func (s *Service) cancelPendingDisableLocked() {
	if s.disableTimer != nil {
		s.disableTimer.Stop()
		s.disableTimer = nil
	}
	s.disableRequest++
}

// disableLocked turns output off and closes the connection. It also stops the
// retry loop, which would otherwise turn output back on when it connects.
// Must be called with mutex held.
func (s *Service) disableLocked() {
	s.cancelPendingDisableLocked()
	s.stopRetryLoopLocked()
	s.pendingBroadcastAddr = ""

	if s.conn != nil {
		_ = s.conn.Close()
		s.conn = nil
	}
	s.enabled = false
	// Note: broadcastAddr is intentionally preserved for status display and re-enabling
	log.Printf("🔌 Art-Net output disabled")
}

// sendBlackoutLocked sends an all-zero frame for every universe, whatever the
// channel values and overrides are. It does nothing without a connection.
// Must be called with mutex held.
func (s *Service) sendBlackoutLocked() {
	if s.conn == nil {
		return
	}
	zeros := make([]byte, UniverseSize)
	for universe := range s.universes {
		s.sequence++
		if _, err := s.conn.Write(artnet.BuildDMXPacket(universe, zeros, s.sequence)); err != nil {
			log.Printf("Art-Net blackout send error for universe %d: %v", universe, err)
		}
	}
}
