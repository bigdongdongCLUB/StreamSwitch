package service

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"syscall"
	"time"
)

// RunDockerUpdater 由独立容器入口调用，不加载应用配置或连接数据库。
func RunDockerUpdater() error {
	u := &dockerUpdater{engine: dockerEngine{client: socketClient("/var/run/docker.sock", 0), project: os.Getenv("SS_PROJECT"), image: os.Getenv("SS_IMAGE")}}
	if !projectName.MatchString(u.engine.project) {
		return errors.New("缺少有效的 Compose 项目名称")
	}
	if !officialImage(u.engine.image) {
		u.reason = "面板升级仅支持 Docker Hub 或 GHCR 的 StreamSwitch 官方 latest 镜像。固定版本请手动修改 SS_IMAGE。"
	}
	// 同一项目只允许一个 Updater 操作任务日志及 IPC 套接字。
	lock, err := os.OpenFile("/data/updater.lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("Updater 已在运行")
	}
	if err := u.recoverJob(); err != nil {
		return err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	token := hex.EncodeToString(key)
	if err := os.WriteFile(ipcToken, []byte(token), 0600); err != nil {
		return err
	}
	os.Remove(ipcSocket)
	l, err := net.Listen("unix", ipcSocket)
	if err != nil {
		return err
	}
	defer l.Close()
	if err = os.Chmod(ipcSocket, 0600); err != nil {
		return err
	}
	fmt.Println("StreamSwitch Updater ready", u.engine.project)
	return (&http.Server{Handler: u.handler(token), ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, MaxHeaderBytes: 4096}).Serve(l)
}
