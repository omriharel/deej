// Package deej provides a machine-side client that pairs with an Arduino
// chip to form a tactile, physical volume control system/
package deej

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"sync"

	"go.uber.org/zap"

	"github.com/omriharel/deej/pkg/deej/util"
)

const (

	// when this is set to anything, deej won't use a tray icon
	envNoTray = "DEEJ_NO_TRAY_ICON"
)

// Deej is the main entity managing access to all sub-components
type Deej struct {
	logger   *zap.SugaredLogger
	notifier Notifier
	config   *CanonicalConfig
	serial   *SerialIO
	sessions *sessionMap

	stopChannel chan struct{}
	stopOnce    sync.Once
	version     string
	verbose     bool
}

// NewDeej creates a Deej instance
func NewDeej(logger *zap.SugaredLogger, verbose bool) (*Deej, error) {
	logger = logger.Named("deej")

	notifier, err := NewToastNotifier(logger)
	if err != nil {
		logger.Errorw("Failed to create ToastNotifier", "error", err)
		return nil, fmt.Errorf("create new ToastNotifier: %w", err)
	}

	config, err := NewConfig(logger, notifier)
	if err != nil {
		logger.Errorw("Failed to create Config", "error", err)
		return nil, fmt.Errorf("create new Config: %w", err)
	}

	d := &Deej{
		logger:      logger,
		notifier:    notifier,
		config:      config,
		stopChannel: make(chan struct{}),
		verbose:     verbose,
	}

	serial, err := NewSerialIO(d, logger)
	if err != nil {
		logger.Errorw("Failed to create SerialIO", "error", err)
		return nil, fmt.Errorf("create new SerialIO: %w", err)
	}

	d.serial = serial

	sessionFinder, err := newSessionFinder(logger)
	if err != nil {
		logger.Errorw("Failed to create SessionFinder", "error", err)
		return nil, fmt.Errorf("create new SessionFinder: %w", err)
	}

	sessions, err := newSessionMap(d, logger, sessionFinder)
	if err != nil {
		logger.Errorw("Failed to create sessionMap", "error", err)
		return nil, fmt.Errorf("create new sessionMap: %w", err)
	}

	d.sessions = sessions

	logger.Debug("Created deej instance")

	return d, nil
}

// Initialize sets up components and starts to run in the background
func (d *Deej) Initialize() error {
	return d.InitializeContext(context.Background())
}

// InitializeContext runs deej until the user quits or the context is canceled.
func (d *Deej) InitializeContext(ctx context.Context) error {
	d.logger.Debug("Initializing")

	if err := createDefaultConfig(userConfigFilepath); err != nil {
		return fmt.Errorf("create default configuration: %w", err)
	}

	// load the config for the first time
	if err := d.config.Load(); err != nil {
		d.logger.Errorw("Failed to load config during initialization", "error", err)
		return fmt.Errorf("load config during init: %w", err)
	}

	d.sessions.watch()

	// decide whether to run with/without tray
	stopInterruptHandler := d.setupInterruptHandler(ctx)
	defer stopInterruptHandler()
	if _, noTraySet := os.LookupEnv(envNoTray); noTraySet {

		d.logger.Debugw("Running without tray icon", "reason", "envvar set")

		// run in main thread while waiting on ctrl+C
		return d.run()
	}

	return d.initializeTray(d.run)
}

// SetVersion causes deej to add a version string to its tray menu if called before Initialize
func (d *Deej) SetVersion(version string) {
	d.version = version
}

// Verbose returns a boolean indicating whether deej is running in verbose mode
func (d *Deej) Verbose() bool {
	return d.verbose
}

func (d *Deej) setupInterruptHandler(ctx context.Context) func() {
	interruptChannel := util.SetupCloseHandler()
	go func() {
		select {
		case received := <-interruptChannel:
			d.logger.Debugw("Interrupted", "signal", received)
			d.signalStop()
		case <-ctx.Done():
			d.signalStop()
		case <-d.stopChannel:
		}
	}()
	return func() { signal.Stop(interruptChannel) }
}

func (d *Deej) run() error {
	d.logger.Info("Run loop starting")

	if err := d.serial.Start(); err != nil {
		d.logger.Warnw("Initial serial connection failed, retrying in background", "error", err)
		d.notifier.Notify("Waiting for Arduino", err.Error()+". deej will keep trying.")
	}
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		d.config.WatchConfigFileChanges()
	}()

	// wait until stopped (gracefully)
	<-d.stopChannel
	d.logger.Debug("Stop channel signaled, terminating")

	d.config.StopWatchingConfigFile()
	<-watcherDone
	return d.stop()
}

func (d *Deej) signalStop() {
	d.logger.Debug("Signalling stop channel")
	d.stopOnce.Do(func() { close(d.stopChannel) })
}

func (d *Deej) stop() error {
	d.logger.Info("Stopping")

	d.serial.Stop()

	// release the session map
	if err := d.sessions.release(); err != nil {
		d.logger.Errorw("Failed to release session map", "error", err)
		return fmt.Errorf("release session map: %w", err)
	}

	// attempt to sync on exit - this won't necessarily work but can't harm
	d.logger.Sync()

	return nil
}
