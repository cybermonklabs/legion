// Package rigdocker holds the guard on the e2e rigs' Docker calls.
//
// Every Docker call a rig makes goes through its rig's choke point: rig_docker
// (scripts/e2e/lib/rig-services.sh) runs only on the backend the run chose and always under a
// bound, and the skill-scenario rig runs docker only as an argument of its bounded_call. The test
// parses every shell file the rigs source, with the parser shfmt uses, and fails on each docker
// word it cannot place in one of the allowed forms, so a call that bypasses the choke point fails
// here before review. It over-reports on purpose: a docker word anywhere else, a sourced rig file
// it cannot read or name, a file it cannot parse, and a rig closure it found empty all fail.
package rigdocker

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"mvdan.cc/sh/v3/syntax"
)

const (
	rigServices = "scripts/e2e/lib/rig-services.sh"
	skillRig    = "packages/pi-legion/scripts/skill-scenarios/rig.sh"
)

// The trees whose shell files the test reads and judges.
var judged = []string{"scripts/e2e/", "packages/pi-legion/scripts/skill-scenarios/"}

// Files the rigs source from outside the judged trees. Each holds no docker word (the docker
// census read them); a new one fails the test until someone reads it and adds it here.
var outside = map[string]string{
	"packages/envoy/scripts/lib/pg-url.sh":    "parses and runs psql against a Postgres URL",
	"packages/envoy/scripts/lib/nats-host.sh": "claims a loopback address for NATS",
	"packages/envoy/scripts/lib/exec-env.sh":  "reads a process's environment",
}

// Functions whose bodies may run docker themselves: the one decision and the one choke point.
var chokePoints = map[string][]string{
	rigServices: {"docker_daemon", "rig_docker"},
	skillRig:    {"docker_daemon"},
}

var (
	dockerWord          = regexp.MustCompile(`^(/\S*/)?docker(-compose)?$`)
	sourceDirective     = regexp.MustCompile(`\bsource=(\S+)`)
	sourcePathDirective = regexp.MustCompile(`\bsource-path=(\S+)`)
)

type finding struct {
	file string
	line uint
	why  string
	text string
}

func (f finding) String() string { return fmt.Sprintf("%s:%d: %s", f.file, f.line, f.why) }

type verdict struct {
	rigs            []string
	judged          []string
	dockerWords     int
	chokePointCalls int
	violations      []finding
}

type source struct {
	target string
	line   uint
}

type checker struct {
	files      map[string]string
	trees      map[string]*syntax.File
	sources    map[string][]source
	unresolved map[string][]finding
	verdict    verdict
}

func parse(name, text string) (*syntax.File, error) {
	return syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(text), name)
}

// literal is a word's value when every part of it is literal or quoted literal.
func literal(w *syntax.Word) (string, bool) {
	var b strings.Builder
	for _, part := range w.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			b.WriteString(p.Value)
		case *syntax.SglQuoted:
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			for _, inner := range p.Parts {
				lit, ok := inner.(*syntax.Lit)
				if !ok {
					return "", false
				}
				b.WriteString(lit.Value)
			}
		default:
			return "", false
		}
	}
	return b.String(), true
}

// rendered is a word's text with each expansion written as mark, to parse a nested shell string or
// to read the literal tail of a sourced path.
func rendered(w *syntax.Word, mark string) string {
	var b strings.Builder
	var parts func([]syntax.WordPart)
	parts = func(ps []syntax.WordPart) {
		for _, part := range ps {
			switch p := part.(type) {
			case *syntax.Lit:
				b.WriteString(p.Value)
			case *syntax.SglQuoted:
				b.WriteString(p.Value)
			case *syntax.DblQuoted:
				parts(p.Parts)
			default:
				b.WriteString(mark)
			}
		}
	}
	parts(w.Parts)
	return b.String()
}

func commandName(call *syntax.CallExpr) string {
	if len(call.Args) == 0 {
		return ""
	}
	name, _ := literal(call.Args[0])
	return name
}

