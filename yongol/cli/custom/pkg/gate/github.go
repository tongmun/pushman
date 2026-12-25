package gate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	tm "github.com/tangine/tangine/go/pkg/tangine"
	service "github.com/tangine/tangstd/go/pkg/errors"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/github"
)

// GitHub 연결은 선택 사항이다. 웹에서 설치 대상을 고르는 동안만 사용자
// 자격을 보관한다. 명시적으로 내보낼 때는 사용자 토큰을 쓰지 않는다.
var (
	ghSlug        = regexp.MustCompile("^[a-z0-9][a-z0-9-]*$")
	ghHTTP        = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ghUnavailable = errors.New("GitHub 앱 설정과 승인 범위를 확인하세요")
	ghAccounts    = &githubAccounts{entries: make(map[string]githubSession)}
)

func ghConfig() (*oauth2.Config, string, error) {
	slug, id := os.Getenv("PUSHMAN_GITHUB_APP_SLUG"), os.Getenv("PUSHMAN_GITHUB_CLIENT_ID")
	callback := os.Getenv("PUSHMAN_GITHUB_CALLBACK_URL")
	secret, key := os.Getenv("PUSHMAN_GITHUB_CLIENT_SECRET_FILE"), os.Getenv("PUSHMAN_GITHUB_PRIVATE_KEY_FILE")
	if slug == "" && id == "" && callback == "" {
		return nil, "", nil
	}
	u, err := url.Parse(callback)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || callback != "https://"+u.Host+"/pushman/" || u.User != nil || !ghSlug.MatchString(slug) || id == "" || secret == "" || key == "" {
		return nil, "", ghUnavailable
	}
	ep := github.Endpoint
	ep.AuthStyle = oauth2.AuthStyleInParams
	return &oauth2.Config{ClientID: id, RedirectURL: callback, Endpoint: ep}, "https://github.com/apps/" + slug + "/installations/new", nil
}

type githubSession struct {
	state, verifier, token string
	until                  time.Time
}
type githubAccounts struct {
	sync.Mutex
	entries map[string]githubSession
}

// 인증을 다시 시작하면 이전 승인 코드와 목록은 사용할 수 없다.
func (a *githubAccounts) start(email string, cfg *oauth2.Config) string {
	s := githubSession{state: oauth2.GenerateVerifier(), verifier: oauth2.GenerateVerifier(), until: time.Now().Add(10 * time.Minute)}
	a.Lock()
	defer a.Unlock()
	a.entries[email] = s
	time.AfterFunc(time.Until(s.until), func() {
		a.Lock()
		defer a.Unlock()
		if a.entries[email].until == s.until {
			delete(a.entries, email)
		}
	})
	return cfg.AuthCodeURL(s.state, oauth2.S256ChallengeOption(s.verifier))
}

func (a *githubAccounts) accept(ctx context.Context, email, code, state string, cfg *oauth2.Config) error {
	a.Lock()
	s := a.entries[email]
	if state == "" || state != s.state || code == "" || len(code) > 512 || !time.Now().Before(s.until) {
		a.Unlock()
		return ghUnavailable
	}
	// 네트워크 왕복 전에 state를 소비해 중복 콜백을 막는다.
	a.entries[email] = githubSession{until: s.until}
	a.Unlock()
	data, err := os.ReadFile(os.Getenv("PUSHMAN_GITHUB_CLIENT_SECRET_FILE"))
	if err != nil || len(bytes.TrimSpace(data)) == 0 {
		return ghUnavailable
	}
	cfg.ClientSecret = strings.TrimSpace(string(data))
	tok, err := cfg.Exchange(context.WithValue(ctx, oauth2.HTTPClient, ghHTTP), code, oauth2.VerifierOption(s.verifier))
	if err != nil || !tok.Valid() {
		return ghUnavailable
	}
	a.Lock()
	defer a.Unlock()
	if a.entries[email].until != s.until || !time.Now().Before(s.until) {
		return ghUnavailable
	}
	a.entries[email] = githubSession{until: s.until, token: tok.AccessToken}
	return nil
}

func (a *githubAccounts) token(email string) string {
	a.Lock()
	defer a.Unlock()
	s := a.entries[email]
	if !time.Now().Before(s.until) {
		return ""
	}
	return s.token
}

