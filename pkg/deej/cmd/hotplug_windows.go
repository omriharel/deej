package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"time"

	"github.com/omriharel/deej/pkg/deej"
	"go.uber.org/zap"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	hotplugRunKey = `Software\Microsoft\Windows\CurrentVersion\Run`
	hotplugEntry  = "deej Hotplug"
	hotplugEvent  = `Local\deej-hotplug-stop`
)

type hotplugFlags struct {
	watch, install, uninstall *bool
}

func registerHotplugFlags() hotplugFlags {
	return hotplugFlags{
		watch:     flag.Bool("hotplug", false, "start and stop deej with the configured USB controller"),
		install:   flag.Bool("install-hotplug", false, "enable deej hotplug at Windows sign-in"),
		uninstall: flag.Bool("uninstall-hotplug", false, "disable deej hotplug at Windows sign-in"),
	}
}

func (f hotplugFlags) setWorkingDirectory() error {
	if !*f.watch && !*f.install && !*f.uninstall {
		return nil
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	return os.Chdir(filepath.Dir(executable))
}

func (f hotplugFlags) run(logger *zap.SugaredLogger) (bool, error) {
	switch {
	case *f.install:
		return true, installHotplug()
	case *f.uninstall:
		return true, uninstallHotplug()
	case *f.watch:
		return true, watchHotplug(logger.Named("hotplug"))
	default:
		return false, nil
	}
}

func installHotplug() error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	command := windows.ComposeCommandLine([]string{executable, "-hotplug"})
	if len(windows.StringToUTF16(command))-1 > 260 {
		return errors.New("move deej to a shorter path before enabling Windows startup")
	}
	key, _, err := registry.CreateKey(registry.CURRENT_USER, hotplugRunKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	if err := key.SetStringValue(hotplugEntry, command); err != nil {
		return err
	}
	process := exec.Command(executable, "-hotplug")
	if err := process.Start(); err != nil {
		return fmt.Errorf("autostart registered, start watcher now: %w", err)
	}
	return process.Process.Release()
}

func uninstallHotplug() error {
	key, err := registry.OpenKey(registry.CURRENT_USER, hotplugRunKey, registry.SET_VALUE)
	if err == nil {
		err = key.DeleteValue(hotplugEntry)
		key.Close()
	}
	if err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	event, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, windows.StringToUTF16Ptr(hotplugEvent))
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		return nil
	}
	if err != nil {
		return err
	}
	defer windows.CloseHandle(event)
	return windows.SetEvent(event)
}

func watchHotplug(logger *zap.SugaredLogger) error {
	event, err := windows.CreateEvent(nil, 1, 0, windows.StringToUTF16Ptr(hotplugEvent))
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		windows.CloseHandle(event)
		return nil
	}
	if err != nil {
		return err
	}
	defer windows.CloseHandle(event)

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	eventWait := make(chan struct{})
	go func() {
		defer close(eventWait)
		_, _ = windows.WaitForSingleObject(event, windows.INFINITE)
		cancel()
	}()
	defer func() {
		_ = windows.SetEvent(event)
		<-eventWait
	}()

	executable, err := os.Executable()
	if err != nil {
		return err
	}
	supervisor := hotplugSupervisor{
		start: func() (func(), error) {
			return startHotplugMixer(executable, logger)
		},
		logger: logger,
	}
	defer supervisor.update("")
	logger.Info("Watching for the configured USB controller")
	return deej.WatchUSBController(ctx, logger, supervisor.update)
}

type hotplugSupervisor struct {
	port   string
	stop   func()
	start  func() (func(), error)
	logger *zap.SugaredLogger
}

func (s *hotplugSupervisor) update(port string) {
	if s.port == port {
		return
	}
	if s.stop != nil {
		s.logger.Infow("Stopping deej for disconnected controller", "port", s.port)
		s.stop()
		s.stop = nil
	}
	s.port = ""
	if port == "" {
		return
	}
	stop, err := s.start()
	if err != nil {
		s.logger.Warnw("Could not start deej for connected controller", "port", port, "error", err)
		return
	}
	s.port, s.stop = port, stop
	s.logger.Infow("Started deej for connected controller", "port", port)
}

func startHotplugMixer(executable string, logger *zap.SugaredLogger) (func(), error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	process := exec.Command(executable, "-hotplug-child")
	process.Stdin = reader
	if _, err := os.Stdout.Stat(); err == nil {
		process.Stdout = os.Stdout
	}
	if _, err := os.Stderr.Stat(); err == nil {
		process.Stderr = os.Stderr
	}
	err = process.Start()
	reader.Close()
	if err != nil {
		writer.Close()
		return nil, err
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		defer writer.Close()
		if err := process.Wait(); err != nil {
			logger.Warnw("deej process exited", "error", err)
		}
	}()
	return func() {
		// EOF lets the mixer release its serial port and Core Audio sessions.
		writer.Close()
		timer := time.NewTimer(10 * time.Second)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
			logger.Warn("deej did not exit after disconnect, terminating its process")
			_ = process.Process.Kill()
			<-done
		}
	}, nil
}