// dockerVariables are the variables an assignment in the tree gives a docker value: X=docker,
// X=(docker …), X="docker compose", X=$(command -v docker).
func dockerVariables(tree syntax.Node) map[string]bool {
	vars := map[string]bool{}
	syntax.Walk(tree, func(n syntax.Node) bool {
		a, ok := n.(*syntax.Assign)
		if !ok || a.Name == nil {
			return true
		}
		value := a.Value
		if a.Array != nil && len(a.Array.Elems) > 0 {
			value = a.Array.Elems[0].Value
		}
		if value == nil {
			return true
		}
		text := rendered(value, "$")
		if fields := strings.Fields(text); len(fields) > 0 && dockerWord.MatchString(fields[0]) {
			vars[a.Name.Value] = true
		}
		for _, part := range value.Parts {
			if cs, ok := part.(*syntax.CmdSubst); ok && len(cs.Stmts) == 1 {
				if call, ok := cs.Stmts[0].Cmd.(*syntax.CallExpr); ok && len(call.Args) == 2 {
					head := commandName(call)
					arg, _ := literal(call.Args[1])
					if (head == "which" || head == "command") && dockerWord.MatchString(arg) {
						vars[a.Name.Value] = true
					}
				}
			}
		}
		return true
	})
	return vars
}

func isJudged(file string) bool {
	return slices.ContainsFunc(judged, func(prefix string) bool { return strings.HasPrefix(file, prefix) })
}

func (c *checker) tree(file string) *syntax.File {
	if t, ok := c.trees[file]; ok {
		return t
	}
	t, err := parse(file, c.files[file])
	if err != nil {
		// Reported only if a rig reaches the file, as an unresolved source is.
		c.unresolved[file] = append(c.unresolved[file], finding{file, 0, "the shell parser could not read this file", err.Error()})
	}
	c.trees[file] = t
	return t
}

// sourcedPath names the file a `.` or `source` call reads: from the shellcheck directive on the
// comment lines above it, or else from the literal tail of its argument.
func (c *checker) sourcedPath(file string, call *syntax.CallExpr) (string, bool) {
	dir := path.Dir(file)
	var candidates []string
	lines := strings.Split(c.files[file], "\n")
	for row := int(call.Args[0].Pos().Line()) - 2; row >= 0 && strings.HasPrefix(strings.TrimSpace(lines[row]), "#"); row-- {
		directive := sourceDirective.FindStringSubmatch(lines[row])
		if directive == nil || directive[1] == "/dev/null" {
			continue
		}
		if base := sourcePathDirective.FindStringSubmatch(lines[row]); base != nil {
			candidates = append(candidates, path.Join(strings.Replace(base[1], "SCRIPTDIR", dir, 1), directive[1]))
		}
		candidates = append(candidates, path.Join(dir, directive[1]), path.Clean(directive[1]))
		break
	}
	if len(call.Args) > 1 {
		word := call.Args[1]
		text := rendered(word, "\x00")
		if tail := text[strings.LastIndex(text, "\x00")+1:]; strings.HasPrefix(tail, "/") && strings.HasSuffix(tail, ".sh") && strings.Contains(text, "\x00") {
			// A path after the checkout's root ($root/…, $repo_root/…, $co/…) is the repository's;
			// one after $(dirname …), ${BASH_SOURCE…} or $here is the sourcing file's directory's.
			parts := word.Parts
			if q, ok := parts[0].(*syntax.DblQuoted); ok && len(q.Parts) > 0 {
				parts = q.Parts
			}
			first, _ := parts[0].(*syntax.ParamExp)
			if first != nil && (strings.HasSuffix(first.Param.Value, "root") || first.Param.Value == "co") {
				candidates = append(candidates, path.Clean(tail[1:]), path.Join(dir, tail))
			} else {
				candidates = append(candidates, path.Join(dir, tail), path.Clean(tail[1:]))
			}
		}
	}
	for _, p := range candidates {
		if _, ok := c.files[p]; ok {
			return p, true
		}
	}
	for _, p := range candidates {
		if _, ok := outside[p]; ok {
			return p, true
		}
	}
	if len(candidates) > 0 {
		return candidates[0], true
	}
	return "", false
}

