package service

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"livems/internal/database"
)

const (
	ipcDir    = "/run/ss-update"
	ipcSocket = ipcDir + "/updater.sock"
	ipcToken  = ipcDir + "/token"
)

func (s *UpgradeService) CheckDockerIdle(ctx context.Context) error {
	media, err := s.zlm.GetMediaList(ctx, "", "", "", "")
	if err != nil {
		return errors.New("无法确认当前流状态")
	}
	if len(media) > 0 {
		return ErrUpgradeActive
	}
	// 离线等待源流或正在重连的任务不会出现在媒体列表中。
	var enabled bool
	err = database.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM stream_proxy WHERE status=1)
 OR EXISTS(SELECT 1 FROM stream_forward WHERE status=1)
 OR EXISTS(SELECT 1 FROM studio_task WHERE status=1)`).Scan(&enabled)
	if err != nil {
		return err
	}
	if enabled {
		return ErrUpgradeActive
	}
	return nil
}

func socketClient(socket string, timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// 应用只挂载只读 IPC 卷，不接触 Docker socket 或升级日志、备份。
func callUpdater(ctx context.Context, target string) (UpgradeStatus, error) {
	var result UpgradeStatus
	key, err := os.ReadFile(ipcToken)
	if err != nil || len(key) != 64 {
		return result, ErrUpgradeUnsupported
	}
	method, path := http.MethodGet, "status"
	if target != "" {
		method, path = http.MethodPost, "start"
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://updater/"+path, strings.NewReader(target))
	if err != nil {
		return result, err
	}
	req.Header.Set("Authorization", "Bearer "+string(key))
	resp, err := socketClient(ipcSocket, 4*time.Second).Do(req)
	if err != nil {
		return result, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		err = json.NewDecoder(resp.Body).Decode(&result)
	case http.StatusConflict:
		err = ErrUpgradeBusy
	default:
		err = ErrUpgradeUnsupported
	}
	return result, err
}

type dockerUpdater struct {
	engine dockerEngine
	mu     sync.Mutex
	job    upgradeJob
	reason string
}

func (u *dockerUpdater) handler(key string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		status := u.job.Status
		u.mu.Unlock()
		if u.reason != "" {
			status = UpgradeStatus{State: "unsupported", Message: u.reason}
		}
		json.NewEncoder(w).Encode(status)
	})
	mux.HandleFunc("POST /start", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32))
		if err != nil || !stableVersion.MatchString(string(body)) || u.reason != "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		u.mu.Lock()
		defer u.mu.Unlock()
		if u.job.active() {
			w.WriteHeader(http.StatusConflict)
			return
		}
		job := upgradeJob{Status: UpgradeStatus{State: "queued", Target: string(body), Updated: time.Now().Unix()}}
		if err := job.save(); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		u.job = job
		go u.run(job)
		json.NewEncoder(w).Encode(job.Status)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+key)) != 1 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}
