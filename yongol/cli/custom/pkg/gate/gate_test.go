package gate

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tm "github.com/tangine/tangine/go/pkg/tangine"
	"golang.org/x/crypto/ssh"
	"pushman/internal/tangdown/cli/services/policy"
	"pushman/pkg/secretscan"
)

// fileStore는 시험용 기록이다. 한 줄에 기록 하나를 JSON으로 적는다.
type fileStore struct{ path string }

func (f fileStore) record(_ context.Context, e event) error {
	data, _ := json.Marshal(e)
	file, err := os.OpenFile(f.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = file.Write(append(data, '\n'))
	return err
}
func (fileStore) close() {}

// unfinished는 끝이 적히지 않은 내보내기를 읽는다. 시작한 지 오래된 것으로 본다.
func (f fileStore) unfinished(context.Context) ([]started, error) {
	data, _ := os.ReadFile(f.path)
	open := map[string]started{}
	for i, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var e event
		json.Unmarshal([]byte(line), &e)
		key := fmt.Sprint(e.Repo, e.Ref, e.New, e.Detail["remote"])
		switch reason := e.Detail["reason"]; {
		case e.Kind == "export-started":
			open[key] = started{int64(i), time.Hour, e}
		case e.Kind == "exported", e.Kind == "export-refused" && reason == reasonDiverged, e.Kind == "export-failed" && reason != reasonNoToken:
			delete(open, key)
		}
	}
	var out []started
	for _, s := range open {
		out = append(out, s)
	}
	return out, nil
}

func useFileStore() {
	openStore = func(context.Context) (store, error) {
		path := os.Getenv("PUSHMAN_TEST_EVENTS")
		if path == "" {
			return nil, fmt.Errorf("기록할 곳 없음")
		}
		return fileStore{path}, nil
	}
}

