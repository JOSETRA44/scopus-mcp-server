// Package httpserver serves the MCP endpoint over Streamable HTTP in
// stateless mode, plus OAuth, health and metrics endpoints. Any replica can
// serve any request: there are no sessions and no sticky routing.
package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/JOSETRA44/scopus-mcp-server/internal/auth"
	"github.com/JOSETRA44/scopus-mcp-server/internal/domain"
	"github.com/JOSETRA44/scopus-mcp-server/internal/tenant"
	"github.com/JOSETRA44/scopus-mcp-server/internal/transport/mcpserver"
	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Header names for direct-key mode (CLI/IDE clients that cannot do OAuth).
const (
	HeaderAPIKey    = "X-Scopus-Api-Key"    // #nosec G101 -- header name, not a credential
	HeaderInstToken = "X-Scopus-Inst-Token" // #nosec G101 -- header name, not a credential
)

// Options configure the HTTP handler.
type Options struct {
	MCP             *mcp.Server
	OAuth           *auth.Server
	Tenants         *tenant.Identifier
	HeaderAuth      bool
	PublicURL       string
	AllowedOrigins  []string
	MaxRequestBytes int64
	Metrics         interface {
		HTTP(route string, h http.Handler) http.Handler
		Handler() http.Handler
	}
	Ready func(ctx context.Context) error
	Log   *slog.Logger
}

// Resolver returns the MCP tenant resolver for HTTP requests: OAuth token
// info first, then (if enabled) the direct-key headers.
func Resolver(ids *tenant.Identifier, headerAuth bool) mcpserver.TenantResolver {
	return func(_ context.Context, req *mcp.CallToolRequest) (tenant.Tenant, error) {
		if req.Extra != nil && req.Extra.TokenInfo != nil {
			if t, ok := req.Extra.TokenInfo.Extra[auth.TenantKey].(tenant.Tenant); ok && t.Credentials.APIKey != "" {
				return t, nil
			}
		}
		if headerAuth && req.Extra != nil && req.Extra.Header != nil {
			creds := domain.Credentials{
				APIKey:    req.Extra.Header.Get(HeaderAPIKey),
				InstToken: req.Extra.Header.Get(HeaderInstToken),
			}.Normalize()
			if creds.APIKey != "" {
				if err := creds.Validate(); err != nil {
					return tenant.Tenant{}, err
				}
				return ids.New(creds), nil
			}
		}
		return tenant.Tenant{}, domain.NewError(domain.KindUnauthenticated, 0,
			"No Elsevier API key was provided. Connect with OAuth or send the "+HeaderAPIKey+" header.")
	}
}

// Handler builds the full HTTP handler.
func Handler(o Options) http.Handler {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	wrap := func(route string, h http.Handler) http.Handler {
		if o.Metrics != nil {
			return o.Metrics.HTTP(route, h)
		}
		return h
	}
	mux := http.NewServeMux()

	streamable := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return o.MCP },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, Logger: o.Log})
	var bearer func(http.Handler) http.Handler
	resourceMeta := ""
	if o.OAuth != nil {
		resourceMeta = o.OAuth.ResourceMetadataURL()
		bearer = sdkauth.RequireBearerToken(o.OAuth.VerifyAccessToken, &sdkauth.RequireBearerTokenOptions{
			ResourceMetadataURL: resourceMeta,
			Scopes:              []string{auth.Scope},
		})
		o.OAuth.Routes(mux, wrap)
	}
	mcpHandler := authenticate(streamable, bearer, o.HeaderAuth, resourceMeta)
	mcpHandler = originGuard(mcpHandler, o.PublicURL, o.AllowedOrigins)
	mcpHandler = limitBody(mcpHandler, o.MaxRequestBytes)
	mux.Handle("/mcp", wrap("mcp", mcpHandler))

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if o.Ready != nil {
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			if err := o.Ready(ctx); err != nil {
				http.Error(w, "not ready", http.StatusServiceUnavailable)
				return
			}
		}
		_, _ = w.Write([]byte("ready"))
	})
	if o.Metrics != nil {
		mux.Handle("GET /metrics", o.Metrics.Handler())
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"name": "scopus-mcp-server", "mcp_endpoint": o.PublicURL + "/mcp",
			"docs": "https://github.com/JOSETRA44/scopus-mcp-server#readme",
		})
	})
	return recoverer(mux, o.Log)
}

// authenticate admits OAuth bearer tokens, or direct-key headers when
// enabled; everything else gets a 401 that points clients at OAuth discovery.
func authenticate(next http.Handler, bearer func(http.Handler) http.Handler, headerAuth bool, resourceMeta string) http.Handler {
	var withBearer http.Handler
	if bearer != nil {
		withBearer = bearer(next)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(strings.ToLower(r.Header.Get("Authorization")), "bearer ") && withBearer != nil {
			withBearer.ServeHTTP(w, r)
			return
		}
		if headerAuth && strings.TrimSpace(r.Header.Get(HeaderAPIKey)) != "" {
			creds := domain.Credentials{APIKey: r.Header.Get(HeaderAPIKey), InstToken: r.Header.Get(HeaderInstToken)}.Normalize()
			if err := creds.Validate(); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		challenge := `Bearer`
		if resourceMeta != "" {
			challenge += ` resource_metadata="` + resourceMeta + `", scope="` + auth.Scope + `"`
		}
		w.Header().Set("WWW-Authenticate", challenge)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error":             "unauthorized",
			"error_description": "Connect with OAuth (your own Elsevier API key) or send the " + HeaderAPIKey + " header.",
		})
	})
}

// originGuard blocks browser requests from foreign origins (DNS rebinding /
// CSRF protection required by the MCP transport spec). Server-to-server
// clients send no Origin header and are unaffected.
func originGuard(next http.Handler, publicURL string, allowed []string) http.Handler {
	self := ""
	if u, err := url.Parse(publicURL); err == nil && u.Host != "" {
		self = u.Scheme + "://" + u.Host
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && origin != self && !slices.Contains(allowed, origin) && !slices.Contains(allowed, "*") {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
		if origin != "" {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Mcp-Protocol-Version, "+HeaderAPIKey+", "+HeaderInstToken)
			w.Header().Set("Access-Control-Allow-Methods", "POST, GET, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Expose-Headers", "WWW-Authenticate")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func limitBody(next http.Handler, max int64) http.Handler {
	if max <= 0 {
		max = 256 << 10
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, max)
		next.ServeHTTP(w, r)
	})
}

func recoverer(next http.Handler, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(v)
				}
				log.Error("panic serving request", "path", r.URL.Path, "panic", v)
				http.Error(w, "internal error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}
