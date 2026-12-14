package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"livems/internal/models"
	"livems/internal/pkg/logger"
	"livems/internal/zlm"
)

const (
	outputAlarm  = 15 * time.Second
	retryDelay   = 5 * time.Second
	samplePeriod = 2 * time.Second
)

var forwardWake = make(chan struct{}, 1)
var forwardSampling sync.Map // 同一任务最多一个在途采样
var forwardRuntimes sync.Map // uint64 -> *forwardRuntime，读写由对应任务锁保护

func wakeForwards() {
	select {
	case forwardWake <- struct{}{}:
	default:
	}
}

type forwardRuntime struct {
	proc       *forwardProc
	next       time.Time
	sampleAt   time.Time
	progressAt time.Time
	raw        int64
	republish  int
	growing    int
	retry      bool
}

type sourceID struct{ vhost, app, stream string }

func forwardRoute(f *models.StreamForward, m zlm.MediaInfo) (channel, fourCC string) {
	ready := false
	for _, t := range m.Tracks {
		if !t.IsVideo() {
			ready = ready || t.Ready
			continue
		}
		if !t.Ready || t.CodecIDName == "" {
			return "", ""
		}
		switch strings.ToUpper(t.CodecIDName) {
		case "H265", "HEVC", "H.265":
			return "ffmpeg-hevc", "hvc1"
		case "AV1", "AV01":
			return "ffmpeg-av1", "av01"
		}
		ready = true
		break
	}
	if !ready {
		return "", ""
	}
	if forwardSchema(f.DstURL) == "rtmps" {
		return "ffmpeg", ""
	}
	return "zlm", ""
}

// Monitor 合并回调与轮询。每轮只查询一次媒体列表和代理列表，单路握手不阻塞其他任务。
func (s *ForwardService) Monitor() func() {
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		tick := time.NewTicker(samplePeriod)
		defer tick.Stop()
		for ctx.Err() == nil {
			s.sampleAll(ctx, &wg)
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			case <-forwardWake:
			}
		}
	}()
	return func() { cancel(); wg.Wait() }
}

func (s *ForwardService) sampleAll(ctx context.Context, wg *sync.WaitGroup) {
	tasks, err := s.repo.ListEnabled()
	if err != nil || len(tasks) == 0 {
		return
	}
	poll, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	media, mediaErr := s.zlmClient.GetMediaList(poll, "rtmp", "", "", "")
	sources := map[sourceID]zlm.MediaInfo{}
	for _, m := range media {
		sources[sourceID{m.Vhost, m.App, m.Stream}] = m
	}
	proxies := map[string]zlm.PusherStats{}
	var proxyErr error
	for _, f := range tasks {
		if f.ZLMKey == "" || f.ZLMKey == "ffmpeg" {
			continue
		}
		var list []zlm.PusherStats
		list, proxyErr = s.zlmClient.ListStreamPusherProxy(poll, "")
		for _, p := range list {
			proxies[p.Key] = p
		}
		break
	}
	for _, task := range tasks {
		if _, busy := forwardSampling.LoadOrStore(task.ID, true); busy {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer forwardSampling.Delete(task.ID)
			defer lockForward(task.ID)()
			// 跳过采样期间被编辑、启停或被另一轮同步更新的任务。
			f, err := s.repo.GetByID(task.ID)
			if err != nil || *f != task || ctx.Err() != nil {
				return
			}
			state, _ := forwardRuntimes.LoadOrStore(f.ID, &forwardRuntime{})
			r := state.(*forwardRuntime)
			m, online := sources[sourceID{f.SrcVhost, f.SrcApp, f.SrcStream}]
			p, exists := proxies[f.ZLMKey]
			now := time.Now()
			if mediaErr != nil || (proxyErr != nil && f.ZLMKey != "" && f.ZLMKey != "ffmpeg") {
				if r.proc != nil {
					s.sampleProcess(f, r, now)
				} else {
					markNoOutput(f, now, "unknown")
					f.LastError = "无法获取 ZLM 监测数据，输出状态未知"
					r.growing = 0
				}
			} else {
				s.reconcile(ctx, f, r, m, online, p, exists, now)
			}
			if *f != task {
				if err := s.repo.SaveRuntime(f); err != nil {
					logger.Warn("保存转推状态失败 id=%d", f.ID)
				}
				if f.LastError != "" && (f.LastError != task.LastError || f.RunStatus == "failed" && task.RunStatus != "failed") {
					_ = s.logRepo.CreateTaskError("forward", f.ID, f.Name, "warn", f.LastError)
				}
			}
		}()
	}
}

