package gate

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// mark는 저장소가 자기 판을 적은 곳 하나다. Version은 앞의 v를 뗀 값이다.
type mark struct {
	Source  string `json:"source"`
	Version string `json:"version"`
}

// readiness는 가지 끝 커밋 하나에서 읽은 사실이다. 판정은 하지 않는다.
type readiness struct {
	License, Readme bool
	Notice          bool     // 최상위에 NOTICE가 있다
	Depends         []string // 추적하는 의존성 파일에 적힌 직접 의존성
	Unnoticed       []string // 그중 NOTICE에 이름이 없는 것
	Marks           []mark
	Gaps            []string // 읽지 못하거나 해석하지 못한 것
}

const blobLimit = 4 << 20

var (
	licenseName = regexp.MustCompile(`(?i)^(licen[sc]e|copying|unlicense)(\.(md|txt|rst))?$`)
	readmeName  = regexp.MustCompile(`(?i)^readme(\.(md|txt|rst))?$`)
	noticeName  = regexp.MustCompile(`(?i)^notice(\.(md|txt))?$`)
	version     = regexp.MustCompile(`^v?(\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.+-]+)?)$`)
	release     = regexp.MustCompile(`^v?(\d+\.\d+\.\d+)$`)
	outside     = regexp.MustCompile(`(^|/)(node_modules|vendor|testdata)/`)
)

// observe는 commit의 파일들에서 공개 준비에 필요한 사실을 읽는다. name은 저장소 이름이다.
func observe(ctx context.Context, dir string, env []string, commit, name string) (readiness, error) {
	var r readiness
	raw, err := git(ctx, dir, env, "ls-tree", "-r", "--name-only", "-z", commit)
	if err != nil {
		return r, err
	}
	if len(raw) >= gitLimit {
		r.Gaps = append(r.Gaps, "파일이 많아 목록을 다 읽지 못함")
	}
	read := func(file string) string {
		data, err := git(ctx, dir, env, "cat-file", "blob", commit+":"+file)
		if err != nil || len(data) > blobLimit {
			r.Gaps = append(r.Gaps, file+"을 읽지 못함")
			return ""
		}
		return strings.TrimPrefix(string(data), "\ufeff")
	}
	var notices, readmes, locks []string
	versions := map[string]func(string) (string, string){}
	for _, file := range strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00") {
		top, base := !strings.Contains(file, "/"), path.Base(file)
		switch {
		case top && licenseName.MatchString(file):
			r.License = r.License || strings.TrimSpace(read(file)) != ""
		case top && readmeName.MatchString(file):
			readmes = append(readmes, file)
		case top && noticeName.MatchString(file):
			notices = append(notices, file)
		case file == "yongol/manifest.yaml":
			versions[file] = func(s string) (string, string) { return yamlVersion(s, "metadata") }
		case strings.HasPrefix(file, "yongol/") && strings.Count(file, "/") == 3 && (strings.HasSuffix(file, "/api/opencli.yaml") || strings.HasSuffix(file, "/api/openapi.yaml")):
			versions[file] = func(s string) (string, string) { return yamlVersion(s, "info") }
		case file == "package.json":
			versions[file] = jsonVersion
		case file == "pyproject.toml":
			versions[file] = func(s string) (string, string) { return tomlVersion(s, "project", "tool.poetry") }
		case file == "Cargo.toml":
			versions[file] = func(s string) (string, string) { return tomlVersion(s, "package") }
		}
		if (base == "go.mod" || base == "package.json") && strings.Count(file, "/") <= 3 && !outside.MatchString(file) {
			locks = append(locks, file)
		}
	}
	files := make([]string, 0, len(versions))
	for file := range versions {
		files = append(files, file)
	}
	sort.Strings(files)
	for _, file := range files {
		found, why := versions[file](read(file))
		switch m := version.FindStringSubmatch(found); {
		case why != "":
			r.Gaps = append(r.Gaps, file+"의 판을 해석하지 못함: "+why)
		case found == "":
		case m == nil:
			r.Gaps = append(r.Gaps, file+"의 판을 해석하지 못함")
		default:
			r.Marks = append(r.Marks, mark{file, m[1]})
		}
	}
	base := regexp.QuoteMeta(path.Base(name))
	own := regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9._-])` + base + `(?:[:@]| +)v?(\d+\.\d+\.\d+)(?:[^0-9A-Za-z.+-]|\.?$)`)
	for _, file := range readmes {
		text := read(file)
		r.Readme = r.Readme || strings.TrimSpace(text) != ""
		for i, line := range strings.Split(text, "\n") {
			for _, m := range own.FindAllStringSubmatch(line, -1) {
				r.Marks = append(r.Marks, mark{fmt.Sprintf("%s %d행", file, i+1), m[1]})
			}
		}
	}
	tags, err := git(ctx, dir, env, "tag", "--points-at", commit)
	if err != nil {
		r.Gaps = append(r.Gaps, "태그를 읽지 못함")
	}
	for _, tag := range strings.Fields(string(tags)) {
		if m := release.FindStringSubmatch(tag); m != nil {
			r.Marks = append(r.Marks, mark{"태그 " + tag, m[1]})
		}
	}
	noticed := ""
	for _, file := range notices {
		text := read(file)
		r.Notice = r.Notice || strings.TrimSpace(text) != ""
		noticed += strings.ToLower(text) + "\n"
	}
	seen := map[string]bool{}
	for _, file := range locks {
		var deps []dependency
		if path.Base(file) == "go.mod" {
			deps = goDepends(read(file))
		} else {
			var why string
			if deps, why = npmDepends(read(file)); why != "" {
				r.Gaps = append(r.Gaps, file+"의 의존성을 해석하지 못함")
			}
		}
		for _, d := range deps {
			if seen[d.Name] {
				continue
			}
			seen[d.Name] = true
			r.Depends = append(r.Depends, d.Name)
			if !d.in(noticed) {
				r.Unnoticed = append(r.Unnoticed, d.Name)
			}
		}
	}
	return r, nil
}

// same은 적힌 판이 모두 같은지다. 하나도 없으면 참이다.
func (r readiness) same() bool {
	for _, m := range r.Marks {
		if m.Version != r.Marks[0].Version {
			return false
		}
	}
	return true
}

// facts는 나가는 문의 정책이 읽는 사실이다.
func (r readiness) facts() map[string]any {
	return map[string]any{
		"read":            len(r.Gaps) == 0,
		"license":         r.License,
		"readme":          r.Readme,
		"depends":         len(r.Depends) > 0,
		"notice":          r.Notice,
		"notice-complete": len(r.Unnoticed) == 0,
		"version-found":   len(r.Marks) > 0,
		"version-same":    r.same(),
	}
}

// yamlVersion은 최상위 section 아래의 version이다. 둘째 값은 해석하지 못한 까닭이다.
func yamlVersion(text, section string) (string, string) {
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return "", "YAML이 아님"
	}
	block, _ := doc[section].(map[string]any)
	if v, ok := block["version"]; ok && v != nil {
		return fmt.Sprint(v), ""
	}
	return "", ""
}

func jsonVersion(text string) (string, string) {
	var doc struct {
		Version *string `json:"version"`
	}
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		return "", "JSON이 아님"
	}
	if doc.Version == nil {
		return "", ""
	}
	return *doc.Version, ""
}

var tomlPair = regexp.MustCompile(`^version\s*=\s*["']([^"']*)["']\s*(#.*)?$`)

// tomlVersion은 적은 표들 가운데 먼저 나온 표 바로 아래의 version = "값"이다.
func tomlVersion(text string, tables ...string) (string, string) {
	current := ""
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			current = strings.TrimSpace(strings.Trim(line, "[]"))
			continue
		}
		for _, table := range tables {
			if current == table {
				if m := tomlPair.FindStringSubmatch(line); m != nil {
					return m[1], ""
				}
			}
		}
	}
	return "", ""
}