// 훅은 시험 실행 파일 자신이다. Git이 "hook <이름>"으로 부르면 시험 대신 훅을 돈다.
func TestMain(m *testing.M) {
	useFileStore()
	if len(os.Args) == 3 && os.Args[1] == "hook" {
		if err := runHook(context.Background(), os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func join(parts ...string) string { return strings.Join(parts, "") }

func random(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// keyFile은 새 ed25519 키를 파일로 쓰고 공개 키 한 줄을 돌려준다.
func keyFile(t *testing.T, path, comment string) string {
	t.Helper()
	pub, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(private, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))) + " " + comment + "\n"
}

type world struct {
	t                         *testing.T
	root, port, events, repos string
}

// start는 임시 폴더에 PushMan을 띄운다. 저장소 목록에는 team/app과, 내보낼 원격이 있는 team/out이 있다.
func start(t *testing.T) *world {
	t.Helper()
	for _, tool := range []string{"git", "ssh"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + "이 없어 건너뜀")
		}
	}
	w := &world{t: t, root: t.TempDir()}
	w.events, w.repos = filepath.Join(w.root, "events.jsonl"), filepath.Join(w.root, "repos")
	w.run("", "git", "init", "--quiet", "--bare", filepath.Join(w.root, "remote.git"))
	if err := os.WriteFile(w.repos, []byte("# 시험\nteam/app\nteam/out "+filepath.Join(w.root, "remote.git")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PUSHMAN_DATA", filepath.Join(w.root, "data"))
	t.Setenv("PUSHMAN_REPOS", w.repos)
	t.Setenv("PUSHMAN_TEST_EVENTS", w.events)
	t.Setenv("PUSHMAN_REPO", "")
	keyFile(t, filepath.Join(w.root, "host"), "")
	line := keyFile(t, filepath.Join(w.root, "known"), "시험 프론티어")
	keyFile(t, filepath.Join(w.root, "stranger"), "")
	if err := os.WriteFile(filepath.Join(w.root, "authorized_keys"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	srv, err := newServer(filepath.Join(w.root, "host"), filepath.Join(w.root, "authorized_keys"), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, w.port, _ = net.SplitHostPort(l.Addr().String())
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go srv.serve(ctx, l)
	return w
}

func (w *world) sshCommand(key string) string {
	return "ssh -F /dev/null -i " + filepath.Join(w.root, key) + " -o IdentitiesOnly=yes -o IdentityAgent=none -o BatchMode=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR"
}

func (w *world) url(name string) string { return "ssh://git@127.0.0.1:" + w.port + "/" + name + ".git" }

// try는 dir에서 명령을 돌려 출력과 성공 여부를 돌려준다.
func (w *world) try(dir, key string, args ...string) (string, bool) {
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_SSH_COMMAND="+w.sshCommand(key),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.org", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.org", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	return string(out), err == nil
}

func (w *world) run(dir string, args ...string) string {
	w.t.Helper()
	out, ok := w.try(dir, "known", args...)
	if !ok {
		w.t.Fatalf("%v 실패:\n%s", args, out)
	}
	return out
}

// work는 새 작업본을 만든다.
func (w *world) work(name string) string {
	dir := filepath.Join(w.root, "work-"+name+"-"+random(w.t)[:6])
	w.run("", "git", "init", "--quiet", "--initial-branch=main", dir)
	return dir
}

func (w *world) commit(dir string, files map[string]string, message string) {
	w.t.Helper()
	for name, text := range files {
		path := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			w.t.Fatal(err)
		}
	}
	w.run(dir, "git", "add", "-A")
	w.run(dir, "git", "commit", "--quiet", "--allow-empty", "-m", message)
}

func (w *world) kinds() string {
	file, err := os.Open(w.events)
	if err != nil {
		return ""
	}
	defer file.Close()
	var kinds []string
	sc := bufio.NewScanner(file)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var e event
		json.Unmarshal(sc.Bytes(), &e)
		kinds = append(kinds, e.Kind)
	}
	return strings.Join(kinds, ",")
}

func (w *world) bare(name string) string {
	return filepath.Join(w.root, "data", "repos", filepath.FromSlash(name)+".git")
}

const mit = "MIT License\n\nCopyright (c) 2026 Example\n"

func manifest(v string) string {
	return "apiVersion: yongol/v1\nkind: Project\nmetadata:\n  name: \"app\"\n  version: \"" + v + "\"\n"
}

func TestIncomingGate(t *testing.T) {
	w := start(t)
	word, fake := join("pass", "word"), join("Zx9", random(t))
	dir := w.work("app")

	// 중간 커밋에 넣었다가 다음 커밋에서 뺀 비밀도 걸린다.
	w.commit(dir, map[string]string{"a.txt": "첫 줄\n"}, "처음")
	w.commit(dir, map[string]string{"conf/app.go": join("package conf\n\nvar ", word, ` = "`, fake, "\"\n")}, "설정")
	w.commit(dir, map[string]string{"conf/app.go": "package conf\n"}, "값을 뺌")
	out, ok := w.try(dir, "known", "git", "push", w.url("team/app"), "main")
	if ok || !strings.Contains(out, "비밀로 보이는 값이 있습니다") || !strings.Contains(out, "conf/app.go:3") || !strings.Contains(out, "password-value") {
		t.Fatalf("비밀이 든 푸시: ok=%v\n%s", ok, out)
	}
	if strings.Contains(out, fake) {
		t.Fatalf("거절 출력에 값이 보인다:\n%s", out)
	}
	if got := w.run(w.bare("team/app"), "git", "count-objects", "-v"); !strings.Contains(got, "count: 0\n") || !strings.Contains(got, "in-pack: 0\n") {
		t.Fatalf("거절한 푸시의 객체가 남았다:\n%s", got)
	}
	if got := w.run(w.bare("team/app"), "git", "for-each-ref"); got != "" {
		t.Fatalf("거절한 푸시의 가지가 남았다: %s", got)
	}
	if left, _ := filepath.Glob(filepath.Join(w.bare("team/app"), "objects", "tmp_objdir*")); len(left) != 0 {
		t.Fatalf("격리 폴더가 남았다: %v", left)
	}
	if got := w.kinds(); got != "rejected" {
		t.Fatalf("기록 = %q", got)
	}
	if data, _ := os.ReadFile(w.events); strings.Contains(string(data), fake) || !strings.Contains(string(data), `"pusher":"시험 프론티어"`) {
		t.Fatalf("기록에 값이 있거나 푸시한 쪽이 없다: %s", data)
	}

	// 커밋 메시지에 든 토큰도 걸린다.
	dir = w.work("app")
	w.commit(dir, map[string]string{"a.txt": "x\n"}, join("토큰 gh", "p_", strings.Repeat("k", 36)))
	if out, ok := w.try(dir, "known", "git", "push", w.url("team/app"), "main"); ok || !strings.Contains(out, "(커밋 메시지):1") || !strings.Contains(out, "github-token") {
		t.Fatalf("커밋 메시지의 토큰: ok=%v\n%s", ok, out)
	}

	// 예시 값 규격의 값은 걸리지 않는다. 한 가지라도 걸리면 같이 보낸 다른 가지도 받지 않는다.
	dir = w.work("app")
	w.commit(dir, map[string]string{"conf/app.go": join("package conf\n\nvar ", word, ` = "`, secretscan.Examples()[0], "\"\n")}, "예시 값")
	w.run(dir, "git", "branch", "clean")
	w.commit(dir, map[string]string{"id": join("-----BEGIN ", "OPENSSH PRIVATE", " KEY-----\n", strings.Repeat("b3BlbnNzaC1rZXkt", 4), "\n")}, "키")
	if out, ok := w.try(dir, "known", "git", "push", w.url("team/app"), "main", "clean"); ok || !strings.Contains(out, "id:1") || !strings.Contains(out, "private-key") {
		t.Fatalf("가지 둘 가운데 하나에 비밀: ok=%v\n%s", ok, out)
	}
	if got := w.run(w.bare("team/app"), "git", "for-each-ref"); got != "" {
		t.Fatalf("같이 보낸 가지가 들어왔다: %s", got)
	}
	out = w.run(dir, "git", "push", w.url("team/app"), "clean:main")
	if !strings.Contains(out, "아직 GitHub에 공개할 상태가 아닙니다") || !strings.Contains(out, "LICENSE가 없습니다") {
		t.Fatalf("예시 값 푸시의 출력:\n%s", out)
	}

	// 이미 받은 커밋은 다시 검사하지 않고, 새 커밋만 본다.
	w.run(dir, "git", "checkout", "--quiet", "clean")
	w.commit(dir, map[string]string{"b.txt": "둘째\n"}, "둘째")
	w.run(dir, "git", "push", w.url("team/app"), "clean:main")

	// 기록할 곳에 닿지 않으면 받지 않는다.
	t.Setenv("PUSHMAN_TEST_EVENTS", "")
	w.commit(dir, map[string]string{"c.txt": "셋째\n"}, "셋째")
	if out, ok := w.try(dir, "known", "git", "push", w.url("team/app"), "clean:main"); ok || !strings.Contains(out, "기록을 남길 수 없습니다") {
		t.Fatalf("기록 없이 받은 푸시: ok=%v\n%s", ok, out)
	}
}

func TestAccess(t *testing.T) {
	w := start(t)
	dir := w.work("app")
	w.commit(dir, map[string]string{"a.txt": "x\n"}, "처음")
	if out, ok := w.try(dir, "stranger", "git", "push", w.url("team/app"), "main"); ok || w.kinds() != "" {
		t.Fatalf("등록되지 않은 키의 푸시: ok=%v\n%s", ok, out)
	}
	if out, ok := w.try(dir, "known", "git", "push", w.url("team/other"), "main"); ok || !strings.Contains(out, "저장소 목록에 없는") {
		t.Fatalf("목록에 없는 저장소: ok=%v\n%s", ok, out)
	}
	if out, ok := w.try(dir, "known", "git", "push", w.url("../../etc"), "main"); ok {
		t.Fatalf("폴더 밖 이름: %s", out)
	}
	args := append(strings.Fields(w.sshCommand("known")), "-p", w.port, "git@127.0.0.1")
	if out, ok := w.try("", "known", append(args, "id")...); ok || !strings.Contains(out, "git push와 git fetch만") {
		t.Fatalf("다른 명령: ok=%v\n%s", ok, out)
	}
	w.run(dir, "git", "push", w.url("team/app"), "main")
	clone := filepath.Join(w.root, "clone")
	w.run("", "git", "clone", "--quiet", w.url("team/app"), clone)
	if _, err := os.Stat(filepath.Join(clone, "a.txt")); err != nil {
		t.Fatal("가져온 작업본에 파일이 없다")
	}
	if out, ok := w.try("", "stranger", "git", "clone", "--quiet", w.url("team/app"), filepath.Join(w.root, "clone2")); ok {
		t.Fatalf("등록되지 않은 키의 가져오기: %s", out)
	}
	// 훅은 PushMan이 받은 푸시에서만 돈다.
	if out, ok := w.try(dir, "known", "git", "push", w.bare("team/app"), "main:direct"); ok {
		t.Fatalf("SSH를 거치지 않은 푸시: %s", out)
	}
}

// 가져오는 쪽이 느려 Git이 끝난 뒤에 남은 출력을 읽어도 끝까지 보낸다.
func TestSlowFetch(t *testing.T) {
	w := start(t)
	dir := w.work("app")
	blob, seed := make([]byte, 3<<20), uint32(7)
	for i := range blob { // 압축되지 않는 내용
		seed = seed*1664525 + 1013904223
		blob[i] = byte(seed >> 24)
	}
	w.commit(dir, map[string]string{"a.bin": string(blob)}, "큰 파일")
	w.run(dir, "git", "push", w.url("team/app"), "main")
	want := "want " + strings.TrimSpace(w.run(dir, "git", "rev-parse", "HEAD")) + "\n"
	raw, _ := os.ReadFile(filepath.Join(w.root, "known"))
	key, err := ssh.ParsePrivateKey(raw)
	if err != nil {
		t.Fatal(err)
	}
	fetch := func(stop int, pause time.Duration) (int, error) {
		c, err := ssh.Dial("tcp", "127.0.0.1:"+w.port, &ssh.ClientConfig{User: "git", Auth: []ssh.AuthMethod{ssh.PublicKeys(key)}, HostKeyCallback: ssh.InsecureIgnoreHostKey()})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		s, err := c.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		in, _ := s.StdinPipe()
		out, _ := s.StdoutPipe()
		if err := s.Start("git-upload-pack 'team/app'"); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(in, "%04x%s00000009done\n", len(want)+4, want)
		n, _ := io.CopyN(io.Discard, out, int64(stop))
		time.Sleep(pause)
		m, _ := io.Copy(io.Discard, out)
		return int(n + m), s.Wait()
	}
	full, err := fetch(1000, 0)
	if err != nil || full < len(blob) {
		t.Fatalf("쉬지 않은 가져오기: %d, %v", full, err)
	}
	// SSH 창(2MiB)을 채우고 파이프에 조금 남긴 채 멈춘다. 이때 Git은 다 쓰고 끝나 있다. 답의 길이는 몇 바이트 달라질 수 있다.
	for _, left := range []int{20, 40} {
		if n, err := fetch(full-(2<<20)-(left<<10), cutWait+2*time.Second); err != nil || n < full-16 {
			t.Errorf("느린 가져오기(%dKiB 남김): %d/%d, %v", left, n, full, err)
		}
	}
}

func TestOutgoingGate(t *testing.T) {
	w := start(t)
	dir := w.work("out")
	push := func() string { return w.run(dir, "git", "push", w.url("team/out"), "main") }

	w.commit(dir, map[string]string{"a.txt": "x\n"}, "처음")
	out := push()
	for _, want := range []string{"아직 GitHub에 공개할 상태가 아닙니다", "LICENSE가 없습니다", "README가 없습니다", "판을 적은 곳을 찾지 못했습니다"} {
		if !strings.Contains(out, want) {
			t.Fatalf("준비 안 된 푸시에 %q가 없다:\n%s", want, out)
		}
	}
	var buf strings.Builder
	if err := export(context.Background(), "team/out", "main", &buf); err == nil || !strings.Contains(buf.String(), "내보내지 않았습니다") {
		t.Fatalf("준비 안 된 가지의 내보내기: %v\n%s", err, buf.String())
	}
	if got := w.run(filepath.Join(w.root, "remote.git"), "git", "for-each-ref"); got != "" {
		t.Fatalf("준비 안 된 가지가 나갔다: %s", got)
	}

	w.commit(dir, map[string]string{"LICENSE": mit, "README.md": "# out\n\n`docker build -t registry.example/out:0.1.0 .`\n", "yongol/manifest.yaml": manifest("0.2.0")}, "문서")
	if out = push(); !strings.Contains(out, "판 표기가 서로 다릅니다") || !strings.Contains(out, "README.md 3행 0.1.0") || !strings.Contains(out, "yongol/manifest.yaml 0.2.0") {
		t.Fatalf("판이 다른 푸시:\n%s", out)
	}

	w.commit(dir, map[string]string{"yongol/manifest.yaml": manifest("0.1.0"), "go/go.mod": "module example.org/out\n\ngo 1.23\n\nrequire (\n\tgithub.com/jackc/pgx/v5 v5.13.0\n\tgolang.org/x/text v0.41.0 // indirect\n)\n"}, "의존성")
	if out = push(); !strings.Contains(out, "의존성이 있는데 최상위에 NOTICE가 없습니다") {
		t.Fatalf("NOTICE 없는 푸시:\n%s", out)
	}
	w.commit(dir, map[string]string{"NOTICE": "out\n"}, "고지")
	if out = push(); !strings.Contains(out, "NOTICE에 없는 의존성이 있습니다: github.com/jackc/pgx/v5") {
		t.Fatalf("의존성이 빠진 NOTICE:\n%s", out)
	}
	w.commit(dir, map[string]string{"NOTICE": "out\n\n- pgx — MIT\n  https://github.com/jackc/pgx\n"}, "고지 보탬")
	if out = push(); !strings.Contains(out, "GitHub에 공개할 준비가 됐습니다(판 0.1.0)") {
		t.Fatalf("준비된 푸시:\n%s", out)
	}

	// 가지 끝에 붙은 태그의 판이 다르면 준비되지 않은 것이다.
	w.run(dir, "git", "tag", "v0.3.0")
	if out = w.run(dir, "git", "push", w.url("team/out"), "v0.3.0"); !strings.Contains(out, "태그 v0.3.0 0.3.0") {
		t.Fatalf("판이 다른 태그:\n%s", out)
	}
	w.run(dir, "git", "push", w.url("team/out"), ":refs/tags/v0.3.0")

	buf.Reset()
	if err := export(context.Background(), "team/out", "main", &buf); err != nil || !strings.Contains(buf.String(), "내보냈습니다(판 0.1.0)") {
		t.Fatalf("준비된 가지의 내보내기: %v\n%s", err, buf.String())
	}
	local := strings.TrimSpace(w.run(dir, "git", "rev-parse", "HEAD"))
	if got := w.run(filepath.Join(w.root, "remote.git"), "git", "rev-parse", "refs/heads/main"); strings.TrimSpace(got) != local {
		t.Fatalf("원격의 끝 = %s, 기대 = %s", got, local)
	}
	if err := export(context.Background(), "team/app", "main", io.Discard); err == nil {
		t.Fatal("내보낼 원격이 없는 저장소를 내보냈다")
	}
	if got := w.kinds(); !strings.HasSuffix(got, "received,not-ready,received,export-started,exported") || !strings.Contains(got, "export-refused") || !strings.Contains(got, "received,ready") {
		t.Fatalf("기록 = %q", got)
	}
}

// 개인 토큰은 정한 상대에게만 가고, 출력·기록·저장소 설정·명령 인자에 남지 않는다.
func TestExportToken(t *testing.T) {
	w := start(t)
	var mu sync.Mutex
	var users, passwords []string
	remote := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		user, password, ok := r.BasicAuth()
		if !ok {
			rw.Header().Set("WWW-Authenticate", `Basic realm="시험"`)
			http.Error(rw, "인증 필요", http.StatusUnauthorized)
			return
		}
		mu.Lock()
		users, passwords = append(users, user), append(passwords, password)
		mu.Unlock()
		http.Error(rw, "권한 없음: "+password, http.StatusForbidden)
	}))
	defer remote.Close()
	old := tokenHost
	tokenHost = remote.URL
	defer func() { tokenHost = old }()
	os.WriteFile(w.repos, []byte("team/out "+remote.URL+"/team/out.git\n"), 0o600)

	dir := w.work("out")
	w.commit(dir, map[string]string{"LICENSE": mit, "README.md": "# out\n", "yongol/manifest.yaml": manifest("0.1.0")}, "처음")
	w.run(dir, "git", "push", w.url("team/out"), "main")

	// 토큰 파일이 없으면 원격에 닿기 전에 실패한다.
	t.Setenv("PUSHMAN_GITHUB_TOKEN_FILE", filepath.Join(w.root, "없는 파일"))
	var buf strings.Builder
	if err := export(context.Background(), "team/out", "main", &buf); err == nil || !strings.Contains(buf.String(), "GitHub 자격이 없습니다") || len(users) != 0 {
		t.Fatalf("토큰 없는 내보내기: %v\n%s", err, buf.String())
	}

	token := random(t) + random(t)
	file := filepath.Join(w.root, "token")
	os.WriteFile(file, []byte(token+"\n"), 0o600)
	t.Setenv("PUSHMAN_GITHUB_TOKEN_FILE", file)
	buf.Reset()
	err := export(context.Background(), "team/out", "main", &buf)
	if err == nil || len(passwords) == 0 || passwords[0] != token || users[0] != "x-access-token" {
		t.Fatalf("토큰이 원격에 가지 않았다: %v, %d번", err, len(passwords))
	}
	events, _ := os.ReadFile(w.events)
	config := w.run(w.bare("team/out"), "git", "config", "--local", "--list")
	env, _ := exportEnv(remote.URL + "/team/out.git")
	for name, text := range map[string]string{"출력": buf.String(), "오류": err.Error(), "기록": string(events), "저장소 설정": config, "환경": strings.Join(env, "\n")} {
		if strings.Contains(text, token) {
			t.Fatalf("%s에 토큰이 있다", name)
		}
	}
	if !strings.Contains(w.kinds(), "export-started,export-failed") {
		t.Fatalf("기록 = %q", w.kinds())
	}
	// 다른 상대에게는 토큰을 보내지 않는다.
	if env, err := exportEnv("https://example.org/a.git"); err != nil || strings.Contains(strings.Join(env, "\n"), "credential") {
		t.Fatalf("다른 상대의 환경: %v", err)
	}
}

