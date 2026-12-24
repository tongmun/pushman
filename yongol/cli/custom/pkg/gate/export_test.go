package gate

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// 이 파일은 빌드한 실행 파일을 실제로 SIGKILL이나 SIGTERM으로 끝내 보고, 기록이 원격의 실제 상태와 맞는지 본다.
// 원격은 임시 폴더의 bare 저장소이고, 그 훅이 신호 파일을 기다려 푸시를 원하는 자리에서 멈춘다.

// outlet은 내보낼 원격이 있는 저장소 하나와 그 작업본이다.
type outlet struct {
	*built
	t                        *testing.T
	name, dir, remote, marks string
	address                  string // 저장소 목록에 적은 원격
}

// outlet은 name의 저장소와 원격을 만들고 준비된 가지를 PushMan에 푸시한다.
func (b *built) outlet(t *testing.T, name string) *outlet {
	t.Helper()
	b.world.t = t
	o := &outlet{b, t, name, b.work("outlet"), filepath.Join(b.root, name+"-remote.git"), filepath.Join(b.root, name+"-marks"), ""}
	o.address = o.remote
	b.run("", "git", "init", "--quiet", "--bare", "--initial-branch=main", o.remote)
	if err := os.WriteFile(b.repos, []byte("team/app\nteam/"+name+" "+o.remote+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o.commit(map[string]string{"LICENSE": mit, "README.md": "# out\n", "yongol/manifest.yaml": manifest("0.1.0")})
	return o
}

// commit은 커밋을 더해 PushMan에 푸시하고 그 끝을 돌려준다.
func (o *outlet) commit(files map[string]string) string {
	o.t.Helper()
	o.world.commit(o.dir, files, "커밋 "+random(o.t)[:6])
	o.run(o.dir, "git", "push", "--quiet", o.url("team/"+o.name), "main")
	return strings.TrimSpace(o.run(o.dir, "git", "rev-parse", "HEAD"))
}

func (o *outlet) export() (*exec.Cmd, *shared) {
	o.t.Helper()
	cmd, out := exec.Command(o.exe, "export", "team/"+o.name, "main"), &shared{}
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = o.root, o.env, out, out
	if err := cmd.Start(); err != nil {
		o.t.Fatal(err)
	}
	o.t.Cleanup(func() { cmd.Process.Kill() })
	return cmd, out
}

// exported는 내보내기를 끝까지 돌려 출력과 성공 여부를 돌려준다.
func (o *outlet) exported() (string, bool) {
	cmd, out := o.export()
	err := cmd.Wait()
	return out.String(), err == nil
}

// stall은 원격의 훅이 푸시를 센 뒤, 돌려준 함수를 부를 때까지 멈췄다가 code로 끝나게 한다.
func (o *outlet) stall(hook, code string) (release func()) {
	gate := filepath.Join(o.root, "release-"+random(o.t))
	o.hook(hook, "echo x >>'"+o.marks+"'\nwhile [ ! -e '"+gate+"' ]; do sleep 0.05; done\nexit "+code+"\n")
	release = func() { os.WriteFile(gate, nil, 0o600) }
	o.t.Cleanup(release)
	return release
}

// hook은 새 파일로 바꿔 끼운다. 도는 셸은 옛 내용을 마저 읽는다.
func (o *outlet) hook(name, body string) {
	o.t.Helper()
	path := filepath.Join(o.remote, "hooks", name)
	if err := os.WriteFile(path+".new", []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		o.t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		o.t.Fatal(err)
	}
}

func (o *outlet) tip() string { return strings.TrimSpace(o.run(o.dir, "git", "rev-parse", "HEAD")) }

func (o *outlet) pushes() int {
	data, _ := os.ReadFile(o.marks)
	return strings.Count(string(data), "x")
}

func (o *outlet) head() string {
	out, _ := o.try(o.remote, "known", "git", "for-each-ref", "--format=%(objectname)", "refs/heads/main")
	return strings.TrimSpace(out)
}

// kinds는 이 저장소의 내보내기 기록을 순서대로 잇는다.
func (o *outlet) kinds() string {
	o.t.Helper()
	var out string
	if err := o.db.QueryRow(context.Background(), `SELECT coalesce(string_agg(kind,',' ORDER BY id),'') FROM pushman.events WHERE repo=$1 AND kind LIKE 'export%'`, "team/"+o.name).Scan(&out); err != nil {
		o.t.Fatal(err)
	}
	return out
}

// crashed는 tip의 내보내기를 시작만 하고 죽은 기록을 남긴다.
func (o *outlet) crashed(tip string) {
	o.t.Helper()
	detail, _ := json.Marshal(map[string]any{"remote": o.address, "problems": []string{}, "versions": []any{}})
	if _, err := o.db.Exec(context.Background(), `INSERT INTO pushman.events(kind,repo,ref,old_rev,new_rev,pusher,detail) VALUES ('export-started',$1,'refs/heads/main','',$2,'',$3::jsonb)`,
		"team/"+o.name, tip, string(detail)); err != nil {
		o.t.Fatal(err)
	}
}

func (b *built) kill(cmd *exec.Cmd) {
	b.t.Helper()
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		b.t.Fatal(err)
	}
	cmd.Wait()
}

func TestExportRecovery(t *testing.T) {
	b := launch(t)

	t.Run("원격이 받은 뒤 모두 죽음", func(t *testing.T) {
		o := b.outlet(t, "arrived")
		tip := strings.TrimSpace(o.run(o.dir, "git", "rev-parse", "HEAD"))
		release := o.stall("post-receive", "0")
		cmd, _ := o.export()
		eventually(t, "원격의 접수", func() bool { return o.pushes() == 1 && o.head() == tip })
		b.kill(cmd)
		b.kill(b.serve)
		b.up()
		// 죽은 PushMan이 남긴 푸시가 도는 동안에는 결과를 적지 않는다.
		time.Sleep(time.Second)
		if got := o.kinds(); got != "export-started" {
			t.Fatalf("푸시가 도는 동안의 기록 = %q", got)
		}
		release()
		eventually(t, "기록을 바로잡음", func() bool { return o.kinds() == "export-started,exported" })
		if o.pushes() != 1 {
			t.Fatalf("다시 내보냈다: %d번", o.pushes())
		}
	})

	t.Run("앞선 푸시가 살아 있을 때 다시 요청", func(t *testing.T) {
		o := b.outlet(t, "alive")
		tip := strings.TrimSpace(o.run(o.dir, "git", "rev-parse", "HEAD"))
		release := o.stall("post-receive", "0")
		cmd, _ := o.export()
		eventually(t, "원격의 접수", func() bool { return o.pushes() == 1 && o.head() == tip })
		b.kill(cmd)
		again, out := o.export()
		time.Sleep(time.Second)
		if got := o.kinds(); got != "export-started" {
			t.Errorf("앞선 푸시가 끝나기 전에 진행했다: %q", got)
		}
		release()
		if err := again.Wait(); err != nil || !strings.Contains(out.String(), "이미 나가 있습니다") {
			t.Errorf("다시 요청한 답: %v\n%s", err, out)
		}
		if got := o.kinds(); got != "export-started,exported" || o.pushes() != 1 {
			t.Fatalf("기록 = %q, 푸시 %d번", got, o.pushes())
		}
	})

	t.Run("원격이 받기 전에 죽음", func(t *testing.T) {
		o := b.outlet(t, "early")
		tip := strings.TrimSpace(o.run(o.dir, "git", "rev-parse", "HEAD"))
		release := o.stall("pre-receive", "1")
		cmd, _ := o.export()
		eventually(t, "원격의 훅", func() bool { return o.pushes() == 1 })
		b.kill(cmd)
		o.hook("pre-receive", "echo x >>'"+o.marks+"'\n")
		again, out := o.export()
		time.Sleep(time.Second)
		if o.pushes() != 1 {
			t.Error("앞선 푸시가 도는 동안 두 번째 푸시를 보냈다")
		}
		release()
		if err := again.Wait(); err != nil || o.head() != tip {
			t.Fatalf("다시 요청한 답: %v, 원격의 끝 %q\n%s", err, o.head(), out)
		}
		if got := o.kinds(); got != "export-started,export-started,exported" {
			t.Fatalf("기록 = %q", got)
		}
	})

	t.Run("원격이 앞서 있음", func(t *testing.T) {
		o := b.outlet(t, "ahead")
		if out, ok := o.exported(); !ok {
			t.Fatalf("첫 내보내기:\n%s", out)
		}
		tip := o.commit(map[string]string{"b.txt": "둘째\n"})
		o.crashed(tip)
		// 내보낸 커밋 위에 원격에서만 커밋이 더해졌다.
		other := filepath.Join(b.root, "ahead-other")
		o.run("", "git", "clone", "--quiet", o.dir, other)
		o.world.commit(other, map[string]string{"z.txt": "z\n"}, "원격에서 더함")
		o.run(other, "git", "push", "--quiet", o.remote, "HEAD:main")
		above := o.head()
		out, ok := o.exported()
		if !ok || !strings.Contains(out, "이미 나가 있습니다") {
			t.Errorf("이미 나간 커밋의 답: ok=%v\n%s", ok, out)
		}
		if got := o.kinds(); got != "export-started,exported,export-started,exported" || o.head() != above {
			t.Errorf("기록 = %q, 원격의 끝 %s, 기대 %s", got, o.head(), above)
		}
		if out, ok := o.try(o.bare("team/ahead"), "known", "git", "cat-file", "-e", above); ok {
			t.Fatalf("검사하지 않은 원격의 커밋이 원본 저장소에 들어왔다: %s", out)
		}
	})

	t.Run("원격의 이력이 다름", func(t *testing.T) {
		o := b.outlet(t, "diverged")
		if out, ok := o.exported(); !ok {
			t.Fatalf("첫 내보내기:\n%s", out)
		}
		other := filepath.Join(b.root, "diverged-other")
		o.run("", "git", "clone", "--quiet", o.dir, other)
		o.world.commit(other, map[string]string{"z.txt": "z\n"}, "원격에만 있음")
		o.run(other, "git", "push", "--quiet", o.remote, "HEAD:main")
		foreign := o.head()
		o.crashed(o.commit(map[string]string{"b.txt": "둘째\n"}))
		out, ok := o.exported()
		if ok || !strings.Contains(out, "원격에만 있는 커밋") || o.head() != foreign {
			t.Errorf("이력이 다른 원격: ok=%v, 원격의 끝 %s, 기대 %s\n%s", ok, o.head(), foreign, out)
		}
		if got := o.kinds(); got != "export-started,exported,export-started,export-refused,export-started,export-refused" {
			t.Fatalf("기록 = %q", got)
		}
	})

	t.Run("원격에 닿지 않음", func(t *testing.T) {
		o := b.outlet(t, "away")
		tip := strings.TrimSpace(o.run(o.dir, "git", "rev-parse", "HEAD"))
		o.run(o.dir, "git", "push", "--quiet", o.remote, "main")
		if err := os.Rename(o.remote, o.remote+".away"); err != nil {
			t.Fatal(err)
		}
		o.crashed(tip)
		if out, ok := o.exported(); ok || !strings.Contains(out, "아직 모릅니다") {
			t.Errorf("닿지 않는 원격의 답: ok=%v\n%s", ok, out)
		}
		if got := o.kinds(); got != "export-started" {
			t.Errorf("모르는 결과를 적었다: %q", got)
		}
		if err := os.Rename(o.remote+".away", o.remote); err != nil {
			t.Fatal(err)
		}
		b.kill(b.serve)
		b.up()
		eventually(t, "다시 닿은 뒤의 기록", func() bool { return strings.HasSuffix(o.kinds(), "export-started,exported") })
	})
}

// web은 원격을 HTTP로 내보인다. 푸시의 본문을 받는 요청은 pushed가 있으면 그것이 다룬다.
type web struct {
	*httptest.Server
	mu     sync.Mutex
	pushed func(w http.ResponseWriter, r *http.Request, finish func())
	hang   bool // 모든 요청을 받기만 하고 답하지 않는다
}

func (f *web) set(change func()) { f.mu.Lock(); defer f.mu.Unlock(); change() }

// web은 o의 원격을 git http-backend로 내보이고 저장소 목록이 그 주소를 가리키게 한다.
func (o *outlet) web() *web {
	o.t.Helper()
	backend := filepath.Join(strings.TrimSpace(o.run("", "git", "--exec-path")), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		o.t.Skip("git http-backend가 없어 건너뜀")
	}
	o.run(o.remote, "git", "config", "http.receivepack", "true")
	h := &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + o.root, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=x", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}, InheritEnv: []string{"PATH"}}
	f := &web{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		pushed, hang := f.pushed, f.hang
		f.mu.Unlock()
		switch {
		case hang:
			io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
		case pushed == nil || r.Method != "POST" || !strings.HasSuffix(r.URL.Path, "git-receive-pack"):
			h.ServeHTTP(w, r)
		default:
			body, _ := io.ReadAll(r.Body)
			q := r.Clone(context.Background())
			q.Body, q.ContentLength, q.TransferEncoding = io.NopCloser(bytes.NewReader(body)), int64(len(body)), nil
			pushed(w, r, func() { h.ServeHTTP(httptest.NewRecorder(), q) })
		}
	}))
	o.t.Cleanup(func() { f.CloseClientConnections(); f.Close() })
	o.address = f.URL + "/" + filepath.Base(o.remote)
	if err := os.WriteFile(o.repos, []byte("team/app\nteam/"+o.name+" "+o.address+"\n"), 0o600); err != nil {
		o.t.Fatal(err)
	}
	return f
}

