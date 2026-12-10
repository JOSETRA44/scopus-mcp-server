# Configuration

All settings come from environment variables. Invalid values stop the server at startup
with a message naming the variable. Secrets are never printed.

## Remote mode (`scopus-mcp serve`)

| Variable | Default | Description |
|---|---|---|
| `SCOPUS_MCP_SECRET` | — (**required**) | Base64 of ≥32 random bytes. Derives the tenant HMAC key and, unless `SCOPUS_MCP_SEALING_KEYS` is set, the token sealing key. Generate with `scopus-mcp keygen`. Must be identical on every replica. |
| `SCOPUS_MCP_PUBLIC_URL` | — (**required**) | Public base URL, e.g. `https://scopus-mcp.example.org`. Used as OAuth issuer; the MCP endpoint is `<url>/mcp`. Must be `https` (except `localhost`). |
| `SCOPUS_MCP_ADDR` | `:8080` | Listen address. |
| `SCOPUS_MCP_SEALING_KEYS` | derived | Explicit keyring `kid:base64(32 bytes),kid2:...`, **newest first**. See [SECURITY.md](SECURITY.md#key-rotation). |
| `SCOPUS_MCP_RETIRE_DERIVED_KEY` | `false` | Stop accepting tokens sealed with the key derived from `SCOPUS_MCP_SECRET` (finishes the first rotation). |
| `SCOPUS_MCP_HEADER_AUTH` | `true` | Accept `X-Scopus-Api-Key` / `X-Scopus-Inst-Token` headers for clients without OAuth. |
| `SCOPUS_MCP_VALIDATE_KEYS` | `true` | Check the key with Elsevier (one search request) on the consent page. |
| `SCOPUS_MCP_ACCESS_TOKEN_TTL` | `1h` | Access token lifetime. |
| `SCOPUS_MCP_REFRESH_TOKEN_TTL` | `720h` | Refresh token lifetime (rotated on every use). |
| `REDIS_URL` | — | `redis://` or `rediss://`. Enables shared cache, shared request pacing, shared quota state and cluster-wide single-use codes. Recommended for more than one replica. |
| `SCOPUS_MCP_ALLOWED_ORIGINS` | — | Comma-separated browser origins allowed to call `/mcp` directly (server-to-server clients send no `Origin`). |
| `SCOPUS_MCP_MAX_REQUEST_KB` | `256` | Maximum MCP request body size. |
| `SCOPUS_MCP_SHUTDOWN_TIMEOUT` | `25s` | Graceful shutdown drain time. |

## Upstream behaviour (both modes)

| Variable | Default | Description |
|---|---|---|
| `SCOPUS_CACHE_TTL` | `300` | Response cache TTL in seconds; `0` disables caching. Cache is always per API key. |
| `SCOPUS_MCP_CACHE_MAX_MB` | `256` | In-process cache size bound (bytes of response bodies). |
| `SCOPUS_MAX_RETRIES` | `3` | Retries on 429 and transient 5xx. |
| `SCOPUS_MAX_WAIT_SECONDS` | `10` | Total time a call may spend waiting (pacing, quota reset, Retry-After). Longer waits return an error with `retry_after`. |
| `SCOPUS_MCP_RATE_PER_KEY` | `5` | Requests per second per API key and endpoint family sent to Elsevier. |
| `SCOPUS_MCP_RATE_BURST` | `5` | Burst size for the above. |
| `SCOPUS_MCP_MAX_INFLIGHT` | `1024` | Upstream calls in flight per replica. |
| `SCOPUS_MCP_MAX_INFLIGHT_PER_KEY` | `8` | Upstream calls in flight per API key per replica (fairness between users). |
| `SCOPUS_MCP_QUEUE_WAIT` | `5s` | How long a call waits for a free slot before a "retry shortly" error. |
| `SCOPUS_MCP_UPSTREAM_URL` | `https://api.elsevier.com` | Override only for testing (e.g. `scripts/fakeelsevier`). |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error`. |
| `LOG_FORMAT` | `json` | `json` or `text` (stdio mode always logs text to stderr). |

## Local mode (`scopus-mcp` / `scopus-mcp stdio`)

The key is resolved in this order:

1. `SCOPUS_API_KEY` / `SCOPUS_INST_TOKEN` environment variables (as set by a client's `env`
   block or the Claude Desktop extension).
2. The file saved by `scopus-mcp setup`: `credentials.env` in the user configuration folder
   (`~/Library/Application Support/scopus-mcp/` on macOS, `$XDG_CONFIG_HOME/scopus-mcp/` (default `~/.config/scopus-mcp/`) on Linux,
   `%APPDATA%\scopus-mcp\` on Windows), with owner-only permissions.
3. The file written by the Python package's `scopus setup` (same path on macOS/Linux;
   `%LOCALAPPDATA%\scopus-mcp\scopus-mcp\` on Windows).

| Variable | Description |
|---|---|
| `SCOPUS_API_KEY` | Your own Elsevier key (optional if saved with `scopus-mcp setup`). |
| `SCOPUS_INST_TOKEN` | Optional institutional token. |
| `SCOPUS_MCP_LAUNCHER` | Set to `npx` by the npm launcher so `scopus-mcp install` writes `npx -y scopus-mcp-server stdio`. |
