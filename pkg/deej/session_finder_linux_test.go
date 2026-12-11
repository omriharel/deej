package deej

import (
	"reflect"
	"testing"

	"github.com/jfreymuth/pulse/proto"
	"go.uber.org/zap"
)

func TestPulseAudioSessionNames(t *testing.T) {
	sf := &paSessionFinder{logger: zap.NewNop().Sugar()}
	sessions := sf.audioSessions(
		proto.GetServerInfoReply{DefaultSinkName: "usb-speaker", DefaultSourceName: "usb-mic"},
		proto.GetSinkInfoListReply{{SinkName: "usb-speaker", Device: "USB Audio"}},
		proto.GetSourceInfoListReply{
			{SourceName: "usb-mic", Device: "USB Audio"},
			{SourceName: "loopback", MonitorSourceName: "usb-speaker"},
		},
		proto.GetSinkInputInfoListReply{
			{Properties: proto.PropList{"application.id": proto.PropListString("app.example")}},
		},
	)
	var keys []string
	for _, session := range sessions {
		keys = append(keys, session.Key())
	}
	if want := []string{"usb audio", "master", "mic", "usb audio (input)", "app.example"}; !reflect.DeepEqual(keys, want) {
		t.Fatalf("audio session names = %v, want %v", keys, want)
	}
	if got := parseChannelVolumes(nil); got != -1 {
		t.Errorf("empty channel volume = %v, want -1", got)
	}
}
