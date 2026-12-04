package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/JOSETRA44/scopus-mcp-server/internal/domain"
	"github.com/JOSETRA44/scopus-mcp-server/internal/tenant"
	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

// Scope is the single scope this server grants.
const Scope = "scopus"

// Token purposes (bound into the AEAD additional data).
const (
	purposeClient  = "client"
	purposeRequest = "authreq"
	purposeCode    = "code"
	purposeAccess  = "access"
	purposeRefresh = "refresh"
)

// KeyValidator checks a user's credentials against Elsevier during consent.
type KeyValidator func(ctx context.Context, creds domain.Credentials) error

// EventRecorder counts auth events; nil-safe.
type EventRecorder interface{ AuthEvent(event string) }

// Server is the OAuth 2.1 authorization server plus the token verifier used
// by the MCP endpoint.
type Server struct {
	Issuer     string // public base URL
	Resource   string // MCP endpoint URL (token audience)
	Keys       *Keyring
	Tenants    *tenant.Identifier
	Replay     ReplayGuard
	Validate   KeyValidator
	AccessTTL  time.Duration
	RefreshTTL time.Duration
	Log        *slog.Logger
	Events     EventRecorder
}

type clientInfo struct {
	RedirectURIs []string `json:"r"`
	Name         string   `json:"n,omitempty"`
}

type authRequest struct {
	ClientID      string `json:"c"`
	RedirectURI   string `json:"r"`
	State         string `json:"s,omitempty"`
	CodeChallenge string `json:"cc"`
	Resource      string `json:"res,omitempty"`
	ClientName    string `json:"n,omitempty"`
}

type codeGrant struct {
	authRequest
	Creds domain.Credentials `json:"k"`
}

type tokenGrant struct {
	ClientHash string             `json:"c"`
	Audience   string             `json:"a"`
	Creds      domain.Credentials `json:"k"`
}

func (s *Server) event(e string) {
	if s.Events != nil {
		s.Events.AuthEvent(e)
	}
}

// Routes registers the OAuth endpoints on mux.
func (s *Server) Routes(mux *http.ServeMux, wrap func(route string, h http.Handler) http.Handler) {
	prm := sdkauth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
		Resource:               s.Resource,
		AuthorizationServers:   []string{s.Issuer},
		ScopesSupported:        []string{Scope},
		BearerMethodsSupported: []string{"header"},
		ResourceName:           "Scopus MCP Server",
	})
	mux.Handle("GET /.well-known/oauth-protected-resource", wrap("prm", prm))
	mux.Handle("GET /.well-known/oauth-protected-resource/mcp", wrap("prm", prm))
	mux.Handle("GET /.well-known/oauth-authorization-server", wrap("asm", http.HandlerFunc(s.metadata)))
	mux.Handle("GET /.well-known/openid-configuration", wrap("asm", http.HandlerFunc(s.metadata)))
	mux.Handle("POST /oauth/register", wrap("register", http.HandlerFunc(s.register)))
	mux.Handle("GET /oauth/authorize", wrap("authorize", http.HandlerFunc(s.authorizeGet)))
	mux.Handle("POST /oauth/authorize", wrap("authorize", http.HandlerFunc(s.authorizePost)))
	mux.Handle("POST /oauth/token", wrap("token", http.HandlerFunc(s.token)))
}

// ResourceMetadataURL is advertised in WWW-Authenticate challenges.
func (s *Server) ResourceMetadataURL() string {
	return s.Issuer + "/.well-known/oauth-protected-resource"
}

func (s *Server) metadata(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                         s.Issuer,
		"authorization_endpoint":                         s.Issuer + "/oauth/authorize",
		"token_endpoint":                                 s.Issuer + "/oauth/token",
		"registration_endpoint":                          s.Issuer + "/oauth/register",
		"response_types_supported":                       []string{"code"},
		"response_modes_supported":                       []string{"query"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"scopes_supported":                               []string{Scope},
		"authorization_response_iss_parameter_supported": true,
	})
}