func TestReadRepos(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PUSHMAN_DATA", dir)
	file := filepath.Join(dir, "repos")
	t.Setenv("PUSHMAN_REPOS", file)
	tests := []struct {
		text string
		want int
	}{
		{"", 0},
		{"# 설명\n\ntongmun/pushman https://github.com/tongmun/pushman.git # 공개 예정\npark-jun-woo/WinApp.Cli\nlocal\n", 3},
		{"a/b/c\n", -1},
		{"../a\n", -1},
		{"a/b.git\n", -1},
		{".a\n", -1},
		{"a\na\n", -1},
		{"a b c\n", -1},
		{join("a https://user:", "pw@example.org/a.git\n"), -1},
		{"a https://token@example.org/a.git\n", -1},
		{"a HTTPS://token@example.org/a.git\n", -1},
		{"a ssh://git@example.org/a.git\nb git@example.org:b.git\nc https://example.org/@c.git\n", 3},
		{"a --upload-pack=x\n", -1},
	}
	for _, tt := range tests {
		os.WriteFile(file, []byte(tt.text), 0o600)
		got, err := readRepos()
		if (err != nil) != (tt.want < 0) || (err == nil && len(got) != tt.want) {
			t.Errorf("%q: %d개, %v", tt.text, len(got), err)
		}
	}
	os.WriteFile(file, []byte("tongmun/pushman\n"), 0o600)
	if r, err := findRepo("tongmun/pushman"); err != nil || r.Dir != filepath.Join(dir, "repos", "tongmun", "pushman.git") {
		t.Fatalf("저장소 자리 = %q, %v", r.Dir, err)
	}
}

