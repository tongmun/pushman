package gate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// server는 SSH로 Git의 푸시와 가져오기만 받는다. 셸은 주지 않는다.
type server struct {
	config *ssh.ServerConfig
	slots  chan struct{} // 동시에 도는 Git 수의 상한
	limit  time.Duration // 내려갈 때 도는 명령을 기다리는 시간
	log    *log.Logger

	mu      sync.Mutex
	closing bool           // 내려가는 중이라 새 명령을 받지 않는다
	active  sync.WaitGroup // 종료 코드까지 보내지 않은 명령
}

// drainLimit은 내려갈 때 받던 푸시와 내보내기를 기다리는 시간이다. Kubernetes가 기본으로 주는 30초보다 짧아야 한다.
const drainLimit = 20 * time.Second

// enter는 명령 하나를 시작해도 되는지 보고, 되면 센다.
func (s *server) enter() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closing {
		s.active.Add(1)
	}
	return !s.closing
}

// leave는 채널을 닫고 상대도 닫기를 잠깐 기다린다. 바로 내려가면 종료 코드가 전해지지 않을 수 있다.
func (s *server) leave(channel ssh.Channel, reqs <-chan *ssh.Request) {
	defer s.active.Done()
	channel.Close()
	gone := make(chan struct{})
	go func() { ssh.DiscardRequests(reqs); close(gone) }()
	select {
	case <-gone:
	case <-time.After(time.Second):
	}
}

// drain은 새 명령을 막고 도는 명령이 끝나기를 기다린다. limit이 지나면 abort로 끊고 정리할 틈을 준다.
func (s *server) drain(abort func()) {
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	done := make(chan struct{})
	go func() { s.active.Wait(); close(done) }()
	select {
	case <-done:
		return
	case <-time.After(s.limit):
	}
	s.log.Printf("끝나지 않은 푸시나 가져오기를 끊습니다")
	abort()
	select {
	case <-done:
	case <-time.After(6 * time.Second):
	}
}

// authorized는 공개 키 목록 파일(PUSHMAN_AUTHORIZED_KEYS)에서 key를 찾아 그 줄의 설명을 돌려준다.
// 접속할 때마다 읽으므로 목록을 바꾸면 다시 띄우지 않아도 반영된다.
func authorized(file string, key ssh.PublicKey) (string, bool) {
	data, err := os.ReadFile(file)
	if err != nil {
		return "", false
	}
	for len(bytes.TrimSpace(data)) > 0 {
		pub, comment, _, rest, err := ssh.ParseAuthorizedKey(data)
		if err != nil {
			break
		}
		data = rest
		if bytes.Equal(pub.Marshal(), key.Marshal()) {
			name := strings.Map(func(r rune) rune {
				if r < 0x20 || r == 0x7f {
					return -1
				}
				return r
			}, comment)
			if name == "" || len(name) > 100 {
				name = ssh.FingerprintSHA256(key)
			}
			return name, true
		}
	}
	return "", false
}

func newServer(hostKey, keys string, logger *log.Logger) (*server, error) {
	pem, err := os.ReadFile(hostKey)
	if err != nil {
		return nil, fmt.Errorf("%w: PUSHMAN_HOST_KEY의 호스트 키 파일을 읽지 못했습니다", errSettings)
	}
	signer, err := ssh.ParsePrivateKey(pem)
	if err != nil {
		return nil, fmt.Errorf("%w: 호스트 키를 해석하지 못했습니다", errSettings)
	}
	if _, err := os.Stat(keys); err != nil {
		return nil, fmt.Errorf("%w: PUSHMAN_AUTHORIZED_KEYS의 공개 키 목록 파일이 없습니다", errSettings)
	}
	config := &ssh.ServerConfig{
		ServerVersion: "SSH-2.0-PushMan",
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			name, ok := authorized(keys, key)
			if !ok {
				return nil, errors.New("등록되지 않은 키")
			}
			return &ssh.Permissions{Extensions: map[string]string{"pusher": name}}, nil
		},
	}
	config.AddHostKey(signer)
	return &server{config: config, slots: make(chan struct{}, 4), limit: drainLimit, log: logger}, nil
}

// serve는 ctx가 끝날 때까지 접속을 받는다. 끝나면 더 받지 않고, 도는 푸시와 가져오기는 마치게 둔다.
func (s *server) serve(ctx context.Context, l net.Listener) error {
	work, abort := context.WithCancel(context.WithoutCancel(ctx))
	defer abort()
	go func() { <-ctx.Done(); l.Close() }()
	for {
		nc, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				s.drain(abort)
				return nil
			}
			return err
		}
		go s.connection(work, nc)
	}
}

