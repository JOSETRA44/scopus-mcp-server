// Package localsetup supports the single-user, on-your-own-computer mode:
// storing the user's Elsevier credentials privately and registering this
// binary with local MCP clients (Claude Desktop, Claude Code, Cursor,
// VS Code, Windsurf).
package localsetup

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/JOSETRA44/scopus-mcp-server/internal/domain"
)

// Env abstracts the process environment for tests.
type Env interface {
	Getenv(string) string
	UserConfigDir() (string, error)
	UserHomeDir() (string, error)
	GOOS() string
}

// OSEnv is the real environment.
type OSEnv struct{}

func (OSEnv) Getenv(k string) string         { return os.Getenv(k) }
func (OSEnv) UserConfigDir() (string, error) { return os.UserConfigDir() }
func (OSEnv) UserHomeDir() (string, error)   { return os.UserHomeDir() }
func (OSEnv) GOOS() string                   { return runtime.GOOS }

const appDir = "scopus-mcp"

// CredentialsPath is where `scopus-mcp setup` stores credentials. On macOS
// and Linux it is the same file the Python `scopus setup` used.
func CredentialsPath(env Env) (string, error) {
	dir, err := env.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("cannot locate the user configuration folder: %w", err)
	}
	return filepath.Join(dir, appDir, "credentials.env"), nil
}

// legacyPaths are credential files written by the Python package
// (platformdirs.user_config_dir("scopus-mcp")) that differ from ours.
func legacyPaths(env Env) []string {
	if env.GOOS() == "windows" {
		if local := env.Getenv("LOCALAPPDATA"); local != "" {
			return []string{filepath.Join(local, appDir, appDir, "credentials.env")}
		}
	}
	return nil
}

// Source says where credentials came from.
type Source string

const (
	SourceEnv    Source = "environment"
	SourceFile   Source = "file"
	SourceLegacy Source = "legacy-file"
	SourceNone   Source = "none"
)

// Loaded is the result of resolving local credentials.
type Loaded struct {
	Credentials domain.Credentials
	Source      Source
	Path        string // file used, when Source is a file
}

// Load resolves credentials: environment variables first, then the saved
// file, then the Python package's file.
func Load(env Env) (Loaded, error) {
	if key := strings.TrimSpace(env.Getenv("SCOPUS_API_KEY")); key != "" {
		return Loaded{Credentials: domain.Credentials{APIKey: key, InstToken: strings.TrimSpace(env.Getenv("SCOPUS_INST_TOKEN"))}, Source: SourceEnv}, nil
	}
	primary, err := CredentialsPath(env)
	if err != nil {
		return Loaded{Source: SourceNone}, err
	}
	candidates := append([]string{primary}, legacyPaths(env)...)
	for i, p := range candidates {
		vals, err := readEnvFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return Loaded{Source: SourceNone}, fmt.Errorf("cannot read %s: %w", p, err)
		}
		if vals["SCOPUS_API_KEY"] == "" {
			continue
		}
		src := SourceFile
		if i > 0 {
			src = SourceLegacy
		}
		return Loaded{Credentials: domain.Credentials{APIKey: vals["SCOPUS_API_KEY"], InstToken: vals["SCOPUS_INST_TOKEN"]}.Normalize(), Source: src, Path: p}, nil
	}
	return Loaded{Source: SourceNone, Path: primary}, nil
}

// Save writes credentials privately (0600) and atomically.
func Save(env Env, creds domain.Credentials) (string, error) {
	creds = creds.Normalize()
	if err := creds.Validate(); err != nil {
		return "", err
	}
	path, err := CredentialsPath(env)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("# Created by scopus-mcp setup. Private local credentials; do not share.\n")
	fmt.Fprintf(&b, "SCOPUS_API_KEY=%s\n", quote(creds.APIKey))
	if creds.InstToken != "" {
		fmt.Fprintf(&b, "SCOPUS_INST_TOKEN=%s\n", quote(creds.InstToken))
	}
	return path, writePrivate(path, []byte(b.String()))
}

// Remove deletes the saved credentials file (not the legacy Python one).
func Remove(env Env) (string, error) {
	path, err := CredentialsPath(env)
	if err != nil {
		return "", err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return path, err
	}
	return path, nil
}

// writePrivate writes data with owner-only permissions via temp + rename.
func writePrivate(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".credentials-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if err := tmp.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// quote writes a value in the single-quoted form the Python package reads.
func quote(v string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(v) + "'"
}

// readEnvFile parses KEY=value lines; values may be single- or double-quoted
// with backslash escapes (the format written by both implementations).
func readEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path) // #nosec G304 -- fixed per-user configuration path
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		out[strings.TrimSpace(k)] = unquote(strings.TrimSpace(v))
	}
	return out, sc.Err()
}

func unquote(v string) string {
	if len(v) < 2 || (v[0] != '\'' && v[0] != '"') || v[len(v)-1] != v[0] {
		return v
	}
	inner := v[1 : len(v)-1]
	var b strings.Builder
	for i := 0; i < len(inner); i++ {
		if inner[i] == '\\' && i+1 < len(inner) {
			i++
		}
		b.WriteByte(inner[i])
	}
	return b.String()
}

// Mask shows only the last 4 characters of a secret.
func Mask(v string) string {
	if len(v) <= 4 {
		return strings.Repeat("•", len(v))
	}
	return strings.Repeat("•", 8) + v[len(v)-4:]
}
