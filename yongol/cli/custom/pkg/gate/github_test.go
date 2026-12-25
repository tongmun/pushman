package gate

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/oauth2"
)

type ghMock func(*http.Request) (int, string)

func (f ghMock) RoundTrip(req *http.Request) (*http.Response, error) {
	code, body := f(req)
	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func useMockGitHub(t *testing.T, transport ghMock) {
	t.Helper()
	old, accounts := ghHTTP, ghAccounts
	client := *old
	client.Transport = transport
	ghHTTP = &client
	ghAccounts = &githubAccounts{entries: map[string]githubSession{}}
	t.Cleanup(func() { ghHTTP = old; ghAccounts = accounts })
}

func TestGitHubUserApproval(t *testing.T) {
	const admin = "operator@example.org"
	ctx := context.Background()
	for _, k := range []string{"APP_SLUG", "CLIENT_ID", "CLIENT_SECRET_FILE", "PRIVATE_KEY_FILE", "CALLBACK_URL"} {
		t.Setenv("PUSHMAN_GITHUB_"+k, "")
	}
	if cfg, _, err := ghConfig(); err != nil || cfg != nil {
		t.Fatal("optional GitHub connection required")
	}
	secret := filepath.Join(t.TempDir(), "test")
	t.Setenv("PUSHMAN_GITHUB_CLIENT_SECRET_FILE", secret)
	t.Setenv("PUSHMAN_GITHUB_PRIVATE_KEY_FILE", secret)
	if cfg, _, err := ghConfig(); err != nil || cfg != nil {
		t.Fatal("mounted paths alone enabled GitHub")
	}
	if err := os.WriteFile(secret, []byte("example"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PUSHMAN_GITHUB_APP_SLUG", "demo-app")
	t.Setenv("PUSHMAN_GITHUB_CLIENT_ID", "demo")
	t.Setenv("PUSHMAN_GITHUB_CALLBACK_URL", "http://example.org/pushman/")
	if _, _, err := ghConfig(); err == nil {
		t.Fatal("expected HTTPS")
	}
	t.Setenv("PUSHMAN_GITHUB_CALLBACK_URL", "https://example.org/pushman/")
	cfg, install, err := ghConfig()
	if err != nil || install != "https://github.com/apps/demo-app/installations/new" {
		t.Fatal("configuration")
	}
	var challenge string
	calls := 0
	useMockGitHub(t, func(req *http.Request) (int, string) {
		calls++
		if req.URL.Host != "github.com" || req.URL.Path != "/login/oauth/access_token" || req.Method != "POST" {
			t.Fatal("OAuth endpoint")
		}
		if req.FormValue("code") != "example-code" || req.FormValue("client_secret") != "example" || req.FormValue("redirect_uri") != cfg.RedirectURL || oauth2.S256ChallengeFromVerifier(req.FormValue("code_verifier")) != challenge {
			t.Fatal("OAuth/PKCE")
		}
		return 200, `{"access_token":"example-user","token_type":"bearer"}`
	})
	parsed, err := url.Parse(ghAccounts.start(admin, cfg))
	if err != nil {
		t.Fatal(err)
	}
	state := parsed.Query().Get("state")
	challenge = parsed.Query().Get("code_challenge")
	if state == "" || challenge == "" || parsed.Query().Get("code_challenge_method") != "S256" || parsed.Query().Has("client_secret") {
		t.Fatal("authorization parameters")
	}
	if ghAccounts.accept(ctx, "other@example.org", "example-code", state, cfg) == nil || ghAccounts.accept(ctx, admin, "example-code", "wrong", cfg) == nil || calls != 0 {
		t.Fatal("owner/state")
	}
	if ghAccounts.accept(ctx, admin, "example-code", state, cfg) != nil || ghAccounts.token(admin) != "example-user" {
		t.Fatal("approval")
	}
	if ghAccounts.accept(ctx, admin, "example-code", state, cfg) == nil || calls != 1 {
		t.Fatal("repeated callback")
	}
	ghAccounts.start(admin, cfg)
	if ghAccounts.token(admin) != "" {
		t.Fatal("stale user")
	}
}

func TestGitHubCatalog(t *testing.T) {
	ctx := context.Background()
	const actor = "admin@example.org"
	revoked := false
	useMockGitHub(t, func(req *http.Request) (int, string) {
		if req.Method != "GET" || req.URL.Host != "api.github.com" || req.Header.Get("Authorization") != "Bearer example-user" {
			t.Fatal("catalog request")
		}
		switch req.URL.Path {
		case "/user/installations":
			if req.URL.Query().Get("page") == "1" {
				return 200, `{"total_count":3,"installations":[{"id":2,"account":{"login":"demo","type":"User"}}]}`
			}
			return 200, `{"total_count":3,"installations":[{"id":3,"account":{"login":"org","type":"Organization"}},{"id":4,"account":{"login":"suspended","type":"Organization"},"suspended_at":"2026-12-01"}]}`
		case "/user/installations/2/repositories":
			return 200, `{"total_count":0,"repositories":[]}`
		case "/user/installations/3/repositories":
			if revoked {
				return 403, `{"message":"example-user"}`
			}
			return 200, `{"total_count":4,"repositories":[{"id":11,"full_name":"org/ok","permissions":{"push":true}},{"id":12,"full_name":"org/archived","archived":true,"permissions":{"push":true}},{"id":13,"full_name":"org/view","permissions":{"push":false}},{"id":14,"full_name":"other/wrong","permissions":{"push":true}}]}`
		}
		t.Fatal("unexpected catalog call")
		return 400, ""
	})
	ghAccounts.entries[actor] = githubSession{until: time.Now().Add(time.Minute), token: "example-user"}
	entries, err := ghCatalog(ctx, ghAccounts.token(actor))
	if err != nil || len(entries) != 2 {
		t.Fatal("catalog")
	}
	body, _ := json.Marshal(entries)
	if string(body) != `[{"account":"demo","id":2,"kind":"User","repositories":[]},{"account":"org","id":3,"kind":"Organization","repositories":[{"full_name":"org/ok","id":11}]}]` {
		t.Fatal("unexpected result")
	}
	remote, err := githubRemote(ctx, actor, 3, 11)
	if err != nil || remote != "https://github.com/org/ok.git" {
		t.Fatal("approved mapping")
	}
	for _, id := range []int64{12, 13, 14} {
		if _, err := githubRemote(ctx, actor, 3, id); err == nil {
			t.Fatal("unexpected mapping")
		}
	}
	revoked = true
	if _, err := githubRemote(ctx, actor, 3, 11); err == nil || strings.Contains(err.Error(), "example-user") {
		t.Fatal("revoked approval")
	}
}

func TestGitHubInstallation(t *testing.T) {
	ctx := context.Background()
	const remote = "https://github.com/org/demo.git"
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "example")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PUSHMAN_GITHUB_PRIVATE_KEY_FILE", path)
	t.Setenv("PUSHMAN_GITHUB_CLIENT_ID", "demo")
	changed := false
	permission := "write"
	useMockGitHub(t, func(req *http.Request) (int, string) {
		if req.URL.Host != "api.github.com" {
			t.Fatal("unexpected host")
		}
		switch req.URL.Path {
		case "/app/installations/3/access_tokens":
			token, err := jwt.Parse(strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "), func(*jwt.Token) (any, error) { return &key.PublicKey, nil }, jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer("demo"), jwt.WithExpirationRequired())
			if err != nil || !token.Valid {
				t.Fatal("assertion")
			}
			raw, _ := io.ReadAll(req.Body)
			if req.Method != "POST" || string(raw) != fmt.Sprintf(`{"permissions":{"contents":"%s"},"repository_ids":[11]}`, permission) {
				t.Fatal("scope")
			}
			return 201, fmt.Sprintf(`{"token":"example-installation","expires_at":%q,"permissions":{"contents":"%s"}}`, time.Now().Add(time.Hour).Format(time.RFC3339), permission)
		case "/installation/repositories":
			if req.Header.Get("Authorization") != "Bearer example-installation" {
				t.Fatal("installation auth")
			}
			if changed {
				return 200, `{"total_count":1,"repositories":[{"id":11,"full_name":"org/moved"}]}`
			}
			return 200, `{"total_count":1,"repositories":[{"id":11,"full_name":"org/demo"}]}`
		}
		t.Fatal("unexpected endpoint")
		return 400, ""
	})
	env, done, err := githubExportEnv(ctx, remote, 3, 11, true)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if strings.Contains(strings.Join(env, "\n"), "example-installation") {
		t.Fatal("credential in environment")
	}
	read := func(target string) bool {
		c := exec.Command("git", "credential", "fill")
		c.Dir = t.TempDir()
		c.Env = env
		c.Stdin = strings.NewReader("url=" + target + "\n\n")
		out, err := c.Output()
		return err == nil && strings.Contains(string(out), "password=example-installation\n")
	}
	if !read(remote) || !read(remote) || read("https://github.com/org/other.git") {
		t.Fatal("git credential isolation")
	}
	done()
	if read(remote) {
		t.Fatal("credential retained")
	}
	permission = "read"
	if _, err := ghInstallationToken(ctx, remote, 3, 11, false); err != nil {
		t.Fatal("읽기 전용 확인", err)
	}
	permission = "write"
	changed = true
	if _, err := ghInstallationToken(ctx, remote, 3, 11, true); err == nil {
		t.Fatal("renamed repository")
	}
}
