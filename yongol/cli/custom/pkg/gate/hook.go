package gate

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	tm "github.com/tangine/tangine/go/pkg/tangine"
	"pushman/internal/tangdown/cli/services/policy"
	"pushman/pkg/secretscan"
)

// update는 푸시가 바꾸려는 가지나 태그 하나다.
type update struct{ Old, New, Ref string }

var object = regexp.MustCompile(`^[0-9a-f]{40,64}$`)

type verdict func(tm.Context, tm.Backing) (float64, any)

func holds(c tm.Context, v verdict) bool { n, _ := v(c, nil); return n > 0 }

// gatekeeper는 훅 한 번의 일이다. dir은 원본 저장소, out은 푸시한 쪽에 보이는 출력이다.
type gatekeeper struct {
	repo, pusher, dir string
	env               []string
	out               io.Writer
}

func (g gatekeeper) say(format string, a ...any) { fmt.Fprintf(g.out, format+"\n", a...) }

// Hook은 Git이 부르는 pre-receive와 post-receive다. 바뀔 가지와 태그는 표준 입력으로 받는다.
func Hook(c tm.Context, b tm.Backing) error {
	name, err := tm.Arg[string](c, b, "name")
	if err != nil {
		return err
	}
	return runHook(tm.GoContext(c), name)
}

func runHook(ctx context.Context, name string) error {
	g := gatekeeper{repo: os.Getenv("PUSHMAN_REPO"), pusher: os.Getenv("PUSHMAN_PUSHER"), dir: ".", env: gitEnv(), out: os.Stderr}
	if !validName(g.repo) {
		return errors.New("PushMan: PushMan이 받은 푸시에서만 도는 훅입니다")
	}
	updates, err := readUpdates(os.Stdin)
	if err != nil {
		return err
	}
	switch name {
	case "pre-receive":
		return g.before(ctx, updates)
	case "post-receive":
		g.after(ctx, updates)
		return nil
	}
	return errors.New("PushMan: pre-receive와 post-receive만 받습니다")
}

func readUpdates(r io.Reader) ([]update, error) {
	var out []update
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 3 || !object.MatchString(f[0]) || !object.MatchString(f[1]) || !strings.HasPrefix(f[2], "refs/") {
			return nil, errors.New("PushMan: 훅 입력을 해석하지 못했습니다")
		}
		out = append(out, update{f[0], f[1], f[2]})
	}
	return out, sc.Err()
}

func gone(rev string) bool { return strings.Trim(rev, "0") == "" }

// before는 들어오는 문이다. 비밀로 보이는 값이 있으면 오류를 돌려주고, Git은 푸시 전체를 받지 않는다.
// 기록을 남길 수 없거나 다 검사하지 못해도 받지 않는다.
func (g gatekeeper) before(ctx context.Context, updates []update) error {
	facts := tm.NewContext()
	st, err := openStore(ctx)
	// 서버의 첫 연결이 실패하면 DB가 돌아와도 relay의 다음 시도까지 기록 표가 없을 수 있다.
	// 읽기와 반출은 건드리지 않고 수신 직전에만 사건 기록 가능 여부를 확인한다.
	if pg, ok := st.(*postgres); ok && err == nil {
		check, cancel := context.WithTimeout(ctx, 10*time.Second)
		var ready bool
		err = pg.conn.QueryRow(check, `SELECT COALESCE(has_table_privilege(to_regclass('pushman.events'), 'INSERT'), false)`).Scan(&ready)
		cancel()
		if err != nil || !ready {
			pg.close()
			st = nil
			err = errors.New("기록 표 준비 필요")
		}
	}
	facts.Set("record", map[string]any{"open": err == nil})
	var hits []hit
	if err == nil {
		defer st.close()
		var news []string
		for _, u := range updates {
			if !gone(u.New) {
				news = append(news, u.New)
			}
		}
		var scanErr error
		hits, scanErr = incoming(ctx, g.dir, g.env, news, secretscan.New(secretscan.Examples()))
		facts.Set("scan", map[string]any{"complete": scanErr == nil, "found": len(hits) > 0})
	}
	if holds(facts, policy.CheckingPusiBateum) {
		return nil
	}
	reason := "검사하지 못함"
	switch {
	case holds(facts, policy.CheckingGirokhalSuEopeum):
		reason = "기록할 수 없음"
		g.say("PushMan: 받지 않았습니다. 기록을 남길 수 없습니다. 잠시 뒤 다시 푸시하세요.")
	case holds(facts, policy.CheckingBimilIteum):
		reason = "비밀 있음"
		g.say("PushMan: 받지 않았습니다. 비밀로 보이는 값이 있습니다.")
		for _, h := range hits {
			g.say("  %s %s:%d  %s (%s)", h.Commit, h.File, h.Line, secretscan.Describe(h.Rule), h.Rule)
		}
		if len(hits) == hitLimit {
			g.say("  걸린 곳이 많아 %d곳까지만 적었습니다.", hitLimit)
		}
		g.say("그 값을 이력에서 지우고 다시 푸시하세요. 예시 값이 필요하면 예시 값 규격에 있는 값을 씁니다. 승인으로 통과시키는 길은 없습니다.")
	default:
		g.say("PushMan: 받지 않았습니다. 들어오는 커밋을 다 검사하지 못했습니다.")
	}
	if st != nil {
		for _, u := range updates {
			if err := st.record(ctx, event{"rejected", g.repo, u.Ref, u.Old, u.New, g.pusher, map[string]any{"reason": reason, "hits": hits}}); err != nil {
				g.say("PushMan: 거절한 기록을 남기지 못했습니다.")
				break
			}
		}
	}
	return errors.New("PushMan: 푸시를 받지 않았습니다(" + reason + ")")
}

