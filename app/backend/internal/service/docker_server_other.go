//go:build !linux

package service

import "errors"

func RunDockerUpdater() error {
	return errors.New("Updater 需要在 Linux 容器中运行")
}
