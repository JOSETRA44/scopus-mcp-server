# Releasing

1. Make sure CI is green on `main`. The `release-dry-run` job rehearses the release: GoReleaser
   config, universal macOS binary, `.mcpb` bundle, npm packages and the install script.
2. Update `CHANGELOG.md` and the `version` fields in `server.json`.
3. Tag and push:

   ```bash
   git tag -a v0.2.0 -m "v0.2.0"
   git push origin v0.2.0
   ```

The `Release` workflow then publishes, using only GitHub's built-in token:

| Artifact | Where |
|---|---|
| Binaries (`scopus-mcp_<v>_<os>_<arch>`), `checksums.txt` | GitHub Release |
| Docker image (linux/amd64, linux/arm64) | `ghcr.io/josetra44/scopus-mcp-server:<v>` and `:latest` |
| Claude Desktop extension `scopus-mcp.mcpb` | GitHub Release |
| npm `scopus-mcp-server` + 6 platform packages | npmjs.com, **only if the `NPM_TOKEN` secret exists** |
| MCP Registry entry `io.github.JOSETRA44/scopus-mcp-server` | registry.modelcontextprotocol.io (GitHub OIDC; best effort) |

The install scripts always fetch the newest release, so nothing else needs updating.

## Enabling npm (one-time)

1. Create an account at <https://www.npmjs.com/> (enable two-factor authentication).
2. Create an **Automation** access token: avatar → *Access Tokens* → *Generate New Token*.
   A granular token with publish rights for `scopus-mcp-server*` works.
3. In GitHub: *Settings → Secrets and variables → Actions → New repository secret*, named
   `NPM_TOKEN`, with that value. Never paste it in chats, issues or commits.
4. Re-run the `Release` workflow for the tag, or push the next tag.

## First-time image visibility

The first push to ghcr.io creates a **private** package. Make it public once:
GitHub → your profile → *Packages* → `scopus-mcp-server` → *Package settings* → *Change visibility*.
After that, `docker pull` and the MCP Registry OCI entry work without login.
