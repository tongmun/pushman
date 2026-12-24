package gate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	tm "github.com/tangine/tangine/go/pkg/tangine"
)

var branchName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)

// Export는 가지 하나를 저장소 목록에 정한 원격으로 내보낸다. 이 명령을 실행하는 것이 그 한 번의 결정이다.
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
	return export(tm.GoContext(c), name, branch, os.Stdout)
}

func export(ctx context.Context, name, branch string, out io.Writer) error {
	r, err := findRepo(name)
	if err != nil {
		return err
	}
	if r.Export == "" {
		return fmt.Errorf("저장소 목록에 %s의 내보낼 원격이 없습니다", name)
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
	ready, problems, marks := judge(ctx, r.Dir, nil, tip, r.Name)
	detail := map[string]any{"remote": r.Export, "problems": problems, "versions": marks}
	if !ready {
		fmt.Fprintf(out, "%s %s: 아직 GitHub에 공개할 상태가 아니어서 내보내지 않았습니다.\n", name, branch)
		for _, p := range problems {
			fmt.Fprintf(out, "  - %s\n", p)
		}
		if err := st.record(ctx, event{"export-refused", r.Name, ref, "", tip, "", detail}); err != nil {
			return err
		}
		return errors.New("내보내지 않았습니다")
	}
	if err := st.record(ctx, event{"export-started", r.Name, ref, "", tip, "", detail}); err != nil {
		return errors.New("기록을 남길 수 없어 내보내지 않았습니다")
	}
	env, err := exportEnv(r.Export)
	if err != nil {
		detail["reason"] = "자격 없음"
		st.record(ctx, event{"export-failed", r.Name, ref, "", tip, "", detail})
		fmt.Fprintf(out, "%s %s: 내보내지 못했습니다. GitHub 자격이 없습니다(PUSHMAN_GITHUB_TOKEN_FILE이 가리키는 파일).\n", name, branch)
		return err
	}
	if _, err := git(ctx, r.Dir, env, "push", "--porcelain", r.Export, tip+":"+ref); err != nil {
		detail["reason"] = "푸시 실패"
		st.record(ctx, event{"export-failed", r.Name, ref, "", tip, "", detail})
		fmt.Fprintf(out, "%s %s: 내보내지 못했습니다. 원격의 주소, 자격의 권한, 원격에만 있는 커밋을 확인하세요.\n", name, branch)
		return errors.New("내보내지 못했습니다")
	}
	if err := st.record(ctx, event{"exported", r.Name, ref, "", tip, "", detail}); err != nil {
		fmt.Fprintf(out, "%s %s: 내보냈지만 결과 기록을 남기지 못했습니다.\n", name, branch)
		return err
	}
	fmt.Fprintf(out, "%s %s: %s까지 %s(으)로 내보냈습니다(판 %s).\n", name, branch, tip[:12], r.Export, marks[0].Version)
	return nil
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
