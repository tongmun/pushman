package gate

import (
	"context"
	"os"
	"os/exec"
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
