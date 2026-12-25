package gate

import (
	"context"
	"errors"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// standing은 내보내려는 커밋에서 본 원격 가지의 상태다.
type standing int

const (
	unknown  standing = iota // 원격에 닿지 못했거나 견주지 못했다
	arrived                  // 원격의 끝이 그 커밋이거나 그 커밋을 조상으로 갖는다
	behind                   // 원격에 가지가 없거나 원격의 끝이 그 커밋의 조상이다
	diverged                 // 원격에 그 커밋의 이력에 없는 커밋이 있다
)

// inspect는 원격의 가지를 읽어 tip과 견준다. 원격과 원본 저장소를 바꾸지 않는다.
func inspect(ctx context.Context, r repository, env []string, ref, tip string) standing {
	out, err := git(ctx, r.Dir, env, "ls-remote", r.Export, ref)
	if err != nil {
		return unknown
	}
	head := ""
	for _, line := range strings.Split(string(out), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] == ref {
			head = f[0]
		}
	}
	switch head {
	case "":
		return behind
	case tip:
		return arrived
	}
	if s := compare(ctx, r.Dir, tip, head); s != unknown {
		return s
	}
	return compareFetched(ctx, r, env, ref, tip)
}

// compare는 dir에 있는 두 커밋의 이력을 견준다. 없는 커밋이 있으면 unknown이다.
func compare(ctx context.Context, dir, tip, head string) standing {
	missing, err := git(ctx, dir, nil, "rev-list", "--max-count=1", tip, "^"+head, "--")
	if err != nil {
		return unknown
	}
	if len(missing) == 0 {
		return arrived
	}
	extra, err := git(ctx, dir, nil, "rev-list", "--max-count=1", head, "^"+tip, "--")
	switch {
	case err != nil:
		return unknown
	case len(extra) == 0:
		return behind
	}
	return diverged
}

// compareFetched는 원격에만 있는 커밋을 임시 저장소로 가져와 견준다.
// 들어오는 문을 거치지 않은 객체이므로 원본 저장소에 넣지 않는다.
func compareFetched(ctx context.Context, r repository, env []string, ref, tip string) standing {
	const fetched = "refs/pushman/remote"
	tmp, err := os.MkdirTemp("", "pushman-")
	if err != nil {
		return unknown
	}
	defer os.RemoveAll(tmp)
	if _, err := git(ctx, tmp, nil, "init", "--quiet", "--bare"); err != nil {
		return unknown
	}
	if err := os.WriteFile(filepath.Join(tmp, "objects", "info", "alternates"), []byte(filepath.Join(r.Dir, "objects")+"\n"), 0o600); err != nil {
		return unknown
	}
	if _, err := git(ctx, tmp, env, "fetch", "--quiet", "--no-tags", "--no-auto-maintenance", "--filter=tree:0", r.Export, ref+":"+fetched); err != nil {
		return unknown
	}
	if _, err := git(ctx, tmp, nil, "rev-parse", "--verify", "--quiet", tip+"^{commit}"); err != nil {
		return unknown // 원본에서 없어진 커밋은 이력을 견줄 수 없다.
	}
	return compare(ctx, tmp, tip, fetched)
}

// lost는 원본 저장소에서 tip이 없어졌는지 본다.
func lost(ctx context.Context, r repository, tip string) bool {
	_, err := git(ctx, r.Dir, nil, "rev-parse", "--verify", "--quiet", tip+"^{commit}")
	return err != nil && !errors.Is(err, errCut)
}

var errBusy = errors.New("앞선 내보내기가 아직 끝나지 않았습니다. 잠시 뒤 다시 하세요")

