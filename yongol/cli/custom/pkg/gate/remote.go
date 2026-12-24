package gate

import (
	"context"
	"errors"
	"log"
	"maps"
	"os"
	"path/filepath"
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
		if errors.Is(err, errCut) {
			return unknown
		}
		return diverged // 원격의 이력을 다 받았는데도 그 커밋이 없다.
	}
	return compare(ctx, tmp, tip, fetched)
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

// started는 시작만 적히고 끝이 적히지 않은 내보내기다.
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
)

// settle은 끝이 적히지 않은 내보내기의 결과를 원격에서 확인해 적고, 적은 종류를 돌려준다. 아직 모르면 비어 있다.
// 끊긴 푸시를 원격이 마저 처리하고 있을 수 있으므로, 원격에 없다는 것은 시작한 지 grace가 지났을 때만 적는다.
func settle(ctx context.Context, st store, r repository, env []string, s started, grace time.Duration) (string, error) {
	e := s.e
	e.Detail = maps.Clone(e.Detail)
	switch inspect(ctx, r, env, e.Ref, e.New) {
	case arrived:
		e.Kind = "exported"
	case diverged:
		e.Kind, e.Detail["reason"] = "export-refused", reasonDiverged
	case behind:
		if s.age < grace {
			return "", nil
		}
		e.Kind, e.Detail["reason"] = "export-failed", reasonCut
	default:
		return "", nil
	}
	return e.Kind, st.record(ctx, e)
}

// 끝을 모르는 내보내기를 다시 보는 간격과, 원격에 없다고 적기까지 두는 시간이다.
var (
	settleEvery = 30 * time.Second
	settleGrace = 2 * time.Minute
)

// settling은 뜰 때와 그 뒤 되풀이해 끝을 모르는 내보내기를 확인한다. 다시 내보내지는 않는다.
func settling(ctx context.Context, logger *log.Logger) {
	for ctx.Err() == nil {
		busy, err := settleAll(ctx, logger)
		if err != nil && ctx.Err() == nil {
			logger.Printf("내보내기 확인: %v. %v 뒤 다시 합니다", err, settleEvery)
		}
		pause := settleEvery
		if busy {
			pause = min(pause, 2*time.Second)
		}
		select {
		case <-ctx.Done():
		case <-time.After(pause):
		}
	}
}

// settleAll은 끝을 모르는 내보내기를 한 번씩 확인한다. 앞선 푸시가 아직 살아 있는 것이 있으면 참을 돌려준다.
func settleAll(ctx context.Context, logger *log.Logger) (busy bool, err error) {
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
		for _, s := range open {
			if !s.of(r) {
				continue
			}
			kind, failed := settleOne(ctx, st, r, s)
			switch {
			case errors.Is(failed, errBusy):
				busy = true
			case failed != nil:
				err = failed // 한 저장소의 실패가 나머지를 막지 않는다.
			case kind != "":
				logger.Printf("내보내기 확인: %s %s %s", r.Name, s.e.Ref, kind)
			}
		}
	}
	return busy, err
}

func settleOne(ctx context.Context, st store, r repository, s started) (string, error) {
	env, err := exportEnv(r.Export)
	if err != nil {
		return "", nil // 자격이 없어 확인할 수 없다. 모르는 채로 둔다.
	}
	lock, err := holdExport(ctx, r.Dir, 0)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	// 잠그기 전에 다른 쪽이 끝을 적었을 수 있다.
	open, err := st.unfinished(ctx)
	if err != nil {
		return "", err
	}
	for _, now := range open {
		if now.id == s.id {
			return settle(ctx, st, r, env, now, settleGrace)
		}
	}
	return "", nil
}

// finishExports는 내려갈 때 도는 내보내기가 끝나기를 limit까지 기다린다.
// 새 내보내기가 시작되지 않게 잠근 채로 돌려준다. 잠금은 프로세스가 끝날 때 풀린다.
func finishExports(limit time.Duration, logger *log.Logger) (held []*os.File) {
	repos, err := readRepos()
	if err != nil {
		return nil
	}
	end := time.Now().Add(limit)
	for _, r := range repos {
		if r.Export == "" {
			continue
		}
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
