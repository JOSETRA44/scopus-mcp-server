package httpserver

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JOSETRA44/scopus-mcp-server/internal/adapters/elsevier"
	"github.com/JOSETRA44/scopus-mcp-server/internal/app"
	"github.com/JOSETRA44/scopus-mcp-server/internal/auth"
	"github.com/JOSETRA44/scopus-mcp-server/internal/cache"
	"github.com/JOSETRA44/scopus-mcp-server/internal/domain"
	"github.com/JOSETRA44/scopus-mcp-server/internal/ratelimit"
	"github.com/JOSETRA44/scopus-mcp-server/internal/tenant"
	"github.com/JOSETRA44/scopus-mcp-server/internal/transport/mcpserver"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type env struct {
	srv      *httptest.Server
	upstream *httptest.Server
	mu       sync.Mutex
	keysSeen map[string]int
}

// fake Elsevier: echoes the caller's key in the paper title so tests can
// prove each user got their own data. "bad-key" is rejected with 401.
func newEnv(t *testing.T, headerAuth bool) *env {
	t.Helper()
	e := &env{keysSeen: map[string]int{}}
	e.upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("X-ELS-APIKey")
		e.mu.Lock()
		e.keysSeen[key]++
		e.mu.Unlock()
		if key == "bad-key" {
			w.WriteHeader(401)
			return
		}
		fmt.Fprintf(w, `{"search-results":{"opensearch:totalResults":"1","entry":[{"dc:identifier":"SCOPUS_ID:1","dc:title":"for %s"}]}}`, key)
	}))
	t.Cleanup(e.upstream.Close)

	secret := []byte("0123456789abcdef0123456789abcdef")
	ids := tenant.NewIdentifier(auth.DeriveKey(secret, "tenant-v1"))
	gw := elsevier.New(elsevier.Config{BaseURL: e.upstream.URL, CacheTTL: time.Minute,
		DefaultRate: ratelimit.Rate{PerSecond: 10000, Burst: 10000}},
		elsevier.Deps{HTTP: e.upstream.Client(), Cache: cache.NewMemory(1 << 20)})
	svc := app.NewService(gw)
	kr, err := auth.NewKeyring([]auth.Key{{ID: "t1", Key: auth.DeriveKey(secret, "sealing-v1")}})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	e.srv = httptest.NewServer(mux)
	t.Cleanup(e.srv.Close)
	oauth := &auth.Server{Issuer: e.srv.URL, Resource: e.srv.URL + "/mcp", Keys: kr, Tenants: ids,
		Replay: auth.NewMemoryReplay(), AccessTTL: time.Hour, RefreshTTL: 24 * time.Hour,
		Validate: func(ctx context.Context, c domain.Credentials) error {
			_, err := svc.SearchPapers(app.BypassCache(tenant.With(ctx, ids.New(c))), "TITLE(test)", 1, 0, "STANDARD")
			return err
		}}
	server := mcpserver.New(svc, mcpserver.Options{Version: "test", Resolver: Resolver(ids, headerAuth)})
	mux.Handle("/", Handler(Options{MCP: server, OAuth: oauth, Tenants: ids, HeaderAuth: headerAuth, PublicURL: e.srv.URL}))
	return e
}

func noRedirect() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func pkce() (verifier, challenge string) {
	verifier = strings.Repeat("v", 50)
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

var hiddenRequest = regexp.MustCompile(`name="request" value="([^"]+)"`)

// oauthFlow performs DCR → authorize → consent → token and returns tokens.
func (e *env) oauthFlow(t *testing.T, apiKey string) (access, refresh, clientID string) {
	t.Helper()
	redirect := "https://client.example/callback"
	resp, err := http.Post(e.srv.URL+"/oauth/register", "application/json",
		strings.NewReader(`{"redirect_uris":["`+redirect+`"],"client_name":"Test Client","token_endpoint_auth_method":"none"}`))
	if err != nil || resp.StatusCode != 201 {
		t.Fatalf("register: %v %v", resp.StatusCode, err)
	}
	var reg map[string]any
	json.NewDecoder(resp.Body).Decode(&reg)
	resp.Body.Close()
	clientID = reg["client_id"].(string)

	verifier, challenge := pkce()
	q := url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {redirect},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"}, "state": {"xyz"},
		"resource": {e.srv.URL + "/mcp"}, "scope": {"scopus"}}
	resp, err = http.Get(e.srv.URL + "/oauth/authorize?" + q.Encode())
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("authorize page: %v %v", resp.StatusCode, err)
	}
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.Header.Get("X-Frame-Options") != "DENY" || !strings.Contains(string(page), "Test Client") {
		t.Fatal("consent page must be unframeable and name the client")
	}
	req := hiddenRequest.FindStringSubmatch(string(page))[1]

	resp, err = noRedirect().PostForm(e.srv.URL+"/oauth/authorize", url.Values{"request": {req}, "api_key": {apiKey}, "action": {"allow"}})
	if err != nil || resp.StatusCode != http.StatusFound {
		t.Fatalf("consent: %v %v", resp.StatusCode, err)
	}
	loc, _ := url.Parse(resp.Header.Get("Location"))
	resp.Body.Close()
	if loc.Query().Get("state") != "xyz" || loc.Query().Get("iss") != e.srv.URL || !strings.HasPrefix(loc.String(), redirect) {
		t.Fatalf("redirect: %s", loc)
	}
	code := loc.Query().Get("code")

	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {clientID},
		"redirect_uri": {redirect}, "code_verifier": {verifier}, "resource": {e.srv.URL + "/mcp"}}
	tok := postToken(t, e.srv.URL, form, 200)
	// The code is single-use.
	postToken(t, e.srv.URL, form, 400)
	return tok["access_token"].(string), tok["refresh_token"].(string), clientID
}

