package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUpdaterAccess(t *testing.T) {
	u := dockerUpdater{job: upgradeJob{Status: UpgradeStatus{State: "pulling"}}}
	h := u.handler("secret")
	for _, tc := range []struct {
		method, path, key, body string
		want                    int
	}{
		{"GET", "/status", "", "", 403},
		{"GET", "/status", "secret", "", 200},
		{"POST", "/start", "bad", "1.2.0", 403},
		{"POST", "/start", "secret", "1.2.0", 409},
		{"POST", "/start", "secret", "latest", 400},
		{"POST", "/start", "secret", "1.2.3;id", 400},
		{"POST", "/start", "secret", strings.Repeat("1", 50), 400},
		{"POST", "/containers/create", "secret", "", 404},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer "+tc.key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s %s %q got %d", tc.method, tc.path, tc.body, w.Code)
		}
	}
}

func TestDockerReleaseIgnoresNativeAssets(t *testing.T) {
	s := UpgradeService{docker: true, version: "1.1.8", http: &http.Client{Transport: fixtureTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"tag_name":"v1.1.9"}`))}, nil
	})}}
	info, err := s.release(context.Background())
	if err != nil || !info.Available || info.Latest != "1.1.9" {
		t.Fatalf("release=%+v err=%v", info, err)
	}
}

func TestReplacementScope(t *testing.T) {
	d := dockerEngine{project: "demo", image: "bigdongdong1028/streamswitch:latest"}
	if !officialImage("ghcr.io/bigdongdongclub/streamswitch:latest") || officialImage("example.com/bigdongdong1028/streamswitch:latest") || officialImage("bigdongdong1028/streamswitch:1.1.8") {
		t.Fatal("official image allowlist")
	}
	const fixture = `{"Id":"old","Name":"/demo-app-1","Config":{"Image":"bigdongdong1028/streamswitch:latest",
 "Labels":{"com.docker.compose.project":"demo","com.docker.compose.service":"app","io.streamswitch.updatable":"true"},
 "Env":["DB_HOST=mysql","HTTP_PORT=51880","PATH=evil"]},"HostConfig":{"NetworkMode":"demo_default","RestartPolicy":{},"PortBindings":{}},
 "Mounts":[{"Type":"volume","Name":"demo_app-data","Destination":"/data","RW":true},
 {"Type":"volume","Name":"demo_updater-ipc","Destination":"/run/ss-update","RW":false}]}`
	for _, tc := range []struct{ from, to string }{
		{"", ""}, {"demo_default", "host"}, {"demo_app-data", "other_app-data"}, {"volume", "bind"}, {"demo_updater-ipc", "demo_updater-state"},
		{`"RW":false`, `"RW":true`}, {`"demo"`, `"foreign"`}, {":latest", ":1.1.8"},
	} {
		var c appContainer
		if err := json.Unmarshal([]byte(strings.Replace(fixture, tc.from, tc.to, 1)), &c); err != nil {
			t.Fatal(err)
		}
		spec, err := d.replacement(c, "new")
		if tc.from != "" {
			if err == nil {
				t.Errorf("accepted %s => %s", tc.from, tc.to)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(spec)
		if err != nil || bytes.Contains(data, []byte("evil")) || !bytes.Contains(data, []byte("DB_HOST=mysql")) || spec["Labels"].(map[string]string)[jobLabel] != "old" {
			t.Errorf("spec=%s err=%v", data, err)
		}
	}
}

func TestDockerExecStream(t *testing.T) {
	stream := "\x01\x00\x00\x00\x00\x00\x00\x03sql\x02\x00\x00\x00\x00\x00\x00\x04warn"
	var w bytes.Buffer
	if err := copyOutput(&w, strings.NewReader(stream)); err != nil || w.String() != "sql" {
		t.Fatalf("output %q: %v", w.String(), err)
	}
	for _, s := range []string{stream[:2], stream[:10], "\x03" + stream[1:]} {
		if copyOutput(io.Discard, strings.NewReader(s)) == nil {
			t.Fatal("accepted corrupt Docker frame")
		}
	}
}

func TestDockerPullErrorInSuccessResponse(t *testing.T) {
	d := dockerEngine{image: "bigdongdong1028/streamswitch:latest", client: &http.Client{Transport: fixtureTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("tag") != "1.1.9" || r.URL.Query().Get("fromImage") != "bigdongdong1028/streamswitch" {
			t.Fatalf("unexpected request %v", r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"status":"pulling"}{"error":"missing"}`))}, nil
	})}}
	if _, err := d.pull(context.Background(), "1.1.9"); err == nil {
		t.Fatal("missing pull error")
	}
}

func TestRollbackRefusesUnrelatedContainer(t *testing.T) {
	calls := 0
	d := dockerEngine{project: "demo", client: &http.Client{Transport: fixtureTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != "GET" {
			t.Fatalf("unexpected write %v", r.URL)
		}
		id := "old"
		if calls > 1 {
			id = "unrelated"
		}
		body := `{"Id":"` + id + `","Config":{"Labels":{"com.docker.compose.project":"demo","com.docker.compose.service":"app"}}}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}}
	err := d.rollback(context.Background(), upgradeJob{OldID: "old", Name: "demo-app-1"})
	if err == nil || calls != 2 {
		t.Fatalf("calls=%d error=%v", calls, err)
	}
}
