// Package elsevier is the adapter to api.elsevier.com. It owns everything
// specific to the wire: auth headers, retries, Retry-After, quota headers,
// response caching, request pacing and JSON mapping.
package elsevier

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/JOSETRA44/scopus-mcp-server/internal/app"
	"github.com/JOSETRA44/scopus-mcp-server/internal/cache"
	"github.com/JOSETRA44/scopus-mcp-server/internal/domain"
	"github.com/JOSETRA44/scopus-mcp-server/internal/ratelimit"
	"github.com/JOSETRA44/scopus-mcp-server/internal/tenant"
	"golang.org/x/sync/singleflight"
)

// DefaultBaseURL is Elsevier's API host.
const DefaultBaseURL = "https://api.elsevier.com"

// Config tunes the client. Zero values get safe defaults in New.
type Config struct {
	BaseURL        string
	MaxRetries     int           // retries on 429/5xx (default 3)
	MaxWait        time.Duration // total sleep budget per call (default 10s)
	RequestTimeout time.Duration // per attempt (default 30s)
	CacheTTL       time.Duration // 0 disables caching
	Rates          map[string]ratelimit.Rate
	DefaultRate    ratelimit.Rate
	MaxBodyBytes   int64 // default 16 MiB
}

// Observer receives metrics events; nil-safe.
type Observer interface {
	UpstreamRequest(family string, status int, d time.Duration)
	CacheResult(hit bool)
}

// Client is safe for concurrent use by many tenants.
type Client struct {
	cfg    Config
	http   *http.Client
	cache  cache.Cache
	gate   *ratelimit.Gate
	bucket ratelimit.Bucket
	quota  ratelimit.QuotaStore
	group  singleflight.Group
	log    *slog.Logger
	obs    Observer
	now    func() time.Time
	sleep  func(context.Context, time.Duration) error
}

// Deps are the client's collaborators.
type Deps struct {
	HTTP     *http.Client
	Cache    cache.Cache
	Gate     *ratelimit.Gate
	Bucket   ratelimit.Bucket
	Quota    ratelimit.QuotaStore
	Log      *slog.Logger
	Observer Observer
}

// NewHTTPClient returns a pooled client tuned for many concurrent calls to a
// single upstream host.
func NewHTTPClient() *http.Client {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          512,
		MaxIdleConnsPerHost:   256,
		MaxConnsPerHost:       0,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	return &http.Client{Transport: tr}
}

// New builds a Client.
func New(cfg Config, d Deps) *Client {
	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultBaseURL
	}
	if cfg.MaxRetries < 0 {
		cfg.MaxRetries = 0
	}
	if cfg.MaxWait == 0 {
		cfg.MaxWait = 10 * time.Second
	}
	if cfg.RequestTimeout == 0 {
		cfg.RequestTimeout = 30 * time.Second
	}
	if cfg.DefaultRate.PerSecond == 0 {
		cfg.DefaultRate = ratelimit.Rate{PerSecond: 5, Burst: 5}
	}
	if cfg.MaxBodyBytes == 0 {
		cfg.MaxBodyBytes = 16 << 20
	}
	if d.HTTP == nil {
		d.HTTP = NewHTTPClient()
	}
	if d.Cache == nil {
		d.Cache = cache.Null{}
	}
	if d.Gate == nil {
		d.Gate = ratelimit.NewGate(1024, 8, 5*time.Second)
	}
	if d.Bucket == nil {
		d.Bucket = ratelimit.NewMemoryBucket(10 * time.Minute)
	}
	if d.Quota == nil {
		d.Quota = ratelimit.NewMemoryQuota(7 * 24 * time.Hour)
	}
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	return &Client{
		cfg: cfg, http: d.HTTP, cache: d.Cache, gate: d.Gate, bucket: d.Bucket, quota: d.Quota,
		log: d.Log, obs: d.Observer, now: time.Now, sleep: sleepCtx,
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// response is a decoded upstream object plus provenance.
type response struct {
	body        map[string]any
	retrievedAt *string
}

// Family groups paths that share an Elsevier quota (port of client._endpoint).
func Family(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) >= 3 && parts[0] == "content" && parts[1] == "search" {
		return strings.Join(parts[:3], "/")
	}
	if len(parts) > 2 && parts[0] == "content" && parts[1] == "abstract" &&
		(parts[2] == "citations" || parts[2] == "citation-count") {
		return strings.Join(parts[:3], "/")
	}
	if len(parts) >= 2 {
		return strings.Join(parts[:2], "/")
	}
	return path
}

