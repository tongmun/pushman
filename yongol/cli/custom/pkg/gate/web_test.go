package gate

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestManagerAccess(t *testing.T) {
	const admin = "operator@example.test"
	t.Setenv("PUSHMAN_ADMIN_EMAILS", "")
	if webAdmin(admin) {
		t.Fatal("명단이 비었는데 열림")
	}
	t.Setenv("PUSHMAN_ADMIN_EMAILS", admin)
	if !webAdmin(admin) || webAdmin("other@example.test") {
		t.Fatal("관리자 구분 실패")
	}
	h := http.Header{}
	h.Add("X-Tongmun-Email", admin)
	h.Add("X-Tongmun-Email", admin)
	if webIdentity(h) != "" {
		t.Fatal("중복 신원 허용")
	}
	r, _ := http.NewRequest("GET", "https://tm.example.test/pushman/", nil)
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	r.Header.Set("Sec-Fetch-Dest", "document")
	if !webOrigin(r) {
		t.Fatal("GitHub 복귀 거절")
	}
	r.URL.Path = "/api/pushman/repos"
	if webOrigin(r) {
		t.Fatal("외부에서 API 열람 허용")
	}
	if !strings.Contains(managePage, `class="brand"`) || !strings.Contains(managePage, "--ink:") || !strings.Contains(managePage, "<style>") || !strings.Contains(managePage, "<script>") {
		t.Fatal("통문 홈, 공통 스타일 또는 스크립트 누락")
	}
	if strings.Contains(managePage, "TONGMUN_") || !strings.Contains(managePage, `href="data:image/png;base64,`) {
		t.Fatal("공통 UI 렌더링")
	}
	if !strings.Contains(manageCSP, "; img-src data:;") || !strings.Contains(manageCSP, webHash("style")) || !strings.Contains(manageCSP, webHash("script")) {
		t.Fatal("관리 화면 CSP")
	}
}

// 실제 용골 서버와 임시 PG만 쓴다. GitHub에는 연결하지 않는다.
func TestManagerServer(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	l.Close()
	_, port, _ := net.SplitHostPort(address)
	const admin = "operator@example.test"
	b := launchWith(t, "BACKEND_HTTP_PORT="+port, "PUSHMAN_ADMIN_EMAILS="+admin)
	c := &http.Client{Timeout: 5 * time.Second}
	defer c.CloseIdleConnections()
	call := func(path, method, email, origin, payload string, want int) string {
		t.Helper()
		r, err := http.NewRequest(method, "http://"+address+path, strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		r.Host = "tm.example.test"
		if email != "" {
			r.Header.Set("X-Tongmun-Email", email)
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if payload != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		res, err := c.Do(r)
		if err != nil {
			t.Fatalf("%v\n%s", err, b.log)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want {
			t.Fatalf("%s %s = %d want %d %.256s %v", method, path, res.StatusCode, want, body, err)
		}
		if want == 200 && res.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("cache %s", path)
		}
		if want == 200 && strings.HasPrefix(path, "/pushman/") && res.Header.Get("Content-Security-Policy") != manageCSP {
			t.Fatal("CSP")
		}
		return string(body)
	}
	call("/api/pushman/repos", "GET", "", "", "", 401)
	call("/api/pushman/repos", "GET", "other@example.test", "", "", 403)
	if body := call("/pushman/?code=opaque-code&state=opaque-state", "GET", admin, "", "", 200); body != managePage || strings.Contains(body, "opaque-code") {
		t.Fatal("관리 화면 응답")
	}
	if body := call("/api/pushman/github", "GET", admin, "", "", 200); !strings.Contains(body, "\"enabled\":false") {
		t.Fatal(body)
	}
	o := b.outlet(t, "demo")
	const path = "/api/pushman/policy"
	const origin = "https://tm.example.test"
	const payload = `{"name":"team/demo","mode":"internal","version":0,"installation_id":0,"repository_id":0}`
	call(path, "PUT", admin, "", payload, 403)
	call(path, "PUT", admin, "https://other.example.test", payload, 403)
	call(path, "PUT", admin, origin, `{"name":"team/demo","mode":"manual","version":0,"installation_id":1,"repository_id":1}`, 422)
	call(path, "PUT", admin, origin, payload, 200)
	call(path, "PUT", admin, origin, payload, 409)
	if _, ok := o.exported(); ok {
		t.Fatal("내부 전용 반출")
	}
	var recorded string
	if err := b.db.QueryRow(context.Background(), "SELECT pusher FROM pushman.events WHERE kind='policy-changed'").Scan(&recorded); err != nil || recorded != admin {
		t.Fatalf("정책 기록 %s %v", recorded, err)
	}
	body := call("/api/pushman/repos", "GET", admin, "", "", 200)
	var result struct {
		Repos []struct {
			Name, Mode string
			Version    int64
		}
	}
	if json.Unmarshal([]byte(body), &result) != nil || len(result.Repos) != 2 || result.Repos[1].Mode != "internal" || result.Repos[1].Version != 1 || strings.Contains(body, b.root) {
		t.Fatalf("저장소 요약 %s", body)
	}
	call(path, "PUT", admin, origin, `{"name":"team/demo","mode":"manual","version":1,"installation_id":0,"repository_id":0}`, 200)
	if out, ok := o.exported(); !ok {
		t.Fatalf("승인 후 명시적 반출 %s", out)
	}
	// 실계정 없이 인가 URL 생성과 승인 상태 불일치 거부까지 확인한다.
	b.kill(b.serve)
	b.env = append(b.env, "PUSHMAN_GITHUB_APP_SLUG=demo", "PUSHMAN_GITHUB_CLIENT_ID=demo", "PUSHMAN_GITHUB_CALLBACK_URL="+origin+"/pushman/", "PUSHMAN_GITHUB_CLIENT_SECRET_FILE=unused", "PUSHMAN_GITHUB_PRIVATE_KEY_FILE=unused")
	b.up()
	auth := call("/api/pushman/github/start", "POST", admin, origin, "{}", 200)
	if !strings.Contains(auth, "\"authorize_url\":\"https://github.com/login/oauth/authorize?") {
		t.Fatal("인가 URL 형식")
	}
	call("/api/pushman/github/callback", "POST", admin, origin, `{"code":"sample","state":"unrelated"}`, 403)
}
