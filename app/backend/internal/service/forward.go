package service

import (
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
	Status     *int   `json:"status"`
	RetryCount *int   `json:"retry_count"`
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
	req.DstURL = strings.TrimSpace(req.DstURL)
	req.Schema = forwardSchema(req.DstURL)
	status, retries := 1, -1
	if req.Status != nil {
		status = *req.Status
	}
	if req.RetryCount != nil {
		retries = *req.RetryCount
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
		Status:     status,
		RunStatus:  "idle",
		RetryCount: retries,
		TimeoutSec: req.TimeoutSec,
		CreatedBy:  userID,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if f.Status == 0 {
		f.RunStatus = "stopped"
	}
	if err := s.repo.Create(f); err != nil {
		return nil, err
	}
	logger.Info("新增转推流任务 id=%d", f.ID)
	wakeForwards()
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
	}
	if err := s.reset(f, newStatus); err != nil {
		return f.Status, err
	}
	if err := s.repo.UpdateStatus(id, newStatus); err != nil {
		return f.Status, err
	}
	wakeForwards()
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
	if err := validateStreamID(req.SrcStream); err != nil {
		return err
	}
	old := *f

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
	f.DstURL = strings.TrimSpace(req.DstURL)
	f.Schema = forwardSchema(f.DstURL)
	if req.Status != nil {
		f.Status = *req.Status
	}
	if req.RetryCount != nil {
		f.RetryCount = *req.RetryCount
	}
	if req.TimeoutSec > 0 {
		f.TimeoutSec = req.TimeoutSec
	}

	if old.DstURL != f.DstURL || old.SrcStream != f.SrcStream || old.SrcApp != f.SrcApp ||
		old.SrcVhost != f.SrcVhost || old.Schema != f.Schema || old.Status != f.Status ||
		old.TimeoutSec != f.TimeoutSec || old.RetryCount != f.RetryCount {
		if err := s.reset(&old, f.Status); err != nil {
			return err
		}
	}
	if err := s.repo.Update(f); err != nil {
		return err
	}
	wakeForwards()
	return nil
}

// Delete 删除转推流任务。
func (s *ForwardService) Delete(id uint64) error {
	defer lockForward(id)()
	f, err := s.repo.GetByID(id)
	if err != nil {
		return err
	}
	if err := s.reset(f, 0); err != nil {
		return err
	}
	return s.repo.Delete(id)
}

// List 分页查询转推流任务。
func (s *ForwardService) List(page, pageSize int, keyword string, status int) ([]models.StreamForward, int64, error) {
	list, total, err := s.repo.List(page, pageSize, keyword, status)
	for i := range list {
		prepareForwardView(&list[i])
	}
	return list, total, err
}

// Get 按ID查询转推流任务。
func (s *ForwardService) Get(id uint64) (*models.StreamForward, error) {
	f, err := s.repo.GetByID(id)
	if err == nil {
		prepareForwardView(f)
	}
	return f, err
}

// 旧版错误可能保留 FFmpeg 命令行或带密钥的 URL。
func prepareForwardView(f *models.StreamForward) {
	f.Schema = forwardSchema(f.DstURL)
	err := strings.ToLower(f.LastError)
	if strings.Contains(err, "://") || strings.Contains(err, "token=") || strings.Contains(err, "secret=") {
		f.LastError = forwardReason(err, "历史转推错误（已隐藏敏感信息）")
	}
	if f.Status == 0 {
		f.RunStatus = "stopped"
		f.Bitrate = 0
	}
}

// SyncBySource 合并源上下线事件，统一从实时轨道信息选择通道。
func (s *ForwardService) SyncBySource(ev *zlm.StreamChangedEvent) {
	if ev.Schema == "rtmp" {
		wakeForwards()
	}
}

func forwardSchema(dst string) string {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(dst)), "rtmps://") {
		return "rtmps"
	}
	return "rtmp"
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

// Alerts 仅对连续无输出的启用任务触发告警，避免把首次握手当作故障。
func (s *ForwardService) Alerts() ([]models.ForwardAlert, error) {
	return s.repo.Stalled(time.Now().Add(-outputAlarm).Unix())
}
