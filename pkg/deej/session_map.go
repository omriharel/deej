package deej

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/omriharel/deej/pkg/deej/util"
	"go.uber.org/zap"
)

type sessionMap struct {
	deej   *Deej
	logger *zap.SugaredLogger

	// All session discovery, volume changes and release run on the audio worker.
	m       map[string][]Session
	mapping *sliderMap

	sessionFinder   SessionFinder
	refreshRequests chan struct{}
	done            chan struct{}
	releaseErr      error

	lastSessionRefresh time.Time
	lastRefreshFailed  bool
	unmappedTargets    []string
	pendingVolumes     map[int]float32
}

const (
	masterSessionName = "master" // master device volume
	systemSessionName = "system" // system sounds volume
	inputSessionName  = "mic"    // microphone input level

	// some targets need to be transformed before their correct audio sessions can be accessed.
	// this prefix identifies those targets to ensure they don't contradict with another similarly-named process
	specialTargetTransformPrefix = "deej."

	// targets the currently active window (Windows-only, experimental)
	specialTargetCurrentWindow = "current"

	// targets all currently unmapped sessions (experimental)
	specialTargetAllUnmapped = "unmapped"

	// this threshold constant assumes that re-acquiring all sessions is a kind of expensive operation,
	// and needs to be limited in some manner. this value was previously user-configurable through a config
	// key "process_refresh_frequency", but exposing this type of implementation detail seems wrong now
	minTimeBetweenSessionRefreshes = time.Second * 5

	// determines whether the map should be refreshed when a slider moves.
	// this is a bit greedy but allows us to ensure sessions are always re-acquired, which is
	// especially important for process groups (because you can have one ongoing session
	// always preventing lookup of other processes bound to its slider, which forces the user
	// to manually refresh sessions). a cleaner way to do this down the line is by registering to notifications
	// whenever a new session is added, but that's too hard to justify for how easy this solution is
	maxTimeBetweenSessionRefreshes = time.Second * 45
)

func newSessionMap(deej *Deej, logger *zap.SugaredLogger, sessionFinder SessionFinder) (*sessionMap, error) {
	logger = logger.Named("sessions")

	m := &sessionMap{
		deej:            deej,
		logger:          logger,
		m:               make(map[string][]Session),
		sessionFinder:   sessionFinder,
		pendingVolumes:  make(map[int]float32),
		refreshRequests: make(chan struct{}, 1),
		done:            make(chan struct{}),
	}

	logger.Debug("Created session map instance")

	return m, nil
}

func (m *sessionMap) release() error {
	<-m.done
	return m.releaseErr
}

// Keep the previous sessions available if discovery fails temporarily.
func (m *sessionMap) getAndAddSessions() error {
	m.lastSessionRefresh = time.Now()

	sessions, err := m.sessionFinder.GetAllSessions()
	m.lastRefreshFailed = err != nil
	if err != nil {
		m.logger.Warnw("Failed to get sessions from session finder", "error", err)
		return fmt.Errorf("get sessions from SessionFinder: %w", err)
	}

	m.clear()
	for _, session := range sessions {
		m.add(session)
	}
	m.updateMapping(m.deej.config.sliderMapping())

	keys := make([]string, 0, len(m.m))
	for key := range m.m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	m.logger.Debugw("Active audio targets", "targets", keys)

	return nil
}

func (m *sessionMap) updateMapping(mapping *sliderMap) {
	if m.mapping != mapping {
		clear(m.pendingVolumes)
	}
	m.mapping = mapping
	m.unmappedTargets = nil
	for key := range m.m {
		if !m.sessionMapped(key) {
			m.unmappedTargets = append(m.unmappedTargets, key)
		}
	}
}

func (m *sessionMap) watch() {
	configReloadedChannel := m.deej.config.SubscribeToChanges()
	sliderEventsChannel := m.deej.serial.SubscribeToSliderMoveEvents()
	var deviceChanges <-chan struct{}
	if finder, ok := m.sessionFinder.(interface{ defaultDeviceChanges() <-chan struct{} }); ok {
		deviceChanges = finder.defaultDeviceChanges()
	}

	go func() {
		defer close(m.done)
		if finder, ok := m.sessionFinder.(interface{ enterAudioThread() (func(), error) }); ok {
			leave, err := finder.enterAudioThread()
			if err != nil {
				m.logger.Warnw("Could not initialize the audio worker", "error", err)
			} else {
				defer leave()
			}
		}
		defer func() {
			m.clear()
			m.releaseErr = m.sessionFinder.Release()
		}()
		if err := m.getAndAddSessions(); err != nil {
			m.logger.Warnw("Audio is unavailable, waiting for the next scan", "error", err)
		}

		retry := time.NewTicker(minTimeBetweenSessionRefreshes)
		defer retry.Stop()
		for {
			select {
			case <-m.deej.stopChannel:
				return
			case <-configReloadedChannel:
				m.logger.Info("Detected config reload, attempting to re-acquire all audio sessions")
				m.refreshSessions(true)
			case <-deviceChanges:
				m.refreshSessions(true)
			case <-m.refreshRequests:
				m.refreshSessions(true)
			case event := <-sliderEventsChannel:
				m.handleSliderMoveEvent(event)
			case <-retry.C:
				m.retryPendingVolumes()
			}
		}
	}()
}

func (m *sessionMap) retryPendingVolumes() {
	if len(m.pendingVolumes) == 0 || !m.refreshSessions(false) {
		return
	}
	for slider, value := range m.pendingVolumes {
		targets, _ := m.mapping.get(slider)
		_, failed := m.applySliderValue(targets, value)
		if !failed && len(m.m) > 0 {
			delete(m.pendingVolumes, slider)
		}
	}
}

