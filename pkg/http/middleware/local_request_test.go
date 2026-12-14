package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/github/github-mcp-server/pkg/http/middleware"
	"github.com/stretchr/testify/assert"
)

func TestRequireLoopbackRequest(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	tests := []struct {
		name       string
		host       string
		origin     string
		baseURL    string
		trustProxy bool
		want       int
	}{
		{name: "localhost host without origin", host: "localhost:8082", want: http.StatusOK},
		{name: "ipv4 loopback host", host: "127.0.0.1:8082", want: http.StatusOK},
		{name: "ipv6 loopback host", host: "[::1]:8082", want: http.StatusOK},
		{name: "loopback range host", host: "127.0.0.2:8082", want: http.StatusOK},
		{name: "localhost origin from a local browser client", host: "localhost:8082", origin: "http://localhost:6274", want: http.StatusOK},
		{name: "loopback IP origin", host: "127.0.0.1:8082", origin: "http://127.0.0.1:6274", want: http.StatusOK},
		{name: "ipv6 loopback origin", host: "[::1]:8082", origin: "http://[::1]:6274", want: http.StatusOK},
		{name: "application scheme origin", host: "localhost:8082", origin: "vscode-webview://local", want: http.StatusOK},
		{name: "dns rebinding host is rejected", host: "evil.example:8082", want: http.StatusForbidden},
		{name: "remote origin is rejected", host: "127.0.0.1:8082", origin: "https://evil.example", want: http.StatusForbidden},
		{name: "null origin is rejected", host: "localhost:8082", origin: "null", want: http.StatusForbidden},
		{name: "empty host is rejected", host: "", want: http.StatusForbidden},
		{name: "public host is rejected", host: "myserver.com", want: http.StatusForbidden},
		{name: "configured base URL host is accepted", host: "myserver.com", baseURL: "https://myserver.com", want: http.StatusOK},
		{name: "configured base URL origin is accepted", host: "myserver.com", origin: "https://myserver.com", baseURL: "https://myserver.com/mcp", want: http.StatusOK},
		{name: "other origin is rejected even with base URL", host: "myserver.com", origin: "https://evil.example", baseURL: "https://myserver.com", want: http.StatusForbidden},
		{name: "trusted proxy accepts forwarded host", host: "myserver.com", origin: "https://myserver.com", trustProxy: true, want: http.StatusOK},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := middleware.RequireLoopbackRequest(middleware.BaseURLHostname(tt.baseURL), tt.trustProxy)(inner)
			req := httptest.NewRequest(http.MethodPost, "/", nil)
			req.Host = tt.host
			if tt.origin != "" {
				req.Header.Set("Origin", tt.origin)
			}
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)
			assert.Equal(t, tt.want, rr.Code)
		})
	}
}
