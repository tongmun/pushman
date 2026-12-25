package gate

import (
	"context"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	tm "github.com/tangine/tangine/go/pkg/tangine"
)

// flowContext는 생성된 명령이 업무에 넘기는 것과 같은 꼴의 문맥이다.
type flowContext struct {
	context.Context
	*tm.MapContext
}

// serveSettings는 SSH를 띄울 설정을 환경변수에 넣고 문맥과 끝내는 함수를 돌려준다. PostgreSQL에는 접속하지 않는다.
func serveSettings(t *testing.T) (flowContext, context.CancelFunc) {
	t.Helper()
	w := start(t)
	t.Setenv("PGDATABASE", "")
	t.Setenv("PUSHMAN_LISTEN", "127.0.0.1:0")
	t.Setenv("PUSHMAN_HOST_KEY", filepath.Join(w.root, "host"))
	t.Setenv("PUSHMAN_AUTHORIZED_KEYS", filepath.Join(w.root, "authorized_keys"))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return flowContext{ctx, tm.NewContext()}, cancel
}

// within은 f가 10초 안에 끝나는지 보고 그 결과를 돌려준다.
func within(t *testing.T, what string, f func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- f() }()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatalf("10초 안에 끝나지 않음: %s", what)
		return nil
	}
}

// Open은 SSH를 띄운 채 돌아오고 Close는 내린 뒤 돌아온다. 내린 뒤에는 다시 띄울 수 있다.
func TestOpenClose(t *testing.T) {
	c, _ := serveSettings(t)
	if err := Close(c, nil); err != nil {
		t.Fatalf("띄운 것이 없을 때의 Close: %v", err)
	}
	for range 2 {
		if err := within(t, "Open", func() error { return Open(c, nil) }); err != nil {
			t.Fatal(err)
		}
		address := opened.l.Addr().String()
		conn, err := net.Dial("tcp", address)
		if err != nil {
			t.Fatalf("Open 뒤의 SSH 접속: %v", err)
		}
		conn.Close()
		if err := Open(c, nil); err == nil {
			t.Fatal("떠 있는데 또 띄웠다")
		}
		if err := within(t, "Close", func() error { return Close(c, nil) }); err != nil {
			t.Fatal(err)
		}
		if conn, err := net.Dial("tcp", address); err == nil {
			conn.Close()
			t.Fatal("Close 뒤에도 접속을 받는다")
		}
	}
}

// 띄우지 못하면 Open이 까닭을 돌려주고 떠 있는 것으로 남지 않는다.
func TestOpenRefused(t *testing.T) {
	c, _ := serveSettings(t)
	t.Setenv("PUSHMAN_HOST_KEY", filepath.Join(t.TempDir(), "없음"))
	if err := Open(c, nil); err == nil {
		Close(c, nil)
		t.Fatal("호스트 키 없이 떴다")
	}
	if opened != nil {
		t.Fatal("실패한 SSH가 남았다")
	}
}

// SSH가 도중에 실패하면 SIGTERM으로 HTTP 서버를 내리고, Close가 실패를 돌려준다.
func TestOpenFailure(t *testing.T) {
	c, _ := serveSettings(t)
	got := make(chan os.Signal, 1)
	signal.Notify(got, syscall.SIGTERM)
	defer signal.Stop(got)
	if err := Open(c, nil); err != nil {
		t.Fatal(err)
	}
	opened.l.Close()
	select {
	case <-got:
	case <-time.After(10 * time.Second):
		t.Error("SSH가 멈췄는데 SIGTERM이 오지 않는다")
	}
	if err := within(t, "Close", func() error { return Close(c, nil) }); err == nil {
		t.Error("Close가 SSH의 실패를 돌려주지 않는다")
	}
}

// Serve를 바로 부르면 문맥이 끝날 때까지 돌고, 정상으로 내려가면 오류가 없다.
func TestServeDirect(t *testing.T) {
	c, cancel := serveSettings(t)
	done := make(chan error, 1)
	go func() { done <- Serve(c, nil) }()
	select {
	case err := <-done:
		t.Fatalf("Serve가 바로 끝났다: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	cancel()
	if err := within(t, "Serve", func() error { return <-done }); err != nil {
		t.Fatal(err)
	}
}