// cutOff는 첫 푸시를 504로 끊고, 원격이 받은 것을 마저 처리하게 하는 함수를 돌려준다. 다음 푸시는 그대로 받는다.
func (f *web) cutOff() (arrive func()) {
	held := make(chan func(), 1)
	f.set(func() {
		f.pushed = func(w http.ResponseWriter, _ *http.Request, finish func()) {
			f.set(func() { f.pushed = nil })
			held <- finish
			w.WriteHeader(http.StatusGatewayTimeout)
		}
	})
	return func() { (<-held)() }
}

// recorded는 내보내기 기록을 "종류 커밋" 꼴로 잇는다. names는 커밋에 붙인 이름이다.
func (o *outlet) recorded(names map[string]string) string {
	o.t.Helper()
	rows, err := o.db.Query(context.Background(), `SELECT kind,new_rev FROM pushman.events WHERE repo=$1 AND kind LIKE 'export%' ORDER BY id`, "team/"+o.name)
	if err != nil {
		o.t.Fatal(err)
	}
	defer rows.Close()
	var all []string
	for rows.Next() {
		var kind, rev string
		if err := rows.Scan(&kind, &rev); err != nil {
			o.t.Fatal(err)
		}
		all = append(all, kind+" "+names[rev])
	}
	return strings.Join(all, ",")
}

