package gate

import (
	"context"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 원격에 없다는 것은 시작한 때부터도, 푸시가 살아 있던 마지막 때부터도 넉넉히 지난 뒤에만 적는다.
func TestSettleGrace(t *testing.T) {
	w := start(t)
	dir := w.work("out")
	w.commit(dir, map[string]string{"a.txt": "x\n"}, "처음")
	w.run(dir, "git", "push", w.url("team/out"), "main")
	r, err := findRepo("team/out")
	if err != nil {
		t.Fatal(err)
	}
	tip := strings.TrimSpace(w.run(dir, "git", "rev-parse", "HEAD"))
	s := started{e: event{Kind: "export-started", Repo: r.Name, Ref: "refs/heads/main", New: tip, Detail: map[string]any{"remote": r.Export}}}
	now := time.Now()
	if settleGrace < 2*gitTime+remoteSlack || settleLimit+cutWait+killWait >= exportWait {
		t.Fatal("시간 상수가 어긋난다")
	}
	for _, tt := range []struct {
		age, up, quiet time.Duration
		want           bool
	}{
		{settleGrace, remoteSlack, 0, true},
		{settleGrace - time.Second, time.Hour, 0, false},
		{time.Hour, remoteSlack - time.Second, 0, false},
		{time.Hour, time.Hour, remoteSlack - time.Second, false},
		{time.Hour, time.Hour, remoteSlack, true},
	} {
		c := newSettler(log.New(io.Discard, "", 0))
		c.since = now.Add(-tt.up)
		if tt.quiet > 0 {
			c.quiet[r.Name] = now.Add(-tt.quiet)
		}
		s.age = tt.age
		if got := c.overdue(s, now); got != tt.want {
			t.Errorf("%+v = %v", tt, got)
		}
	}
	st, _ := openStore(context.Background())
	before := w.kinds()
	if state, err := settle(context.Background(), st, r, gitEnv(), s, false); err != nil || state != behind || w.kinds() != before {
		t.Fatalf("유예 안의 확인 = %v, %v, 기록 %q", state, err, w.kinds())
	}
	if state, err := settle(context.Background(), st, r, gitEnv(), s, true); err != nil || state != behind || w.kinds() != before+",export-failed" {
		t.Fatalf("유예가 지난 확인 = %v, %v, 기록 %q", state, err, w.kinds())
	}
	if s.e.Kind != "export-started" || s.e.Detail["reason"] != nil {
		t.Errorf("읽은 기록이 바뀌었다: %+v", s.e)
	}
	// 확인만 하고 내보내지는 않는다.
	if got := w.run(r.Export, "git", "for-each-ref"); got != "" {
		t.Fatalf("확인하다가 내보냈다: %s", got)
	}
	// 원본에서 없어진 커밋은 원격의 이력과 견줄 수 없다.
	w.run(dir, "git", "push", r.Export, "main")
	if got := inspect(context.Background(), r, gitEnv(), s.e.Ref, strings.Repeat("1", 40)); got != unknown || !lost(context.Background(), r, strings.Repeat("1", 40)) || lost(context.Background(), r, tip) {
		t.Fatalf("없어진 커밋의 상태 = %v", got)
	}
}

// 잠금은 물려받은 자식이 살아 있는 동안 풀리지 않는다.
func TestHoldExport(t *testing.T) {
	dir := t.TempDir()
	lock, err := holdExport(context.Background(), dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command("cat")
	in, _ := child.StdinPipe()
	child.ExtraFiles = []*os.File{lock}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	lock.Close()
	if _, err := holdExport(context.Background(), dir, 0); err != errBusy {
		t.Fatalf("자식이 사는 동안의 잠금: %v", err)
	}
	in.Close()
	child.Wait()
	again, err := holdExport(context.Background(), dir, time.Second)
	if err != nil {
		t.Fatalf("자식이 끝난 뒤의 잠금: %v", err)
	}
	again.Close()
}

// 멈춰 있는 상대는 정한 시간까지만 기다리고, 끊은 뒤에 Git의 잠금 파일이 남지 않는다.
func TestDrainLimit(t *testing.T) {
	w := start(t)
	srv, err := newServer(filepath.Join(w.root, "host"), filepath.Join(w.root, "authorized_keys"), log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	srv.limit = 300 * time.Millisecond
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(l.Addr().String())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan error, 1)
	go func() { ended <- srv.serve(ctx, l) }()

	args := append(strings.Fields(w.sshCommand("known")), "-p", port, "git@127.0.0.1", "git-receive-pack '/team/app.git'")
	client := exec.Command(args[0], args[1:]...)
	in, _ := client.StdinPipe()
	defer in.Close()
	out, _ := client.StdoutPipe()
	if err := client.Start(); err != nil {
		t.Fatal(err)
	}
	defer client.Wait()
	defer client.Process.Kill()
	if _, err := io.ReadFull(out, make([]byte, 4)); err != nil {
		t.Fatalf("receive-pack이 시작하지 않았다: %v", err)
	}
	cancel()
	select {
	case err := <-ended:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("멈춘 상대를 끝없이 기다린다")
	}
	if left, _ := filepath.Glob(filepath.Join(w.bare("team/app"), "*.lock")); len(left) != 0 {
		t.Fatalf("남은 잠금 파일: %v", left)
	}
}
