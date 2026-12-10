# Using Scopus MCP on your own computer

This guide is for researchers who want Scopus inside Claude Desktop, Claude Code, Cursor or
VS Code, running on their own computer with their own Elsevier API key. No server is needed.

> **En español, en corto:** consigue tu API key en dev.elsevier.com. Luego elige: (a) en Claude
> Desktop descarga `scopus-mcp.mcpb` y haz doble clic; o (b) instala con una línea y ejecuta
> `scopus-mcp setup`, que guarda tu llave y configura tus programas. Si algo falla, ejecuta
> `scopus-mcp doctor`.

## 1. Get your Elsevier API key

1. Sign in at <https://dev.elsevier.com/> with your institutional email.
2. Open **My API Key → Create API Key**, give it any name, and accept the terms.
3. Copy the key. If your library gave you an **institutional token** (insttoken), keep it at
   hand too. Most people do not need one.

Scopus access depends on your institution's agreement with Elsevier. Some features (abstract
text, citation timelines, references) may only work on the campus network or with an
institutional token. `scopus-mcp doctor` shows what your key can do.

## 2. Install

### Option A: Claude Desktop extension (easiest, no terminal)

1. Download **`scopus-mcp.mcpb`** from the
   [latest release](https://github.com/JOSETRA44/scopus-mcp-server/releases/latest).
2. Double-click it, or drag it into Claude Desktop (**Settings → Extensions**).
3. Paste your API key (and your institutional token, if you have one) when asked.

Claude Desktop keeps the key in your system keychain. This works on macOS and Windows.

### Option B: one-line installer (macOS / Linux / Windows)

macOS or Linux:

```bash
curl -fsSL https://raw.githubusercontent.com/JOSETRA44/scopus-mcp-server/main/install.sh | sh
```

Windows (PowerShell):

```powershell
irm https://raw.githubusercontent.com/JOSETRA44/scopus-mcp-server/main/install.ps1 | iex
```

The installer downloads the right file for your computer, **verifies its SHA-256 checksum**,
and installs `scopus-mcp` in `~/.local/bin` (or `%LOCALAPPDATA%\Programs\scopus-mcp` on Windows).
Then run:

```bash
scopus-mcp setup
```

### Option C: with Node.js

If you already have Node.js 18+:

```bash
npx -y scopus-mcp-server setup
```

Clients are then configured to start `npx -y scopus-mcp-server stdio`, so they always get the
latest version.

### Option D: Docker

```json
{ "mcpServers": { "scopus": {
  "command": "docker",
  "args": ["run", "-i", "--rm", "-e", "SCOPUS_API_KEY", "ghcr.io/josetra44/scopus-mcp-server", "stdio"],
  "env": { "SCOPUS_API_KEY": "your-key" } } } }
```

## 3. What `scopus-mcp setup` does

1. Asks for your API key and optional institutional token. What you type is hidden.
2. Checks the key with one search request to Elsevier.
3. Saves it in a private file only your user can read:
   - macOS: `~/Library/Application Support/scopus-mcp/credentials.env`
   - Linux: `~/.config/scopus-mcp/credentials.env`
   - Windows: `%APPDATA%\scopus-mcp\credentials.env`

   If you used the Python `scopus setup` before, your saved key is picked up automatically.
4. Offers to add Scopus to each MCP client it finds. It changes only the `scopus` entry,
   keeps a `.bak` copy of the previous file, and **never writes your key into client
   configuration files**.

Then restart the client and ask, for example: *"Search Scopus for 2024 reviews on soil
carbon sequestration"*.

For scripts: `printf '%s\n' "$KEY" | scopus-mcp setup --api-key-stdin --install all`.

## Everyday commands

| Command | What it does |
|---|---|
| `scopus-mcp doctor` | Shows where the key comes from, which clients are configured, and which Scopus endpoints your key can use (7 live requests; `--offline` skips them) |
| `scopus-mcp install <client>` | Adds Scopus to `claude-desktop`, `claude-code`, `cursor`, `vscode`, `windsurf` or `all` (`--dry-run` previews the change) |
| `scopus-mcp uninstall <client>` | Removes only the Scopus entry |
| `scopus-mcp config print <client>` | Prints the JSON to paste by hand for any other client |
| `scopus-mcp setup` | Changes the key (press Enter to keep the current one) |
| `scopus-mcp logout` | Deletes the saved key |

The language follows your system (`LANG=es…` gives Spanish), or pass `--lang es`.

## Where does my key go?

Only to `api.elsevier.com`, together with each request, exactly as if you used Elsevier's API
yourself. Nothing is sent anywhere else. If `SCOPUS_API_KEY` is set in your environment, it
takes precedence over the saved file.

## Troubleshooting

| Symptom | Fix |
|---|---|
| Client says the server failed to start | Run `scopus-mcp doctor`. If it shows "credentials: none", run `scopus-mcp setup`. |
| `scopus-mcp: command not found` | Open a new terminal, or add the folder the installer printed to your PATH. |
| "Elsevier rejected this key (401)" | The key was mistyped or revoked; create a new one at dev.elsevier.com. |
| Search works but abstracts/citations are "forbidden" | Your institution's agreement does not cover that endpoint from this network. Try on campus/VPN or ask your library for an institutional token. |
| VS Code config "is not plain JSON" | Your `mcp.json` has comments. Paste the output of `scopus-mcp config print vscode` by hand. |
| Want to remove everything | `scopus-mcp uninstall all`, `scopus-mcp logout`, then delete the binary. |