// 앞선 푸시가 끊긴 직후 다시 요청하면 앞 건을 열어 둔 채 새로 내보낸다. 원격이 앞 푸시를 늦게 마쳐도 두 기록이 사실과 맞아야 한다.
func TestExportLate(t *testing.T) {
	b := launch(t)
	begin := func(t *testing.T, name string) (o *outlet, arrive func(), first string) {
		o = b.outlet(t, name)
		o.commit(map[string]string{"base.txt": "x\n"})
		o.run(o.dir, "git", "push", "--quiet", o.remote, "HEAD~1:refs/heads/main")
		first = o.tip()
		arrive = o.web().cutOff()
		if out, ok := o.exported(); ok || !strings.Contains(out, "아직 모릅니다") {
			t.Fatalf("끊긴 푸시: ok=%v\n%s", ok, out)
		}
		return o, arrive, first
	}
	again := func(o *outlet) {
		o.t.Helper()
		from := time.Now()
		if out, ok := o.exported(); !ok || time.Since(from) > 10*time.Second {
			o.t.Fatalf("다시 요청: ok=%v, %v\n%s", ok, time.Since(from), out)
		}
	}
	restart := func() { b.kill(b.serve); b.up() }

	t.Run("같은 커밋", func(t *testing.T) {
		o, arrive, first := begin(t, "same")
		again(o)
		arrive()
		restart()
		time.Sleep(time.Second)
		if got := o.recorded(map[string]string{first: "1"}); got != "export-started 1,export-started 1,exported 1" || o.head() != first {
			t.Fatalf("기록 = %q, 원격의 끝 %s", got, o.head())
		}
	})
	t.Run("이어진 커밋", func(t *testing.T) {
		o, arrive, first := begin(t, "next")
		second := o.commit(map[string]string{"b.txt": "x\n"})
		again(o)
		arrive()
		restart()
		want := "export-started 1,export-started 2,exported 2,exported 1"
		eventually(t, "앞 건의 기록", func() bool { return o.recorded(map[string]string{first: "1", second: "2"}) == want })
		if o.head() != second {
			t.Fatalf("늦은 푸시가 가지를 되돌렸다: %s", o.head())
		}
	})
	t.Run("갈라진 커밋", func(t *testing.T) {
		o, arrive, first := begin(t, "fork")
		o.run(o.dir, "git", "commit", "--quiet", "--amend", "-m", "고쳐 씀")
		o.run(o.dir, "git", "push", "--quiet", "--force", o.url("team/fork"), "main")
		second := o.tip()
		again(o)
		arrive()
		restart()
		want := "export-started 1,export-started 2,exported 2,export-refused 1"
		eventually(t, "앞 건의 기록", func() bool { return o.recorded(map[string]string{first: "1", second: "2"}) == want })
		if o.head() != second {
			t.Fatalf("늦은 푸시가 가지를 되돌렸다: %s", o.head())
		}
	})
	t.Run("준비되지 않은 커밋", func(t *testing.T) {
		o, arrive, first := begin(t, "unready")
		second := o.commit(map[string]string{"README.md": ""})
		if out, ok := o.exported(); ok || !strings.Contains(out, "README가 없습니다") {
			t.Fatalf("준비되지 않은 커밋: ok=%v\n%s", ok, out)
		}
		arrive()
		restart()
		want := "export-started 1,export-refused 2,exported 1"
		eventually(t, "앞 건의 기록", func() bool { return o.recorded(map[string]string{first: "1", second: "2"}) == want })
	})
	t.Run("오래 걸린 푸시", func(t *testing.T) {
		// Git의 시간 상한을 넘겨 끊긴 직후다. 원격은 아직 처리하고 있다.
		o := b.outlet(t, "slow")
		tip := o.tip()
		o.crashed(tip)
		if _, err := o.db.Exec(context.Background(), `UPDATE pushman.events SET at=at-interval '130 seconds' WHERE repo='team/slow'`); err != nil {
			t.Fatal(err)
		}
		restart()
		time.Sleep(2 * time.Second)
		if got := o.kinds(); got != "export-started" {
			t.Fatalf("원격이 마치기 전에 적었다: %q", got)
		}
		o.run(o.dir, "git", "push", "--quiet", o.remote, "main")
		restart()
		eventually(t, "늦게 닿은 뒤의 기록", func() bool { return o.kinds() == "export-started,exported" })
	})
}

