package gate

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"
)

// 이 파일은 빌드한 실행 파일, 표준 git과 ssh, 임시 PostgreSQL로 두 문을 밖에서 본다.
// 모두 127.0.0.1과 유닉스 소켓만 쓴다. 없는 도구가 있으면 까닭을 적고 건너뛴다.

// shared는 자식 프로세스의 출력을 모은다.
type shared struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *shared) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *shared) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// tool은 PATH나 데비안의 PostgreSQL 폴더에서 실행 파일을 찾는다. 없으면 시험을 건너뛴다.
func tool(t *testing.T, name string) string {
	t.Helper()
	if path, err := exec.LookPath(name); err == nil {
		return path
	}
	if found, _ := filepath.Glob("/usr/lib/postgresql/*/bin/" + name); len(found) > 0 {
		return found[len(found)-1]
	}
	t.Skip(name + "이(가) 없어 건너뜀")
	return ""
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("30초 안에 되지 않음: %s", what)
}

// built는 실제 실행 파일로 띄운 PushMan이다.
type built struct {
	*world
	log    *shared
	db     *pgx.Conn
	stopDB func()
	exe    string
	env    []string
	serve  *exec.Cmd
}

// launch는 실행 파일을 빌드하고 임시 PostgreSQL과 함께 띄운다.
func launch(t *testing.T) *built {
	return launchWith(t)
}

