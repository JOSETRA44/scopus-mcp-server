package main

// Local (single-user) commands: setup, install, uninstall, config, doctor,
// logout. They make the stdio mode usable without editing JSON or exporting
// environment variables by hand.

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/JOSETRA44/scopus-mcp-server/internal/app"
	"github.com/JOSETRA44/scopus-mcp-server/internal/domain"
	"github.com/JOSETRA44/scopus-mcp-server/internal/localsetup"
	"github.com/JOSETRA44/scopus-mcp-server/internal/platform"
	"github.com/JOSETRA44/scopus-mcp-server/internal/tenant"
	"golang.org/x/term"
)

// ui holds the streams and language for interactive commands.
type ui struct {
	in      *bufio.Reader
	inFile  *os.File
	out     io.Writer
	spanish bool
}

func newUI(lang string) *ui {
	if lang == "" {
		l := strings.ToLower(os.Getenv("LC_ALL") + os.Getenv("LC_MESSAGES") + os.Getenv("LANG"))
		if strings.HasPrefix(l, "es") || strings.Contains(l, ":es") {
			lang = "es"
		}
	}
	return &ui{in: bufio.NewReader(os.Stdin), inFile: os.Stdin, out: os.Stderr, spanish: lang == "es"}
}

func (u *ui) t(en, es string) string {
	if u.spanish {
		return es
	}
	return en
}

func (u *ui) say(en, es string, args ...any) { _, _ = fmt.Fprintf(u.out, u.t(en, es)+"\n", args...) }

func (u *ui) interactive() bool { return term.IsTerminal(int(u.inFile.Fd())) }

func (u *ui) line(prompt string) (string, error) {
	_, _ = fmt.Fprint(u.out, prompt)
	s, err := u.in.ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || s == "") {
		return "", err
	}
	return strings.TrimSpace(s), nil
}

func (u *ui) secret(prompt string) (string, error) {
	if !u.interactive() {
		return u.line(prompt)
	}
	_, _ = fmt.Fprint(u.out, prompt)
	b, err := term.ReadPassword(int(u.inFile.Fd()))
	_, _ = fmt.Fprintln(u.out)
	return strings.TrimSpace(string(b)), err
}

func (u *ui) yes(prompt string, def bool) bool {
	hint := " [y/N] "
	if def {
		hint = " [Y/n] "
	}
	if u.spanish {
		hint = strings.NewReplacer("y", "s", "Y", "S").Replace(hint)
	}
	a, err := u.line(prompt + hint)
	if err != nil || a == "" {
		return def
	}
	a = strings.ToLower(a)
	return strings.HasPrefix(a, "y") || strings.HasPrefix(a, "s")
}

// verifyKey runs one live search with creds. It returns a user-facing
// verdict and whether the key must be rejected (definite 401).
func verifyKey(ctx context.Context, cfg platform.Config, creds domain.Credentials) (ok bool, reject bool, msg string) {
	d, err := build(cfg, platform.NewLogger(io.Discard, "error", "text"), nil)
	if err != nil {
		return false, false, err.Error()
	}
	ids := tenant.NewIdentifier([]byte("local-verify"))
	ctx = app.BypassCache(tenant.With(ctx, ids.New(creds)))
	_, err = d.svc.SearchPapers(ctx, "TITLE(test)", 1, 0, "STANDARD")
	switch {
	case err == nil:
		return true, false, ""
	case domain.KindOf(err) == domain.KindAuth && domain.StatusOf(err) == 401:
		return false, true, err.Error()
	default:
		return false, false, err.Error()
	}
}

// claude runs the Claude Code CLI with a bounded time.
func claude(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "claude", args...).CombinedOutput() // #nosec G204 -- fixed program; arguments built by this binary
}

