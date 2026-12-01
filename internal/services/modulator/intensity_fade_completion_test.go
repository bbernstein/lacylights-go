package modulator

import (
	"testing"
	"time"
)

// These tests pin go#99: every effect fade read in an update tick (intensity,
// blend factor, output contribution) must be evaluated at the tick's timestamp,
// not at a fresh wall-clock sample. Each test rewinds the fade under test far
// into the past, so any code path that consults the wall clock sees the fade as
// already finished, and then drives ticks deterministically with
// processModulationAt. The engine's update loop is never started.

// rewindFade moves the StartTime of the fade selected by pick (on the active
// effect with the given ID) far into the past and returns it, so ticks can be
// stamped relative to it.
func rewindFade(t *testing.T, engine *Engine, effectID string, pick func(*ActiveEffect) *FadeTransition) time.Time {
	t.Helper()
	engine.mu.Lock()
	defer engine.mu.Unlock()
	for _, active := range engine.activeEffects {
		if active.Effect.ID != effectID {
			continue
		}
		fade := pick(active)
		if fade == nil {
			t.Fatalf("effect %q has no fade to rewind", effectID)
		}
		start := time.Now().Add(-10 * fade.Duration)
		fade.StartTime = start
		return start
	}
	t.Fatalf("effect %q is not active", effectID)
	return time.Time{}
}

// startHold returns an engine whose universe-1 channel 1 is held at 200 by a
// long "hold" crossfade.
//
// The hold works because every tick in these tests is stamped about 10s before
// the hold's real StartTime (the fade under test is rewound by 10 durations of
// 1s). The hold's progress therefore clamps to 0 and it outputs its FromValues,
// which equal 200 (captured from DMX). Never rewind the hold.
func startHold(t *testing.T) (*Engine, func(int) byte) {
	t.Helper()
	engine, dmxService := createTestModulatorEngine()
	dmxService.SetChannelValue(1, 1, 200)
	engine.FadeToLook([]LookChannel{{Universe: 1, Channel: 1, Value: 200}}, time.Hour, "hold", EasingLinear)
	get := func(ch int) byte { return dmxService.GetChannelValue(1, ch) }
	return engine, get
}

// addTestWaveform adds a sine waveform effect on universe 1 with the given
// amplitude and offset. With amplitude 0 its output is the constant offset.
func addTestWaveform(engine *Engine, priority EffectPriority, amplitude, offset float64, channels ...int) *ActiveEffect {
	effect := NewEffect(EffectTypeWaveform, priority)
	effect.Waveform = WaveformSine
	effect.Amplitude = amplitude
	effect.Offset = offset
	for _, ch := range channels {
		effect.TargetChannels = append(effect.TargetChannels, EffectChannel{Universe: 1, Channel: ch})
	}
	return engine.AddEffect(effect)
}

func pickIntensityFade(a *ActiveEffect) *FadeTransition { return a.IntensityFade }
func pickOutputFade(a *ActiveEffect) *FadeTransition    { return a.OutputFade }
func pickBlendFade(a *ActiveEffect) *FadeTransition     { return a.BlendFade }

// findActive returns the active effect with the given ID (caller holds engine.mu).
func findActive(t *testing.T, engine *Engine, effectID string) *ActiveEffect {
	t.Helper()
	for _, active := range engine.activeEffects {
		if active.Effect.ID == effectID {
			return active
		}
	}
	t.Fatalf("effect %q is not active", effectID)
	return nil
}

