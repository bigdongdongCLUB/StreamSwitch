package service

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"livems/internal/config"
	"livems/internal/models"
	"livems/internal/pkg/logger"
	"livems/internal/repository"
	"livems/internal/zlm"
)

// ForwardService 转推流服务。
//
// 转推流把一路本地源流推送到多个 RTMP 目标地址。
// 每个转推任务独立启停，各自记录错误日志。
type ForwardService struct {
	repo       *repository.ForwardRepo
	streamRepo *repository.StreamRepo
	logRepo    *repository.LogRepo
	zlmClient  *zlm.Client
	cfg        *config.Config
}

// 启停、修改和恢复同一任务时串行执行，防止同步任务覆盖手动操作。
// 固定数量的锁避免为历史任务保留锁。
var forwardLocks [64]sync.Mutex

func lockForward(id uint64) func() {
	mu := &forwardLocks[id%uint64(len(forwardLocks))]
	mu.Lock()
	return mu.Unlock
}

// NewForwardService 创建转推流服务。
func NewForwardService(cfg *config.Config) *ForwardService {
	return &ForwardService{
		repo:       repository.NewForwardRepo(),
		streamRepo: repository.NewStreamRepo(),
		logRepo:    repository.NewLogRepo(),
		zlmClient:  zlm.New(cfg.ZLM),
		cfg:        cfg,
	}
}

// CreateForwardRequest 新增转推流任务的请求参数。
type CreateForwardRequest struct {
	Name       string `json:"name" binding:"required"`
	SrcApp     string `json:"src_app"`
	SrcStream  string `json:"src_stream" binding:"required"`
	SrcVhost   string `json:"src_vhost"`
	DstURL     string `json:"dst_url" binding:"required"`
	Schema     string `json:"schema"`
	Status     int    `json:"status"`
	RetryCount int    `json:"retry_count"`
	TimeoutSec int    `json:"timeout_sec"`
}

