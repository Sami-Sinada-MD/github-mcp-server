package http

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	ghcontext "github.com/github/github-mcp-server/pkg/context"
	"github.com/github/github-mcp-server/pkg/github"
	"github.com/github/github-mcp-server/pkg/http/middleware"
	"github.com/github/github-mcp-server/pkg/http/oauth"
	"github.com/github/github-mcp-server/pkg/inventory"
	"github.com/github/github-mcp-server/pkg/lockdown"
	"github.com/github/github-mcp-server/pkg/observability"
	"github.com/github/github-mcp-server/pkg/observability/metrics"
	"github.com/github/github-mcp-server/pkg/scopes"
	"github.com/github/github-mcp-server/pkg/translations"
	"github.com/github/github-mcp-server/pkg/utils"
	"github.com/go-chi/chi/v5"
)

type ServerConfig struct {
	// Version of the server
	Version string

	// GitHub Host to target for API requests (e.g. github.com or github.enterprise.com)
	Host string

	// Port to listen on (default: 8082).
	Port int

	// ListenHost is the loopback address the HTTP server binds to.
	// Empty or "localhost" listens on both 127.0.0.1 and ::1, so a
	// client that resolves localhost to either address can connect.
	// "127.0.0.1" or "::1" listens on that address only.
	// Any other address is rejected so the process cannot accept
	// connections from the network. Combined with Port.
	ListenHost string

	// BaseURL is the publicly accessible URL of this server for OAuth resource metadata.
	// If not set, the server will derive the URL from incoming request headers.
	BaseURL string

	// ResourcePath is the externally visible base path for this server (e.g., "/mcp").
	// This is used to restore the original path when a proxy strips a base path before forwarding.
	ResourcePath string

	// TrustProxyHeaders indicates whether X-Forwarded-Host and X-Forwarded-Proto
	// should be honored when constructing OAuth resource metadata URLs. Only
	// enable this when the server is deployed behind a trusted proxy that sets
	// these headers. When BaseURL is set, it always wins and this setting has
	// no effect.
	TrustProxyHeaders bool

	// ExportTranslations indicates if we should export translations
	// See: https://github.com/github/github-mcp-server?tab=readme-ov-file#i18n--overriding-descriptions
	ExportTranslations bool

	// EnableCommandLogging indicates if we should log commands
	EnableCommandLogging bool

	// Path to the log file if not stderr
	LogFilePath string

	// Content window size
	ContentWindowSize int

	// LockdownMode indicates if we should enable lockdown mode
	LockdownMode bool

	// RepoAccessCacheTTL overrides the default TTL for repository access cache entries.
	RepoAccessCacheTTL *time.Duration

	// ScopeChallenge indicates if we should return OAuth scope challenges, and if we should perform
	// tool filtering based on token scopes.
	ScopeChallenge bool

	// ReadOnly indicates if we should only register read-only tools.
	// When set via CLI flag, this acts as an upper bound — per-request headers
	// cannot re-enable write tools.
	ReadOnly bool

	// EnabledToolsets is a list of toolsets to enable.
	// When set via CLI flag, per-request headers can only narrow within these toolsets.
	EnabledToolsets []string

	// EnabledTools is a list of specific tools to enable (additive to toolsets).
	EnabledTools []string

	// ExcludeTools is a list of tool names to disable regardless of other settings.
	// When set via CLI flag, per-request headers cannot re-include these tools.
	ExcludeTools []string

	// EnabledFeatures is a list of feature flags that are enabled.
	EnabledFeatures []string

	// InsidersMode expands to the curated set of feature flags enabled for insiders.
	InsidersMode bool
}

