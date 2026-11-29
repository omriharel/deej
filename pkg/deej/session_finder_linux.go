package deej

import (
	"fmt"
	"io/ioutil"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jfreymuth/pulse/proto"
	"go.uber.org/zap"
)

type paSessionFinder struct {
	logger        *zap.SugaredLogger
	sessionLogger *zap.SugaredLogger

	client *proto.Client
	conn   net.Conn
}

func newSessionFinder(logger *zap.SugaredLogger) (SessionFinder, error) {
	client, conn, err := proto.Connect("")
	if err != nil {
		logger.Warnw("Failed to establish PulseAudio connection", "error", err)
		return nil, fmt.Errorf("establish PulseAudio connection: %w", err)
	}

	request := proto.SetClientName{
		Props: proto.PropList{
			"application.name": proto.PropListString("deej"),
		},
	}
	reply := proto.SetClientNameReply{}

	if err := client.Request(&request, &reply); err != nil {
		return nil, err
	}

	sf := &paSessionFinder{
		logger:        logger.Named("session_finder"),
		sessionLogger: logger.Named("sessions"),
		client:        client,
		conn:          conn,
	}

	sf.logger.Debug("Created PA session finder instance")

	return sf, nil
}

func (sf *paSessionFinder) GetAllSessions() ([]Session, error) {
	sessions := []Session{}

	// get the master sink session
	masterSink, err := sf.getMasterSinkSession()
	if err == nil {
		sessions = append(sessions, masterSink)
	} else {
		sf.logger.Warnw("Failed to get master audio sink session", "error", err)
	}

	// get the master source session
	masterSource, err := sf.getMasterSourceSession()
	if err == nil {
		sessions = append(sessions, masterSource)
	} else {
		sf.logger.Warnw("Failed to get master audio source session", "error", err)
	}

	// enumerate sink inputs and add sessions along the way
	if err := sf.enumerateAndAddSessions(&sessions); err != nil {
		sf.logger.Warnw("Failed to enumerate audio sessions", "error", err)
		return nil, fmt.Errorf("enumerate audio sessions: %w", err)
	}

	return sessions, nil
}

func (sf *paSessionFinder) Release() error {
	if err := sf.conn.Close(); err != nil {
		sf.logger.Warnw("Failed to close PulseAudio connection", "error", err)
		return fmt.Errorf("close PulseAudio connection: %w", err)
	}

	sf.logger.Debug("Released PA session finder instance")

	return nil
}

func (sf *paSessionFinder) getMasterSinkSession() (Session, error) {
	request := proto.GetSinkInfo{
		SinkIndex: proto.Undefined,
	}
	reply := proto.GetSinkInfoReply{}

	if err := sf.client.Request(&request, &reply); err != nil {
		sf.logger.Warnw("Failed to get master sink info", "error", err)
		return nil, fmt.Errorf("get master sink info: %w", err)
	}

	// create the master sink session
	sink := newMasterSession(sf.sessionLogger, sf.client, reply.SinkIndex, reply.Channels, true)

	return sink, nil
}

func (sf *paSessionFinder) getMasterSourceSession() (Session, error) {
	request := proto.GetSourceInfo{
		SourceIndex: proto.Undefined,
	}
	reply := proto.GetSourceInfoReply{}

	if err := sf.client.Request(&request, &reply); err != nil {
		sf.logger.Warnw("Failed to get master source info", "error", err)
		return nil, fmt.Errorf("get master source info: %w", err)
	}

	// create the master source session
	source := newMasterSession(sf.sessionLogger, sf.client, reply.SourceIndex, reply.Channels, false)

	return source, nil
}

