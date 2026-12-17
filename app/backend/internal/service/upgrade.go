package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"livems/internal/config"
	"livems/internal/pkg/logger"
	"livems/internal/zlm"
)

const (
	upgradeUnit = "streamswitch-panel-upgrade.service"
	releaseAPI  = "https://api.github.com/repos/bigdongdongCLUB/StreamSwitch/releases/latest"
	releasePage = "https://github.com/bigdongdongCLUB/StreamSwitch/releases/tag/"
)

var (
	ErrUpgradeBusy        = errors.New("已有在线升级任务正在运行")
	ErrUpgradeActive      = errors.New("当前有正在运行的流，请停止推流、拉流、转推及制播任务后再升级")
	ErrUpgradeUnsupported = errors.New("当前安装方式不支持面板升级，请使用终端安装器")
	ErrUpgradeVersion     = errors.New("待升级版本已变化，请重新检查更新")
	stableVersion         = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)
)

type UpgradeStatus struct {
	Message string `json:"message,omitempty"`
	State   string `json:"state"`
	Target  string `json:"target_version,omitempty"`
	Updated int64  `json:"updated_at,omitempty"`
}

type UpgradeInfo struct {
	Docker    bool   `json:"docker,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Current   string `json:"current_version"`
	Latest    string `json:"latest_version,omitempty"`
	Release   string `json:"release_url,omitempty"`
	Available bool   `json:"available"`
	Supported bool   `json:"supported"`
}

type UpgradeService struct {
	version string
	docker  bool
	root    string
	zlm     *zlm.Client
	http    *http.Client

	releaseMu  sync.Mutex
	info       UpgradeInfo
	cacheUntil time.Time
	startMu    sync.Mutex
}

func NewUpgradeService(version string, cfg config.ZLMConfig) *UpgradeService {
	version = strings.TrimPrefix(version, "v")
	var root string
	if runtime.GOOS == "linux" && os.Geteuid() == 0 &&
		(runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64") && stableVersion.MatchString(version) {
		if exe, err := os.Executable(); err == nil {
			bin := filepath.Dir(exe)
			candidate := filepath.Dir(filepath.Dir(bin))
			installed, _ := os.ReadFile(filepath.Join(candidate, "VERSION"))
			if strings.TrimSpace(string(installed)) == version &&
				exe == filepath.Join(candidate, "backend", "bin", "livems") {
				if installer, err := os.Stat(filepath.Join(candidate, "install.sh")); err == nil && installer.Mode().IsRegular() {
					if _, err := os.Stat(filepath.Join(candidate, "install.env")); err == nil {
						root = candidate
					}
				}
			}
		}
	}
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		root = ""
	}
	return &UpgradeService{version: version, docker: os.Getenv("SS_DOCKER") == "1", root: root, zlm: zlm.New(cfg),
		http: &http.Client{Timeout: 8 * time.Second}}
}

func newerRelease(latest, current string) bool {
	if !stableVersion.MatchString(latest) || !stableVersion.MatchString(current) {
		return false
	}
	a, b := strings.Split(latest, "."), strings.Split(current, ".")
	for i := range a {
		x, _ := strconv.Atoi(a[i])
		y, _ := strconv.Atoi(b[i])
		if x != y {
			return x > y
		}
	}
	return false
}

func (s *UpgradeService) Check(ctx context.Context) (UpgradeInfo, error) {
	info, err := s.release(ctx)
	if s.docker {
		info.Docker = true
		status, ipcErr := callUpdater(ctx, "")
		info.Supported = ipcErr == nil && status.State != "unsupported"
		if ipcErr != nil {
			info.Reason = "未连接到独立 Updater。请使用新版 Compose 配置，在 .env 设置 COMPOSE_PROFILES=updater 后执行 docker compose up -d。"
		} else if !info.Supported {
			info.Reason = status.Message
		}
		if err != nil {
			info.Reason = "暂时无法获取 GitHub 正式版本。" + info.Reason
			return info, nil
		}
	}
	return info, err
}

func (s *UpgradeService) release(ctx context.Context) (UpgradeInfo, error) {
	s.releaseMu.Lock()
	defer s.releaseMu.Unlock()
	if time.Now().Before(s.cacheUntil) {
		return s.info, nil
	}
	info := UpgradeInfo{Current: s.version, Supported: s.root != ""}
	if !info.Supported && !s.docker {
		return info, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, releaseAPI, nil)
	if err != nil {
		return info, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := s.http.Do(req)
	if err != nil {
		return info, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return info, fmt.Errorf("GitHub Releases HTTP %d", resp.StatusCode)
	}
	var release struct {
		Tag        string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
		Assets     []struct {
			Name string `json:"name"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&release); err != nil {
		return info, err
	}
	version := strings.TrimPrefix(release.Tag, "v")
	if release.Draft || release.Prerelease || release.Tag == version || !stableVersion.MatchString(version) {
		return info, errors.New("未找到有效的正式发布版本")
	}
	asset := "streamswitch-linux-" + runtime.GOARCH + ".tar.gz"
	var hasPackage, hasChecksum bool
	for _, a := range release.Assets {
		hasPackage = hasPackage || a.Name == asset
		hasChecksum = hasChecksum || a.Name == asset+".sha256"
	}
	if !s.docker && (!hasPackage || !hasChecksum) {
		return info, errors.New("正式发布缺少当前架构的安装包或校验文件")
	}
	info.Latest = version
	info.Release = releasePage + release.Tag
	info.Available = newerRelease(version, s.version)
	s.info, s.cacheUntil = info, time.Now().Add(2*time.Minute)
	return info, nil
}

