package deej

import (
	"testing"

	"go.bug.st/serial/enumerator"
)

func TestHotplugRequiresPresentUSBController(t *testing.T) {
	ports := []*enumerator.PortDetails{
		{Name: "COM4"},
		{Name: "COM5", IsUSB: true, VID: "1A86", PID: "7523"},
	}
	for _, test := range []struct {
		settings serialSettings
		want     string
	}{
		{serialSettings{port: "COM4"}, ""},
		{serialSettings{port: "com5"}, "COM5"},
		{serialSettings{port: "COM6"}, ""},
		{serialSettings{port: "auto", usbVendorID: 0x1a86, usbProductID: 0x7523}, "COM5"},
		{serialSettings{port: "auto", usbVendorID: 0x2341, usbProductID: 0x0043}, ""},
	} {
		if got := hotplugUSBPort(ports, test.settings); got != test.want {
			t.Errorf("selection for %+v = %q, want %q", test.settings, got, test.want)
		}
	}
}