func (m *sessionMap) requestRefresh() {
	select {
	case m.refreshRequests <- struct{}{}:
	default:
	}
}

func (m *sessionMap) refreshSessions(force bool) bool {
	// Explicit refreshes skip the cooldown unless the last scan failed.
	if (!force || m.lastRefreshFailed) && time.Since(m.lastSessionRefresh) < minTimeBetweenSessionRefreshes {
		return false
	}

	if err := m.getAndAddSessions(); err != nil {
		m.logger.Warnw("Failed to re-acquire all audio sessions", "error", err)
		return false
	}
	m.logger.Debug("Re-acquired sessions successfully")
	return true
}

// returns true if a session is currently mapped to a slider
// special sessions (master, system, mic) and device-specific sessions always count as mapped,
// even when absent from the config. this makes sense for every current feature that uses "unmapped sessions"
func (m *sessionMap) sessionMapped(key string) bool {

	// count master/system/mic as mapped
	if key == masterSessionName || key == systemSessionName || key == inputSessionName {
		return true
	}

	// count device sessions as mapped
	for _, session := range m.m[key] {
		if endpoint, ok := session.(interface{ isEndpoint() bool }); ok && endpoint.isEndpoint() {
			return true
		}
	}

	matchFound := false

	// look through the actual mappings
	m.mapping.iterate(func(sliderIdx int, targets []string) {
		for _, target := range targets {
			target = strings.ToLower(target)
			if !m.targetHasSpecialTransform(target) && !strings.HasPrefix(target, "!") && target == key {
				matchFound = true
				return
			}
		}
	})

	return matchFound
}

func (m *sessionMap) handleSliderMoveEvent(event SliderMoveEvent) {
	if m.lastSessionRefresh.Add(maxTimeBetweenSessionRefreshes).Before(time.Now()) {
		m.logger.Debug("Stale session map detected on slider move, refreshing")
		m.refreshSessions(true)
	}

	// A slider event can arrive before the config reload notification.
	if mapping := m.deej.config.sliderMapping(); mapping != m.mapping {
		m.updateMapping(mapping)
	}
	targets, ok := m.mapping.get(event.SliderID)

	// if slider not found in config, silently ignore
	if !ok {
		return
	}

	found, failed := m.applySliderValue(targets, event.PercentValue)
	if (!found || failed) && m.refreshSessions(failed) {
		if latest, ok := m.mapping.get(event.SliderID); ok {
			_, failed = m.applySliderValue(latest, event.PercentValue)
		}
	}
	if failed || len(m.m) == 0 {
		m.pendingVolumes[event.SliderID] = event.PercentValue
	} else {
		delete(m.pendingVolumes, event.SliderID)
	}
}

func (m *sessionMap) applySliderValue(targets []string, value float32) (found, failed bool) {
	var excluded map[string]bool
	for _, target := range targets {
		if strings.HasPrefix(target, "!") {
			if excluded == nil {
				excluded = make(map[string]bool)
			}
			excluded[strings.ToLower(strings.TrimPrefix(target, "!"))] = true
		}
	}

	for _, target := range targets {
		if strings.HasPrefix(target, "!") {
			continue
		}
		dynamic := m.targetHasSpecialTransform(strings.ToLower(target))
		for _, resolvedTarget := range m.resolveTarget(target) {
			if dynamic && excluded[resolvedTarget] {
				continue
			}
			for _, session := range m.m[resolvedTarget] {
				found = true
				if session.GetVolume() != value {
					if err := session.SetVolume(value); err != nil {
						m.logger.Warnw("Failed to set target session volume", "error", err)
						failed = true
					}
				}
			}
		}
	}

	return found, failed
}

func (m *sessionMap) targetHasSpecialTransform(target string) bool {
	return strings.HasPrefix(target, specialTargetTransformPrefix)
}

func (m *sessionMap) resolveTarget(target string) []string {

	// start by ignoring the case
	target = strings.ToLower(target)

	// look for any special targets first, by examining the prefix
	if m.targetHasSpecialTransform(target) {
		return m.applyTargetTransform(strings.TrimPrefix(target, specialTargetTransformPrefix))
	}

	return []string{target}
}

func (m *sessionMap) applyTargetTransform(specialTargetName string) []string {

	// select the transformation based on its name
	switch specialTargetName {

	// get current active window
	case specialTargetCurrentWindow:
		currentWindowProcessNames, err := util.GetCurrentWindowProcessNames()

		// silently ignore errors here, as this is on deej's "hot path" (and it could just mean the user's running linux)
		if err != nil {
			return nil
		}

		targets := currentWindowProcessNames[:0]
		for _, name := range currentWindowProcessNames {
			target := strings.ToLower(name)
			if !slices.Contains(targets, target) {
				targets = append(targets, target)
			}
		}
		return targets

	// get currently unmapped sessions
	case specialTargetAllUnmapped:
		return m.unmappedTargets
	}

	return nil
}

func (m *sessionMap) add(value Session) {
	key := value.Key()
	m.m[key] = append(m.m[key], value)
}

func (m *sessionMap) clear() {
	m.logger.Debug("Releasing and clearing all audio sessions")

	for key, sessions := range m.m {
		for _, session := range sessions {
			session.Release()
		}

		delete(m.m, key)
	}
	m.unmappedTargets = nil

	m.logger.Debug("Session map cleared")
}
