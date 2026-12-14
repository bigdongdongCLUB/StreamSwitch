package service

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"livems/internal/models"
)

var bundledForward []byte
var unpackForward = sync.OnceValues(func() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(exe)
	path := filepath.Join(dir, "ffmpeg-forward")
	if data, err := os.ReadFile(path); err == nil && sha256.Sum256(data) == sha256.Sum256(bundledForward) {
		return path, os.Chmod(path, 0755)
	}
	tmp, err := os.CreateTemp(dir, ".forward-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(bundledForward)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), 0755)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	return path, err
})

func (s *ForwardService) forwardExecutable(enhanced bool) (string, error) {
	if len(bundledForward) > 0 {
		path, err := unpackForward()
		if err != nil {
			return "", errors.New("无法释放内置 FFmpeg，请检查服务目录写入权限")
		}
		return path, nil
	}
	path := s.cfg.Studio.FFmpegPath
	if enhanced {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		version, err := exec.CommandContext(ctx, path, "-version").Output()
		m := regexp.MustCompile(`^ffmpeg version n?(\d+)\.(\d+)`).FindSubmatch(version)
		if err != nil || len(m) < 3 {
			return "", errors.New("无法确认 FFmpeg 版本，请安装内置转推组件")
		}
		major, _ := strconv.Atoi(string(m[1]))
		minor, _ := strconv.Atoi(string(m[2]))
		if major < 8 || major == 8 && minor < 1 {
			return "", errors.New("增强型 RTMP 转推需要内置组件或 FFmpeg 8.1 及以上")
		}
	}
	return path, nil
}

// progressWriter 只读取输出端复用字节，处理管道分片。FFmpeg 的 stderr 不对外透传。
type progressWriter struct {
	pending string
	bytes   atomic.Int64
}

func (w *progressWriter) Write(p []byte) (int, error) {
	w.pending += string(p)
	for {
		line, rest, ok := strings.Cut(w.pending, "\n")
		if !ok {
			break
		}
		w.pending = rest
		if val, ok := strings.CutPrefix(line, "total_size="); ok {
			if n, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64); err == nil && n >= 0 {
				w.bytes.Store(n)
			}
		}
	}
	if len(w.pending) > 4096 {
		w.pending = ""
	}
	return len(p), nil
}

type forwardProc struct {
	cmd      *exec.Cmd
	progress progressWriter
	done     chan struct{}
	reason   string
}

func forwardArgs(f *models.StreamForward, src, fourCC string) []string {
	timeout := strconv.FormatInt(int64(f.TimeoutSec)*1000000, 10)
	args := []string{"-hide_banner", "-loglevel", "warning", "-nostdin", "-nostats", "-stats_period", "1", "-progress", "pipe:1",
		"-rw_timeout", timeout, "-i", src}
	video := "0:v:0?"
	if fourCC != "" {
		video = "0:v:0"
	} // 禁止增强型视频解析失败后静默转为纯音频
	args = append(args, "-map", video, "-map", "0:a:0?", "-c", "copy", "-rw_timeout", timeout)
	if fourCC != "" {
		args = append(args, "-rtmp_enhanced_codecs", fourCC)
	}
	return append(args, "-flvflags", "no_duration_filesize", "-f", "flv", strings.TrimSpace(f.DstURL))
}

func (s *ForwardService) startFFmpeg(ctx context.Context, f *models.StreamForward, fourCC string) (*forwardProc, error) {
	path, err := s.forwardExecutable(fourCC != "")
	if err != nil {
		return nil, err
	}
	st, err := s.streamRepo.GetByStream(f.SrcApp, f.SrcStream)
	if err != nil || st == nil {
		return nil, errors.New("源流未登记")
	}
	auth := NewAuthService(s.cfg)
	tk, err := auth.CreateToken(st.ID, 120, "", "")
	if err != nil {
		return nil, errors.New("内部播放令牌签发失败")
	}
	base := strings.TrimSuffix(s.cfg.HLS.UpstreamURL, "/")
	if base == "" {
		base = "http://127.0.0.1:8080"
	}
	params := url.Values{"token": {tk.Token}, "vhost": {f.SrcVhost}}
	src := fmt.Sprintf("%s/%s/%s.live.flv?%s", base, url.PathEscape(f.SrcApp), url.PathEscape(f.SrcStream), params.Encode())
	cmd := exec.CommandContext(ctx, path, forwardArgs(f, src, fourCC)...)
	p := &forwardProc{cmd: cmd, done: make(chan struct{})}
	stderr := &tailBuffer{max: 4096}
	cmd.Stdout = &p.progress
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		_ = auth.Delete(tk.ID)
		return nil, errors.New("FFmpeg 启动失败，请检查组件路径、权限及依赖")
	}
	go func() {
		err := cmd.Wait()
		p.reason = "源流结束，转推已中断"
		if err != nil {
			p.reason = forwardReason(stderr.buf.String(), "FFmpeg 转推中断，请检查源流与目标地址")
		}
		close(p.done)
		wakeForwards()
	}()
	// 仅用于打开本机长连接，不在每次重试后保留长期播放凭证。
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-p.done:
		case <-time.After(90 * time.Second):
		}
		_ = auth.Delete(tk.ID)
	}()
	return p, nil
}

// 错误可能含推流密钥、内部播放令牌或 ZLM secret，面板及日志只使用已知类别。
func forwardReason(raw, fallback string) string {
	msg := strings.ToLower(raw)
	for _, pair := range [][2]string{
		{"connection refused", "目标拒绝连接，请检查地址与端口"},
		{"timed out", "连接或发送超时"}, {"timeout", "连接或发送超时"},
		{"broken pipe", "下游连接中断（Broken pipe）"}, {"connection reset", "对端重置连接"},
		{"invalid stream", "平台拒绝发布，请检查流密钥和直播状态"}, {"badname", "平台拒绝发布，请检查流密钥是否正确或被占用"},
		{"403 forbidden", "访问被拒绝（403）"}, {"404 not found", "源流或目标不存在（404）"},
		{"failed to resolve", "域名解析失败"}, {"name or service not known", "域名解析失败"},
		{"unsupported codec", "封装不支持此编码"}, {"not compatible", "编码与封装不兼容"},
		{"could not write header", "无法写入媒体头，请检查音视频编码和目标协议"},
		{"unrecognized option", "FFmpeg 版本不支持转推参数"}, {"tls handshake", "TLS 握手失败"},
		{"end of file", "连接已被对端关闭"}, {"input/output error", "读写失败，连接可能已断开"},
	} {
		if strings.Contains(msg, pair[0]) {
			return pair[1]
		}
	}
	return fallback
}
