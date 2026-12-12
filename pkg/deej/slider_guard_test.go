package deej

import (
	"testing"
	"time"

	"go.uber.org/zap"
)

type guardHarness struct {
	t      *testing.T
	sio    *SerialIO
	events chan SliderMoveEvent
	now    time.Time
}

func newGuardHarness(t *testing.T) *guardHarness {
	cfg := &CanonicalConfig{
		NoiseReductionLevel:    "high",
		VolumeJumpGuardPercent: defaultVolumeJumpGuardPercent,
		VolumeJumpGuardHold:    defaultVolumeJumpGuardHoldMs * time.Millisecond,
	}
	events := make(chan SliderMoveEvent, 1000)
	sio := &SerialIO{
		deej:                &Deej{config: cfg},
		logger:              zap.NewNop().Sugar(),
		sliderMoveConsumers: []chan SliderMoveEvent{events},
	}
	return &guardHarness{t: t, sio: sio, events: events, now: time.Unix(1000, 0)}
}

// feed sends a line, advancing the clock 10 ms (the sketch's rate)
func (h *guardHarness) feed(lines ...string) {
	for _, l := range lines {
		h.now = h.now.Add(10 * time.Millisecond)
		h.sio.handleLineAt(h.sio.logger, l+"\r\n", h.now)
	}
}

func (h *guardHarness) repeat(line string, n int) {
	for i := 0; i < n; i++ {
		h.feed(line)
	}
}

// drain returns the last applied value per slider since the previous drain
func (h *guardHarness) drain() map[int]float32 {
	got := map[int]float32{}
	for {
		select {
		case e := <-h.events:
			got[e.SliderID] = e.PercentValue
		default:
			return got
		}
	}
}

// discord at 100%, master at ~30% (the user's layout: slider 0 discord, 1 master)
func settled(t *testing.T) *guardHarness {
	h := newGuardHarness(t)
	h.repeat("1023|307", 15)
	got := h.drain()
	if got[0] != 1.0 || got[1] != 0.3 {
		t.Fatalf("startup values = %v, want discord 1.0 master 0.3", got)
	}
	return h
}

func TestGluedLineWithExtraSliderIsIgnored(t *testing.T) {
	h := settled(t)
	// "1023|307" + "1023|307" with "307\r\n" lost: master would get discord's 100%
	h.feed("1023|1023|307")
	h.repeat("1023|307", 5)
	if got := h.drain(); len(got) != 0 {
		t.Fatalf("glued line moved volumes: %v", got)
	}
	if h.sio.lastKnownNumSliders != 2 {
		t.Fatalf("slider count changed to %d", h.sio.lastKnownNumSliders)
	}
}

func TestOutOfRangeValueIsIgnored(t *testing.T) {
	h := settled(t)
	h.feed("1023|3920", "1023|307")
	if got := h.drain(); len(got) != 0 {
		t.Fatalf("out-of-range line moved volumes: %v", got)
	}
}

func TestOneLineSpikeIsIgnored(t *testing.T) {
	h := settled(t)
	// right count, plausible values: only the jump guard can catch this
	h.feed("1023|1023", "1023|1023", "1023|307")
	h.repeat("1023|307", 50)
	if got := h.drain(); len(got) != 0 {
		t.Fatalf("brief spike moved master: %v", got)
	}
	if h.sio.guard.suppressed != 1 {
		t.Fatalf("suppressed = %d, want 1", h.sio.guard.suppressed)
	}
}

func TestHandMovementPassesStraightThrough(t *testing.T) {
	h := settled(t)
	// push master from 30% to 90% over ~200 ms: 3% steps every 10 ms
	// (some 3% steps are under noise_reduction: high's threshold, so not every
	// line moves the volume; what matters is that the guard never holds one)
	moves := 0
	for v := 338; v <= 921; v += 31 {
		h.feed("1023|" + itoa(v))
		if !h.sio.guard.holdSince[1].IsZero() {
			t.Fatalf("value %d was held back", v)
		}
		moves += len(h.drain())
	}
	if moves < 8 || h.sio.currentSliderPercentValues[1] < 0.8 {
		t.Fatalf("moves = %d, master = %v; want steady movement up past 0.8", moves, h.sio.currentSliderPercentValues[1])
	}
}

func TestFastFlickIsAppliedAfterHold(t *testing.T) {
	h := settled(t)
	h.feed("1023|921") // 30% -> 90% in one line
	if got := h.drain(); len(got) != 0 {
		t.Fatalf("flick applied without a hold: %v", got)
	}
	h.repeat("1023|921", 28) // 290 ms in total: still held
	if got := h.drain(); len(got) != 0 {
		t.Fatalf("flick applied before 300 ms: %v", got)
	}
	h.repeat("1023|921", 2)
	if got := h.drain(); got[1] != 0.9 {
		t.Fatalf("flick not applied after 300 ms: %v", got)
	}
}

func TestDropIsImmediate(t *testing.T) {
	h := settled(t)
	h.feed("1023|0")
	if got := h.drain(); got[1] != 0 {
		t.Fatalf("drop to 0 not applied at once: %v", got)
	}
}

func TestRealSliderCountChangeIsAdopted(t *testing.T) {
	h := settled(t)
	h.repeat("1023|307|512", sliderCountConfirmLines)
	if h.sio.lastKnownNumSliders != 3 {
		t.Fatalf("slider count = %d, want 3", h.sio.lastKnownNumSliders)
	}
	if got := h.drain(); got[2] != 0.5 {
		t.Fatalf("new slider not applied: %v", got)
	}
}

func TestGuardOff(t *testing.T) {
	h := settled(t)
	h.sio.deej.config.VolumeJumpGuardPercent = 0
	h.feed("1023|1023")
	if got := h.drain(); got[1] != 1.0 {
		t.Fatalf("guard off but jump held: %v", got)
	}
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	s := ""
	for ; v > 0; v /= 10 {
		s = string(rune('0'+v%10)) + s
	}
	return s
}