// get fetches one JSON object for the tenant in ctx.
func (c *Client) get(ctx context.Context, path string, params url.Values) (response, error) {
	t, ok := tenant.From(ctx)
	if !ok {
		return response{}, domain.NewError(domain.KindUnauthenticated, 0, "No Elsevier API key was provided for this request.")
	}
	key := c.cacheKey(t.ID, path, params)
	bypass := app.CacheBypassed(ctx)

	if !bypass && c.cfg.CacheTTL > 0 {
		if r, hit := c.cached(ctx, key); hit {
			c.observeCache(true)
			return r, nil
		}
		c.observeCache(false)
	}

	// Identical concurrent requests from the same tenant share one upstream
	// call. Diagnostics bypass sharing so each probe is real.
	if bypass {
		return c.fetch(ctx, t, path, params, key, bypass)
	}
	ch := c.group.DoChan(key, func() (any, error) {
		// Re-check the cache: an identical flight may have completed between
		// this caller's cache miss and joining the group.
		if c.cfg.CacheTTL > 0 {
			if r, hit := c.cached(ctx, key); hit {
				return r, nil
			}
		}
		// Detach from the first caller's cancellation; others may still wait.
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.cfg.RequestTimeout+c.cfg.MaxWait+5*time.Second)
		defer cancel()
		return c.fetch(sctx, t, path, params, key, bypass)
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return response{}, res.Err
		}
		r := res.Val.(response)
		return response{body: cloneMap(r.body), retrievedAt: r.retrievedAt}, nil
	case <-ctx.Done():
		return response{}, ctx.Err()
	}
}

// cached returns a decoded cache entry with its original retrieval time.
func (c *Client) cached(ctx context.Context, key string) (response, bool) {
	e, hit := c.cache.Get(ctx, key)
	if !hit {
		return response{}, false
	}
	body, err := decodeObject(e.Body)
	if err != nil {
		return response{}, false
	}
	ts := e.FetchedAt.UTC().Format("2006-01-02T15:04:05Z")
	return response{body: body, retrievedAt: &ts}, true
}

