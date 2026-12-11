package deej

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/omriharel/deej/pkg/deej/util"
	"go.bug.st/serial"
	"go.bug.st/serial/enumerator"
	"go.uber.org/zap"
)

// SerialIO manages the serial connection to the Arduino.
type SerialIO struct {
	deej       *Deej
	logger     *zap.SugaredLogger
	open       func(port string, baudRate int) (io.ReadCloser, error)
	reload     <-chan bool
	retryDelay time.Duration

	lifecycle sync.Mutex
	stop      chan struct{}
	done      chan struct{}

	consumersLock       sync.Mutex
	sliderMoveConsumers []chan SliderMoveEvent
}

// SliderMoveEvent represents a single slider move captured by deej.
type SliderMoveEvent struct {
	SliderID     int
	PercentValue float32
}

var expectedLinePattern = regexp.MustCompile("^\\d{1,4}(\\|\\d{1,4})*\\r?\\n$")

const maxSliderReading = 1023

// NewSerialIO creates a SerialIO instance using the supplied deej configuration.
func NewSerialIO(deej *Deej, logger *zap.SugaredLogger) (*SerialIO, error) {
	return &SerialIO{
		deej:       deej,
		logger:     logger.Named("serial"),
		reload:     deej.config.SubscribeToChanges(),
		retryDelay: 2 * time.Second,
		open: func(port string, baudRate int) (io.ReadCloser, error) {
			conn, err := serial.Open(port, &serial.Mode{BaudRate: baudRate, DataBits: 8, StopBits: serial.OneStopBit})
			if err != nil {
				return nil, err
			}
			// A bounded read lets the reader stop before the port is closed,
			// including on Windows where Close changes the handle used by Read.
			if err := conn.SetReadTimeout(250 * time.Millisecond); err != nil {
				conn.Close()
				return nil, err
			}
			return conn, nil
		},
	}, nil
}

// Start attempts the initial connection and retries in the background if it fails.
func (sio *SerialIO) Start() error {
	sio.lifecycle.Lock()
	defer sio.lifecycle.Unlock()
	if sio.stop != nil {
		return errors.New("serial: connection already active")
	}

	settings := sio.deej.config.serialSettings()
	conn, err := sio.connect(settings)
	sio.stop = make(chan struct{})
	sio.done = make(chan struct{})
	go sio.run(settings, conn, sio.stop, sio.done)
	return err
}

// Stop closes the current connection and waits for pending reads and retries to stop.
func (sio *SerialIO) Stop() {
	sio.lifecycle.Lock()
	defer sio.lifecycle.Unlock()
	if sio.stop != nil {
		close(sio.stop)
		<-sio.done
		sio.stop = nil
	}
}

// SubscribeToSliderMoveEvents returns an unbuffered channel of slider movements.
func (sio *SerialIO) SubscribeToSliderMoveEvents() chan SliderMoveEvent {
	sio.consumersLock.Lock()
	defer sio.consumersLock.Unlock()
	ch := make(chan SliderMoveEvent)
	sio.sliderMoveConsumers = append(sio.sliderMoveConsumers, ch)
	return ch
}

func (sio *SerialIO) connect(settings serialSettings) (io.ReadCloser, error) {
	port := settings.port
	if strings.EqualFold(port, "auto") {
		ports, err := enumerator.GetDetailedPortsList()
		if err != nil {
			return nil, fmt.Errorf("enumerate USB serial ports: %w", err)
		}
		port, err = selectUSBPort(ports, settings.usbVendorID, settings.usbProductID)
		if err != nil {
			return nil, err
		}
	}
	conn, err := sio.open(port, settings.baudRate)
	if err != nil {
		return nil, fmt.Errorf("open serial port %s: %w", port, err)
	}
	sio.logger.Infow("Connected to serial port", "port", port, "baudRate", settings.baudRate)
	return conn, nil
}

func selectUSBPort(ports []*enumerator.PortDetails, vendorID, productID uint16) (string, error) {
	var match string
	for _, port := range ports {
		if !port.IsUSB {
			continue
		}
		vid, vidErr := parseUSBID(port.VID)
		pid, pidErr := parseUSBID(port.PID)
		if vidErr != nil || pidErr != nil || vid != vendorID || pid != productID {
			continue
		}
		if match != "" {
			return "", fmt.Errorf("multiple serial ports match USB ID %04X:%04X, set com_port explicitly", vendorID, productID)
		}
		match = port.Name
	}
	if match == "" {
		return "", fmt.Errorf("no serial port matches USB ID %04X:%04X", vendorID, productID)
	}
	return match, nil
}

