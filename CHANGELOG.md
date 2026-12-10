# Changelog

## [0.1.0] — 2026-12-10

First release of the Go server.

### Added (local use)
- `scopus-mcp setup`: bilingual wizard (English/Spanish) that checks the user's own Elsevier key and
  saves it privately (0600, atomic write). It reads keys saved by the Python `scopus setup`.
- `scopus-mcp install|uninstall <client>`: registers the server with Claude Desktop, Claude Code,
  Cursor, VS Code and Windsurf. It keeps other entries, writes a `.bak` backup, supports `--dry-run`,
  and never writes the key into client files.
- `scopus-mcp doctor`, `config print` and `logout`. stdio mode now uses the saved key when
  `SCOPUS_API_KEY` is not set.
- Distribution: install scripts with SHA-256 verification (`install.sh`, `install.ps1`), a Claude
  Desktop extension (`scopus-mcp.mcpb`), npm packages (`npx -y scopus-mcp-server`), and an MCP
  Registry entry. CI rehearses the release on every push.

### Added (server)
- Go rewrite of the Scopus MCP server as a remote, multi-tenant service.
- Each user connects with their own Elsevier API key: OAuth 2.1 (dynamic client registration,
  PKCE, consent page, rotating refresh tokens) with keys sealed inside tokens, or the
  `X-Scopus-Api-Key` header.
- Stateless Streamable HTTP endpoint (`/mcp`) and stdio mode in the same binary.
- The 12 tools, 3 prompts and 3 resources of the Python server, with the same names and fields.
- Per-key isolation of cache, request pacing, quota tracking and concurrency; request
  coalescing; optional Redis for multi-replica deployments.
- Prometheus metrics, health/readiness probes, structured logs with credential redaction.
- Docker image, Compose (Caddy + Redis), Kubernetes, Cloud Run and Fly.io manifests;
  CI (tests, lint, govulncheck, image build) and tag-based releases with GoReleaser.
- Client ID Metadata Documents (CIMD) as an alternative to dynamic client registration,
  so clients that identify with an HTTPS metadata document (as ChatGPT prefers) can
  connect; the metadata fetch is SSRF-hardened (public IPs only, no proxies or
  redirects, 16 KiB cap). See docs/CONNECTOR-COMPLIANCE.md for the full audit of the
  ChatGPT/Claude connector requirements (RFC 9728/8414 discovery, PKCE S256,
  `WWW-Authenticate` challenge, explicit tool annotations).

### Changed
- Token audience is now matched exactly against the public `/mcp` URL when tokens are
  issued, accepted and refreshed.
- Toolchain pinned to Go 1.26.12 (fixes GO-2026-7049, -7051 and -7052 in net/http; govulncheck clean).
- Fly.io manifest: HTTP `idle_timeout` raised to 600 s so long-running
  `scopus_analyze_results` calls are not cut off by the proxy.
