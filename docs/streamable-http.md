# Streamable HTTP Server

The Streamable HTTP mode runs the GitHub MCP Server as an HTTP service for clients on the same machine. By default the process listens on both `127.0.0.1` and `::1`, so `http://localhost:8082` works whether the client connects with IPv4 or IPv6. Any non-loopback address is rejected, so the server accepts no connections from the network. A reverse proxy on the same host can forward to a loopback port when you want TLS in front of it.

Inside a container, loopback is the container's own loopback. Publishing the port with `-p` does not reach the process. Use the stdio server for containerized clients, or run the HTTP server on the host.

## Features

- **Streamable HTTP Transport** — Full HTTP server with streaming support for real-time tool responses
- **OAuth Metadata Endpoints** — Standard `.well-known/oauth-protected-resource` discovery for OAuth clients
- **Scope Challenge Support** — Automatic scope validation with proper HTTP 403 responses and `WWW-Authenticate` headers
- **Scope Filtering** — Restrict available tools based on authenticated credentials and permissions
- **Custom Base Paths** — Support for reverse proxy deployments with customizable base URLs

## Running the Server

### Basic HTTP Server

Start the server on the default port (8082):

```bash
github-mcp-server http
```

The server listens on `127.0.0.1:8082` and `[::1]:8082`. `--listen-host 127.0.0.1` or `--listen-host ::1` selects one of those addresses. `--listen-host localhost` listens on both. `--listen-host 0.0.0.0` (and any other non-loopback address) exits with an error. If IPv6 loopback is unavailable, the default still serves `127.0.0.1`.

Requests must address the server as `localhost` or a loopback IP. A browser request must also come from a loopback `Origin`, which keeps a remote page or a DNS-rebinding name from calling the local server. When `--base-url` is set, that URL's host is accepted as well so a reverse proxy on the same machine can forward it. `--trust-proxy-headers` accepts the proxy's Host and Origin for that explicit deployment.

### With Scope Challenge

Enable scope validation to enforce GitHub permission checks:

```bash
github-mcp-server http --scope-challenge
```

When `--scope-challenge` is enabled, requests with insufficient scopes receive a `403 Forbidden` response with a `WWW-Authenticate` header indicating the required scopes.

### With OAuth Metadata Discovery

For use behind reverse proxies or with custom domains, expose OAuth metadata endpoints:

```bash
github-mcp-server http --scope-challenge --base-url https://myserver.com --base-path /mcp
```

The OAuth protected resource metadata's `resource` attribute will be populated with the full URL to the server's protected resource endpoint:

```json
{
  "resource_name": "GitHub MCP Server",
  "resource": "https://myserver.com/mcp",
  "authorization_servers": [
    "https://github.com/login/oauth"
  ],
  "scopes_supported": [
    "repo",
    ...
  ],
  ...
}
```

This allows OAuth clients to discover authentication requirements and endpoint information automatically.

### Behind a Trusted Proxy (advanced)

By default, the server ignores the `X-Forwarded-Host` and `X-Forwarded-Proto` headers when constructing OAuth resource metadata URLs, so an untrusted client cannot influence the URL advertised to MCP clients. For most deployments, setting `--base-url` to the externally visible URL is the right approach.

If the server sits behind an internal forwarder that you fully control (for example, an in-cluster gateway that needs to preserve the originating hostname per request), you can opt into honoring those headers:

```bash
github-mcp-server http --trust-proxy-headers
```

Equivalent environment variable: `GITHUB_TRUST_PROXY_HEADERS=1`. Only enable this when the upstream proxy is trusted to set or strip these headers; otherwise prefer `--base-url`. When `--base-url` is set, it always takes precedence and `--trust-proxy-headers` has no effect.

## Client Configuration

### Using OAuth Authentication

If your IDE or client has GitHub credentials configured (i.e. VS Code), simply reference the HTTP server:

```json
{
  "type": "http",
  "url": "http://localhost:8082"
}
```

The server will use the client's existing GitHub authentication.

### Using Bearer Tokens or Custom Headers

To provide PAT credentials, or to customize server behavior preferences, you can include additional headers in the client configuration:

```json
{
  "type": "http",
  "url": "http://localhost:8082",
  "headers": {
    "Authorization": "Bearer ghp_yourtokenhere",
    "X-MCP-Toolsets": "default",
    "X-MCP-Readonly": "true"
  }
}
```

See [Remote Server](./remote-server.md) documentation for more details on client configuration options.
