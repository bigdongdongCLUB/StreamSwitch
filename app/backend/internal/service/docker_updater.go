package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

const jobFile = "/data/job.json"

// 日志和备份只存在于 Updater 私有卷。停旧容器前持久化恢复所需信息。
type upgradeJob struct {
	Status                UpgradeStatus
	OldID, Name, Previous string
}

func (j upgradeJob) active() bool {
	switch j.Status.State {
	case "", "idle", "success", "failed":
		return false
	}
	return true
}

func (j upgradeJob) save() error {
	data, err := json.Marshal(j)
	if err != nil {
		return err
	}
	if err = os.WriteFile(jobFile+".tmp", data, 0600); err != nil {
		return err
	}
	return os.Rename(jobFile+".tmp", jobFile)
}

func (u *dockerUpdater) record(j *upgradeJob, state, message string) error {
	j.Status.State, j.Status.Message, j.Status.Updated = state, message, time.Now().Unix()
	u.mu.Lock()
	defer u.mu.Unlock()
	if err := j.save(); err != nil {
		return err
	}
	u.job = *j
	log.Printf("upgrade %s %s %s", j.Status.Target, state, message)
	return nil
}

func (u *dockerUpdater) recoverJob() error {
	data, err := os.ReadFile(jobFile)
	if errors.Is(err, os.ErrNotExist) {
		u.job.Status.State = "idle"
		return nil
	}
	if err != nil {
		return err
	}
	var j upgradeJob
	if err = json.Unmarshal(data, &j); err != nil {
		return err
	}
	u.job = j
	if !j.active() {
		return nil
	}
	return u.fail(&j, "升级服务曾中断")
}

func (u *dockerUpdater) run(j upgradeJob) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	if err := u.upgrade(ctx, &j); err != nil {
		log.Printf("upgrade error: %v", err)
		if e := u.fail(&j, err.Error()); e != nil {
			log.Printf("cannot persist failure: %v", e)
		}
	}
}

func (u *dockerUpdater) upgrade(ctx context.Context, j *upgradeJob) error {
	d := u.engine
	releases := UpgradeService{docker: true, http: &http.Client{Timeout: 10 * time.Second}}
	release, err := releases.release(ctx)
	if err != nil || release.Latest != j.Status.Target {
		return errors.New("无法核实 GitHub 最新正式版本，请重新检查")
	}
	old, err := d.service(ctx, "app")
	if err != nil {
		return errors.New("无法识别本项目应用容器，请检查 Docker socket 和项目名")
	}
	if _, err = d.replacement(old, ""); err != nil {
		return errors.New("仅支持标准 Compose 的官方 latest 镜像、默认网络和命名卷")
	}
	prev := d.health(ctx, old.ID)
	if !newerRelease(j.Status.Target, prev) {
		return errors.New("无法确认当前版本或目标版本并非更新版本")
	}
	if err = u.record(j, "pulling", ""); err != nil {
		return err
	}
	id, err := d.pull(ctx, j.Status.Target)
	if err != nil {
		return errors.New("目标版本镜像拉取失败，请确认仓库已同步并检查网络")
	}
	latest, err := d.pull(ctx, "latest")
	if err != nil || id != latest {
		return errors.New("latest 与目标镜像不一致或尚未同步，请稍后重试")
	}
	spec, err := d.replacement(old, d.composeDigest(ctx, old, id))
	if err != nil {
		return err
	}
	if err = u.record(j, "backup", ""); err != nil {
		return err
	}
	mysql, err := d.service(ctx, "mysql")
	if err != nil || mysql.Config.Image != "mysql:8.4" {
		return errors.New("未找到本项目的标准 MySQL 容器")
	}
	if err = d.backup(ctx, mysql.ID, old.ID); err != nil {
		log.Printf("backup failed: %v", err)
		return errors.New("数据库或配置备份失败，已停止升级")
	}
	if err = d.exec(ctx, old.ID, []string{"/opt/streamswitch/backend/bin/livems", "-c", "/opt/streamswitch/backend/configs/config.yaml", "-check-upgrade-idle"}, io.Discard); err != nil {
		return errors.New("检测到流、已启用的任务或无法确认空闲状态，已取消升级")
	}
	j.OldID, j.Name, j.Previous = old.ID, strings.TrimPrefix(old.Name, "/"), prev
	if err = u.record(j, "restarting", ""); err != nil {
		return err
	}
	if err = d.api(ctx, "POST", "/containers/"+old.ID+"/stop?t=20", nil, nil); err != nil {
		return errors.New("停止旧容器失败")
	}
	if err = d.api(ctx, "POST", "/containers/"+old.ID+"/rename?name="+j.Name+"-previous", nil, nil); err != nil {
		return errors.New("保留旧容器失败")
	}
	var created struct{ ID string }
	if err = d.api(ctx, "POST", "/containers/create?name="+j.Name, spec, &created); err != nil {
		log.Printf("create: %v", err)
		return errors.New("创建新容器失败")
	}
	c, err := d.inspect(ctx, created.ID)
	if err != nil || c.Image != id || c.Config.Labels[jobLabel] != old.ID {
		return errors.New("新容器镜像校验失败")
	}
	if err = d.api(ctx, "POST", "/containers/"+created.ID+"/start", nil, nil); err != nil {
		return errors.New("启动新容器失败")
	}
	if err = u.record(j, "verifying", ""); err != nil {
		return err
	}
	if !d.waitHealthy(ctx, created.ID, j.Status.Target) {
		return errors.New("新容器健康检查未通过或运行版本不符")
	}
	if err = u.record(j, "success", ""); err != nil {
		return err
	}
	if err = d.api(ctx, "DELETE", "/containers/"+old.ID, nil, nil); err != nil {
		log.Printf("previous container cleanup: %v", err)
	}
	return nil
}

