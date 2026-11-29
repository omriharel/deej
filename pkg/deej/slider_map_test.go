package deej

import "testing"

func TestSliderMapFromConfigsKeepsMultipleTargets(t *testing.T) {
	m := sliderMapFromConfigs(
		map[string][]string{
			"1": {"firefox", "discord"},
		},
		nil,
	)

	targets, ok := m.get(1)
	if !ok {
		t.Fatal("expected slider 1 to be mapped")
	}

	if len(targets) != 2 {
		t.Fatalf("slider 1 has %d targets, want 2: %#v", len(targets), targets)
	}

	if targets[0] != "firefox" || targets[1] != "discord" {
		t.Fatalf("slider 1 targets = %#v, want [firefox discord]", targets)
	}
}