func RunHTTPServer(cfg ServerConfig) error {
	addrs, err := resolveListenAddresses(cfg.ListenHost, cfg.Port)
	if err != nil {
		return err
	}

	// Create app context
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	t, dumpTranslations := translations.TranslationHelper()

	var slogHandler slog.Handler
	var logOutput io.Writer
	if cfg.LogFilePath != "" {
		file, err := os.OpenFile(cfg.LogFilePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			return fmt.Errorf("failed to open log file: %w", err)
		}
		logOutput = file
		slogHandler = slog.NewTextHandler(logOutput, &slog.HandlerOptions{Level: slog.LevelDebug})
	} else {
		logOutput = os.Stderr
		slogHandler = slog.NewTextHandler(logOutput, &slog.HandlerOptions{Level: slog.LevelInfo})
	}
	logger := slog.New(slogHandler)
	logger.Info("starting server", "version", cfg.Version, "host", cfg.Host, "lockdownEnabled", cfg.LockdownMode, "readOnly", cfg.ReadOnly, "insidersMode", cfg.InsidersMode)

	apiHost, err := utils.NewAPIHost(cfg.Host)
	if err != nil {
		return fmt.Errorf("failed to parse API host: %w", err)
	}

	repoAccessOpts := []lockdown.RepoAccessOption{
		lockdown.WithLogger(logger.With("component", "lockdown")),
	}
	if cfg.RepoAccessCacheTTL != nil {
		repoAccessOpts = append(repoAccessOpts, lockdown.WithTTL(*cfg.RepoAccessCacheTTL))
	}

	featureChecker := createHTTPFeatureChecker(cfg.EnabledFeatures, cfg.InsidersMode)

	obs, err := observability.NewExporters(logger, metrics.NewNoopMetrics())
	if err != nil {
		return fmt.Errorf("failed to create observability exporters: %w", err)
	}

	deps := github.NewRequestDeps(
		apiHost,
		cfg.Version,
		cfg.LockdownMode,
		repoAccessOpts,
		t,
		cfg.ContentWindowSize,
		featureChecker,
		obs,
	)

	// Initialize the global tool scope map
	err = initGlobalToolScopeMap(t)
	if err != nil {
		return fmt.Errorf("failed to initialize tool scope map: %w", err)
	}

	// Register OAuth protected resource metadata endpoints
	oauthCfg := &oauth.Config{
		BaseURL:           cfg.BaseURL,
		ResourcePath:      cfg.ResourcePath,
		TrustProxyHeaders: cfg.TrustProxyHeaders,
	}

	serverOptions := []HandlerOption{}
	if cfg.ScopeChallenge {
		scopeFetcher := scopes.NewFetcher(apiHost, scopes.FetcherOptions{})
		serverOptions = append(serverOptions, WithScopeFetcher(scopeFetcher))
	}

	r := chi.NewRouter()
	r.Use(middleware.RequireLoopbackRequest(middleware.BaseURLHostname(cfg.BaseURL), cfg.TrustProxyHeaders))
	handler := NewHTTPMcpHandler(ctx, &cfg, deps, t, logger, apiHost, append(serverOptions, WithFeatureChecker(featureChecker), WithOAuthConfig(oauthCfg))...)
	oauthHandler, err := oauth.NewAuthHandler(oauthCfg, apiHost)
	if err != nil {
		return fmt.Errorf("failed to create OAuth handler: %w", err)
	}

	r.Group(func(r chi.Router) {
		r.Use(middleware.SetCorsHeaders)

		// Register Middleware First, needs to be before route registration
		handler.RegisterMiddleware(r)

		// Register MCP server routes
		handler.RegisterRoutes(r)
	})
	logger.Info("MCP endpoints registered", "baseURL", cfg.BaseURL)

	r.Group(func(r chi.Router) {
		// Register OAuth protected resource metadata endpoints
		oauthHandler.RegisterRoutes(r)
	})
	logger.Info("OAuth protected resource endpoints registered", "baseURL", cfg.BaseURL)

	listeners, skipped, err := listenLoopback(addrs)
	if err != nil {
		return err
	}
	for _, addr := range skipped {
		logger.Warn("skipping loopback address", "addr", addr)
	}

	httpSvr := &http.Server{
		Handler:           r,
		ReadHeaderTimeout: 60 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		logger.Info("shutting down server")
		if err := httpSvr.Shutdown(shutdownCtx); err != nil {
			logger.Error("error during server shutdown", "error", err)
		}
	}()

	if cfg.ExportTranslations {
		// Once server is initialized, all translations are loaded
		dumpTranslations()
	}

	bound := make([]string, len(listeners))
	for i, ln := range listeners {
		bound[i] = ln.Addr().String()
	}
	logger.Info("HTTP server listening", "addrs", bound)

	errCh := make(chan error, len(listeners))
	for _, ln := range listeners {
		go func(ln net.Listener) {
			errCh <- httpSvr.Serve(ln)
		}(ln)
	}
	var serveErr error
	for range listeners {
		if err := <-errCh; err != nil && !errors.Is(err, http.ErrServerClosed) && serveErr == nil {
			serveErr = err
			stop()
		}
	}
	if serveErr != nil {
		return fmt.Errorf("HTTP server error: %w", serveErr)
	}

	logger.Info("server stopped gracefully")
	return nil
}

