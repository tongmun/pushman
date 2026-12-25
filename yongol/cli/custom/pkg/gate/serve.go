package gate

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	tm "github.com/tangine/tangine/go/pkg/tangine"
	"github.com/tongmun/tongmun/go/pkg/tongmun"
)

// listening은 떠 있는 SSH 서버다. done이 닫힌 뒤에만 err와 held를 읽는다.
type listening struct {
	l       net.Listener
	cancel  context.CancelFunc // SSH를 내린다
	release context.CancelFunc // SIGTERM을 그만 받는다
	done    chan struct{}
	err     error
	held    []*os.File // 끝날 때까지 쥐는 내보내기 잠금
}

// opened는 Open이 띄우고 Close가 내리는 SSH다.
var (
	openedMu sync.Mutex
	opened   *listening
)

// Serve는 SSH만 띄우고 끝날 때까지 기다린다.
func Serve(c tm.Context, _ tm.Backing) error {
	s, err := listen(tm.GoContext(c), nil)
	if err != nil {
		return err
	}
	return s.wait()
}

// Open은 SSH를 띄우고 바로 돌아온다. 이어서 HTTP 서버를 돌리고, 그것이 끝나면 Close를 부른다.
// SSH가 도중에 실패하면 자기 프로세스에 SIGTERM을 보내 HTTP 서버도 내려가게 한다. 실패의 까닭은 Close가 돌려준다.
func Open(c tm.Context, _ tm.Backing) error {
	openedMu.Lock()
	defer openedMu.Unlock()
	if opened != nil {
		return errors.New("SSH가 이미 떠 있습니다")
	}
	s, err := listen(tm.GoContext(c), func() { syscall.Kill(os.Getpid(), syscall.SIGTERM) })
	if err != nil {
		return err
	}
	opened = s
	return nil
}

// Close는 Open이 띄운 SSH를 내리고, 받던 푸시와 도는 내보내기를 기다린 뒤 SSH의 결과를 돌려준다. 띄운 것이 없으면 아무 일도 하지 않는다.
func Close(_ tm.Context, _ tm.Backing) error {
	openedMu.Lock()
	s := opened
	opened = nil
	openedMu.Unlock()
	if s == nil {
		return nil
	}
	s.cancel()
	return s.wait()
}

// wait는 SSH가 끝나기를 기다린다.
func (s *listening) wait() error {
	<-s.done
	s.cancel()
	s.release()
	for _, lock := range s.held {
		_ = lock.Close()
	}
	return s.err
}

// listen은 SSH를 띄운다. 기록의 표를 만들고, MsgMan 연결이 설정돼 있으면 기록을 MsgMan에 발행한다.
// PostgreSQL이나 MsgMan에 닿지 않아도 SSH는 뜬다. PostgreSQL에 닿지 않는 동안 푸시는 들어오는 문에서 "기록할 수 없음"으로 거절된다.
// failed는 SSH가 도중에 실패했을 때 부른다. nil이면 부르지 않는다.
func listen(parent context.Context, failed func()) (_ *listening, err error) {
	// Kubernetes는 파드를 내릴 때 SIGTERM을 보낸다.
	signaled, release := signal.NotifyContext(parent, syscall.SIGTERM)
	ctx, cancel := context.WithCancel(signaled)
	defer func() {
		if err != nil {
			cancel()
			release()
		}
	}()
	logger := log.New(os.Stderr, "pushman: ", log.LstdFlags)
	repos, err := readRepos()
	if err != nil {
		return nil, err
	}
	for _, r := range repos {
		if err := prepare(ctx, r); err != nil {
			return nil, fmt.Errorf("저장소 %s를 준비하지 못했습니다: %v", r.Name, err)
		}
	}
	srv, err := newServer(os.Getenv("PUSHMAN_HOST_KEY"), os.Getenv("PUSHMAN_AUTHORIZED_KEYS"), logger)
	if err != nil {
		return nil, err
	}
	l, err := net.Listen("tcp", os.Getenv("PUSHMAN_LISTEN"))
	if err != nil {
		return nil, fmt.Errorf("%w: PUSHMAN_LISTEN에 받을 주소(예: 0.0.0.0:2222)를 지정하세요", errSettings)
	}
	logger.Printf("SSH %s, 저장소 %d개", l.Addr(), len(repos))
	go background(ctx, logger)
	go settling(ctx, logger)
	// 파드 안에서 따로 실행한 내보내기는 이 프로세스가 끝나면 함께 죽는다. 받던 푸시와 나란히 기다린다.
	exports := make(chan []*os.File, 1)
	go func() { <-ctx.Done(); exports <- finishExports(drainLimit, logger) }()
	s := &listening{l: l, cancel: cancel, release: release, done: make(chan struct{})}
	go func() {
		if s.err = srv.serve(ctx, l); s.err == nil {
			s.held = <-exports
			close(s.done)
			return
		}
		logger.Printf("SSH가 멈췄습니다: %v", s.err)
		cancel()
		close(s.done)
		if failed != nil {
			// 받는 이가 없으면 이 신호로 프로세스가 끝나도록 먼저 신호를 놓는다.
			release()
			failed()
		}
	}()
	return s, nil
}