// 답하지 않는 원격에 보내다 끊으면 Git의 자식까지 끝나 저장소의 잠금이 풀린다. 터미널의 Ctrl-C도 같다.
func TestExportInterrupted(t *testing.T) {
	b := launch(t)
	for name, sig := range map[string]syscall.Signal{"term": syscall.SIGTERM, "int": syscall.SIGINT, "hup": syscall.SIGHUP} {
		t.Run(name, func(t *testing.T) {
			o := b.outlet(t, "stuck"+name)
			o.run(o.dir, "git", "push", "--quiet", o.url("team/"+o.name), "main:other")
			f := o.web()
			reached := make(chan struct{})
			f.set(func() {
				f.pushed = func(_ http.ResponseWriter, r *http.Request, _ func()) {
					f.set(func() { f.pushed = nil })
					close(reached)
					<-r.Context().Done()
				}
			})
			cmd, out := o.export()
			<-reached
			cmd.Process.Signal(sig)
			if err := cmd.Wait(); err == nil || !strings.Contains(out.String(), "아직 모릅니다") {
				t.Errorf("끊은 내보내기: %v\n%s", err, out)
			}
			lock, err := holdExport(context.Background(), o.bare("team/"+o.name), 0)
			if err != nil {
				t.Fatalf("끊은 뒤에도 잠금이 남았다: %v", err)
			}
			lock.Close()
			other := exec.Command(o.exe, "export", "team/"+o.name, "other")
			other.Dir, other.Env = o.root, o.env
			if out, err := other.CombinedOutput(); err != nil {
				t.Fatalf("다른 가지의 내보내기: %v\n%s", err, out)
			}
		})
	}
}