func TestParseCommand(t *testing.T) {
	tests := []struct {
		command, verb, name string
		ok                  bool
	}{
		{"git-receive-pack '/tongmun/pushman.git'", "receive-pack", "tongmun/pushman", true},
		{"git-upload-pack 'local'", "upload-pack", "local", true},
		{"git receive-pack tongmun/pushman", "receive-pack", "tongmun/pushman", true},
		{"git-receive-pack '/tongmun/../x.git'", "receive-pack", "tongmun/../x", false},
		{"git-receive-pack '--help'", "receive-pack", "--help", false},
		{"git-upload-archive 'a'", "", "", false},
		{"sh -c id", "", "", false},
	}
	for _, tt := range tests {
		if verb, name, ok := parseCommand(tt.command); verb != tt.verb || name != tt.name || ok != tt.ok {
			t.Errorf("%q = %q, %q, %v", tt.command, verb, name, ok)
		}
	}
}

func TestReadLog(t *testing.T) {
	sha := strings.Repeat("a", 40)
	fake := join("gl", "pat-", strings.Repeat("z", 24))
	text := "\x00commit " + sha + "\n제목\n\n\x00\n\ndiff --git a/x b/x\nindex 1..2 100644\n--- a/x\n+++ b/x\n@@ -3 +3,2 @@ 머리\n-옛 줄 " + fake + "\n+새 줄\n+" + fake + "\n@@ -9,0 +11 @@\n+++ b/가짜 머리줄 " + fake + "\n"
	hits, err := readLog(bufio.NewReader(strings.NewReader(text)), secretscan.New(nil))
	if err != nil || len(hits) != 2 || hits[0] != (hit{sha[:12], "x", 4, "gitlab-token"}) || hits[1] != (hit{sha[:12], "x", 11, "gitlab-token"}) {
		t.Fatalf("걸린 곳 = %+v, %v", hits, err)
	}
	// 긴 줄은 나눠서 끝까지 본다. 조각의 경계에 걸친 값과 겹쳐 본 값은 한 번만 걸린다.
	for _, before := range []int{lineLimit - 40, lineLimit - 20, lineLimit, 3*lineLimit + 5} {
		long := "\x00commit " + sha + "\n\x00\ndiff --git a/y b/y\n+++ b/y\n@@ -0,0 +1,2 @@\n+" + strings.Repeat(" ", before) + fake + strings.Repeat(" ", 2*lineLimit) + "\n+" + fake + "\n"
		hits, err := readLog(bufio.NewReader(strings.NewReader(long)), secretscan.New(nil))
		if err != nil || len(hits) != 2 || hits[0] != (hit{sha[:12], "y", 1, "gitlab-token"}) || hits[1] != (hit{sha[:12], "y", 2, "gitlab-token"}) {
			t.Fatalf("긴 줄의 %d자 뒤 = %+v, %v", before, hits, err)
		}
	}
}

