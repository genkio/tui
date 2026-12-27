package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDirectOnlyWithoutARelay(t *testing.T) {
	tailnetLocal := &net.TCPAddr{IP: net.ParseIP("100.100.1.1"), Port: 8080}
	lanLocal := &net.TCPAddr{IP: net.ParseIP("192.168.1.5"), Port: 8080}
	for _, tc := range []struct {
		name   string
		remote string
		local  net.Addr
		header http.Header
		want   bool
	}{
		{"terminal client on this machine", "127.0.0.1:5000", nil, nil, true},
		{"ipv6 loopback", "[::1]:5000", nil, nil, true},
		{"tailnet peer", "100.101.2.3:5000", tailnetLocal, nil, true},
		{"tailnet peer over ipv6", "[fd7a:115c:a1e0::5]:5000", tailnetLocal, nil, true},
		{"tunnel from loopback", "127.0.0.1:5000", nil, http.Header{"X-Forwarded-For": {"203.0.113.9"}}, false},
		{"tailscale serve", "127.0.0.1:5000", nil, http.Header{"X-Forwarded-Host": {"mac.tail.ts.net"}}, false},
		{"cloudflared", "127.0.0.1:5000", nil, http.Header{"Cf-Connecting-Ip": {"203.0.113.9"}}, false},
		{"lan", "192.168.1.9:5000", lanLocal, nil, true},
		{"the internet, through a forwarded port", "203.0.113.9:5000", lanLocal, nil, false},
		{"cgnat on a lan, not the tailnet", "100.101.2.3:5000", lanLocal, nil, false},
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host, req.RemoteAddr = "127.0.0.1:8080", tc.remote
		for k, v := range tc.header {
			req.Header[k] = v
		}
		if tc.local != nil {
			req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, tc.local))
		}
		if got := direct(req); got != tc.want {
			t.Errorf("%s: direct = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestHomeOnly(t *testing.T) {
	lan := &net.TCPAddr{IP: net.ParseIP("192.168.1.5"), Port: 8080}
	tailnet := &net.TCPAddr{IP: net.ParseIP("100.100.1.1"), Port: 8080}
	for _, tc := range []struct {
		name, host, remote string
		local              net.Addr
		header             http.Header
		want               bool
	}{
		{"this machine", "127.0.0.1:8080", "127.0.0.1:5000", nil, nil, true},
		{"a tailnet peer", "100.100.1.1:8080", "100.64.0.9:5000", tailnet, nil, true},
		{"a tailnet peer through serve", "mac.tail.ts.net", "127.0.0.1:5000", nil, http.Header{"X-Forwarded-For": {"100.64.0.9"}, "X-Forwarded-Host": {"mac.tail.ts.net"}}, true},
		{"over ipv6 through serve", "mac.tail.ts.net", "127.0.0.1:5000", nil, http.Header{"X-Forwarded-For": {"fd7a:115c:a1e0::5"}}, true},
		{"someone on the wifi", "192.168.1.5:8080", "192.168.1.9:5000", lan, nil, true},
		{"a stranger's site repointed at the wifi address", "evil.example", "192.168.1.9:5000", lan, nil, false},
		{"the internet, through a forwarded port", "198.51.100.1:8080", "203.0.113.9:5000", lan, nil, false},
		{"a proxy on the wifi", "mac.tail.ts.net", "192.168.1.9:5000", lan, http.Header{"X-Forwarded-For": {"100.64.0.9"}}, false},
		{"a funnel", "mac.tail.ts.net", "127.0.0.1:5000", nil, http.Header{"X-Forwarded-For": {"203.0.113.9"}}, false},
		{"a funnel, by its own word", "mac.tail.ts.net", "127.0.0.1:5000", nil, http.Header{"X-Forwarded-For": {"100.64.0.9"}, "Tailscale-Funnel-Request": {"?1"}}, false},
		{"a tunnel handed a forged hop", "mac.tail.ts.net", "127.0.0.1:5000", nil, http.Header{"X-Forwarded-For": {"100.64.0.9, 203.0.113.9"}}, false},
		{"a tunnel behind a proxy of our own", "mac.tail.ts.net", "127.0.0.1:5000", nil, http.Header{"X-Forwarded-For": {"203.0.113.9, 127.0.0.1"}}, false},
		{"cloudflared", "tui.example.com", "127.0.0.1:5000", nil, http.Header{"X-Forwarded-For": {"203.0.113.9"}, "Cf-Connecting-Ip": {"203.0.113.9"}}, false},
		{"a proxy that says nothing of who asked", "mac.tail.ts.net", "127.0.0.1:5000", nil, http.Header{"X-Forwarded-Host": {"mac.tail.ts.net"}}, false},
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host, req.RemoteAddr = tc.host, tc.remote
		for k, v := range tc.header {
			req.Header[k] = v
		}
		if tc.local != nil {
			req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, tc.local))
		}
		rec := httptest.NewRecorder()
		homeOnly(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(rec, req)
		if got := rec.Code == http.StatusOK; got != tc.want {
			t.Errorf("%s: let in = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A stranger's domain can be repointed at this address, and its page is then
// same-origin with the server as far as the browser can tell.
func TestDirectOnlyUnderANameOfOurs(t *testing.T) {
	was := machineName
	machineName = "mac"
	t.Cleanup(func() { machineName = was })
	for host, want := range map[string]bool{
		"127.0.0.1:8080": true, "[::1]:8080": true, "100.100.1.1:8080": true, "localhost:8080": true,
		"mac:8080": true, "mac.tail.ts.net:8080": true, "Mac.local": true,
		"evil.example:8080": false, "127.0.0.1.evil.example": false, "ts.net.evil.example": false, "evilts.net": false,
		"evil:8080": false, "evil.local:8080": false, "mac.evil.local": false, "": false,
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host, req.RemoteAddr = host, "127.0.0.1:5000"
		if got := direct(req); got != want {
			t.Errorf("%s: direct = %v, want %v", host, got, want)
		}
		rec := httptest.NewRecorder()
		homeOnly(http.NotFoundHandler()).ServeHTTP(rec, req)
		if let := rec.Code != http.StatusForbidden; let != want {
			t.Errorf("%s let in = %v, want %v", host, let, want)
		}
	}
}
