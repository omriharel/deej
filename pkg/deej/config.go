package deej

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/spf13/viper"
	"go.uber.org/zap"
)

// CanonicalConfig provides application-wide access to configuration fields,
// as well as loading/file watching logic for deej's configuration file
type CanonicalConfig struct {
	SliderMapping *sliderMap

	ConnectionInfo struct {
		COMPort  string
		BaudRate int
	}

	InvertSliders bool

	NoiseReductionLevel string
	usbVendorID         uint16
	usbProductID        uint16

	logger             *zap.SugaredLogger
	notifier           Notifier
	stopWatcherChannel chan struct{}
	stopWatcherOnce    sync.Once
	lock               sync.RWMutex

	reloadConsumers []chan bool

	userConfig     *viper.Viper
	internalConfig *viper.Viper
}

const (
	userConfigFilepath = "config.yaml"
	internalConfigName = "preferences"

	configType = "yaml"

	configKeySliderMapping       = "slider_mapping"
	configKeyInvertSliders       = "invert_sliders"
	configKeyCOMPort             = "com_port"
	configKeyBaudRate            = "baud_rate"
	configKeyNoiseReductionLevel = "noise_reduction"

	defaultCOMPort  = "COM4"
	defaultBaudRate = 9600
)

// has to be defined as a non-constant because we're using path.Join
var internalConfigPath = path.Join(".", logDirectory)

// Keep the generated configuration small so it works as a starting point for
// any controller. The example in the repository also shows multi-app mappings.
const defaultUserConfig = `# Select the serial port used by your Arduino.
com_port: %s
baud_rate: 9600
invert_sliders: false
noise_reduction: default
slider_mapping:
  0: master
`

// NewConfig creates a config instance for the deej object and sets up viper instances for deej's config files
func NewConfig(logger *zap.SugaredLogger, notifier Notifier) (*CanonicalConfig, error) {
	logger = logger.Named("config")

	cc := &CanonicalConfig{
		logger:             logger,
		notifier:           notifier,
		reloadConsumers:    []chan bool{},
		stopWatcherChannel: make(chan struct{}),
	}

	// distinguish between the user-provided config (config.yaml) and the internal config (logs/preferences.yaml)
	userConfig := viper.New()
	userConfig.SetConfigFile(userConfigFilepath)

	userConfig.SetDefault(configKeySliderMapping, map[string][]string{})
	userConfig.SetDefault(configKeyInvertSliders, false)
	userConfig.SetDefault(configKeyCOMPort, defaultCOMPort)
	userConfig.SetDefault(configKeyBaudRate, defaultBaudRate)

	internalConfig := viper.New()
	internalConfig.SetConfigName(internalConfigName)
	internalConfig.SetConfigType(configType)
	internalConfig.AddConfigPath(internalConfigPath)

	cc.userConfig = userConfig
	cc.internalConfig = internalConfig

	logger.Debug("Created config instance")

	return cc, nil
}

// Load reads deej's config files from disk and tries to parse them
func (cc *CanonicalConfig) Load() error {
	cc.lock.Lock()
	defer cc.lock.Unlock()

	cc.logger.Debugw("Loading config", "path", userConfigFilepath)

	// load the user config
	if err := cc.userConfig.ReadInConfig(); err != nil {
		cc.logger.Warnw("Viper failed to read user config", "error", err)

		// if the error is yaml-format-related, show a sensible error. otherwise, show 'em to the logs
		if strings.Contains(err.Error(), "yaml:") {
			cc.notifier.Notify("Invalid configuration!",
				fmt.Sprintf("Please make sure %s is in a valid YAML format.", userConfigFilepath))
		} else {
			cc.notifier.Notify("Error loading configuration!", "Please check deej's logs for more details.")
		}

		return fmt.Errorf("read user config: %w", err)
	}

	// load the internal config - this doesn't have to exist, so it can error
	if err := cc.internalConfig.ReadInConfig(); err != nil {
		cc.logger.Debugw("Viper failed to read internal config", "error", err, "reminder", "this is fine")
	}

	// canonize the configuration with viper's helpers
	if err := cc.populateFromVipers(); err != nil {
		cc.logger.Warnw("Failed to populate config fields", "error", err)
		return fmt.Errorf("populate config fields: %w", err)
	}

	cc.logger.Info("Loaded config successfully")
	cc.logger.Infow("Config values",
		"sliderMapping", cc.SliderMapping,
		"connectionInfo", cc.ConnectionInfo,
		"invertSliders", cc.InvertSliders)

	return nil
}

