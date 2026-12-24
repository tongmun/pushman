package gate

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"pushman/pkg/secretscan"
)

// hit은 들어오는 커밋에서 걸린 곳이다. 값은 담지 않는다.
type hit struct {
	Commit string `json:"commit"`
	File   string `json:"file"`
	Line   int    `json:"line"`
	Rule   string `json:"rule"`
}

const (
	lineLimit = 1 << 20 // 한 번에 보는 줄의 길이. 넘으면 나눠 본다
	hitLimit  = 100     // 알리고 기록하는 걸린 곳의 수
	batch     = 20000   // 한 번에 감지기에 넘기는 줄 수
	batchSize = 4 << 20 // 한 번에 감지기에 넘기는 크기
	overlap   = 4 << 10 // 긴 줄을 나눌 때 겹치는 길이
	carry     = 20      // 묶음 사이에 겹치는 줄 수. 크기는 overlap까지다
	message   = "(커밋 메시지)"
	header    = "(커밋 머리)"
	tagged    = "(태그)"
)

var (
	zero   = strings.Repeat("0", 40)
	hunk   = regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,\d+)? @@`)
	marker = regexp.MustCompile(`^\x00commit ([0-9a-f]{40,64})$`)
)

// incoming은 새로 들어오는 커밋들이 더한 줄 전부와 커밋·태그의 원문을 감지기에 넘긴다.
// news는 받을 가지와 태그의 새 끝이고, 저장소에 이미 있는 커밋은 다시 보지 않는다.
// 병합 커밋은 첫 부모와의 차이를 본다. 다 보지 못했으면 오류를 돌려준다.
func incoming(ctx context.Context, dir string, env []string, news []string, s *secretscan.Scanner) ([]hit, error) {
	if len(news) == 0 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	args := []string{"-c", "core.quotePath=false", "log", "--reverse", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames",
		"--text", "--unified=0", "--diff-merges=first-parent", "--format=%x00commit %H%n%x00"}
	args = append(append(args, news...), "--not", "--all")
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir, cmd.Env = dir, env
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	hits, readErr := readLog(bufio.NewReaderSize(out, 64<<10), s)
	io.Copy(io.Discard, out)
	if err := cmd.Wait(); err != nil {
		return hits, errors.New("들어오는 커밋을 읽지 못했습니다")
	}
	if readErr != nil {
		return hits, readErr
	}
	more, err := headers(ctx, dir, env, news, s)
	hits = append(hits, more...)
	return hits[:min(len(hits), hitLimit)], err
}

// headers는 새 커밋과 태그 객체의 원문을 감지기에 넘긴다. git log는 NUL 뒤와 다른 부호화로 적힌 메시지를 그대로 보여 주지 않는다.
// 커밋이 아닌 것(파일이나 폴더)을 바로 가리키는 가지와 태그는 검사할 수 없으므로 오류다.
func headers(ctx context.Context, dir string, env []string, news []string, s *secretscan.Scanner) ([]hit, error) {
	list := exec.CommandContext(ctx, "git", append(append([]string{"rev-list", "--objects", "--no-object-names", "--filter=tree:0"}, news...), "--not", "--all")...)
	list.Dir, list.Env = dir, env
	ids, err := list.Output()
	if err != nil {
		return nil, errors.New("들어오는 커밋을 읽지 못했습니다")
	}
	cat := exec.CommandContext(ctx, "git", "cat-file", "--batch")
	cat.Dir, cat.Env, cat.Stdin = dir, env, bytes.NewReader(ids)
	out, err := cat.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cat.Start(); err != nil {
		return nil, err
	}
	defer func() { io.Copy(io.Discard, out); cat.Wait() }()
	var hits []hit
	r := bufio.NewReader(out)
	for range strings.Fields(string(ids)) {
		var id, kind string
		var size int
		if _, err := fmt.Fscanf(r, "%s %s %d\n", &id, &kind, &size); err != nil {
			return hits, errors.New("들어오는 커밋을 읽지 못했습니다")
		}
		if (kind != "commit" && kind != "tag") || size > blobLimit {
			return hits, errors.New("커밋이 아닌 것을 가리키거나 메시지가 너무 깁니다")
		}
		raw := make([]byte, size+1)
		if _, err := io.ReadFull(r, raw); err != nil {
			return hits, err
		}
		head, body, _ := strings.Cut(string(raw[:size]), "\n\n")
		parts := []struct{ name, text string }{{header, head}, {message, body}}
		if kind == "tag" {
			parts = parts[:1]
			parts[0].name, parts[0].text = tagged, string(raw[:size])
		}
		for _, p := range parts {
			var lines []secretscan.Line
			for i, text := range strings.Split(p.text, "\n") {
				lines = append(lines, secretscan.Line{Number: i + 1, Text: text})
			}
			for _, f := range s.Scan(p.name, lines) {
				if len(hits) < hitLimit {
					hits = append(hits, hit{id[:12], p.name, f.Line, f.Rule})
				}
			}
		}
	}
	return hits, nil
}

// readLine은 한 줄을 읽는다. lineLimit을 넘는 줄은 나눠서 앞 조각을 more에 넘기고 마지막 조각을 돌려준다.
// 조각은 경계에 걸친 값을 놓치지 않게 overlap만큼 겹친다.
func readLine(r *bufio.Reader, more func(string)) (string, error) {
	var b strings.Builder
	for {
		part, err := r.ReadSlice('\n')
		if b.Len()+len(part) > lineLimit {
			text := b.String()
			more(text)
			b.Reset()
			b.WriteString(text[:1] + text[len(text)-overlap:]) // 첫 글자는 더한 줄인지 가리는 부호다
		}
		b.Write(part)
		if err == bufio.ErrBufferFull {
			continue
		}
		return strings.TrimSuffix(b.String(), "\n"), err
	}
}

// readLog는 git log의 출력에서 커밋, 파일, 더한 줄을 가려 감지기에 넘긴다.
func readLog(r *bufio.Reader, s *secretscan.Scanner) ([]hit, error) {
	var (
		hits               []hit
		commit, file       string
		lines              []secretscan.Line
		next, size         int
		inMessage, inPatch bool
	)
	flush := func() {
		if file != "" && len(lines) > 0 {
			for _, f := range s.Scan(file, lines) {
				// 겹쳐 본 줄은 두 번 걸릴 수 있다.
				h := hit{commit[:min(len(commit), 12)], file, f.Line, f.Rule}
				if len(hits) < hitLimit && !slices.Contains(hits, h) {
					hits = append(hits, h)
				}
			}
		}
		clear(lines)
		lines, size = lines[:0], 0
	}
	add := func(text string) {
		lines = append(lines, secretscan.Line{Number: next, Text: text})
		size += len(text)
		if len(lines) < batch && size < batchSize {
			return
		}
		// 개인 키의 머리말과 본문이 묶음 사이에서 갈리지 않게 끝의 몇 줄을 다음 묶음에도 넣는다.
		from, kept := len(lines), 0
		for from > 0 && len(lines)-from < carry && kept+len(lines[from-1].Text) <= overlap {
			from--
			kept += len(lines[from].Text)
		}
		tail := slices.Clone(lines[from:])
		flush()
		lines, size = append(lines, tail...), kept
	}
	for {
		text, err := readLine(r, func(part string) {
			if inPatch && strings.HasPrefix(part, "+") {
				add(part[1:])
			}
		})
		if err != nil && text == "" {
			flush()
			if err == io.EOF {
				return hits, nil
			}
			return hits, err
		}
		switch {
		case marker.MatchString(text):
			flush()
			commit, file, next, inMessage, inPatch = marker.FindStringSubmatch(text)[1], message, 0, true, false
		case inMessage && text == "\x00":
			flush()
			file, inMessage = "", false
		case inMessage:
			next++
			lines = append(lines, secretscan.Line{Number: next, Text: text})
		case strings.HasPrefix(text, "diff --git "):
			flush()
			file, inPatch = "", false
		case !inPatch && strings.HasPrefix(text, "+++ "):
			// Git은 빈칸이 든 이름 뒤에 탭을 붙이고, 따옴표나 제어 문자가 든 이름은 따옴표로 묶는다.
			file = strings.TrimSuffix(strings.TrimPrefix(text, "+++ "), "\t")
			if name, err := strconv.Unquote(file); err == nil {
				file = name
			}
			file = strings.TrimPrefix(file, "b/")
		case strings.HasPrefix(text, "@@ "):
			m := hunk.FindStringSubmatch(text)
			if m == nil {
				return hits, fmt.Errorf("차이의 머리줄을 해석하지 못했습니다")
			}
			next, _ = strconv.Atoi(m[1])
			inPatch = true
		case inPatch && strings.HasPrefix(text, "+"):
			add(text[1:])
			next++
		case inPatch && strings.HasPrefix(text, " "):
			next++
		}
		if err != nil {
			flush()
			if err == io.EOF {
				return hits, nil
			}
			return hits, err
		}
	}
}