func runSetup(args []string) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fromStdin := fs.Bool("api-key-stdin", false, "read the API key (and optional institutional token on a second line) from stdin")
	noVerify := fs.Bool("no-verify", false, "save without checking the key with Elsevier")
	installFlag := fs.String("install", "", "configure clients after saving: all, none, or a comma-separated list ("+strings.Join(localsetup.ClientIDs(), ", ")+")")
	lang := fs.String("lang", "", "en or es (default: from LANG)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	u := newUI(*lang)
	env := localsetup.OSEnv{}
	cfg, err := platform.Load(nil)
	if err != nil {
		return err
	}
	existing, _ := localsetup.Load(env)
	path, err := localsetup.CredentialsPath(env)
	if err != nil {
		return err
	}

	var creds domain.Credentials
	if *fromStdin {
		key, _ := u.line("")
		tok, _ := u.line("")
		creds = domain.Credentials{APIKey: key, InstToken: tok}
	} else {
		u.say("Scopus MCP — local setup", "Scopus MCP — configuración local")
		u.say("Your key is stored only on this computer, in %s (owner-only permissions).",
			"Tu llave se guarda solo en esta computadora, en %s (solo tu usuario puede leerla).", path)
		u.say("Get an Elsevier API key at https://dev.elsevier.com/ if you do not have one.",
			"Si no tienes una API key de Elsevier, créala en https://dev.elsevier.com/.")
		prompt := u.t("Elsevier API key (hidden): ", "API key de Elsevier (oculta): ")
		if existing.Source == localsetup.SourceFile || existing.Source == localsetup.SourceLegacy {
			prompt = u.t("Elsevier API key (hidden, Enter keeps "+localsetup.Mask(existing.Credentials.APIKey)+"): ",
				"API key de Elsevier (oculta, Enter conserva "+localsetup.Mask(existing.Credentials.APIKey)+"): ")
		}
		key, err := u.secret(prompt)
		if err != nil {
			return err
		}
		if key == "" {
			key = existing.Credentials.APIKey
		}
		tok, err := u.secret(u.t("Institutional token (optional, hidden; Enter to skip, '-' to clear): ",
			"Token institucional (opcional, oculto; Enter para omitir, '-' para borrar): "))
		if err != nil {
			return err
		}
		switch tok {
		case "":
			tok = existing.Credentials.InstToken
		case "-":
			tok = ""
		}
		creds = domain.Credentials{APIKey: key, InstToken: tok}
	}
	creds = creds.Normalize()
	if err := creds.Validate(); err != nil {
		return err
	}

	if !*noVerify {
		u.say("Checking the key with Elsevier (1 request)…", "Verificando la llave con Elsevier (1 petición)…")
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		ok, reject, msg := verifyKey(ctx, cfg, creds)
		cancel()
		switch {
		case ok:
			u.say("✓ Key accepted.", "✓ Llave aceptada.")
		case reject:
			return fmt.Errorf("%s (%s)", u.t("Elsevier rejected this key; nothing was saved", "Elsevier rechazó esta llave; no se guardó nada"), msg)
		default:
			u.say("! Could not fully verify the key: %s", "! No se pudo verificar del todo la llave: %s", msg)
			u.say("  It will be saved anyway; run `scopus-mcp doctor` later.", "  Se guardará igual; ejecuta `scopus-mcp doctor` después.")
		}
	}
	saved, err := localsetup.Save(env, creds)
	if err != nil {
		return err
	}
	u.say("✓ Saved to %s", "✓ Guardada en %s", saved)
	if os.Getenv("SCOPUS_API_KEY") != "" {
		u.say("! SCOPUS_API_KEY is set in your environment and takes precedence over the saved key.",
			"! SCOPUS_API_KEY está definida en tu entorno y tiene prioridad sobre la llave guardada.")
	}

	targets, err := chooseClients(u, env, *installFlag, !*fromStdin && u.interactive())
	if err != nil {
		return err
	}
	if len(targets) > 0 {
		if err := installClients(u, env, targets, false); err != nil {
			return err
		}
	}
	u.say("\nDone. Restart your MCP client and ask it to search Scopus.", "\nListo. Reinicia tu cliente MCP y pídele que busque en Scopus.")
	return nil
}

// chooseClients resolves --install, or asks per detected client.
func chooseClients(u *ui, env localsetup.Env, flagValue string, ask bool) ([]string, error) {
	switch flagValue {
	case "none":
		return nil, nil
	case "all":
		return detectedClients(env), nil
	case "":
		if !ask {
			return nil, nil
		}
		var picked []string
		for _, id := range detectedClients(env) {
			if u.yes(u.t("Configure "+displayName(id)+"?", "¿Configurar "+displayName(id)+"?"), true) {
				picked = append(picked, id)
			}
		}
		if len(picked) == 0 {
			u.say("No clients configured. Later: `scopus-mcp install <client>` or `scopus-mcp config print`.",
				"No se configuró ningún cliente. Después: `scopus-mcp install <cliente>` o `scopus-mcp config print`.")
		}
		return picked, nil
	default:
		return splitClients(flagValue)
	}
}

func splitClients(v string) ([]string, error) {
	var out []string
	for _, id := range strings.Split(v, ",") {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if id == "all" {
			return []string{"all"}, nil
		}
		if _, ok := localsetup.FindClient(id); !ok && id != "claude-code" {
			return nil, fmt.Errorf("unknown client %q; use %s", id, strings.Join(localsetup.ClientIDs(), ", "))
		}
		out = append(out, id)
	}
	return out, nil
}

func detectedClients(env localsetup.Env) []string {
	var ids []string
	for _, c := range localsetup.Clients {
		if c.Detected(env) {
			ids = append(ids, c.ID)
		}
	}
	if _, err := exec.LookPath("claude"); err == nil {
		ids = append(ids, "claude-code")
	}
	sort.Strings(ids)
	return ids
}

