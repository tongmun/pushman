package gate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// 반출 정책의 방식이다. internal은 반출을 막고, manual은 사람이 명시한 반출만 허용한다.
const (
	modeInternal = "internal"
	modeManual   = "manual"
)

var (
	errInvalidPolicy  = errors.New("반출 정책의 값을 확인하세요")
	errPolicyConflict = errors.New("반출 정책이 그 사이에 바뀌었거나 반출 중입니다")
	errUnsettled      = fmt.Errorf("%w: 결과를 모르는 반출이 있어 원격을 바꿀 수 없습니다. 결과가 확인된 뒤 다시 하세요", errPolicyConflict)
	errPolicyRead     = errors.New("반출 정책을 읽지 못했습니다")
	errPolicyWrite    = errors.New("반출 정책을 저장하지 못했습니다")
	errNoApp          = errors.New("GitHub App의 연결을 확인하지 못해 내보내지 않았습니다")
)

// GitHub App에 닿는 두 함수다. 시험에서는 바꿔 끼운다.
var (
	verifyRemote = githubRemote
	appEnv       = githubExportEnv
)

// repoPolicy는 저장소 하나의 반출 정책이다. Mode가 비어 있으면 저장한 정책이 없는 것이고, 저장소 목록만 따르던 기존 동작을 한다.
// Installation이 0이면 저장소 목록의 원격을 쓴다. internal로 바꿔도 앞선 원격을 지우지 않는다. 결과를 모르는 반출을 마저 확인해야 한다.
type repoPolicy struct {
	Mode                     string
	Version                  int64
	Remote                   string
	Installation, Repository int64
}

// policyStore는 반출 정책도 저장하는 store다.
type policyStore interface {
	policy(ctx context.Context, name string) (repoPolicy, error)
	changePolicy(ctx context.Context, email, name string, next repoPolicy, detail map[string]any) error
	summaries(ctx context.Context) (map[string]summary, error)
}

// summary는 저장소의 마지막 푸시와 반출이다. "시각 종류" 꼴이고 종류는 event의 Kind다.
type summary struct{ Push, Export string }

// loadPolicy는 저장소의 정책을 읽는다. 정책을 두지 않는 store에서는 저장한 정책이 없는 것과 같다.
func loadPolicy(ctx context.Context, st store, name string) (repoPolicy, error) {
	if ps, ok := st.(policyStore); ok {
		return ps.policy(ctx, name)
	}
	return repoPolicy{}, nil
}

// apply는 정책이 정한 원격을 r에 넣는다.
func (p repoPolicy) apply(r repository) repository {
	if p.Installation != 0 {
		r.Export = p.Remote
	}
	return r
}

// forbids는 정책이 반출을 막는지 본다. 모르는 방식도 막는다.
func (p repoPolicy) forbids() bool { return p.Mode != "" && p.Mode != modeManual }

// env는 remote에 닿을 때 Git에 주는 환경과, 다 쓴 뒤 부를 함수를 돌려준다.
func (p repoPolicy) env(ctx context.Context, remote string, write bool) ([]string, func(), error) {
	if p.Installation == 0 {
		env, err := exportEnv(remote)
		return env, func() {}, err
	}
	env, done, err := appEnv(ctx, remote, p.Installation, p.Repository, write)
	if done == nil {
		done = func() {}
	}
	if err != nil || env == nil {
		done()
		return nil, func() {}, errNoApp // 까닭에 비밀이 섞였을 수 있어 옮기지 않는다.
	}
	return env, done, nil
}

// view는 밖에 보여도 되는 정책의 값이다. r은 저장소 목록의 것이다.
func (p repoPolicy) view(r repository) map[string]any {
	mode := p.Mode
	if mode == "" {
		mode = modeInternal
		if r.Export != "" {
			mode = modeManual
		}
	}
	out := map[string]any{"mode": mode, "version": p.Version, "remote": "", "installation_id": int64(0), "repository_id": int64(0)}
	if mode == modeManual {
		out["remote"], out["installation_id"], out["repository_id"] = publicRemote(p.apply(r).Export), p.Installation, p.Repository
	}
	return out
}

