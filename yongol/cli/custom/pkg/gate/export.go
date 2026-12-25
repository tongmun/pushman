package gate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	tm "github.com/tangine/tangine/go/pkg/tangine"
)

var branchName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)

// Export는 가지 하나를 반출 정책이나 저장소 목록에 정한 원격으로 내보낸다. 이 명령을 실행하는 것이 그 한 번의 결정이다.
// 가지의 끝이 공개할 준비가 되지 않았으면 내보내지 않는다. 강제로 덮어쓰지 않는다.
func Export(c tm.Context, b tm.Backing) error {
	name, err := tm.Arg[string](c, b, "repo")
	if err != nil {
		return err
	}
	branch, err := tm.Arg[string](c, b, "branch")
	if err != nil {
		return err
	}
	// Git은 다른 프로세스 그룹에서 돌아 터미널의 신호를 받지 못한다. Ctrl-C는 cmd가 받아 ctx를 끝낸다.
	signals := []os.Signal{syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		signals = append(signals, syscall.SIGHUP)
	}
	ctx, cancel := signal.NotifyContext(tm.GoContext(c), signals...)
	defer cancel()
	return export(ctx, name, branch, os.Stdout)
}

func export(ctx context.Context, name, branch string, out io.Writer) error {
	r, err := findRepo(name)
	if err != nil {
		return err
	}
	if !branchName.MatchString(branch) || strings.Contains(branch, "..") || strings.HasSuffix(branch, "/") || strings.HasSuffix(branch, ".lock") {
		return errors.New("가지 이름을 확인하세요")
	}
	ref := "refs/heads/" + branch
	found, err := git(ctx, r.Dir, nil, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return fmt.Errorf("%s에 %s 가지가 없습니다", name, branch)
	}
	tip := strings.TrimSpace(string(found))
	st, err := openStore(ctx)
	if err != nil {
		return errors.New("기록을 남길 수 없어 내보내지 않았습니다")
	}
	defer st.close()
	// 원격의 상태는 이 저장소의 앞선 내보내기가 모두 끝난 뒤에 본다. 죽은 PushMan이 남긴 푸시도 기다린다.
	lock, err := holdExport(ctx, r.Dir, exportWait)
	if err != nil {
		return err
	}
	defer lock.Close()
	// 정책은 잠근 뒤에 읽는다. savePolicy도 같은 잠금을 쥐므로 내보내는 동안 바뀌지 않는다.
	p, err := loadPolicy(ctx, st, name)
	if err != nil {
		return errors.New("반출 정책을 읽을 수 없어 내보내지 않았습니다")
	}
	if p.forbids() {
		return fmt.Errorf("%s의 반출 정책이 내부 전용이어서 내보내지 않았습니다", name)
	}
	r = p.apply(r)
	if r.Export == "" {
		return fmt.Errorf("저장소 목록에 %s의 내보낼 원격이 없습니다", name)
	}
	open, err := st.unfinished(ctx)
	if err != nil {
		return errors.New("기록을 읽을 수 없어 내보내지 않았습니다")
	}
	pending := false
	var env []string
	var noToken error
	for _, s := range open {
		if !s.of(r) || s.e.Ref != ref {
			continue
		}
		state := unknown
		if env == nil && noToken == nil {
			asking, cancel := context.WithTimeout(ctx, settleLimit)
			var done func()
			env, done, noToken = p.env(asking, r.Export, false)
			cancel()
			defer done()
		}
		if noToken == nil {
			if state, err = settle(ctx, st, r, env, s, false); err != nil {
				return err
			}
		}
		if state == behind || state == unknown && noToken == nil && lost(ctx, r, s.e.New) {
			// 앞선 푸시가 늦게 닿아도 강제가 아니므로 이번에 바뀐 가지를 되돌리지 못한다. 열어 두면 settling이 정한다.
			pending = true
			continue
		}
		if state == unknown {
			fmt.Fprintf(out, "%s %s: 앞선 내보내기(%.12s)의 결과를 아직 모릅니다. 원격의 주소와 자격을 확인하세요. 원격에 닿으면 다시 확인합니다.\n", name, branch, s.e.New)
			return errors.New("내보내지 않았습니다")
		}
		if state == arrived && s.e.New == tip {
			fmt.Fprintf(out, "%s %s: %.12s까지 %s에 이미 나가 있습니다.\n", name, branch, tip, r.Export)
			return nil
		}
	}
	return ship(ctx, st, r, lock, p, pending, branch, tip, out)
}

// exportWait는 같은 저장소의 앞선 내보내기를 기다리는 시간이다.
const exportWait = 30 * time.Second

