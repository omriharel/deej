package deej

import (
	"os"
	"testing"
)

func TestSinkInputSessionNamesPrefersBinaryName(t *testing.T) {
	processName, aliases := sinkInputSessionNames("firefox", "Firefox", "Playback", "Firefox", nil)

	if processName != "firefox" {
		t.Fatalf("process name = %q, want firefox", processName)
	}

	if !containsString(aliases, "Firefox") {
		t.Fatalf("aliases = %#v, want to contain Firefox", aliases)
	}
}

func TestSinkInputSessionNamesFallsBackToMediaName(t *testing.T) {
	processName, aliases := sinkInputSessionNames("", "", "Tauon", "Tauon", nil)

	if processName != "Tauon" {
		t.Fatalf("process name = %q, want Tauon", processName)
	}

	if !containsString(aliases, "Tauon") {
		t.Fatalf("aliases = %#v, want to contain Tauon", aliases)
	}
}

func TestSinkInputSessionNamesIncludesPIDAliases(t *testing.T) {
	processName, aliases := sinkInputSessionNames("tauon", "tauon", "Tauon", "Tauon", []string{"tauonmb"})

	if processName != "tauon" {
		t.Fatalf("process name = %q, want tauon", processName)
	}

	if !containsString(aliases, "tauonmb") {
		t.Fatalf("aliases = %#v, want to contain tauonmb", aliases)
	}
}

func TestProcessAliasesForPIDReadsCurrentProcess(t *testing.T) {
	aliases := processAliasesForPID(os.Getpid())

	if len(aliases) == 0 {
		t.Fatal("expected at least one alias for the current process")
	}

	for _, alias := range aliases {
		if alias == "" {
			t.Fatalf("aliases = %#v, want no empty entries", aliases)
		}
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}

	return false
}