func (c *Client) fetch(ctx context.Context, t tenant.Tenant, path string, params url.Values, key string, bypass bool) (response, error) {
	family := Family(path)
	release, err := c.gate.Acquire(ctx, t.ID)
	if err != nil {
		return response{}, err
	}
	defer release()

	waited, err := c.waitForQuota(ctx, t.ID, family)
	if err != nil {
		return response{}, err
	}
	rate := c.cfg.DefaultRate
	if r, ok := c.cfg.Rates[family]; ok {
		rate = r
	}
	start := c.now()
	if err := c.bucket.Wait(ctx, t.ID+":"+family, rate, c.cfg.MaxWait-waited); err != nil {
		return response{}, err
	}
	waited += c.now().Sub(start)

	u := c.cfg.BaseURL + path
	if len(params) > 0 {
		u += "?" + params.Encode()
	}
	for attempt := 0; ; attempt++ {
		status, header, raw, err := c.do(ctx, t, u)
		if err != nil {
			return response{}, err
		}
		c.recordQuota(ctx, t.ID, family, header)

		switch status {
		case http.StatusOK:
			body, derr := decodeObject(raw)
			if derr != nil {
				return response{}, derr
			}
			fetched := c.now().UTC()
			ts := fetched.Format("2006-01-02T15:04:05Z")
			if !bypass && c.cfg.CacheTTL > 0 {
				c.cache.Set(ctx, key, cache.Entry{Body: raw, FetchedAt: fetched}, c.cfg.CacheTTL)
			}
			return response{body: body, retrievedAt: &ts}, nil

		case 429, 500, 502, 503, 504:
			kind := domain.KindAPI
			if status == 429 {
				kind = domain.KindRateLimit
			}
			if attempt >= c.cfg.MaxRetries {
				return response{}, domain.NewError(kind, status, "Scopus API returned %d after all retries. Try again later.", status)
			}
			delay := retryDelay(header, attempt, c.now())
			if delay > c.cfg.MaxWait-waited {
				e := domain.NewError(kind, status, "Scopus API returned %d; retry delay exceeds the wait budget. Try again later.", status)
				e.RetryAfter = delay.Seconds()
				return response{}, e
			}
			c.log.Warn("scopus transient status; retrying", "status", status, "delay", delay, "attempt", attempt+1, "family", family)
			if err := c.sleep(ctx, delay); err != nil {
				return response{}, err
			}
			waited += delay
			continue

		case 401, 403:
			// Never cached: an auth failure must not poison later calls.
			return response{}, domain.NewError(domain.KindAuth, status,
				"Scopus authentication failed (%d). Check your Elsevier API key, institutional token and endpoint entitlement.", status)

		case 404:
			return response{}, domain.NewError(domain.KindNotFound, 404, "Resource not found in Scopus: %s", path)

		default:
			snippet := redact(string(raw), t.Credentials)
			if len(snippet) > 200 {
				snippet = snippet[:200]
			}
			return response{}, domain.NewError(domain.KindAPI, status, "Scopus API error %d: %s", status, snippet)
		}
	}
}

func (c *Client) do(ctx context.Context, t tenant.Tenant, u string) (int, http.Header, []byte, error) {
	actx, cancel := context.WithTimeout(ctx, c.cfg.RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(actx, http.MethodGet, u, nil)
	if err != nil {
		return 0, nil, nil, domain.NewError(domain.KindAPI, 0, "invalid request URL").Wrap(err)
	}
	req.Header.Set("X-ELS-APIKey", t.Credentials.APIKey)
	if t.Credentials.InstToken != "" {
		req.Header.Set("X-ELS-Insttoken", t.Credentials.InstToken)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "scopus-mcp-server")

	started := c.now()
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, nil, ctx.Err()
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return 0, nil, nil, domain.NewError(domain.KindNetwork, 0, "Scopus request timed out after %s.", c.cfg.RequestTimeout)
		}
		return 0, nil, nil, domain.NewError(domain.KindNetwork, 0, "Could not connect to Scopus API: %s", redact(err.Error(), t.Credentials))
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, c.cfg.MaxBodyBytes+1))
	if err != nil {
		return 0, nil, nil, domain.NewError(domain.KindNetwork, 0, "Scopus response was interrupted.")
	}
	if int64(len(raw)) > c.cfg.MaxBodyBytes {
		return 0, nil, nil, domain.NewError(domain.KindAPI, resp.StatusCode, "Scopus response exceeded the size limit.")
	}
	if c.obs != nil {
		c.obs.UpstreamRequest(Family(req.URL.Path), resp.StatusCode, c.now().Sub(started))
	}
	return resp.StatusCode, resp.Header, raw, nil
}

func (c *Client) observeCache(hit bool) {
	if c.obs != nil {
		c.obs.CacheResult(hit)
	}
}

// waitForQuota fails fast (or waits within budget) when Elsevier reported
// the tenant's quota as exhausted.
func (c *Client) waitForQuota(ctx context.Context, tenantID, family string) (time.Duration, error) {
	s, ok := c.quota.Get(ctx, tenantID, family)
	if !ok || !s.Known || s.Remaining > 0 || s.ResetAt.IsZero() {
		return 0, nil
	}
	wait := s.ResetAt.Sub(c.now())
	if wait <= 0 {
		return 0, nil
	}
	if wait+time.Second > c.cfg.MaxWait {
		e := domain.NewError(domain.KindRateLimit, 429,
			"Quota exhausted for %s; resets at %s. Retry after the reset or request a larger quota.",
			family, s.ResetAt.UTC().Format(time.RFC3339))
		e.RetryAfter = wait.Seconds()
		return 0, e
	}
	if err := c.sleep(ctx, wait+time.Second); err != nil {
		return 0, err
	}
	return wait + time.Second, nil
}

