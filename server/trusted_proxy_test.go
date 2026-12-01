package server

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTrustedProxyClientIP(t *testing.T) {
	for _, tc := range []struct {
		name, remote, trust, xff, real, want string
	}{
		{"直连忽略伪造", "192.0.2.10:54321", "", "203.0.113.4", "198.51.100.5", "192.0.2.10"},
		{"未受信代理", "192.0.2.10:54321", "10.0.0.0/8", "203.0.113.4", "", "192.0.2.10"},
		{"代理单跳", "10.0.0.2:54321", "10.0.0.0/8", "203.0.113.4", "", "203.0.113.4"},
		{"受信多跳", "10.0.0.2:54321", "10.0.0.0/8", "203.0.113.4, 10.0.0.3", "", "203.0.113.4"},
		{"伪造链前缀", "10.0.0.2:54321", "10.0.0.0/8", "198.51.100.99, 203.0.113.4", "", "203.0.113.4"},
		{"非法链拒绝兜底头", "10.0.0.2:54321", "10.0.0.0/8", "unknown", "203.0.113.4", "10.0.0.2"},
		{"受信真实头", "10.0.0.2:54321", "10.0.0.2", "", "203.0.113.4", "203.0.113.4"},
		{"IPv6", "[2001:db8:1::2]:54321", "2001:db8:1::/64", "2001:db8:2::4", "", "2001:db8:2::4"},
		{"IPv4映射", "[::ffff:10.0.0.2]:54321", "::ffff:10.0.0.0/104", "::ffff:203.0.113.4", "", "203.0.113.4"},
		{"配置错误整份拒绝", "10.0.0.2:54321", "10.0.0.2,错误", "203.0.113.4", "", "10.0.0.2"},
		{"过长链", "10.0.0.2:54321", "10.0.0.0/8", strings.Repeat("1", 4097), "", "10.0.0.2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GONDAR_TRUSTED_PROXIES", tc.trust)
			r := httptest.NewRequest("POST", "/api/auth/login", nil)
			r.RemoteAddr = tc.remote
			r.Header.Set("X-Forwarded-For", tc.xff)
			r.Header.Set("X-Real-IP", tc.real)
			if got := clientIP(r); got != tc.want {
				t.Fatalf("来源=%q，期望=%q", got, tc.want)
			}
		})
	}
}

func TestTrustedProxyMultipleHeaderLines(t *testing.T) {
	proxies, err := parseTrustedProxies("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "10.0.0.2:80"
	r.Header.Add("X-Forwarded-For", "198.51.100.99")
	r.Header.Add("X-Forwarded-For", "203.0.113.4, 10.0.0.3")
	if got := forwardedClientIP(r, proxies); got != "203.0.113.4" {
		t.Fatalf("错误信任左侧来源: %s", got)
	}
}
