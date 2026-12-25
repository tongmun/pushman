// Package gate는 PushMan의 본체다. SSH로 푸시를 받고, Git 훅에서 두 문을 지키고, 기록을 남긴다.
package gate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	tm "github.com/tangine/tangine/go/pkg/tangine"
)

// repository는 PushMan이 가진 원본 저장소 하나다. Export가 비어 있으면 내보낼 곳을 정하지 않은 것이다.
type repository struct{ Name, Dir, Export string }

var (
	repoName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9][A-Za-z0-9._-]*)?$`)
	// http 주소에서는 사용자 이름 자리에 토큰만 적기도 하므로 그 자리를 통째로 받지 않는다.
	withSecret  = regexp.MustCompile(`(?i)://[^/@]*:[^/@]*@|^https?://[^/@]*@`)
	errSettings = errors.New("설정을 확인하세요")
)

// dataDir은 원본 저장소를 두는 고정 디스크의 폴더다.
func dataDir() (string, error) {
	dir := os.Getenv("PUSHMAN_DATA")
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("%w: PUSHMAN_DATA에 저장소를 둘 절대 경로를 지정하세요", errSettings)
	}
	return filepath.Clean(dir), nil
}

// validName은 저장소 이름이 목록에 적을 수 있는 꼴인지 본다. 영문자, 숫자, '.', '_', '-'로 된 한 마디 또는 '/'로 나눈 두 마디다.
func validName(name string) bool {
	return len(name) <= 128 && repoName.MatchString(name) && !strings.Contains(name, "..") && !strings.HasSuffix(name, ".git") && !strings.Contains(name, ".git/")
}

// readRepos는 저장소 목록 파일(PUSHMAN_REPOS)을 읽는다. 한 줄에 "이름 [내보낼 원격]"이다.
func readRepos() ([]repository, error) {
	data, err := dataDir()
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(os.Getenv("PUSHMAN_REPOS"))
	if err != nil {
		return nil, fmt.Errorf("%w: PUSHMAN_REPOS의 저장소 목록 파일을 읽지 못했습니다", errSettings)
	}
	var out []repository
	seen := map[string]bool{}
	for i, line := range strings.Split(string(raw), "\n") {
		f := strings.Fields(strings.SplitN(line, "#", 2)[0])
		if len(f) == 0 {
			continue
		}
		// 까닭에 그 줄의 내용은 적지 않는다. 비밀번호나 토큰을 잘못 적은 줄일 수 있다.
		refuse := func(why string) ([]repository, error) {
			return nil, fmt.Errorf("%w: 저장소 목록 %d행: %s", errSettings, i+1, why)
		}
		switch {
		case len(f) > 2:
			return refuse("이름과 원격 말고 다른 것이 있습니다")
		case !validName(f[0]):
			return refuse("저장소 이름의 형식이 맞지 않습니다")
		case seen[f[0]]:
			return refuse("앞에 나온 저장소 이름입니다")
		}
		r := repository{Name: f[0], Dir: filepath.Join(data, "repos", filepath.FromSlash(f[0])+".git")}
		if len(f) == 2 {
			if withSecret.MatchString(f[1]) {
				return refuse("원격 주소에 비밀번호나 토큰을 적을 수 없습니다(http·https 주소에는 '@' 앞의 사용자도 적지 않습니다)")
			}
			if strings.HasPrefix(f[1], "-") {
				return refuse("원격 주소가 '-'로 시작할 수 없습니다")
			}
			r.Export = f[1]
		}
		seen[r.Name] = true
		out = append(out, r)
	}
	return out, nil
}

var errUnlisted = errors.New("저장소 목록에 없는 저장소입니다")

// findRepo는 목록에 있는 저장소를 이름으로 찾는다. 목록에 없으면 errUnlisted다.
func findRepo(name string) (repository, error) {
	all, err := readRepos()
	if err != nil {
		return repository{}, err
	}
	for _, r := range all {
		if r.Name == name {
			return r, nil
		}
	}
	return repository{}, fmt.Errorf("%w: %q", errUnlisted, name)
}