// 판정하다 끊긴 것은 준비되지 않은 것이 아니다.
func TestExportCutWhileJudging(t *testing.T) {
	b := launch(t)
	o := b.outlet(t, "judge")
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	shim, mark := filepath.Join(b.root, "shim"), filepath.Join(b.root, "judging")
	if err := os.Mkdir(shim, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shim, "git"), []byte("#!/bin/sh\nif [ \"$1\" = cat-file ]; then : >'"+mark+"'; sleep 1; fi\nexec '"+real+"' \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd, out := exec.Command(o.exe, "export", "team/judge", "main"), &shared{}
	cmd.Dir, cmd.Stdout, cmd.Stderr = o.root, out, out
	cmd.Env = append(append([]string{}, o.env...), "PATH="+shim+":"+os.Getenv("PATH"))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "판정", func() bool { _, err := os.Stat(mark); return err == nil })
	cmd.Process.Signal(syscall.SIGTERM)
	if err := cmd.Wait(); err == nil || o.kinds() != "" {
		t.Fatalf("판정하다 끊긴 내보내기: %v, 기록 %q\n%s", err, o.kinds(), out)
	}
	if out, ok := o.exported(); !ok {
		t.Fatalf("다시 내보내기:\n%s", out)
	}
}

// 멈춘 원격을 확인하는 동안에도 다른 가지의 내보내기는 기다리는 시간 안에 차례가 온다.
func TestSettleYields(t *testing.T) {
	b := launch(t)
	o := b.outlet(t, "hold")
	for _, name := range []string{"second", "other"} {
		o.run(o.dir, "git", "push", "--quiet", o.url("team/hold"), "main:"+name)
	}
	f := o.web()
	f.set(func() { f.hang = true })
	o.crashed(o.tip())
	if _, err := o.db.Exec(context.Background(), `INSERT INTO pushman.events(kind,repo,ref,old_rev,new_rev,pusher,detail) SELECT kind,repo,'refs/heads/second',old_rev,new_rev,pusher,detail FROM pushman.events WHERE repo='team/hold' AND kind='export-started'`); err != nil {
		t.Fatal(err)
	}
	b.kill(b.serve)
	b.up()
	eventually(t, "serve의 확인", func() bool {
		lock, err := holdExport(context.Background(), o.bare("team/hold"), 0)
		if err == nil {
			lock.Close()
		}
		return err != nil
	})
	f.set(func() { f.hang = false })
	other := exec.Command(o.exe, "export", "team/hold", "other")
	other.Dir, other.Env = o.root, o.env
	if out, err := other.CombinedOutput(); err != nil {
		t.Fatalf("다른 가지의 내보내기: %v\n%s", err, out)
	}
}