func (c *checker) sourcesOf(file string) []source {
	if found, ok := c.sources[file]; ok {
		return found
	}
	found := []source{}
	if t := c.tree(file); t != nil {
		syntax.Walk(t, func(n syntax.Node) bool {
			call, ok := n.(*syntax.CallExpr)
			if !ok {
				return true
			}
			if name := commandName(call); name != "." && name != "source" {
				return true
			}
			if target, ok := c.sourcedPath(file, call); ok {
				found = append(found, source{target, call.Pos().Line()})
			} else {
				c.unresolved[file] = append(c.unresolved[file], finding{file, call.Pos().Line(), "sources a file this test cannot name", ""})
			}
			return true
		})
	}
	c.sources[file] = found
	return found
}

func (c *checker) reaches(file, goal string, seen map[string]bool) bool {
	if file == goal {
		return true
	}
	if _, ok := c.files[file]; !ok || seen[file] {
		return false
	}
	seen[file] = true
	return slices.ContainsFunc(c.sourcesOf(file), func(s source) bool { return c.reaches(s.target, goal, seen) })
}

// judge reads every call of one tree. offset is the number of lines before the tree's first line
// in the file (a nested string's tree starts on its string's line); fn is the function the tree's
// calls run in; within is the kind of string a nested tree came from, or "".
func (c *checker) judge(file string, node syntax.Node, offset uint, fn, within string) {
	vars := dockerVariables(node)
	syntax.Walk(node, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.FuncDecl:
			c.judge(file, x.Body, offset, x.Name.Value, within)
			return false
		case *syntax.Stmt:
			call, ok := x.Cmd.(*syntax.CallExpr)
			if !ok {
				return true
			}
			if name := commandName(call); name == "sh" || name == "bash" {
				for _, r := range x.Redirs {
					if r.Hdoc != nil {
						c.nested(file, rendered(r.Hdoc, "X"), offset+r.Hdoc.Pos().Line()-1, fn, "heredoc")
					}
				}
			}
			return true
		case *syntax.CallExpr:
			c.call(file, x, vars, offset, fn, within)
		}
		return true
	})
}

func (c *checker) nested(file, text string, offset uint, fn, within string) {
	t, err := parse(file, text)
	if err != nil {
		c.verdict.violations = append(c.verdict.violations, finding{file, offset + 1, "the shell parser could not read a " + within + " string", err.Error()})
		return
	}
	c.judge(file, t, offset, fn, within)
}

func (c *checker) call(file string, call *syntax.CallExpr, vars map[string]bool, offset uint, fn, within string) {
	name := commandName(call)
	if name == "rig_docker" {
		c.verdict.chokePointCalls++
	}
	args := call.Args
	if len(args) == 0 {
		return
	}
	// A shell string runs wherever its sh -c sits: as the command, or behind a wrapper such as
	// until_true or timeout.
	for i := 0; i+2 < len(args); i++ {
		shell, _ := literal(args[i])
		flag, _ := literal(args[i+1])
		if (shell == "sh" || shell == "bash") && flag == "-c" {
			inner := args[i+2]
			c.nested(file, rendered(inner, "X"), offset+inner.Pos().Line()-1, fn, shell+" -c")
			break
		}
	}
	if name == "eval" {
		var words []string
		for _, a := range args[1:] {
			words = append(words, rendered(a, "X"))
		}
		c.nested(file, strings.Join(words, " "), offset+args[0].Pos().Line()-1, fn, "eval")
	}
	asCommand := dockerWord.MatchString(name)
	if !asCommand && len(args[0].Parts) > 0 {
		parts := args[0].Parts
		if q, ok := parts[0].(*syntax.DblQuoted); ok && len(parts) == 1 {
			parts = q.Parts
		}
		if pe, ok := parts[0].(*syntax.ParamExp); ok && len(parts) == 1 && vars[pe.Param.Value] {
			asCommand = true
		}
	}
	asArgument := slices.ContainsFunc(args[1:], func(a *syntax.Word) bool { v, _ := literal(a); return dockerWord.MatchString(v) })
	if !asCommand && !asArgument {
		return
	}
	c.verdict.dockerWords++
	first := ""
	if len(args) > 1 {
		first, _ = literal(args[1])
	}
	lookup := (name == "command" && (first == "-v" || first == "-V")) || name == "type" || name == "which" || name == "hash"
	allowed := within == "" &&
		(slices.Contains(chokePoints[file], fn) ||
			(!asCommand && (lookup || name == "[" || name == "test" || (file == skillRig && name == "bounded_call"))))
	if allowed {
		return
	}
	why := "runs docker outside the choke point"
	switch {
	case within != "":
		why = "docker inside a " + within + " string"
	case !asCommand:
		why = "docker is an argument of " + name
	}
	var printed strings.Builder
	syntax.NewPrinter(syntax.SingleLine(true)).Print(&printed, call)
	text := printed.String()
	if len(text) > 120 {
		text = text[:120]
	}
	c.verdict.violations = append(c.verdict.violations, finding{file, offset + call.Pos().Line(), why, text})
}

