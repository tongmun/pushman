package gate

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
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
	lineLimit = 1 << 20 // 한 줄에서 보는 길이
	hitLimit  = 100     // 알리고 기록하는 걸린 곳의 수
	batch     = 20000   // 한 번에 감지기에 넘기는 줄 수
	message   = "(커밋 메시지)"
)

var (
	zero   = strings.Repeat("0", 40)
	hunk   = regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,\d+)? @@`)
	marker = regexp.MustCompile(`^\x00commit ([0-9a-f]{40,64})$`)
)

// incoming은 새로 들어오는 커밋들이 더한 줄 전부와 커밋 메시지를 감지기에 넘긴다.
// news는 받을 가지와 태그의 새 끝이고, 저장소에 이미 있는 커밋은 다시 보지 않는다.
// 병합 커밋은 첫 부모와의 차이를 본다. 다 보지 못했으면 오류를 돌려준다.
func incoming(ctx context.Context, dir string, env []string, news []string, s *secretscan.Scanner) ([]hit, error) {
	if len(news) == 0 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	args := []string{"-c", "core.quotePath=false", "log", "--reverse", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames",
		"--text", "--unified=0", "--diff-merges=first-parent", "--format=%x00commit %H%n%B%n%x00"}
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
	return hits, readErr
}

// readLine은 한 줄을 읽는다. lineLimit을 넘는 나머지는 버린다.
func readLine(r *bufio.Reader) (string, error) {
	var b strings.Builder
	for {
		part, err := r.ReadSlice('\n')
		if b.Len() < lineLimit {
			b.Write(part[:min(len(part), lineLimit-b.Len())])
		}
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
		next               int
		inMessage, inPatch bool
	)
	flush := func() {
		if file != "" && len(lines) > 0 {
			for _, f := range s.Scan(file, lines) {
				if len(hits) < hitLimit {
					hits = append(hits, hit{commit[:min(len(commit), 12)], file, f.Line, f.Rule})
				}
			}
		}
		lines = lines[:0]
	}
	for {
		text, err := readLine(r)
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
			file = strings.TrimPrefix(strings.TrimPrefix(text, "+++ "), "b/")
		case strings.HasPrefix(text, "@@ "):
			m := hunk.FindStringSubmatch(text)
			if m == nil {
				return hits, fmt.Errorf("차이의 머리줄을 해석하지 못했습니다")
			}
			next, _ = strconv.Atoi(m[1])
			inPatch = true
		case inPatch && strings.HasPrefix(text, "+"):
			lines = append(lines, secretscan.Line{Number: next, Text: text[1:]})
			next++
			if len(lines) >= batch {
				flush()
			}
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
