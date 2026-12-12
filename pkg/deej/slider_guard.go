package deej

import (
	"time"

	"go.uber.org/zap"
)

// sliderGuard keeps damaged serial lines and one-off glitches from moving the volume.
//
//   - A new slider count is only adopted after sliderCountConfirmLines lines in a row
//     report it, so one damaged line can't reset every slider.
//   - A volume jump UP by more than volume_jump_guard_percent (default 10) since the
//     last applied value is held back. It is applied only once the slider has kept
//     reporting a value that high for volume_jump_guard_ms (default 300). A glitch lasts
//     one line (10 ms), so it is never applied, while a hand moving a slider produces
//     many small steps that pass straight through. Only a very fast flick gets held,
//     and only for that moment. Going down is never held, because quieter is safe.
//
// Everything runs on the goroutine that calls handleLine, so no locking is needed.
type sliderGuard struct {
	candidateNumSliders int
	candidateLines      int

	holdSince []time.Time
	holdPeak  []float32

	// counted between stats log lines
	rejected       int
	suppressed     int
	droppedPending int64
	lastStats      time.Time
}

const (
	sliderCountConfirmLines = 10 // ~100 ms at the sketch's 10 ms rate
	guardStatsInterval      = time.Minute

	defaultVolumeJumpGuardPercent = 10
	defaultVolumeJumpGuardHoldMs  = 300
)

// acceptSliderCount reports whether a line with numSliders values may be used.
func (g *sliderGuard) acceptSliderCount(numSliders, known int) bool {
	if numSliders == known {
		g.candidateLines = 0
		return true
	}
	if numSliders != g.candidateNumSliders {
		g.candidateNumSliders = numSliders
		g.candidateLines = 0
	}
	g.candidateLines++
	if g.candidateLines < sliderCountConfirmLines {
		return false
	}
	g.candidateLines = 0
	return true
}

func (g *sliderGuard) resetHolds(numSliders int) {
	g.holdSince = make([]time.Time, numSliders)
	g.holdPeak = make([]float32, numSliders)
}

// allowVolume reports whether value may be applied to a slider whose applied
// value is current (-1 = none yet, which is always allowed).
func (g *sliderGuard) allowVolume(logger *zap.SugaredLogger, idx int, current, value float32,
	now time.Time, thresholdPercent int, hold time.Duration) bool {

	if thresholdPercent <= 0 || current < 0 || idx >= len(g.holdSince) {
		return true
	}

	if value-current <= float32(thresholdPercent)/100 {
		// back to normal, or never jumped: a hold that ends this way was a glitch
		if !g.holdSince[idx].IsZero() {
			g.suppressed++
			logger.Infow("Ignored a brief volume jump",
				"slider", idx,
				"from", current,
				"to", g.holdPeak[idx],
				"lasted", now.Sub(g.holdSince[idx]).Round(time.Millisecond).String())
			g.holdSince[idx] = time.Time{}
		}
		return true
	}

	if g.holdSince[idx].IsZero() {
		g.holdSince[idx] = now
		g.holdPeak[idx] = value
		return false
	}
	if value > g.holdPeak[idx] {
		g.holdPeak[idx] = value
	}
	if now.Sub(g.holdSince[idx]) < hold {
		return false
	}

	g.holdSince[idx] = time.Time{}
	return true
}

// logStats logs how many lines were thrown away, at most once a minute and
// only when there is something to report.
func (g *sliderGuard) logStats(logger *zap.SugaredLogger, now time.Time, dropped int64) {
	if g.lastStats.IsZero() {
		g.lastStats = now
	}
	g.droppedPending += dropped
	if now.Sub(g.lastStats) < guardStatsInterval {
		return
	}
	if g.rejected > 0 || g.droppedPending > 0 || g.suppressed > 0 {
		logger.Infow("Serial line guard",
			"badLines", g.rejected,
			"glitchesIgnored", g.suppressed,
			"linesDroppedWhileBusy", g.droppedPending,
			"per", guardStatsInterval.String())
	}
	g.rejected, g.suppressed, g.droppedPending = 0, 0, 0
	g.lastStats = now
}