func (sf *paSessionFinder) enumerateAndAddSessions(sessions *[]Session) error {
	request := proto.GetSinkInputInfoList{}
	reply := proto.GetSinkInputInfoListReply{}

	if err := sf.client.Request(&request, &reply); err != nil {
		sf.logger.Warnw("Failed to get sink input list", "error", err)
		return fmt.Errorf("get sink input list: %w", err)
	}

	for _, info := range reply {
		binaryNameString := propString(info.Properties, "application.process.binary")
		appNameString := propString(info.Properties, "application.name")

		// Some native PipeWire clients (notably Flatpak apps like Spotify)
		// don't set application.process.binary, only application.name.
		// Fall back to the name so those sessions aren't silently dropped.
		// (Adapted from omriharel/deej PR #172.)
		//
		// Other clients (Tauon via BASS is one) set neither property on the
		// sink input. The owning PipeWire client still has the real identity,
		// so ask it for the application name, binary, and PID.
		var pidAliases []string
		if binaryNameString == "" || appNameString == "" {
			clientAppName, clientBinaryName, clientPID := sf.getClientIdentity(info.ClientIndex)

			if binaryNameString == "" {
				binaryNameString = clientBinaryName
			}

			if appNameString == "" {
				appNameString = clientAppName
			}

			pidAliases = processAliasesForPID(clientPID)
		}

		processName, aliases := sinkInputSessionNames(
			binaryNameString,
			appNameString,
			info.MediaName,
			propString(info.Properties, "node.name"),
			pidAliases,
		)

		if processName == "" {
			sf.logger.Warnw("Failed to get sink input's process name",
				"sinkInputIndex", info.SinkInputIndex)

			continue
		}

		// create the deej session object. Keep the application name and PID
		// aliases: Wine/Proton games often expose "wine64-preloader" as the
		// binary while the useful name is the window/application name, and
		// clients like Tauon expose "tauon" to PipeWire but run as "tauonmb".
		newSession := newPASession(
			sf.sessionLogger,
			sf.client,
			info.SinkInputIndex,
			info.Channels,
			processName,
			aliases)

		// add it to our slice
		*sessions = append(*sessions, newSession)

	}

	return nil
}

// getClientIdentity asks PipeWire/PulseAudio for the client that owns a sink
// input. Some clients only set media.name/node.name on the stream, while the
// owning client carries application.name, application.process.binary, and the
// process ID.
func (sf *paSessionFinder) getClientIdentity(clientIndex uint32) (appName string, binaryName string, pid int) {
	if clientIndex == 0 {
		return "", "", 0
	}

	request := proto.GetClientInfo{ClientIndex: clientIndex}
	reply := proto.GetClientInfoReply{}

	if err := sf.client.Request(&request, &reply); err != nil {
		sf.logger.Debugw("Failed to get sink input client info",
			"clientIndex", clientIndex,
			"error", err)

		return "", "", 0
	}

	appName = propString(reply.Properties, "application.name")
	binaryName = propString(reply.Properties, "application.process.binary")

	if pidValue := propString(reply.Properties, "application.process.id"); pidValue != "" {
		if parsedPID, err := strconv.Atoi(pidValue); err == nil {
			pid = parsedPID
		}
	}

	return appName, binaryName, pid
}

func propString(props proto.PropList, key string) string {
	value, ok := props[key]
	if !ok {
		return ""
	}

	return value.String()
}

// sinkInputSessionNames picks the name deej uses for a sink input and the
// aliases it can be addressed by. Stream-level properties come first, then
// media.name/node.name as a last resort for clients that expose nothing else.
func sinkInputSessionNames(binaryName string, appName string, mediaName string, nodeName string, extraAliases []string) (string, []string) {
	processName := binaryName
	if processName == "" {
		processName = appName
	}
	if processName == "" {
		processName = mediaName
	}
	if processName == "" {
		processName = nodeName
	}

	aliases := []string{processName, appName}
	aliases = append(aliases, extraAliases...)

	return processName, aliases
}

// processAliasesForPID returns the process's comm and executable basename.
// These let a config target match the name the user sees in tools like ps or
// niri even when the audio client advertises a shorter application name
// (for example, Tauon runs as "tauonmb" but identifies itself as "tauon").
func processAliasesForPID(pid int) []string {
	if pid <= 0 {
		return nil
	}

	aliases := []string{}

	if data, err := ioutil.ReadFile(fmt.Sprintf("/proc/%d/comm", pid)); err == nil {
		if name := strings.TrimSpace(string(data)); name != "" {
			aliases = append(aliases, name)
		}
	}

	if executable, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); err == nil {
		if name := filepath.Base(executable); name != "" {
			aliases = append(aliases, name)
		}
	}

	return aliases
}