// Create 新增转推流任务。
func (s *ForwardService) Create(req *CreateForwardRequest, userID uint64) (*models.StreamForward, error) {
	if err := validateDstURL(req.DstURL); err != nil {
		return nil, err
	}
	if err := validateStreamID(req.SrcStream); err != nil {
		return nil, err
	}
	if req.SrcApp == "" {
		req.SrcApp = s.cfg.ZLM.App
	}
	if req.SrcVhost == "" {
		req.SrcVhost = s.cfg.ZLM.Vhost
	}
	if req.Schema == "" {
		req.Schema = "rtmp"
	}
	if req.Schema != "rtmp" && req.Schema != "rtmps" {
		return nil, fmt.Errorf("转推协议只支持 rtmp 或 rtmps")
	}
	if req.Status == 0 {
		req.Status = 1
	}
	if req.RetryCount == 0 {
		req.RetryCount = -1
	}
	if req.TimeoutSec <= 0 {
		req.TimeoutSec = 10
	}

	now := time.Now().Unix()
	f := &models.StreamForward{
		Name:       req.Name,
		SrcApp:     req.SrcApp,
		SrcStream:  req.SrcStream,
		SrcVhost:   req.SrcVhost,
		DstURL:     req.DstURL,
		Schema:     req.Schema,
		Status:     req.Status,
		RunStatus:  "idle",
		RetryCount: req.RetryCount,
		TimeoutSec: req.TimeoutSec,
		CreatedBy:  userID,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if err := s.repo.Create(f); err != nil {
		return nil, err
	}
	logger.Info("新增转推流任务: %s/%s -> %s", f.SrcApp, f.SrcStream, f.DstURL)
	if f.Status == 1 {
		if err := s.Start(f.ID); err != nil {
			logger.Warn("转推流任务启动失败 id=%d: %v", f.ID, err)
		}
	}
	return f, nil
}

// Toggle 启用/禁用转推流任务。
func (s *ForwardService) Toggle(id uint64) (int, error) {
	defer lockForward(id)()
	f, err := s.repo.GetByID(id)
	if err != nil {
		return 0, fmt.Errorf("转推流任务不存在")
	}
	newStatus := 1
	if f.Status == 1 {
		newStatus = 0
		s.stop(f)
	}
	if err := s.repo.UpdateStatus(id, newStatus); err != nil {
		return 0, err
	}
	if newStatus == 1 {
		f.Status = newStatus
		if err := s.start(f); err != nil {
			return 1, err
		}
	}
	return newStatus, nil
}

// Update 更新转推流任务。
func (s *ForwardService) Update(id uint64, req *CreateForwardRequest) error {
	defer lockForward(id)()
	f, err := s.repo.GetByID(id)
	if err != nil {
		return fmt.Errorf("转推流任务不存在")
	}
	if err := validateDstURL(req.DstURL); err != nil {
		return err
	}
	needRestart := f.DstURL != req.DstURL || f.SrcStream != req.SrcStream || f.SrcApp != req.SrcApp

	if req.Name != "" {
		f.Name = req.Name
	}
	if req.SrcApp != "" {
		f.SrcApp = req.SrcApp
	}
	f.SrcStream = req.SrcStream
	if req.SrcVhost != "" {
		f.SrcVhost = req.SrcVhost
	}
	f.DstURL = req.DstURL
	if req.Schema != "" {
		f.Schema = req.Schema
	}
	if req.Status > 0 {
		f.Status = req.Status
	}
	if req.RetryCount != 0 {
		f.RetryCount = req.RetryCount
	}
	if req.TimeoutSec > 0 {
		f.TimeoutSec = req.TimeoutSec
	}

	if err := s.repo.Update(f); err != nil {
		return err
	}
	if needRestart && f.Status == 1 {
		s.stop(f)
		return s.start(f)
	}
	return nil
}

// Delete 删除转推流任务。
func (s *ForwardService) Delete(id uint64) error {
	defer lockForward(id)()
	if f, err := s.repo.GetByID(id); err == nil {
		s.stop(f)
	}
	return s.repo.Delete(id)
}

// List 分页查询转推流任务。
func (s *ForwardService) List(page, pageSize int, keyword string, status int) ([]models.StreamForward, int64, error) {
	return s.repo.List(page, pageSize, keyword, status)
}

// Get 按ID查询转推流任务。
func (s *ForwardService) Get(id uint64) (*models.StreamForward, error) {
	return s.repo.GetByID(id)
}

// SyncBySource 根据源流上下线事件恢复转推，或清除已经消失的 RTMP 代理。
func (s *ForwardService) SyncBySource(ev *zlm.StreamChangedEvent) {
	if !ev.Regist && ev.Schema != "rtmp" {
		return
	}
	list, err := s.repo.ListBySource(ev.App, ev.Stream)
	if err != nil {
		return
	}
	participates := func(f *models.StreamForward) bool {
		if f.SrcApp != ev.App || f.SrcStream != ev.Stream {
			return false
		}
		if usesFFmpeg(f) {
			return ev.Regist
		}
		return ev.Schema == "rtmp" && f.SrcVhost == ev.Vhost
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s.reconcileForwards(ctx, list, participates, func(*models.StreamForward) bool { return ev.Regist })
}

// EnsureRunning 在事件缺失或代理被移除时定期同步并恢复转推。
func (s *ForwardService) EnsureRunning(ctx context.Context) {
	list, err := s.repo.ListEnabled()
	if err != nil || len(list) == 0 {
		return
	}
	mediaList, err := s.zlmClient.GetMediaList(ctx, "", "", "", "")
	if err != nil {
		return
	}
	type source struct{ vhost, app, stream string }
	rtmpOnline := make(map[source]bool)
	ffmpegOnline := make(map[string]bool)
	for _, m := range mediaList {
		if m.Schema == "rtmp" {
			rtmpOnline[source{m.Vhost, m.App, m.Stream}] = true
		}
		if m.App == s.cfg.ZLM.App {
			ffmpegOnline[m.App+"/"+m.Stream] = true
		}
	}
	online := func(f *models.StreamForward) bool {
		if usesFFmpeg(f) {
			return ffmpegOnline[f.SrcApp+"/"+f.SrcStream]
		}
		return rtmpOnline[source{f.SrcVhost, f.SrcApp, f.SrcStream}]
	}
	s.reconcileForwards(ctx, list, func(*models.StreamForward) bool { return true }, online)
}

func (s *ForwardService) reconcileForwards(ctx context.Context, list []models.StreamForward, participates, online func(*models.StreamForward) bool) {
	for i := range list {
		f := &list[i]
		if ctx.Err() != nil {
			return
		}
		if shouldReconcileForward(f, participates, online) {
			if err := s.reconcileForward(ctx, f.ID, participates, online); err != nil {
				logger.Warn("同步转推任务失败 id=%d: %v", f.ID, err)
			}
		}
	}
}

func shouldReconcileForward(f *models.StreamForward, participates, online func(*models.StreamForward) bool) bool {
	if f.Status != 1 || !participates(f) {
		return false
	}
	if f.RunStatus == "running" {
		return !usesFFmpeg(f) && f.ZLMKey != "ffmpeg"
	}
	return online(f)
}

func (s *ForwardService) reconcileForward(ctx context.Context, id uint64, participates, online func(*models.StreamForward) bool) error {
	defer lockForward(id)()
	f, err := s.repo.GetByID(id)
	if err != nil {
		return err
	}
	if ctx.Err() != nil || !shouldReconcileForward(f, participates, online) {
		return nil
	}
	if f.RunStatus == "running" {
		if f.ZLMKey != "" {
			exists, err := s.zlmClient.HasStreamPusherProxy(ctx, f.ZLMKey)
			if err != nil || exists {
				return err
			}
		}
		if err := s.repo.ClearMissingProxy(id); err != nil {
			return err
		}
		logger.Info("转推代理已移除，等待或恢复转推: id=%d", id)
	}
	if online(f) {
		return s.start(f)
	}
	return nil
}

// RestoreAll 在应用启动后恢复所有启用的转推流任务。
func (s *ForwardService) RestoreAll() {
	list, err := s.repo.ListEnabled()
	if err != nil {
		logger.Warn("恢复转推流任务失败: %v", err)
		return
	}
	for i := range list {
		f := list[i]
		if err := s.Start(f.ID); err != nil {
			logger.Warn("恢复转推流任务失败 id=%d: %v", f.ID, err)
		}
	}
}

// validateDstURL 校验转推目标地址（必须是 RTMP/RTMPS）。
func validateDstURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fmt.Errorf("转推目标地址不能为空")
	}
	if len(raw) > 1024 {
		return fmt.Errorf("转推目标地址过长")
	}
	lowered := strings.ToLower(raw)
	if !strings.HasPrefix(lowered, "rtmp://") && !strings.HasPrefix(lowered, "rtmps://") {
		return fmt.Errorf("转推目标地址必须是 rtmp:// 或 rtmps:// 协议")
	}
	return nil
}