func TestVersions(t *testing.T) {
	if v, why := yamlVersion("info: {title: a, version: \"0.1.0\"}\n", "info"); v != "0.1.0" || why != "" {
		t.Errorf("YAML = %q, %q", v, why)
	}
	if v, why := yamlVersion("info:\n  title: a\n", "info"); v != "" || why != "" {
		t.Errorf("판 없는 YAML = %q, %q", v, why)
	}
	if _, why := yamlVersion("a: [", "info"); why == "" {
		t.Error("깨진 YAML을 읽었다")
	}
	if v, _ := tomlVersion("[dependencies]\nversion = \"9.9.9\"\n\n[package]\nname = \"a\"\nversion = \"1.2.3\" # 판\n", "package"); v != "1.2.3" {
		t.Errorf("TOML = %q", v)
	}
	if v, _ := jsonVersion(`{"name":"a","version":"2.0.0"}`); v != "2.0.0" {
		t.Errorf("JSON = %q", v)
	}
	deps := goDepends("module a\n\nrequire github.com/coder/websocket v1.8.15\n\nrequire (\n\tgithub.com/tongmun/tongmun/go v0.1.2\n\tgolang.org/x/sys v0.1.0 // indirect\n\texample.org/in v0.0.0\n)\n\nreplace example.org/in => ./in\n")
	if len(deps) != 2 || !deps[0].in("coder/websocket — isc") || !deps[1].in("https://github.com/tongmun/tongmun") || deps[1].in("tongmun") {
		t.Errorf("의존성 = %+v", deps)
	}
}