func TestShutdown(t *testing.T) {
	b := launch(t)
	ended := func(t *testing.T) {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- b.serve.Wait() }()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serve의 끝: %v", err)
			}
		case <-time.After(25 * time.Second):
			t.Error("serve가 내려가지 않는다")
		}
	}

	t.Run("받던 푸시", func(t *testing.T) {
		b.world.t = t
		dir := b.work("app")
		b.commit(dir, map[string]string{"a.txt": "x\n"}, "처음")
		// 기록의 표를 잠가 post-receive를 멈춘다.
		tx, err := b.db.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		if _, err := tx.Exec(context.Background(), "LOCK TABLE pushman.events IN EXCLUSIVE MODE"); err != nil {
			t.Fatal(err)
		}
		type result struct {
			out string
			ok  bool
		}
		pushed := make(chan result, 1)
		go func() {
			out, ok := b.try(dir, "known", "git", "push", b.url("team/app"), "main")
			pushed <- result{out, ok}
		}()
		eventually(t, "가지가 바뀜", func() bool {
			_, ok := b.try(b.bare("team/app"), "known", "git", "rev-parse", "--verify", "--quiet", "refs/heads/main")
			return ok
		})
		b.serve.Process.Signal(syscall.SIGTERM)
		time.Sleep(500 * time.Millisecond)
		if out, ok := b.try(dir, "known", "git", "ls-remote", b.url("team/app")); ok {
			t.Errorf("내려가는 중에 새 접속을 받았다:\n%s", out)
		}
		tx.Rollback(context.Background())
		if r := <-pushed; !r.ok || !strings.Contains(r.out, "main을(를) 받았습니다") {
			t.Errorf("받던 푸시: ok=%v\n%s", r.ok, r.out)
		}
		ended(t)
		if kinds, _, _ := b.events(0); kinds != "received refs/heads/main,not-ready refs/heads/main" {
			t.Errorf("기록 = %q", kinds)
		}
		b.up()
	})

	t.Run("도는 내보내기", func(t *testing.T) {
		o := b.outlet(t, "leaving")
		release := o.stall("post-receive", "0")
		cmd, out := o.export()
		eventually(t, "원격의 훅", func() bool { return o.pushes() == 1 })
		b.serve.Process.Signal(syscall.SIGTERM)
		time.Sleep(500 * time.Millisecond)
		// 파드의 첫 프로세스가 먼저 끝나면 내보내기도 함께 죽는다.
		if b.serve.Process.Signal(syscall.Signal(0)) != nil || strings.Contains(state(b.serve.Process.Pid), "Z") {
			t.Error("내보내기가 도는데 serve가 먼저 끝났다")
		}
		release()
		if err := cmd.Wait(); err != nil || o.kinds() != "export-started,exported" {
			t.Errorf("도는 내보내기: %v, 기록 %q\n%s", err, o.kinds(), out)
		}
		ended(t)
		b.up()
	})
}

// state는 프로세스의 상태 글자다. Z는 끝났지만 거두지 않은 것이다.
func state(pid int) string {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return "Z"
	}
	_, after, _ := strings.Cut(string(data), ") ")
	return strings.SplitN(after, " ", 2)[0]
}