func (c *Client) recordQuota(ctx context.Context, tenantID, family string, h http.Header) {
	var s QuotaHeaders
	if !s.parse(h) {
		return
	}
	prev, _ := c.quota.Get(ctx, tenantID, family)
	if s.hasLimit {
		prev.Limit = s.limit
	}
	if s.hasRemaining {
		prev.Remaining, prev.Known = s.remaining, true
	}
	if s.hasReset {
		prev.ResetAt = s.reset
	}
	c.quota.Put(ctx, tenantID, family, prev)
}

// QuotaHeaders parses X-RateLimit-* headers.
type QuotaHeaders struct {
	limit, remaining                 int
	reset                            time.Time
	hasLimit, hasRemaining, hasReset bool
}

func (q *QuotaHeaders) parse(h http.Header) bool {
	if v, err := strconv.Atoi(h.Get("X-RateLimit-Limit")); err == nil {
		q.limit, q.hasLimit = v, true
	}
	if v, err := strconv.Atoi(h.Get("X-RateLimit-Remaining")); err == nil {
		q.remaining, q.hasRemaining = v, true
	}
	if v, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil && v > 0 && v < 1<<40 {
		q.reset, q.hasReset = time.Unix(v, 0).UTC(), true
	}
	return q.hasLimit || q.hasRemaining || q.hasReset
}

// RateLimits reports the observed quota of the tenant in ctx.
func (c *Client) RateLimits(ctx context.Context) map[string]domain.RateLimit {
	out := map[string]domain.RateLimit{}
	t, ok := tenant.From(ctx)
	if !ok {
		return out
	}
	for f, s := range c.quota.All(ctx, t.ID) {
		var rl domain.RateLimit
		if s.Limit > 0 {
			l := s.Limit
			rl.Limit = &l
		}
		if s.Known {
			r := s.Remaining
			rl.Remaining = &r
		}
		if !s.ResetAt.IsZero() {
			ts := s.ResetAt.UTC().Format(time.RFC3339)
			rl.ResetAt = &ts
		}
		out[f] = rl
	}
	return out
}

// retryDelay honours Retry-After (seconds or HTTP date) else exponential backoff.
func retryDelay(h http.Header, attempt int, now time.Time) time.Duration {
	if v := strings.TrimSpace(h.Get("Retry-After")); v != "" {
		if s, err := strconv.ParseFloat(v, 64); err == nil && !math.IsInf(s, 0) && !math.IsNaN(s) && s >= 0 {
			return time.Duration(s * float64(time.Second))
		}
		if when, err := http.ParseTime(v); err == nil {
			if d := when.Sub(now); d > 0 {
				return d
			}
			return 0
		}
	}
	base := math.Min(math.Pow(2, float64(attempt+1)), 16)
	return time.Duration((base + rand.Float64()*0.5) * float64(time.Second)) // #nosec G404 -- backoff jitter only, not security-sensitive
}

func (c *Client) cacheKey(tenantID, path string, params url.Values) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s\x00GET\x00%s\x00%s", tenantID, path, params.Encode()) // Encode sorts keys
	return "v1:" + hex.EncodeToString(h.Sum(nil))
}

// redact strips the caller's secrets from upstream text: Elsevier echoes the
// offending key in some error bodies.
func redact(s string, c domain.Credentials) string {
	for _, secret := range []string{c.APIKey, c.InstToken} {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "***")
		}
	}
	return s
}

func decodeObject(raw []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, domain.NewError(domain.KindAPI, 200, "Scopus returned invalid JSON.")
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, domain.NewError(domain.KindAPI, 200, "Scopus returned an unexpected JSON structure; expected an object.")
	}
	return m, nil
}

// cloneMap gives each singleflight waiter its own top-level map; mappers only
// read, so a shallow copy is enough to keep callers independent.
func cloneMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