// after는 받은 푸시를 기록하고, 바뀐 가지의 끝이 공개할 준비가 됐는지 알린다. 푸시를 되돌리지 않는다.
func (g gatekeeper) after(ctx context.Context, updates []update) {
	st, err := openStore(ctx)
	if err != nil {
		g.say("PushMan: 받았지만 기록을 남기지 못했습니다.")
		st = nil
	} else {
		defer st.close()
	}
	record := func(e event) {
		if st != nil && st.record(ctx, e) != nil {
			g.say("PushMan: 받았지만 기록을 남기지 못했습니다.")
			st.close()
			st = nil
		}
	}
	tips := map[string]string{}
	var order []string
	note := func(ref, tip string) {
		if _, ok := tips[ref]; !ok {
			order = append(order, ref)
		}
		tips[ref] = tip
	}
	for _, u := range updates {
		record(event{"received", g.repo, u.Ref, u.Old, u.New, g.pusher, map[string]any{}})
		switch {
		case gone(u.New):
		case strings.HasPrefix(u.Ref, "refs/heads/"):
			note(u.Ref, u.New)
		case strings.HasPrefix(u.Ref, "refs/tags/"):
			// 태그가 붙으면 그 커밋이 끝인 가지의 판 표기가 달라질 수 있다.
			target, err := git(ctx, g.dir, g.env, "rev-parse", "--verify", "--quiet", u.New+"^{commit}")
			heads, err2 := git(ctx, g.dir, g.env, "for-each-ref", "--format=%(objectname) %(refname)", "refs/heads")
			if err != nil || err2 != nil {
				continue
			}
			for _, line := range strings.Split(strings.TrimSpace(string(heads)), "\n") {
				if f := strings.Fields(line); len(f) == 2 && f[0] == strings.TrimSpace(string(target)) {
					note(f[1], f[0])
				}
			}
		}
	}
	for _, ref := range order {
		branch := strings.TrimPrefix(ref, "refs/heads/")
		ready, problems, marks := judge(ctx, g.dir, g.env, tips[ref], g.repo)
		detail := map[string]any{"problems": problems, "versions": marks}
		if ready {
			g.say("PushMan: %s을(를) 받았습니다. GitHub에 공개할 준비가 됐습니다(판 %s). 내보내기는 따로 결정합니다.", branch, marks[0].Version)
			record(event{"ready", g.repo, ref, "", tips[ref], g.pusher, detail})
			continue
		}
		g.say("PushMan: %s을(를) 받았습니다. 아직 GitHub에 공개할 상태가 아닙니다.", branch)
		for _, p := range problems {
			g.say("  - %s", p)
		}
		record(event{"not-ready", g.repo, ref, "", tips[ref], g.pusher, detail})
	}
}

// judge는 나가는 문이다. commit의 파일들을 읽어 정책으로 판정하고, 준비되지 않았으면 까닭을 적는다.
func judge(ctx context.Context, dir string, env []string, commit, name string) (bool, []string, []mark) {
	r, err := observe(ctx, dir, env, commit, name)
	if err != nil {
		r.Gaps = append(r.Gaps, "커밋의 파일 목록을 읽지 못함")
	}
	facts := tm.NewContext()
	facts.Set("docs", r.facts())
	if holds(facts, policy.CheckingGonggaeJunbidoem) {
		return true, []string{}, r.Marks
	}
	var marks []string
	for _, m := range r.Marks {
		marks = append(marks, m.Source+" "+m.Version)
	}
	unnoticed := r.Unnoticed
	if len(unnoticed) > 10 {
		unnoticed = append(append([]string{}, unnoticed[:10]...), fmt.Sprintf("외 %d개", len(r.Unnoticed)-10))
	}
	problems := []string{}
	for _, c := range []struct {
		verdict verdict
		text    string
	}{
		{policy.CheckingHwakinhajiMotham, "확인하지 못한 것이 있습니다: " + strings.Join(r.Gaps, ", ")},
		{policy.CheckingRaiseonseuEopeum, "최상위에 LICENSE가 없습니다"},
		{policy.CheckingREADMEEopeum, "최상위에 README가 없습니다"},
		{policy.CheckingNOTICEEopeum, "의존성이 있는데 최상위에 NOTICE가 없습니다"},
		{policy.CheckingNOTICEePpajinUijonseong, "NOTICE에 없는 의존성이 있습니다: " + strings.Join(unnoticed, ", ")},
		{policy.CheckingPanPyogiEopeum, "판을 적은 곳을 찾지 못했습니다(용골 명세, package.json, pyproject.toml, Cargo.toml, README, 가지 끝의 태그)"},
		{policy.CheckingPanPyogiDareum, "판 표기가 서로 다릅니다: " + strings.Join(marks, ", ")},
	} {
		if holds(facts, c.verdict) {
			problems = append(problems, c.text)
		}
	}
	return false, problems, r.Marks
}
