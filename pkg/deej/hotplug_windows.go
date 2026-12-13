package deej

import (
	"context"
	"strings"
	"time"

	"go.bug.st/serial/enumerator"
	"go.uber.org/zap"
)

// WatchUSBController reports the selected USB COM port, or an empty string
// when the controller is absent or the USB match is ambiguous.
func WatchUSBController(ctx context.Context, logger *zap.SugaredLogger, update func(string)) error {
	config, err := NewConfig(logger, hotplugConfigLogger{logger})
	if err != nil {
		return err
	}
	if err := createDefaultConfig(userConfigFilepath); err != nil {
		return err
	}
	// Keep watching on an invalid config so a subsequent edit can recover.
	configReady := config.Load() == nil
	changes := config.SubscribeToChanges()
	done := make(chan struct{})
	go func() {
		defer close(done)
		config.WatchConfigFileChanges()
	}()
	defer func() {
		config.StopWatchingConfigFile()
		<-done
	}()

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var reportedError string
	for ctx.Err() == nil {
		if configReady {
			ports, err := enumerator.GetDetailedPortsList()
			if err == nil {
				reportedError = ""
				update(hotplugUSBPort(ports, config.serialSettings()))
			} else if err.Error() != reportedError {
				reportedError = err.Error()
				logger.Warnw("Could not enumerate USB serial ports", "error", err)
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-changes:
			configReady = true
		case <-ticker.C:
		}
	}
	return nil
}

func hotplugUSBPort(ports []*enumerator.PortDetails, settings serialSettings) string {
	if strings.EqualFold(settings.port, "auto") {
		port, _ := selectUSBPort(ports, settings.usbVendorID, settings.usbProductID)
		return port
	}
	for _, port := range ports {
		if port.IsUSB && strings.EqualFold(port.Name, settings.port) {
			return port.Name
		}
	}
	return ""
}

type hotplugConfigLogger struct{ logger *zap.SugaredLogger }

func (n hotplugConfigLogger) Notify(title, message string) {
	n.logger.Infow(title, "details", message)
}
