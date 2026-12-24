package secretscan

import (
	"strings"
	"testing"
)

// 시험에 쓰는 비밀 꼴은 실행할 때 이어 붙여 만든다. 소스에 그대로 적으면 이 저장소가 자기 문에 걸린다.
func join(parts ...string) string { return strings.Join(parts, "") }

var (
	word   = join("pass", "word")
	fake   = join("hunter", "2hunter")
	begin  = join("-----BEGIN ", "OPENSSH PRIVATE", " KEY-----")
	body   = strings.Repeat("b3BlbnNzaC1rZXkt", 4)
	sample = Examples()[0]
)

// wideText는 영문을 UTF-16LE로 적은 것이다.
func wideText(s string) string { return strings.Join(append(strings.Split(s, ""), ""), "\x00") }

func rules(path string, text ...string) string {
	var lines []Line
	for i, t := range text {
		lines = append(lines, Line{i + 1, t})
	}
	var names []string
	for _, f := range New(Examples()).Scan(path, lines) {
		names = append(names, f.Rule)
	}
	return strings.Join(names, ",")
}

func TestExamples(t *testing.T) {
	if got := Examples(); len(got) != 1 || got[0] != join("test", "1234!") {
		t.Fatalf("예시 값 규격 = %q", got)
	}
}