func judgeRigs(files map[string]string, roots ...string) verdict {
	c := &checker{files: files, trees: map[string]*syntax.File{}, sources: map[string][]source{}, unresolved: map[string][]finding{}}
	for file := range files {
		if file != rigServices && c.reaches(file, rigServices, map[string]bool{}) {
			c.verdict.rigs = append(c.verdict.rigs, file)
		}
	}
	slices.Sort(c.verdict.rigs)
	closure := map[string]bool{}
	pending := slices.Clone(c.verdict.rigs)
	for _, r := range roots {
		if _, ok := files[r]; ok {
			pending = append(pending, r)
		}
	}
	for len(pending) > 0 {
		file := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if closure[file] {
			continue
		}
		if !isJudged(file) {
			if _, ok := outside[file]; !ok {
				c.verdict.violations = append(c.verdict.violations, finding{file, 0, "a rig sources this file from outside the judged trees", ""})
			}
			closure[file] = true
			continue
		}
		if _, ok := files[file]; !ok {
			c.verdict.violations = append(c.verdict.violations, finding{file, 0, "a rig sources this file and this test cannot read it", ""})
			closure[file] = true
			continue
		}
		closure[file] = true
		c.verdict.judged = append(c.verdict.judged, file)
		for _, s := range c.sourcesOf(file) {
			pending = append(pending, s.target)
		}
	}
	slices.Sort(c.verdict.judged)
	for _, file := range c.verdict.judged {
		c.verdict.violations = append(c.verdict.violations, c.unresolved[file]...)
		if t := c.tree(file); t != nil {
			c.judge(file, t, 0, "", "")
		}
	}
	return c.verdict
}

// repoRoot is the repository's root: the test runs in its package's directory, under Bazel's
// runfiles or in a checkout.
func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func shellFiles(t *testing.T) map[string]string {
	t.Helper()
	root := repoRoot(t)
	files := map[string]string{}
	for _, dir := range judged {
		err := filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(p, ".sh") {
				return nil
			}
			text, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			files[filepath.ToSlash(rel)] = string(text)
			return nil
		})
		if err != nil {
			t.Fatalf("reading %s: %v", dir, err)
		}
	}
	return files
}

func TestEveryRigDockerCallGoesThroughTheChokePoint(t *testing.T) {
	v := judgeRigs(shellFiles(t), skillRig)
	t.Logf("judged %d files of %d rigs (%s) and %s: %d docker words, %d rig_docker calls",
		len(v.judged), len(v.rigs), strings.Join(v.rigs, ", "), skillRig, v.dockerWords, v.chokePointCalls)
	// An instrument that read nothing has not passed: fewer rigs than the four entry scripts that
	// source rig-services.sh (claude-backend-tmux, multi-task-release, single-node-acceptance,
	// workflow-production), or no call at all, is UNKNOWN.
	if len(v.rigs) < 4 || v.dockerWords == 0 || v.chokePointCalls == 0 {
		t.Errorf("UNKNOWN: judged %d rigs, %d docker words, %d rig_docker calls", len(v.rigs), v.dockerWords, v.chokePointCalls)
	}
	for _, f := range v.violations {
		t.Errorf("%s: %s", f, f.text)
	}
}

