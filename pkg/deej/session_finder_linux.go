package deej

import (
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/jfreymuth/pulse/proto"
	"go.uber.org/zap"
)

type paSessionFinder struct {
	logger *zap.SugaredLogger
	client *proto.Client
	conn   net.Conn
}

func newSessionFinder(logger *zap.SugaredLogger) (SessionFinder, error) {
	return &paSessionFinder{logger: logger.Named("pulse")}, nil
}

func (sf *paSessionFinder) connect() error {
	client, conn, err := proto.Connect("")
	if err != nil {
		return fmt.Errorf("connect to PulseAudio: %w", err)
	}

	client.SetTimeout(2 * time.Second)
	request := proto.SetClientName{Props: proto.PropList{
		"application.name": proto.PropListString("deej"),
	}}
	if err := client.Request(&request, &proto.SetClientNameReply{}); err != nil {
		_ = conn.Close()
		return fmt.Errorf("set PulseAudio client name: %w", err)
	}
	sf.client, sf.conn = client, conn
	return nil
}

func (sf *paSessionFinder) GetAllSessions() ([]Session, error) {
	if sf.client == nil {
		if err := sf.connect(); err != nil {
			return nil, err
		}
	}
	var server proto.GetServerInfoReply
	var sinks proto.GetSinkInfoListReply
	var sources proto.GetSourceInfoListReply
	var streams proto.GetSinkInputInfoListReply
	for _, query := range []struct {
		name    string
		request proto.RequestArgs
		reply   proto.Reply
	}{
		{"server", &proto.GetServerInfo{}, &server},
		{"output devices", &proto.GetSinkInfoList{}, &sinks},
		{"input devices", &proto.GetSourceInfoList{}, &sources},
		{"application streams", &proto.GetSinkInputInfoList{}, &streams},
	} {
		if err := sf.client.Request(query.request, query.reply); err != nil {
			_ = sf.Release()
			return nil, fmt.Errorf("get PulseAudio %s: %w", query.name, err)
		}
	}
	return sf.audioSessions(server, sinks, sources, streams), nil
}

func (sf *paSessionFinder) audioSessions(server proto.GetServerInfoReply, sinks proto.GetSinkInfoListReply, sources proto.GetSourceInfoListReply, streams proto.GetSinkInputInfoListReply) []Session {
	var sessions []Session
	for _, sink := range sinks {
		name := pulseName(sink.Device, sink.SinkName, sink.Properties)
		sessions = append(sessions, newMasterSession(sf.logger, sf.client, sink.SinkIndex, sink.Channels, true, name))
		if sink.SinkName == server.DefaultSinkName {
			sessions = append(sessions, newMasterSession(sf.logger, sf.client, sink.SinkIndex, sink.Channels, true, masterSessionName))
		}
	}
	for _, source := range sources {
		if source.SourceName == server.DefaultSourceName {
			sessions = append(sessions, newMasterSession(sf.logger, sf.client, source.SourceIndex, source.Channels, false, inputSessionName))
		}
		if source.MonitorSourceName != "" {
			continue
		}
		name := pulseName(source.Device, source.SourceName, source.Properties) + " (input)"
		sessions = append(sessions, newMasterSession(sf.logger, sf.client, source.SourceIndex, source.Channels, false, name))
	}
	for _, stream := range streams {
		for _, property := range []string{"application.process.binary", "application.id", "application.name"} {
			if value, ok := stream.Properties[property]; ok && value.String() != "" {
				sessions = append(sessions, newPASession(sf.logger, sf.client, stream.SinkInputIndex, stream.Channels, value.String()))
				break
			}
		}
	}
	return sessions
}

func pulseName(description, fallback string, properties proto.PropList) string {
	if description != "" {
		return description
	}
	if value, ok := properties["device.description"]; ok && value.String() != "" {
		return value.String()
	}
	return fallback
}

func (sf *paSessionFinder) Release() error {
	if sf.conn == nil {
		return nil
	}
	err := sf.conn.Close()
	sf.conn, sf.client = nil, nil
	if err != nil && !errors.Is(err, net.ErrClosed) {
		return fmt.Errorf("close PulseAudio connection: %w", err)
	}
	return nil
}
