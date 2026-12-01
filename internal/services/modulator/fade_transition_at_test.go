package modulator

import (
	"testing"
	"time"
)

// newWaveformActiveEffectForFadeTest builds a waveform ActiveEffect. isCompleteAt
// dereferences a.Effect, so the Effect is never left nil.
func newWaveformActiveEffectForFadeTest() *ActiveEffect {
	return NewActiveEffect(NewEffect(EffectTypeWaveform, PriorityUserDefault))
}

// TestActiveEffect_WallClockWrappersSnapCompletedSCurveFade pins go#99 through the
// exported wall-clock API: a completed S_CURVE fade to 0 must read exactly 0 (not
// ApplyEasing(1, S_CURVE)'s 0.669 remainder) and retire the effect.
func TestActiveEffect_WallClockWrappersSnapCompletedSCurveFade(t *testing.T) {
	a := newWaveformActiveEffectForFadeTest()
	a.Intensity = 100
	a.IntensityFade = &FadeTransition{
		StartValue: 100,
		EndValue:   0,
		Duration:   time.Second,
		StartTime:  time.Now().Add(-2 * time.Second),
		EasingType: EasingSCurve,
	}

	if got := a.GetCurrentIntensity(); got != 0 {
		t.Fatalf("GetCurrentIntensity() = %v, want exactly 0", got)
	}

	a.UpdateIntensityFromFade()

	if a.Intensity != 0 {
		t.Errorf("Intensity = %v, want exactly 0", a.Intensity)
	}
	if a.IntensityFade != nil {
		t.Errorf("IntensityFade = %+v, want nil", a.IntensityFade)
	}
	if !a.IsComplete() {
		t.Errorf("IsComplete() = false, want true")
	}
}

// TestFadeTransition_ValueAndCompletionAt checks the time-parameterised
// FadeTransition reads, including the exact EndValue snap on completion.
func TestFadeTransition_ValueAndCompletionAt(t *testing.T) {
	start := time.Now()

	tests := []struct {
		name         string
		startValue   float64
		endValue     float64
		easing       EasingType
		duration     time.Duration
		now          time.Time
		check        func(v float64) bool
		wantDesc     string
		wantComplete bool
		wantProgress float64 // checked when checkProg is true
		checkProg    bool
	}{
		{
			name: "before start", startValue: 100, endValue: 0, easing: EasingLinear,
			duration: time.Second, now: start.Add(-time.Millisecond),
			check: func(v float64) bool { return v == 100 }, wantDesc: "== 100",
			wantComplete: false, wantProgress: 0, checkProg: true,
		},
		{
			name: "mid", startValue: 100, endValue: 0, easing: EasingLinear,
			duration: time.Second, now: start.Add(500 * time.Millisecond),
			check: func(v float64) bool { return v > 50-1e-9 && v < 50+1e-9 }, wantDesc: "== 50 (±1e-9)",
			wantComplete: false,
		},
		{
			name: "end-1ns", startValue: 100, endValue: 0, easing: EasingLinear,
			duration: time.Second, now: start.Add(time.Second - time.Nanosecond),
			check: func(v float64) bool { return v > 0 }, wantDesc: "> 0",
			wantComplete: false,
		},
		{
			name: "at end", startValue: 100, endValue: 0, easing: EasingLinear,
			duration: time.Second, now: start.Add(time.Second),
			check: func(v float64) bool { return v == 0 }, wantDesc: "== 0 exactly",
			wantComplete: true,
		},
		{
			name: "past end", startValue: 100, endValue: 0, easing: EasingLinear,
			duration: time.Second, now: start.Add(2 * time.Second),
			check: func(v float64) bool { return v == 0 }, wantDesc: "== 0 exactly",
			wantComplete: true, wantProgress: 1, checkProg: true,
		},
		{
			name: "scurve to 0", startValue: 100, endValue: 0, easing: EasingSCurve,
			duration: time.Second, now: start.Add(time.Second),
			check: func(v float64) bool { return v == 0 }, wantDesc: "== 0 exactly",
			wantComplete: true,
		},
		{
			name: "scurve to 100", startValue: 37.3, endValue: 100, easing: EasingSCurve,
			duration: time.Second, now: start.Add(time.Second),
			check: func(v float64) bool { return v == 100 }, wantDesc: "== 100 exactly",
			wantComplete: true,
		},
		{
			name: "zero duration", startValue: 100, endValue: 200, easing: EasingLinear,
			duration: 0, now: start,
			check: func(v float64) bool { return v == 200 }, wantDesc: "== 200",
			wantComplete: true, wantProgress: 1, checkProg: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &FadeTransition{
				StartValue: tt.startValue,
				EndValue:   tt.endValue,
				Duration:   tt.duration,
				StartTime:  start,
				EasingType: tt.easing,
			}
			if got := f.valueAt(tt.now); !tt.check(got) {
				t.Errorf("valueAt() = %v, want %s", got, tt.wantDesc)
			}
			if got := f.isCompleteAt(tt.now); got != tt.wantComplete {
				t.Errorf("isCompleteAt() = %v, want %v", got, tt.wantComplete)
			}
			if tt.checkProg {
				if got := f.progressAt(tt.now); got != tt.wantProgress {
					t.Errorf("progressAt() = %v, want %v", got, tt.wantProgress)
				}
			}
		})
	}
}

