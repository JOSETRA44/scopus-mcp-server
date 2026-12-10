package localsetup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ServerName is the key used in every client's MCP configuration.
const ServerName = "scopus"

// Launcher is how a client starts this server.
type Launcher struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

// Client is a local MCP client whose configuration is a JSON file.
type Client struct {
	ID   string
	Name string
	// Path returns the configuration file for this OS.
	Path func(env Env) (string, error)
	// Key is the top-level object holding servers ("mcpServers" or "servers").
	Key string
	// Entry builds the server entry.
	Entry func(l Launcher) map[string]any
}

func stdEntry(l Launcher) map[string]any {
	return map[string]any{"command": l.Command, "args": l.Args}
}

func inConfig(parts ...string) func(Env) (string, error) {
	return func(env Env) (string, error) {
		dir, err := env.UserConfigDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(append([]string{dir}, parts...)...), nil
	}
}

func inHome(parts ...string) func(Env) (string, error) {
	return func(env Env) (string, error) {
		dir, err := env.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(append([]string{dir}, parts...)...), nil
	}
}

// Clients lists the file-configured clients this tool can set up.
// Claude Code is configured through its own CLI (see ClaudeCodeCommand).
var Clients = []Client{
	{ID: "claude-desktop", Name: "Claude Desktop", Key: "mcpServers", Entry: stdEntry,
		Path: inConfig("Claude", "claude_desktop_config.json")},
	{ID: "cursor", Name: "Cursor", Key: "mcpServers", Entry: stdEntry,
		Path: inHome(".cursor", "mcp.json")},
	{ID: "vscode", Name: "VS Code", Key: "servers",
		Entry: func(l Launcher) map[string]any { e := stdEntry(l); e["type"] = "stdio"; return e },
		Path:  inConfig("Code", "User", "mcp.json")},
	{ID: "windsurf", Name: "Windsurf", Key: "mcpServers", Entry: stdEntry,
		Path: inHome(".codeium", "windsurf", "mcp_config.json")},
}

// FindClient returns a client by id.
func FindClient(id string) (Client, bool) {
	for _, c := range Clients {
		if c.ID == id {
			return c, true
		}
	}
	return Client{}, false
}

// ClientIDs lists valid ids, including claude-code.
func ClientIDs() []string {
	ids := []string{"claude-code"}
	for _, c := range Clients {
		ids = append(ids, c.ID)
	}
	sort.Strings(ids)
	return ids
}

// Detected reports whether the client appears to be installed (its
// configuration folder exists).
func (c Client) Detected(env Env) bool {
	p, err := c.Path(env)
	if err != nil {
		return false
	}
	st, err := os.Stat(filepath.Dir(p))
	return err == nil && st.IsDir()
}

// Status reports whether the client's config already contains our entry.
func (c Client) Status(env Env) (path string, configured bool, err error) {
	path, err = c.Path(env)
	if err != nil {
		return "", false, err
	}
	doc, err := readJSON(path)
	if errors.Is(err, fs.ErrNotExist) {
		return path, false, nil
	}
	if err != nil {
		return path, false, err
	}
	servers, _ := doc[c.Key].(map[string]any)
	_, ok := servers[ServerName]
	return path, ok, nil
}

// Change describes what Install/Uninstall did or would do.
type Change struct {
	Path    string
	Before  []byte // nil when the file did not exist
	After   []byte // nil when the file would be left unchanged
	Backup  string // backup file written, if any
	Changed bool
}

// Install adds or updates our entry, keeping every other setting. With
// dryRun nothing is written.
func (c Client) Install(env Env, l Launcher, dryRun bool) (Change, error) {
	return c.edit(env, dryRun, func(servers map[string]any) bool {
		servers[ServerName] = c.Entry(l)
		return true
	})
}

// Uninstall removes only our entry.
func (c Client) Uninstall(env Env, dryRun bool) (Change, error) {
	return c.edit(env, dryRun, func(servers map[string]any) bool {
		if _, ok := servers[ServerName]; !ok {
			return false
		}
		delete(servers, ServerName)
		return true
	})
}

func (c Client) edit(env Env, dryRun bool, mutate func(map[string]any) bool) (Change, error) {
	path, err := c.Path(env)
	if err != nil {
		return Change{}, err
	}
	ch := Change{Path: path}
	doc, err := readJSON(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		doc = map[string]any{}
	case err != nil:
		return ch, fmt.Errorf("%s is not plain JSON (%v); add the entry by hand with `scopus-mcp config print %s`", path, err, c.ID)
	default:
		ch.Before, _ = os.ReadFile(path) // #nosec G304 -- known client config path
	}
	servers, ok := doc[c.Key].(map[string]any)
	if !ok {
		if _, present := doc[c.Key]; present {
			return ch, fmt.Errorf("%s: %q is not an object; fix it by hand", path, c.Key)
		}
		servers = map[string]any{}
	}
	if !mutate(servers) {
		return ch, nil
	}
	doc[c.Key] = servers
	after, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return ch, err
	}
	after = append(after, '\n')
	if bytes.Equal(after, ch.Before) {
		return ch, nil
	}
	ch.After, ch.Changed = after, true
	if dryRun {
		return ch, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return ch, err
	}
	if ch.Before != nil {
		ch.Backup = path + ".bak"
		if err := os.WriteFile(ch.Backup, ch.Before, 0o600); err != nil {
			return ch, fmt.Errorf("cannot write backup %s: %w", ch.Backup, err)
		}
	}
	return ch, writeFileAtomic(path, after, 0o600)
}

func readJSON(path string) (map[string]any, error) {
	b, err := os.ReadFile(path) // #nosec G304 -- known client config path
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return map[string]any{}, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	if doc == nil {
		doc = map[string]any{}
	}
	return doc, nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(name, perm); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// Snippet returns a ready-to-paste configuration for a client.
func Snippet(c Client, l Launcher) string {
	b, _ := json.MarshalIndent(map[string]any{c.Key: map[string]any{ServerName: c.Entry(l)}}, "", "  ")
	return string(b)
}

// ClaudeCodeArgs are the arguments for `claude` to register this server for
// the current user.
func ClaudeCodeArgs(l Launcher) []string {
	return append([]string{"mcp", "add", "--scope", "user", ServerName, "--", l.Command}, l.Args...)
}

// ShellQuote renders a command for display.
func ShellQuote(args []string) string {
	out := make([]string, len(args))
	for i, a := range args {
		if a == "" || strings.ContainsAny(a, " \t\"'\\$`") {
			out[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		} else {
			out[i] = a
		}
	}
	return strings.Join(out, " ")
}

// CurrentLauncher describes how clients should start this binary. Launchers
// such as the npm shim set SCOPUS_MCP_LAUNCHER so clients use a stable
// command instead of a cache path.
func CurrentLauncher(env Env) (Launcher, error) {
	if env.Getenv("SCOPUS_MCP_LAUNCHER") == "npx" {
		return Launcher{Command: "npx", Args: []string{"-y", "scopus-mcp-server", "stdio"}}, nil
	}
	// Symlinks are kept as-is: a stable link (e.g. ~/.local/bin/scopus-mcp)
	// survives upgrades, a resolved versioned path would not.
	exe, err := os.Executable()
	if err != nil {
		return Launcher{}, err
	}
	return Launcher{Command: exe, Args: []string{"stdio"}}, nil
}