// dependency는 직접 의존성 하나다. Names는 NOTICE에서 찾을 이름들이다(소문자).
type dependency struct {
	Name  string
	Names []string
}

func (d dependency) in(noticed string) bool {
	for _, name := range d.Names {
		if strings.Contains(noticed, name) {
			return true
		}
	}
	return false
}

var (
	major = regexp.MustCompile(`/v\d+$`)
	hosts = regexp.MustCompile(`^(github\.com|gitlab\.com|bitbucket\.org)/([^/]+/[^/]+)`)
)

// goDepends는 go.mod의 직접 의존성이다. indirect로 표시한 것과 저장소 안의 폴더로 바꿔 둔 것은 뺀다.
// NOTICE에서는 모듈 경로, 주 버전 꼬리를 뗀 경로, 또는 "소유자/저장소"로 찾는다.
func goDepends(text string) []dependency {
	var out []dependency
	local := map[string]bool{}
	var paths []string
	block := ""
	for _, line := range strings.Split(text, "\n") {
		indirect := strings.Contains(line, "// indirect")
		f := strings.Fields(strings.SplitN(line, "//", 2)[0])
		switch {
		case len(f) == 0:
			continue
		case block != "" && f[0] == ")":
			block = ""
			continue
		case len(f) == 2 && f[1] == "(":
			block = f[0]
			continue
		}
		kind := block
		if block == "" {
			kind, f = f[0], f[1:]
		}
		switch {
		case kind == "require" && len(f) >= 2 && !indirect:
			paths = append(paths, f[0])
		case kind == "replace":
			if at := indexOf(f, "=>"); at > 0 && at+1 < len(f) && (strings.HasPrefix(f[at+1], ".") || strings.HasPrefix(f[at+1], "/")) {
				local[f[0]] = true
			}
		}
	}
	for _, p := range paths {
		if local[p] {
			continue
		}
		d := dependency{Name: p, Names: []string{strings.ToLower(p)}}
		if short := major.ReplaceAllString(p, ""); short != p {
			d.Names = append(d.Names, strings.ToLower(short))
		}
		if m := hosts.FindStringSubmatch(p); m != nil {
			d.Names = append(d.Names, strings.ToLower(m[2]))
		}
		out = append(out, d)
	}
	return out
}

func indexOf(all []string, want string) int {
	for i, s := range all {
		if s == want {
			return i
		}
	}
	return -1
}

// npmDepends는 package.json의 dependencies다. 개발용 의존성은 보지 않는다.
func npmDepends(text string) ([]dependency, string) {
	var doc struct {
		Dependencies map[string]any `json:"dependencies"`
	}
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		return nil, "JSON이 아님"
	}
	var out []dependency
	for name := range doc.Dependencies {
		out = append(out, dependency{Name: name, Names: []string{strings.ToLower(name)}})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out, ""
}
