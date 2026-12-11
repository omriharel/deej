package deej

import (
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.bug.st/serial/enumerator"
	"go.uber.org/zap"
)

func TestSliderMovesRejectsWholeMalformedFrame(t *testing.T) {
	initial := []float32{0.25, 0.75}
	for _, line := range []string{"0|1024\r\n", "0|1|4096\r\n", "12|-1\n", "0||5\n", "0|1"} {
		values, moves := sliderMoves(line, append([]float32(nil), initial...), serialSettings{})
		if !reflect.DeepEqual(values, initial) || len(moves) != 0 {
			t.Errorf("malformed frame %q changed state to %v and produced %v", line, values, moves)
		}
	}

	values, moves := sliderMoves("0|1023\n", nil, serialSettings{invert: true})
	if !reflect.DeepEqual(values, []float32{1, 0}) || len(moves) != 2 {
		t.Fatalf("valid LF frame with inversion produced values %v and moves %v", values, moves)
	}

	for _, mode := range []string{"default", "off"} {
		_, moves := sliderMoves("21\r\n", []float32{0.01}, serialSettings{noiseReduction: mode})
		if got, want := len(moves) == 1, mode == "off"; got != want {
			t.Errorf("noise reduction %q produced unexpected events %v", mode, moves)
		}
	}
}

func TestUSBPortDetectionRejectsAmbiguousMatches(t *testing.T) {
	ports := []*enumerator.PortDetails{
		{Name: "COM1", IsUSB: false, VID: "1A86", PID: "7523"},
		{Name: "COM2", IsUSB: true, VID: "2341", PID: "0043"},
		{Name: "COM3", IsUSB: true, VID: "1a86", PID: "7523"},
	}
	if port, err := selectUSBPort(ports, 0x1a86, 0x7523); port != "COM3" || err != nil {
		t.Fatalf("detected port = %q, error = %v", port, err)
	}
	if _, err := selectUSBPort(ports[:2], 0x1a86, 0x7523); err == nil {
		t.Error("selected a port without a matching USB identifier")
	}
	ports = append(ports, &enumerator.PortDetails{Name: "COM4", IsUSB: true, VID: "1A86", PID: "7523"})
	if _, err := selectUSBPort(ports, 0x1a86, 0x7523); err == nil {
		t.Error("selected a port despite ambiguous USB matches")
	}
}

func TestSerialReconnectsAndReopensOnConfigChange(t *testing.T) {
	logger := zap.NewNop().Sugar()
	config, err := NewConfig(logger, silentNotifier{})
	if err != nil {
		t.Fatal(err)
	}
	config.ConnectionInfo.COMPort = "COM4"
	sio, err := NewSerialIO(&Deej{config: config}, logger)
	if err != nil {
		t.Fatal(err)
	}
	sio.retryDelay = 10 * time.Millisecond
	exhausted := make(chan struct{})
	reconnected := false
	changed := false
	sio.open = func(port string, _ int) (io.ReadCloser, error) {
		if port == "COM9" {
			if changed {
				t.Error("opened replacement port more than once")
			}
			changed = true
			return &fakeSerialPort{reader: strings.NewReader("1023|0\r\n")}, nil
		}
		if !reconnected {
			reconnected = true
			return nil, errors.New("port missing at startup")
		}
		if exhausted != nil {
			conn := &fakeSerialPort{reader: strings.NewReader(strings.Repeat("x", 5000) + "\n0|1023\r\n"), closed: exhausted, disconnect: true}
			exhausted = nil
			return conn, nil
		}
		return &fakeSerialPort{reader: strings.NewReader("0|1023\r\n")}, nil
	}
	firstClosed := exhausted
	events := sio.SubscribeToSliderMoveEvents()
	if err := sio.Start(); err == nil {
		t.Error("expected an initial connection error")
	}
	defer sio.Stop()

	expect := func(want SliderMoveEvent) {
		t.Helper()
		select {
		case got := <-events:
			if got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for %+v", want)
		}
	}
	for i := 0; i < 2; i++ {
		expect(SliderMoveEvent{0, 0})
		expect(SliderMoveEvent{1, 1})
	}
	select {
	case <-firstClosed:
	default:
		t.Fatal("dropped connection was reopened without closing the old port")
	}

	config.lock.Lock()
	config.ConnectionInfo.COMPort = "COM9"
	config.lock.Unlock()
	config.onConfigReloaded()
	expect(SliderMoveEvent{0, 1})
	expect(SliderMoveEvent{1, 0})
}

type fakeSerialPort struct {
	reader     *strings.Reader
	closed     chan struct{}
	disconnect bool
}

func (p *fakeSerialPort) Read(b []byte) (int, error) {
	n, err := p.reader.Read(b)
	if err == io.EOF && !p.disconnect {
		time.Sleep(time.Millisecond)
		return 0, nil
	}
	return n, err
}

func (p *fakeSerialPort) Close() error {
	if p.closed != nil {
		close(p.closed)
	}
	return nil
}