// createDefaultConfig is used only at startup. An editor temporarily removing
// config.yaml during a reload should never cause deej to recreate it.
func createDefaultConfig(filename string) error {
	file, err := os.OpenFile(filename, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	port := defaultCOMPort
	if runtime.GOOS == "linux" {
		port = "/dev/ttyUSB0"
	}
	_, writeErr := fmt.Fprintf(file, defaultUserConfig, port)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

type serialSettings struct {
	port           string
	baudRate       int
	usbVendorID    uint16
	usbProductID   uint16
	invert         bool
	noiseReduction string
}

func (cc *CanonicalConfig) serialSettings() serialSettings {
	cc.lock.RLock()
	defer cc.lock.RUnlock()
	return serialSettings{
		port:           cc.ConnectionInfo.COMPort,
		baudRate:       cc.ConnectionInfo.BaudRate,
		usbVendorID:    cc.usbVendorID,
		usbProductID:   cc.usbProductID,
		invert:         cc.InvertSliders,
		noiseReduction: cc.NoiseReductionLevel,
	}
}

func (cc *CanonicalConfig) sliderMapping() *sliderMap {
	cc.lock.RLock()
	defer cc.lock.RUnlock()
	return cc.SliderMapping
}

// SubscribeToChanges allows external components to receive updates when the config is reloaded
func (cc *CanonicalConfig) SubscribeToChanges() chan bool {
	cc.lock.Lock()
	defer cc.lock.Unlock()
	c := make(chan bool, 1)
	cc.reloadConsumers = append(cc.reloadConsumers, c)

	return c
}

// WatchConfigFileChanges starts watching for configuration file changes
// and attempts reloading the config when they happen
func (cc *CanonicalConfig) WatchConfigFileChanges() {
	cc.lock.RLock()
	filename := cc.userConfig.ConfigFileUsed()
	cc.lock.RUnlock()

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		cc.logger.Warnw("Could not create config watcher", "error", err)
		return
	}
	defer watcher.Close()

	// Watch the directory so atomic editor saves that replace config.yaml
	// are picked up alongside ordinary writes.
	if err := watcher.Add(filepath.Dir(filename)); err != nil {
		cc.logger.Warnw("Could not watch config directory", "error", err)
		return
	}

	const debounce = 150 * time.Millisecond
	timer := time.NewTimer(debounce)
	timer.Stop()
	defer timer.Stop()
	var reload <-chan time.Time

	for {
		select {
		case <-cc.stopWatcherChannel:
			return
		case event, ok := <-watcher.Events:
			if !ok {
				return
			}
			if sameConfigFile(event.Name, filename) && event.Op&(fsnotify.Write|fsnotify.Create|fsnotify.Rename) != 0 {
				if reload != nil && !timer.Stop() {
					<-timer.C
				}
				timer.Reset(debounce)
				reload = timer.C
			}
		case err, ok := <-watcher.Errors:
			if !ok {
				return
			}
			cc.logger.Warnw("Config watcher error", "error", err)
		case <-reload:
			reload = nil
			if err := cc.Load(); err != nil {
				cc.logger.Warnw("Failed to reload config file", "error", err)
				continue
			}
			cc.onConfigReloaded()
			cc.notifier.Notify("Configuration reloaded!", "Your changes have been applied.")
		}
	}
}

func sameConfigFile(eventPath, configPath string) bool {
	eventName, configName := filepath.Base(eventPath), filepath.Base(configPath)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(eventName, configName)
	}
	return eventName == configName
}

// StopWatchingConfigFile signals our filesystem watcher to stop
func (cc *CanonicalConfig) StopWatchingConfigFile() {
	cc.stopWatcherOnce.Do(func() { close(cc.stopWatcherChannel) })
}