func TestReleaseBlackout_FadeCompletesOnTickTimestamp(t *testing.T) {
	dur := time.Second
	engine, get := startHold(t)
	engine.ActivateBlackout(0)
	engine.ReleaseBlackout(1)
	start := rewindFade(t, engine, SystemBlackoutEffectID, pickIntensityFade)
	end := start.Add(dur)

	engine.processModulationAt(end.Add(-time.Millisecond))
	if got := get(1); got != 199 {
		t.Errorf("end-1ms: channel 1 = %d, want 199", got)
	}
	if !engine.IsBlackoutActive() {
		t.Errorf("end-1ms: IsBlackoutActive() = false, want true")
	}
	if got := activeEffectCount(engine); got != 2 {
		t.Errorf("end-1ms: active effects = %d, want 2", got)
	}

	engine.processModulationAt(end)
	if got := get(1); got != 200 {
		t.Errorf("end: channel 1 = %d, want 200", got)
	}
	if engine.IsBlackoutActive() {
		t.Errorf("end: IsBlackoutActive() = true, want false")
	}
	if engine.HasSystemEffect(SystemBlackoutEffectID) {
		t.Errorf("end: blackout effect still present, want retired")
	}
	if got := activeEffectCount(engine); got != 1 {
		t.Errorf("end: active effects = %d, want 1", got)
	}
}

func TestStopWaveform_IntensityFadeRetiresAtEndTick(t *testing.T) {
	for _, easing := range []EasingType{EasingLinear, EasingSCurve} {
		t.Run(string(easing), func(t *testing.T) {
			dur := time.Second
			engine, dmxService := createTestModulatorEngine()
			get := func(ch int) byte { return dmxService.GetChannelValue(1, ch) }
			active := addTestWaveform(engine, NewEffectPriority(PriorityBandUser, 50), 0, 50, 1)
			engine.mu.Lock()
			active.FadeIntensityTo(0, dur, easing)
			engine.mu.Unlock()
			start := rewindFade(t, engine, active.Effect.ID, pickIntensityFade)
			end := start.Add(dur)

			engine.processModulationAt(end.Add(-time.Millisecond))
			if got := activeEffectCount(engine); got != 1 {
				t.Errorf("end-1ms: active effects = %d, want 1", got)
			}

			engine.processModulationAt(end)
			if got := activeEffectCount(engine); got != 0 {
				t.Errorf("end: active effects = %d, want 0 (waveform retired)", got)
			}

			dmxService.SetChannelValue(1, 1, 0)
			engine.processModulationAt(end.Add(time.Millisecond))
			if got := get(1); got != 0 {
				t.Errorf("end+1ms: channel 1 = %d, want 0 (nothing writes it)", got)
			}
		})
	}
}

func TestWaveformOutputFade_UsesTickTimestampAndRetires(t *testing.T) {
	for _, easing := range []EasingType{EasingLinear, EasingSCurve} {
		t.Run(string(easing), func(t *testing.T) {
			dur := time.Second
			engine, get := startHold(t)
			active := addTestWaveform(engine, NewEffectPriority(PriorityBandCue, 60), 0, 0, 1)
			engine.mu.Lock()
			active.FadeOutputTo(0, dur, easing)
			engine.mu.Unlock()
			start := rewindFade(t, engine, active.Effect.ID, pickOutputFade)
			end := start.Add(dur)

			if easing == EasingLinear {
				engine.processModulationAt(start.Add(500 * time.Millisecond))
				if got := get(1); got != 100 {
					t.Errorf("mid: channel 1 = %d, want 100", got)
				}
				if got := activeEffectCount(engine); got != 2 {
					t.Errorf("mid: active effects = %d, want 2", got)
				}
			}

			engine.processModulationAt(end.Add(-time.Millisecond))
			if got := activeEffectCount(engine); got != 2 {
				t.Errorf("end-1ms: active effects = %d, want 2", got)
			}

			engine.processModulationAt(end)
			if got := get(1); got != 200 {
				t.Errorf("end: channel 1 = %d, want exactly 200", got)
			}
			if got := activeEffectCount(engine); got != 1 {
				t.Errorf("end: active effects = %d, want 1 (waveform retired)", got)
			}
		})
	}
}

