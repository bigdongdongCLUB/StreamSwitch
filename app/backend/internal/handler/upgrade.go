package handler

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"livems/internal/middleware"
	"livems/internal/pkg/logger"
	"livems/internal/pkg/response"
	"livems/internal/service"
)

type UpgradeHandler struct {
	upgrade *service.UpgradeService
	users   *service.UserService
}

func NewUpgradeHandler(upgrade *service.UpgradeService, users *service.UserService) *UpgradeHandler {
	return &UpgradeHandler{upgrade: upgrade, users: users}
}

func (h *UpgradeHandler) RequireSuper(c *gin.Context) {
	// 使用当前账户状态，已禁用的超管不能依靠未过期令牌触发升级。
	user, err := h.users.Get(middleware.CurrentUserID(c))
	if err != nil || user.IsSuper != 1 || user.Status != 1 {
		response.Forbidden(c, "仅启用中的超级管理员可以操作在线升级")
		c.Abort()
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Next()
}

func (h *UpgradeHandler) Check(c *gin.Context) {
	info, err := h.upgrade.Check(c.Request.Context())
	if err != nil {
		logger.Warn("检查在线升级失败: %v", err)
		response.ServerError(c, "检查更新失败，请稍后刷新重试")
		return
	}
	response.OK(c, info)
}

func (h *UpgradeHandler) Status(c *gin.Context) {
	response.OK(c, h.upgrade.Status(c.Request.Context()))
}

func (h *UpgradeHandler) Start(c *gin.Context) {
	var req struct {
		Target string `json:"target_version" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "请选择要安装的发布版本")
		return
	}
	status, err := h.upgrade.Start(c.Request.Context(), req.Target)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrUpgradeVersion), errors.Is(err, service.ErrUpgradeBusy),
			errors.Is(err, service.ErrUpgradeActive):
			c.JSON(http.StatusConflict, response.Body{Code: http.StatusConflict, Message: err.Error()})
		case errors.Is(err, service.ErrUpgradeUnsupported):
			response.BadRequest(c, err.Error())
		default:
			logger.Warn("在线升级请求失败: %v", err)
			response.ServerError(c, "在线升级启动失败，请刷新状态后重试")
		}
		return
	}
	response.OKMsg(c, "升级任务已提交", status)
}