// background는 기록의 표를 만들고 MsgMan 발행을 돈다. 실패하면 30초 뒤 다시 한다.
func background(ctx context.Context, logger *log.Logger) {
	for ctx.Err() == nil {
		if err := relay(ctx, logger); err != nil && ctx.Err() == nil {
			logger.Printf("기록·MsgMan: %v. 30초 뒤 다시 합니다", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(30 * time.Second):
		}
	}
}

// topics는 MsgMan에 발행하는 기록의 종류와 주제다.
var topics = map[string]string{
	"received":  "git.push.received",
	"rejected":  "git.push.rejected",
	"ready":     "git.publish.ready",
	"not-ready": "git.publish.not-ready",
}

// publisher는 공용 통문 클라이언트에서 쓰는 부분이다.
type publisher interface {
	Publish(context.Context, tongmun.Message) error
	Close() error
}

// checkAddress는 MsgMan의 주소일 수 없는 것을 접속하기 전에 거른다. 나머지 꼴은 공용 클라이언트가 접속하기 전에 본다.
// IP나 다른 이름으로 적은 통문은 이름만으로 알 수 없다. 그때는 서버 인증서의 CA와 이름 검증이 막는다.
func checkAddress(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "wss" {
		return errors.New("MsgMan 주소는 wss://<이름>:<포트>/ws 꼴이어야 합니다. 평문으로는 접속하지 않습니다")
	}
	name := strings.Split(strings.TrimSuffix(strings.ToLower(u.Hostname()), "."), ".")
	service := name[0] == "tongmun" || name[0] == "tongmun-https"
	if service && (len(name) == 1 || name[1] == "tongmun" && (len(name) == 2 || name[2] == "svc")) {
		return errors.New("TONGMUN_CLIENT_URL이 통문 서비스를 가리킵니다. MsgMan의 주소로 바꾸세요")
	}
	return nil
}

// dial은 TONGMUN_CLIENT_* 환경변수로 MsgMan에 직접 접속한다. 주소가 틀리면 접속을 시도하지 않는다.
var dial = func(ctx context.Context) (publisher, error) {
	if err := checkAddress(os.Getenv("TONGMUN_CLIENT_URL")); err != nil {
		return nil, err
	}
	ca, err := os.ReadFile(os.Getenv("TONGMUN_CLIENT_CA_FILE"))
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(ca) {
		return nil, errors.New("MsgMan 서버 CA를 읽지 못했습니다")
	}
	cert, err := tls.LoadX509KeyPair(os.Getenv("TONGMUN_CLIENT_CERT_FILE"), os.Getenv("TONGMUN_CLIENT_KEY_FILE"))
	if err != nil {
		return nil, errors.New("MsgMan 클라이언트 인증서를 읽지 못했습니다")
	}
	var publish []string
	for _, kind := range []string{"received", "rejected", "ready", "not-ready"} {
		publish = append(publish, topics[kind])
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	client, err := tongmun.Connect(ctx, tongmun.Config{
		URL: os.Getenv("TONGMUN_CLIENT_URL"), Instance: os.Getenv("TONGMUN_CLIENT_INSTANCE"),
		Publish: publish, Subscribe: []string{}, RootCAs: roots, ClientCertificate: &cert,
	})
	if err != nil {
		return nil, errors.New("MsgMan에 접속하지 못했습니다")
	}
	return client, nil
}

// relay는 표를 만든 뒤, MsgMan 연결이 설정돼 있으면 아직 보내지 않은 기록을 순서대로 발행한다.
// MsgMan이 접수한 기록에만 보낸 시각을 적는다. 접수 전에 끊기면 다음에 같은 ID로 다시 보낸다.
func relay(ctx context.Context, logger *log.Logger) error {
	conn, err := connect(ctx)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, schema); err != nil {
		return errors.New("기록의 표를 만들지 못했습니다")
	}
	if os.Getenv("TONGMUN_CLIENT_URL") == "" {
		<-ctx.Done()
		return nil
	}
	client, err := dial(ctx)
	if err != nil {
		return err
	}
	defer client.Close()
	logger.Printf("MsgMan에 접속했습니다")
	for {
		sent, err := flush(ctx, conn, client)
		if err != nil {
			return err
		}
		if sent == 0 {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(2 * time.Second):
			}
		}
	}
}

