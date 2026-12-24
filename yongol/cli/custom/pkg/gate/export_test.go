package gate

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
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
}

// outlet은 name의 저장소와 원격을 만들고 준비된 가지를 PushMan에 푸시한다.
func (b *built) outlet(t *testing.T, name string) *outlet {
	t.Helper()
	b.world.t = t
	o := &outlet{b, t, name, b.work("outlet"), filepath.Join(b.root, name+"-remote.git"), filepath.Join(b.root, name+"-marks")}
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
	detail, _ := json.Marshal(map[string]any{"remote": o.remote, "problems": []string{}, "versions": []any{}})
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
		if got := o.kinds(); got != "export-started,export-failed,export-started,exported" {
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
