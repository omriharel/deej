package deej

import (
	"testing"

	"github.com/moutend/go-wca/pkg/wca"
)

func TestWindowsDefaultDeviceChangesAreTrackedPerDirection(t *testing.T) {
	sf := &wcaSessionFinder{}
	input := masterSession{deviceGeneration: &sf.inputGeneration}
	output := masterSession{deviceGeneration: &sf.outputGeneration}

	_ = sf.defaultDeviceChangedCallback(wca.ERender, wca.ECommunications, "")
	if output.isStale() {
		t.Fatal("a communications-only change invalidated the console device")
	}
	_ = sf.defaultDeviceChangedCallback(wca.ERender, wca.EConsole, "")
	if !output.isStale() || input.isStale() || output.GetVolume() != -1 {
		t.Fatal("output change did not invalidate just the default output session")
	}
	_ = sf.defaultDeviceChangedCallback(wca.ECapture, wca.EConsole, "")
	if !input.isStale() {
		t.Fatal("input change did not invalidate the default input session")
	}
}