func TestScan(t *testing.T) {
	tests := []struct {
		name string
		path string
		text []string
		want string
	}{
		{"AWS 키", "a.go", []string{join("key := \"AK", "IA", strings.Repeat("Q", 16), "\"")}, "aws-access-key-id"},
		{"AWS 임시 키", "a.txt", []string{join("AS", "IA", strings.Repeat("7", 16))}, "aws-access-key-id"},
		{"AWS 키보다 긴 글", "a.txt", []string{join("AK", "IA", strings.Repeat("Q", 17))}, ""},
		{"GitHub 토큰", "a.md", []string{join("gh", "p_", strings.Repeat("a", 36))}, "github-token"},
		{"GitHub 세부 토큰", "a.md", []string{join("github", "_pat_", strings.Repeat("a1_", 14))}, "github-token"},
		{"GitHub 토큰 접두어만", "a.md", []string{join("gh", "p_", "로 시작한다")}, ""},
		{"GitLab 토큰", "a.md", []string{join("gl", "pat-", strings.Repeat("x", 20))}, "gitlab-token"},
		{"Slack 토큰", "a.md", []string{join("xo", "xb-", strings.Repeat("1", 12), "-", strings.Repeat("a", 12))}, "slack-token"},
		{"Anthropic 키", "a.md", []string{join("sk", "-ant-", strings.Repeat("a", 40))}, "anthropic-key"},
		{"OpenAI 키", "a.md", []string{join("sk", "-proj-", strings.Repeat("a", 40))}, "openai-key"},
		{"Google 키", "a.md", []string{join("AI", "za", strings.Repeat("a", 35))}, "google-api-key"},
		{"Stripe 키", "a.md", []string{join("sk", "_live_", strings.Repeat("a", 24))}, "stripe-key"},
		{"npm 토큰", "a.md", []string{join("np", "m_", strings.Repeat("a", 36))}, "npm-token"},

		{"개인 키", "id", []string{begin, body}, "private-key"},
		{"개인 키 한 줄", "a.json", []string{join(`{"key": "`, begin, `\n`, body, `"}`)}, "private-key"},
		{"개인 키 머리말만", "a.md", []string{join("머리말은 `", begin, "` 꼴이다"), "다음 줄"}, ""},
		{"암호를 건 개인 키", "id", []string{join("-----BEGIN ", "RSA PRIVATE", " KEY-----"), "Proc-Type: 4,ENCRYPTED", "DEK-Info: DES-EDE3-CBC,0123456789ABCDEF", "", body}, "private-key"},
		{"PGP 개인 키", "a.asc", []string{join("-----BEGIN PGP ", "PRIVATE", " KEY BLOCK-----"), "Version: GnuPG v2", "Comment: x", "Comment: y", "", body}, "private-key"},
		{"개인 키 머리말과 먼 본문", "a.md", []string{begin, "설명", "", "설명", body}, ""},
		{"공개 키", "a.pem", []string{"-----BEGIN PUBLIC KEY-----", body}, ""},

		{"따옴표 값", "a.go", []string{join(word, ` := "`, fake, `"`)}, "password-value"},
		{"JSON 값", "a.json", []string{join(`{"db_`, word, `": "`, fake, `"}`)}, "password-value"},
		{"PHP 배열", "a.php", []string{join(`'`, word, `' => '`, fake, `'`)}, "password-value"},
		{"예시 값", "a.go", []string{join(word, ` := "`, sample, `"`)}, ""},
		{"예시 값과 한 글자 다름", "a.go", []string{join(word, ` := "`, sample[:len(sample)-1], `?"`)}, "password-value"},
		{"빈 값", "a.go", []string{join(word, ` := ""`)}, ""},
		{"글자만", "a.go", []string{join(word, ` := "changeme"`)}, ""},
		{"짧은 값", "a.go", []string{join(word, ` := "abc123"`)}, ""},
		{"환경변수를 가리킴", "a.sh", []string{join(`TOKEN="${GITHUB_TOKEN}"`)}, ""},
		{"형식 자리", "a.go", []string{join(`fmt.Sprintf("`, word, `=%s1234567", x)`)}, ""},
		{"채울 자리", "a.md", []string{join(word, `: "<your-pass-123>"`)}, ""},
		{"비교", "a.go", []string{join("if ", word, ` == "`, fake, `" {`)}, ""},
		{"다른 이름", "a.go", []string{join(`tokenizer := "`, fake, `"`)}, ""},
		{"코드의 변수", "a.go", []string{join("Password: cfg.Password1234,")}, ""},
		{"코드의 함수", "a.go", []string{join(word, " = os.Getenv(\"DB1_PASSWORD\")")}, ""},

		{"env 파일", ".env", []string{join("DB_PASSWORD=", fake)}, "password-value"},
		{"env 파일 경로", "deploy/.env.local", []string{join("API_KEY=", fake)}, "password-value"},
		{"env 예시 값", ".env", []string{join("DB_PASSWORD=", sample)}, ""},
		{"YAML 값", "compose.yaml", []string{join("  POSTGRES_PASSWORD: ", fake, " # 운영")}, "password-value"},
		{"YAML 이름", "k8s/a.yaml", []string{"  secretName: pushman-db1", "  secret: 이름 둘 a1"}, ""},
		{"YAML 파일 경로", "a.yml", []string{join("token: /run/secrets/token1")}, ""},
		{"셸 환경변수", "run.sh", []string{join("PG", "PASSWORD=", fake, " psql -w")}, "password-value"},
		{"셸 명령 치환", "run.sh", []string{"TOKEN=$(cat /run/token1)"}, ""},
		{"env 값의 쉼표", ".env", []string{join("db_", word, "=a1,", fake)}, "password-value"},
		{"env 값의 부호", ".env", []string{join("export DB_PASSWORD=a1;b&", fake, " # 운영")}, "password-value"},
		{"YAML 값의 부호", "a.yaml", []string{join("  - ", word, ": a1|", fake)}, "password-value"},
		{"설정 파일의 함수 호출", "a.properties", []string{join(word, "=ENC(", fake, ")")}, ""},
		{"설정 파일의 주소", "a.yaml", []string{"token: https://example.org/a1?b=2&c=3"}, ""},
		{"설정 파일의 묶음", "a.yaml", []string{"token: [abc1,def23456]"}, ""},
		{"주소 속 빈 값", "a.properties", []string{join("url=jdbc:x://h;", word, "=;user=longname1")}, ""},
		{"CRLF env", ".env", []string{join("DB_PASSWORD=", fake, "\r")}, "password-value"},
		{"CRLF YAML", "a.yaml", []string{join(word, ": ", fake, "\r")}, "password-value"},
		{"CRLF 예시 값", ".env", []string{join("DB_PASSWORD=", sample, "\r")}, ""},
		{"UTF-16LE env", ".env", []string{"\xff\xfe" + wideText(join("DB_PASSWORD=", fake, "\r")), "\x00"}, "password-value"},
		{"UTF-16BE env", ".env", []string{"\xfe\xff\x00" + strings.TrimSuffix(wideText(join("DB_PASSWORD=", fake, "\r")), "\x00") + "\x00"}, "password-value"},
		{"UTF-16 토큰", "a.txt", []string{"\x00" + wideText(join("gh", "p_", strings.Repeat("a", 36)))}, "github-token"},
		{"NUL로 나뉜 이진 자료", "a.bin", []string{join(word, "\x00=\x00\"\x00", fake, "\x00\"")}, ""},
		{"코드의 소문자 대입", "a.py", []string{join(word, "=", fake)}, ""},

		{"주소의 비밀번호", "a.md", []string{join("postgres://app:", fake, "@db.example:5432/app")}, "url-password"},
		{"주소의 예시 값", "a.md", []string{join("postgres://app:", sample, "@db.example:5432/app")}, ""},
		{"주소의 사용자만", "a.md", []string{"ssh://git@127.0.0.1:30022/tongmun/pushman.git"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := rules(tt.path, tt.text...); got != tt.want {
				t.Fatalf("걸린 기준 = %q, 기대 = %q", got, tt.want)
			}
		})
	}
}

func TestLineNumbers(t *testing.T) {
	got := New(nil).Scan("a.go", []Line{{7, "x := 1"}, {9, join(word, ` := "`, sample, `"`)}, {12, begin}, {13, body}})
	if len(got) != 2 || got[0] != (Finding{9, "password-value"}) || got[1] != (Finding{12, "private-key"}) {
		t.Fatalf("예시 규격이 없을 때 = %v", got)
	}
	// 머리말 다음 줄이 멀리 떨어져 있으면 본문으로 보지 않는다.
	if got := New(nil).Scan("a", []Line{{1, begin}, {9, body}}); len(got) != 0 {
		t.Fatalf("떨어진 줄 = %v", got)
	}
}

func TestDescribe(t *testing.T) {
	for _, r := range Rules {
		if Describe(r.Name) == r.Name || Describe(r.Name) == "" {
			t.Fatalf("%s의 설명이 없다", r.Name)
		}
	}
}