// GitHub 응답과 주소를 그대로 오류에 싣지 않는다. 페이지를 따라갈 때도
// 외부에서 받은 URL을 사용하지 않고 GitHub API의 정해진 경로만 요청한다.
func ghAPI(ctx context.Context, token, path string, body []byte, out any) error {
	method := http.MethodGet
	if body != nil {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://api.github.com"+path, bytes.NewReader(body))
	if err != nil || token == "" {
		return ghUnavailable
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2026-03-10")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := ghHTTP.Do(req)
	if err != nil {
		return ghUnavailable
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusCreated {
		return ghUnavailable
	}
	const limit = 4 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(data) > limit || json.Unmarshal(data, out) != nil {
		return ghUnavailable
	}
	return nil
}

type ghInstallation struct {
	ID      int64 `json:"id"`
	Account struct {
		Login string `json:"login"`
		Kind  string `json:"type"`
	} `json:"account"`
	Suspended *string `json:"suspended_at"`
}

type ghRepository struct {
	ID          int64  `json:"id"`
	FullName    string `json:"full_name"`
	Archived    bool   `json:"archived"`
	Disabled    bool   `json:"disabled"`
	Permissions struct {
		Push bool `json:"push"`
	} `json:"permissions"`
}

func ghPages[T any](ctx context.Context, token, path string, read func([]byte) ([]T, int, error)) ([]T, error) {
	var all []T
	for page := 1; page <= 100; page++ {
		var data json.RawMessage
		if err := ghAPI(ctx, token, fmt.Sprintf("%s?per_page=100&page=%d", path, page), nil, &data); err != nil {
			return nil, err
		}
		batch, total, err := read(data)
		if err != nil || len(batch) > 100 || total < 0 || total > 10000 {
			return nil, ghUnavailable
		}
		all = append(all, batch...)
		if len(all) == total {
			return all, nil
		}
		if len(batch) == 0 || len(all) > total {
			return nil, ghUnavailable
		}
	}
	return nil, ghUnavailable
}

func ghInstallations(ctx context.Context, token string) ([]ghInstallation, error) {
	return ghPages(ctx, token, "/user/installations", func(data []byte) ([]ghInstallation, int, error) {
		var v struct {
			Total int              `json:"total_count"`
			Items []ghInstallation `json:"installations"`
		}
		err := json.Unmarshal(data, &v)
		return v.Items, v.Total, err
	})
}

func ghRepositories(ctx context.Context, token string, i ghInstallation) ([]ghRepository, error) {
	path := fmt.Sprintf("/user/installations/%d/repositories", i.ID)
	return ghPages(ctx, token, path, func(data []byte) ([]ghRepository, int, error) {
		var v struct {
			Total int            `json:"total_count"`
			Items []ghRepository `json:"repositories"`
		}
		err := json.Unmarshal(data, &v)
		return v.Items, v.Total, err
	})
}

func (i ghInstallation) visible() bool {
	return i.ID > 0 && i.Suspended == nil && (i.Account.Kind == "Organization" || i.Account.Kind == "User") && i.Account.Login != ""
}

func (r ghRepository) allowed(i ghInstallation) bool {
	return r.ID > 0 && publicRemote("https://github.com/"+r.FullName+".git") == r.FullName && strings.HasPrefix(r.FullName, i.Account.Login+"/") && !r.Archived && !r.Disabled && r.Permissions.Push
}

func ghCatalog(ctx context.Context, token string) ([]any, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	list, err := ghInstallations(ctx, token)
	if err != nil {
		return nil, err
	}
	result := []any{}
	for _, i := range list {
		if !i.visible() {
			continue
		}
		repos, err := ghRepositories(ctx, token, i)
		if err != nil {
			return nil, err
		}
		entries := []any{}
		for _, r := range repos {
			if r.allowed(i) {
				entries = append(entries, map[string]any{"id": r.ID, "full_name": r.FullName})
			}
		}
		result = append(result, map[string]any{"id": i.ID, "account": i.Account.Login, "kind": i.Account.Kind, "repositories": entries})
	}
	return result, nil
}

// 연결할 때마다 사용자에게 허용된 설치와 저장소를 다시 조회한다.
// 브라우저가 올린 URL이나 설치 완료 주소의 installation_id는 신뢰하지 않는다.
func githubRemote(ctx context.Context, email string, installationID, repositoryID int64) (string, error) {
	token := ghAccounts.token(email)
	if token == "" || installationID <= 0 || repositoryID <= 0 {
		return "", ghUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	list, err := ghInstallations(ctx, token)
	if err != nil {
		return "", err
	}
	for _, i := range list {
		if i.ID != installationID || !i.visible() {
			continue
		}
		repos, err := ghRepositories(ctx, token, i)
		if err != nil {
			return "", err
		}
		for _, r := range repos {
			if r.ID == repositoryID && r.allowed(i) && token == ghAccounts.token(email) {
				return "https://github.com/" + r.FullName + ".git", nil
			}
		}
	}
	return "", ghUnavailable
}

func ghInput(c tm.Context, b tm.Backing, name string) string {
	v, _ := b.Get(c, name)
	if p, ok := v.(*string); ok && p != nil {
		return *p
	}
	s, _ := v.(string)
	return s
}

func ghOutput(c tm.Context, b tm.Backing, values map[string]any) error {
	for k, v := range values {
		if err := b.Set(c, k, v); err != nil {
			return err
		}
	}
	return nil
}

func ghFailure() error {
	return service.New(http.StatusServiceUnavailable, "github_unavailable", ghUnavailable.Error())
}

func GitHubList(c tm.Context, b tm.Backing) error {
	cfg, install, err := ghConfig()
	if err != nil {
		return ghFailure()
	}
	token := ghAccounts.token(ghInput(c, b, "email"))
	entries := []any{}
	connected := cfg != nil && token != ""
	if connected {
		entries, err = ghCatalog(tm.GoContext(c), token)
		if err != nil {
			return ghFailure()
		}
	}
	return ghOutput(c, b, map[string]any{"enabled": cfg != nil, "install-url": install, "connected": connected, "installations": entries})
}

func GitHubStart(c tm.Context, b tm.Backing) error {
	cfg, _, err := ghConfig()
	email := ghInput(c, b, "email")
	if err != nil || cfg == nil || email == "" {
		return ghFailure()
	}
	return b.Set(c, "authorize-url", ghAccounts.start(email, cfg))
}

func GitHubCallback(c tm.Context, b tm.Backing) error {
	cfg, _, err := ghConfig()
	email := ghInput(c, b, "email")
	if err != nil || cfg == nil || email == "" {
		return ghFailure()
	}
	if ghAccounts.accept(tm.GoContext(c), email, ghInput(c, b, "code"), ghInput(c, b, "state"), cfg) != nil {
		return service.New(http.StatusForbidden, "github_denied", "GitHub 연결을 다시 승인하세요")
	}
	return b.Set(c, "connected", true)
}
