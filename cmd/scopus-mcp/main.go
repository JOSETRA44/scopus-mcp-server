// Command scopus-mcp is the Scopus MCP server. Run `scopus-mcp help`.
package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/JOSETRA44/scopus-mcp-server/internal/adapters/elsevier"
	"github.com/JOSETRA44/scopus-mcp-server/internal/app"
	"github.com/JOSETRA44/scopus-mcp-server/internal/auth"
	"github.com/JOSETRA44/scopus-mcp-server/internal/cache"
	"github.com/JOSETRA44/scopus-mcp-server/internal/domain"
	"github.com/JOSETRA44/scopus-mcp-server/internal/localsetup"
	"github.com/JOSETRA44/scopus-mcp-server/internal/platform"
	"github.com/JOSETRA44/scopus-mcp-server/internal/ratelimit"
	"github.com/JOSETRA44/scopus-mcp-server/internal/tenant"
	"github.com/JOSETRA44/scopus-mcp-server/internal/transport/httpserver"
	"github.com/JOSETRA44/scopus-mcp-server/internal/transport/mcpserver"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/redis/go-redis/v9"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `scopus-mcp — Scopus MCP server

On your computer (single user, your own Elsevier key):
  scopus-mcp setup              save your API key privately and configure MCP clients
  scopus-mcp install <client>   add this server to a client: all, claude-desktop,
                                claude-code, cursor, vscode, windsurf  [--dry-run]
  scopus-mcp uninstall <client> remove it from a client
  scopus-mcp config print [client]  print the configuration snippet to paste by hand
  scopus-mcp doctor [--offline] check key, clients and Elsevier access
  scopus-mcp logout             delete the saved key
  scopus-mcp [stdio]            run the server over stdio (what clients launch)

As a remote service (many users, each with their own key):
  scopus-mcp serve              HTTP server with OAuth; see docs/DEPLOYMENT.md
  scopus-mcp keygen             print a new random SCOPUS_MCP_SECRET
  scopus-mcp healthcheck        probe a local server (container HEALTHCHECK)

  scopus-mcp version