// TestActiveEffect_UpdateIntensityFromFadeAt checks that the intensity update
// uses only the supplied tick time and snaps to EndValue on completion. The
// fade is rewound so the wall clock is 9s past its end: any wall-clock read
// would see a completed fade.
func TestActiveEffect_UpdateIntensityFromFadeAt(t *testing.T) {
	newEffect := func(startValue, endValue float64, easing EasingType) (*ActiveEffect, time.Time) {
		a := newWaveformActiveEffectForFadeTest()
		start := time.Now().Add(-10 * time.Second)
		a.Intensity = startValue
		a.IntensityFade = &FadeTransition{
			StartValue: startValue,
			EndValue:   endValue,
			Duration:   time.Second,
			StartTime:  start,
			EasingType: easing,
		}
		return a, start
	}

	t.Run("(a) linear just before end stays fading", func(t *testing.T) {
		a, start := newEffect(100, 0, EasingLinear)
		now := start.Add(time.Second - time.Millisecond)
		a.updateIntensityFromFadeAt(now)
		if a.IntensityFade == nil {
			t.Fatalf("IntensityFade = nil, want still attached")
		}
		if !(a.Intensity > 0 && a.Intensity < 1) {
			t.Errorf("Intensity = %v, want 0 < Intensity < 1", a.Intensity)
		}
		if a.isCompleteAt(now) {
			t.Errorf("isCompleteAt() = true, want false")
		}
	})

	t.Run("(b) linear at end completes", func(t *testing.T) {
		a, start := newEffect(100, 0, EasingLinear)
		now := start.Add(time.Second)
		a.updateIntensityFromFadeAt(now)
		if a.Intensity != 0 {
			t.Errorf("Intensity = %v, want exactly 0", a.Intensity)
		}
		if a.IntensityFade != nil {
			t.Errorf("IntensityFade = %+v, want nil", a.IntensityFade)
		}
		if !a.isCompleteAt(now) {
			t.Errorf("isCompleteAt() = false, want true")
		}
	})

	t.Run("(c) scurve to 0 snaps and retires", func(t *testing.T) {
		a, start := newEffect(100, 0, EasingSCurve)
		now := start.Add(time.Second)
		a.updateIntensityFromFadeAt(now)
		if a.Intensity != 0 {
			t.Errorf("Intensity = %v, want exactly 0", a.Intensity)
		}
		if !a.isCompleteAt(now) {
			t.Errorf("isCompleteAt() = false, want true")
		}
	})

	t.Run("(d) scurve to 100 snaps", func(t *testing.T) {
		a, start := newEffect(37.3, 100, EasingSCurve)
		now := start.Add(time.Second)
		a.updateIntensityFromFadeAt(now)
		if a.Intensity != 100 {
			t.Errorf("Intensity = %v, want exactly 100", a.Intensity)
		}
		if a.IntensityFade != nil {
			t.Errorf("IntensityFade = %+v, want nil", a.IntensityFade)
		}
	})
}

// TestActiveEffect_IsCompleteAt_UsesTickTimeForFades checks that isCompleteAt
// judges an attached OutputFade/IntensityFade at the tick time, not the wall
// clock (which is 9s past the fade's end).
func TestActiveEffect_IsCompleteAt_UsesTickTimeForFades(t *testing.T) {
	newFade := func(start time.Time) *FadeTransition {
		return &FadeTransition{
			StartValue: 100,
			EndValue:   0,
			Duration:   time.Second,
			StartTime:  start,
			EasingType: EasingLinear,
		}
	}

	t.Run("IntensityFade", func(t *testing.T) {
		a := newWaveformActiveEffectForFadeTest()
		start := time.Now().Add(-10 * time.Second)
		a.Intensity = 100
		a.IntensityFade = newFade(start)
		if a.isCompleteAt(start.Add(time.Second - time.Millisecond)) {
			t.Errorf("isCompleteAt(end-1ms) = true, want false")
		}
		if !a.isCompleteAt(start.Add(time.Second)) {
			t.Errorf("isCompleteAt(end) = false, want true")
		}
	})

	t.Run("OutputFade", func(t *testing.T) {
		a := newWaveformActiveEffectForFadeTest()
		start := time.Now().Add(-10 * time.Second)
		a.Intensity = 100
		a.IntensityFade = nil
		a.OutputFade = newFade(start)
		if a.isCompleteAt(start.Add(time.Second - time.Millisecond)) {
			t.Errorf("isCompleteAt(end-1ms) = true, want false")
		}
		if !a.isCompleteAt(start.Add(time.Second)) {
			t.Errorf("isCompleteAt(end) = false, want true")
		}
	})
}