// --- Dynamic Client Registration (RFC 7591) ---

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	var meta struct {
		RedirectURIs            []string `json:"redirect_uris"`
		ClientName              string   `json:"client_name"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
		GrantTypes              []string `json:"grant_types"`
		ResponseTypes           []string `json:"response_types"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&meta); err != nil {
		regError(w, "invalid_client_metadata", "Request body must be JSON client metadata.")
		return
	}
	if len(meta.RedirectURIs) == 0 || len(meta.RedirectURIs) > 10 {
		regError(w, "invalid_redirect_uri", "Provide 1 to 10 redirect_uris.")
		return
	}
	for _, u := range meta.RedirectURIs {
		if err := checkRedirectURI(u); err != nil {
			regError(w, "invalid_redirect_uri", err.Error())
			return
		}
	}
	if m := meta.TokenEndpointAuthMethod; m != "" && m != "none" {
		regError(w, "invalid_client_metadata", "Only public clients (token_endpoint_auth_method=none) with PKCE are supported.")
		return
	}
	for _, g := range meta.GrantTypes {
		if g != "authorization_code" && g != "refresh_token" {
			regError(w, "invalid_client_metadata", "Unsupported grant type "+g)
			return
		}
	}
	if len([]rune(meta.ClientName)) > 100 {
		meta.ClientName = string([]rune(meta.ClientName)[:100])
	}
	// The client_id is itself sealed: registration needs no database.
	id, sealed, err := s.Keys.Seal(purposeClient, clientInfo{RedirectURIs: meta.RedirectURIs, Name: meta.ClientName}, 0)
	if err != nil {
		http.Error(w, "registration failed", http.StatusInternalServerError)
		return
	}
	s.event("client_registered")
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  id,
		"client_id_issued_at":        sealed.IssuedAt.Unix(),
		"client_name":                meta.ClientName,
		"redirect_uris":              meta.RedirectURIs,
		"token_endpoint_auth_method": "none",
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"scope":                      Scope,
	})
}

func checkRedirectURI(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Fragment != "" || len(raw) > 2048 {
		return errors.New("redirect_uri must be an absolute URL without a fragment")
	}
	switch u.Scheme {
	case "https":
		if u.Host == "" {
			return errors.New("https redirect_uri needs a host")
		}
		return nil
	case "http":
		host := u.Hostname()
		if host == "localhost" || net.ParseIP(host).IsLoopback() {
			return nil
		}
		return errors.New("http redirect_uris are only allowed for loopback addresses")
	case "javascript", "data", "file", "vbscript":
		return errors.New("redirect_uri scheme is not allowed")
	default:
		// Private-use schemes for native apps (RFC 8252), e.g. cursor://...
		if strings.Contains(u.Scheme, ".") || len(u.Scheme) > 2 {
			return nil
		}
		return errors.New("redirect_uri scheme is not allowed")
	}
}

func regError(w http.ResponseWriter, code, desc string) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": code, "error_description": desc})
}

// --- Authorization endpoint ---

func (s *Server) client(clientID string) (clientInfo, bool) {
	var ci clientInfo
	if _, err := s.Keys.Open(purposeClient, clientID, &ci); err != nil {
		return ci, false
	}
	return ci, true
}

func (s *Server) authorizeGet(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ci, ok := s.client(q.Get("client_id"))
	redirect := q.Get("redirect_uri")
	if !ok {
		renderError(w, http.StatusBadRequest, "Unknown client. Ask your MCP client to register again.")
		return
	}
	if redirect == "" && len(ci.RedirectURIs) == 1 {
		redirect = ci.RedirectURIs[0]
	}
	if !slices.Contains(ci.RedirectURIs, redirect) {
		// Never redirect to an unregistered URI (open redirect).
		renderError(w, http.StatusBadRequest, "The redirect_uri does not match the registered client.")
		return
	}
	fail := func(code, desc string) { redirectError(w, r, redirect, q.Get("state"), s.Issuer, code, desc) }
	if q.Get("response_type") != "code" {
		fail("unsupported_response_type", "Only response_type=code is supported.")
		return
	}
	if q.Get("code_challenge_method") != "S256" || len(q.Get("code_challenge")) < 43 || len(q.Get("code_challenge")) > 128 {
		fail("invalid_request", "PKCE with code_challenge_method=S256 is required.")
		return
	}
	if res := q.Get("resource"); res != "" && !sameResource(res, s.Resource) {
		fail("invalid_target", "Unknown resource.")
		return
	}
	if sc := q.Get("scope"); sc != "" {
		for _, x := range strings.Fields(sc) {
			if x != Scope {
				fail("invalid_scope", "Only the 'scopus' scope is available.")
				return
			}
		}
	}
	req := authRequest{ClientID: q.Get("client_id"), RedirectURI: redirect, State: q.Get("state"),
		CodeChallenge: q.Get("code_challenge"), Resource: q.Get("resource"), ClientName: ci.Name}
	sealed, _, err := s.Keys.Seal(purposeRequest, req, 30*time.Minute)
	if err != nil {
		renderError(w, http.StatusInternalServerError, "Could not start authorization.")
		return
	}
	renderConsent(w, consentData{Request: sealed, ClientName: ci.Name, RedirectHost: hostOf(redirect)})
}