// resolveListenAddresses returns the loopback addresses the HTTP server should
// bind. An empty host or "localhost" means both 127.0.0.1 and ::1, because
// clients resolve localhost to either family and net.Listen on the name "localhost"
// would open only one of them. "localhost" also binds any other loopback address
// it resolves to, so a remapped localhost still reaches this process.
// An explicit loopback IP binds that address only.
// Any other host is rejected so the process is never reachable from another machine.
func resolveListenAddresses(host string, port int) ([]string, error) {
	host = strings.TrimSpace(host)
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	}
	portStr := strconv.Itoa(port)
	if host == "" || strings.EqualFold(host, "localhost") {
		var resolved []net.IP
		if strings.EqualFold(host, "localhost") {
			ips, err := net.LookupIP(host)
			if err != nil {
				return nil, fmt.Errorf("resolving listen host %q: %w", host, err)
			}
			if !allLoopback(ips) {
				return nil, fmt.Errorf("refusing to listen on %q: localhost did not resolve to a loopback address", host)
			}
			resolved = ips
		}
		addrs := []string{
			net.JoinHostPort("127.0.0.1", portStr),
			net.JoinHostPort("::1", portStr),
		}
		for _, ip := range resolved {
			addr := loopbackListenAddr(ip, portStr)
			if !containsAddr(addrs, addr) {
				addrs = append(addrs, addr)
			}
		}
		return addrs, nil
	}

	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return nil, fmt.Errorf("refusing to listen on %q: the HTTP server only accepts loopback addresses (127.0.0.1, ::1, localhost)", host)
	}
	return []string{net.JoinHostPort(ip.String(), portStr)}, nil
}

// listenTCP is replaced in tests that simulate a missing address family.
var listenTCP = net.Listen

// listenLoopback opens every address. When more than one address is requested,
// a missing IPv4 or IPv6 loopback is skipped so the other family still serves.
// Any other listen error closes what was already opened and is returned.
func listenLoopback(addrs []string) ([]net.Listener, []string, error) {
	var listeners []net.Listener
	var skipped []string
	sharedPort := ""
	for _, addr := range addrs {
		listenAddr := addr
		if sharedPort != "" {
			rewritten, err := withListenPort(addr, sharedPort)
			if err != nil {
				closeListeners(listeners)
				return nil, nil, fmt.Errorf("HTTP server listen %s: %w", addr, err)
			}
			listenAddr = rewritten
		}
		ln, err := listenTCP("tcp", listenAddr)
		if err != nil {
			if len(addrs) > 1 && isMissingAddressFamily(err) {
				skipped = append(skipped, addr)
				continue
			}
			closeListeners(listeners)
			return nil, nil, fmt.Errorf("HTTP server listen %s: %w", addr, err)
		}
		if sharedPort == "" {
			if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok {
				sharedPort = strconv.Itoa(tcpAddr.Port)
			}
		}
		listeners = append(listeners, ln)
	}
	if len(listeners) == 0 {
		return nil, skipped, fmt.Errorf("HTTP server could not listen on %s", strings.Join(addrs, ", "))
	}
	return listeners, skipped, nil
}

func closeListeners(listeners []net.Listener) {
	for _, ln := range listeners {
		_ = ln.Close()
	}
}

func isMissingAddressFamily(err error) bool {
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

func loopbackListenAddr(ip net.IP, port string) string {
	if v4 := ip.To4(); v4 != nil {
		return net.JoinHostPort(v4.String(), port)
	}
	return net.JoinHostPort(ip.String(), port)
}

func containsAddr(addrs []string, want string) bool {
	for _, addr := range addrs {
		if addr == want {
			return true
		}
	}
	return false
}

// withListenPort reuses the port assigned to the first listener when the
// caller asked the OS to choose one, so every loopback family shares it.
func withListenPort(addr, port string) (string, error) {
	host, requested, err := net.SplitHostPort(addr)
	if err != nil {
		return "", err
	}
	if requested != "0" {
		return addr, nil
	}
	return net.JoinHostPort(host, port), nil
}

func allLoopback(ips []net.IP) bool {
	if len(ips) == 0 {
		return false
	}
	for _, ip := range ips {
		if !ip.IsLoopback() {
			return false
		}
	}
	return true
}

func initGlobalToolScopeMap(t translations.TranslationHelperFunc) error {
	// Build inventory with all tools to extract scope information
	inv, err := inventory.NewBuilder().
		SetTools(github.AllTools(t)).
		Build()

	if err != nil {
		return fmt.Errorf("failed to build inventory for tool scope map: %w", err)
	}

	// Initialize the global scope map
	scopes.SetToolScopeMapFromInventory(inv)

	return nil
}

// createHTTPFeatureChecker creates a feature checker that resolves static CLI
// features plus per-request header features and insiders mode.
func createHTTPFeatureChecker(enabledFeatures []string, insidersMode bool) inventory.FeatureFlagChecker {
	return func(ctx context.Context, flag string) (bool, error) {
		headerFeatures := ghcontext.GetHeaderFeatures(ctx)
		features := make([]string, 0, len(enabledFeatures)+len(headerFeatures))
		features = append(features, enabledFeatures...)
		features = append(features, headerFeatures...)

		effective := github.ResolveFeatureFlags(features, insidersMode || ghcontext.IsInsidersMode(ctx))
		return effective[flag], nil
	}
}
