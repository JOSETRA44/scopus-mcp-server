# Scopus MCP Server

A [Model Context Protocol](https://modelcontextprotocol.io) server for the Elsevier Scopus API.
Use it from **Claude Desktop, Claude.ai, ChatGPT, Claude Code, Cursor, VS Code** or any MCP
client: search papers, retrieve abstracts, analyze authors and citations, and aggregate
research corpora.

**Every user brings their own Elsevier API key and uses their own quota.** Run it on your own
computer in a minute, or host it once for many people.

| | On your computer | As a shared service |
|---|---|---|
| For | One researcher, private use | A lab, library or institution |
| How clients connect | They start the program (stdio) | They open `https://…/mcp` (OAuth) |
| Where the key lives | Your computer only (`scopus-mcp setup`, or Claude Desktop's keychain) | Encrypted inside each user's own token; never stored by the server |
| Guide | [docs/LOCAL.md](docs/LOCAL.md) | [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md) · [docs/CONNECT.md](docs/CONNECT.md) |

> **Resumen en español:** servidor MCP para Scopus. Cada persona usa **su propia API key de
> Elsevier** y **su propia cuota**. Se instala en tu computadora en un minuto (extensión de un clic
> para Claude Desktop, instalador de una línea o `npx`), y `scopus-mcp setup` guarda tu llave y
> configura solo Claude, Cursor y VS Code. También se puede montar en cualquier nube para muchos
> usuarios. Guía local: [docs/LOCAL.md](docs/LOCAL.md).

## Install on your computer

Get an Elsevier API key at <https://dev.elsevier.com/> first. Then pick one:

**Claude Desktop (no terminal):** download `scopus-mcp.mcpb` from the
[latest release](https://github.com/JOSETRA44/scopus-mcp-server/releases/latest), double-click it,
and paste your API key when Claude Desktop asks.

**macOS / Linux:**

```bash
curl -fsSL https://raw.githubusercontent.com/JOSETRA44/scopus-mcp-server/main/install.sh | sh
scopus-mcp setup
```

**Windows (PowerShell):**

```powershell
irm https://raw.githubusercontent.com/JOSETRA44/scopus-mcp-server/main/install.ps1 | iex
scopus-mcp setup
```

**With Node.js:** `npx -y scopus-mcp-server setup`

`scopus-mcp setup` saves your key privately on your computer, checks it with Elsevier, and
configures the MCP clients it finds (Claude Desktop, Claude Code, Cursor, VS Code, Windsurf).
`scopus-mcp doctor` tells you what is configured and what your key can access.
Details and troubleshooting: [docs/LOCAL.md](docs/LOCAL.md).

## Host it for many users

- One static Go binary / distroless image; stateless, so any replica serves any request.
  Add Redis to share cache and quota state.
- OAuth 2.1 with dynamic client registration, client ID metadata documents and PKCE, built in.
  No external identity provider is needed.
- The operator never holds a key. Each user's key is sealed inside their own token.
- Cache, request pacing, quota and concurrency are isolated per key.

### Run your own server

```bash
docker run -p 8080:8080 \
  -e SCOPUS_MCP_SECRET="$(openssl rand -base64 32)" \
  -e SCOPUS_MCP_PUBLIC_URL=http://localhost:8080 \
  ghcr.io/josetra44/scopus-mcp-server
```

Production needs HTTPS and a stable secret; see [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md)
(Docker Compose with automatic TLS, Kubernetes, Cloud Run, Fly.io, ECS…).

### Connect a client

Add `https://<your-server>/mcp` as a custom connector in Claude.ai or ChatGPT; a consent page
asks for your Elsevier key. For other clients see [docs/CONNECT.md](docs/CONNECT.md).

## Tools

The same 12 tools, 3 prompts and 3 resources as the original Python server.


| Tool | Purpose |
|---|---|
| `scopus_search` | Boolean search of documents (paginated, completeness metadata) |
| `scopus_search_authors` | Find author profiles |
| `scopus_search_affiliations` | Find institutions |
| `scopus_get_abstract` | Full record by Scopus ID, DOI, EID or PubMed ID (META fallback) |
| `scopus_get_abstracts` | Batch of 1–25 records with per-item errors |
| `scopus_get_author` | h-index, citations, documents, affiliation |
| `scopus_get_citation_count` | Citation total for one paper |
| `scopus_get_citations_overview` | Citations per year |
| `scopus_get_references` | A paper's bibliography (REF, FULL fallback) |
| `scopus_get_citing_documents` | Papers citing a document (entitlement-dependent) |
| `scopus_analyze_results` | Aggregate up to 5,000 results by year, source, affiliation |
| `scopus_check_access` | Live diagnostics of which endpoints your key can use |

Prompts: `systematic_literature_review`, `author_impact_analysis`, `research_trend_query`.
Resources: `scopus://search-syntax`, `scopus://subject-areas`, `scopus://api-reference`.

Null metrics mean *unknown*, not zero; results report truncation explicitly.

## Documentation

- [On your computer](docs/LOCAL.md) · [Connecting clients](docs/CONNECT.md)
- [Deployment](docs/DEPLOYMENT.md) · [Configuration](docs/CONFIGURATION.md) · [Releasing](docs/RELEASING.md)
- [Architecture](docs/ARCHITECTURE.md) · [Security model](docs/SECURITY.md) · [Decisions](docs/adr/)

## Development

```bash
go install github.com/JOSETRA44/scopus-mcp-server/cmd/scopus-mcp@latest   # from source
make test        # go test -race ./...
make run-http    # local remote-mode server on :8080
make fake load   # load test against a fake Elsevier (never the real API)
```

Requires Go 1.26+. Architecture: `domain` ← `app` (use cases, ports) ← `adapters`
(Elsevier, cache, rate limiting) / `transport` (MCP, HTTP, OAuth); `cmd` wires them.

## Notes

Access to each Scopus endpoint depends on the user's Elsevier entitlements and institutional
agreement. Use of the Scopus API is subject to [Elsevier's API terms](https://dev.elsevier.com/api_service_agreement.html).
This project is not affiliated with Elsevier.

## License

MIT