`

func main() {
	cmd := "stdio"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	var args []string
	if len(os.Args) > 2 {
		args = os.Args[2:]
	}
	var err error
	switch cmd {
	case "stdio":
		err = runStdio()
	case "serve":
		err = runHTTP()
	case "setup":
		err = runSetup(args)
	case "install":
		err = runInstall(args, false)
	case "uninstall":
		err = runInstall(args, true)
	case "config":
		err = runConfig(args)
	case "doctor":
		err = runDoctor(args)
	case "logout":
		err = runLogout(args)
	case "keygen":
		b := make([]byte, 32)
		_, _ = rand.Read(b)
		fmt.Println(base64.StdEncoding.EncodeToString(b))
	case "healthcheck":
		err = healthcheck()
	case "version", "--version", "-v":
		fmt.Println(version)
	case "help", "--help", "-h":
		fmt.Print(usage)
	default:
		err = fmt.Errorf("unknown command %q; run `scopus-mcp help`", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "scopus-mcp:", err)
		os.Exit(1)
	}
}

type deps struct {
	svc     *app.Service
	gateway *elsevier.Client
	gate    *ratelimit.Gate
	redis   redis.UniversalClient
}

func build(cfg platform.Config, log *slog.Logger, obs elsevier.Observer) (deps, error) {
	var d deps
	gate := ratelimit.NewGate(cfg.MaxInFlight, cfg.MaxInFlightPerKey, cfg.QueueWait)
	var (
		c      cache.Cache = cache.NewMemory(cfg.CacheMaxBytes)
		bucket ratelimit.Bucket
		quota  ratelimit.QuotaStore = ratelimit.NewMemoryQuota(7 * 24 * time.Hour)
	)
	local := ratelimit.NewMemoryBucket(10 * time.Minute)
	bucket = local
	if cfg.RedisURL != "" {
		opt, err := redis.ParseURL(cfg.RedisURL)
		if err != nil {
			return d, errors.New("REDIS_URL is not a valid redis:// or rediss:// URL")
		}
		rc := redis.NewClient(opt)
		d.redis = rc
		c = cache.Tiered{L1: c, L2: cache.Redis{Client: rc, Prefix: "smcp:c:", Log: log}, L1TTL: time.Minute}
		bucket = ratelimit.RedisBucket{Client: rc, Prefix: "smcp:r:", Fallback: local, Log: log}
		quota = ratelimit.RedisQuota{Client: rc, Prefix: "smcp:q:", TTL: 7 * 24 * time.Hour}
	}
	if cfg.CacheTTL == 0 {
		c = cache.Null{}
	}
	gw := elsevier.New(elsevier.Config{
		BaseURL:     cfg.UpstreamURL,
		MaxRetries:  cfg.MaxRetries,
		MaxWait:     cfg.MaxWait,
		CacheTTL:    cfg.CacheTTL,
		DefaultRate: ratelimit.Rate{PerSecond: cfg.RatePerSecond, Burst: cfg.RateBurst},
	}, elsevier.Deps{Cache: c, Gate: gate, Bucket: bucket, Quota: quota, Log: log, Observer: obs})
	d.svc, d.gateway, d.gate = app.NewService(gw), gw, gate
	return d, nil
}

func runStdio() error {
	cfg, err := platform.Load(nil)
	if err != nil {
		return err
	}
	// stdout carries the protocol: logs go to stderr only.
	log := platform.NewLogger(os.Stderr, cfg.LogLevel, "text")
	// Environment variables win; otherwise the key saved by `scopus-mcp setup`
	// (or by the Python package's `scopus setup`).
	loaded, err := localsetup.Load(localsetup.OSEnv{})
	if err != nil {
		return err
	}
	creds := loaded.Credentials.Normalize()
	if err := creds.Validate(); err != nil {
		return errors.New("no Elsevier API key found: run `scopus-mcp setup`, or set SCOPUS_API_KEY")
	}
	log.Debug("credentials loaded", "source", string(loaded.Source))
	d, err := build(cfg, log, nil)
	if err != nil {
		return err
	}
	secret := cfg.Secret
	if secret == nil {
		secret = []byte("local-stdio")
	}
	t := tenant.NewIdentifier(secret).New(creds)
	server := mcpserver.New(d.svc, mcpserver.Options{Version: version, Logger: log,
		Resolver: func(context.Context, *mcp.CallToolRequest) (tenant.Tenant, error) { return t, nil }})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return server.Run(ctx, &mcp.StdioTransport{})
}

func runHTTP() error {
	cfg, err := platform.Load(nil)
	if err != nil {
		return err
	}
	if err := cfg.ValidateHTTP(); err != nil {
		return err
	}
	log := platform.NewLogger(os.Stderr, cfg.LogLevel, cfg.LogFormat)

	var gate *ratelimit.Gate
	metrics := platform.NewMetrics(func() float64 {
		if gate == nil {
			return 0
		}
		return float64(gate.InFlight())
	})
	d, err := build(cfg, log, metrics)
	if err != nil {
		return err
	}
	gate = d.gate

	keyring, err := auth.NewKeyring(sealingKeys(cfg))
	if err != nil {
		return err
	}
	ids := tenant.NewIdentifier(auth.DeriveKey(cfg.Secret, "tenant-v1"))

	var replay auth.ReplayGuard = auth.NewMemoryReplay()
	if d.redis != nil {
		replay = auth.RedisReplay{Client: d.redis, Prefix: "smcp:j:"}
	}
	oauth := &auth.Server{
		Issuer: cfg.PublicURL, Resource: cfg.PublicURL + "/mcp",
		Keys: keyring, Tenants: ids, Replay: replay,
		AccessTTL: cfg.AccessTokenTTL, RefreshTTL: cfg.RefreshTokenTTL,
		Log: log, Events: metrics,
	}
	if cfg.ValidateKeys {
		oauth.Validate = keyValidator(d.svc, ids)
	}

	server := mcpserver.New(d.svc, mcpserver.Options{
		Version: version, Logger: log, Observer: metrics,
		Resolver: httpserver.Resolver(ids, cfg.HeaderAuth),
	})
	handler := httpserver.Handler(httpserver.Options{
		MCP: server, OAuth: oauth, Tenants: ids, HeaderAuth: cfg.HeaderAuth,
		PublicURL: cfg.PublicURL, AllowedOrigins: cfg.AllowedOrigins,
		MaxRequestBytes: cfg.MaxRequestBytes, Metrics: metrics, Log: log,
		Ready: func(ctx context.Context) error {
			if d.redis != nil {
				return d.redis.Ping(ctx).Err()
			}
			return nil
		},
	})

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      10 * time.Minute, // bounded; long corpus analyses fit
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errc := make(chan error, 1)
	go func() {
		log.Info("scopus-mcp-server listening", "addr", cfg.Addr, "public_url", cfg.PublicURL,
			"version", version, "redis", d.redis != nil, "header_auth", cfg.HeaderAuth)
		errc <- srv.ListenAndServe()
	}()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	err = srv.Shutdown(sctx)
	if d.redis != nil {
		_ = d.redis.Close()
	}
	return err
}

// sealingKeys returns the token keyring, newest first. The key derived from
// SCOPUS_MCP_SECRET ("d1") is the default; when explicit keys are configured
// it stays last, so tokens issued before the first rotation keep working
// unless SCOPUS_MCP_RETIRE_DERIVED_KEY=true.
func sealingKeys(cfg platform.Config) []auth.Key {
	keys := []auth.Key{}
	for _, k := range cfg.SealingKeys {
		keys = append(keys, auth.Key{ID: k.ID, Key: k.Key})
	}
	if len(keys) == 0 || !cfg.RetireDerivedKey {
		keys = append(keys, auth.Key{ID: "d1", Key: auth.DeriveKey(cfg.Secret, "sealing-v1")})
	}
	return keys
}

// keyValidator checks a key during OAuth consent with one cheap search.
// Only a definite 401 rejects the key: a 403 means the key is real but lacks
// search entitlement (other endpoints may still work), and a 429 means it is
// real but out of quota.
func keyValidator(svc *app.Service, ids *tenant.Identifier) auth.KeyValidator {
	return func(ctx context.Context, creds domain.Credentials) error {
		ctx = app.BypassCache(tenant.With(ctx, ids.New(creds)))
		_, err := svc.SearchPapers(ctx, "TITLE(test)", 1, 0, "STANDARD")
		if err == nil {
			return nil
		}
		switch domain.KindOf(err) {
		case domain.KindAuth:
			if domain.StatusOf(err) == 403 {
				return nil
			}
		case domain.KindRateLimit:
			return nil
		}
		return err
	}
}

func healthcheck() error {
	addr := os.Getenv("SCOPUS_MCP_ADDR")
	if addr == "" || addr[0] == ':' {
		addr = "127.0.0.1" + addr
		if addr == "127.0.0.1" {
			addr += ":8080"
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unhealthy: %d", resp.StatusCode)
	}
	return nil
}
