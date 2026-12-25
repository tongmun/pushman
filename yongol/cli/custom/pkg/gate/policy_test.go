package gate

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// memoryPolicies는 fileStore에 정책을 더한 시험용 store다.
type memoryPolicies struct {
	fileStore
	all map[string]repoPolicy
}

func (m memoryPolicies) policy(_ context.Context, name string) (repoPolicy, error) {
	return m.all[name], nil
}

func (m memoryPolicies) changePolicy(_ context.Context, _, name string, next repoPolicy, _ map[string]any) error {
	if m.all[name].Version != next.Version-1 {
		return errPolicyConflict
	}
	m.all[name] = next
	return nil
}

func (memoryPolicies) summaries(context.Context) (map[string]summary, error) { return nil, nil }

// useApp은 GitHub를 임시 폴더로 바꾼다. broken이 참이면 연결을 확인하지 못한다. 돌려준 수는 쓰고 있는 자격이다.
func useApp(t *testing.T, root string, broken *bool) (inUse *int) {
	t.Helper()
	host, verify, env := tokenHost, verifyRemote, appEnv
	t.Cleanup(func() { tokenHost, verifyRemote, appEnv = host, verify, env })
	tokenHost, inUse = filepath.Join(root, "hub"), new(int) // 목록의 원격(root 바로 아래)과 겹치지 않는다.
	verifyRemote = func(_ context.Context, _ string, _, _ int64) (string, error) {
		if *broken {
			return "", errors.New("연결 없음")
		}
		return "owner/app", nil
	}
	appEnv = func(context.Context, string, int64, int64, bool) ([]string, func(), error) {
		if *broken {
			return nil, nil, errors.New("연결 없음")
		}
		*inUse++
		return gitEnv(), func() { *inUse-- }, nil
	}
	return inUse
}

