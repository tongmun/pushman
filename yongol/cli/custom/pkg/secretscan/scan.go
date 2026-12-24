// Package secretscan은 글의 줄에서 비밀로 보이는 값을 찾는다.
//
// Git, 통문, Kubernetes를 모른다. 줄 번호가 붙은 글만 받는다. 기준은 좁다.
// 정해진 모양의 키와 토큰, 개인 키 머리말, 비밀번호 자리에 직접 적힌 값만 본다.
// 예시 값 규격(examples.txt)에 적힌 값만 걸리지 않는다. 그 밖에 통과시키는 길은 없다.
package secretscan

import (
	_ "embed"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

//go:embed examples.txt
var spec string

// Line은 파일의 한 줄이다. Number는 1부터 센다.
type Line struct {
	Number int
	Text   string
}

// Finding은 걸린 줄과 기준이다. 값은 담지 않는다.
type Finding struct {
	Line int
	Rule string
}

// Scanner는 예시 값 규격을 든 감지기다.
type Scanner struct{ examples map[string]bool }

// Examples는 이 패키지에 든 예시 값 규격을 읽는다.
func Examples() []string {
	var out []string
	for _, line := range strings.Split(spec, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			out = append(out, line)
		}
	}
	return out
}

// New는 examples에 적힌 값만 비밀로 보지 않는 감지기를 만든다.
func New(examples []string) *Scanner {
	s := &Scanner{examples: map[string]bool{}}
	for _, x := range examples {
		s.examples[x] = true
	}
	return s
}

// Rules는 기준의 이름과 설명이다. 순서는 보고 순서다.
var Rules = []struct{ Name, Summary string }{
	{"private-key", "개인 키(머리말과 본문)"},
	{"aws-access-key-id", "AWS 접근 키 ID"},
	{"github-token", "GitHub 토큰"},
	{"gitlab-token", "GitLab 토큰"},
	{"slack-token", "Slack 토큰"},
	{"anthropic-key", "Anthropic API 키"},
	{"openai-key", "OpenAI API 키"},
	{"google-api-key", "Google API 키"},
	{"stripe-key", "Stripe 운영 키"},
	{"npm-token", "npm 토큰"},
	{"password-value", "비밀번호 자리에 직접 적힌 값"},
	{"url-password", "주소에 든 비밀번호"},
}

// Describe는 기준 이름의 설명이다.
func Describe(rule string) string {
	for _, r := range Rules {
		if r.Name == rule {
			return r.Summary
		}
	}
	return rule
}

var shapes = []struct {
	rule string
	re   *regexp.Regexp
}{
	{"aws-access-key-id", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"github-token", regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{36,})`)},
	{"gitlab-token", regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}`)},
	{"slack-token", regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{20,}`)},
	{"anthropic-key", regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{32,}`)},
	{"openai-key", regexp.MustCompile(`\bsk-(?:proj-[A-Za-z0-9_-]{32,}|[A-Za-z0-9]{48}\b)`)},
	{"google-api-key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`)},
	{"stripe-key", regexp.MustCompile(`\b[sr]k_live_[0-9A-Za-z]{24,}`)},
	{"npm-token", regexp.MustCompile(`\bnpm_[A-Za-z0-9]{36}\b`)},
}

var (
	keyHead = regexp.MustCompile(`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY(?: BLOCK)?-----`)
	keyBody = regexp.MustCompile(`[A-Za-z0-9+/]{32,}`)
	slot    = regexp.MustCompile("(?i)(?:password|passwd|pwd|secret|token|api[_-]?key)[\"'`]?\\s*(=>|:=|=|:)\\s*")
	address = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s/:@"'<>]+:([^\s/@"'<>]+)@`)
	keyMeta = regexp.MustCompile(`^\s*[A-Za-z][A-Za-z-]*: `)
	lineKey = regexp.MustCompile(`^\s*(?:export\s+|-\s+)?["']?[A-Za-z0-9_.-]+["']?\s*$`)
	wide    = regexp.MustCompile(`(?:[\t\r -~]\x00){4,}`)
	config  = regexp.MustCompile(`(?i)(?:^|/)(?:\.env[^/]*|[^/]*\.(?:env|properties|ini|cfg|conf|ya?ml))$`)
)