// The checker must be able to fail: each bypass shape below is one finding, and the allowed forms
// are none.
const fixtureServices = `docker_daemon() { timeout 1 docker version; }
rig_docker() { timeout 1 docker "$@"; }
`

const fixtureRig = `# shellcheck source-path=SCRIPTDIR source=lib/rig-services.sh
. "$(dirname "$0")/lib/rig-services.sh"
# shellcheck source-path=SCRIPTDIR source=lib/extra.sh
. "$(dirname "$0")/lib/extra.sh"
rig_docker ps
command -v docker >/dev/null
[ "$rig_backend" = docker ]
docker ps
timeout 5 docker ps
until_true 5 "the bypass" docker ps
d=docker
"$d" info
sh -c "docker ps"
env A=1 docker ps
printf '%s\n' x | xargs docker rm
bash <<'SH'
docker ps
SH
fail "docker could not start the container"
`

func sortedFindings(fs []finding) []string {
	out := make([]string, 0, len(fs))
	for _, f := range fs {
		out = append(out, f.String())
	}
	slices.Sort(out)
	return out
}

func TestTheCheckerReportsEachBypassShape(t *testing.T) {
	v := judgeRigs(map[string]string{
		rigServices:                  fixtureServices,
		"scripts/e2e/fixture-rig.sh": fixtureRig,
		"scripts/e2e/lib/extra.sh":   "extra() { docker images; }\n",
	})
	want := []string{
		"scripts/e2e/fixture-rig.sh:10: docker is an argument of until_true",
		"scripts/e2e/fixture-rig.sh:12: runs docker outside the choke point",
		"scripts/e2e/fixture-rig.sh:13: docker inside a sh -c string",
		"scripts/e2e/fixture-rig.sh:14: docker is an argument of env",
		"scripts/e2e/fixture-rig.sh:15: docker is an argument of xargs",
		"scripts/e2e/fixture-rig.sh:17: docker inside a heredoc string",
		"scripts/e2e/fixture-rig.sh:8: runs docker outside the choke point",
		"scripts/e2e/fixture-rig.sh:9: docker is an argument of timeout",
		"scripts/e2e/lib/extra.sh:1: runs docker outside the choke point",
	}
	if got := sortedFindings(v.violations); !slices.Equal(got, want) || !slices.Equal(v.rigs, []string{"scripts/e2e/fixture-rig.sh"}) {
		t.Errorf("rigs %v, findings:\n%s\nwant:\n%s", v.rigs, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestTheCheckerFailsClosedOnARigFileItCannotReadOrName(t *testing.T) {
	v := judgeRigs(map[string]string{
		rigServices: fixtureServices,
		"scripts/e2e/fixture-rig.sh": `. "$(dirname "$0")/lib/rig-services.sh"
. "$(dirname "$0")/lib/missing.sh"
. "$somewhere"
. "$root/packages/other/lib.sh"
`,
		"scripts/e2e/broken.sh": ". \"$(dirname \"$0\")/lib/rig-services.sh\"\nif then\n",
	})
	want := []string{
		"packages/other/lib.sh:0: a rig sources this file from outside the judged trees",
		"scripts/e2e/broken.sh:0: the shell parser could not read this file",
		"scripts/e2e/fixture-rig.sh:3: sources a file this test cannot name",
		"scripts/e2e/lib/missing.sh:0: a rig sources this file and this test cannot read it",
	}
	if got := sortedFindings(v.violations); !slices.Equal(got, want) {
		t.Errorf("findings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestTheCheckerFindsNoRigWhereNothingSourcesRigServices(t *testing.T) {
	v := judgeRigs(map[string]string{"scripts/e2e/lonely.sh": "docker ps\n"})
	if len(v.rigs) != 0 || v.dockerWords != 0 {
		t.Errorf("rigs %v, docker words %d; want none", v.rigs, v.dockerWords)
	}
}
