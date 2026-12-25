package gate

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// 이 파일은 실제 클라이언트를 합성 MsgMan에 붙여 본다. 127.0.0.1만 쓰고 인증서는 시험마다 새로 만든다.

const approvedURI = "spiffe://msgman.test/kube/pushman"

// authority는 합성 CA다.
type authority struct {
	t    *testing.T
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newAuthority(t *testing.T) *authority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "synthetic-ca"},
		NotBefore: time.Now().Add(-3 * time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &authority{t, cert, key}
}

func (a *authority) pool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(a.cert)
	return pool
}

func (a *authority) issue(template *x509.Certificate) tls.Certificate {
	a.t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		a.t.Fatal(err)
	}
	template.SerialNumber = big.NewInt(time.Now().UnixNano())
	template.NotBefore = time.Now().Add(-2 * time.Hour)
	template.KeyUsage = x509.KeyUsageDigitalSignature
	der, err := x509.CreateCertificate(rand.Reader, template, a.cert, &key.PublicKey, a.key)
	if err != nil {
		a.t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func (a *authority) server(name string) tls.Certificate {
	return a.issue(&x509.Certificate{DNSNames: []string{name}, NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
}

func (a *authority) client(notAfter time.Time, uris ...string) tls.Certificate {
	a.t.Helper()
	template := &x509.Certificate{NotAfter: notAfter, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	for _, raw := range uris {
		u, err := url.Parse(raw)
		if err != nil {
			a.t.Fatal(err)
		}
		template.URIs = append(template.URIs, u)
	}
	return a.issue(template)
}

// settings는 연결 설정을 파일로 쓰고 환경변수를 돌려준다. root는 서버를 믿는 데 쓸 CA다.
func settings(t *testing.T, address string, root *authority, client tls.Certificate) []string {
	t.Helper()
	dir := t.TempDir()
	key, err := x509.MarshalPKCS8PrivateKey(client.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	for name, block := range map[string]*pem.Block{
		"ca.crt":  {Type: "CERTIFICATE", Bytes: root.cert.Raw},
		"tls.crt": {Type: "CERTIFICATE", Bytes: client.Certificate[0]},
		"tls.key": {Type: "PRIVATE KEY", Bytes: key},
	} {
		if err := os.WriteFile(filepath.Join(dir, name), pem.EncodeToMemory(block), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return []string{"TONGMUN_CLIENT_URL=" + address, "TONGMUN_CLIENT_INSTANCE=pushman",
		"TONGMUN_CLIENT_CA_FILE=" + filepath.Join(dir, "ca.crt"),
		"TONGMUN_CLIENT_CERT_FILE=" + filepath.Join(dir, "tls.crt"), "TONGMUN_CLIENT_KEY_FILE=" + filepath.Join(dir, "tls.key")}
}

func setenv(t *testing.T, vars []string) {
	t.Helper()
	for _, v := range vars {
		name, value, _ := strings.Cut(v, "=")
		t.Setenv(name, value)
	}
}

// msgman은 MsgMan의 직접 접속 계약을 흉내 내는 합성 서버다.
// 상호 TLS와 승인된 URI SAN 하나를 요구하고, 통문이 중계할 때 붙이는 헤더나 Bearer가 있으면 거절한다.
type msgman struct {
	address string

	mu       sync.Mutex
	requests int // TLS를 지나 HTTP까지 온 요청
	frames   []map[string]any
}

func startMsgMan(t *testing.T, server tls.Certificate, clients *authority) *msgman {
	t.Helper()
	m := &msgman{}
	s := httptest.NewUnstartedServer(m)
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.TLS = &tls.Config{Certificates: []tls.Certificate{server}, MinVersion: tls.VersionTLS13,
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: clients.pool()}
	s.StartTLS()
	t.Cleanup(s.Close)
	_, port, err := net.SplitHostPort(s.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	m.address = "wss://localhost:" + port + "/ws"
	return m
}

func (m *msgman) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	m.requests++
	m.mu.Unlock()
	peer := r.TLS.PeerCertificates[0]
	_, relayed := r.Header["X-Tongmun-Client-Cert"]
	_, bearer := r.Header["Authorization"]
	if r.RequestURI != "/ws" || relayed || bearer || len(peer.URIs) != 1 || peer.URIs[0].String() != approvedURI {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	for {
		_, data, err := ws.Read(r.Context())
		var f map[string]any
		if err != nil || json.Unmarshal(data, &f) != nil {
			return
		}
		m.mu.Lock()
		m.frames = append(m.frames, f)
		m.mu.Unlock()
		reply := map[string]any{"version": 1, "instance": "pushman"}
		switch {
		case f["type"] == "register" && f["instance"] == "pushman":
			reply["type"] = "registered"
		case f["type"] == "publish" && f["publisher"] == "pushman":
			reply["type"], reply["publisher"], reply["id"] = "accepted", "pushman", f["id"]
		default:
			return
		}
		data, _ = json.Marshal(reply)
		if ws.Write(r.Context(), websocket.MessageText, data) != nil {
			return
		}
	}
}

// seen은 HTTP까지 온 요청 수와 받은 프레임이다.
func (m *msgman) seen() (int, []map[string]any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.requests, append([]map[string]any(nil), m.frames...)
}

func TestMsgManDirect(t *testing.T) {
	servers, clients := newAuthority(t), newAuthority(t)
	m := startMsgMan(t, servers.server("localhost"), clients)
	setenv(t, settings(t, m.address, servers, clients.client(time.Now().Add(time.Hour), approvedURI)))
	client, err := dial(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := client.Publish(ctx, compose(outbound{id: 7, at: time.Now(), e: event{Kind: "received", Repo: "team/app", Ref: "refs/heads/main"}})); err != nil {
		t.Fatal(err)
	}
	requests, frames := m.seen()
	if requests != 1 || len(frames) != 2 {
		t.Fatalf("요청 %d개, 프레임 = %v", requests, frames)
	}
	register, publish := frames[0], frames[1]
	if want := []any{"git.push.received", "git.push.rejected", "git.publish.ready", "git.publish.not-ready"}; !reflect.DeepEqual(register["publish"], want) || !reflect.DeepEqual(register["subscribe"], []any{}) {
		t.Errorf("등록 = %v", register)
	}
	if publish["id"] != "pushman-7" || publish["topic"] != "git.push.received" || publish["subject"] != "team/app" {
		t.Errorf("발행 = %v", publish)
	}
	// MsgMan은 kind가 없는 발행을 구판 보고로 받는다.
	for _, name := range []string{"kind", "recipient", "reply_to"} {
		if _, ok := publish[name]; ok {
			t.Errorf("보고에 %s이(가) 있다: %v", name, publish)
		}
	}
}

// 각 사례는 TestMsgManDirect의 설정에서 하나만 틀리게 한다.
func TestMsgManRefused(t *testing.T) {
	servers, clients, other := newAuthority(t), newAuthority(t), newAuthority(t)
	later := time.Now().Add(time.Hour)
	good := clients.client(later, approvedURI)
	for _, tt := range []struct {
		name     string
		server   tls.Certificate
		client   tls.Certificate
		requests int
	}{
		{"다른 CA의 서버", other.server("localhost"), good, 0},
		{"이름이 다른 서버", servers.server("msgman.msgman.svc"), good, 0},
		{"다른 CA의 클라이언트", servers.server("localhost"), other.client(later, approvedURI), 0},
		{"기한이 지난 클라이언트", servers.server("localhost"), clients.client(time.Now().Add(-time.Hour), approvedURI), 0},
		{"승인되지 않은 URI SAN", servers.server("localhost"), clients.client(later, "spiffe://msgman.test/kube/other"), 1},
		{"URI SAN 없음", servers.server("localhost"), clients.client(later), 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := startMsgMan(t, tt.server, clients)
			setenv(t, settings(t, m.address, servers, tt.client))
			client, err := dial(context.Background())
			if err == nil {
				client.Close()
				t.Fatal("접속됐다")
			}
			if err.Error() != "MsgMan에 접속하지 못했습니다" {
				t.Errorf("오류 = %v", err)
			}
			if requests, frames := m.seen(); requests != tt.requests || len(frames) != 0 {
				t.Errorf("요청 %d개, 프레임 = %v", requests, frames)
			}
		})
	}
}

func TestMsgManAddress(t *testing.T) {
	for raw, want := range map[string]string{
		"wss://msgman.msgman.svc:8443/ws":               "",
		"wss://msgman.msgman.svc.cluster.local:8443/ws": "",
		"wss://msgman.example.test:443/ws":              "",
		"wss://msgman.tongmun.svc:8443/ws":              "",
		"wss://127.0.0.1:8443/ws":                       "",

		"ws://msgman.msgman.svc:8443/ws":    "평문",
		"WS://127.0.0.1:8443/ws":            "평문",
		"https://msgman.msgman.svc:8443/ws": "평문",
		"msgman.msgman.svc:8443/ws":         "평문",
		"wss://msgman.msgman.svc:8443/ws\n": "평문",

		"wss://tongmun.tongmun.svc:8443/ws":                "통문 서비스",
		"WSS://Tongmun.Tongmun.SVC:8443/ws":                "통문 서비스",
		"wss://tongmun.tongmun.svc.:8443/ws":               "통문 서비스",
		"wss://tongmun.tongmun.svc.cluster.local:8443/ws":  "통문 서비스",
		"wss://tongmun.tongmun.svc.cluster.local.:8443/ws": "통문 서비스",
		"wss://tongmun.tongmun:8443/ws":                    "통문 서비스",
		"wss://tongmun:8443/ws":                            "통문 서비스",
		"wss://tongmun-https.tongmun.svc:8444/ws":          "통문 서비스",
	} {
		err := checkAddress(raw)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%q = %v, 기대 %q", raw, err, want)
		}
	}

	// 막힌 주소에는 인증서가 모두 맞아도 TCP 접속조차 하지 않는다.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ca := newAuthority(t)
	setenv(t, settings(t, "ws://"+l.Addr().String()+"/ws", ca, ca.client(time.Now().Add(time.Hour), approvedURI)))
	if _, err := dial(context.Background()); err == nil || !strings.Contains(err.Error(), "평문") {
		t.Errorf("평문 접속 = %v", err)
	}
	l.(*net.TCPListener).SetDeadline(time.Now().Add(200 * time.Millisecond))
	if c, err := l.Accept(); err == nil {
		c.Close()
		t.Error("평문 주소에 접속했다")
	}
	t.Setenv("TONGMUN_CLIENT_URL", "wss://tongmun.tongmun.svc:8443/ws")
	if _, err := dial(context.Background()); err == nil || !strings.Contains(err.Error(), "통문 서비스") {
		t.Errorf("통문 서비스 접속 = %v", err)
	}
}

// 설정이 없거나 막혀도 푸시는 받는다. 밀린 기록은 바로잡은 뒤 순서대로 나간다.
func TestMsgManPublish(t *testing.T) {
	b := launch(t)
	base := b.env
	restart := func(vars []string) {
		b.kill(b.serve)
		b.env = append(append([]string{}, base...), vars...)
		b.up()
	}
	count := func(where string) (n int) {
		t.Helper()
		if err := b.db.QueryRow(context.Background(), "SELECT count(*) FROM pushman.events WHERE "+where).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	dir := b.work("app")
	push := func(text string) {
		t.Helper()
		b.commit(dir, map[string]string{"a.txt": text + "\n"}, text)
		if _, kinds := b.accepted(dir, "team/app", "main"); kinds != "received refs/heads/main,not-ready refs/heads/main" {
			t.Fatalf("기록 = %q", kinds)
		}
	}

	push("처음")
	if log := b.log.String(); strings.Contains(log, "MsgMan") || count("sent_at IS NOT NULL") != 0 {
		t.Fatalf("설정이 없는데 발행하려 했다:\n%s", log)
	}

	servers, clients := newAuthority(t), newAuthority(t)
	m := startMsgMan(t, servers.server("localhost"), clients)
	good := clients.client(time.Now().Add(time.Hour), approvedURI)
	for address, why := range map[string]string{
		"wss://tongmun.tongmun.svc:8443/ws":        "통문 서비스를 가리킵니다",
		strings.Replace(m.address, "wss", "ws", 1): "평문으로는 접속하지 않습니다",
	} {
		restart(settings(t, address, servers, good))
		eventually(t, "막은 까닭의 기록", func() bool { return strings.Contains(b.log.String(), why) })
		push(why)
	}
	if requests, _ := m.seen(); requests != 0 || count("sent_at IS NOT NULL") != 0 {
		t.Fatalf("막힌 주소로 발행했다: 요청 %d개", requests)
	}

	restart(settings(t, m.address, servers, good))
	eventually(t, "밀린 기록의 발행", func() bool { return count("sent_at IS NULL") == 0 })
	push("나중")
	eventually(t, "새 기록의 발행", func() bool { return count("sent_at IS NULL") == 0 })

	rows, err := b.db.Query(context.Background(), "SELECT id, kind FROM pushman.events ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	want := []string{"register "}
	for rows.Next() {
		var id int64
		var kind string
		if err := rows.Scan(&id, &kind); err != nil {
			t.Fatal(err)
		}
		want = append(want, fmt.Sprintf("publish pushman-%d %s", id, topics[kind]))
	}
	if rows.Err() != nil {
		t.Fatal(rows.Err())
	}
	var got []string
	_, frames := m.seen()
	for _, f := range frames {
		if f["type"] == "register" {
			got = append(got, "register ")
		} else {
			got = append(got, fmt.Sprintf("%v %v %v", f["type"], f["id"], f["topic"]))
		}
	}
	if len(want) != 9 || !reflect.DeepEqual(got, want) {
		t.Fatalf("받은 것 = %q, 기대 = %q", got, want)
	}
}