func (s *UpgradeService) statusPath() string {
	return filepath.Join(s.root, "upgrade-status.json")
}

func upgradeUnitRunning(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "systemctl", "is-active", upgradeUnit).Output()
	switch strings.TrimSpace(string(out)) {
	case "active", "activating", "reloading", "deactivating":
		return true
	}
	return false
}

func (s *UpgradeService) Status(ctx context.Context) UpgradeStatus {
	status := UpgradeStatus{State: "idle"}
	if s.docker {
		if result, err := callUpdater(ctx, ""); err == nil {
			return result
		}
		return UpgradeStatus{State: "offline"}
	}
	if s.root == "" {
		return status
	}
	data, err := os.ReadFile(s.statusPath())
	var saved UpgradeStatus
	if err != nil || json.Unmarshal(data, &saved) != nil || !stableVersion.MatchString(saved.Target) {
		return status
	}
	switch saved.State {
	case "queued", "downloading", "installing", "restarting":
		recentlyQueued := saved.State == "queued" && time.Since(time.Unix(saved.Updated, 0)) < 10*time.Second
		if !recentlyQueued && !upgradeUnitRunning(ctx) {
			saved.State = "failed"
		}
	case "success", "failed":
	default:
		return status
	}
	return saved
}

func (s *UpgradeService) writeStatus(status UpgradeStatus) error {
	f, err := os.CreateTemp(s.root, ".upgrade-status.*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(status)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), s.statusPath())
}

func (s *UpgradeService) Start(ctx context.Context, target string) (UpgradeStatus, error) {
	if !s.docker && s.root == "" {
		return UpgradeStatus{}, ErrUpgradeUnsupported
	}
	if !newerRelease(target, s.version) {
		return UpgradeStatus{}, ErrUpgradeVersion
	}
	s.startMu.Lock()
	defer s.startMu.Unlock()
	if !s.docker && upgradeUnitRunning(ctx) {
		return UpgradeStatus{}, ErrUpgradeBusy
	}
	info, err := s.Check(ctx)
	if err != nil {
		return UpgradeStatus{}, err
	}
	if !info.Available || info.Latest != target {
		return UpgradeStatus{}, ErrUpgradeVersion
	}
	if s.docker {
		if !info.Supported {
			return UpgradeStatus{}, ErrUpgradeUnsupported
		}
		if err := s.CheckDockerIdle(ctx); err != nil {
			return UpgradeStatus{}, err
		}
		return callUpdater(ctx, target)
	}
	media, err := s.zlm.GetMediaList(ctx, "", "", "", "")
	if err != nil {
		return UpgradeStatus{}, errors.New("无法确认当前流状态，请稍后重试")
	}
	if len(media) != 0 {
		return UpgradeStatus{}, ErrUpgradeActive
	}

	status := UpgradeStatus{State: "queued", Target: target, Updated: time.Now().Unix()}
	if err := s.writeStatus(status); err != nil {
		return UpgradeStatus{}, err
	}
	// 由 systemd 启动独立进程，面板本身重启时升级继续执行。
	startCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(startCtx, "systemd-run", "--no-ask-password", "--collect",
		"--unit="+upgradeUnit, "--property=Type=exec", "--setenv=SS_INSTALL_DIR="+s.root,
		"/bin/bash", filepath.Join(s.root, "install.sh"), "panel-upgrade", "v"+target).CombinedOutput()
	if err != nil && !upgradeUnitRunning(context.Background()) {
		status.State = "failed"
		_ = s.writeStatus(status)
		logger.Warn("启动面板升级任务失败: %v (%s)", err, strings.TrimSpace(string(out)))
		return status, errors.New("无法启动在线升级任务，请查看系统服务日志")
	}
	return status, nil
}
