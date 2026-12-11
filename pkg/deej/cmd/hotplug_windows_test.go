package main

import (
	"errors"
	"testing"

	"go.uber.org/zap"
)

func TestHotplugStartsAndStopsOnlyOnPortChanges(t *testing.T) {
	var starts, stops int
	supervisor := hotplugSupervisor{
		logger: zap.NewNop().Sugar(),
		start: func() (func(), error) {
			starts++
			return func() { stops++ }, nil
		},
	}
	for _, step := range []struct {
		port          string
		starts, stops int
	}{
		{"", 0, 0},
		{"COM5", 1, 0},
		{"COM5", 1, 0},
		{"", 1, 1},
		{"COM7", 2, 1},
		{"COM8", 3, 2},
		{"", 3, 3},
	} {
		supervisor.update(step.port)
		if starts != step.starts || stops != step.stops {
			t.Fatalf("port %q: started/stopped %d/%d, expected %d/%d", step.port, starts, stops, step.starts, step.stops)
		}
	}
}

func TestHotplugRetriesFailedStart(t *testing.T) {
	attempts := 0
	supervisor := hotplugSupervisor{
		logger: zap.NewNop().Sugar(),
		start: func() (func(), error) {
			attempts++
			if attempts == 1 {
				return nil, errors.New("launch failed")
			}
			return func() {}, nil
		},
	}
	supervisor.update("COM5")
	supervisor.update("COM5")
	if attempts != 2 || supervisor.port != "COM5" {
		t.Fatalf("start attempts = %d, port = %q", attempts, supervisor.port)
	}
}