func (s *Server) authorizePost(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		renderError(w, http.StatusBadRequest, "Invalid form.")
		return
	}
	var req authRequest
	if _, err := s.Keys.Open(purposeRequest, r.PostFormValue("request"), &req); err != nil {
		renderError(w, http.StatusBadRequest, "This authorization page expired. Start the connection again from your MCP client.")
		return
	}
	if r.PostFormValue("action") == "deny" {
		s.event("consent_denied")
		redirectError(w, r, req.RedirectURI, req.State, s.Issuer, "access_denied", "The user denied access.")
		return
	}
	creds := domain.Credentials{APIKey: r.PostFormValue("api_key"), InstToken: r.PostFormValue("inst_token")}.Normalize()
	again := consentData{Request: r.PostFormValue("request"), ClientName: req.ClientName, RedirectHost: hostOf(req.RedirectURI)}
	if err := creds.Validate(); err != nil {
		again.Error = err.Error()
		renderConsent(w, again)
		return
	}
	if s.Validate != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		err := s.Validate(ctx, creds)
		cancel()
		if err != nil {
			s.event("consent_key_rejected")
			again.Error = validationMessage(err)
			renderConsent(w, again)
			return
		}
	}
	code, _, err := s.Keys.Seal(purposeCode, codeGrant{authRequest: req, Creds: creds}, 2*time.Minute)
	if err != nil {
		renderError(w, http.StatusInternalServerError, "Could not complete authorization.")
		return
	}
	s.event("code_issued")
	u, _ := url.Parse(req.RedirectURI)
	v := u.Query()
	v.Set("code", code)
	if req.State != "" {
		v.Set("state", req.State)
	}
	v.Set("iss", s.Issuer)
	u.RawQuery = v.Encode()
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, u.String(), http.StatusFound) // #nosec G710 -- redirect URI validated against the registered client before use
}

func validationMessage(err error) string {
	switch domain.KindOf(err) {
	case domain.KindAuth:
		if domain.StatusOf(err) == 401 {
			return "Elsevier rejected this API key (401). Check that you copied it correctly from dev.elsevier.com."
		}
		return "Elsevier accepted the key but denied search access (403). An institutional token or institutional network may be required."
	case domain.KindRateLimit:
		return "This API key's quota appears exhausted. You can try again after it resets."
	}
	return "Could not verify the key with Elsevier right now. Try again in a moment."
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if u.Host == "" {
		return u.Scheme + "://"
	}
	return u.Host
}

func sameResource(a, b string) bool {
	return strings.TrimRight(a, "/") == strings.TrimRight(b, "/")
}

func redirectError(w http.ResponseWriter, r *http.Request, redirect, state, iss, code, desc string) {
	u, _ := url.Parse(redirect)
	v := u.Query()
	v.Set("error", code)
	v.Set("error_description", desc)
	if state != "" {
		v.Set("state", state)
	}
	v.Set("iss", iss)
	u.RawQuery = v.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

// --- Token endpoint ---

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		tokenError(w, http.StatusBadRequest, "invalid_request", "Malformed form body.")
		return
	}
	switch r.PostFormValue("grant_type") {
	case "authorization_code":
		s.exchangeCode(w, r)
	case "refresh_token":
		s.refresh(w, r)
	default:
		tokenError(w, http.StatusBadRequest, "unsupported_grant_type", "Use authorization_code or refresh_token.")
	}
}