var githubName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*/[A-Za-z0-9._-]+$`)

// publicRemote는 GitHub 주소에서 owner/repo를 꺼낸다. 다른 주소와 경로는 빈 값이다.
func publicRemote(remote string) string {
	name, ok := strings.CutPrefix(remote, tokenHost+"/")
	name = strings.TrimSuffix(name, ".git")
	if !ok || !githubName.MatchString(name) || strings.HasSuffix(name, "/.") || strings.HasSuffix(name, "/..") {
		return ""
	}
	return name
}

// githubURL은 GitHub가 확인해 준 저장소(owner/repo 또는 그 주소)를 Git이 쓰는 주소로 맞춘다. 꼴이 다르면 빈 값이다.
func githubURL(found string) string {
	name := publicRemote(found)
	if name == "" {
		name = publicRemote(tokenHost + "/" + found)
	}
	if name == "" {
		return ""
	}
	return tokenHost + "/" + name + ".git"
}

// listPolicies는 저장소 목록의 순서대로 정책과 마지막 상태를 돌려준다. GitHub에는 접속하지 않는다.
func listPolicies(ctx context.Context) ([]any, error) {
	repos, err := readRepos()
	if err != nil {
		return nil, err
	}
	st, err := openStore(ctx)
	if err != nil {
		return nil, errPolicyRead
	}
	defer st.close()
	last := map[string]summary{}
	if ps, ok := st.(policyStore); ok {
		if last, err = ps.summaries(ctx); err != nil {
			return nil, err
		}
	}
	out := make([]any, 0, len(repos))
	for _, r := range repos {
		p, err := loadPolicy(ctx, st, r.Name)
		if err != nil {
			return nil, err
		}
		item := p.view(r)
		item["name"], item["configured"] = r.Name, r.Export != ""
		item["last_push"], item["last_export"] = last[r.Name].Push, last[r.Name].Export
		out = append(out, item)
	}
	return out, nil
}

// savePolicy는 version을 보고 고친 정책을 저장하고 새 버전을 돌려준다. 저장한 적이 없는 저장소의 version은 0이다.
// 두 ID가 모두 0인 manual은 저장소 목록의 원격을, 모두 양수인 manual은 GitHub App으로 확인한 저장소를 쓴다.
func savePolicy(ctx context.Context, email, name, mode string, version, installationID, repositoryID int64) (int64, error) {
	if strings.TrimSpace(email) == "" {
		return 0, errors.New("누가 바꾸는지 몰라 반출 정책을 저장하지 않았습니다")
	}
	existing := installationID == 0 && repositoryID == 0
	app := installationID > 0 && repositoryID > 0
	if version < 0 || !(mode == modeInternal && existing || mode == modeManual && (existing || app)) {
		return 0, errInvalidPolicy
	}
	r, err := findRepo(name)
	if errors.Is(err, errUnlisted) {
		return 0, errInvalidPolicy
	}
	if err != nil {
		return 0, err
	}
	if mode == modeManual && existing && r.Export == "" {
		return 0, errInvalidPolicy
	}
	next := repoPolicy{Mode: mode, Installation: installationID, Repository: repositoryID}
	if app {
		found, err := verifyRemote(ctx, email, installationID, repositoryID)
		if err == nil {
			next.Remote = githubURL(found)
		}
		if next.Remote == "" {
			return 0, errNoApp
		}
	}
	st, err := openStore(ctx)
	if err != nil {
		return 0, errPolicyWrite
	}
	defer st.close()
	ps, ok := st.(policyStore)
	if !ok {
		return 0, errPolicyWrite
	}
	// 도는 반출이 끝난 뒤에 바꾼다. 반출은 잠근 뒤에 정책을 읽으므로 바꾼 정책이 다음 반출부터 듣는다.
	lock, err := holdExport(ctx, r.Dir, exportWait)
	if errors.Is(err, errBusy) {
		return 0, fmt.Errorf("%w: %w", errPolicyConflict, err)
	}
	if err != nil {
		return 0, err
	}
	defer lock.Close()
	old, err := ps.policy(ctx, name)
	if err != nil {
		return 0, err
	}
	if old.Version != version {
		return 0, errPolicyConflict
	}
	if mode == modeInternal {
		next.Remote, next.Installation, next.Repository = old.Remote, old.Installation, old.Repository
	}
	next.Version = version + 1
	before := old.apply(r)
	if next.apply(r).Export != before.Export || next.Installation != old.Installation || next.Repository != old.Repository {
		open, err := st.unfinished(ctx)
		if err != nil {
			return 0, err
		}
		for _, s := range open {
			if s.of(before) {
				return 0, errUnsettled // 원격이나 자격이 바뀌면 그 결과를 확인할 길이 없어진다.
			}
		}
	}
	if err := ps.changePolicy(ctx, email, name, next, map[string]any{"from": old.view(r), "to": next.view(r)}); err != nil {
		return 0, err
	}
	return next.Version, nil
}

// has는 pushman의 표가 있는지 본다. 표는 serve가 만든다.
func (p *postgres) has(ctx context.Context, table string) (bool, error) {
	var made bool
	err := p.conn.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, "pushman."+table).Scan(&made)
	return made, err
}

func (p *postgres) policy(ctx context.Context, name string) (repoPolicy, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var out repoPolicy
	made, err := p.has(ctx, "policies")
	if err != nil {
		return out, errPolicyRead
	}
	if !made {
		return out, errPolicyRead // 반출 정책 자체를 확인할 수 없다.
	}
	err = p.conn.QueryRow(ctx, `SELECT mode,version,remote,installation_id,repository_id FROM pushman.policies WHERE repo=$1`, name).
		Scan(&out.Mode, &out.Version, &out.Remote, &out.Installation, &out.Repository)
	if errors.Is(err, pgx.ErrNoRows) {
		return repoPolicy{}, nil
	}
	if err != nil {
		return repoPolicy{}, errPolicyRead
	}
	return out, nil
}

// changePolicy는 정책과 바꾼 기록을 한 트랜잭션으로 남긴다. 저장된 버전이 next의 바로 앞이 아니면 errPolicyConflict다.
func (p *postgres) changePolicy(ctx context.Context, email, name string, next repoPolicy, detail map[string]any) error {
	data, err := json.Marshal(detail)
	if err != nil {
		return errPolicyWrite
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tx, err := p.conn.Begin(ctx)
	if err != nil {
		return errPolicyWrite
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	query := `UPDATE pushman.policies SET mode=$2,version=$3,remote=$4,installation_id=$5,repository_id=$6,updated_by=$7,updated_at=clock_timestamp()
 WHERE repo=$1 AND version=$3::bigint-1`
	if next.Version == 1 {
		query = `INSERT INTO pushman.policies(repo,mode,version,remote,installation_id,repository_id,updated_by) VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT (repo) DO NOTHING`
	}
	tag, err := tx.Exec(ctx, query, name, next.Mode, next.Version, next.Remote, next.Installation, next.Repository, email)
	if err != nil {
		return errPolicyWrite
	}
	if tag.RowsAffected() != 1 {
		return errPolicyConflict
	}
	if _, err := tx.Exec(ctx, `INSERT INTO pushman.events(kind,repo,ref,old_rev,new_rev,pusher,detail) VALUES ('policy-changed',$1,'','','',$2,$3::jsonb)`, name, email, string(data)); err != nil {
		return errPolicyWrite
	}
	if err := tx.Commit(ctx); err != nil {
		return errPolicyWrite
	}
	return nil
}

func (p *postgres) summaries(ctx context.Context) (map[string]summary, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out := map[string]summary{}
	made, err := p.has(ctx, "events")
	if err != nil {
		return nil, errPolicyRead
	}
	if !made {
		return out, nil
	}
	rows, err := p.conn.Query(ctx, `SELECT DISTINCT ON (repo,kind LIKE 'export%') repo,kind LIKE 'export%',kind,at FROM pushman.events
 WHERE kind IN ('received','rejected','ready','not-ready','export-started','exported','export-refused','export-failed')
 ORDER BY repo,kind LIKE 'export%',id DESC`)
	if err != nil {
		return nil, errPolicyRead
	}
	defer rows.Close()
	for rows.Next() {
		var repo, kind string
		var exported bool
		var at time.Time
		if err := rows.Scan(&repo, &exported, &kind, &at); err != nil {
			return nil, errPolicyRead
		}
		s, text := out[repo], at.UTC().Format(time.RFC3339)+" "+kind
		if exported {
			s.Export = text
		} else {
			s.Push = text
		}
		out[repo] = s
	}
	if rows.Err() != nil {
		return nil, errPolicyRead
	}
	return out, nil
}