// Scan은 한 파일에 더해진 줄들에서 걸린 곳을 찾는다. path는 값이 따옴표 없이 적히는 설정 파일인지 가리는 데만 쓴다.
// lines는 줄 번호 순서여야 한다.
func (s *Scanner) Scan(path string, lines []Line) []Finding {
	var out []Finding
	add := func(n int, rule string) {
		for _, f := range out {
			if f.Line == n && f.Rule == rule {
				return
			}
		}
		out = append(out, Finding{n, rule})
	}
	plain := config.MatchString(path)
	clean := make([]Line, len(lines))
	for i, line := range lines {
		clean[i] = Line{line.Number, narrow(line.Text)}
	}
	lines = clean
	for i, line := range lines {
		text := line.Text
		for _, shape := range shapes {
			for _, m := range shape.re.FindAllString(text, -1) {
				if !s.examples[m] {
					add(line.Number, shape.rule)
				}
			}
		}
		if at := keyHead.FindStringIndex(text); at != nil && s.keyFollows(text[at[1]:], lines[i+1:], line.Number) {
			add(line.Number, "private-key")
		}
		for _, v := range slotValues(text, plain) {
			if real(v) && !s.examples[v] {
				add(line.Number, "password-value")
			}
		}
		for _, m := range address.FindAllStringSubmatch(text, -1) {
			if real(m[1]) && !s.examples[m[1]] {
				add(line.Number, "url-password")
			}
		}
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].Line < out[b].Line })
	return out
}

// narrow는 윈도우에서 만든 글을 다른 글과 같게 본다. UTF-16으로 적힌 영문의 NUL과 줄 끝의 CR을 뺀다.
func narrow(text string) string {
	if strings.IndexByte(text, 0) >= 0 {
		text = wide.ReplaceAllStringFunc(text, func(run string) string { return strings.ReplaceAll(run, "\x00", "") })
	}
	return strings.TrimRight(text, "\r\x00")
}

// keyFollows는 머리말 뒤에 키 본문이 이어지는지 본다. 같은 줄의 나머지와 바로 다음 세 줄까지 본다.
// 암호를 건 PEM과 PGP 키는 본문 앞에 "이름: 값" 줄들과 빈 줄이 온다. 그 줄은 세지 않는다.
// 머리말만 적은 설명글은 걸리지 않는다.
func (s *Scanner) keyFollows(rest string, next []Line, number int) bool {
	if keyBody.MatchString(rest) {
		return true
	}
	meta := false
	for _, line := range next {
		if line.Number > number+3 {
			break
		}
		if keyBody.MatchString(line.Text) {
			return true
		}
		was := meta
		if meta = keyMeta.MatchString(line.Text); meta || (was && strings.TrimSpace(line.Text) == "") {
			number++
		}
	}
	return false
}

// valueLimit은 값 하나에서 보는 길이다. 긴 줄에 자리가 되풀이돼도 걸리는 시간이 줄 길이에 비례하게 한다.
const valueLimit = 4 << 10