func (s *Server) exchangeCode(w http.ResponseWriter, r *http.Request) {
	var g codeGrant
	meta, err := s.Keys.Open(purposeCode, r.PostFormValue("code"), &g)
	if err != nil {
		tokenError(w, http.StatusBadRequest, "invalid_grant", "Authorization code is invalid or expired.")
		return
	}
	if r.PostFormValue("client_id") != g.ClientID {
		tokenError(w, http.StatusBadRequest, "invalid_grant", "Code was issued to another client.")
		return
	}
	if ru := r.PostFormValue("redirect_uri"); ru != "" && ru != g.RedirectURI {
		tokenError(w, http.StatusBadRequest, "invalid_grant", "redirect_uri does not match.")
		return
	}
	if !verifyPKCE(r.PostFormValue("code_verifier"), g.CodeChallenge) {
		tokenError(w, http.StatusBadRequest, "invalid_grant", "PKCE verification failed.")
		return
	}
	if res := r.PostFormValue("resource"); res != "" && !sameResource(res, s.Resource) {
		tokenError(w, http.StatusBadRequest, "invalid_target", "Unknown resource.")
		return
	}
	if first, err := s.Replay.Use(r.Context(), "code:"+meta.JTI, 5*time.Minute); err != nil || !first {
		s.event("code_replayed")
		tokenError(w, http.StatusBadRequest, "invalid_grant", "Authorization code was already used.")
		return
	}
	s.issue(w, g.ClientID, g.Creds)
}

func (s *Server) refresh(w http.ResponseWriter, r *http.Request) {
	var g tokenGrant
	meta, err := s.Keys.Open(purposeRefresh, r.PostFormValue("refresh_token"), &g)
	if err != nil {
		tokenError(w, http.StatusBadRequest, "invalid_grant", "Refresh token is invalid or expired.")
		return
	}
	if cid := r.PostFormValue("client_id"); cid != "" && clientHash(cid) != g.ClientHash {
		tokenError(w, http.StatusBadRequest, "invalid_grant", "Refresh token was issued to another client.")
		return
	}
	// Rotation: each refresh token is single-use; reuse indicates theft.
	if first, err := s.Replay.Use(r.Context(), "refresh:"+meta.JTI, time.Until(meta.ExpiresAt)+time.Minute); err != nil || !first {
		s.event("refresh_replayed")
		tokenError(w, http.StatusBadRequest, "invalid_grant", "Refresh token was already used.")
		return
	}
	s.issueHashed(w, g.ClientHash, g.Creds)
}

func (s *Server) issue(w http.ResponseWriter, clientID string, creds domain.Credentials) {
	s.issueHashed(w, clientHash(clientID), creds)
}

func (s *Server) issueHashed(w http.ResponseWriter, ch string, creds domain.Credentials) {
	g := tokenGrant{ClientHash: ch, Audience: s.Resource, Creds: creds}
	access, _, err1 := s.Keys.Seal(purposeAccess, g, s.AccessTTL)
	refresh, _, err2 := s.Keys.Seal(purposeRefresh, g, s.RefreshTTL)
	if err1 != nil || err2 != nil {
		tokenError(w, http.StatusInternalServerError, "server_error", "Could not issue tokens.")
		return
	}
	s.event("token_issued")
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token":  access,
		"token_type":    "Bearer",
		"expires_in":    int(s.AccessTTL.Seconds()),
		"refresh_token": refresh,
		"scope":         Scope,
	})
}

func clientHash(clientID string) string {
	sum := sha256.Sum256([]byte(clientID))
	return base64.RawURLEncoding.EncodeToString(sum[:12])
}

func verifyPKCE(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	return subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(challenge)) == 1
}

func tokenError(w http.ResponseWriter, status int, code, desc string) {
	writeJSON(w, status, map[string]string{"error": code, "error_description": desc})
}

// --- Resource server side ---

// TenantKey is where VerifyAccessToken stores the caller in TokenInfo.Extra.
const TenantKey = "tenant"

// VerifyAccessToken is the TokenVerifier for the MCP endpoint.
func (s *Server) VerifyAccessToken(_ context.Context, token string, _ *http.Request) (*sdkauth.TokenInfo, error) {
	var g tokenGrant
	meta, err := s.Keys.Open(purposeAccess, token, &g)
	if err != nil || !sameResource(g.Audience, s.Resource) {
		return nil, sdkauth.ErrInvalidToken
	}
	t := s.Tenants.New(g.Creds)
	return &sdkauth.TokenInfo{
		Scopes:     []string{Scope},
		Expiration: meta.ExpiresAt,
		UserID:     t.ID,
		Extra:      map[string]any{TenantKey: t},
	}, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
