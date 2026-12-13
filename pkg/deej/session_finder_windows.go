package deej

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"unsafe"

	ole "github.com/go-ole/go-ole"
	"github.com/moutend/go-wca/pkg/wca"
	"go.uber.org/zap"
)

type wcaSessionFinder struct {
	logger        *zap.SugaredLogger
	sessionLogger *zap.SugaredLogger

	eventCtx *ole.GUID // needed for some session actions to successfully notify other audio consumers

	// needed for device change notifications
	mmDeviceEnumerator   *wca.IMMDeviceEnumerator
	mmNotificationClient *wca.IMMNotificationClient
	outputGeneration     atomic.Uint32
	inputGeneration      atomic.Uint32
	deviceChanges        chan struct{}
}

const (

	// there's no real mystery here, it's just a random GUID
	myteriousGUID = "{1ec920a1-7db8-44ba-9779-e5d28ed9f330}"

	// prefix for device sessions in logger
	deviceSessionFormat = "device.%s"
)

func newSessionFinder(logger *zap.SugaredLogger) (SessionFinder, error) {
	sf := &wcaSessionFinder{
		logger:        logger.Named("session_finder"),
		sessionLogger: logger.Named("sessions"),
		eventCtx:      ole.NewGUID(myteriousGUID),
		deviceChanges: make(chan struct{}, 1),
	}

	sf.logger.Debug("Created WCA session finder instance")

	return sf, nil
}

func initializeCOM() error {
	err := ole.CoInitializeEx(0, ole.COINIT_APARTMENTTHREADED)
	var oleError *ole.OleError
	const alreadyInitialized = 1 // S_FALSE still requires a matching CoUninitialize.
	if err != nil && (!errors.As(err, &oleError) || oleError.Code() != alreadyInitialized) {
		return fmt.Errorf("initialize Core Audio COM apartment: %w", err)
	}
	return nil
}

func (sf *wcaSessionFinder) enterAudioThread() (func(), error) {
	runtime.LockOSThread()
	if err := initializeCOM(); err != nil {
		runtime.UnlockOSThread()
		return nil, err
	}
	return func() {
		ole.CoUninitialize()
		runtime.UnlockOSThread()
	}, nil
}

func (sf *wcaSessionFinder) GetAllSessions() ([]Session, error) {
	sessions := []Session{}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if err := initializeCOM(); err != nil {
		return nil, err
	}
	defer ole.CoUninitialize()
	complete := false
	defer func() {
		if !complete {
			for _, session := range sessions {
				session.Release()
			}
		}
	}()

	// ensure we have a device enumerator
	if err := sf.getDeviceEnumerator(); err != nil {
		sf.logger.Warnw("Failed to get device enumerator", "error", err)
		return nil, fmt.Errorf("get device enumerator: %w", err)
	}

	if sf.mmNotificationClient == nil {
		if err := sf.registerDefaultDeviceChangeCallback(); err != nil {
			sf.logger.Warnw("Default device notifications are unavailable", "error", err)
		}
	}
	outputGeneration := sf.outputGeneration.Load()
	inputGeneration := sf.inputGeneration.Load()

	// get the currently active default output and input devices.
	// please note that this can return a nil defaultInputEndpoint, in case there are no input devices connected.
	// you must check it for non-nil
	defaultOutputEndpoint, defaultInputEndpoint, err := sf.getDefaultAudioEndpoints()
	if err != nil {
		sf.logger.Warnw("Failed to get default audio endpoints", "error", err)
		return nil, fmt.Errorf("get default audio endpoints: %w", err)
	}
	if defaultOutputEndpoint != nil {
		defer defaultOutputEndpoint.Release()
	}

	if defaultInputEndpoint != nil {
		defer defaultInputEndpoint.Release()
	}

	// get the master output session
	if defaultOutputEndpoint != nil {
		masterOut, err := sf.getMasterSession(defaultOutputEndpoint, masterSessionName, masterSessionName)
		if err != nil {
			return nil, fmt.Errorf("get master audio output session: %w", err)
		}
		masterOut.deviceGeneration = &sf.outputGeneration
		masterOut.generationAtDiscovery = outputGeneration
		sessions = append(sessions, masterOut)
	}

	// get the master input session, if a default input device exists
	if defaultInputEndpoint != nil {
		masterIn, err := sf.getMasterSession(defaultInputEndpoint, inputSessionName, inputSessionName)
		if err != nil {
			sf.logger.Warnw("Failed to get master audio input session", "error", err)
			return nil, fmt.Errorf("get master audio input session: %w", err)
		}

		masterIn.deviceGeneration = &sf.inputGeneration
		masterIn.generationAtDiscovery = inputGeneration
		sessions = append(sessions, masterIn)
	}

	// enumerate all devices and make their "master" sessions bindable by friendly name;
	// for output devices, this is also where we enumerate process sessions
	if err := sf.enumerateAndAddSessions(&sessions); err != nil {
		sf.logger.Warnw("Failed to enumerate device sessions", "error", err)
		return nil, fmt.Errorf("enumerate device sessions: %w", err)
	}

	complete = true
	return sessions, nil
}

