package deej

import (
	"strings"
	"testing"

	"github.com/spf13/viper"
)

func TestSliderMappingAcceptsYAMLList(t *testing.T) {
	config := viper.New()
	config.SetConfigType(configType)

	const rawConfig = `
slider_mapping:
  0: master
  1: [firefox, discord]
  2:
    - deej.current
    - mpv
`

	if err := config.ReadConfig(strings.NewReader(rawConfig)); err != nil {
		t.Fatalf("parse config: %v", err)
	}

	m := sliderMapFromConfigs(config.GetStringMapStringSlice(configKeySliderMapping), nil)

	tests := map[int][]string{
		0: {"master"},
		1: {"firefox", "discord"},
		2: {"deej.current", "mpv"},
	}

	for slider, want := range tests {
		got, ok := m.get(slider)
		if !ok {
			t.Fatalf("slider %d is not mapped", slider)
		}

		if len(got) != len(want) {
			t.Fatalf("slider %d targets = %#v, want %#v", slider, got, want)
		}

		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("slider %d targets = %#v, want %#v", slider, got, want)
			}
		}
	}
}