func TestPolicyExport(t *testing.T) {
	ctx, w, broken := context.Background(), start(t), false
	inUse := useApp(t, w.root, &broken)
	st := memoryPolicies{fileStore{w.events}, map[string]repoPolicy{}}
	openStore = func(context.Context) (store, error) { return st, nil }
	t.Cleanup(useFileStore)
	listed, linked := filepath.Join(w.root, "remote.git"), filepath.Join(w.root, "hub", "owner", "app.git")
	w.run("", "git", "init", "--quiet", "--bare", linked)
	dir := w.work("out")
	w.commit(dir, map[string]string{"LICENSE": mit, "README.md": "# out\n", "yongol/manifest.yaml": manifest("0.1.0")}, "처음")
	w.run(dir, "git", "push", w.url("team/out"), "main")
	tip := strings.TrimSpace(w.run(dir, "git", "rev-parse", "HEAD"))
	heads := func(remote string) string { return w.run(remote, "git", "for-each-ref", "--format=%(objectname)") }
	version := int64(0)
	save := func(mode string, installation, repository int64) error {
		next, err := savePolicy(ctx, "a@example.org", "team/out", mode, version, installation, repository)
		if err == nil {
			version = next
		}
		return err
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	must(save(modeInternal, 0, 0))
	if err := export(ctx, "team/out", "main", io.Discard); err == nil || !strings.Contains(err.Error(), "내부 전용") || heads(listed) != "" {
		t.Fatalf("내부 전용의 반출: %v", err)
	}
	must(save(modeManual, 0, 0))
	must(export(ctx, "team/out", "main", io.Discard))
	if heads(listed) != tip+"\n" {
		t.Fatal("목록의 원격으로 나가지 않았다")
	}

	must(save(modeManual, 7, 8))
	broken = true
	var out strings.Builder
	if err := export(ctx, "team/out", "main", &out); err == nil || !strings.Contains(out.String(), "GitHub App") || heads(linked) != "" {
		t.Fatalf("확인하지 못한 연결의 반출: %v\n%s", err, out.String())
	}
	broken = false
	must(export(ctx, "team/out", "main", io.Discard))
	if heads(linked) != tip+"\n" || *inUse != 0 {
		t.Fatalf("연결한 원격의 끝 = %q, 남은 자격 %d", heads(linked), *inUse)
	}

	// 결과를 모르는 반출이 있으면 원격은 못 바꾸지만 반출을 막을 수는 있다. 막은 뒤에도 앞선 결과를 확인한다.
	must(st.record(ctx, event{"export-started", "team/out", "refs/heads/main", "", tip, "", map[string]any{"remote": linked}}))
	if err := save(modeManual, 0, 0); !errors.Is(err, errUnsettled) {
		t.Fatalf("목록의 원격으로 바꿈: %v", err)
	}
	if err := save(modeManual, 7, 9); !errors.Is(err, errUnsettled) {
		t.Fatalf("다른 저장소로 바꿈: %v", err)
	}
	must(save(modeInternal, 0, 0))
	if err := save(modeManual, 0, 0); !errors.Is(err, errUnsettled) {
		t.Fatalf("내부 전용을 거쳐 원격을 바꿈: %v", err)
	}
	if _, err := newSettler(log.New(io.Discard, "", 0)).all(ctx); err != nil || !strings.HasSuffix(w.kinds(), "export-started,exported") || *inUse != 0 {
		t.Fatalf("내부 전용에서 앞선 결과 확인: %v, 기록 %q, 남은 자격 %d", err, w.kinds(), *inUse)
	}
	must(save(modeManual, 0, 0))
}

func TestSavePolicyInput(t *testing.T) {
	ctx, w, broken := context.Background(), start(t), false
	useApp(t, w.root, &broken)
	st := memoryPolicies{fileStore{w.events}, map[string]repoPolicy{}}
	openStore = func(context.Context) (store, error) { return st, nil }
	t.Cleanup(useFileStore)
	for _, r := range []string{"team/app", "team/out"} {
		if err := os.MkdirAll(w.bare(r), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name, mode                        string
		version, installation, repository int64
		want                              error
	}{
		{"team/out", "", 0, 0, 0, errInvalidPolicy},
		{"team/out", "auto", 0, 0, 0, errInvalidPolicy},
		{"team/out", modeInternal, 0, 7, 8, errInvalidPolicy},
		{"team/out", modeManual, 0, 7, 0, errInvalidPolicy},
		{"team/out", modeManual, 0, 0, 8, errInvalidPolicy},
		{"team/out", modeManual, 0, -7, -8, errInvalidPolicy},
		{"team/out", modeManual, -1, 0, 0, errInvalidPolicy},
		{"team/none", modeInternal, 0, 0, 0, errInvalidPolicy},
		{"team/app", modeManual, 0, 0, 0, errInvalidPolicy}, // 목록에 원격이 없다
		{"team/out", modeManual, 3, 0, 0, errPolicyConflict},
	} {
		if _, err := savePolicy(ctx, "a@example.org", tt.name, tt.mode, tt.version, tt.installation, tt.repository); !errors.Is(err, tt.want) {
			t.Errorf("%+v = %v", tt, err)
		}
	}
	if _, err := savePolicy(ctx, " ", "team/out", modeInternal, 0, 0, 0); err == nil {
		t.Error("누구인지 모르는 변경을 받았다")
	}
	broken = true
	if _, err := savePolicy(ctx, "a@example.org", "team/app", modeManual, 0, 7, 8); err == nil {
		t.Error("확인하지 못한 연결을 저장했다")
	}
	if len(st.all) != 0 {
		t.Fatalf("거절한 정책이 남았다: %+v", st.all)
	}
	broken = false
	if v, err := savePolicy(ctx, "a@example.org", "team/app", modeManual, 0, 7, 8); err != nil || v != 1 {
		t.Fatalf("연결한 정책 = %d, %v", v, err)
	}
	broken = true // 목록은 GitHub에 접속하지 않는다.
	all, err := listPolicies(ctx)
	if err != nil || len(all) != 2 {
		t.Fatalf("목록 = %v, %v", all, err)
	}
	app, out := all[0].(map[string]any), all[1].(map[string]any)
	if app["remote"] != "owner/app" || app["mode"] != modeManual || app["configured"] != false || app["version"] != int64(1) || app["installation_id"] != int64(7) || app["repository_id"] != int64(8) {
		t.Errorf("연결한 저장소 = %v", app)
	}
	if out["remote"] != "" || out["mode"] != modeManual || out["configured"] != true || out["version"] != int64(0) {
		t.Errorf("정책 없는 저장소 = %v", out)
	}
	if text, _ := json.Marshal(all); strings.Contains(string(text), w.root) {
		t.Errorf("목록에 경로가 보인다: %s", text)
	}
}

func TestPublicRemote(t *testing.T) {
	for remote, want := range map[string]string{
		"https://github.com/owner/repo.git":     "owner/repo",
		"https://github.com/owner/repo":         "owner/repo",
		"https://github.com/owner/..":           "",
		"https://github.com/owner/repo/x":       "",
		"https://github.com/owner/repo?a=b":     "",
		"https://github.com.example.org/a/b":    "",
		"https://example.org/owner/repo.git":    "",
		"/srv/git/repo.git":                     "",
		"ssh://git@internal.example.org/a/b":    "",
		"":                                      "",
		"https://github.com/owner/repo.git/../": "",
	} {
		if got := publicRemote(remote); got != want {
			t.Errorf("%q = %q", remote, got)
		}
	}
	if got := githubURL("owner/repo"); got != "https://github.com/owner/repo.git" || githubURL(got) != got || githubURL("https://example.org/a") != "" {
		t.Errorf("주소 = %q", got)
	}
}

func TestPolicyPostgres(t *testing.T) {
	b := launch(t)
	ctx, o := context.Background(), b.outlet(t, "policy")
	for _, pair := range b.env {
		if key, value, _ := strings.Cut(pair, "="); strings.HasPrefix(key, "PG") || strings.HasPrefix(key, "PUSHMAN_") {
			t.Setenv(key, value)
		}
	}
	openStore = func(ctx context.Context) (store, error) {
		conn, err := connect(ctx)
		if err != nil {
			return nil, err
		}
		return &postgres{conn}, nil
	}
	t.Cleanup(useFileStore)
	item := func() map[string]any {
		t.Helper()
		all, err := listPolicies(ctx)
		if err != nil || len(all) != 2 {
			t.Fatalf("목록 = %v, %v", all, err)
		}
		return all[1].(map[string]any)
	}
	save := func(mode string, version int64) (int64, error) {
		return savePolicy(ctx, "a@example.org", "team/policy", mode, version, 0, 0)
	}

	if got := item(); got["version"] != int64(0) || got["mode"] != modeManual || !strings.HasSuffix(got["last_push"].(string), " ready") || got["last_export"] != "" {
		t.Fatalf("정책을 저장하기 전 = %v", got)
	}
	// 같은 버전을 보고 고친 둘 가운데 하나만 저장된다.
	results := make(chan error, 2)
	for range 2 {
		go func() { _, err := save(modeInternal, 0); results <- err }()
	}
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, errPolicyConflict) {
		t.Fatalf("나란한 저장 = %v, %v", first, second)
	}
	if out, ok := o.exported(); ok || !strings.Contains(out, "내부 전용") || o.head() != "" || o.kinds() != "" {
		t.Fatalf("내부 전용의 반출: ok=%v, 기록 %q\n%s", ok, o.kinds(), out)
	}
	if v, err := save(modeManual, 1); err != nil || v != 2 {
		t.Fatalf("되돌린 정책 = %d, %v", v, err)
	}
	if out, ok := o.exported(); !ok {
		t.Fatalf("허용한 반출:\n%s", out)
	}
	if got := item(); got["version"] != int64(2) || !strings.HasSuffix(got["last_export"].(string), " exported") {
		t.Fatalf("반출한 뒤 = %v", got)
	}

	// 바꾼 기록을 남기지 못하면 정책도 바뀌지 않는다.
	if _, err := b.db.Exec(ctx, `ALTER TABLE pushman.events ADD CONSTRAINT stop CHECK (kind<>'policy-changed') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	if _, err := save(modeInternal, 2); err == nil || item()["version"] != int64(2) || item()["mode"] != modeManual {
		t.Fatalf("기록 없는 변경: %v, %v", err, item())
	}
	var count int
	var details string
	if err := b.db.QueryRow(ctx, `SELECT count(*),string_agg(detail::text,'') FROM pushman.events WHERE kind='policy-changed' AND repo='team/policy' AND pusher='a@example.org' AND at IS NOT NULL`).Scan(&count, &details); err != nil {
		t.Fatal(err)
	}
	if count != 2 || strings.Contains(details, b.root) {
		t.Fatalf("변경 이력 %d건: %s", count, details)
	}
}