func TestCompose(t *testing.T) {
	m := compose(outbound{id: 7, e: event{Kind: "rejected", Repo: "team/app", Ref: "refs/heads/main", Detail: map[string]any{"reason": "비밀 있음"}}})
	if m.ID != "pushman-7" || m.Topic != "git.push.rejected" || m.Subject != "team/app" || !strings.Contains(string(m.Payload), `"ref":"refs/heads/main"`) {
		t.Fatalf("메시지 = %+v", m)
	}
}

// 각 사례는 모두 정상인 사실에서 적힌 값만 바꾼다. nil은 사실을 적지 않은 경우다.
func TestPolicy(t *testing.T) {
	type set map[string]any
	tests := []struct {
		name    string
		verdict verdict
		change  set
		want    bool
	}{
		{"받음: 정상", policy.CheckingPusiBateum, nil, true},
		{"받음: 기록 불가", policy.CheckingPusiBateum, set{"record.open": false}, false},
		{"받음: 검사 못 마침", policy.CheckingPusiBateum, set{"scan.complete": false}, false},
		{"받음: 비밀 찾음", policy.CheckingPusiBateum, set{"scan.found": true}, false},
		{"받음: 찾았는지 모름", policy.CheckingPusiBateum, set{"scan.found": nil}, false},
		{"받음: 검사 사실 없음", policy.CheckingPusiBateum, set{"scan.complete": nil, "scan.found": nil}, false},
		{"비밀 있음", policy.CheckingBimilIteum, set{"scan.found": true}, true},
		{"비밀 있음: 없음", policy.CheckingBimilIteum, nil, false},
		{"기록할 수 없음", policy.CheckingGirokhalSuEopeum, set{"record.open": nil}, true},
		{"검사하지 못함", policy.CheckingGeomsahajiMotham, set{"scan.complete": false}, true},

		{"준비: 정상", policy.CheckingGonggaeJunbidoem, nil, true},
		{"준비: 의존성 없고 NOTICE 없음", policy.CheckingGonggaeJunbidoem, set{"docs.depends": false, "docs.notice": false}, true},
		{"준비: 다 읽지 못함", policy.CheckingGonggaeJunbidoem, set{"docs.read": false}, false},
		{"준비: 라이선스 없음", policy.CheckingGonggaeJunbidoem, set{"docs.license": false}, false},
		{"준비: README 없음", policy.CheckingGonggaeJunbidoem, set{"docs.readme": false}, false},
		{"준비: NOTICE 없음", policy.CheckingGonggaeJunbidoem, set{"docs.notice": false}, false},
		{"준비: NOTICE에 빠짐", policy.CheckingGonggaeJunbidoem, set{"docs.notice-complete": false}, false},
		{"준비: 판 없음", policy.CheckingGonggaeJunbidoem, set{"docs.version-found": false}, false},
		{"준비: 판 다름", policy.CheckingGonggaeJunbidoem, set{"docs.version-same": false}, false},
		{"준비: 사실 없음", policy.CheckingGonggaeJunbidoem, set{"docs.license": nil}, false},
		{"NOTICE 없음: 의존성 없음", policy.CheckingNOTICEEopeum, set{"docs.depends": false, "docs.notice": false}, false},
		{"NOTICE에 빠짐: NOTICE 없음", policy.CheckingNOTICEePpajinUijonseong, set{"docs.notice": false, "docs.notice-complete": false}, false},
		{"판 다름: 판 없음", policy.CheckingPanPyogiDareum, set{"docs.version-found": false, "docs.version-same": false}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			all := map[string]map[string]any{
				"record": {"open": true},
				"scan":   {"complete": true, "found": false},
				"docs":   {"read": true, "license": true, "readme": true, "depends": true, "notice": true, "notice-complete": true, "version-found": true, "version-same": true},
			}
			for key, value := range tt.change {
				group, name, _ := strings.Cut(key, ".")
				if value == nil {
					delete(all[group], name)
				} else {
					all[group][name] = value
				}
			}
			facts := tm.NewContext()
			for group, values := range all {
				facts.Set(group, values)
			}
			if got := holds(facts, tt.verdict); got != tt.want {
				t.Fatalf("성립 = %v, 기대 = %v", got, tt.want)
			}
		})
	}
}