func postToken(t *testing.T, base string, form url.Values, want int) map[string]any {
	t.Helper()
	resp, err := http.PostForm(base+"/oauth/token", form)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode != want {
		t.Fatalf("token: status %d want %d: %v", resp.StatusCode, want, out)
	}
	if want == 200 && resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("token responses must not be cached")
	}
	return out
}

type headerRT struct {
	t  *testing.T
	h  http.Header
	rt http.RoundTripper
}

func (h headerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range h.h {
		r.Header[k] = v
	}
	resp, err := h.rt.RoundTrip(r)
	if err == nil && (r.Header.Get("Mcp-Session-Id") != "" || resp.Header.Get("Mcp-Session-Id") != "") {
		h.t.Error("stateless MCP must not send a session ID")
	}
	return resp, err
}

func (e *env) session(t *testing.T, h http.Header) *mcp.ClientSession {
	t.Helper()
	tr := &mcp.StreamableClientTransport{Endpoint: e.srv.URL + "/mcp",
		HTTPClient: &http.Client{Transport: headerRT{t, h, http.DefaultTransport}}}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e"}, nil).Connect(context.Background(), tr, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func titleFrom(t *testing.T, cs *mcp.ClientSession) string {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "scopus_search", Arguments: map[string]any{"query": "TITLE(x)"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("tool error: %s", res.Content[0].(*mcp.TextContent).Text)
	}
	b, _ := json.Marshal(res.StructuredContent)
	var p domain.PaperPage
	json.Unmarshal(b, &p)
	return p.Papers[0].Title
}

func TestOAuthFlowEndToEnd(t *testing.T) {
	e := newEnv(t, false)
	access, refresh, clientID := e.oauthFlow(t, "alice-key")
	cs := e.session(t, http.Header{"Authorization": {"Bearer " + access}})
	tools, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != 12 {
		t.Fatalf("tools/list returned %d tools, want 12", len(tools.Tools))
	}
	if got := titleFrom(t, cs); got != "for alice-key" {
		t.Fatalf("title %q", got)
	}

	// Refresh rotates; the old refresh token cannot be replayed.
	tok := postToken(t, e.srv.URL, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {clientID}}, 200)
	postToken(t, e.srv.URL, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {clientID}}, 400)
	cs2 := e.session(t, http.Header{"Authorization": {"Bearer " + tok["access_token"].(string)}})
	if got := titleFrom(t, cs2); got != "for alice-key" {
		t.Fatalf("after refresh %q", got)
	}
	// A refresh token is not an access token (purpose binding).
	resp, _ := http.Post(e.srv.URL+"/mcp", "application/json", nil)
	resp.Body.Close()
	req, _ := http.NewRequest("POST", e.srv.URL+"/mcp", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+tok["refresh_token"].(string))
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("refresh token used as access token: %d", resp.StatusCode)
	}
}