func (u *dockerUpdater) fail(j *upgradeJob, message string) error {
	if j.OldID != "" {
		_ = u.record(j, "rolling_back", message)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if err := u.engine.rollback(ctx, *j); err != nil {
			log.Printf("rollback error: %v", err)
			message += "。自动回退未完成，请检查 docker compose logs updater"
		} else {
			message += "。已恢复到 v" + j.Previous
		}
	}
	if err := u.record(j, "failed", message); err != nil {
		// 磁盘写满时也要让在线面板获知失败。
		u.mu.Lock()
		u.job = *j
		u.mu.Unlock()
		return err
	}
	return nil
}

func (d dockerEngine) rollback(ctx context.Context, j upgradeJob) error {
	old, err := d.inspect(ctx, j.OldID)
	if err != nil {
		return err
	}
	if old.Config.Labels[composeProject] != d.project || old.Config.Labels[composeService] != "app" {
		return errors.New("unexpected previous container")
	}
	current, err := d.inspect(ctx, j.Name)
	if err == nil && current.ID != j.OldID {
		if current.Config.Labels[jobLabel] != j.OldID || current.Config.Labels[composeProject] != d.project || current.Config.Labels[composeService] != "app" {
			return errors.New("replacement identity mismatch")
		}
		if err = d.api(ctx, "DELETE", "/containers/"+current.ID+"?force=1", nil, nil); err != nil {
			return err
		}
	} else if err != nil && !errors.Is(err, errMissing) {
		return err
	}
	if old.Name != "/"+j.Name {
		if err = d.api(ctx, "POST", "/containers/"+old.ID+"/rename?name="+j.Name, nil, nil); err != nil {
			return err
		}
	}
	if err = d.api(ctx, "POST", "/containers/"+old.ID+"/start", nil, nil); err != nil {
		return err
	}
	if !d.waitHealthy(ctx, old.ID, j.Previous) {
		return errors.New("previous app unhealthy")
	}
	return nil
}

func (d dockerEngine) health(ctx context.Context, id string) string {
	var output bytes.Buffer
	err := d.exec(ctx, id, []string{"sh", "-c", `exec curl -fsS --max-time 4 "http://127.0.0.1:${HTTP_PORT:-51880}/health"`}, &output)
	var result struct{ Data struct{ Version string } }
	if err != nil || json.Unmarshal(output.Bytes(), &result) != nil {
		return ""
	}
	return strings.TrimPrefix(result.Data.Version, "v")
}

func (d dockerEngine) waitHealthy(parent context.Context, id, expected string) bool {
	ctx, cancel := context.WithTimeout(parent, 120*time.Second)
	defer cancel()
	consecutive := 0
	for {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(2 * time.Second):
			if v := d.health(ctx, id); v != "" {
				if v != expected {
					return false
				}
				consecutive++
				if consecutive == 3 {
					return true
				}
			} else {
				consecutive = 0
			}
		}
	}
}

func (d dockerEngine) backup(ctx context.Context, mysql, app string) error {
	dir, err := os.MkdirTemp("/data", "backup-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	dump := []string{"sh", "-c", `MYSQL_PWD="$MYSQL_PASSWORD" exec mysqldump --single-transaction --quick --no-tablespaces --set-gtid-purged=OFF -u"$MYSQL_USER" "$MYSQL_DATABASE"`}
	if err = d.archive(ctx, dir+"/database.sql.gz", mysql, dump); err != nil {
		return err
	}
	if err = d.archive(ctx, dir+"/config.tar.gz", app, []string{"tar", "-C", "/data", "-cf", "-", "secrets.env", "certs", "nginx", "app/hls_key"}); err != nil {
		return err
	}
	if err = os.RemoveAll("/data/backup"); err != nil {
		return err
	}
	return os.Rename(dir, "/data/backup")
}

type backupWriter struct {
	io.Writer
	written int64
}

func (w *backupWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	w.written += int64(n)
	return n, err
}

func (d dockerEngine) archive(ctx context.Context, path, id string, cmd []string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(f)
	out := backupWriter{Writer: gz}
	err = d.exec(ctx, id, cmd, &out)
	if err == nil && out.written == 0 {
		err = errors.New("empty backup")
	}

	if e := gz.Close(); err == nil {
		err = e
	}
	if e := f.Close(); err == nil {
		err = e
	}
	return err
}
