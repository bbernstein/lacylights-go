package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIsDirectLoopbackRequest(t *testing.T) {
	for _, tc := range []struct {
		name       string
		remoteAddr string
		header     string // set on the request when not empty
		value      string
		want       bool
	}{
		{name: "ipv4_loopback", remoteAddr: "127.0.0.1:5000", want: true},
		{name: "ipv6_loopback", remoteAddr: "[::1]:5000", want: true},
		{name: "remote_address", remoteAddr: "10.0.0.7:5555"},
		{name: "empty_address", remoteAddr: ""},
		{name: "not_an_address", remoteAddr: "not-an-address"},
		{name: "host_is_not_an_ip", remoteAddr: "nothost:5000"},
		{name: "x_forwarded_for", remoteAddr: "127.0.0.1:5000", header: "X-Forwarded-For", value: "10.0.0.7"},
		{name: "x_real_ip", remoteAddr: "127.0.0.1:5000", header: "X-Real-IP", value: "10.0.0.7"},
		{name: "x_forwarded_proto", remoteAddr: "127.0.0.1:5000", header: "X-Forwarded-Proto", value: "https"},
		{name: "x_forwarded_host", remoteAddr: "127.0.0.1:5000", header: "X-Forwarded-Host", value: "example.com"},
		{name: "forwarded", remoteAddr: "127.0.0.1:5000", header: "Forwarded", value: "for=10.0.0.7"},
		{name: "via", remoteAddr: "127.0.0.1:5000", header: "Via", value: "1.1 proxy"},
		{name: "origin", remoteAddr: "127.0.0.1:5000", header: "Origin", value: "http://localhost:3000"},
		{name: "empty_header_still_counts", remoteAddr: "127.0.0.1:5000", header: "X-Real-IP", value: ""},
		{name: "unrelated_header", remoteAddr: "127.0.0.1:5000", header: "Content-Type", value: "application/json", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/graphql", nil)
			req.RemoteAddr = tc.remoteAddr
			if tc.header != "" {
				req.Header.Set(tc.header, tc.value)
			}
			if got := isDirectLoopbackRequest(req); got != tc.want {
				t.Errorf("isDirectLoopbackRequest() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAuthenticate_MarksDirectLoopback(t *testing.T) {
	if IsDirectLoopback(context.Background()) {
		t.Error("IsDirectLoopback must be false for a context without a request")
	}

	for _, tc := range []struct {
		name        string
		authEnabled bool
		remoteAddr  string
		realIP      string
		want        bool
	}{
		{name: "auth_on_loopback", authEnabled: true, remoteAddr: "127.0.0.1:5000", want: true},
		{name: "auth_on_proxied_loopback", authEnabled: true, remoteAddr: "127.0.0.1:5000", realIP: "10.0.0.7"},
		{name: "auth_on_remote", authEnabled: true, remoteAddr: "10.0.0.7:5555"},
		{name: "auth_off_loopback", authEnabled: false, remoteAddr: "127.0.0.1:5000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/graphql", nil)
			req.RemoteAddr = tc.remoteAddr
			if tc.realIP != "" {
				req.Header.Set("X-Real-IP", tc.realIP)
			}

			called := false
			handler := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				called = true
				if got := IsDirectLoopback(r.Context()); got != tc.want {
					t.Errorf("IsDirectLoopback() = %v, want %v", got, tc.want)
				}
				if IsAuthenticated(r.Context()) {
					t.Error("a direct loopback request must not count as authenticated")
				}
			})
			NewAuthMiddleware(createTestAuthService(t, tc.authEnabled)).
				Authenticate(handler).ServeHTTP(httptest.NewRecorder(), req)
			if !called {
				t.Fatal("handler was not called")
			}
		})
	}
}

// An IPv4 address written in IPv6 form is still loopback, or still remote.
func TestIsDirectLoopbackRequest_IPv4MappedIPv6(t *testing.T) {
	for remoteAddr, want := range map[string]bool{
		"[::ffff:127.0.0.1]:5000": true,
		"[::ffff:10.0.0.7]:5000":  false,
	} {
		t.Run(remoteAddr, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/graphql", nil)
			req.RemoteAddr = remoteAddr
			if got := isDirectLoopbackRequest(req); got != want {
				t.Errorf("isDirectLoopbackRequest() = %v, want %v", got, want)
			}
		})
	}
}