func TestBlackoutFadeIn_UsesTickTimestamp(t *testing.T) {
	engine, get := startHold(t)
	engine.ActivateBlackout(1)
	start := rewindFade(t, engine, SystemBlackoutEffectID, pickIntensityFade)

	engine.processModulationAt(start.Add(500 * time.Millisecond))
	if got := get(1); got != 100 {
		t.Errorf("mid: channel 1 = %d, want 100", got)
	}
	engine.mu.RLock()
	fadeAttached := findActive(t, engine, SystemBlackoutEffectID).IntensityFade != nil
	engine.mu.RUnlock()
	if !fadeAttached {
		t.Errorf("mid: blackout IntensityFade = nil, want still attached")
	}
}

func TestBlendFadeIn_UsesTickTimestamp(t *testing.T) {
	dur := time.Second
	engine, dmxService := createTestModulatorEngine()
	get := func(ch int) byte { return dmxService.GetChannelValue(1, ch) }
	active := addTestWaveform(engine, PriorityUserDefault, 0, 100, 1, 2)
	engine.mu.Lock()
	active.FadeBlendIn(map[ChannelKey]int{{Universe: 1, Channel: 1}: 55, {Universe: 1, Channel: 2}: 55}, dur, EasingLinear)
	engine.mu.Unlock()
	start := rewindFade(t, engine, active.Effect.ID, pickBlendFade)
	end := start.Add(dur)

	engine.processModulationAt(start.Add(500 * time.Millisecond))
	if got1, got2 := get(1), get(2); got1 != 155 || got2 != 155 {
		t.Errorf("mid: channels 1,2 = %d,%d, want 155,155", got1, got2)
	}
	engine.mu.RLock()
	blending := active.BlendFade != nil
	engine.mu.RUnlock()
	if !blending {
		t.Errorf("mid: BlendFade = nil, want still attached")
	}

	engine.processModulationAt(end)
	if got1, got2 := get(1), get(2); got1 != 255 || got2 != 255 {
		t.Errorf("end: channels 1,2 = %d,%d, want 255,255", got1, got2)
	}
	engine.mu.RLock()
	blending = active.BlendFade != nil
	engine.mu.RUnlock()
	if blending {
		t.Errorf("end: BlendFade still attached, want nil")
	}
}

func TestCrossfadeAndMasterIntensity_UseTickTimestamp(t *testing.T) {
	dur := time.Second

	t.Run("crossfade", func(t *testing.T) {
		// The crossfade is the effect under test here, so rewinding it (via
		// startManualFade) is correct.
		engine, get, start := startManualFade(t, nil, []LookChannel{{Universe: 1, Channel: 1, Value: 200}}, dur, EasingLinear)
		engine.mu.Lock()
		engine.activeEffects[0].IntensityFade = &FadeTransition{
			StartValue: 100,
			EndValue:   0,
			Duration:   dur,
			StartTime:  start,
			EasingType: EasingLinear,
		}
		engine.mu.Unlock()

		engine.processModulationAt(start.Add(500 * time.Millisecond))
		if got := get(1); got != 50 {
			t.Errorf("mid: channel 1 = %d, want 50 (crossfade 100 x intensity 0.5)", got)
		}
		if got := activeEffectCount(engine); got != 1 {
			t.Errorf("mid: active effects = %d, want 1", got)
		}
	})

	t.Run("master", func(t *testing.T) {
		engine, get := startHold(t)
		engine.SetGrandMaster(0.5)
		engine.mu.Lock()
		start := time.Now().Add(-10 * dur)
		findActive(t, engine, SystemGrandMasterEffectID).IntensityFade = &FadeTransition{
			StartValue: 100,
			EndValue:   0,
			Duration:   dur,
			StartTime:  start,
			EasingType: EasingLinear,
		}
		engine.mu.Unlock()

		engine.processModulationAt(start.Add(500 * time.Millisecond))
		// multiplier = 1 + (0.5-1)*0.5 = 0.75; the hold supplies 200.
		if got := get(1); got != 150 {
			t.Errorf("mid: channel 1 = %d, want 150", got)
		}
	})
}
