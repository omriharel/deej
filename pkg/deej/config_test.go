package deej

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"go.uber.org/zap"
)

type silentNotifier struct{}

func (silentNotifier) Notify(string, string) {}

func TestDefaultConfigAndFailedReload(t *testing.T) {
	filename := filepath.Join(t.TempDir(), userConfigFilepath)
	if err := createDefaultConfig(filename); err != nil {
		t.Fatal(err)
	}
	config, err := NewConfig(zap.NewNop().Sugar(), silentNotifier{})
	if err != nil {
		t.Fatal(err)
	}
	config.userConfig.SetConfigFile(filename)
	if err := config.Load(); err != nil {
		t.Fatal(err)
	}
	if targets, _ := config.sliderMapping().get(0); !reflect.DeepEqual(targets, []string{"master"}) {
		t.Fatalf("generated config maps slider 0 to %v", targets)
	}

	custom := []byte("com_port: COM12\nslider_mapping:\n  invalid: chrome.exe\n  0: mic\n")
	if err := os.WriteFile(filename, custom, 0644); err != nil {
		t.Fatal(err)
	}
	if err := createDefaultConfig(filename); err != nil {
		t.Fatal(err)
	}
	if err := config.Load(); err != nil {
		t.Fatal(err)
	}
	targets, _ := config.sliderMapping().get(0)
	if config.serialSettings().port != "COM12" || !reflect.DeepEqual(targets, []string{"mic"}) {
		t.Fatalf("existing config changed: port %q, targets %v", config.serialSettings().port, targets)
	}

	if err := os.WriteFile(filename, []byte("slider_mapping: ["), 0644); err != nil {
		t.Fatal(err)
	}
	if err := config.Load(); err == nil || config.serialSettings().port != "COM12" {
		t.Fatalf("failed reload changed the active config: %v", err)
	}
}

func TestConfigWatcherReloadsReplacementFile(t *testing.T) {
	dir := t.TempDir()
	filename := filepath.Join(dir, userConfigFilepath)
	if err := createDefaultConfig(filename); err != nil {
		t.Fatal(err)
	}
	config, err := NewConfig(zap.NewNop().Sugar(), silentNotifier{})
	if err != nil {
		t.Fatal(err)
	}
	config.userConfig.SetConfigFile(filename)
	if err := config.Load(); err != nil {
		t.Fatal(err)
	}
	reloaded := config.SubscribeToChanges()
	done := make(chan struct{})
	go func() {
		defer close(done)
		config.WatchConfigFileChanges()
	}()
	defer func() {
		config.StopWatchingConfigFile()
		<-done
	}()

	// Try atomic saves until the watcher has had time to start.
	deadline := time.After(4 * time.Second)
	retry := time.NewTicker(400 * time.Millisecond)
	defer retry.Stop()
	for {
		replacement := filepath.Join(dir, "replacement.yaml")
		if err := os.WriteFile(replacement, []byte("com_port: COM10\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(replacement, filename); err != nil {
			t.Fatal(err)
		}
		select {
		case <-reloaded:
			if port := config.serialSettings().port; port != "COM10" {
				t.Fatalf("reloaded port = %q", port)
			}
			return
		case <-retry.C:
		case <-deadline:
			t.Fatal("configuration replacement was not picked up")
		}
	}
}

func TestConfigLoadsNestedSerialSettingsAndProfile(t *testing.T) {
	filename := filepath.Join(t.TempDir(), userConfigFilepath)
	content := `com_port: COM4
baud_rate: 9600
com:
  port: auto
  baud_rate: 115200
  vid: 0x2341
  pid: "0043"
noise_reduction: off
active_profile: Gaming
profiles:
  - name: default
    slider_mapping:
      0: master
  - name: gaming
    slider_mapping:
      0: mic
      1: [game.exe, discord.exe]
`
	if err := os.WriteFile(filename, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	config, err := NewConfig(zap.NewNop().Sugar(), silentNotifier{})
	if err != nil {
		t.Fatal(err)
	}
	config.userConfig.SetConfigFile(filename)
	if err := config.Load(); err != nil {
		t.Fatal(err)
	}
	want := serialSettings{port: "auto", baudRate: 115200, usbVendorID: 0x2341, usbProductID: 0x0043, noiseReduction: "off"}
	if got := config.serialSettings(); got != want {
		t.Errorf("serial settings = %+v, want %+v", got, want)
	}
	for slider, targets := range map[int][]string{0: {"mic"}, 1: {"game.exe", "discord.exe"}} {
		if got, _ := config.sliderMapping().get(slider); !reflect.DeepEqual(got, targets) {
			t.Errorf("slider %d maps to %v, want %v", slider, got, targets)
		}
	}
}
