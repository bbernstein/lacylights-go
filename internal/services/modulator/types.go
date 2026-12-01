// Package modulator provides a unified modulation engine for DMX channel control.
// It replaces the fade engine with a priority-based effect system where everything
// (crossfades, waveforms, static looks, system controls) is treated as an effect.
package modulator

import (
	"time"
)

// ChannelKey uniquely identifies a DMX channel across universes.
type ChannelKey struct {
	Universe int
	Channel  int
}

// ChannelState tracks the current value of a channel and its source.
type ChannelState struct {
	Value           int
	OwnerEffectID   string
	CompositionMode CompositionMode
}

// FadeTransition represents an ongoing intensity or parameter fade.
type FadeTransition struct {
	StartValue  float64
	EndValue    float64
	Duration    time.Duration
	StartTime   time.Time
	EasingType  EasingType
}

// CurrentValue calculates the current interpolated value of the fade.
func (f *FadeTransition) CurrentValue() float64 {
	return f.valueAt(time.Now())
}

// IsComplete returns true if the fade has finished.
func (f *FadeTransition) IsComplete() bool {
	return f.isCompleteAt(time.Now())
}

// Progress returns the current progress of the fade (0-1).
func (f *FadeTransition) Progress() float64 {
	return f.progressAt(time.Now())
}

// isCompleteAt reports whether the fade has finished as of now. A fade with no
// duration is complete immediately.
func (f *FadeTransition) isCompleteAt(now time.Time) bool {
	return f.Duration <= 0 || now.Sub(f.StartTime) >= f.Duration
}

// progressAt returns the fade's linear progress (0-1) as of now. A StartTime
// after now gives 0; a fade with no duration is at 1.
func (f *FadeTransition) progressAt(now time.Time) float64 {
	if f.Duration <= 0 {
		return 1
	}
	return clampFloat(now.Sub(f.StartTime).Seconds()/f.Duration.Seconds(), 0, 1)
}

// valueAt returns the fade's eased value as of now. Whenever the fade is
// complete it returns exactly EndValue (go#99): some easings do not end at
// exactly 1 (S_CURVE's ApplyEasing(1) leaves 0.669 of a 100→0 fade), and a
// completed fade must land on its target so a fade to 0 can retire its effect.
// Callers pass one tick timestamp so the value and completion agree.
func (f *FadeTransition) valueAt(now time.Time) float64 {
	if f.isCompleteAt(now) {
		return f.EndValue
	}
	easedProgress := ApplyEasing(f.progressAt(now), f.EasingType)
	return f.StartValue + (f.EndValue-f.StartValue)*easedProgress
}

// clamp restricts a value to the range [min, max].
func clamp(value, min, max int) int {
	if value < min {
		return min
	}
	if value > max {
		return max
	}
	return value
}

// clampFloat restricts a float value to the range [min, max].
func clampFloat(value, min, max float64) float64 {
	if value < min {
		return min
	}
	if value > max {
		return max
	}
	return value
}

// lerp performs linear interpolation between two values.
func lerp(start, end, t float64) float64 {
	return start + (end-start)*t
}
