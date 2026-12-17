package service

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// 只实现标准 Compose 部署的固定操作。API 不接受面板指定容器、挂载、镜像或命令。
type dockerEngine struct {
	client         *http.Client
	project, image string
}

const (
	composeProject = "com.docker.compose.project"
	composeService = "com.docker.compose.service"
	jobLabel       = "io.streamswitch.replaces"
)

var projectName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
var errMissing = errors.New("Docker object not found")

func officialImage(image string) bool {
	return image == "bigdongdong1028/streamswitch:latest" || image == "ghcr.io/bigdongdongclub/streamswitch:latest"
}

func (d dockerEngine) request(ctx context.Context, method, path string, in any) (io.ReadCloser, error) {
	return d.requestVersion(ctx, "v1.44", method, path, in)
}

func (d dockerEngine) requestVersion(ctx context.Context, version, method, path string, in any) (io.ReadCloser, error) {
	var body bytes.Buffer
	if in != nil {
		if err := json.NewEncoder(&body).Encode(in); err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://docker/"+version+path, &body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 && !(resp.StatusCode == 304 && method == "POST" && (strings.HasSuffix(path, "/start") || strings.Contains(path, "/stop?"))) {
		resp.Body.Close()
		if resp.StatusCode == 404 {
			return nil, errMissing
		}
		return nil, fmt.Errorf("Docker API %s %s HTTP %d", method, path, resp.StatusCode)
	}
	return resp.Body, nil
}

func (d dockerEngine) api(ctx context.Context, method, path string, in, out any) error {
	r, err := d.request(ctx, method, path, in)
	if err != nil {
		return err
	}
	defer r.Close()
	if out != nil {
		return json.NewDecoder(r).Decode(out)
	}
	return nil
}

type appContainer struct {
	ID, Name, Image string
	Config          struct {
		Image        string
		Labels       map[string]string
		Env          []string
		ExposedPorts map[string]any
	}
	HostConfig struct {
		NetworkMode   string
		PortBindings  json.RawMessage
		RestartPolicy json.RawMessage
		Privileged    bool
		Sysctls       map[string]string
	}
	Mounts []struct {
		Type, Name, Destination string
		RW                      bool
	}
	State struct{ Running bool }
}

func (d dockerEngine) inspect(ctx context.Context, id string) (appContainer, error) {
	var c appContainer
	err := d.api(ctx, "GET", "/containers/"+url.PathEscape(id)+"/json", nil, &c)
	return c, err
}

func (d dockerEngine) service(ctx context.Context, name string) (appContainer, error) {
	filters, _ := json.Marshal(map[string][]string{"label": {composeProject + "=" + d.project, composeService + "=" + name}})
	var list []struct{ ID string }
	if err := d.api(ctx, "GET", "/containers/json?all=1&filters="+url.QueryEscape(string(filters)), nil, &list); err != nil {
		return appContainer{}, err
	}
	if len(list) != 1 {
		return appContainer{}, fmt.Errorf("expected one %s, found %d", name, len(list))
	}
	c, err := d.inspect(ctx, list[0].ID)
	if err != nil {
		return c, err
	}
	if !c.State.Running || c.Config.Labels[composeProject] != d.project || c.Config.Labels[composeService] != name {
		return c, errors.New("invalid compose service")
	}
	return c, nil
}

// 使用 containerd 镜像存储时，新版 Compose 把平台 manifest 摘要写入标签。
// 沿用旧容器的摘要类型，避免下一次 compose up 重复重建。旧引擎使用镜像 ID。
func (d dockerEngine) composeDigest(ctx context.Context, old appContainer, id string) string {
	if label := old.Config.Labels["com.docker.compose.image"]; label == "" || label == old.Image {
		return id
	}
	r, err := d.requestVersion(ctx, "v1.48", "GET", "/images/"+id+"/json?manifests=true", nil)
	if err != nil {
		return id
	}
	defer r.Close()
	var img struct {
		OS, Architecture string
		Manifests        []struct {
			Descriptor struct {
				Digest   string
				Platform struct{ OS, Architecture string }
			}
		}
	}
	if json.NewDecoder(r).Decode(&img) == nil {
		for _, m := range img.Manifests {
			p := m.Descriptor.Platform
			if p.OS == img.OS && p.Architecture == img.Architecture && m.Descriptor.Digest != "" {
				return m.Descriptor.Digest
			}
		}
	}
	return id
}

