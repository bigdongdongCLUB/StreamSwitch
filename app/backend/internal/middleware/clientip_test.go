package middleware

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestClientIP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		name, remote, realIP, xff, want string
	}{
		{"经本机 Nginx：取 X-Real-IP", "127.0.0.1:5000", "203.0.113.7", "6.6.6.6, 203.0.113.7", "203.0.113.7"},
		{"伪造的 XFF 第一段不生效", "127.0.0.1:5000", "", "6.6.6.6, 203.0.113.7", "203.0.113.7"},
		{"IPv6 回环同样视为本机代理", "[::1]:5000", "203.0.113.8", "", "203.0.113.8"},
		{"直连后端：忽略所有代理头", "198.51.100.9:4000", "6.6.6.6", "6.6.6.6", "198.51.100.9"},
		{"代理头非法时退回对端地址", "127.0.0.1:5000", "not-an-ip", "", "127.0.0.1"},
		{"无代理头的本机请求", "127.0.0.1:5000", "", "", "127.0.0.1"},
	}
	for _, tc := range cases {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/api/v1/auth/login", nil)
		c.Request.RemoteAddr = tc.remote
		if tc.realIP != "" {
			c.Request.Header.Set("X-Real-IP", tc.realIP)
		}
		if tc.xff != "" {
			c.Request.Header.Set("X-Forwarded-For", tc.xff)
		}
		if got := ClientIP(c); got != tc.want {
			t.Errorf("%s：得到 %q，期望 %q", tc.name, got, tc.want)
		}
	}
}
