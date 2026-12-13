//go:build !windows

package main

import "go.uber.org/zap"

type hotplugFlags struct{}

func registerHotplugFlags() hotplugFlags { return hotplugFlags{} }

func (hotplugFlags) setWorkingDirectory() error { return nil }

func (hotplugFlags) run(*zap.SugaredLogger) (bool, error) { return false, nil }
