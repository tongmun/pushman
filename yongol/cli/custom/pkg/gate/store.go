package gate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
)

// event는 기록 한 건이다. Kind는 received, rejected, ready, not-ready, export-started, exported, export-refused, export-failed, policy-changed 중 하나다.
// policy-changed의 Pusher는 정책을 바꾼 사람이다.
// Detail에는 값이 아닌 것만 담는다(파일, 줄, 기준, 문제 목록).
type event struct {
	Kind   string         `json:"kind"`
	Repo   string         `json:"repo"`
	Ref    string         `json:"ref"`
	Old    string         `json:"old"`
	New    string         `json:"new"`
	Pusher string         `json:"pusher"`
	Detail map[string]any `json:"detail"`
}

// store는 기록을 남기는 곳이다. unfinished는 원격의 결과가 적히지 않은 내보내기다.
type store interface {
	record(ctx context.Context, e event) error
	unfinished(ctx context.Context) ([]started, error)
	close()
}

const schema = `CREATE SCHEMA IF NOT EXISTS pushman;
CREATE TABLE IF NOT EXISTS pushman.events(
 id bigserial PRIMARY KEY,
 at timestamptz NOT NULL DEFAULT clock_timestamp(),
 kind text NOT NULL,
 repo text NOT NULL,
 ref text NOT NULL,
 old_rev text NOT NULL,
 new_rev text NOT NULL,
 pusher text NOT NULL,
 detail jsonb NOT NULL,
 sent_at timestamptz);
CREATE INDEX IF NOT EXISTS events_unsent ON pushman.events(id) WHERE sent_at IS NULL;
CREATE TABLE IF NOT EXISTS pushman.policies(
 repo text PRIMARY KEY,
 mode text NOT NULL CHECK (mode IN ('internal','manual')),
 version bigint NOT NULL CHECK (version > 0),
 remote text NOT NULL,
 installation_id bigint NOT NULL,
 repository_id bigint NOT NULL,
 updated_by text NOT NULL,
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 CHECK (installation_id=0 AND repository_id=0 AND remote='' OR installation_id>0 AND repository_id>0 AND remote<>''));`

type postgres struct{ conn *pgx.Conn }

// openStore는 PG 환경변수로 PostgreSQL에 접속한다. 표는 serve가 만든다. 시험에서는 바꿔 끼운다.
var openStore = func(ctx context.Context) (store, error) {
	conn, err := connect(ctx)
	if err != nil {
		return nil, err
	}
	return &postgres{conn}, nil
}

func connect(ctx context.Context) (*pgx.Conn, error) {
	if os.Getenv("PGDATABASE") == "" {
		return nil, errors.New("PGDATABASE를 지정하세요")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, "")
	if err != nil {
		return nil, errors.New("PostgreSQL에 접속하지 못했습니다")
	}
	return conn, nil
}

func (p *postgres) record(ctx context.Context, e event) error {
	detail, err := json.Marshal(e.Detail)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := p.conn.Exec(ctx, `INSERT INTO pushman.events(kind,repo,ref,old_rev,new_rev,pusher,detail) VALUES ($1,$2,$3,$4,$5,$6,$7::jsonb)`,
		e.Kind, e.Repo, e.Ref, e.Old, e.New, e.Pusher, string(detail)); err != nil {
		return errors.New("기록을 남기지 못했습니다")
	}
	return nil
}

func (p *postgres) unfinished(ctx context.Context) ([]started, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	failed := errors.New("기록을 읽지 못했습니다")
	var made bool
	if err := p.conn.QueryRow(ctx, `SELECT to_regclass('pushman.events') IS NOT NULL`).Scan(&made); err != nil {
		return nil, failed
	}
	if !made {
		return nil, nil
	}
	// 끝은 같은 커밋의 앞선 시작을 모두 닫는다. 시작하기 전에 멈춘 것(준비되지 않음, 자격 없음)은 원격의 결과가 아니어서 닫지 않는다.
	rows, err := p.conn.Query(ctx, `SELECT DISTINCT ON (repo,ref,detail->>'remote',new_rev)
 id,extract(epoch FROM clock_timestamp()-at)::float8,kind,repo,ref,old_rev,new_rev,pusher,detail::text FROM pushman.events s
 WHERE kind='export-started' AND NOT EXISTS (SELECT 1 FROM pushman.events e
  WHERE e.id>s.id AND e.repo=s.repo AND e.ref=s.ref AND e.new_rev=s.new_rev AND e.detail->>'remote'=s.detail->>'remote'
  AND (e.kind='exported' OR e.kind='export-refused' AND e.detail->>'reason'=$1 OR e.kind='export-failed' AND e.detail->>'reason' IS DISTINCT FROM $2))
 ORDER BY repo,ref,detail->>'remote',new_rev,id DESC`, reasonDiverged, reasonNoToken)
	if err != nil {
		return nil, failed
	}
	defer rows.Close()
	var out []started
	for rows.Next() {
		var s started
		var age float64
		var detail string
		if err := rows.Scan(&s.id, &age, &s.e.Kind, &s.e.Repo, &s.e.Ref, &s.e.Old, &s.e.New, &s.e.Pusher, &detail); err != nil || json.Unmarshal([]byte(detail), &s.e.Detail) != nil {
			return nil, failed
		}
		s.age = time.Duration(age * float64(time.Second))
		out = append(out, s)
	}
	if rows.Err() != nil {
		return nil, failed
	}
	return out, nil
}

func (p *postgres) close() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	p.conn.Close(ctx)
}