func displayName(id string) string {
	if id == "claude-code" {
		return "Claude Code"
	}
	if c, ok := localsetup.FindClient(id); ok {
		return c.Name
	}
	return id
}

func installClients(u *ui, env localsetup.Env, ids []string, dryRun bool) error {
	l, err := localsetup.CurrentLauncher(env)
	if err != nil {
		return err
	}
	if len(ids) == 1 && ids[0] == "all" {
		ids = detectedClients(env)
		if len(ids) == 0 {
			u.say("No supported MCP clients detected. Use `scopus-mcp config print`.", "No se detectó ningún cliente MCP compatible. Usa `scopus-mcp config print`.")
			return nil
		}
	}
	var failed []string
	for _, id := range ids {
		if id == "claude-code" {
			args := localsetup.ClaudeCodeArgs(l)
			if _, err := exec.LookPath("claude"); err != nil || dryRun {
				u.say("Claude Code: run  claude %s", "Claude Code: ejecuta  claude %s", localsetup.ShellQuote(args))
				continue
			}
			// Replace a previous registration so upgrades keep working.
			_, _ = claude("mcp", "remove", "--scope", "user", localsetup.ServerName)
			if out, err := claude(args...); err != nil {
				u.say("✗ Claude Code: %s", "✗ Claude Code: %s", strings.TrimSpace(string(out)))
				failed = append(failed, id)
				continue
			}
			u.say("✓ Claude Code configured (user scope).", "✓ Claude Code configurado (ámbito de usuario).")
			continue
		}
		c, _ := localsetup.FindClient(id)
		ch, err := c.Install(env, l, dryRun)
		switch {
		case err != nil:
			u.say("✗ %s: %v", "✗ %s: %v", c.Name, err)
			failed = append(failed, id)
		case dryRun && ch.Changed:
			u.say("~ %s would change %s:\n%s", "~ %s cambiaría %s:\n%s", c.Name, ch.Path, ch.After)
		case !ch.Changed:
			u.say("✓ %s already configured (%s).", "✓ %s ya estaba configurado (%s).", c.Name, ch.Path)
		default:
			msg := u.t("✓ %s configured: %s", "✓ %s configurado: %s")
			if ch.Backup != "" {
				msg += u.t(" (backup: %s)", " (copia: %s)")
				_, _ = fmt.Fprintf(u.out, msg+"\n", c.Name, ch.Path, ch.Backup)
			} else {
				_, _ = fmt.Fprintf(u.out, msg+"\n", c.Name, ch.Path)
			}
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("could not configure: %s", strings.Join(failed, ", "))
	}
	return nil
}

func runInstall(args []string, uninstall bool) error {
	name := "install"
	if uninstall {
		name = "uninstall"
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	dry := fs.Bool("dry-run", false, "show the change without writing")
	lang := fs.String("lang", "", "en or es")
	if err := fs.Parse(args); err != nil {
		return err
	}
	u := newUI(*lang)
	env := localsetup.OSEnv{}
	if fs.NArg() == 0 {
		return fmt.Errorf("usage: scopus-mcp %s [--dry-run] <all|%s>", name, strings.Join(localsetup.ClientIDs(), "|"))
	}
	ids, err := splitClients(strings.Join(fs.Args(), ","))
	if err != nil {
		return err
	}
	if !uninstall {
		if l, _ := localsetup.Load(env); l.Source == localsetup.SourceNone {
			u.say("! No saved key yet: run `scopus-mcp setup` so clients can start the server.",
				"! Aún no hay llave guardada: ejecuta `scopus-mcp setup` para que los clientes puedan iniciar el servidor.")
		}
		return installClients(u, env, ids, *dry)
	}
	if len(ids) == 1 && ids[0] == "all" {
		ids = localsetup.ClientIDs()
	}
	for _, id := range ids {
		if id == "claude-code" {
			if _, err := exec.LookPath("claude"); err == nil && !*dry {
				_, _ = claude("mcp", "remove", "--scope", "user", localsetup.ServerName)
				u.say("✓ Claude Code entry removed.", "✓ Entrada de Claude Code eliminada.")
			}
			continue
		}
		c, _ := localsetup.FindClient(id)
		ch, err := c.Uninstall(env, *dry)
		if err != nil {
			u.say("✗ %s: %v", "✗ %s: %v", c.Name, err)
			continue
		}
		if ch.Changed {
			u.say("✓ %s: entry removed (%s).", "✓ %s: entrada eliminada (%s).", c.Name, ch.Path)
		}
	}
	return nil
}

func runConfig(args []string) error {
	if len(args) == 0 || args[0] != "print" {
		return errors.New("usage: scopus-mcp config print [" + strings.Join(localsetup.ClientIDs(), "|") + "]")
	}
	env := localsetup.OSEnv{}
	l, err := localsetup.CurrentLauncher(env)
	if err != nil {
		return err
	}
	id := "claude-desktop"
	if len(args) > 1 {
		id = args[1]
	}
	if id == "claude-code" {
		fmt.Println("claude " + localsetup.ShellQuote(localsetup.ClaudeCodeArgs(l)))
		return nil
	}
	c, ok := localsetup.FindClient(id)
	if !ok {
		return fmt.Errorf("unknown client %q", id)
	}
	fmt.Println(localsetup.Snippet(c, l))
	return nil
}

func runLogout(args []string) error {
	u := newUI("")
	path, err := localsetup.Remove(localsetup.OSEnv{})
	if err != nil {
		return err
	}
	u.say("✓ Removed saved credentials (%s). Client entries were left in place.",
		"✓ Credenciales guardadas eliminadas (%s). Las entradas de los clientes se mantienen.", path)
	return nil
}

func runDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	offline := fs.Bool("offline", false, "skip the live Elsevier checks (they use 7 requests of your quota)")
	lang := fs.String("lang", "", "en or es")
	if err := fs.Parse(args); err != nil {
		return err
	}
	u := newUI(*lang)
	u.out = os.Stdout
	env := localsetup.OSEnv{}
	cfg, err := platform.Load(nil)
	if err != nil {
		return err
	}
	u.say("scopus-mcp %s", "scopus-mcp %s", version)
	if exe, err := os.Executable(); err == nil {
		u.say("binary:      %s", "binario:     %s", exe)
	}

	loaded, err := localsetup.Load(env)
	problems := 0
	switch {
	case err != nil:
		u.say("credentials: ✗ %v", "credenciales: ✗ %v", err)
		problems++
	case loaded.Source == localsetup.SourceNone:
		u.say("credentials: ✗ none — run `scopus-mcp setup`", "credenciales: ✗ ninguna — ejecuta `scopus-mcp setup`")
		problems++
	default:
		where := "environment (SCOPUS_API_KEY)"
		if loaded.Path != "" {
			where = loaded.Path
		}
		inst := u.t("no institutional token", "sin token institucional")
		if loaded.Credentials.InstToken != "" {
			inst = u.t("institutional token set", "con token institucional")
		}
		u.say("credentials: ✓ %s from %s (%s)", "credenciales: ✓ %s desde %s (%s)", localsetup.Mask(loaded.Credentials.APIKey), where, inst)
	}

	u.say("clients:", "clientes:")
	for _, c := range localsetup.Clients {
		path, ok, err := c.Status(env)
		switch {
		case err != nil:
			u.say("  ✗ %-15s %s (%v)", "  ✗ %-15s %s (%v)", c.Name, path, err)
		case ok:
			u.say("  ✓ %-15s %s", "  ✓ %-15s %s", c.Name, path)
		case c.Detected(env):
			u.say("  · %-15s installed, not configured → scopus-mcp install %s", "  · %-15s instalado, sin configurar → scopus-mcp install %s", c.Name, c.ID)
		}
	}
	if _, err := exec.LookPath("claude"); err == nil {
		out, _ := claude("mcp", "get", localsetup.ServerName)
		if strings.Contains(string(out), "scopus-mcp") || strings.Contains(string(out), "scopus-mcp-server") {
			u.say("  ✓ %-15s user scope", "  ✓ %-15s ámbito de usuario", "Claude Code")
		} else {
			u.say("  · %-15s not configured → scopus-mcp install claude-code", "  · %-15s sin configurar → scopus-mcp install claude-code", "Claude Code")
		}
	}

	if loaded.Source != localsetup.SourceNone && err == nil && !*offline {
		u.say("Elsevier access (live, 7 requests):", "Acceso a Elsevier (en vivo, 7 peticiones):")
		d, berr := build(cfg, platform.NewLogger(io.Discard, "error", "text"), nil)
		if berr != nil {
			return berr
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		ctx = tenant.With(ctx, tenant.NewIdentifier([]byte("local-doctor")).New(loaded.Credentials))
		rep := d.svc.CheckAccess(ctx)
		names := make([]string, 0, len(rep.Capabilities))
		for n := range rep.Capabilities {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			mark := "✓"
			if rep.Capabilities[n] != "ok" {
				mark = "✗"
			}
			u.say("  %s %-20s %s", "  %s %-20s %s", mark, n, rep.Capabilities[n])
		}
		if rep.Capabilities["search"] != "ok" {
			problems++
		}
		u.say("  Some endpoints depend on your institution's Elsevier agreement; ✗ there is not always fixable.",
			"  Algunos endpoints dependen del convenio de tu institución con Elsevier; un ✗ ahí no siempre se puede corregir.")
	}
	if problems > 0 {
		return fmt.Errorf("%d problem(s) found", problems)
	}
	return nil
}