func launchWith(t *testing.T, extra ...string) *built {
	t.Helper()
	for _, name := range []string{"git", "ssh", "go"} {
		tool(t, name)
	}
	initdb, postgres := tool(t, "initdb"), tool(t, "postgres")
	// PostgreSQL은 루트로 뜨지 않는다. 이름공간 안에서 루트로 보일 때는 다른 번호로 바꿔 띄운다.
	var as []string
	if os.Getuid() == 0 {
		as = []string{tool(t, "unshare"), "--user", "--map-user=1000", "--map-group=1000"}
		if out, err := exec.Command(as[0], append(as[1:], "true")...).CombinedOutput(); err != nil {
			t.Skipf("루트라서 PostgreSQL을 띄울 수 없어 건너뜀: %s", out)
		}
	}
	root := t.TempDir()
	b := &built{world: &world{t: t, root: root, repos: filepath.Join(root, "repos")}, log: &shared{}}
	exe := filepath.Join(root, "pushman")
	build := exec.Command("go", "build", "-o", exe, "./cmd/pushman")
	build.Dir = filepath.Join("..", "..")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("빌드 실패: %v\n%s", err, out)
	}

	// 물려받은 PG·PUSHMAN·MsgMan 설정을 쓰지 않는다. 환경은 여기 적은 것뿐이다.
	base := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + root, "TMPDIR=" + root, "LC_ALL=C"}
	sockets, err := os.MkdirTemp("/tmp", "pm") // 소켓 경로는 107바이트를 넘을 수 없다.
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockets) })
	data, pgLog := filepath.Join(root, "pg"), &shared{}
	command := func(args ...string) *exec.Cmd {
		args = append(append([]string{}, as...), args...)
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = root, base, pgLog, pgLog
		return cmd
	}
	if err := command(initdb, "-D", data, "-U", "pushman", "-A", "trust", "-E", "UTF8", "--no-locale", "--no-sync").Run(); err != nil {
		t.Fatalf("initdb 실패: %v\n%s", err, pgLog)
	}
	pg := command(postgres, "-D", data, "-k", sockets, "-c", "listen_addresses=", "-c", "fsync=off")
	if err := pg.Start(); err != nil {
		t.Fatal(err)
	}
	b.stopDB = sync.OnceFunc(func() { pg.Process.Signal(syscall.SIGINT); pg.Wait() })
	t.Cleanup(b.stopDB)
	eventually(t, "PostgreSQL 접속", func() bool {
		b.db, err = pgx.Connect(context.Background(), "host="+sockets+" port=5432 user=pushman dbname=postgres")
		return err == nil
	})
	t.Cleanup(func() { b.db.Close(context.Background()) })

	if err := os.WriteFile(b.repos, []byte("team/app\nteam/out\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	keyFile(t, filepath.Join(root, "host"), "")
	line := keyFile(t, filepath.Join(root, "known"), "시험 프론티어")
	keyFile(t, filepath.Join(root, "stranger"), "")
	if err := os.WriteFile(filepath.Join(root, "authorized_keys"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := free.Addr().String()
	free.Close()
	_, b.port, _ = net.SplitHostPort(address)
	b.exe, b.env = exe, append(base, "PUSHMAN_LISTEN="+address, "PUSHMAN_DATA="+filepath.Join(root, "data"), "PUSHMAN_REPOS="+b.repos,
		"PUSHMAN_AUTHORIZED_KEYS="+filepath.Join(root, "authorized_keys"), "PUSHMAN_HOST_KEY="+filepath.Join(root, "host"),
		"PGHOST="+sockets, "PGPORT=5432", "PGUSER=pushman", "PGDATABASE=postgres")
	b.env = append(b.env, extra...)
	b.up()
	t.Cleanup(func() { b.serve.Process.Kill(); b.serve.Wait() })
	return b
}

// up은 serve를 띄우고 SSH와 기록의 표가 준비되기를 기다린다.
func (b *built) up() {
	b.t.Helper()
	b.serve = exec.Command(b.exe, "serve")
	b.serve.Dir, b.serve.Env, b.serve.Stdout, b.serve.Stderr = b.root, b.env, b.log, b.log
	if err := b.serve.Start(); err != nil {
		b.t.Fatal(err)
	}
	eventually(b.t, "SSH 접속과 기록의 표", func() bool {
		c, err := net.Dial("tcp", "127.0.0.1:"+b.port)
		if err != nil {
			return false
		}
		c.Close()
		var ready bool
		return b.db.QueryRow(context.Background(), "SELECT to_regclass('pushman.events') IS NOT NULL").Scan(&ready) == nil && ready
	})
}

// events는 id보다 뒤에 남은 기록을 "종류 가지" 꼴로 잇고, 기록 전체의 글과 마지막 id를 돌려준다.
func (b *built) events(after int64) (kinds, text string, last int64) {
	b.t.Helper()
	rows, err := b.db.Query(context.Background(), "SELECT id, kind, ref, pusher, events::text FROM pushman.events WHERE id > $1 ORDER BY id", after)
	if err != nil {
		b.t.Fatal(err)
	}
	defer rows.Close()
	var all []string
	last = after
	for rows.Next() {
		var kind, ref, pusher, row string
		if err := rows.Scan(&last, &kind, &ref, &pusher, &row); err != nil {
			b.t.Fatal(err)
		}
		if pusher != "시험 프론티어" {
			b.t.Errorf("푸시한 쪽 = %q", pusher)
		}
		all, text = append(all, kind+" "+ref), text+row+"\n"
	}
	if rows.Err() != nil {
		b.t.Fatal(rows.Err())
	}
	return strings.Join(all, ","), text, last
}

// stored는 원본 저장소에 있는 모든 객체와 가지·태그, 남은 격리 폴더다. 닿지 않는 객체도 센다.
func (b *built) stored(name string) string {
	b.t.Helper()
	left, _ := filepath.Glob(filepath.Join(b.bare(name), "objects", "tmp_objdir*"))
	incoming, _ := filepath.Glob(filepath.Join(b.bare(name), "objects", "incoming-*"))
	return b.run(b.bare(name), "git", "cat-file", "--batch-all-objects", "--batch-check") +
		b.run(b.bare(name), "git", "for-each-ref") + fmt.Sprint(left, incoming)
}

// refused는 푸시가 비밀 때문에 거절되고, 값이 어디에도 보이지 않고, 저장소가 그대로인지 본다.
func (b *built) refused(dir, value, where string, push ...string) {
	b.t.Helper()
	_, _, last := b.events(0)
	before := b.stored("team/app")
	out, ok := b.try(dir, "known", append([]string{"git", "push", b.url("team/app")}, push...)...)
	if ok || !strings.Contains(out, "비밀로 보이는 값이 있습니다") || !strings.Contains(out, where) || !strings.Contains(out, "pre-receive hook declined") {
		b.t.Fatalf("비밀이 든 푸시: ok=%v, 기대한 곳 %q\n%s", ok, where, out)
	}
	if after := b.stored("team/app"); after != before {
		b.t.Fatalf("거절한 푸시가 저장소에 남았다:\n전\n%s\n후\n%s", before, after)
	}
	kinds, text, _ := b.events(last)
	if kinds == "" || strings.Contains(kinds, "received") || strings.Count(kinds, "rejected ") != strings.Count(kinds, ",")+1 {
		b.t.Fatalf("거절 기록 = %q", kinds)
	}
	for name, all := range map[string]string{"출력": out, "기록": text, "서버 기록": b.log.String()} {
		if strings.Contains(all, value) {
			b.t.Fatalf("%s에 값이 보인다", name)
		}
	}
}

// accepted는 푸시를 하고 출력과 새로 남은 기록을 돌려준다.
func (b *built) accepted(dir, name string, push ...string) (out, kinds string) {
	b.t.Helper()
	_, _, last := b.events(0)
	out = b.run(dir, append([]string{"git", "push", b.url(name)}, push...)...)
	kinds, _, _ = b.events(last)
	return out, kinds
}

func TestRegression(t *testing.T) {
	b := launch(t)
	word := join("pass", "word")
	setting := func(value string) string { return join("package conf\n\nvar ", word, ` = "`, value, "\"\n") }
	secret := func() string { return join("Zx9", random(t)) }
	const ref = "refs/heads/"
	scene := func(name string, f func(t *testing.T)) {
		if !t.Run(name, func(t *testing.T) { b.world.t = t; f(t) }) {
			t.FailNow() // 뒤 사례는 앞 사례가 남긴 저장소를 이어 쓴다.
		}
	}

	scene("접속", func(t *testing.T) {
		dir := b.work("access")
		b.commit(dir, map[string]string{"a.txt": "x\n"}, "처음")
		if out, ok := b.try(dir, "stranger", "git", "push", b.url("team/app"), "main"); ok || !strings.Contains(out, "Permission denied (publickey)") {
			t.Fatalf("등록되지 않은 키: ok=%v\n%s", ok, out)
		}
		if out, ok := b.try("", "stranger", "git", "ls-remote", b.url("team/app")); ok {
			t.Fatalf("등록되지 않은 키의 가져오기:\n%s", out)
		}
		for _, name := range []string{"team/other", "team/app/x", "../../etc", "team/app.git/hooks"} {
			if out, ok := b.try(dir, "known", "git", "push", b.url(name), "main"); ok || !strings.Contains(out, "PushMan: ") {
				t.Fatalf("등록되지 않은 저장소 %s: ok=%v\n%s", name, ok, out)
			}
		}
		if found, _ := filepath.Glob(filepath.Join(b.root, "data", "repos", "*", "*")); len(found) != 2 {
			t.Fatalf("목록에 없는 저장소가 생겼다: %v", found)
		}
		config := &ssh.ClientConfig{User: "git", Auth: []ssh.AuthMethod{ssh.Password(secret())}, HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 10 * time.Second}
		if c, err := ssh.Dial("tcp", "127.0.0.1:"+b.port, config); err == nil || !strings.Contains(err.Error(), "attempted methods [none]") {
			if err == nil {
				c.Close()
			}
			t.Fatalf("비밀번호 인증: %v", err)
		}
		shell := append(strings.Fields(b.sshCommand("known")), "-p", b.port, "git@127.0.0.1")
		if out, ok := b.try("", "known", shell...); ok || !strings.Contains(out, "셸은 없습니다") {
			t.Fatalf("셸: ok=%v\n%s", ok, out)
		}
		for _, command := range []string{"id", "sh -c id", "git-receive-pack '/team/app.git'; id", "git-upload-archive '/team/app.git'", "pushman export team/app main"} {
			if out, ok := b.try("", "known", append(shell, command)...); ok || !strings.Contains(out, "git push와 git fetch만") || strings.Contains(out, "uid=") {
				t.Fatalf("명령 %q: ok=%v\n%s", command, ok, out)
			}
		}
		if kinds, _, _ := b.events(0); kinds != "" {
			t.Fatalf("접속에서 막힌 것이 기록에 남았다: %s", kinds)
		}
	})

	scene("빈 저장소에 비밀", func(t *testing.T) {
		value, dir := secret(), b.work("first")
		b.commit(dir, map[string]string{"conf/app.go": setting(value)}, "설정")
		b.refused(dir, value, "conf/app.go:3", "main")
		if got := b.run(b.bare("team/app"), "git", "count-objects", "-v"); !strings.Contains(got, "count: 0\n") || !strings.Contains(got, "in-pack: 0\n") {
			t.Fatalf("거절한 푸시의 객체가 남았다:\n%s", got)
		}
	})

	var dir string
	scene("예시 값과 준비 안 된 푸시", func(t *testing.T) {
		dir = b.work("app")
		sample := join("test", "1234!")
		b.commit(dir, map[string]string{"conf/app.go": setting(sample), ".env": join("DB_PASS", "WORD=", sample, "\n")}, "예시 값 "+sample)
		out, kinds := b.accepted(dir, "team/app", "main")
		for _, want := range []string{"main을(를) 받았습니다", "아직 GitHub에 공개할 상태가 아닙니다", "LICENSE가 없습니다", "README가 없습니다", "판을 적은 곳을 찾지 못했습니다"} {
			if !strings.Contains(out, want) {
				t.Fatalf("%q가 없다:\n%s", want, out)
			}
		}
		if kinds != "received "+ref+"main,not-ready "+ref+"main" {
			t.Fatalf("기록 = %q", kinds)
		}
		if local, stored := b.run(dir, "git", "rev-parse", "HEAD"), b.run(b.bare("team/app"), "git", "rev-parse", ref+"main"); local != stored {
			t.Fatalf("받은 끝 = %s, 기대 = %s", stored, local)
		}
	})

	// 아래 사례는 모두 받은 main에서 갈라 나온다.
	branch := func(name string) { b.run(dir, "git", "checkout", "--quiet", "-B", name, "main") }

	scene("마지막 커밋", func(t *testing.T) {
		value := secret()
		branch("last")
		b.commit(dir, map[string]string{"b.txt": "둘째\n"}, "둘째")
		b.commit(dir, map[string]string{"conf/app.go": setting(value)}, "셋째")
		b.refused(dir, value, "conf/app.go:3", "last:main")
	})
	scene("넣었다 뺀 중간 커밋", func(t *testing.T) {
		value := secret()
		branch("middle")
		b.commit(dir, map[string]string{"conf/new.go": setting(value)}, "넣음")
		b.commit(dir, map[string]string{"conf/new.go": "package conf\n"}, "값을 뺌")
		b.run(dir, "git", "rm", "--quiet", "conf/new.go")
		b.commit(dir, nil, "파일도 지움")
		b.refused(dir, value, "conf/new.go:3", "middle:main")
	})
	scene("커밋 메시지", func(t *testing.T) {
		value := join("gh", "p_", random(t), random(t)[:4])
		branch("message")
		b.commit(dir, map[string]string{"b.txt": "둘째\n"}, "제목\n\n본문 "+value)
		b.refused(dir, value, message+":3", "message:main")
	})
	scene("새 가지", func(t *testing.T) {
		value := secret()
		branch("fresh")
		b.commit(dir, map[string]string{"conf/app.go": setting(value)}, "설정")
		b.refused(dir, value, "conf/app.go:3", "fresh")
		// 깨끗한 가지와 함께 보내도 둘 다 받지 않는다.
		b.refused(dir, value, "conf/app.go:3", "main:refs/heads/clean", "fresh")
	})
	scene("태그", func(t *testing.T) {
		value := secret()
		branch("tagged")
		b.commit(dir, map[string]string{"conf/app.go": setting(value)}, "설정")
		b.run(dir, "git", "tag", "light")
		b.run(dir, "git", "tag", "-a", "-m", "설명", "heavy")
		b.refused(dir, value, "conf/app.go:3", "light")
		b.refused(dir, value, "conf/app.go:3", "heavy")
	})
	scene("병합 커밋", func(t *testing.T) {
		value := secret()
		branch("side")
		b.commit(dir, map[string]string{"side.txt": "옆\n"}, "옆")
		branch("merge")
		b.commit(dir, map[string]string{"b.txt": "둘째\n"}, "둘째")
		b.run(dir, "git", "merge", "--quiet", "--no-ff", "--no-commit", "side")
		// 두 부모 어디에도 없고 병합 커밋에서만 들어온 값이다.
		b.commit(dir, map[string]string{"conf/app.go": setting(value)}, "병합")
		if got := strings.Fields(b.run(dir, "git", "rev-list", "--parents", "-1", "HEAD")); len(got) != 3 {
			t.Fatalf("병합 커밋이 아니다: %v", got)
		}
		b.refused(dir, value, "conf/app.go:3", "merge:main")

		// 둘째 부모 쪽 이력에 든 값도 걸린다.
		value = secret()
		branch("dirty")
		b.commit(dir, map[string]string{"conf/dirty.go": setting(value)}, "넣음")
		b.run(dir, "git", "rm", "--quiet", "conf/dirty.go")
		b.commit(dir, nil, "뺌")
		branch("merge2")
		b.run(dir, "git", "merge", "--quiet", "--no-ff", "-m", "병합", "dirty")
		b.refused(dir, value, "conf/dirty.go:3", "merge2:main")
	})

	config := func(name string) string { return join(name, "=Zx9") } // 뒤에 값을 붙여 쓴다.
	token := func() string { return join("gh", "p_", random(t), random(t)[:4]) }
	head := func(rev string) string { return strings.TrimSpace(b.run(dir, "git", "rev-parse", rev)) }
	raw := func(t *testing.T, kind, body string) string {
		t.Helper()
		cmd := exec.Command("git", "hash-object", "-t", kind, "--literally", "-w", "--stdin")
		cmd.Dir, cmd.Stdin = dir, strings.NewReader(body)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}

	scene("대체 객체로 가린 커밋", func(t *testing.T) {
		value := token()
		branch("hidden")
		b.commit(dir, map[string]string{"s.txt": value + "\n"}, "비밀")
		bad := head("HEAD")
		branch("cover")
		b.commit(dir, nil, "깨끗한 대역")
		b.accepted(dir, "team/app", head("HEAD")+":refs/replace/"+bad)
		b.refused(dir, value, "s.txt:1", bad+":refs/heads/hidden")
		b.accepted(dir, "team/app", "--delete", "refs/replace/"+bad)
	})
	scene("태그 객체", func(t *testing.T) {
		value := token()
		b.run(dir, "git", "tag", "-a", "-m", "설명 "+value, "worded", "main")
		b.refused(dir, value, tagged+":", "worded")
		// 태그를 가리키는 태그의 안쪽 메시지도 본다.
		b.run(dir, "git", "tag", "-a", "-m", "겉", "outer", "worded")
		b.refused(dir, value, tagged+":", "outer")

		blob := raw(t, "blob", value+"\n")
		b.run(dir, "git", "tag", "-a", "-m", "설명", "file", blob)
		branch("folder")
		b.commit(dir, map[string]string{"s.txt": value + "\n"}, "비밀")
		for _, spec := range []string{blob + ":refs/tags/blob", "file", "HEAD^{tree}:refs/tags/tree"} {
			before := b.stored("team/app")
			out, ok := b.try(dir, "known", "git", "push", b.url("team/app"), spec)
			if ok || !strings.Contains(out, "다 검사하지 못했습니다") || strings.Contains(out, value) || b.stored("team/app") != before {
				t.Fatalf("커밋이 아닌 것을 가리키는 태그 %s: ok=%v\n%s", spec, ok, out)
			}
		}
	})
	scene("커밋 원문", func(t *testing.T) {
		value := token()
		branch("encoded")
		b.run(dir, "git", "-c", "i18n.commitEncoding=IBM037", "commit", "--quiet", "--allow-empty", "-m", "제목 "+value)
		b.refused(dir, value, message+":1", "encoded")
		branch("author")
		b.run(dir, "git", "commit", "--quiet", "--allow-empty", "--author", value+" <a@example.org>", "-m", "제목")
		b.refused(dir, value, header+":", "author")
		who := " t <t@example.org> 1700000000 +0000\n"
		start := "tree " + head("main^{tree}") + "\nparent " + head("main") + "\nauthor" + who + "committer" + who
		b.refused(dir, value, message+":2", raw(t, "commit", start+"\n제목\n\x00"+value+"\n")+":refs/heads/nul")
		b.refused(dir, value, header+":5", raw(t, "commit", start+"x-note "+value+"\n\n제목\n")+":refs/heads/note")
	})
	scene("긴 줄과 묶음 경계", func(t *testing.T) {
		value := token()
		for i, before := range []int{lineLimit - 20, 3 * lineLimit} {
			branch(fmt.Sprint("long", i))
			b.commit(dir, map[string]string{"a.min.js": strings.Repeat("a ", before/2) + value + "\n"}, "긴 줄")
			b.refused(dir, value, "a.min.js:1", fmt.Sprint("long", i))
		}
		body := strings.Repeat("MIIEpAIBAAKCAQEA", 4)
		branch("edge")
		b.commit(dir, map[string]string{"k.txt": strings.Repeat("x\n", batch-1) + join("-----BEGIN ", "RSA PRIVATE", " KEY-----\n", body, "\n")}, "키")
		b.refused(dir, body, fmt.Sprintf("k.txt:%d", batch), "edge")
	})
	scene("설정 파일의 이름과 부호화", func(t *testing.T) {
		for i, name := range []string{"my app.env", "a\"b.env", "a\tb.env", "한글 설정.env", ".env"} {
			value := random(t)
			branch(fmt.Sprint("named", i))
			b.commit(dir, map[string]string{name: config("db_"+word) + value + "\r\n"}, "설정")
			b.refused(dir, value, name+":1", fmt.Sprint("named", i))
		}
		value := token()
		branch("wide")
		b.commit(dir, map[string]string{"a.txt": "\xff\xfe" + strings.Join(append(strings.Split("x\r\n"+value+"\r\n", ""), ""), "\x00")}, "UTF-16")
		b.refused(dir, value, "a.txt:2", "wide")
	})

	scene("준비된 푸시", func(t *testing.T) {
		out := b.work("out")
		b.commit(out, map[string]string{"LICENSE": mit, "README.md": "# out\n", "yongol/manifest.yaml": manifest("0.1.0")}, "처음")
		text, kinds := b.accepted(out, "team/out", "main")
		if !strings.Contains(text, "GitHub에 공개할 준비가 됐습니다(판 0.1.0)") || strings.Contains(text, "공개할 상태가 아닙니다") {
			t.Fatalf("준비된 푸시:\n%s", text)
		}
		if kinds != "received "+ref+"main,ready "+ref+"main" {
			t.Fatalf("기록 = %q", kinds)
		}
	})

	scene("강제 푸시와 가지 삭제", func(t *testing.T) {
		b.run(dir, "git", "checkout", "--quiet", "main")
		b.accepted(dir, "team/app", "main:work")
		b.run(dir, "git", "checkout", "--quiet", "-B", "rewrite", "main")
		b.run(dir, "git", "commit", "--quiet", "--amend", "-m", "고쳐 씀")
		if out, ok := b.try(dir, "known", "git", "push", b.url("team/app"), "rewrite:work"); ok || strings.Contains(out, "remote: PushMan") {
			t.Fatalf("강제하지 않은 되감기: ok=%v\n%s", ok, out)
		}
		if _, kinds := b.accepted(dir, "team/app", "--force", "rewrite:work"); kinds != "received "+ref+"work,not-ready "+ref+"work" {
			t.Fatalf("강제 푸시의 기록 = %q", kinds)
		}
		value := secret()
		b.commit(dir, map[string]string{"conf/app.go": setting(value)}, "설정")
		b.refused(dir, value, "conf/app.go:3", "--force", "rewrite:work")
		if _, kinds := b.accepted(dir, "team/app", "--delete", "work"); kinds != "received "+ref+"work" {
			t.Fatalf("가지 삭제의 기록 = %q", kinds)
		}
		// HEAD가 가리키는 가지는 Git의 기본값이 지우지 못하게 한다.
		if out, ok := b.try(dir, "known", "git", "push", b.url("team/app"), "--delete", "main"); ok || !strings.Contains(out, "deletion of the current branch prohibited") {
			t.Fatalf("기본 가지 삭제: ok=%v\n%s", ok, out)
		}
		if got := b.run(b.bare("team/app"), "git", "for-each-ref", "--format=%(refname)"); got != ref+"main\n" {
			t.Fatalf("남은 가지 = %q", got)
		}
	})

	scene("PostgreSQL 없음", func(t *testing.T) {
		b.run(dir, "git", "checkout", "--quiet", "main")
		b.commit(dir, map[string]string{"c.txt": "셋째\n"}, "셋째")
		before := b.stored("team/app")
		b.stopDB()
		out, ok := b.try(dir, "known", "git", "push", b.url("team/app"), "main")
		if ok || !strings.Contains(out, "기록을 남길 수 없습니다") {
			t.Fatalf("기록 없이 받은 푸시: ok=%v\n%s", ok, out)
		}
		if after := b.stored("team/app"); after != before {
			t.Fatalf("거절한 푸시가 저장소에 남았다:\n전\n%s\n후\n%s", before, after)
		}
		b.run("", "git", "clone", "--quiet", b.url("team/app"), filepath.Join(b.root, "clone"))
	})
}

// 목록에 못 읽을 줄이 생기면 모두 막되, 운영자는 로그에서 어느 줄이 왜 그런지 본다. 값은 보이지 않는다.
func TestBrokenList(t *testing.T) {
	b := launch(t)
	token := random(t)
	if err := os.WriteFile(b.repos, []byte("team/app\nteam/out https://"+token+"@example.org/out.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := b.work("app")
	b.commit(dir, map[string]string{"a.txt": "x\n"}, "처음")
	out, ok := b.try(dir, "known", "git", "push", b.url("team/app"), "main")
	if ok || !strings.Contains(out, "저장소 목록을 읽지 못해") {
		t.Errorf("못 읽을 목록의 푸시: ok=%v\n%s", ok, out)
	}
	if log := b.log.String(); !strings.Contains(log, "저장소 목록 2행") || !strings.Contains(log, "비밀번호나 토큰을 적을 수 없습니다") {
		t.Errorf("서버 기록에 줄과 까닭이 없다:\n%s", log)
	}
	if strings.Contains(out+b.log.String(), token) {
		t.Fatal("거절된 줄의 값이 보인다")
	}
}

// SSH가 먼저 열렸지만 기록 표가 아직 없는 상황을 재현한다.
func TestEventReady(t *testing.T) {
	b := launch(t)
	ctx := context.Background()
	dir := b.work("startup")
	b.commit(dir, map[string]string{"notes.md": "fixture\n"}, "first")
	if _, err := b.db.Exec(ctx, "ALTER TABLE pushman.events RENAME TO events_pending"); err != nil {
		t.Fatal(err)
	}
	if out, ok := b.try(dir, "known", "git", "push", b.url("team/app"), "main"); ok || !strings.Contains(out, "기록을 남길 수 없습니다") {
		t.Fatalf("기록할 수 없는 푸시를 거절해야 함: %s", out)
	}
	if _, err := b.db.Exec(ctx, "ALTER TABLE pushman.events_pending RENAME TO events"); err != nil {
		t.Fatal(err)
	}
	b.run(dir, "git", "push", b.url("team/app"), "main")
	var count int
	if err := b.db.QueryRow(ctx, "SELECT count(*) FROM pushman.events WHERE kind='received'").Scan(&count); err != nil || count != 1 {
		t.Fatalf("기록 복구 후 수납 건수 %d, 오류 %v", count, err)
	}
}