// outbound는 발행할 기록 한 건이다.
type outbound struct {
	id int64
	at time.Time
	e  event
}

// flush는 보내지 않은 기록을 50건까지 발행하고 보낸 수를 돌려준다.
func flush(ctx context.Context, conn *pgx.Conn, client publisher) (int, error) {
	rows, err := conn.Query(ctx, `SELECT id,at,kind,repo,ref,old_rev,new_rev,pusher,detail::text FROM pushman.events
 WHERE sent_at IS NULL AND kind = ANY($1) ORDER BY id LIMIT 50`, []string{"received", "rejected", "ready", "not-ready"})
	if err != nil {
		return 0, errors.New("기록을 읽지 못했습니다")
	}
	var pending []outbound
	for rows.Next() {
		var o outbound
		var detail string
		if err := rows.Scan(&o.id, &o.at, &o.e.Kind, &o.e.Repo, &o.e.Ref, &o.e.Old, &o.e.New, &o.e.Pusher, &detail); err != nil {
			rows.Close()
			return 0, errors.New("기록을 읽지 못했습니다")
		}
		if json.Unmarshal([]byte(detail), &o.e.Detail) != nil {
			o.e.Detail = map[string]any{}
		}
		pending = append(pending, o)
	}
	rows.Close()
	if rows.Err() != nil {
		return 0, errors.New("기록을 읽지 못했습니다")
	}
	for i, o := range pending {
		c, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := client.Publish(c, compose(o))
		cancel()
		if err != nil {
			return i, errors.New("MsgMan에 발행하지 못했습니다")
		}
		if _, err := conn.Exec(ctx, `UPDATE pushman.events SET sent_at=clock_timestamp() WHERE id=$1`, o.id); err != nil {
			return i, errors.New("보낸 시각을 적지 못했습니다")
		}
	}
	return len(pending), nil
}

// compose는 기록 한 건을 MsgMan에 보낼 메시지로 바꾼다. 종류(kind)와 수신자를 적지 않으므로 MsgMan은 보고로 받는다. 값은 싣지 않는다. 기록에 값이 없기 때문이다.
func compose(o outbound) tongmun.Message {
	payload, _ := json.Marshal(map[string]any{
		"repo": o.e.Repo, "ref": o.e.Ref, "old": o.e.Old, "new": o.e.New, "pusher": o.e.Pusher, "detail": o.e.Detail,
	})
	return tongmun.Message{
		ID: fmt.Sprintf("pushman-%d", o.id), Topic: topics[o.e.Kind], Subject: o.e.Repo, OccurredAt: o.at.UTC(), Payload: payload,
	}
}