// slotValues는 비밀번호 자리에 직접 적힌 값들이다. 따옴표로 묶은 값은 어느 파일에서나 읽는다.
// 따옴표 없는 값은 설정 파일(plain)이거나 대문자 환경변수 꼴(NAME=값)일 때만 읽는다.
func slotValues(text string, plain bool) []string {
	var out []string
	for i, m := range slot.FindAllStringSubmatchIndex(text, -1) {
		op, rest := text[m[2]:m[3]], text[m[1]:min(len(text), m[1]+valueLimit)]
		if rest == "" || (op == "=" && rest[0] == '=') || (op == ":" && rest[0] == ':') {
			continue
		}
		if q := rest[0]; q == '"' || q == '\'' || q == '`' {
			out = append(out, quoted(rest[1:], q))
			continue
		}
		bare := rest
		whole, ok := "", false
		if plain && i == 0 {
			whole, ok = wholeValue(text[:m[2]], rest)
		}
		if ok {
			bare = whole // 설정 파일에서 줄 전체가 이름과 값이면 문장 부호도 값이다
		} else if cut := strings.IndexAny(bare, " \t;&|)\"',"); cut >= 0 {
			if after := strings.TrimLeft(bare[cut:], " \t"); after != "" && after[0] != '#' && !envName(text[:m[2]]) {
				continue // 값 뒤에 글이 더 있으면 한 낱말의 값이 아니다
			}
			bare = bare[:cut]
		}
		if strings.HasPrefix(bare, "/") || strings.HasPrefix(bare, "./") || strings.HasPrefix(bare, "../") || strings.HasPrefix(bare, "~/") {
			continue
		}
		if plain || (op == "=" && envName(text[:m[2]]) && m[3] == m[1]) {
			out = append(out, bare)
		}
	}
	return out
}

// wholeValue는 줄이 "이름 = 값"뿐일 때 공백 앞까지의 값이다. 뒤에는 설명만 올 수 있다.
// 묶음, 함수 호출, 주소는 부호가 값의 일부가 아닐 수 있어 뺀다.
func wholeValue(before, rest string) (string, bool) {
	value, after := rest, ""
	if cut := strings.IndexAny(rest, " \t"); cut >= 0 {
		value, after = rest[:cut], strings.TrimSpace(rest[cut:])
	}
	if !lineKey.MatchString(before) || (after != "" && after[0] != '#') || strings.IndexAny(value, "[{;&|)\"',") == 0 || strings.Contains(value, "(") || strings.Contains(value, "://") {
		return "", false
	}
	return strings.TrimRight(value, ",;"), true
}

// quoted는 여는 따옴표 다음부터 닫는 따옴표 전까지다. 닫는 따옴표가 없으면 줄 끝까지다.
func quoted(rest string, q byte) string {
	for i := 0; i < len(rest); i++ {
		if rest[i] == '\\' && q != '`' {
			i++
			continue
		}
		if rest[i] == q {
			return rest[:i]
		}
	}
	return rest
}

// envName은 연산자 바로 앞의 이름이 대문자 환경변수 꼴(GITHUB_TOKEN)인지 본다.
func envName(before string) bool {
	end := len(before)
	start := end
	for start > 0 && (before[start-1] == '_' || before[start-1] >= '0' && before[start-1] <= '9' || before[start-1] >= 'A' && before[start-1] <= 'Z') {
		start--
	}
	if start == end || (start > 0 && (before[start-1] >= 'a' && before[start-1] <= 'z' || before[start-1] == '.' || before[start-1] == '-')) {
		return false
	}
	return true
}

// real은 값이 실제 비밀번호로 보이는지다. 8자 이상이고 공백이 없으며 글자와 숫자가 함께 있어야 한다.
// 다른 값을 가리키거나 채워 넣을 자리를 나타내는 꼴은 뺀다.
func real(v string) bool {
	if utf8.RuneCountInString(v) < 8 || strings.HasPrefix(v, "$") || (strings.HasPrefix(v, "<") && strings.HasSuffix(v, ">")) {
		return false
	}
	for _, mark := range []string{"${", "$(", "{{", "}}", "%s", "%v", "%d", "%q"} {
		if strings.Contains(v, mark) {
			return false
		}
	}
	letter, digit := false, false
	for _, r := range v {
		switch {
		case unicode.IsSpace(r):
			return false
		case unicode.IsLetter(r):
			letter = true
		case unicode.IsDigit(r):
			digit = true
		}
	}
	return letter && digit
}
