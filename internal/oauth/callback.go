package oauth

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"
)

//go:embed templates/*.html
var templateFS embed.FS

var (
	errorTemplate   = template.Must(template.ParseFS(templateFS, "templates/error.html"))
	successTemplate = template.Must(template.ParseFS(templateFS, "templates/success.html"))
)

// callbackResult is delivered by the callback server once the browser redirect
// arrives. Exactly one of code or err is set.
type callbackResult struct {
	code string
	err  error
}

// callbackServer is a short-lived local HTTP server that captures the
// authorization code from the OAuth redirect.
type callbackServer struct {
	server    *http.Server
	listeners []net.Listener
	redirect  string
	results   chan callbackResult
}

// listenCallback binds the local callback listener.
//
// A native run binds both 127.0.0.1 and ::1 so the browser redirect to
// localhost reaches this process on either family, and so another local
// process cannot take the unbound family and receive the authorization code.
// bindAll is set only inside a container, where Docker's published-port DNAT
// delivers traffic to the container's eth0 rather than to loopback; host-side
// exposure is still constrained by the publish (e.g. -p 127.0.0.1:8085:8085).
func listenCallback(port int, bindAll bool) ([]net.Listener, error) {
	if bindAll {
		addr := fmt.Sprintf("0.0.0.0:%d", port)
		listener, err := net.Listen("tcp", addr)
		if err != nil {
			return nil, fmt.Errorf("starting callback listener on %s: %w", addr, err)
		}
		return []net.Listener{listener}, nil
	}

	v4, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, fmt.Errorf("starting callback listener on 127.0.0.1:%d: %w", port, err)
	}
	boundPort := v4.Addr().(*net.TCPAddr).Port
	v6, err := net.Listen("tcp", fmt.Sprintf("[::1]:%d", boundPort))
	if err != nil {
		if missingIPv6Loopback(err) {
			return []net.Listener{v4}, nil
		}
		_ = v4.Close()
		return nil, fmt.Errorf("starting callback listener on [::1]:%d: %w", boundPort, err)
	}
	return []net.Listener{v4, v6}, nil
}

func missingIPv6Loopback(err error) bool {
	if errors.Is(err, syscall.EAFNOSUPPORT) ||
		errors.Is(err, syscall.EPROTONOSUPPORT) ||
		errors.Is(err, syscall.EADDRNOTAVAIL) {
		return true
	}
	// Windows returns Winsock codes that do not match the syscall constants.
	var errno syscall.Errno
	if errors.As(err, &errno) {
		switch errno {
		case 10047, 10043, 10049: // WSAEAFNOSUPPORT, WSAEPROTONOSUPPORT, WSAEADDRNOTAVAIL
			return true
		}
	}
	return false
}

// newCallbackServer starts a callback server on listeners that validates state
// and reports the result on a buffered channel. The redirect URI always uses
// localhost so it matches the value registered on the OAuth/GitHub App.
func newCallbackServer(listeners []net.Listener, expectedState string) *callbackServer {
	cs := &callbackServer{
		server:    &http.Server{ReadHeaderTimeout: 10 * time.Second}, // ReadHeaderTimeout guards against Slowloris.
		listeners: listeners,
		redirect:  fmt.Sprintf("http://localhost:%d/callback", listeners[0].Addr().(*net.TCPAddr).Port),
		results:   make(chan callbackResult, 1),
	}
	cs.server.Handler = cs.handler(expectedState)

	for _, ln := range listeners {
		go func(ln net.Listener) {
			if err := cs.server.Serve(ln); err != nil && err != http.ErrServerClosed {
				cs.report(callbackResult{err: fmt.Errorf("callback server: %w", err)})
			}
		}(ln)
	}

	return cs
}

// handler renders the callback endpoint. It reports the outcome exactly once and
// always shows the user a friendly page. A non-loopback Host is rejected so a
// DNS-rebinding page cannot deliver or read the authorization redirect.
func (cs *callbackServer) handler(expectedState string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()

		if errCode := q.Get("error"); errCode != "" {
			msg := errCode
			if desc := q.Get("error_description"); desc != "" {
				msg = fmt.Sprintf("%s: %s", errCode, desc)
			}
			cs.report(callbackResult{err: fmt.Errorf("authorization failed: %s", msg)})
			renderError(w, msg)
			return
		}

		if q.Get("state") != expectedState {
			cs.report(callbackResult{err: fmt.Errorf("state mismatch (possible CSRF)")})
			renderError(w, "state mismatch")
			return
		}

		code := q.Get("code")
		if code == "" {
			cs.report(callbackResult{err: fmt.Errorf("no authorization code in callback")})
			renderError(w, "no authorization code received")
			return
		}

		cs.report(callbackResult{code: code})
		renderSuccess(w)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !callbackHostAllowed(r.Host) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func callbackHostAllowed(hostport string) bool {
	hostport = strings.TrimSpace(hostport)
	if hostport == "" {
		return false
	}
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
	}
	host = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSuffix(host, "]"), "["), ".")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// report delivers the first outcome and drops later ones (the channel is
// buffered for one; subsequent redirect retries must not block the handler).
func (cs *callbackServer) report(res callbackResult) {
	select {
	case cs.results <- res:
	default:
	}
}

// wait blocks for the callback outcome or ctx cancellation, then shuts the
// server down. It is safe to call once per server.
func (cs *callbackServer) wait(ctx context.Context) (string, error) {
	defer cs.close()
	select {
	case res := <-cs.results:
		return res.code, res.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (cs *callbackServer) close() {
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = cs.server.Shutdown(shutdownCtx)
	for _, ln := range cs.listeners {
		_ = ln.Close()
	}
}

func renderSuccess(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := successTemplate.Execute(w, nil); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}

// renderError shows the failure page. html/template auto-escapes msg, so a
// hostile error_description cannot inject markup.
func renderError(w http.ResponseWriter, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := errorTemplate.Execute(w, struct{ ErrorMessage string }{ErrorMessage: msg}); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}
