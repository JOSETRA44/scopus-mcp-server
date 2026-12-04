package auth

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type metadataTransport func(*http.Request) (*http.Response, error)

func (f metadataTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestClientMetadataDocument(t *testing.T) {
	const id = "https://client.example/oauth.json"
	const callback = "https://client.example/callback"
	const valid = `{"client_id":"` + id + `","client_name":"Client","redirect_uris":["` + callback + `"],"token_endpoint_auth_method":"none"}`
	for _, tc := range []struct {
		name   string
		body   string
		status int
		ok     bool
	}{
		{"valid", valid, 200, true},
		{"wrong client", strings.Replace(valid, "oauth.json", "other.json", 1), 200, false},
		{"wrong callback scheme", strings.Replace(valid, callback, "http://client.example/callback", 1), 200, false},
		{"confidential client", strings.Replace(valid, "none", "client_secret_post", 1), 200, false},
		{"redirect response", valid, 302, false},
		{"extra JSON", valid + "{}", 200, false},
		{"oversize", valid + strings.Repeat(" ", maxClientMetadataSize), 200, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: metadataTransport(func(req *http.Request) (*http.Response, error) {
				if req.Method != http.MethodGet || req.URL.String() != id || req.Header.Get("Accept") != "application/json" {
					t.Fatalf("unexpected metadata request: %s %s", req.Method, req.URL)
				}
				return &http.Response{
					StatusCode: tc.status,
					Header:     http.Header{"Content-Type": {"application/json; charset=utf-8"}},
					Body:       io.NopCloser(strings.NewReader(tc.body)),
				}, nil
			})}
			ci, ok := fetchClientMetadata(t.Context(), client, id)
			if ok != tc.ok {
				t.Fatalf("metadata accepted = %v, want %v", ok, tc.ok)
			}
			if ok && (ci.Name != "Client" || len(ci.RedirectURIs) != 1 || ci.RedirectURIs[0] != callback) {
				t.Fatalf("unexpected client metadata: %+v", ci)
			}
		})
	}
}

func TestClientMetadataRejectsUnsafeURLs(t *testing.T) {
	client := &http.Client{Transport: metadataTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid metadata URL reached the HTTP transport")
		return nil, nil
	})}
	for _, id := range []string{
		"http://client.example/metadata", "https://client.example/", "https://@client.example/metadata",
		"https://client.example/%2e%2e/metadata", "https://client.example/metadata#",
		"https://client.example:8443/metadata",
	} {
		if _, ok := fetchClientMetadata(t.Context(), client, id); ok {
			t.Errorf("accepted %q", id)
		}
	}
}

func TestClientMetadataRejectsNonPublicDialTargets(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:443", "10.0.0.1:443", "169.254.0.1:443", "100.64.0.1:443", "[::1]:443", "[::ffff:127.0.0.1]:443", "[fc00::1]:443"} {
		conn, err := dialClientMetadata(context.Background(), "tcp", addr)
		if conn != nil {
			conn.Close()
		}
		if err == nil || err.Error() != "client metadata host resolved to a non-public address" {
			t.Errorf("%s: expected rejection before dialing, got %v", addr, err)
		}
	}
}
