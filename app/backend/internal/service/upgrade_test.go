package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"testing"
)

func TestNewerRelease(t *testing.T) {
	for _, tc := range []struct {
		latest, current string
		want            bool
	}{
		{"1.10.0", "1.9.9", true},
		{"2.0.0", "1.99.99", true},
		{"1.1.5", "1.1.5", false},
		{"1.0.9", "1.1.0", false},
		{"1.2.0-rc1", "1.1.5", false},
		{"1.2.0", "dev", false},
		{"1.2.0;id", "1.1.5", false},
	} {
		if got := newerRelease(tc.latest, tc.current); got != tc.want {
			t.Errorf("newerRelease(%q, %q) = %t, want %t", tc.latest, tc.current, got, tc.want)
		}
	}
}

type fixtureTransport func(*http.Request) (*http.Response, error)

func (f fixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCheckUpgradeUsesStableReleaseWithChecksummedAsset(t *testing.T) {
	for _, tc := range []struct {
		name, tag         string
		draft, prerelease bool
		checksum, wantErr bool
	}{
		{"valid", "v1.2.0", false, false, true, false},
		{"missing checksum", "v1.2.0", false, false, false, true},
		{"draft", "v1.2.0", true, false, true, true},
		{"prerelease", "v1.2.0", false, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			archive := "streamswitch-linux-" + runtime.GOARCH + ".tar.gz"
			assets := fmt.Sprintf(`{"name":%q}`, archive)
			if tc.checksum {
				assets += fmt.Sprintf(`,{"name":%q}`, archive+".sha256")
			}
			payload := fmt.Sprintf(`{"tag_name":%q,"draft":%t,"prerelease":%t,"assets":[%s]}`,
				tc.tag, tc.draft, tc.prerelease, assets)
			s := &UpgradeService{version: "1.1.5", root: t.TempDir(), http: &http.Client{
				Transport: fixtureTransport(func(r *http.Request) (*http.Response, error) {
					if r.URL.String() != releaseAPI {
						t.Fatalf("请求地址：%s", r.URL)
					}
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(payload))}, nil
				}),
			}}
			info, err := s.Check(context.Background())
			if (err != nil) != tc.wantErr {
				t.Fatalf("Check() error = %v, want error: %t", err, tc.wantErr)
			}
			if !tc.wantErr && (!info.Available || info.Latest != "1.2.0" || info.Release != releasePage+tc.tag) {
				t.Errorf("错误的版本信息：%+v", info)
			}
		})
	}
}
