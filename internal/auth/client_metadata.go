package auth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

type clientInfo struct {
	RedirectURIs []string `json:"r"`
	Name         string   `json:"n,omitempty"`
}

const maxClientMetadataSize = 16 << 10

var clientMetadataHTTP = &http.Client{
	Timeout: 5 * time.Second,
	Transport: &http.Transport{
		DialContext:       dialClientMetadata,
		DisableKeepAlives: true,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func fetchClientMetadata(ctx context.Context, client *http.Client, id string) (clientInfo, bool) {
	u, err := url.Parse(id)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		strings.Contains(id, "#") || (u.Port() != "" && u.Port() != "443") ||
		u.Path == "" || u.Path == "/" || len(id) > 2048 {
		return clientInfo{}, false
	}
	for segment := range strings.SplitSeq(u.Path, "/") {
		if segment == "." || segment == ".." {
			return clientInfo{}, false
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, id, nil) //nolint:gosec // CIMD fetch: the dedicated transport dials only vetted public IPs and disallows proxies and redirects.
	if err != nil {
		return clientInfo{}, false
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return clientInfo{}, false
	}
	defer func() { _ = resp.Body.Close() }()
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode != http.StatusOK || err != nil || mediaType != "application/json" {
		return clientInfo{}, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxClientMetadataSize+1))
	if err != nil || len(body) > maxClientMetadataSize {
		return clientInfo{}, false
	}

	var doc struct {
		ClientID                string   `json:"client_id"`
		ClientName              string   `json:"client_name"`
		RedirectURIs            []string `json:"redirect_uris"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	}
	if err := json.Unmarshal(body, &doc); err != nil || doc.ClientID != id ||
		strings.TrimSpace(doc.ClientName) == "" || len(doc.RedirectURIs) == 0 ||
		len(doc.RedirectURIs) > 10 || (doc.TokenEndpointAuthMethod != "" && doc.TokenEndpointAuthMethod != "none") {
		return clientInfo{}, false
	}
	for _, uri := range doc.RedirectURIs {
		if checkRedirectURI(uri) != nil {
			return clientInfo{}, false
		}
	}
	name := []rune(doc.ClientName)
	return clientInfo{RedirectURIs: doc.RedirectURIs, Name: string(name[:min(len(name), 100)])}, true
}

func dialClientMetadata(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	for _, ip := range ips {
		if !publicMetadataIP(ip) {
			return nil, errors.New("client metadata host resolved to a non-public address")
		}
	}
	var dialer net.Dialer
	for _, ip := range ips {
		// Dial the checked IP to prevent a second lookup. HTTP still verifies TLS for the URL host.
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, errors.New("client metadata host is unreachable")
}

var reservedMetadataNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

var globalIPv6 = netip.MustParsePrefix("2000::/3")

func publicMetadataIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" ||
		(ip.Is6() && !globalIPv6.Contains(ip)) {
		return false
	}
	for _, reserved := range reservedMetadataNetworks {
		if reserved.Contains(ip) {
			return false
		}
	}
	return true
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