// holdExport는 저장소 하나의 내보내기를 한 번에 하나로 막는다. 닫으면 풀린다.
// 푸시하는 Git에 이 파일을 물려주므로, PushMan이 죽어도 그 Git이 살아 있는 동안에는 풀리지 않는다.
// 그래서 LOCK_UN으로 풀지 않는다. 물려받은 쪽의 잠금까지 풀린다.
func holdExport(ctx context.Context, dir string, wait time.Duration) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, "pushman-export"), os.O_CREATE|os.O_RDWR, 0o640)
	if err != nil {
		return nil, errors.New("내보내기를 잠그지 못했습니다")
	}
	for end := time.Now().Add(wait); ; {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			f.Close()
			return nil, errors.New("내보내기를 잠그지 못했습니다")
		}
		if time.Now().After(end) || ctx.Err() != nil {
			f.Close()
			return nil, errBusy
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// started는 시작만 적히고 끝이 적히지 않은 내보내기다. 같은 커밋을 여러 번 시작했으면 마지막 것이다.
type started struct {
	id  int64
	age time.Duration
	e   event
}

func (s started) of(r repository) bool {
	return s.e.Repo == r.Name && r.Export != "" && s.e.Detail["remote"] == r.Export
}

// 내보내기의 끝에 적는 까닭이다.
const (
	reasonDiverged = "원격에 다른 이력"
	reasonCut      = "도중에 끊김"
	reasonNoToken  = "자격 없음"
)

// settle은 끝이 적히지 않은 내보내기의 결과를 원격에서 확인해 적고, 원격의 상태를 돌려준다.
// 끊긴 푸시를 원격이 마저 처리하고 있을 수 있으므로, 원격에 없다는 것은 overdue일 때만 실패로 적는다.
func settle(ctx context.Context, st store, r repository, env []string, s started, overdue bool) (standing, error) {
	e := s.e
	e.Detail = maps.Clone(e.Detail)
	state := inspect(ctx, r, env, e.Ref, e.New)
	switch {
	case state == arrived:
		e.Kind = "exported"
	case state == diverged:
		e.Kind, e.Detail["reason"] = "export-refused", reasonDiverged
	case state == behind && overdue:
		e.Kind, e.Detail["reason"] = "export-failed", reasonCut
	default:
		return state, nil
	}
	return state, st.record(context.WithoutCancel(ctx), e)
}

const (
	settleEvery = 30 * time.Second // 끝을 모르는 내보내기를 다시 보는 간격
	settleLimit = 15 * time.Second // 확인 하나의 상한. 끊는 시간까지 더해도 exportWait보다 짧아야 다른 가지의 내보내기를 막지 않는다
	remoteSlack = 2 * time.Minute  // Git이 끝난 뒤 원격이 마저 처리하도록 두는 시간

	// settleGrace는 시작을 적은 때부터 원격에 없다고 적기까지 두는 시간이다. 시작을 적은 뒤 확인과 푸시가 저마다 gitTime까지 걸릴 수 있다.
	settleGrace = 2*(gitTime+cutWait+killWait) + remoteSlack
)

// settler는 끝을 모르는 내보내기를 원격에서 확인한다.
// quiet은 저장소마다 앞선 푸시가 살아 있는 것을 마지막으로 본 때다. 죽은 PushMan이 남긴 푸시는 gitTime을 넘겨 돌 수 있다.
type settler struct {
	log   *log.Logger
	since time.Time // 뜬 때. 뜨기 전에 돌던 푸시는 그 직전까지 살아 있었을 수 있다
	quiet map[string]time.Time
}

func newSettler(logger *log.Logger) *settler {
	return &settler{log: logger, since: time.Now(), quiet: map[string]time.Time{}}
}

// overdue는 늦게라도 원격에 닿을 때가 지났는지 본다.
func (t *settler) overdue(s started, now time.Time) bool {
	last := t.since
	if seen, ok := t.quiet[s.e.Repo]; ok {
		last = seen
	}
	return s.age >= settleGrace && now.Sub(last) >= remoteSlack
}

// settling은 뜰 때와 그 뒤 되풀이해 끝을 모르는 내보내기를 확인한다. 다시 내보내지는 않는다.
func settling(ctx context.Context, logger *log.Logger) {
	t := newSettler(logger)
	for ctx.Err() == nil {
		busy, err := t.all(ctx)
		if err != nil && ctx.Err() == nil {
			logger.Printf("내보내기 확인: %v. %v 뒤 다시 합니다", err, settleEvery)
		}
		pause := settleEvery
		if busy {
			pause = 2 * time.Second
		}
		select {
		case <-ctx.Done():
		case <-time.After(pause):
		}
	}
}

// all은 끝을 모르는 내보내기를 한 번씩 확인한다. 앞선 푸시가 아직 살아 있는 것이 있으면 참을 돌려준다.
func (t *settler) all(ctx context.Context) (busy bool, err error) {
	st, err := openStore(ctx)
	if err != nil {
		return false, err
	}
	defer st.close()
	open, err := st.unfinished(ctx)
	if err != nil || len(open) == 0 {
		return false, err
	}
	repos, err := readRepos()
	if err != nil {
		return false, err
	}
	for _, r := range repos {
		if !slices.ContainsFunc(open, func(s started) bool { return s.e.Repo == r.Name }) {
			continue
		}
		p, failed := loadPolicy(ctx, st, r.Name)
		if failed != nil {
			err = failed
			continue
		}
		for _, s := range open {
			if !s.of(p.apply(r)) {
				continue
			}
			state, failed := t.one(ctx, st, r, s)
			if errors.Is(failed, errBusy) {
				t.quiet[r.Name], busy = time.Now(), true
				break
			}
			if failed != nil {
				err = failed // 한 저장소의 실패가 나머지를 막지 않는다.
			}
			if state == unknown && !lost(ctx, r, s.e.New) {
				break // 닿지 않는 원격을 가지마다 기다리면 그동안 이 저장소의 내보내기가 막힌다.
			}
		}
	}
	return busy, err
}

// one은 내보내기 하나를 확인한다. r은 저장소 목록의 것이다. 내부 전용으로 바뀐 뒤에도 앞선 내보내기의 결과는 확인한다.
func (t *settler) one(ctx context.Context, st store, r repository, s started) (standing, error) {
	lock, err := holdExport(ctx, r.Dir, 0)
	if err != nil {
		return unknown, err
	}
	defer lock.Close()
	// 잠그기 전에 정책이 바뀌었거나 다른 쪽이 끝을 적었을 수 있다.
	p, err := loadPolicy(ctx, st, r.Name)
	if err != nil {
		return unknown, err
	}
	r = p.apply(r)
	open, err := st.unfinished(ctx)
	if err != nil {
		return unknown, err
	}
	for _, now := range open {
		if now.id != s.id || !now.of(r) {
			continue
		}
		limited, cancel := context.WithTimeout(ctx, settleLimit)
		defer cancel()
		env, done, err := p.env(limited, r.Export, false)
		if err != nil {
			return unknown, nil // 자격이 없어 확인할 수 없다. 모르는 채로 둔다.
		}
		defer done()
		overdue := t.overdue(now, time.Now())
		state, err := settle(limited, st, r, env, now, overdue)
		if err == nil && (state == arrived || state == diverged || state == behind && overdue) {
			t.log.Printf("내보내기 확인: %s %s %.12s %s", r.Name, s.e.Ref, s.e.New, [...]string{arrived: "원격에 있음", behind: "원격에 없음", diverged: "원격의 이력이 다름"}[state])
		}
		return state, err
	}
	return behind, nil
}

// finishExports는 내려갈 때 도는 내보내기가 끝나기를 limit까지 기다린다.
// 새 내보내기가 시작되지 않게 잠근 채로 돌려준다. 잠금은 SSH 종료 대기를 마칠 때 풀린다.
func finishExports(limit time.Duration, logger *log.Logger) (held []*os.File) {
	repos, err := readRepos()
	if err != nil {
		return nil
	}
	end := time.Now().Add(limit)
	// 목록에 원격이 없어도 정책이 원격을 정했을 수 있다. 내려갈 때 DB를 기다리지 않도록 모두 잠근다.
	for _, r := range repos {
		if _, err := os.Stat(r.Dir); err != nil {
			continue
		}
		lock, err := holdExport(context.Background(), r.Dir, time.Until(end))
		if err != nil {
			logger.Printf("내보내기를 기다리지 못하고 내려갑니다: %s. 다시 뜨면 원격에서 확인합니다", r.Name)
			continue
		}
		held = append(held, lock)
	}
	return held
}