func markNoOutput(f *models.StreamForward, now time.Time, status string) {
	f.Bitrate = 0
	if f.NoOutputSince == 0 {
		f.NoOutputSince = now.Unix()
	}
	f.RunStatus = status
	if now.Unix()-f.NoOutputSince >= int64(outputAlarm/time.Second) && status != "idle" && status != "unknown" {
		f.RunStatus = "failed"
		if f.LastError == "" {
			f.LastError = "持续未检测到有效发送数据"
		}
	}
}

// 只按本连接的字节增量计速。握手、首个 GOP 或重连后的计数重置不能证明持续输出。
func (r *forwardRuntime) observe(f *models.StreamForward, now time.Time, raw int64) {
	elapsed := now.Sub(r.sampleAt)
	if elapsed < time.Second && raw >= r.raw {
		return
	}
	delta := raw - r.raw
	if delta < 0 {
		r.growing = 0
		delta = raw
		elapsed = 0
	}
	f.TotalBytes += delta
	r.raw = raw
	r.sampleAt = now
	if delta > 0 && elapsed > 0 {
		r.growing++
		if r.growing >= 2 {
			r.progressAt = now
			f.Bitrate = int64(float64(delta) * 8 / elapsed.Seconds())
			f.LastActiveAt = now.Unix()
			f.NoOutputSince = 0
			f.RunStatus = "running"
			f.RetryStreak = 0
			r.retry = false
			return
		}
	} else {
		r.growing = 0
	}
	status := "connecting"
	if r.retry || f.RunStatus == "running" || f.RunStatus == "reconnecting" {
		status = "reconnecting"
	}
	markNoOutput(f, now, status)
}

func exhausted(f *models.StreamForward) bool {
	return f.RetryCount >= 0 && f.RetryStreak >= f.RetryCount
}

func (r *forwardRuntime) failed(f *models.StreamForward, now time.Time, reason string) {
	*r = forwardRuntime{retry: true, next: now.Add(retryDelay)}
	f.ZLMKey = ""
	f.LastError = reason
	markNoOutput(f, now, "reconnecting")
	if exhausted(f) {
		f.RunStatus = "failed"
	}
}