func (cc *CanonicalConfig) populateFromVipers() error {
	vendorID, productID := uint16(0x1A86), uint16(0x7523) // CH340, as used in the fork's default
	for key, id := range map[string]*uint16{"com.vid": &vendorID, "com.pid": &productID} {
		if cc.userConfig.IsSet(key) {
			parsed, err := parseUSBID(cc.userConfig.Get(key))
			if err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
			*id = parsed
		}
	}

	userMapping, err := cc.readSliderMapping()
	if err != nil {
		return err
	}

	cc.SliderMapping = sliderMapFromConfigs(
		userMapping,
		cc.internalConfig.GetStringMapStringSlice(configKeySliderMapping),
	)

	// get the rest of the config fields - viper saves us a lot of effort here
	cc.ConnectionInfo.COMPort = strings.TrimSpace(cc.userConfig.GetString(configKeyCOMPort))
	cc.ConnectionInfo.BaudRate = cc.userConfig.GetInt(configKeyBaudRate)
	if cc.userConfig.IsSet("com.port") {
		cc.ConnectionInfo.COMPort = strings.TrimSpace(cc.userConfig.GetString("com.port"))
	}
	if cc.userConfig.IsSet("com.baud_rate") {
		cc.ConnectionInfo.BaudRate = cc.userConfig.GetInt("com.baud_rate")
	}
	if cc.ConnectionInfo.BaudRate <= 0 {
		cc.logger.Warnw("Invalid baud rate specified, using default value",
			"key", configKeyBaudRate,
			"invalidValue", cc.ConnectionInfo.BaudRate,
			"defaultValue", defaultBaudRate)

		cc.ConnectionInfo.BaudRate = defaultBaudRate
	}

	cc.InvertSliders = cc.userConfig.GetBool(configKeyInvertSliders)
	cc.NoiseReductionLevel = cc.userConfig.GetString(configKeyNoiseReductionLevel)
	cc.usbVendorID, cc.usbProductID = vendorID, productID

	cc.logger.Debug("Populated config fields from vipers")

	return nil
}

func (cc *CanonicalConfig) readSliderMapping() (map[string][]string, error) {
	if !cc.userConfig.IsSet("profiles") {
		if cc.userConfig.GetString("active_profile") != "" {
			return nil, errors.New("active_profile requires a profiles list")
		}
		return cc.userConfig.GetStringMapStringSlice(configKeySliderMapping), nil
	}

	var profiles []struct {
		Name          string
		SliderMapping map[string][]string `mapstructure:"slider_mapping"`
	}
	if err := cc.userConfig.UnmarshalKey("profiles", &profiles); err != nil {
		return nil, fmt.Errorf("read profiles: %w", err)
	}
	active := strings.ToLower(strings.TrimSpace(cc.userConfig.GetString("active_profile")))
	var selected map[string][]string
	names := make(map[string]bool, len(profiles))
	found := false
	for index, profile := range profiles {
		name := strings.ToLower(strings.TrimSpace(profile.Name))
		if name == "" || names[name] {
			return nil, fmt.Errorf("profile %d must have a unique, nonempty name", index+1)
		}
		names[name] = true
		if (active == "" && index == 0) || name == active {
			selected, found = profile.SliderMapping, true
		}
	}
	if !found {
		return nil, fmt.Errorf("no mapping profile matches %q", active)
	}
	return selected, nil
}

func parseUSBID(raw interface{}) (uint16, error) {
	switch value := raw.(type) {
	case int:
		if value >= 0 && value <= 0xffff {
			return uint16(value), nil
		}
	case string:
		value = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(value)), "0x")
		if id, err := strconv.ParseUint(value, 16, 16); err == nil {
			return uint16(id), nil
		}
	}
	return 0, fmt.Errorf("invalid USB identifier %v (expected a four-digit hexadecimal ID)", raw)
}

func (cc *CanonicalConfig) onConfigReloaded() {
	cc.lock.RLock()
	defer cc.lock.RUnlock()
	cc.logger.Debug("Notifying consumers about configuration reload")

	for _, consumer := range cc.reloadConsumers {
		select {
		case consumer <- true:
		default: // A pending notification already tells the consumer to read the latest values.
		}
	}
}