// ship은 가지의 끝을 판정해 내보내고 기록한다. 원격에 나갔는지 모르면 끝을 적지 않는다. settling이 원격을 보고 적는다.
// pending은 이 가지의 앞선 내보내기가 아직 원격에 닿을 수 있다는 것이다. 이번 것이 실패해도 원격에 나갈 수 있으므로 실패로 적지 않는다.
func ship(ctx context.Context, st store, r repository, lock *os.File, p repoPolicy, pending bool, branch, tip string, out io.Writer) error {
	name, ref := r.Name, "refs/heads/"+branch
	ready, problems, marks := judge(ctx, r.Dir, nil, tip, r.Name)
	if ctx.Err() != nil {
		return errors.New("도중에 끊겨 내보내지 않았습니다") // 끊긴 판정은 준비되지 않은 것이 아니다.
	}
	detail := map[string]any{"remote": r.Export, "problems": problems, "versions": marks}
	// 끊으라는 신호가 와도 이미 정해진 결과는 적는다.
	finish := func(kind, reason string) error {
		if reason != "" {
			detail["reason"] = reason
		}
		return st.record(context.WithoutCancel(ctx), event{kind, name, ref, "", tip, "", detail})
	}
	if !ready {
		fmt.Fprintf(out, "%s %s: 아직 GitHub에 공개할 상태가 아니어서 내보내지 않았습니다.\n", name, branch)
		for _, p := range problems {
			fmt.Fprintf(out, "  - %s\n", p)
		}
		if err := finish("export-refused", ""); err != nil {
			return err
		}
		return errors.New("내보내지 않았습니다")
	}
	// 쓰기 자격은 공개 준비 판정을 통과한 뒤에만 요청한다.
	asking, cancel := context.WithTimeout(ctx, settleLimit)
	env, done, noToken := p.env(asking, r.Export, true)
	cancel()
	defer done()
	if noToken != nil {
		finish("export-failed", reasonNoToken)
		where := "PUSHMAN_GITHUB_TOKEN_FILE이 가리키는 파일"
		if errors.Is(noToken, errNoApp) {
			where = "GitHub App의 설치와 저장소 연결"
		}
		fmt.Fprintf(out, "%s %s: 내보내지 못했습니다. GitHub 자격이 없습니다(%s).\n", name, branch, where)
		return noToken
	}
	if err := st.record(ctx, event{"export-started", name, ref, "", tip, "", detail}); err != nil {
		return errors.New("기록을 남길 수 없어 내보내지 않았습니다")
	}
	before, cancel := context.WithTimeout(ctx, gitTime)
	state, sent := inspect(before, r, env, ref, tip), false
	cancel()
	if state == behind {
		sent = true
		report, err := gitHolding(ctx, lock, r.Dir, env, "push", "--porcelain", r.Export, tip+":"+ref)
		switch {
		case err == nil:
			state = arrived
		case errors.Is(err, errCut):
			state = unknown
		default:
			state = inspect(ctx, r, env, ref, tip)
			if state == behind && (pending || !refusedPush(report)) {
				state = unknown // 보내던 연결이 끊겼으면 원격이 마저 처리하고 있을 수 있다.
			}
		}
	}
	switch {
	case state == arrived:
		if err := finish("exported", ""); err != nil {
			fmt.Fprintf(out, "%s %s: 내보냈지만 결과 기록을 남기지 못했습니다. 기록은 나중에 원격을 확인해 바로잡습니다.\n", name, branch)
			return err
		}
		if !sent {
			fmt.Fprintf(out, "%s %s: %.12s까지 %s에 이미 나가 있습니다.\n", name, branch, tip, r.Export)
			return nil
		}
		fmt.Fprintf(out, "%s %s: %.12s까지 %s(으)로 내보냈습니다(판 %s).\n", name, branch, tip, r.Export, marks[0].Version)
		return nil
	case state == diverged:
		finish("export-refused", reasonDiverged)
		fmt.Fprintf(out, "%s %s: 원격에만 있는 커밋이 있어 내보내지 않았습니다. 강제로 덮어쓰지 않습니다.\n", name, branch)
		return errors.New("내보내지 않았습니다")
	case state == unknown && (sent || pending):
		fmt.Fprintf(out, "%s %s: 내보냈는지 아직 모릅니다. 원격의 주소와 자격의 권한을 확인하세요. 원격을 다시 확인해 결과를 기록합니다.\n", name, branch)
		return errors.New("내보내기의 결과를 모릅니다")
	case state == unknown:
		finish("export-failed", "원격 확인 실패")
	default:
		finish("export-failed", "푸시 실패")
	}
	fmt.Fprintf(out, "%s %s: 내보내지 못했습니다. 원격의 주소, 자격의 권한, 원격에만 있는 커밋을 확인하세요.\n", name, branch)
	return errors.New("내보내지 못했습니다")
}

// refusedPush는 porcelain 출력에 원격이나 Git이 그 가지를 거절했다는 줄이 있는지 본다.
func refusedPush(report []byte) bool {
	return bytes.HasPrefix(report, []byte("!\t")) || bytes.Contains(report, []byte("\n!\t"))
}

// tokenHost는 개인 토큰을 보내는 단 하나의 상대다. 다른 주소로 내보낼 때는 토큰을 쓰지 않는다.
var tokenHost = "https://github.com"

// exportEnv는 내보낼 때 Git에 주는 환경이다. 원격이 GitHub면 개인 토큰 파일이 있어야 한다.
// 토큰은 Git이 물을 때 셸이 파일에서 읽어 넘긴다. 환경변수, 명령 인자, 원격 주소, 저장소 설정에는 파일 경로만 있고 값은 없다.
func exportEnv(remote string) ([]string, error) {
	if !strings.HasPrefix(remote, tokenHost+"/") {
		return gitEnv(), nil
	}
	file := os.Getenv("PUSHMAN_GITHUB_TOKEN_FILE")
	if data, err := os.ReadFile(file); err != nil || strings.TrimSpace(string(data)) == "" {
		return nil, errors.New("GitHub 자격이 없어 내보내지 않았습니다")
	}
	helper := `!f() { test "$1" = get && printf 'username=x-access-token\npassword=%s\n' "$(cat "$PUSHMAN_GITHUB_TOKEN_FILE")"; }; f`
	return gitEnv(
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=credential.helper", "GIT_CONFIG_VALUE_0=",
		"GIT_CONFIG_KEY_1=credential."+tokenHost+".helper", "GIT_CONFIG_VALUE_1="+helper,
	), nil
}