func (s *ForwardService) reconcile(ctx context.Context, f *models.StreamForward, r *forwardRuntime, m zlm.MediaInfo, online bool, p zlm.PusherStats, exists bool, now time.Time) {
	channel, fourCC := forwardRoute(f, m)
	if !online {
		if f.ZLMKey != "" || r.proc != nil {
			if err := s.disconnect(f, r); err != nil {
				markNoOutput(f, now, "reconnecting")
				f.LastError = err.Error()
				return
			}
			f.LastError = "源流已离线，等待恢复"
			markNoOutput(f, now, "idle")
		}
		*r = forwardRuntime{}
		f.RunStatus = "idle"
		f.Bitrate = 0
		f.RetryStreak = 0
		return
	}
	if channel == "" {
		markNoOutput(f, now, "connecting")
		f.LastError = "等待源流音视频轨道就绪"
		return
	}
	previous := f.Channel
	if previous == "" && f.ZLMKey != "" {
		previous = "zlm"
		if f.ZLMKey == "ffmpeg" {
			previous = "ffmpeg"
		}
	}
	if previous != "" && previous != channel {
		if err := s.disconnect(f, r); err != nil {
			markNoOutput(f, now, "reconnecting")
			f.LastError = err.Error()
			return
		}
		*r = forwardRuntime{}
		f.RetryStreak = 0
		f.RunStatus = "connecting"
	}
	f.Channel = channel
	if r.proc != nil {
		s.sampleProcess(f, r, now)
		return
	}
	// 后端重启后未接管的 FFmpeg 子进程需要重新创建。
	if f.ZLMKey == "ffmpeg" {
		f.ZLMKey = ""
		f.RunStatus = "connecting"
	}
	if f.ZLMKey != "" {
		if !exists {
			r.failed(f, now, "下游连接中断，ZLM 转推代理已关闭")
			return
		}
		if r.sampleAt.IsZero() { // 接管升级前的代理，已有计数仅作基线
			r.sampleAt = now
			r.progressAt = now
			r.raw = p.TotalBytes
			r.republish = p.Republish
			markNoOutput(f, now, "connecting")
		}
		if p.Status != 0 || p.Republish != r.republish {
			if p.Republish > r.republish {
				f.RetryTimes += p.Republish - r.republish
				f.RetryStreak += p.Republish - r.republish
			}
			r.republish = p.Republish
			r.raw = p.TotalBytes
			r.growing = 0
			r.sampleAt = now
			r.retry = true
			markNoOutput(f, now, "reconnecting")
			f.LastError = "ZLM 检测到下游连接中断"
		} else {
			r.observe(f, now, p.TotalBytes)
		}
		if now.Sub(r.progressAt) > stallTimeout(f) {
			if err := s.disconnect(f, r); err != nil {
				f.LastError = err.Error()
				return
			}
			r.failed(f, now, "ZLM 持续无有效输出，已断开连接")
		}
		return
	}
	if r.retry || f.RunStatus == "failed" || f.RunStatus == "reconnecting" {
		markNoOutput(f, now, "reconnecting")
		if exhausted(f) {
			f.RunStatus = "failed"
			return
		}
		if now.Before(r.next) {
			return
		}
		f.RetryTimes++
		f.RetryStreak++
		r.retry = true
	} else {
		markNoOutput(f, now, "connecting")
	}
	r.sampleAt = now
	r.progressAt = now
	if channel != "zlm" {
		proc, err := s.startFFmpeg(ctx, f, fourCC)
		if err != nil {
			r.failed(f, now, err.Error())
			return
		}
		r.proc = proc
		f.ZLMKey = "ffmpeg"
		return
	}
	// 使用单一重试调度，避免 ZLM 与后台同时重连，或短暂 Publish.Start 重置重试上限。
	key, err := s.zlmClient.AddStreamPusherProxy(ctx, zlm.ForwardAddReq{Schema: "rtmp", Vhost: f.SrcVhost, App: f.SrcApp, Stream: f.SrcStream, DstURL: f.DstURL, RetryCount: 0, TimeoutSec: f.TimeoutSec})
	if err != nil || key == "" {
		reason := "ZLM 无法建立下游转推连接"
		if err != nil {
			reason = forwardReason(err.Error(), reason)
		}
		r.failed(f, time.Now(), reason)
		return
	}
	f.ZLMKey = key
}

func stallTimeout(f *models.StreamForward) time.Duration {
	return max(outputAlarm, time.Duration(f.TimeoutSec)*time.Second)
}

func (s *ForwardService) sampleProcess(f *models.StreamForward, r *forwardRuntime, now time.Time) {
	p := r.proc
	select {
	case <-p.done:
		f.TotalBytes += max(0, p.progress.bytes.Load()-r.raw)
		r.failed(f, now, p.reason)
		return
	default:
	}
	r.observe(f, now, p.progress.bytes.Load())
	if now.Sub(r.progressAt) > stallTimeout(f) {
		_ = s.disconnect(f, r)
		r.failed(f, now, "FFmpeg 持续无输出，已断开连接")
	}
}

func (s *ForwardService) disconnect(f *models.StreamForward, r *forwardRuntime) error {
	if r.proc != nil {
		_ = r.proc.cmd.Process.Kill()
		<-r.proc.done
		f.TotalBytes += max(0, r.proc.progress.bytes.Load()-r.raw)
		r.proc = nil
	} else if f.ZLMKey != "" && f.ZLMKey != "ffmpeg" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.zlmClient.DelStreamPusherProxy(ctx, f.ZLMKey); err != nil {
			return errors.New("关闭旧转推代理失败，请检查 ZLM 连接")
		}
	}
	f.ZLMKey = ""
	return nil
}

// reset 调用方持有任务锁。累计发送量和历史重试次数保留，清除本轮失败预算。
func (s *ForwardService) reset(f *models.StreamForward, status int) error {
	state, _ := forwardRuntimes.LoadOrStore(f.ID, &forwardRuntime{})
	if err := s.disconnect(f, state.(*forwardRuntime)); err != nil {
		return err
	}
	forwardRuntimes.Delete(f.ID)
	f.RunStatus = "stopped"
	if status == 1 {
		f.RunStatus = "idle"
	}
	f.Bitrate = 0
	f.NoOutputSince = 0
	f.RetryStreak = 0
	f.Channel = ""
	f.LastError = ""
	return s.repo.SaveRuntime(f)
}
