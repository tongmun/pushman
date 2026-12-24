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

// 원격에 없다는 것은 끊긴 푸시를 원격이 마저 처리할 시간이 지난 뒤에만 적는다.
func TestSettleGrace(t *testing.T) {
	w := start(t)
	dir := w.work("out")
	w.commit(dir, map[string]string{"a.txt": "x\n"}, "처음")
	w.run(dir, "git", "push", w.url("team/out"), "main")
	r, err := findRepo("team/out")
	if err != nil {
		t.Fatal(err)
	}
	st, _ := openStore(context.Background())
	tip := strings.TrimSpace(w.run(dir, "git", "rev-parse", "HEAD"))
	s := started{e: event{Kind: "export-started", Repo: r.Name, Ref: "refs/heads/main", New: tip, Detail: map[string]any{"remote": r.Export}}}
	for _, tt := range []struct {
		age  time.Duration
		want string
	}{{settleGrace - time.Second, ""}, {settleGrace, "export-failed"}} {
		s.age = tt.age
		if kind, err := settle(context.Background(), st, r, gitEnv(), s, settleGrace); err != nil || kind != tt.want {
			t.Errorf("%v 지난 내보내기 = %q, %v", tt.age, kind, err)
		}
	}
	if s.e.Kind != "export-started" || s.e.Detail["reason"] != nil {
		t.Errorf("읽은 기록이 바뀌었다: %+v", s.e)
	}
	// 확인만 하고 내보내지는 않는다.
	if got := w.run(r.Export, "git", "for-each-ref"); got != "" {
		t.Fatalf("확인하다가 내보냈다: %s", got)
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