func (sf *wcaSessionFinder) Release() error {
	if sf.mmDeviceEnumerator == nil {
		return nil
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := initializeCOM(); err != nil {
		return err
	}
	defer ole.CoUninitialize()
	defer func() {
		sf.mmDeviceEnumerator.Release()
		sf.mmDeviceEnumerator = nil
	}()

	if sf.mmNotificationClient != nil {
		// go-wca exposes the slot but its unregister wrapper is a stub.
		result, _, _ := syscall.SyscallN(sf.mmDeviceEnumerator.VTable().UnregisterEndpointNotificationCallback,
			uintptr(unsafe.Pointer(sf.mmDeviceEnumerator)),
			uintptr(unsafe.Pointer(sf.mmNotificationClient)))
		runtime.KeepAlive(sf.mmNotificationClient)
		if int32(result) < 0 {
			return fmt.Errorf("unregister Core Audio notifications: %w", ole.NewError(result))
		}
		sf.mmNotificationClient = nil
	}
	return nil
}

func (sf *wcaSessionFinder) getDeviceEnumerator() error {

	// get the IMMDeviceEnumerator (only once)
	if sf.mmDeviceEnumerator == nil {
		if err := wca.CoCreateInstance(
			wca.CLSID_MMDeviceEnumerator,
			0,
			wca.CLSCTX_ALL,
			wca.IID_IMMDeviceEnumerator,
			&sf.mmDeviceEnumerator,
		); err != nil {
			sf.logger.Warnw("Failed to call CoCreateInstance", "error", err)
			return fmt.Errorf("call CoCreateInstance: %w", err)
		}
	}

	return nil
}

func (sf *wcaSessionFinder) getDefaultAudioEndpoints() (*wca.IMMDevice, *wca.IMMDevice, error) {

	// get the default audio endpoints as IMMDevice instances
	var mmOutDevice *wca.IMMDevice
	var mmInDevice *wca.IMMDevice

	if err := sf.mmDeviceEnumerator.GetDefaultAudioEndpoint(wca.ERender, wca.EConsole, &mmOutDevice); err != nil {
		const endpointNotFound = 0x80070490
		var oleError *ole.OleError
		if !errors.As(err, &oleError) || uint32(oleError.Code()) != endpointNotFound {
			return nil, nil, fmt.Errorf("get default output endpoint: %w", err)
		}
	}

	// allow this call to fail (not all users have a microphone connected)
	if err := sf.mmDeviceEnumerator.GetDefaultAudioEndpoint(wca.ECapture, wca.EConsole, &mmInDevice); err != nil {
		sf.logger.Warn("No default input device detected, proceeding without it (\"mic\" will not work)")
		mmInDevice = nil
	}

	return mmOutDevice, mmInDevice, nil
}

func (sf *wcaSessionFinder) registerDefaultDeviceChangeCallback() error {
	client := wca.NewIMMNotificationClient(wca.IMMNotificationClientCallback{
		OnDefaultDeviceChanged: sf.defaultDeviceChangedCallback,
	})
	if err := sf.mmDeviceEnumerator.RegisterEndpointNotificationCallback(client); err != nil {
		return fmt.Errorf("call RegisterEndpointNotificationCallback: %w", err)
	}
	sf.mmNotificationClient = client
	return nil
}

func (sf *wcaSessionFinder) getMasterSession(mmDevice *wca.IMMDevice, key string, loggerKey string) (*masterSession, error) {

	var audioEndpointVolume *wca.IAudioEndpointVolume

	if err := mmDevice.Activate(wca.IID_IAudioEndpointVolume, wca.CLSCTX_ALL, nil, &audioEndpointVolume); err != nil {
		sf.logger.Warnw("Failed to activate AudioEndpointVolume for master session", "error", err)
		return nil, fmt.Errorf("activate master session: %w", err)
	}

	// create the master session
	return newMasterSession(sf.sessionLogger, audioEndpointVolume, sf.eventCtx, key, loggerKey), nil
}

func (sf *wcaSessionFinder) enumerateAndAddSessions(sessions *[]Session) error {
	var devices *wca.IMMDeviceCollection
	if err := sf.mmDeviceEnumerator.EnumAudioEndpoints(wca.EAll, wca.DEVICE_STATE_ACTIVE, &devices); err != nil {
		return fmt.Errorf("enumerate active audio endpoints: %w", err)
	}
	defer devices.Release()

	var count uint32
	if err := devices.GetCount(&count); err != nil {
		return fmt.Errorf("count active audio endpoints: %w", err)
	}
	for i := uint32(0); i < count; i++ {
		if err := sf.addEndpointSessions(devices, i, sessions); err != nil {
			sf.logger.Warnw("Could not enumerate audio endpoint", "index", i, "error", err)
		}
	}
	return nil
}

func (sf *wcaSessionFinder) addEndpointSessions(devices *wca.IMMDeviceCollection, index uint32, sessions *[]Session) error {
	var endpoint *wca.IMMDevice
	if err := devices.Item(index, &endpoint); err != nil {
		return fmt.Errorf("get audio endpoint: %w", err)
	}
	defer endpoint.Release()

	dispatch, err := endpoint.QueryInterface(wca.IID_IMMEndpoint)
	if err != nil {
		return fmt.Errorf("query audio endpoint interface: %w", err)
	}
	endpointType := (*wca.IMMEndpoint)(unsafe.Pointer(dispatch))
	defer endpointType.Release()

	var flow uint32
	if err := endpointType.GetDataFlow(&flow); err != nil {
		return fmt.Errorf("get endpoint direction: %w", err)
	}
	if flow == wca.ERender {
		if err := sf.enumerateAndAddProcessSessions(endpoint, sessions); err != nil {
			sf.logger.Debugw("Could not enumerate some process sessions", "index", index, "error", err)
		}
	}

	var properties *wca.IPropertyStore
	if err := endpoint.OpenPropertyStore(wca.STGM_READ, &properties); err != nil {
		return fmt.Errorf("open endpoint property store: %w", err)
	}
	defer properties.Release()

	name, err := audioPropertyString(properties, &wca.PKEY_Device_FriendlyName)
	if err != nil {
		return fmt.Errorf("get endpoint name: %w", err)
	}
	session, err := sf.getMasterSession(endpoint, name, fmt.Sprintf(deviceSessionFormat, strings.ToLower(name)))
	if err != nil {
		return err
	}
	*sessions = append(*sessions, session)
	return nil
}

var propVariantClear = syscall.NewLazyDLL("ole32.dll").NewProc("PropVariantClear")

func audioPropertyString(properties *wca.IPropertyStore, key *wca.PROPERTYKEY) (string, error) {
	var value wca.PROPVARIANT
	if err := properties.GetValue(key, &value); err != nil {
		return "", err
	}
	// go-wca's PROPVARIANT.String frees the underlying string itself.
	// Read it without taking ownership so PropVariantClear releases it once.
	var name string
	if value.VT == ole.VT_LPWSTR {
		name = wca.LPCWSTRToString(uintptr(value.Val), 4096)
	}
	_, _, _ = propVariantClear.Call(uintptr(unsafe.Pointer(&value)))
	if name == "" {
		return "", errors.New("audio property does not contain a device name")
	}
	return name, nil
}
func (sf *wcaSessionFinder) enumerateAndAddProcessSessions(
	endpoint *wca.IMMDevice,
	sessions *[]Session,
) error {

	// query the given IMMDevice's IAudioSessionManager2 interface
	var audioSessionManager2 *wca.IAudioSessionManager2

	if err := endpoint.Activate(
		wca.IID_IAudioSessionManager2,
		wca.CLSCTX_ALL,
		nil,
		&audioSessionManager2,
	); err != nil {

		sf.logger.Warnw("Failed to activate endpoint as IAudioSessionManager2", "error", err)
		return fmt.Errorf("activate endpoint: %w", err)
	}
	defer audioSessionManager2.Release()

	// get its IAudioSessionEnumerator
	var sessionEnumerator *wca.IAudioSessionEnumerator

	if err := audioSessionManager2.GetSessionEnumerator(&sessionEnumerator); err != nil {
		return err
	}
	defer sessionEnumerator.Release()

	// check how many audio sessions there are
	var sessionCount int

	if err := sessionEnumerator.GetCount(&sessionCount); err != nil {
		sf.logger.Warnw("Failed to get session count from session enumerator", "error", err)
		return fmt.Errorf("get session count: %w", err)
	}

	sf.logger.Debugw("Got session count from session enumerator", "count", sessionCount)

	// for each session:
	for sessionIdx := 0; sessionIdx < sessionCount; sessionIdx++ {

		// get the IAudioSessionControl
		var audioSessionControl *wca.IAudioSessionControl
		if err := sessionEnumerator.GetSession(sessionIdx, &audioSessionControl); err != nil {
			sf.logger.Warnw("Failed to get session from session enumerator",
				"error", err,
				"sessionIdx", sessionIdx)

			return fmt.Errorf("get session %d from enumerator: %w", sessionIdx, err)
		}

		// query its IAudioSessionControl2
		dispatch, err := audioSessionControl.QueryInterface(wca.IID_IAudioSessionControl2)
		audioSessionControl.Release()
		if err != nil {
			sf.logger.Warnw("Failed to query session's IAudioSessionControl2",
				"error", err,
				"sessionIdx", sessionIdx)

			return fmt.Errorf("query session %d IAudioSessionControl2: %w", sessionIdx, err)
		}

		// receive a useful object instead of our dispatch
		audioSessionControl2 := (*wca.IAudioSessionControl2)(unsafe.Pointer(dispatch))

		var pid uint32

		// get the session's PID
		if err := audioSessionControl2.GetProcessId(&pid); err != nil {

			// if this is the system sounds session, GetProcessId will error with an undocumented
			// AUDCLNT_S_NO_CURRENT_PROCESS (0x889000D) - this is fine, we actually want to treat it a bit differently
			// The first part of this condition will be true if the call to IsSystemSoundsSession fails
			// The second part will be true if the original error mesage from GetProcessId doesn't contain this magical
			// error code (in decimal format).
			isSystemSoundsErr := audioSessionControl2.IsSystemSoundsSession()
			if isSystemSoundsErr != nil && !strings.Contains(err.Error(), "143196173") {
				audioSessionControl2.Release()

				// of course, if it's not the system sounds session, we got a problem
				sf.logger.Warnw("Failed to query session's pid",
					"error", err,
					"isSystemSoundsError", isSystemSoundsErr,
					"sessionIdx", sessionIdx)

				return fmt.Errorf("query session %d pid: %w", sessionIdx, err)
			}

			// update 2020/08/31: this is also the exact case for UWP applications, so we should no longer override the PID.
			// it will successfully update whenever we call GetProcessId for e.g. Video.UI.exe, despite the error being non-nil.
		}

		// get its ISimpleAudioVolume
		dispatch, err = audioSessionControl2.QueryInterface(wca.IID_ISimpleAudioVolume)
		if err != nil {
			audioSessionControl2.Release()
			sf.logger.Warnw("Failed to query session's ISimpleAudioVolume",
				"error", err,
				"sessionIdx", sessionIdx)

			return fmt.Errorf("query session %d ISimpleAudioVolume: %w", sessionIdx, err)
		}

		// make it useful, again
		simpleAudioVolume := (*wca.ISimpleAudioVolume)(unsafe.Pointer(dispatch))

		// create the deej session object
		newSession, err := newWCASession(sf.sessionLogger, audioSessionControl2, simpleAudioVolume, pid, sf.eventCtx)
		if err != nil {
			audioSessionControl2.Release()
			simpleAudioVolume.Release()

			// this could just mean this process is already closed by now, and the session will be cleaned up later by the OS
			if !errors.Is(err, errNoSuchProcess) {
				sf.logger.Warnw("Failed to create new WCA session instance",
					"error", err,
					"sessionIdx", sessionIdx)

				return fmt.Errorf("create wca session for session %d: %w", sessionIdx, err)
			}

			// in this case, log it and release the session's handles, then skip to the next one
			sf.logger.Debugw("Process already exited, skipping session and releasing handles", "pid", pid)

			continue
		}

		// add it to our slice
		*sessions = append(*sessions, newSession)
	}

	return nil
}

func (sf *wcaSessionFinder) defaultDeviceChangedCallback(flow wca.EDataFlow, role wca.ERole, _ string) error {
	if role != wca.EConsole {
		return nil
	}
	switch flow {
	case wca.ERender:
		sf.outputGeneration.Add(1)
	case wca.ECapture:
		sf.inputGeneration.Add(1)
	default:
		return nil
	}
	select {
	case sf.deviceChanges <- struct{}{}:
	default:
	}
	return nil
}

func (sf *wcaSessionFinder) defaultDeviceChanges() <-chan struct{} { return sf.deviceChanges }
