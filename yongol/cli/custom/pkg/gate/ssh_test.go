package gate

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/ssh"
)

// closedWriter는 상대가 닫은 채널처럼 쓰기마다 실패한다.
type closedWriter struct{}

func (closedWriter) Write([]byte) (int, error) { return 0, errors.New("원문 오류") }

// 로그의 말은 프로세스의 끝과 채널 출력의 실패를 나눈다.
func TestOutcome(t *testing.T) {
	for _, c := range []struct {
		name, script string
		out          io.Writer
		want         string
	}{
		{"성공", "echo x", io.Discard, "프로세스 종료 코드 0, 채널 출력 정상"},
		{"출력만 실패", "echo x", closedWriter{}, "프로세스 종료 코드 0, 채널 출력 오류"},
		{"프로세스만 실패", "echo x; exit 3", io.Discard, "프로세스 종료 코드 3, 채널 출력 정상"},
		{"둘 다 실패", "echo x; exit 3", closedWriter{}, "프로세스 종료 코드 3, 채널 출력 오류"},
		{"신호", "kill -TERM $$", io.Discard, "프로세스 신호 15로 끊김, 채널 출력 정상"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var broken atomic.Bool
			cmd := exec.Command("/bin/sh", "-c", c.script)
			cmd.Stdout = watched{c.out, &broken}
			err := runGroup(context.Background(), cmd, false)
			if got := outcome(cmd, err, broken.Load()); got != c.want {
				t.Fatalf("%q, 바란 것 %q", got, c.want)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	if got := outcome(cmd, runGroup(ctx, cmd, false), false); got != "프로세스 시작하지 못함" {
		t.Fatalf("시작 전에 끊긴 명령: %q", got)
	}
	if got := outcome(cmd, errLeft, false); got != "프로세스 정리되지 않음, 채널 출력 미확정" {
		t.Fatalf("출력 미확정: %q", got)
	}
	if got := outcome(cmd, errLeft, true); got != "프로세스 정리되지 않음, 채널 출력 오류" {
		t.Fatalf("정리되지 않은 명령: %q", got)
	}
}

// fakeChannel은 run이 쓰는 만큼만 흉내 낸 SSH 채널이다.
type fakeChannel struct {
	ssh.Channel
	in  io.Reader
	out io.Writer
}

func (c fakeChannel) Read(p []byte) (int, error)  { return c.in.Read(p) }
func (c fakeChannel) Write(p []byte) (int, error) { return c.out.Write(p) }
func (c fakeChannel) Stderr() io.ReadWriter       { return c }

// 채널 출력이 실패하면 종료 코드는 여전히 실패이고, 로그에는 원문 오류와 푸시한 쪽의 이름이 없다.
func TestRunOutputLog(t *testing.T) {
	start(t)
	for _, c := range []struct {
		name string
		out  io.Writer
		ok   bool
		want string
	}{
		{"정상", io.Discard, true, "프로세스 종료 코드 0, 채널 출력 정상"},
		{"출력 실패", closedWriter{}, false, "채널 출력 오류"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var text bytes.Buffer
			s := &server{slots: make(chan struct{}, 1), log: log.New(&text, "", 0)}
			// 0000은 아무것도 달라고 하지 않고 끝내는 요청이다.
			channel := fakeChannel{in: strings.NewReader("0000"), out: c.out}
			code := s.run(context.Background(), "비밀 푸셔", "git-upload-pack '/team/app.git'", channel)
			if (code == 0) != c.ok {
				t.Errorf("종료 코드 %d", code)
			}
			got := text.String()
			if !strings.HasPrefix(got, "upload-pack team/app 끝남: ") || !strings.Contains(got, c.want) {
				t.Errorf("로그 %q에 %q이 없다", got, c.want)
			}
			if strings.Contains(got, "비밀 푸셔") || strings.Contains(got, "원문 오류") {
				t.Errorf("로그에 적지 않을 것이 있다: %q", got)
			}
		})
	}
}