func (sio *SerialIO) run(settings serialSettings, conn io.ReadCloser, stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	retry := time.NewTicker(sio.retryDelay)
	defer retry.Stop()

	var currentValues []float32
	var lines <-chan string
	var closeReader func()
	defer func() {
		if closeReader != nil {
			closeReader()
		}
	}()

	for {
		if conn != nil && lines == nil {
			lines, closeReader = sio.readLines(conn)
		}

		select {
		case <-stop:
			return
		case <-sio.reload:
			next := sio.deej.config.serialSettings()
			currentValues = nil
			if next.port != settings.port || next.baudRate != settings.baudRate ||
				next.usbVendorID != settings.usbVendorID || next.usbProductID != settings.usbProductID {
				if closeReader != nil {
					closeReader()
				}
				lines, closeReader = nil, nil
				var err error
				conn, err = sio.connect(next)
				if err != nil {
					sio.logger.Warnw("Could not open the newly configured serial port", "error", err)
				}
			}
			settings = next
		case <-retry.C:
			if conn == nil {
				var err error
				conn, err = sio.connect(settings)
				if err != nil {
					sio.logger.Debugw("Serial reconnect failed", "error", err)
				}
			}
		case line, ok := <-lines:
			if !ok {
				closeReader()
				lines, closeReader, conn = nil, nil, nil
				currentValues = nil
				sio.logger.Warn("Lost serial connection, waiting to reconnect")
				continue
			}

			var events []SliderMoveEvent
			currentValues, events = sliderMoves(line, currentValues, settings)
			if !sio.deliver(events, stop) {
				return
			}
		}
	}
}

// Each connection has its own reader and cancels it before closing the port.
func (sio *SerialIO) readLines(conn io.ReadCloser) (<-chan string, func()) {
	lines := make(chan string)
	cancel := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer close(lines)
		reader := bufio.NewReader(serialReader{conn: conn, cancel: cancel})
		discard := false
		for {
			line, err := reader.ReadSlice('\n')
			if errors.Is(err, bufio.ErrBufferFull) {
				discard = true
				continue
			}
			if err != nil {
				sio.logger.Debugw("Serial read ended", "error", err)
				return
			}
			if discard {
				discard = false
				continue
			}
			select {
			case <-cancel:
				return
			case lines <- string(line):
			}
		}
	}()
	return lines, func() {
		close(cancel)
		<-done
		if err := conn.Close(); err != nil {
			sio.logger.Debugw("Closing serial port", "error", err)
		}
	}
}

type serialReader struct {
	conn   io.Reader
	cancel <-chan struct{}
}

func (r serialReader) Read(buffer []byte) (int, error) {
	for {
		select {
		case <-r.cancel:
			return 0, io.EOF
		default:
		}
		n, err := r.conn.Read(buffer)
		if n != 0 || err != nil {
			return n, err
		}
		// The driver returns (0, nil) on an idle read timeout.
	}
}

func sliderMoves(line string, previous []float32, settings serialSettings) ([]float32, []SliderMoveEvent) {
	if !expectedLinePattern.MatchString(line) {
		return previous, nil
	}

	fields := strings.Split(strings.TrimRight(line, "\r\n"), "|")
	readings := make([]int, len(fields))
	for i, field := range fields {
		reading, err := strconv.Atoi(field)
		if err != nil || reading > maxSliderReading {
			return previous, nil
		}
		readings[i] = reading
	}

	firstFrame := len(previous) != len(readings)
	if firstFrame {
		previous = make([]float32, len(readings))
	}
	var moves []SliderMoveEvent
	for i, reading := range readings {
		value := util.NormalizeScalar(float32(reading) / maxSliderReading)
		if settings.invert {
			value = 1 - value
		}
		if firstFrame || util.SignificantlyDifferent(previous[i], value, settings.noiseReduction) {
			previous[i] = value
			moves = append(moves, SliderMoveEvent{SliderID: i, PercentValue: value})
		}
	}
	return previous, moves
}

func (sio *SerialIO) deliver(events []SliderMoveEvent, stop <-chan struct{}) bool {
	if len(events) == 0 {
		return true
	}

	sio.consumersLock.Lock()
	consumers := append([]chan SliderMoveEvent(nil), sio.sliderMoveConsumers...)
	sio.consumersLock.Unlock()
	for _, event := range events {
		if sio.deej.Verbose() {
			sio.logger.Debugw("Slider moved", "event", event)
		}
		for _, consumer := range consumers {
			select {
			case <-stop:
				return false
			case consumer <- event:
			}
		}
	}
	return true
}