// prepare는 원본 저장소가 없으면 만들고 두 훅을 지금 실행 파일로 맞춘다. 있는 저장소의 내용은 건드리지 않는다.
func prepare(ctx context.Context, r repository) error {
	if _, err := os.Stat(filepath.Join(r.Dir, "HEAD")); err != nil {
		if err := os.MkdirAll(filepath.Dir(r.Dir), 0o750); err != nil {
			return err
		}
		if _, err := git(ctx, "", nil, "init", "--quiet", "--bare", "--initial-branch=main", r.Dir); err != nil {
			return err
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	for _, name := range []string{"pre-receive", "post-receive"} {
		script := "#!/bin/sh\nexec '" + strings.ReplaceAll(exe, "'", `'\''`) + "' hook " + name + "\n"
		path := filepath.Join(r.Dir, "hooks", name)
		if old, err := os.ReadFile(path); err == nil && string(old) == script {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(script), 0o750); err != nil {
			return err
		}
		if err := os.Chmod(path, 0o750); err != nil {
			return err
		}
	}
	return nil
}

// gitEnv는 Git을 부를 때의 환경이다. 사용자와 시스템의 Git 설정을 읽지 않고 암호를 묻지 않는다.
func gitEnv(extra ...string) []string {
	env := append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_NO_REPLACE_OBJECTS=1", "LC_ALL=C")
	return append(env, extra...)
}

const gitLimit = 8 << 20

// gitTime은 Git 명령 하나의 시간 상한이다. 끊을 때는 SIGTERM 뒤에 cutWait, SIGKILL 뒤에 killWait까지 기다린다.
const (
	gitTime  = 2 * time.Minute
	cutWait  = 5 * time.Second
	killWait = time.Second
)

// errCut은 Git이 스스로 끝나지 않고 시간이나 신호로 끊긴 것이다.
var errCut = errors.New("도중에 끊김")

// git은 dir에서 Git 명령 하나를 돌려 표준 출력을 돌려준다. 출력은 8MiB까지만 받는다. 실패해도 그때까지의 출력을 돌려준다.
func git(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	return gitHolding(ctx, nil, dir, env, args...)
}

// gitHolding은 git과 같고, held를 Git과 그 자식에게 물려준다.
func gitHolding(ctx context.Context, held *os.File, dir string, env []string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTime)
	defer cancel()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if env == nil {
		env = gitEnv()
	}
	cmd.Env = env
	if held != nil {
		cmd.ExtraFiles = []*os.File{held}
	}
	var out, fail bytes.Buffer
	cmd.Stdout, cmd.Stderr = &capped{w: &out, left: gitLimit}, &capped{w: &fail, left: 4096}
	err := runGroup(ctx, cmd, true)
	if errors.Is(err, errLeft) {
		return nil, fmt.Errorf("git %s 실패: %w", args[0], errCut) // 남은 출력이 아직 버퍼에 쓰일 수 있다.
	}
	if err != nil {
		var exit *exec.ExitError
		if ctx.Err() != nil || errors.As(err, &exit) && exit.ExitCode() < 0 {
			return out.Bytes(), fmt.Errorf("git %s 실패: %w", args[0], errCut)
		}
		return out.Bytes(), fmt.Errorf("git %s 실패: %s", args[0], strings.TrimSpace(fail.String()))
	}
	return out.Bytes(), nil
}

// errLeft는 SIGKILL 뒤에도 출력을 다 옮기지 못해 두고 떠난 것이다.
var errLeft = errors.New("끊은 명령이 정리되지 않음")

// runGroup은 cmd를 자기 프로세스 그룹에서 끝까지 돌린다. 스스로 끝나면 남은 출력은 얼마가 걸려도 다 옮긴다.
// ctx가 끝나면 SIGTERM을 보내고, 그래도 남은 것이 있으면 그룹 전체에 SIGKILL을 보낸다. Git의 자식이 남으면 물려받은 잠금을 계속 쥔다.
// 처음부터 SIGKILL을 보내면 Git이 잠금 파일을 남겨 그 가지에 다시 쓰지 못한다.
// all이 거짓이면 SIGTERM은 cmd에만 보낸다. 터미널의 신호는 이 그룹에 닿지 않으므로 부르는 쪽이 받아 ctx를 끝내야 한다.
func runGroup(ctx context.Context, cmd *exec.Cmd, all bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	group := -cmd.Process.Pid
	if all {
		syscall.Kill(group, syscall.SIGTERM)
	} else {
		cmd.Process.Signal(syscall.SIGTERM)
	}
	for end := time.Now().Add(cutWait); time.Now().Before(end) && syscall.Kill(group, 0) == nil; {
		time.Sleep(20 * time.Millisecond)
	}
	syscall.Kill(group, syscall.SIGKILL)
	select {
	case err := <-done:
		return err
	case <-time.After(killWait):
		return errLeft
	}
}

// capped는 정한 크기까지만 쓰고 나머지는 버린다.
type capped struct {
	w    *bytes.Buffer
	left int
}

func (c *capped) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) > c.left {
		p = p[:c.left]
	}
	c.left -= len(p)
	c.w.Write(p)
	return n, nil
}

// Funcs는 Tangdown 업무가 부르는 함수다.
var Funcs = tm.Registry{
	"WebEnabled":     {Fn: WebEnabled, Usage: "in: {}\n"},
	"Serve":          {Fn: Serve, Usage: "in: {}\nout: {}\n"},
	"Open":           {Fn: Open, Usage: "in: {}\nout: {}\n"},
	"Close":          {Fn: Close, Usage: "in: {}\nout: {}\n"},
	"Admit":          {Fn: Admit, Usage: "in: {email: string}\nout: {email: string}\n"},
	"Page":           {Fn: Page, Usage: "in: {code: string, state: string, error: string, error-description: string, error-uri: string}\nout: {content: string, policy: string}\n"},
	"ListRepos":      {Fn: ListRepos, Usage: "in: {}\nout: {repos: any}\n"},
	"SavePolicy":     {Fn: SavePolicy, Usage: "in: {email: string, name: string, mode: string, version: int64, installation-id: int64, repository-id: int64}\nout: {version: int64}\n"},
	"GitHubList":     {Fn: GitHubList, Usage: "in: {email: string}\nout: {enabled: bool, install-url: string, connected: bool, installations: any}\n"},
	"GitHubStart":    {Fn: GitHubStart, Usage: "in: {email: string}\nout: {authorize-url: string}\n"},
	"GitHubCallback": {Fn: GitHubCallback, Usage: "in: {email: string, code: string, state: string}\nout: {connected: bool}\n"},
	"Hook":           {Fn: Hook, Usage: "in: {name: string}\nout: {}\n"},
	"Export":         {Fn: Export, Usage: "in: {repo: string, branch: string}\nout: {}\n"},
}
