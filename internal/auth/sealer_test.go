package auth

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/JOSETRA44/scopus-mcp-server/internal/domain"
)

func ring(t *testing.T, ids ...string) *Keyring {
	t.Helper()
	var keys []Key
	for _, id := range ids {
		keys = append(keys, Key{ID: id, Key: DeriveKey([]byte("secret-secret-secret-secret-1234"), id)})
	}
	k, err := NewKeyring(keys)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestSealOpenRoundTripAndSecrecy(t *testing.T) {
	k := ring(t, "a")
	creds := domain.Credentials{APIKey: "very-secret-key"}
	tok, _, err := k.Seal("access", creds, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(tok, "very-secret-key") {
		t.Fatal("token must not contain the key in clear")
	}
	var got domain.Credentials
	if _, err := k.Open("access", tok, &got); err != nil || got != creds {
		t.Fatalf("open: %v %+v", err, got)
	}
}

func TestPurposeBindingTamperingAndExpiry(t *testing.T) {
	k := ring(t, "a")
	tok, _, _ := k.Seal("refresh", map[string]string{"x": "y"}, time.Hour)
	var v map[string]string
	if _, err := k.Open("access", tok, &v); !errors.Is(err, ErrInvalidToken) {
		t.Fatal("a refresh token must not open as an access token")
	}
	b := []byte(tok)
	b[len(b)-3] ^= 1
	if _, err := k.Open("refresh", string(b), &v); !errors.Is(err, ErrInvalidToken) {
		t.Fatal("tampered token must fail")
	}
	now := time.Now()
	k.now = func() time.Time { return now }
	short, _, _ := k.Seal("code", 1, time.Minute)
	k.now = func() time.Time { return now.Add(2 * time.Minute) }
	var n int
	if _, err := k.Open("code", short, &n); !errors.Is(err, ErrInvalidToken) {
		t.Fatal("expired token must fail")
	}
}

func TestKeyRotation(t *testing.T) {
	old := ring(t, "old")
	tok, _, _ := old.Seal("access", 42, time.Hour)
	rotated := ring(t, "new", "old")
	var n int
	if _, err := rotated.Open("access", tok, &n); err != nil || n != 42 {
		t.Fatal("tokens sealed with a retired key must open during rotation")
	}
	fresh, _, _ := rotated.Seal("access", 1, time.Hour)
	if !strings.HasPrefix(fresh, "v1.new.") {
		t.Fatal("new tokens must use the newest key")
	}
	if _, err := ring(t, "new").Open("access", tok, &n); !errors.Is(err, ErrInvalidToken) {
		t.Fatal("removing a key must revoke its tokens")
	}
}

func TestPKCE(t *testing.T) {
	v := strings.Repeat("a", 43)
	if verifyPKCE(v, "wrong") || verifyPKCE("short", "x") {
		t.Fatal("pkce must fail")
	}
}

func TestRedirectURIRules(t *testing.T) {
	ok := []string{"https://claude.ai/api/mcp/auth_callback", "http://localhost:3000/cb", "http://127.0.0.1/cb", "cursor://anysphere.cursor-retrieval/oauth"}
	bad := []string{"http://evil.example/cb", "javascript:alert(1)", "https://x.example/cb#frag", "relative/path", "https:///nohost"}
	for _, u := range ok {
		if err := checkRedirectURI(u); err != nil {
			t.Errorf("%s should be allowed: %v", u, err)
		}
	}
	for _, u := range bad {
		if checkRedirectURI(u) == nil {
			t.Errorf("%s should be rejected", u)
		}
	}
}