func TestUnauthenticatedGetsDiscoveryChallenge(t *testing.T) {
	e := newEnv(t, false)
	resp, err := http.Post(e.srv.URL+"/mcp", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	wa := resp.Header.Get("WWW-Authenticate")
	if resp.StatusCode != 401 || !strings.HasPrefix(wa, "Bearer ") || !strings.Contains(wa, `resource_metadata="`+e.srv.URL+`/.well-known/oauth-protected-resource"`) {
		t.Fatalf("challenge: %d %q", resp.StatusCode, wa)
	}
	for _, p := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-authorization-server"} {
		r, err := http.Get(e.srv.URL + p)
		if err != nil || r.StatusCode != 200 {
			t.Fatalf("%s: %v", p, err)
		}
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		r.Body.Close()
		if p == "/.well-known/oauth-authorization-server" {
			methods, _ := m["code_challenge_methods_supported"].([]any)
			if m["issuer"] != e.srv.URL || m["client_id_metadata_document_supported"] != true ||
				len(methods) != 1 || methods[0] != "S256" {
				t.Fatalf("metadata: %v", m)
			}
		} else {
			servers, _ := m["authorization_servers"].([]any)
			if m["resource"] != e.srv.URL+"/mcp" || len(servers) != 1 || servers[0] != e.srv.URL {
				t.Fatalf("prm: %v", m)
			}
		}
	}
}

func TestConsentRejectsBadKeyAndForgedRequests(t *testing.T) {
	e := newEnv(t, false)
	resp, _ := http.Post(e.srv.URL+"/oauth/register", "application/json", strings.NewReader(`{"redirect_uris":["https://c.example/cb"]}`))
	var reg map[string]any
	json.NewDecoder(resp.Body).Decode(&reg)
	resp.Body.Close()
	_, challenge := pkce()
	q := url.Values{"response_type": {"code"}, "client_id": {reg["client_id"].(string)}, "redirect_uri": {"https://c.example/cb"},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"}}
	resp, _ = http.Get(e.srv.URL + "/oauth/authorize?" + q.Encode())
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	req := hiddenRequest.FindStringSubmatch(string(page))[1]

	resp, _ = noRedirect().PostForm(e.srv.URL+"/oauth/authorize", url.Values{"request": {req}, "api_key": {"bad-key"}, "action": {"allow"}})
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 400 || !strings.Contains(string(body), "rejected this API key") {
		t.Fatalf("bad key must be rejected on the consent page: %d", resp.StatusCode)
	}
	resp, _ = noRedirect().PostForm(e.srv.URL+"/oauth/authorize", url.Values{"request": {"v1.t1.forged"}, "api_key": {"k"}})
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatal("forged request must fail")
	}
	// Unregistered redirect URIs are never redirected to.
	q.Set("redirect_uri", "https://evil.example/cb")
	resp, _ = noRedirect().Get(e.srv.URL + "/oauth/authorize?" + q.Encode())
	resp.Body.Close()
	if resp.StatusCode != 400 || resp.Header.Get("Location") != "" {
		t.Fatal("open redirect")
	}
	// Plain-http, non-loopback redirect URIs cannot be registered.
	resp, _ = http.Post(e.srv.URL+"/oauth/register", "application/json", strings.NewReader(`{"redirect_uris":["http://evil.example/cb"]}`))
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatal("http redirect registration must fail")
	}
}

func TestHeaderModeAndTenantIsolationUnderConcurrency(t *testing.T) {
	e := newEnv(t, true)
	var wg sync.WaitGroup
	users := []string{"user-a", "user-b", "user-c", "user-d"}
	for _, u := range users {
		cs := e.session(t, http.Header{HeaderAPIKey: {u}})
		for i := 0; i < 10; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if got := titleFrom(t, cs); got != "for "+u {
					t.Errorf("user %s got data for %q", u, got)
				}
			}()
		}
	}
	wg.Wait()
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, u := range users {
		// Each tenant's identical searches share one cached upstream call.
		if e.keysSeen[u] != 1 {
			t.Errorf("user %s: %d upstream calls, want 1 (cache/singleflight per tenant)", u, e.keysSeen[u])
		}
	}
}

func TestHeaderModeDisabled(t *testing.T) {
	e := newEnv(t, false)
	req, _ := http.NewRequest("POST", e.srv.URL+"/mcp", strings.NewReader(`{}`))
	req.Header.Set(HeaderAPIKey, "k")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("header auth must be refused when disabled: %d", resp.StatusCode)
	}
}

func TestForeignOriginBlocked(t *testing.T) {
	e := newEnv(t, true)
	req, _ := http.NewRequest("POST", e.srv.URL+"/mcp", strings.NewReader(`{}`))
	req.Header.Set(HeaderAPIKey, "k")
	req.Header.Set("Origin", "https://evil.example")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("foreign origin: %d", resp.StatusCode)
	}
}
