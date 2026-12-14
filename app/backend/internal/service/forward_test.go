package service

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"livems/internal/models"
	"livems/internal/zlm"
)

func mediaWithVideo(name string) zlm.MediaInfo {
	return zlm.MediaInfo{Tracks: []zlm.Track{{CodecType: 1, Ready: true}, {CodecType: 0, Ready: true, CodecIDName: name}}}
}

func TestForwardRouteAndStreamCopy(t *testing.T) {
	for _, tc := range []struct{ scheme, codec, channel, tag string }{
		{"rtmp", "H264", "zlm", ""}, {"rtmps", "H264", "ffmpeg", ""},
		{"rtmp", "H265", "ffmpeg-hevc", "hvc1"}, {"rtmps", "HEVC", "ffmpeg-hevc", "hvc1"},
		{"rtmp", "AV1", "ffmpeg-av1", "av01"}, {"rtmps", "AV1", "ffmpeg-av1", "av01"},
	} {
		f := &models.StreamForward{DstURL: tc.scheme + "://localhost/live/test", TimeoutSec: 5}
		channel, tag := forwardRoute(f, mediaWithVideo(tc.codec))
		if channel != tc.channel || tag != tc.tag {
			t.Fatalf("%+v: %s %s", tc, channel, tag)
		}
		if channel == "zlm" {
			continue
		}
		args := forwardArgs(f, "local", tag)
		joined := strings.Join(args, " ")
		if !strings.Contains(joined, "-c copy") || !strings.Contains(joined, "-progress pipe:1") {
			t.Fatal(joined)
		}
		if tag != "" && (!slices.Contains(args, "0:v:0") || !strings.Contains(joined, "-rtmp_enhanced_codecs "+tag)) {
			t.Fatal(joined)
		}
	}
	m := mediaWithVideo("H265")
	m.Tracks[1].Ready = false
	if path, _ := forwardRoute(&models.StreamForward{}, m); path != "" {
		t.Fatal("视频尚未就绪，不应按纯音频发起转推")
	}
}

func TestForwardCounters(t *testing.T) {
	now := time.Unix(1000, 0)
	f := &models.StreamForward{RetryStreak: 3, RetryTimes: 4}
	r := forwardRuntime{sampleAt: now}
	r.observe(f, now.Add(2*time.Second), 350000)
	if f.RunStatus == "running" || f.Bitrate != 0 {
		t.Fatal("单次突发发送误判运行中")
	}
	r.observe(f, now.Add(4*time.Second), 600000)
	if f.Bitrate != 1000000 || f.TotalBytes != 600000 || f.RunStatus != "running" || f.RetryStreak != 0 || f.RetryTimes != 4 {
		t.Fatalf("%+v", f)
	}
	r.observe(f, now.Add(6*time.Second), 600000)
	if f.Bitrate != 0 || f.RunStatus != "reconnecting" || f.LastActiveAt != 1004 {
		t.Fatalf("%+v", f)
	}
	r.observe(f, now.Add(8*time.Second), 5000)
	if f.TotalBytes != 605000 || f.Bitrate != 0 {
		t.Fatalf("计数回绕 %+v", f)
	}
	r.observe(f, now.Add(22*time.Second), 5000)
	if f.RunStatus != "failed" || f.NoOutputSince != 1006 {
		t.Fatalf("未持续告警 %+v", f)
	}
	r.observe(f, now.Add(24*time.Second), 255000)
	r.observe(f, now.Add(26*time.Second), 505000)
	if f.RunStatus != "running" || f.NoOutputSince != 0 || f.TotalBytes != 1105000 {
		t.Fatalf("恢复失败 %+v", f)
	}
}

func TestZLMRePublishDoesNotConfirmRunning(t *testing.T) {
	s := ForwardService{}
	now := time.Unix(1000, 0)
	f := &models.StreamForward{ZLMKey: "key", Channel: "zlm", RunStatus: "running", RetryCount: -1, TimeoutSec: 60}
	r := &forwardRuntime{sampleAt: now, progressAt: now, growing: 2}
	for i := 1; i <= 10; i++ {
		p := zlm.PusherStats{Status: 0, Republish: i, TotalBytes: int64(400000 + i)}
		s.reconcile(context.Background(), f, r, mediaWithVideo("H264"), true, p, true, now.Add(time.Duration(i)*2*time.Second))
		if f.RunStatus == "running" || f.Bitrate != 0 || f.RetryTimes != i {
			t.Fatalf("短连接被识别为有效输出 %+v", f)
		}
	}
	if f.RunStatus != "failed" || f.NoOutputSince != 1002 {
		t.Fatalf("%+v", f)
	}
}

func TestForwardRetryLimitAndOffline(t *testing.T) {
	now := time.Unix(1000, 0)
	f := &models.StreamForward{ZLMKey: "old", RunStatus: "running", RetryCount: 1, RetryStreak: 1, RetryTimes: 2}
	r := &forwardRuntime{}
	s := ForwardService{}
	for _, elapsed := range []time.Duration{0, 2 * time.Second, 20 * time.Second} {
		s.reconcile(context.Background(), f, r, mediaWithVideo("H264"), true, zlm.PusherStats{}, false, now.Add(elapsed))
		if f.RunStatus != "failed" || f.ZLMKey != "" || f.RetryTimes != 2 {
			t.Fatalf("%+v", f)
		}
	}
	s.reconcile(context.Background(), f, r, zlm.MediaInfo{}, false, zlm.PusherStats{}, false, now.Add(time.Minute))
	if f.RunStatus != "idle" || f.RetryStreak != 0 || f.RetryTimes != 2 || f.NoOutputSince == 0 {
		t.Fatalf("%+v", f)
	}
}

func TestForwardProgressAndErrorPrivacy(t *testing.T) {
	var progress progressWriter
	for _, chunk := range []string{"frame=12\ntotal_si", "ze=123456\r\nprogress=continue\ntotal_size=N/A\n", "total_size=-55\n"} {
		_, _ = progress.Write([]byte(chunk))
	}
	if n := progress.bytes.Load(); n != 123456 {
		t.Fatalf("progress %d", n)
	}
	for _, raw := range []string{"rtmp://localhost/live/SENSITIVE: Broken pipe", "GET ?token=SENSITIVE", "secret=SENSITIVE connection refused"} {
		msg := forwardReason(raw, "转推中断")
		if strings.Contains(msg, "SENSITIVE") || msg == "" {
			t.Fatal(msg)
		}
	}
}
