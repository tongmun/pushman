package gate

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"errors"
	"net/http"
	"net/mail"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	tm "github.com/tangine/tangine/go/pkg/tangine"
	service "github.com/tangine/tangstd/go/pkg/errors"
	"github.com/tongmun/tongmun/go/pkg/ui"
)

//go:embed page.html
var manageTemplate string

var managePage = ui.Render(manageTemplate)

func webHash(tag string) string {
	_, rest, _ := strings.Cut(managePage, "<"+tag+">")
	body, _, _ := strings.Cut(rest, "</"+tag+">")
	sum := sha256.Sum256([]byte(body))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}

var manageCSP = "default-src 'none'; script-src " + webHash("script") + "; style-src " + webHash("style") + "; img-src data:; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// WebEnabled는 기존 SSH 전용 설치에서 HTTP 포트를 열지 않도록 관리 명단의 유무를 읽는다.
func WebEnabled(tm.Context, tm.Backing) (float64, any) {
	if strings.TrimSpace(os.Getenv("PUSHMAN_ADMIN_EMAILS")) != "" {
		return 1, nil
	}
	return -1, nil
}

// 관리자 명단은 통문의 서비스 접근 허가에 더해 적용한다.
func webIdentity(h http.Header) string {
	list := h.Values("X-Tongmun-Email")
	if len(list) != 1 {
		return ""
	}
	s := list[0]
	if s == "" || strings.ToLower(s) != s || strings.ContainsAny(s, " \t\r\n,;\"<>") {
		return ""
	}
	a, err := mail.ParseAddress(s)
	if err != nil || a.Address != s {
		return ""
	}
	return s
}

func webAdmin(email string) bool {
	for _, entry := range strings.Split(os.Getenv("PUSHMAN_ADMIN_EMAILS"), ",") {
		if email != "" && strings.TrimSpace(entry) == email {
			return true
		}
	}
	return false
}

func webOrigin(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	if len(origins) > 1 || len(origins) == 1 && !strings.EqualFold(origins[0], "https://"+r.Host) {
		return false
	}
	site := r.Header.Get("Sec-Fetch-Site")
	if r.Method != http.MethodGet {
		return len(origins) == 1 && (site == "" || site == "same-origin")
	}
	if site == "" || site == "same-origin" || site == "none" {
		return true
	}
	return r.URL.Path == "/pushman/" && r.Header.Get("Sec-Fetch-Mode") == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document"
}

// Admit은 통문에서 확인한 관리자와 요청 출처를 대조한다. 신원 헤더는 통문 파드만 전달하도록 격리한다.
func Admit(c tm.Context, b tm.Backing) error {
	gc, _ := tm.GoContext(c).Value(gin.ContextKey).(*gin.Context)
	if gc == nil {
		return errors.New("HTTP 요청이 없습니다")
	}
	gc.Header("Cache-Control", "no-store")
	gc.Header("Referrer-Policy", "no-referrer")
	gc.Header("X-Content-Type-Options", "nosniff")
	email := webIdentity(gc.Request.Header)
	given, err := tm.Arg[string](c, b, "email")
	if email == "" || err != nil || email != given {
		return service.New(401, "unauthorized", "통문 신원을 확인하세요")
	}
	if !webAdmin(email) || !webOrigin(gc.Request) {
		return service.New(403, "forbidden", "저장소 관리가 허용되지 않았습니다")
	}
	return b.Set(c, "email", email)
}

// Page는 OAuth 승인 결과를 화면에 반사하지 않는다. 브라우저가 쿼리를 제거하고 코드와 상태를 전송한다.
func Page(c tm.Context, b tm.Backing) error {
	for _, key := range []string{"code", "state", "error", "error-description", "error-uri"} {
		v, _ := b.Get(c, key)
		s, _ := v.(string)
		if strings.ContainsAny(s, "\r\n\x00") {
			return webBadInput()
		}
	}
	if err := b.Set(c, "content", managePage); err != nil {
		return err
	}
	return b.Set(c, "policy", manageCSP)
}

func webBadInput() error { return service.New(400, "invalid", "입력을 확인하세요") }

func ListRepos(c tm.Context, b tm.Backing) error {
	ctx, cancel := context.WithTimeout(tm.GoContext(c), 12*time.Second)
	defer cancel()
	repos, err := listPolicies(ctx)
	if err != nil {
		return service.New(503, "unavailable", "저장소 목록을 읽지 못했습니다")
	}
	if repos == nil {
		repos = []any{}
	}
	return b.Set(c, "repos", repos)
}

func SavePolicy(c tm.Context, b tm.Backing) error {
	email, e1 := tm.Arg[string](c, b, "email")
	name, e2 := tm.Arg[string](c, b, "name")
	mode, e3 := tm.Arg[string](c, b, "mode")
	version, e4 := tm.Arg[int64](c, b, "version")
	install, e5 := tm.Arg[int64](c, b, "installation-id")
	repo, e6 := tm.Arg[int64](c, b, "repository-id")
	if errors.Join(e1, e2, e3, e4, e5, e6) != nil || !validName(name) || version < 0 || install < 0 || repo < 0 {
		return webBadInput()
	}
	ctx, cancel := context.WithTimeout(tm.GoContext(c), 20*time.Second)
	defer cancel()
	revision, err := savePolicy(ctx, email, name, mode, version, install, repo)
	switch {
	case errors.Is(err, errInvalidPolicy), errors.Is(err, errUnlisted):
		return webBadInput()
	case errors.Is(err, errUnsettled):
		return service.New(409, "unsettled", "이전 반출 결과 확인이 필요합니다")
	case errors.Is(err, errNoApp):
		return service.New(422, "github_unavailable", "GitHub 계정 연결과 저장소 권한을 다시 확인하세요")
	case errors.Is(err, errPolicyConflict):
		return service.New(409, "conflict", "방침이 바뀌었거나 반출 중입니다. 다시 확인하세요")
	case err != nil:
		return service.New(503, "unavailable", "방침을 저장하지 못했습니다")
	}
	return b.Set(c, "version", revision)
}
