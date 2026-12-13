package deej

import (
	"errors"
	"testing"
	"time"

	"go.uber.org/zap"
)

func TestSliderMoveReappliesAfterSessionRefresh(t *testing.T) {
	stale := &testSession{key: masterSessionName, setError: errors.New("device changed")}
	replacement := &testSession{key: masterSessionName}
	finder := &testSessionFinder{results: [][]Session{{stale}, {replacement}}}
	mapping := newSliderMap()
	mapping.set(0, []string{masterSessionName})
	logger := zap.NewNop().Sugar()
	m, err := newSessionMap(&Deej{config: &CanonicalConfig{SliderMapping: mapping}}, logger, finder)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.getAndAddSessions(); err != nil {
		t.Fatal(err)
	}
	m.handleSliderMoveEvent(SliderMoveEvent{0, 0.6})
	if !stale.released || replacement.volume != 0.6 {
		t.Fatalf("old session released = %v, new volume = %v", stale.released, replacement.volume)
	}
}

func TestPendingVolumeSurvivesUnavailableAudio(t *testing.T) {
	replacement := &testSession{key: masterSessionName}
	finder := &testSessionFinder{results: [][]Session{nil, {replacement}}}
	mapping := newSliderMap()
	mapping.set(0, []string{masterSessionName})
	m, err := newSessionMap(&Deej{config: &CanonicalConfig{SliderMapping: mapping}}, zap.NewNop().Sugar(), finder)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.getAndAddSessions(); err != nil {
		t.Fatal(err)
	}
	m.handleSliderMoveEvent(SliderMoveEvent{0, 0.6})
	m.lastSessionRefresh = time.Now().Add(-minTimeBetweenSessionRefreshes)
	m.retryPendingVolumes()
	if replacement.volume != 0.6 || len(m.pendingVolumes) != 0 {
		t.Fatalf("recovered volume = %v, outstanding = %v", replacement.volume, m.pendingVolumes)
	}
}

func TestUnmappedSliderExclusions(t *testing.T) {
	skipped := &testSession{key: "discord.exe"}
	other := &testSession{key: "chrome.exe"}
	mapping := newSliderMap()
	mapping.set(0, []string{"deej.unmapped", "!DISCORD.EXE"})
	logger := zap.NewNop().Sugar()
	finder := &testSessionFinder{results: [][]Session{{skipped, other}}}
	m, err := newSessionMap(&Deej{config: &CanonicalConfig{SliderMapping: mapping}}, logger, finder)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.getAndAddSessions(); err != nil {
		t.Fatal(err)
	}
	m.handleSliderMoveEvent(SliderMoveEvent{0, 0.6})
	if skipped.volume != 0 || other.volume != 0.6 {
		t.Fatalf("unexpected volumes: excluded = %v, other = %v", skipped.volume, other.volume)
	}
}

type testSession struct {
	key      string
	volume   float32
	setError error
	released bool
}

func (s *testSession) Key() string        { return s.key }
func (s *testSession) GetVolume() float32 { return s.volume }
func (s *testSession) Release()           { s.released = true }
func (s *testSession) SetVolume(volume float32) error {
	if s.setError != nil {
		return s.setError
	}
	s.volume = volume
	return nil
}

type testSessionFinder struct {
	results [][]Session
}

func (f *testSessionFinder) GetAllSessions() ([]Session, error) {
	if len(f.results) == 0 {
		return nil, errors.New("no more discovery results")
	}
	sessions := f.results[0]
	f.results = f.results[1:]
	return sessions, nil
}

func (f *testSessionFinder) Release() error { return nil }
