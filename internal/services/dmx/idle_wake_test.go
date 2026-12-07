package dmx

// Tests for go#171: after the DMX service drops to its idle send rate, the
// first channel change must wake the send loop (transmitLoop) so the change
// goes out on the next high-rate tick, not on the slow idle tick. They prove
// that an idle -> high switch queues exactly one ticker reset, that a change
// never blocks when a reset is already pending, and that over loopback UDP the
// change is sent within a short time of being made.

import (
	"testing"
	"time"
)

func TestTriggerHighRateQueuesOneTickerReset(t *testing.T) {
	svc := NewService(Config{Enabled: false, RefreshRateHz: 100, IdleRateHz: 2, HighRateDuration: 40 * time.Millisecond})

	svc.SetChannelValue(1, 1, 10) // idle -> high
	if got := len(svc.resetTickerChan); got != 1 {
		t.Fatalf("idle -> high switch queued %d ticker resets, want 1", got)
	}
	<-svc.resetTickerChan

	svc.SetChannelValue(1, 1, 20) // already high
	if got := len(svc.resetTickerChan); got != 0 {
		t.Fatalf("change at high rate queued %d ticker resets, want 0", got)
	}
}

func TestTriggerHighRateDoesNotBlockWhenResetPending(t *testing.T) {
	svc := NewService(Config{Enabled: false, RefreshRateHz: 100, IdleRateHz: 2})
	svc.resetTickerChan <- struct{}{} // buffer full, no loop draining it

	done := make(chan struct{})
	go func() {
		svc.SetChannelValue(1, 1, 5)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("SetChannelValue blocked with a ticker reset already pending")
	}

	if got := len(svc.resetTickerChan); got != 1 {
		t.Fatalf("pending ticker resets = %d, want 1", got)
	}
}

func TestForceImmediateTransmissionFromIdleQueuesTickerReset(t *testing.T) {
	svc := NewService(Config{Enabled: false, RefreshRateHz: 100, IdleRateHz: 2})

	svc.ForceImmediateTransmission() // straight from idle, no SetChannelValue first
	if got := len(svc.resetTickerChan); got != 1 {
		t.Fatalf("ForceImmediateTransmission from idle queued %d ticker resets, want 1", got)
	}
	<-svc.resetTickerChan

	svc.ForceImmediateTransmission() // already high
	if got := len(svc.resetTickerChan); got != 0 {
		t.Fatalf("ForceImmediateTransmission at high rate queued %d ticker resets, want 0", got)
	}
}

// Every public path that can change output must wake the send loop from idle,
// not only the two paths tested above. The two Clear cases need an override to
// exist first; it is written straight into the map so the service stays idle.
func TestEveryEntryPointWakesLoopFromIdle(t *testing.T) {
	cases := []struct {
		name    string
		trigger func(*Service)
	}{
		{"SetChannelValue", func(s *Service) { s.SetChannelValue(1, 1, 10) }},
		{"SetChannelOverride", func(s *Service) { s.SetChannelOverride(1, 1, 10) }},
		{"SetAllChannels", func(s *Service) { s.SetAllChannels(1, []byte{1, 2, 3}) }},
		{"TriggerChangeDetection", func(s *Service) { s.TriggerChangeDetection() }},
		{"ForceImmediateTransmission", func(s *Service) { s.ForceImmediateTransmission() }},
		{"FadeToBlack", func(s *Service) { s.FadeToBlack() }},
		{"ClearChannelOverride", func(s *Service) {
			s.channelOverrides["1:1"] = 10
			s.ClearChannelOverride(1, 1)
		}},
		{"ClearAllOverrides", func(s *Service) {
			s.channelOverrides["1:1"] = 10
			s.ClearAllOverrides()
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := NewService(Config{Enabled: false, RefreshRateHz: 100, IdleRateHz: 2, HighRateDuration: 40 * time.Millisecond})
			tc.trigger(svc)
			if got := len(svc.resetTickerChan); got != 1 {
				t.Fatalf("%s from idle queued %d ticker resets, want 1", tc.name, got)
			}
		})
	}
}

func TestFirstChangeAfterIdleIsSentAtHighRate(t *testing.T) {
	listener, port := listenLoopback(t)

	cfg := Config{
		Enabled:          true,
		BroadcastAddr:    "127.0.0.1",
		Port:             port,
		RefreshRateHz:    100,
		IdleRateHz:       2,
		HighRateDuration: 40 * time.Millisecond,
	}
	svc := NewService(cfg)
	if err := svc.Initialize(); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	defer svc.Stop()

	// Wake the service, then wait for it to drop back to idle rate.
	svc.SetChannelValue(1, 1, 1)
	deadline := time.Now().Add(2 * time.Second)
	for svc.IsActive() || svc.GetCurrentRate() != cfg.IdleRateHz {
		if time.Now().After(deadline) {
			t.Fatal("service never dropped to idle rate")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Line up with the idle ticker so the next idle send is far away. Empty the
	// socket of earlier packets, then wait for one idle send. A change made
	// shortly after it has the next idle send half a second off, so only the
	// wake fix can get it out inside wakeLimit. Without this the old code
	// could pass whenever an idle send happened to land close to the change.
	buf := make([]byte, 2048)
	for {
		if err := listener.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
			t.Fatalf("SetReadDeadline: %v", err)
		}
		if _, _, err := listener.ReadFromUDP(buf); err != nil {
			break
		}
	}
	if err := listener.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	if _, _, err := listener.ReadFromUDP(buf); err != nil {
		t.Fatalf("no idle send seen: %v", err)
	}
	time.Sleep(100 * time.Millisecond)

	const wakeLimit = 150 * time.Millisecond
	idleInterval := time.Second / time.Duration(cfg.IdleRateHz)

	start := time.Now()
	svc.SetChannelValue(1, 1, 77)
	if err := listener.SetReadDeadline(start.Add(wakeLimit)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}

	for {
		n, _, err := listener.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("channel change not transmitted within %v of the change (idle interval is %v): %v", wakeLimit, idleInterval, err)
		}
		// DMX data starts at byte 18, so buf[18] is channel 1. Earlier wake
		// packets carry the value 1.
		if n >= 18+512 && buf[18] == 77 {
			t.Logf("channel change sent %v after the change", time.Since(start))
			return
		}
	}
}