// 仅复制标准应用的命名卷和端口，禁止透传 HostConfig、启动命令或宿主机目录。
func (d dockerEngine) replacement(c appContainer, composeDigest string) (map[string]any, error) {
	h := c.HostConfig
	if c.ID == "" || c.Name == "" || !officialImage(d.image) || c.Config.Image != d.image || c.Config.Labels["io.streamswitch.updatable"] != "true" ||
		c.Config.Labels[composeProject] != d.project || c.Config.Labels[composeService] != "app" ||
		h.Privileged || h.NetworkMode != d.project+"_default" || len(c.Mounts) != 2 {
		return nil, errors.New("unsupported compose settings")
	}
	expected := map[string]string{"/data": d.project + "_app-data", ipcDir: d.project + "_updater-ipc"}
	var mounts []map[string]any
	for _, m := range c.Mounts {
		if m.Type != "volume" || m.Name == "" || expected[m.Destination] != m.Name || m.RW != (m.Destination == "/data") {
			return nil, errors.New("unexpected volume")
		}
		delete(expected, m.Destination)
		mounts = append(mounts, map[string]any{"Type": "volume", "Source": m.Name, "Target": m.Destination, "ReadOnly": !m.RW})
	}
	labels := make(map[string]string)
	for k, v := range c.Config.Labels {
		if strings.HasPrefix(k, "com.docker.compose.") || k == "io.streamswitch.updatable" {
			labels[k] = v
		}
	}
	labels[jobLabel] = c.ID
	labels["com.docker.compose.image"] = composeDigest
	var env []string
	for _, v := range c.Config.Env {
		k, _, _ := strings.Cut(v, "=")
		switch k {
		case "HTTP_PORT", "HTTPS_PORT", "RTMP_PORT", "RTSP_PORT", "RTMPS_PORT", "APP_PORT", "ZLM_HTTP_PORT", "TZ", "DB_HOST", "DB_PORT", "DB_USER", "DB_NAME", "DB_PASS", "REDIS_HOST", "REDIS_PORT", "REDIS_PASS":
			env = append(env, v)
		}
	}
	return map[string]any{
		"Image": d.image, "Env": env, "Labels": labels, "ExposedPorts": c.Config.ExposedPorts,
		"HostConfig":       map[string]any{"Mounts": mounts, "NetworkMode": h.NetworkMode, "PortBindings": h.PortBindings, "RestartPolicy": h.RestartPolicy, "Sysctls": h.Sysctls},
		"NetworkingConfig": map[string]any{"EndpointsConfig": map[string]any{h.NetworkMode: map[string]any{"Aliases": []string{"app", strings.TrimPrefix(c.Name, "/")}}}},
	}, nil
}

func (d dockerEngine) pull(ctx context.Context, tag string) (string, error) {
	repo := strings.TrimSuffix(d.image, ":latest")
	r, err := d.request(ctx, "POST", "/images/create?fromImage="+url.QueryEscape(repo)+"&tag="+url.QueryEscape(tag), nil)
	if err != nil {
		return "", err
	}
	defer r.Close()
	dec := json.NewDecoder(r)
	for {
		var msg struct {
			Error       string
			ErrorDetail *struct{ Message string }
		}
		err := dec.Decode(&msg)
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		if msg.Error != "" || msg.ErrorDetail != nil {
			return "", errors.New("registry rejected image pull")
		}
	}
	var image struct{ ID string }
	if err = d.api(ctx, "GET", "/images/"+repo+":"+tag+"/json", nil, &image); err != nil {
		return "", err
	}
	if image.ID == "" {
		return "", errors.New("missing image ID")
	}
	return image.ID, nil
}

// Docker 非 TTY exec 对 stdout 和 stderr 使用 8 字节多路复用帧头。只将 stdout 写入备份。
func copyOutput(w io.Writer, r io.Reader) error {
	var header [8]byte
	for {
		_, err := io.ReadFull(r, header[:])
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		dest := w
		if header[0] == 2 {
			dest = io.Discard
		} else if header[0] != 1 {
			return errors.New("invalid exec stream")
		}
		if _, err = io.CopyN(dest, r, int64(binary.BigEndian.Uint32(header[4:]))); err != nil {
			return err
		}
	}
}

func (d dockerEngine) exec(ctx context.Context, id string, cmd []string, out io.Writer) error {
	var op struct{ ID string }
	if err := d.api(ctx, "POST", "/containers/"+id+"/exec", map[string]any{"Cmd": cmd, "AttachStdout": true, "AttachStderr": true}, &op); err != nil {
		return err
	}
	r, err := d.request(ctx, "POST", "/exec/"+op.ID+"/start", map[string]bool{"Detach": false, "Tty": false})
	if err != nil {
		return err
	}
	defer r.Close()
	if err = copyOutput(out, r); err != nil {
		return err
	}
	var status struct {
		Running  bool
		ExitCode *int
	}
	if err = d.api(ctx, "GET", "/exec/"+op.ID+"/json", nil, &status); err != nil {
		return err
	}
	if status.Running || status.ExitCode == nil || *status.ExitCode != 0 {
		return errors.New("container command failed")
	}
	return nil
}
