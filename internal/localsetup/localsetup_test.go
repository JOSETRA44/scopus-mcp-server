package localsetup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/JOSETRA44/scopus-mcp-server/internal/domain"
)

type fakeEnv struct {
	vars   map[string]string
	config string
	home   string
	goos   string
}

func (f fakeEnv) Getenv(k string) string         { return f.vars[k] }
func (f fakeEnv) UserConfigDir() (string, error) { return f.config, nil }
func (f fakeEnv) UserHomeDir() (string, error)   { return f.home, nil }
func (f fakeEnv) GOOS() string                   { return f.goos }

func newEnv(t *testing.T) fakeEnv {
	t.Helper()
	root := t.TempDir()
	return fakeEnv{vars: map[string]string{}, config: filepath.Join(root, "config"), home: filepath.Join(root, "home"), goos: "linux"}
}

func TestSaveLoadPrivateAndPrecedence(t *testing.T) {
	env := newEnv(t)
	if l, err := Load(env); err != nil || l.Source != SourceNone {
		t.Fatalf("empty: %+v %v", l, err)
	}
	path, err := Save(env, domain.Credentials{APIKey: " key-with-'quote\\ ", InstToken: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		st, _ := os.Stat(path)
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("credentials must be 0600, got %v", st.Mode().Perm())
		}
	}
	l, err := Load(env)
	if err != nil || l.Source != SourceFile || l.Credentials.APIKey != `key-with-'quote\` || l.Credentials.InstToken != "tok" {
		t.Fatalf("round trip: %+v %v", l, err)
	}
	env.vars["SCOPUS_API_KEY"] = "from-env"
	if l, _ := Load(env); l.Source != SourceEnv || l.Credentials.APIKey != "from-env" || l.Credentials.InstToken != "" {
		t.Fatalf("environment must win and not mix with the file: %+v", l)
	}
	if _, err := Save(env, domain.Credentials{APIKey: "bad\nkey"}); err == nil {
		t.Fatal("multi-line keys must be rejected")
	}
}

func TestReadsPythonFormatAndLegacyWindowsPath(t *testing.T) {
	env := newEnv(t)
	env.goos = "windows"
	local := filepath.Join(env.home, "AppData", "Local")
	env.vars["LOCALAPPDATA"] = local
	legacy := filepath.Join(local, "scopus-mcp", "scopus-mcp", "credentials.env")
	if err := os.MkdirAll(filepath.Dir(legacy), 0o700); err != nil {
		t.Fatal(err)
	}
	py := "# Created by scopus setup. Private local credentials; do not share.\nSCOPUS_API_KEY='abc\\'d'\nSCOPUS_INST_TOKEN='t1'\n"
	if err := os.WriteFile(legacy, []byte(py), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := Load(env)
	if err != nil || l.Source != SourceLegacy || l.Credentials.APIKey != "abc'd" || l.Credentials.InstToken != "t1" {
		t.Fatalf("legacy: %+v %v", l, err)
	}
}

func TestInstallMergesKeepsOthersBacksUpAndUninstalls(t *testing.T) {
	env := newEnv(t)
	c, _ := FindClient("claude-desktop")
	path, _ := c.Path(env)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	original := `{"mcpServers":{"other":{"command":"x"}},"theme":"dark"}`
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	l := Launcher{Command: "/opt/bin/scopus-mcp", Args: []string{"stdio"}}

	ch, err := c.Install(env, l, true)
	if err != nil || !ch.Changed {
		t.Fatalf("dry run: %+v %v", ch, err)
	}
	if b, _ := os.ReadFile(path); string(b) != original {
		t.Fatal("dry run must not write")
	}

	ch, err = c.Install(env, l, false)
	if err != nil || ch.Backup == "" {
		t.Fatalf("install: %+v %v", ch, err)
	}
	if b, _ := os.ReadFile(ch.Backup); string(b) != original {
		t.Fatal("backup must hold the original file")
	}
	var doc map[string]any
	b, _ := os.ReadFile(path)
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	servers := doc["mcpServers"].(map[string]any)
	if _, ok := servers["other"]; !ok || doc["theme"] != "dark" {
		t.Fatalf("other settings lost: %s", b)
	}
	if servers["scopus"].(map[string]any)["command"] != "/opt/bin/scopus-mcp" {
		t.Fatalf("entry missing: %s", b)
	}
	if strings.Contains(string(b), "SCOPUS_API_KEY") {
		t.Fatal("the key must never be written into client configuration")
	}
	if _, ok, _ := c.Status(env); !ok {
		t.Fatal("status must report configured")
	}
	if ch, _ := c.Install(env, l, false); ch.Changed {
		t.Fatal("re-install must be a no-op")
	}

	if _, err := c.Uninstall(env, false); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(path)
	if strings.Contains(string(b), `"scopus"`) || !strings.Contains(string(b), `"other"`) {
		t.Fatalf("uninstall must remove only our entry: %s", b)
	}
}

func TestInstallCreatesFileAndVSCodeShape(t *testing.T) {
	env := newEnv(t)
	c, _ := FindClient("vscode")
	if _, err := c.Install(env, Launcher{Command: "scopus-mcp", Args: []string{"stdio"}}, false); err != nil {
		t.Fatal(err)
	}
	path, _ := c.Path(env)
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), `"servers"`) || !strings.Contains(string(b), `"type": "stdio"`) {
		t.Fatalf("vscode entry: %s", b)
	}
}

func TestRefusesToRewriteJSONC(t *testing.T) {
	env := newEnv(t)
	c, _ := FindClient("vscode")
	path, _ := c.Path(env)
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	jsonc := "{\n // my comment\n \"servers\": {}\n}"
	_ = os.WriteFile(path, []byte(jsonc), 0o600)
	if _, err := c.Install(env, Launcher{Command: "x"}, false); err == nil || !strings.Contains(err.Error(), "config print") {
		t.Fatalf("JSONC must not be clobbered: %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != jsonc {
		t.Fatal("file must be untouched")
	}
}

func TestNpxLauncherAndSnippets(t *testing.T) {
	env := newEnv(t)
	env.vars["SCOPUS_MCP_LAUNCHER"] = "npx"
	l, _ := CurrentLauncher(env)
	if l.Command != "npx" || strings.Join(l.Args, " ") != "-y scopus-mcp-server stdio" {
		t.Fatalf("npx launcher: %+v", l)
	}
	c, _ := FindClient("cursor")
	if !strings.Contains(Snippet(c, l), `"mcpServers"`) {
		t.Fatal("snippet")
	}
	if got := ShellQuote(ClaudeCodeArgs(Launcher{Command: "/a b/scopus-mcp", Args: []string{"stdio"}})); got != "mcp add --scope user scopus -- '/a b/scopus-mcp' stdio" {
		t.Fatalf("claude code args: %s", got)
	}
	if Mask("abcdef123456") != "••••••••3456" {
		t.Fatal("mask")
	}
}
