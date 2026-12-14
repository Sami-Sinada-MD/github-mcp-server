package http

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"syscall"
	"testing"
	"time"

	ghcontext "github.com/github/github-mcp-server/pkg/context"
	"github.com/github/github-mcp-server/pkg/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreateHTTPFeatureChecker(t *testing.T) {
	tests := []struct {
		name           string
		staticFeatures []string
		staticInsiders bool
		flagName       string
		headerFeatures []string
		insidersMode   bool
		wantEnabled    bool
	}{
		{
			name:           "allowed issues_granular flag accepted from header",
			flagName:       github.FeatureFlagIssuesGranular,
			headerFeatures: []string{github.FeatureFlagIssuesGranular},
			wantEnabled:    true,
		},
		{
			name:           "allowed pull_requests_granular flag accepted from header",
			flagName:       github.FeatureFlagPullRequestsGranular,
			headerFeatures: []string{github.FeatureFlagPullRequestsGranular},
			wantEnabled:    true,
		},
		{
			name:           "MCP Apps flag accepted from header",
			flagName:       github.MCPAppsFeatureFlag,
			headerFeatures: []string{github.MCPAppsFeatureFlag},
			wantEnabled:    true,
		},
		{
			name:           "MCP Apps form deferral opt-out accepted from header",
			flagName:       github.MCPAppsDisableFormDeferralFeatureFlag,
			headerFeatures: []string{github.MCPAppsDisableFormDeferralFeatureFlag},
			wantEnabled:    true,
		},
		{
			name:           "unknown flag in header is ignored",
			flagName:       "unknown_flag",
			headerFeatures: []string{"unknown_flag"},
			wantEnabled:    false,
		},
		{
			name:           "allowed flag not in header returns false",
			flagName:       github.FeatureFlagIssuesGranular,
			headerFeatures: nil,
			wantEnabled:    false,
		},
		{
			name:           "allowed flag with different flag in header returns false",
			flagName:       github.FeatureFlagIssuesGranular,
			headerFeatures: []string{github.FeatureFlagPullRequestsGranular},
			wantEnabled:    false,
		},
		{
			name:           "multiple allowed flags in header",
			flagName:       github.FeatureFlagIssuesGranular,
			headerFeatures: []string{github.FeatureFlagIssuesGranular, github.FeatureFlagPullRequestsGranular},
			wantEnabled:    true,
		},
		{
			name:           "empty header features",
			flagName:       github.FeatureFlagIssuesGranular,
			headerFeatures: []string{},
			wantEnabled:    false,
		},
		{
			name:         "insiders mode enables MCP Apps without header",
			flagName:     github.MCPAppsFeatureFlag,
			insidersMode: true,
			wantEnabled:  true,
		},
		{
			name:         "insiders mode does not disable MCP Apps form deferral",
			flagName:     github.MCPAppsDisableFormDeferralFeatureFlag,
			insidersMode: true,
			wantEnabled:  false,
		},
		{
			name:           "static feature is enabled without header",
			staticFeatures: []string{github.FeatureFlagCSVOutput},
			flagName:       github.FeatureFlagCSVOutput,
			wantEnabled:    true,
		},
		{
			name:           "static features combine with header features",
			staticFeatures: []string{github.FeatureFlagCSVOutput},
			flagName:       github.FeatureFlagIssuesGranular,
			headerFeatures: []string{github.FeatureFlagIssuesGranular},
			wantEnabled:    true,
		},
		{
			name:           "static insiders enables insiders flags without route context",
			staticInsiders: true,
			flagName:       github.FeatureFlagCSVOutput,
			wantEnabled:    true,
		},
		{
			name:         "insiders mode does not auto-enable ifc labels",
			flagName:     github.FeatureFlagIFCLabels,
			insidersMode: true,
			wantEnabled:  false,
		},
		{
			name:         "insiders mode does not enable granular flags",
			flagName:     github.FeatureFlagIssuesGranular,
			insidersMode: true,
			wantEnabled:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checker := createHTTPFeatureChecker(tt.staticFeatures, tt.staticInsiders)
			ctx := context.Background()
			if len(tt.headerFeatures) > 0 {
				ctx = ghcontext.WithHeaderFeatures(ctx, tt.headerFeatures)
			}
			if tt.insidersMode {
				ctx = ghcontext.WithInsidersMode(ctx, true)
			}

			enabled, err := checker(ctx, tt.flagName)
			require.NoError(t, err)
			assert.Equal(t, tt.wantEnabled, enabled)
		})
	}
}