func (s *server) connection(ctx context.Context, nc net.Conn) {
	defer nc.Close()
	nc.SetDeadline(time.Now().Add(20 * time.Second))
	conn, channels, requests, err := ssh.NewServerConn(nc, s.config)
	if err != nil {
		return
	}
	nc.SetDeadline(time.Time{})
	defer conn.Close()
	go ssh.DiscardRequests(requests)
	for incoming := range channels {
		if incoming.ChannelType() != "session" {
			incoming.Reject(ssh.UnknownChannelType, "session만 받습니다")
			continue
		}
		channel, reqs, err := incoming.Accept()
		if err != nil {
			return
		}
		go s.session(ctx, conn.Permissions.Extensions["pusher"], channel, reqs)
	}
}

func (s *server) session(ctx context.Context, pusher string, channel ssh.Channel, reqs <-chan *ssh.Request) {
	defer channel.Close()
	for req := range reqs {
		switch req.Type {
		case "exec":
			var payload struct{ Command string }
			if ssh.Unmarshal(req.Payload, &payload) != nil {
				req.Reply(false, nil)
				return
			}
			req.Reply(true, nil)
			if !s.enter() {
				fmt.Fprint(channel.Stderr(), "PushMan: 서버가 내려가는 중입니다.\n")
				channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{1}))
				return
			}
			defer s.leave(channel, reqs)
			code := s.run(ctx, pusher, payload.Command, channel)
			channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(code)}))
			return
		case "shell":
			req.Reply(true, nil)
			fmt.Fprint(channel.Stderr(), "PushMan: 셸은 없습니다. git push와 git fetch만 받습니다.\r\n")
			channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{1}))
			return
		default:
			if req.WantReply {
				req.Reply(false, nil)
			}
		}
	}
}

// parseCommand는 Git 클라이언트가 보내는 명령에서 하는 일과 저장소 이름을 읽는다.
func parseCommand(command string) (verb, name string, ok bool) {
	for _, v := range []string{"receive-pack", "upload-pack"} {
		for _, prefix := range []string{"git-" + v + " ", "git " + v + " "} {
			if rest, found := strings.CutPrefix(command, prefix); found {
				rest = strings.TrimSpace(rest)
				if len(rest) >= 2 && rest[0] == '\'' && rest[len(rest)-1] == '\'' {
					rest = rest[1 : len(rest)-1]
				}
				rest = strings.TrimSuffix(strings.TrimPrefix(rest, "/"), ".git")
				return v, rest, validName(rest)
			}
		}
	}
	return "", "", false
}

// run은 Git 명령 하나를 돌리고 종료 코드를 돌려준다. 저장소 목록에 있는 저장소만 받는다.
func (s *server) run(ctx context.Context, pusher, command string, channel ssh.Channel) int {
	refuse := func(text string) int {
		fmt.Fprintf(channel.Stderr(), "PushMan: %s\n", text)
		return 1
	}
	verb, name, ok := parseCommand(command)
	if !ok {
		return refuse("git push와 git fetch만 받습니다.")
	}
	r, err := findRepo(name)
	if errors.Is(err, errUnlisted) {
		s.log.Printf("거절: %s %s (%s) 목록에 없음", verb, name, pusher)
		return refuse("저장소 목록에 없는 저장소입니다: " + name)
	}
	if err != nil {
		s.log.Printf("거절: %s %s (%s) %v", verb, name, pusher, err)
		return refuse("저장소 목록을 읽지 못해 받을 수 없습니다. 운영자가 PushMan의 로그를 확인해야 합니다.")
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	case <-ctx.Done():
		return refuse("서버가 내려가는 중입니다.")
	}
	if err := prepare(ctx, r); err != nil {
		s.log.Printf("저장소 준비 실패: %s", name)
		return refuse("저장소를 준비하지 못했습니다.")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-c", "pack.threads=1", "-c", "pack.windowMemory=64m", verb, r.Dir)
	gently(cmd)
	cmd.Env = gitEnv("PUSHMAN_REPO="+r.Name, "PUSHMAN_PUSHER="+pusher)
	cmd.Stdout, cmd.Stderr = channel, channel.Stderr()
	in, err := cmd.StdinPipe()
	if err != nil {
		return refuse("Git을 시작하지 못했습니다.")
	}
	if err := cmd.Start(); err != nil {
		return refuse("Git을 시작하지 못했습니다.")
	}
	go func() { io.Copy(in, channel); in.Close() }()
	err = cmd.Wait()
	s.log.Printf("%s %s (%s) 끝남: %v", verb, name, pusher, err == nil)
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit) && exit.ExitCode() > 0:
		return exit.ExitCode()
	}
	return 1
}
