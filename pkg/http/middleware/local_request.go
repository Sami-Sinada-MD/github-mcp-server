package middleware

import (
	"net"
	"net/http"
	"net/url"
	"strings"
)

// RequireLoopbackRequest rejects requests that reach the loopback HTTP server
// through a non-local name. A browser can be steered at 127.0.0.1 by DNS
// rebinding, and the rebound request carries the attacker's Host. Direct
// browser calls from a remote page carry that page's Origin. Native clients
// send no Origin and address the server as localhost or a loopback IP.
//
// baseURLHost, when set, is also accepted so a reverse proxy on this machine
// can forward the public name configured with --base-url. trustProxyHeaders
// accepts any Host and Origin because that mode is an explicit proxy
// deployment; the listener itself stays on loopback.
func RequireLoopbackRequest(baseURLHost string, trustProxyHeaders bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if trustProxyHeaders || loopbackRequestAllowed(r, baseURLHost) {
				next.ServeHTTP(w, r)
				return
			}
			http.Error(w, "Forbidden", http.StatusForbidden)
		})
	}
}

// BaseURLHostname returns the host of a configured public base URL, or "".
func BaseURLHostname(baseURL string) string {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		return ""
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func loopbackRequestAllowed(r *http.Request, baseURLHost string) bool {
	host := requestHostname(r.Host)
	if !hostAllowed(host, baseURLHost) {
		return false
	}
	return originAllowed(r.Header.Get("Origin"), baseURLHost)
}

func hostAllowed(host, baseURLHost string) bool {
	if isLoopbackHostname(host) {
		return true
	}
	return baseURLHost != "" && strings.EqualFold(host, baseURLHost)
}

func originAllowed(origin, baseURLHost string) bool {
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		// Desktop clients may send an application scheme. A remote page
		// origin is always http or https.
		return true
	}
	host := u.Hostname()
	if isLoopbackHostname(host) {
		return true
	}
	return baseURLHost != "" && strings.EqualFold(host, baseURLHost)
}

func requestHostname(hostport string) string {
	hostport = strings.TrimSpace(hostport)
	if hostport == "" {
		return ""
	}
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
	}
	host = strings.TrimPrefix(host, "[")
	host = strings.TrimSuffix(host, "]")
	return strings.TrimSuffix(host, ".")
}

func isLoopbackHostname(host string) bool {
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