func TestResolveListenAddresses(t *testing.T) {
	both := []string{"127.0.0.1:8082", "[::1]:8082"}
	tests := []struct {
		name    string
		host    string
		port    int
		want    []string
		wantErr string
	}{
		{
			name: "empty host listens on both loopbacks",
			host: "",
			port: 8082,
			want: both,
		},
		{
			name: "localhost listens on both loopbacks",
			host: "localhost",
			port: 8082,
			want: both,
		},
		{
			name: "ipv4 loopback is joined with port",
			host: "127.0.0.1",
			port: 9090,
			want: []string{"127.0.0.1:9090"},
		},
		{
			name: "ipv4 loopback range is joined with port",
			host: "127.0.0.2",
			port: 9090,
			want: []string{"127.0.0.2:9090"},
		},
		{
			name: "ipv6 loopback is bracketed and joined with port",
			host: "::1",
			port: 9090,
			want: []string{"[::1]:9090"},
		},
		{
			name: "bracketed ipv6 loopback is joined with port",
			host: "[::1]",
			port: 9090,
			want: []string{"[::1]:9090"},
		},
		{
			name:    "all interfaces is rejected",
			host:    "0.0.0.0",
			port:    8082,
			wantErr: "loopback",
		},
		{
			name:    "ipv6 unspecified is rejected",
			host:    "::",
			port:    8082,
			wantErr: "loopback",
		},
		{
			name:    "public ipv4 is rejected",
			host:    "8.8.8.8",
			port:    8082,
			wantErr: "loopback",
		},
		{
			name:    "lan ipv4 is rejected",
			host:    "192.168.1.10",
			port:    8082,
			wantErr: "loopback",
		},
		{
			name:    "hostname is rejected",
			host:    "example.com",
			port:    8082,
			wantErr: "loopback",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveListenAddresses(tt.host, tt.port)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				assert.Empty(t, got)
				return
			}
			require.NoError(t, err)
			if tt.host == "localhost" {
				assert.Contains(t, got, "127.0.0.1:8082")
				assert.Contains(t, got, "[::1]:8082")
				ips, lookupErr := net.LookupIP("localhost")
				require.NoError(t, lookupErr)
				for _, ip := range ips {
					assert.Contains(t, got, loopbackListenAddr(ip, "8082"))
				}
				return
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestListenLoopbackPortZeroSharesPort(t *testing.T) {
	addrs, err := resolveListenAddresses("", 0)
	require.NoError(t, err)

	listeners, _, err := listenLoopback(addrs)
	require.NoError(t, err)
	t.Cleanup(func() { closeListeners(listeners) })
	require.NotEmpty(t, listeners)

	port := listeners[0].Addr().(*net.TCPAddr).Port
	require.NotZero(t, port)
	for _, ln := range listeners {
		assert.Equal(t, port, ln.Addr().(*net.TCPAddr).Port)
	}
	require.NoError(t, dialAddr(t, net.JoinHostPort("127.0.0.1", strconv.Itoa(port))))
	if len(listeners) > 1 {
		require.NoError(t, dialAddr(t, net.JoinHostPort("::1", strconv.Itoa(port))))
	}
}

func TestListenLoopbackAcceptsV4AndV6(t *testing.T) {
	port := freePort(t)
	addrs, err := resolveListenAddresses("", port)
	require.NoError(t, err)

	listeners, skipped, err := listenLoopback(addrs)
	require.NoError(t, err)
	t.Cleanup(func() { closeListeners(listeners) })

	v6, v6err := net.Listen("tcp", "[::1]:0")
	if v6err != nil {
		require.Len(t, listeners, 1)
		assert.Equal(t, []string{addrs[1]}, skipped)
		require.NoError(t, dialAddr(t, net.JoinHostPort("127.0.0.1", strconv.Itoa(port))))
		return
	}
	require.NoError(t, v6.Close())

	assert.Empty(t, skipped)
	require.Len(t, listeners, 2)

	require.NoError(t, dialAddr(t, net.JoinHostPort("127.0.0.1", strconv.Itoa(port))))
	require.NoError(t, dialAddr(t, net.JoinHostPort("::1", strconv.Itoa(port))))
}

func TestListenLoopbackIPv4OnlyRefusesIPv6(t *testing.T) {
	port := freePort(t)
	addrs, err := resolveListenAddresses("127.0.0.1", port)
	require.NoError(t, err)

	listeners, skipped, err := listenLoopback(addrs)
	require.NoError(t, err)
	t.Cleanup(func() { closeListeners(listeners) })
	assert.Empty(t, skipped)
	require.Len(t, listeners, 1)

	require.NoError(t, dialAddr(t, net.JoinHostPort("127.0.0.1", strconv.Itoa(port))))
	require.Error(t, dialAddr(t, net.JoinHostPort("::1", strconv.Itoa(port))))
}

func TestListenLoopbackSkipsUnsupportedFamily(t *testing.T) {
	orig := listenTCP
	t.Cleanup(func() { listenTCP = orig })

	listenTCP = func(network, address string) (net.Listener, error) {
		if network == "tcp" && len(address) > 0 && address[0] == '[' {
			return nil, &net.OpError{Op: "listen", Net: network, Err: syscall.EAFNOSUPPORT}
		}
		return net.Listen(network, "127.0.0.1:0")
	}

	listeners, skipped, err := listenLoopback([]string{"127.0.0.1:18082", "[::1]:18082"})
	require.NoError(t, err)
	t.Cleanup(func() { closeListeners(listeners) })
	require.Len(t, listeners, 1)
	assert.Equal(t, []string{"[::1]:18082"}, skipped)
}

func TestIsMissingAddressFamily(t *testing.T) {
	assert.True(t, isMissingAddressFamily(&net.OpError{Op: "listen", Err: syscall.EAFNOSUPPORT}))
	assert.True(t, isMissingAddressFamily(&net.OpError{Op: "listen", Err: syscall.EADDRNOTAVAIL}))
	assert.True(t, isMissingAddressFamily(fmt.Errorf("listen: %w", &net.OpError{Op: "listen", Err: syscall.Errno(10049)})))
	assert.True(t, isMissingAddressFamily(&net.OpError{Op: "listen", Err: syscall.Errno(10047)}))
	assert.False(t, isMissingAddressFamily(&net.OpError{Op: "listen", Err: syscall.EADDRINUSE}))
	assert.False(t, isMissingAddressFamily(&net.OpError{Op: "listen", Err: syscall.Errno(10048)}))
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())
	return port
}

func dialAddr(t *testing.T, address string) error {
	t.Helper()
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if conn != nil {
		_ = conn.Close()
	}
	return err
}

func TestRunHTTPServerRejectsRemoteBind(t *testing.T) {
	err := RunHTTPServer(ServerConfig{ListenHost: "0.0.0.0", Port: 8082})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "loopback")
}

func TestHeaderAllowedFeatureFlagsMatchesAllowed(t *testing.T) {
	// Ensure HeaderAllowedFeatureFlags delegates to AllowedFeatureFlags
	allowed := github.HeaderAllowedFeatureFlags()
	assert.Equal(t, github.AllowedFeatureFlags, allowed,
		"HeaderAllowedFeatureFlags() should match AllowedFeatureFlags")
	assert.NotEmpty(t, allowed, "AllowedFeatureFlags should not be empty")
}
