// Package rigdocker holds the guard on the e2e rigs' Docker calls.
//
// Every Docker call a rig makes goes through its rig's choke point: rig_docker
// (scripts/e2e/lib/rig-services.sh) runs only on the backend the run chose and always under a
// bound, and the skill-scenario rig runs docker only as an argument of its bounded_call. The test
// parses every shell file the rigs source or run, with the parser shfmt uses, and fails closed on
// the call shapes the rigs use: a docker program anywhere in a command's words is a finding, unless
// the command is the choke point, a PATH lookup, or one of the few commands that never run their
// arguments (neverRuns). A word is a docker program when its value's first field is docker,
// whatever flags follow, after resolving the variables that the shell running it can hold: those
// its own sourced closure assigns, and those any judged file exports (export, declare -x, X=… cmd).
// Text a shell named sh or bash runs (sh -c, eval, trap, an alias, a heredoc, a here string, a
// pipe or a process substitution into such a shell, a command line in one word) is judged as
// shell. It also fails on a sourced or run file it cannot read or name, a file it cannot parse, a
// root it was asked to judge and could not read, an entry rig it did not find, and a closure with
// no docker word. scripts/e2e/docs/lib/rig-services.md names the shapes it does not see.
package rigdocker

import (
	"cmp"
	"fmt"
	"io/fs"
	"maps"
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
	dockerCall  = "scripts/e2e/lib/docker-call.sh"
	skillRig    = "packages/pi-legion/scripts/skill-scenarios/rig.sh"
)

// The entry scripts that source rig-services.sh: each must be among the rigs judged, so a rig that
// moves out of the judged trees or stops sourcing rig-services.sh does not drop out unseen.
var entryRigs = []string{
	"scripts/e2e/claude-backend-tmux.sh",
	"scripts/e2e/multi-task-release.sh",
	"scripts/e2e/single-node-acceptance.sh",
	"scripts/e2e/workflow-production.sh",
}

// The trees and files whose shell the test reads and judges. A rig that sources or runs a file
// from anywhere else fails the test until the file is added here and to the test's data.
var judged = []string{
	"scripts/e2e/",
	"packages/pi-legion/scripts/skill-scenarios/",
	"packages/dispatch/e2e/run-server.sh",
	"packages/envoy/scripts/lib/exec-env.sh",
	"packages/envoy/scripts/lib/nats-host.sh",
	"packages/envoy/scripts/lib/pg-url.sh",
	"scripts/daemon-contract.sh",
}

// Functions whose bodies may run docker themselves: the one decision and the one choke point.
var chokePoints = map[string][]string{
	rigServices: {"docker_daemon", "rig_docker"},
	skillRig:    {"docker_daemon"},
}

var (
	dockerWord          = regexp.MustCompile(`^(/\S*/)?docker(-compose)?$`)
	dockerTail          = regexp.MustCompile(`/docker(-compose)?$`)
	shellWord           = regexp.MustCompile(`^(/\S*/)?(ba)?sh$`)
	identifier          = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	commandFlag         = regexp.MustCompile(`^-[A-Za-z]*c[A-Za-z]*$`)
	hashPathFlag        = regexp.MustCompile(`^-[A-Za-z]*p[A-Za-z]*$`)
	variableReference   = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)`)
	sourceDirective     = regexp.MustCompile(`\bsource=(\S+)`)
	sourcePathDirective = regexp.MustCompile(`\bsource-path=(\S+)`)
)

// neverRuns are the commands that never run their arguments, so a docker program among them is
// text: the shell's printing builtins, read and unset, the tests, and the message functions note
// and fail. Every other command, a launcher, a wrapper or an unknown function, is taken to run its
// arguments. A declaration (local, export …) is no command: the parser reads it as assignments.
// A function a judged file defines for one of these names is checked (beyondPrinting); an alias,
// a hash -p with its path joined to the flag, and a function that shadows a lookup are not, and
// scripts/e2e/docs/lib/rig-services.md names them as limits.
var neverRuns = map[string]bool{
	"printf": true, "echo": true, "unset": true, "read": true, "[": true, "test": true, "note": true, "fail": true,
}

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
	runs       map[string][]source
	unresolved map[string][]finding
	vars       map[string]map[string]bool // per judged file: the docker variables its shells can hold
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
			b.WriteString(unescaped(p.Value))
		case *syntax.SglQuoted:
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			for _, inner := range p.Parts {
				lit, ok := inner.(*syntax.Lit)
				if !ok {
					return "", false
				}
				b.WriteString(unescaped(lit.Value))
			}
		default:
			return "", false
		}
	}
	return b.String(), true
}

// unescaped drops the backslash of each escape, so \docker reads as docker.
func unescaped(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// fieldPiece is one part of a value's first field: literal text, or an expansion.
type fieldPiece struct {
	lit string
	exp syntax.WordPart
}

// firstField is a value's first field, as word splitting would cut it once the value is expanded
// unquoted: the parts up to the first blank in its literal text, quoted or not.
func firstField(parts []syntax.WordPart) []fieldPiece {
	var out []fieldPiece
	text := func(v string) bool {
		if len(out) == 0 {
			v = strings.TrimLeft(v, " \t\n")
		}
		if i := strings.IndexAny(v, " \t\n"); i >= 0 {
			if i > 0 {
				out = append(out, fieldPiece{lit: v[:i]})
			}
			return false
		}
		if v != "" {
			out = append(out, fieldPiece{lit: v})
		}
		return true
	}
	var walk func([]syntax.WordPart) bool
	walk = func(ps []syntax.WordPart) bool {
		for _, part := range ps {
			more := true
			switch p := part.(type) {
			case *syntax.Lit:
				more = text(unescaped(p.Value))
			case *syntax.SglQuoted:
				more = text(p.Value)
			case *syntax.DblQuoted:
				more = walk(p.Parts)
			default:
				out = append(out, fieldPiece{exp: part})
			}
			if !more {
				return false
			}
		}
		return true
	}
	walk(parts)
	return out
}

// programWord says whether a word's value is a docker program: its first field is docker (any
// path), whatever flags follow; or one expansion that is a docker program (a variable the closure
// gives such a value, ${DOCKER:-docker}, the path `command -v docker` prints); or a path that an
// expansion starts and /docker ends.
func programWord(w *syntax.Word, vars map[string]bool) bool {
	field := firstField(w.Parts)
	if len(field) == 0 {
		return false
	}
	var literalText strings.Builder
	expansions := 0
	for _, p := range field {
		if p.exp != nil {
			expansions++
		}
		literalText.WriteString(p.lit)
	}
	switch {
	case expansions == 0:
		return dockerWord.MatchString(literalText.String())
	case len(field) == 1:
		return dockerExpansion(field[0].exp, vars)
	default:
		return dockerTail.MatchString(field[len(field)-1].lit)
	}
}

func dockerExpansion(part syntax.WordPart, vars map[string]bool) bool {
	switch p := part.(type) {
	case *syntax.ParamExp:
		if p.Param == nil || p.Length {
			return false
		}
		return vars[p.Param.Value] || (p.Exp != nil && p.Exp.Word != nil && programWord(p.Exp.Word, vars))
	case *syntax.CmdSubst:
		if len(p.Stmts) != 1 {
			return false
		}
		call, ok := p.Stmts[0].Cmd.(*syntax.CallExpr)
		if !ok {
			return false
		}
		var words []string
		for _, a := range call.Args {
			w, ok := literal(a)
			if !ok {
				return false
			}
			words = append(words, w)
		}
		switch {
		case len(words) == 2 && words[0] == "which":
			return dockerWord.MatchString(words[1])
		case len(words) == 3 && (words[0] == "command" && words[1] == "-v" || words[0] == "type" && (words[1] == "-P" || words[1] == "-p")):
			return dockerWord.MatchString(words[2])
		}
	}
	return false
}

// rendered is a word's text with each expansion written as mark, to read the literal tail of a
// path or to name a command.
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

// addDockerVariables adds to vars each variable a tree gives a docker program: an assignment whose
// value is one (X=docker, X="docker -H …", X=${DOCKER:-docker}, X=$(command -v docker), X=$Y
// where Y is one), an array with one among its elements, ${X:=docker}, a for loop over a list
// that holds one, read or mapfile fed one by a here string or heredoc, printf -v X with one, and
// each of these inside an eval string, which runs in the same shell. It reports whether it added
// any; the closure's variables are the fixpoint, since Y may be set in a later file.
func addDockerVariables(tree syntax.Node, vars map[string]bool) bool {
	added := false
	mark := func(name string) {
		if !vars[name] {
			vars[name] = true
			added = true
		}
	}
	isProgram := func(w *syntax.Word) bool { return w != nil && programWord(w, vars) }
	syntax.Walk(tree, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.Assign:
			if x.Name == nil {
				return true
			}
			values := []*syntax.Word{x.Value}
			if x.Array != nil {
				for _, e := range x.Array.Elems {
					values = append(values, e.Value)
				}
			}
			if slices.ContainsFunc(values, isProgram) {
				mark(x.Name.Value)
			}
		case *syntax.ParamExp:
			if x.Param != nil && x.Exp != nil && (x.Exp.Op == syntax.AssignUnset || x.Exp.Op == syntax.AssignUnsetOrNull) && isProgram(x.Exp.Word) {
				mark(x.Param.Value)
			}
		case *syntax.WordIter:
			if slices.ContainsFunc(x.Items, isProgram) {
				mark(x.Name.Value)
			}
		case *syntax.Stmt:
			call, ok := x.Cmd.(*syntax.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			switch commandName(call) {
			case "read", "mapfile", "readarray":
				if slices.ContainsFunc(x.Redirs, func(r *syntax.Redirect) bool { return isProgram(fedText(r)) }) {
					for _, a := range call.Args[1:] {
						if name, ok := literal(a); ok && identifier.MatchString(name) {
							mark(name)
						}
					}
				}
			case "printf":
				if len(call.Args) > 3 {
					flag, _ := literal(call.Args[1])
					name, ok := literal(call.Args[2])
					if flag == "-v" && ok && slices.ContainsFunc(call.Args[3:], isProgram) {
						mark(name)
					}
				}
			case "eval":
				var words []string
				for _, a := range call.Args[1:] {
					words = append(words, shellText(a, vars))
				}
				if t, err := parse("eval", strings.Join(words, " ")); err == nil && addDockerVariables(t, vars) {
					added = true
				}
			}
		}
		return true
	})
	return added
}

// fedText is the text a here-document or here string feeds a command's stdin, or nil.
func fedText(r *syntax.Redirect) *syntax.Word {
	if r.Hdoc != nil {
		return r.Hdoc
	}
	if r.Op == syntax.WordHdoc {
		return r.Word
	}
	return nil
}

// exportedNames adds to names each variable a tree exports (export X, declare -x X) or hands to
// one command's process (X=… cmd): a child process holds it, whichever rig it is.
func exportedNames(tree syntax.Node, names map[string]bool) {
	syntax.Walk(tree, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.DeclClause:
			exports := x.Variant.Value == "export"
			for _, a := range x.Args {
				if a.Name != nil || a.Value == nil {
					continue
				}
				if flag, ok := literal(a.Value); ok && strings.HasPrefix(flag, "-") && strings.Contains(flag, "x") {
					exports = true
				}
			}
			for _, a := range x.Args {
				if exports && a.Name != nil {
					names[a.Name.Value] = true
				}
			}
		case *syntax.CallExpr:
			for _, a := range x.Assigns {
				if len(x.Args) > 0 && a.Name != nil {
					names[a.Name.Value] = true
				}
			}
		}
		return true
	})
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
// comment lines above it, or else from its argument's path.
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
		candidates = append(candidates, wordPaths(file, call.Args[1])...)
	}
	for _, p := range candidates {
		if _, ok := c.files[p]; ok {
			return p, true
		}
	}
	if len(candidates) > 0 {
		return candidates[0], true
	}
	return "", false
}

// wordPaths are the files of the checkout a word that ends in .sh can name, likeliest first. A
// path after the checkout's root ($root/…, $repo_root/…, $co/…, $checkout/…) is the repository's;
// one after $(dirname …), ${BASH_SOURCE…}, $here or another expansion is the file's own
// directory's. A relative literal path is the repository's or the directory's; an absolute one is
// outside the checkout.
func wordPaths(file string, word *syntax.Word) []string {
	dir := path.Dir(file)
	text := rendered(word, "\x00")
	if !strings.HasSuffix(text, ".sh") || strings.HasPrefix(text, "/") {
		return nil
	}
	if !strings.Contains(text, "\x00") {
		return []string{path.Clean(text), path.Join(dir, text)}
	}
	tail := text[strings.LastIndex(text, "\x00")+1:]
	if !strings.HasPrefix(tail, "/") {
		return nil
	}
	parts := word.Parts
	if q, ok := parts[0].(*syntax.DblQuoted); ok && len(q.Parts) > 0 {
		parts = q.Parts
	}
	first, _ := parts[0].(*syntax.ParamExp)
	if first != nil && first.Param != nil && (strings.HasSuffix(first.Param.Value, "root") || first.Param.Value == "co" || first.Param.Value == "checkout") {
		return []string{path.Clean(tail[1:]), path.Join(dir, tail)}
	}
	return []string{path.Join(dir, tail), path.Clean(tail[1:])}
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

// runsOf are the shell files a file's commands run as scripts of their own (bash "$root/x.sh",
// start_process name "$here/x.sh"). A word naming no file in a judged tree names a script this
// test cannot read: one the rig writes at run time, or one it reaches through a variable whose
// value the word does not spell. One naming a file outside the judged trees is kept, so that the
// file fails the test until it is judged.
func (c *checker) runsOf(file string) []source {
	if found, ok := c.runs[file]; ok {
		return found
	}
	found := []source{}
	if t := c.tree(file); t != nil {
		syntax.Walk(t, func(n syntax.Node) bool {
			call, ok := n.(*syntax.CallExpr)
			if !ok {
				return true
			}
			if name := commandName(call); name == "." || name == "source" || neverRuns[name] {
				return true
			}
			for _, a := range call.Args {
				candidates := wordPaths(file, a)
				if i := slices.IndexFunc(candidates, func(p string) bool { _, ok := c.files[p]; return ok }); i >= 0 {
					found = append(found, source{candidates[i], call.Pos().Line()})
				} else if len(candidates) > 0 && !isJudged(candidates[0]) {
					found = append(found, source{candidates[0], call.Pos().Line()})
				}
			}
			return true
		})
	}
	c.runs[file] = found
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
	vars := maps.Clone(c.vars[file])
	for addDockerVariables(node, vars) {
	}
	syntax.Walk(node, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.FuncDecl:
			if name := x.Name.Value; neverRuns[name] {
				if ran := beyondPrinting(x.Body); ran != "" {
					why := "defines " + name + " to run " + ran + ", and this test takes " + name + " never to run its arguments"
					c.verdict.violations = append(c.verdict.violations, finding{file, offset + x.Pos().Line(), why, excerpt(x)})
				}
			}
			c.judge(file, x.Body, offset, x.Name.Value, within)
			return false
		case *syntax.Stmt:
			// A here-document or here string fed to a shell is its script.
			if call, ok := x.Cmd.(*syntax.CallExpr); ok && readsScript(call) {
				for _, r := range x.Redirs {
					if w := fedText(r); w != nil {
						kind := "heredoc"
						if r.Hdoc == nil {
							kind = "here"
						}
						c.nested(file, shellText(w, vars), offset+w.Pos().Line()-1, fn, kind)
					}
				}
			}
			return true
		case *syntax.BinaryCmd:
			// What a pipe's left side prints, a shell on its right runs: `echo 'docker ps' | bash`,
			// `{ …; } | sh`.
			if y, ok := x.Y.Cmd.(*syntax.CallExpr); ok && (x.Op == syntax.Pipe || x.Op == syntax.PipeAll) && readsScript(y) {
				if text := printedText([]*syntax.Stmt{x.X}, vars); namesDocker(text, vars) {
					c.nested(file, text, offset+x.X.Pos().Line()-1, fn, "piped shell")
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

// shellText is a word's text, to parse as the shell string it carries: each expansion that is a
// docker program reads as docker, a command substitution whose printed text names docker reads as
// that text, and any other expansion as X.
func shellText(w *syntax.Word, vars map[string]bool) string {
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
			case *syntax.CmdSubst:
				switch text := printedText(p.Stmts, vars); {
				case dockerExpansion(p, vars):
					b.WriteString("docker")
				case strings.Contains(text, "docker"):
					b.WriteString(text)
				default:
					b.WriteString("X")
				}
			default:
				if dockerExpansion(part, vars) {
					b.WriteString("docker")
				} else {
					b.WriteString("X")
				}
			}
		}
	}
	parts(w.Parts)
	return b.String()
}

// printedText is what a list of commands prints, as a script a shell would read from it: each
// call's arguments, and each here-document or here string, one per line.
func printedText(stmts []*syntax.Stmt, vars map[string]bool) string {
	var lines []string
	for _, s := range stmts {
		syntax.Walk(s, func(n syntax.Node) bool {
			switch x := n.(type) {
			case *syntax.CmdSubst:
				return false
			case *syntax.Stmt:
				for _, r := range x.Redirs {
					if w := fedText(r); w != nil {
						lines = append(lines, shellText(w, vars))
					}
				}
			case *syntax.CallExpr:
				var words []string
				for _, a := range x.Args[min(1, len(x.Args)):] {
					words = append(words, shellText(a, vars))
				}
				lines = append(lines, strings.Join(words, " "))
			}
			return true
		})
	}
	return strings.Join(lines, "\n")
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
	first := ""
	if len(args) > 1 {
		first, _ = literal(args[1])
	}
	// hash -p PATH NAME makes NAME run PATH, as an alias does, so it is no lookup.
	lookup := (name == "command" && (first == "-v" || first == "-V")) || name == "type" || name == "which" ||
		(name == "hash" && !slices.ContainsFunc(args[1:], func(a *syntax.Word) bool { v, _ := literal(a); return hashPathFlag.MatchString(v) }))
	chokePoint := within == "" && slices.Contains(chokePoints[file], fn)
	exempt := lookup || neverRuns[name] || name == "rig_docker" || (within == "" && file == skillRig && name == "bounded_call")
	if within == "" && file == dockerCall && fn == "docker_call" && name == "python3" && len(args) == 6 {
		if field := firstField(args[1].Parts); len(field) == 1 {
			part, ok := field[0].exp.(*syntax.ParamExp)
			exempt = exempt || (ok && part.Param.Value == "docker_call_program")
		}
	}
	// The words a call hands a shell as its script are judged as that script, not as words.
	script := map[*syntax.Word]bool{}
	// A shell string runs wherever its sh -c sits: as the command, or behind a wrapper such as
	// until_true or timeout.
	for i := 0; i+2 < len(args); i++ {
		shell, _ := literal(args[i])
		flag, _ := literal(args[i+1])
		if shellWord.MatchString(shell) && commandFlag.MatchString(flag) {
			inner := args[i+2]
			script[inner] = true
			c.nested(file, shellText(inner, vars), offset+inner.Pos().Line()-1, fn, shell+" "+flag)
			break
		}
	}
	if name == "eval" {
		var words []string
		for _, a := range args[1:] {
			script[a] = true
			words = append(words, shellText(a, vars))
		}
		c.nested(file, strings.Join(words, " "), offset+args[0].Pos().Line()-1, fn, "eval")
	}
	// A trap's string runs when its signal comes.
	if name == "trap" && len(args) > 1 {
		script[args[1]] = true
		if text := shellText(args[1], vars); namesDocker(text, vars) {
			c.nested(file, text, offset+args[1].Pos().Line()-1, fn, "trap")
		}
	}
	// An alias's value runs wherever its name is a command.
	if name == "alias" {
		for _, a := range args[1:] {
			if alias, value, ok := strings.Cut(shellText(a, vars), "="); ok && alias != "" && namesDocker(value, vars) {
				script[a] = true
				c.nested(file, value, offset+a.Pos().Line()-1, fn, "shell alias")
			}
		}
	}
	// What a process substitution prints, a shell among the words reads as its script.
	if readsScript(call) {
		for _, a := range args[1:] {
			for _, part := range a.Parts {
				if ps, ok := part.(*syntax.ProcSubst); ok {
					if text := printedText(ps.Stmts, vars); namesDocker(text, vars) {
						c.nested(file, text, offset+ps.Pos().Line()-1, fn, "<(…)")
					}
				}
			}
		}
	}
	// A command line in one word may reach a shell through any program (tmux new-session, ssh,
	// su -c, watch), so a word that names docker after its first field is judged as one.
	if !exempt && !chokePoint {
		for _, a := range args[1:] {
			if text := shellText(a, vars); !script[a] && !programWord(a, vars) && strings.ContainsAny(text, " \t\n;&|") && namesDocker(text, vars) {
				script[a] = true
				c.nested(file, text, offset+a.Pos().Line()-1, fn, "command-line")
			}
		}
	}
	// Fail closed: a docker program anywhere in the words is a call, unless the command never runs
	// its arguments or is the choke point.
	asCommand := programWord(args[0], vars)
	asArgument := slices.ContainsFunc(args[1:], func(a *syntax.Word) bool { return !script[a] && programWord(a, vars) })
	if !asCommand && !asArgument {
		return
	}
	c.verdict.dockerWords++
	if chokePoint || (!asCommand && exempt) {
		return
	}
	why := "runs docker outside the choke point"
	switch {
	case within != "":
		why = "docker inside a " + within + " string"
	case !asCommand:
		why = "docker is an argument of " + cmp.Or(name, rendered(args[0], "$…"))
	}
	c.verdict.violations = append(c.verdict.violations, finding{file, offset + call.Pos().Line(), why, excerpt(call)})
}

// excerpt is a node's text on one line, cut to 120 bytes, for a finding's message.
func excerpt(n syntax.Node) string {
	var printed strings.Builder
	syntax.NewPrinter(syntax.SingleLine(true)).Print(&printed, n)
	text := printed.String()
	if len(text) > 120 {
		text = text[:120]
	}
	return text
}

// beyondPrinting names the first command a function body runs other than the commands that never
// run their arguments, exit and return, or is "" when it runs none: a never-runs name defined to
// run more may run its arguments.
func beyondPrinting(body syntax.Node) string {
	ran := ""
	syntax.Walk(body, func(n syntax.Node) bool {
		if call, ok := n.(*syntax.CallExpr); ok && ran == "" && len(call.Args) > 0 {
			if name := commandName(call); !neverRuns[name] && name != "exit" && name != "return" {
				ran = cmp.Or(name, rendered(call.Args[0], "$…"))
			}
		}
		return ran == ""
	})
	return ran
}

// readsScript says whether a call runs a shell that reads its script from stdin or a file
// argument: a shell among its words (bash, timeout 5 sh, env A=1 bash -s) and no -c, alone or in a
// group of flags (-ec).
func readsScript(call *syntax.CallExpr) bool {
	shell := false
	for _, a := range call.Args {
		v, _ := literal(a)
		if commandFlag.MatchString(v) {
			return false
		}
		shell = shell || shellWord.MatchString(v)
	}
	return shell
}

// namesDocker says whether shell text may run docker: it holds the word docker, or names a
// variable the shell running it holds a docker program in.
func namesDocker(text string, vars map[string]bool) bool {
	if strings.Contains(text, "docker") {
		return true
	}
	return slices.ContainsFunc(variableReference.FindAllStringSubmatch(text, -1), func(m []string) bool { return vars[m[1]] })
}

func judgeRigs(files map[string]string, roots ...string) verdict {
	c := &checker{files: files, trees: map[string]*syntax.File{}, sources: map[string][]source{}, runs: map[string][]source{}, unresolved: map[string][]finding{}}
	for file := range files {
		if file != rigServices && c.reaches(file, rigServices, map[string]bool{}) {
			c.verdict.rigs = append(c.verdict.rigs, file)
		}
	}
	slices.Sort(c.verdict.rigs)
	closure := map[string]bool{}
	pending := slices.Clone(c.verdict.rigs)
	scopes := slices.Clone(c.verdict.rigs)
	for _, r := range roots {
		if _, ok := files[r]; ok {
			pending = append(pending, r)
			scopes = append(scopes, r)
		} else {
			c.verdict.violations = append(c.verdict.violations, finding{r, 0, "this test judges this file and cannot read it", ""})
		}
	}
	for len(pending) > 0 {
		file := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if closure[file] {
			continue
		}
		if !isJudged(file) {
			c.verdict.violations = append(c.verdict.violations, finding{file, 0, "a rig sources or runs this file from outside the judged trees", ""})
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
		for _, s := range c.runsOf(file) {
			pending = append(pending, s.target)
			scopes = append(scopes, s.target)
		}
	}
	slices.Sort(c.verdict.judged)
	c.vars = c.scopedVariables(scopes)
	for _, file := range c.verdict.judged {
		c.verdict.violations = append(c.verdict.violations, c.unresolved[file]...)
		if t := c.tree(file); t != nil {
			c.judge(file, t, 0, "", "")
		}
	}
	return c.verdict
}

// scopedVariables are, for each judged file, the docker variables a shell that reads it can hold.
// A shell variable lives in one process: it reaches the files that process sources, not another
// rig that sources the same library. So each root's variables (a rig's, or a script's a rig runs)
// are the fixpoint over its own sourced closure, and a file read by several roots holds them all.
// An exported variable reaches every root's shell, since one may run another.
func (c *checker) scopedVariables(roots []string) map[string]map[string]bool {
	judged := map[string]bool{}
	exported := map[string]bool{}
	for _, file := range c.verdict.judged {
		judged[file] = true
		if t := c.tree(file); t != nil {
			exportedNames(t, exported)
		}
	}
	inherited := map[string]bool{}
	for {
		scoped := map[string]map[string]bool{}
		for _, root := range roots {
			closure := map[string]bool{}
			c.closureOf(root, judged, closure)
			vars := maps.Clone(inherited)
			for added := true; added; {
				added = false
				for file := range closure {
					if t := c.tree(file); t != nil && addDockerVariables(t, vars) {
						added = true
					}
				}
			}
			for file := range closure {
				if scoped[file] == nil {
					scoped[file] = map[string]bool{}
				}
				maps.Copy(scoped[file], vars)
			}
		}
		grew := false
		for _, vars := range scoped {
			for name := range vars {
				if exported[name] && !inherited[name] {
					inherited[name] = true
					grew = true
				}
			}
		}
		if !grew {
			return scoped
		}
	}
}

// closureOf adds to files root and each judged file it sources, at any depth.
func (c *checker) closureOf(root string, judged, files map[string]bool) {
	if files[root] || !judged[root] {
		return
	}
	files[root] = true
	for _, s := range c.sourcesOf(root) {
		c.closureOf(s.target, judged, files)
	}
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

// unknown names what the verdict could not see: an entry rig that is not among the rigs it judged,
// or no docker word or rig_docker call at all. An instrument that read nothing has not passed.
func unknown(v verdict, entries []string) []string {
	var out []string
	for _, e := range entries {
		if !slices.Contains(v.rigs, e) {
			out = append(out, e+" is not among the rigs judged: it is gone, or it no longer sources "+rigServices)
		}
	}
	if v.dockerWords == 0 || v.chokePointCalls == 0 {
		out = append(out, fmt.Sprintf("judged %d docker words and %d rig_docker calls", v.dockerWords, v.chokePointCalls))
	}
	return out
}

func TestEveryRigDockerCallGoesThroughTheChokePoint(t *testing.T) {
	v := judgeRigs(shellFiles(t), skillRig)
	t.Logf("judged %d files (%s); rigs %s; %d docker words, %d rig_docker calls",
		len(v.judged), strings.Join(v.judged, ", "), strings.Join(v.rigs, ", "), v.dockerWords, v.chokePointCalls)
	for _, u := range unknown(v, entryRigs) {
		t.Errorf("UNKNOWN: %s", u)
	}
	for _, f := range v.violations {
		t.Errorf("%s: %s", f, f.text)
	}
}

// The checker must be able to fail: each bypass shape below is one finding, and the allowed forms
// are none.
const fixtureServices = `docker_daemon() { timeout 1 docker version; }
choose_rig_backend() { if docker_daemon 1; then rig_backend=docker; else rig_backend=host; fi; }
rig_docker() { timeout 1 docker "$@" || { until_true_stop="docker $1 did not end within 1 s"; printf 'rig_docker: %s\n' "$until_true_stop" >&2; }; }
svc_docker=docker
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
probe() { "$d" ps; }
cross() { "$svc_docker" volume ls; }
trap 'docker rm -f x' EXIT
\docker ps
"${DOCKER:-docker}" ps
echo 'docker ps' | bash
timeout 5 "$d" ps
stop="docker $1 did not end"
report() { printf '%s\n' "$stop"; note "$d"; }
dc="docker compose"
$dc up
runit() { "$@"; }
runit "$d" ps
dw=$(command -v docker)
"$dw" ps
runit printf '%s\n' "$stop"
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
		"scripts/e2e/fixture-rig.sh:20: runs docker outside the choke point",
		"scripts/e2e/fixture-rig.sh:21: runs docker outside the choke point",
		"scripts/e2e/fixture-rig.sh:22: docker inside a trap string",
		"scripts/e2e/fixture-rig.sh:23: runs docker outside the choke point",
		"scripts/e2e/fixture-rig.sh:24: runs docker outside the choke point",
		"scripts/e2e/fixture-rig.sh:25: docker inside a piped shell string",
		"scripts/e2e/fixture-rig.sh:26: docker is an argument of timeout",
		"scripts/e2e/fixture-rig.sh:30: runs docker outside the choke point",
		"scripts/e2e/fixture-rig.sh:32: docker is an argument of runit",
		"scripts/e2e/fixture-rig.sh:34: runs docker outside the choke point",
		"scripts/e2e/fixture-rig.sh:35: docker is an argument of runit",
		"scripts/e2e/fixture-rig.sh:8: runs docker outside the choke point",
		"scripts/e2e/fixture-rig.sh:9: docker is an argument of timeout",
		"scripts/e2e/lib/extra.sh:1: runs docker outside the choke point",
	}
	if got := sortedFindings(v.violations); !slices.Equal(got, want) || !slices.Equal(v.rigs, []string{"scripts/e2e/fixture-rig.sh"}) {
		t.Errorf("rigs %v, findings:\n%s\nwant:\n%s", v.rigs, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// fixturePrelude is the rig each row below continues: the rigs' own launchers, with the shapes of
// their bodies, and a docker variable.
const fixturePrelude = `. "$(dirname "$0")/lib/rig-services.sh"
start_process() { local name=$1; shift; "$@" & }
start_with_settings() { local _name=$1; shift; start_process "$_name" exec_with_env "$@"; }
_held_exec() { local name=$2; shift 5; start_process "$name" python3 held-port.py -- "$@"; }
start_held() { _held_exec start_held "$1" "$3" --port-file "$1.port" "${@:4}"; }
start_kept() { _held_exec start_kept "$1" "$3" --from "$2.socket" "${@:4}"; }
bounded_call() { local seconds=$1; shift; timeout -s KILL "$seconds" "$@"; }
d=docker
`

type fixtureRow struct {
	name  string
	rig   string            // lines after fixturePrelude
	files map[string]string // other files of the tree, by path
	want  []string          // "rig:N: why", N counted from the row's first line; or another file's finding
}

func judgeRows(t *testing.T, rows []fixtureRow) {
	preludeLines := uint(strings.Count(fixturePrelude, "\n"))
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			files := map[string]string{rigServices: fixtureServices, "scripts/e2e/fixture-rig.sh": fixturePrelude + r.rig}
			maps.Copy(files, r.files)
			got := []string{}
			for _, f := range judgeRigs(files).violations {
				if f.file == "scripts/e2e/fixture-rig.sh" {
					got = append(got, fmt.Sprintf("rig:%d: %s", f.line-preludeLines, f.why))
				} else {
					got = append(got, f.String())
				}
			}
			slices.Sort(got)
			want := slices.Sorted(slices.Values(r.want))
			if !slices.Equal(got, want) {
				t.Errorf("findings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

// Every command but the choke point, a lookup and the few that never run their arguments is taken
// to run them, so a docker program among its words is a finding however the command runs it. A
// function that gives a never-runs name a body that runs more, and hash -p with docker as its own
// word, are findings too.
func TestTheCheckerTakesEveryOtherCommandToRunItsArguments(t *testing.T) {
	judgeRows(t, []fixtureRow{
		{name: "start_with_settings", rig: "start_with_settings x A=1 -- \"$d\" ps\n", want: []string{"rig:1: docker is an argument of start_with_settings"}},
		{name: "start_held", rig: "start_held x port fd -- \"$d\" ps\n", want: []string{"rig:1: docker is an argument of start_held"}},
		{name: "start_kept", rig: "start_kept x keeper fd -- \"$d\" ps\n", want: []string{"rig:1: docker is an argument of start_kept"}},
		{name: "held_exec", rig: "_held_exec start_held x fd --port-file x.port -- \"$d\" ps\n", want: []string{"rig:1: docker is an argument of _held_exec"}},
		{name: "bounded_call_outside_the_skill_rig", rig: "bounded_call 5 \"$d\" ps\n", want: []string{"rig:1: docker is an argument of bounded_call"}},
		{name: "with_broker_env", rig: "with_broker_env \"$d\" ps\n", want: []string{"rig:1: docker is an argument of with_broker_env"}},
		{name: "wrapper_of_timeout", rig: "w() { timeout 5 \"$@\"; }\nw \"$d\" ps\n", want: []string{"rig:2: docker is an argument of w"}},
		{name: "wrapper_of_a_slice", rig: "v() { start_process x \"${@:2}\"; }\nv y \"$d\" ps\n", want: []string{"rig:2: docker is an argument of v"}},
		{name: "global_flags_in_a_variable", rig: "dh=\"docker -H unix:///run/x.sock\"\n$dh ps\n", want: []string{"rig:2: runs docker outside the choke point"}},
		{name: "compose_flags_in_a_variable", rig: "dcf=\"docker compose -f x.yml\"\n$dcf up\n", want: []string{"rig:2: runs docker outside the choke point"}},
		{name: "for_loop", rig: "for x in jq docker; do \"$x\" ps; done\n", want: []string{"rig:1: runs docker outside the choke point"}},
		{name: "read_from_a_here_string", rig: "read -r rd <<<docker\n\"$rd\" ps\n", want: []string{"rig:2: runs docker outside the choke point"}},
		{name: "printf_v", rig: "printf -v pv %s docker\n\"$pv\" ps\n", want: []string{"rig:2: runs docker outside the choke point"}},
		{name: "copied_variable", rig: "b=$d\n\"$b\" ps\n", want: []string{"rig:2: runs docker outside the choke point"}},
		{name: "assignment_in_eval", rig: "eval 'e=docker'\n\"$e\" ps\n", want: []string{"rig:2: runs docker outside the choke point"}},
		{name: "array_behind_a_wrapper", rig: "cmd=(timeout 5 docker ps)\n\"${cmd[@]}\"\n", want: []string{"rig:2: runs docker outside the choke point"}},
		{name: "assign_default", rig: ": \"${dd:=docker}\"\n\"$dd\" ps\n", want: []string{"rig:1: docker is an argument of :", "rig:2: runs docker outside the choke point"}},
		{name: "inline_command_v", rig: "\"$(command -v docker)\" ps\n", want: []string{"rig:1: runs docker outside the choke point"}},
		{name: "here_string_to_a_shell", rig: "bash <<<'docker ps'\n", want: []string{"rig:1: docker inside a here string"}},
		{name: "block_piped_to_a_shell", rig: "{ echo 'docker ps'; } | bash\n", want: []string{"rig:1: docker inside a piped shell string"}},
		{name: "process_substitution_to_a_shell", rig: "bash <(printf '%s\\n' 'docker ps')\n", want: []string{"rig:1: docker inside a <(…) string"}},
		{name: "heredoc_printed_into_bash_c", rig: "bash -c \"$(cat <<'SH'\ndocker ps\nSH\n)\"\n", want: []string{"rig:1: docker inside a bash -c string"}},
		{name: "bash_lc", rig: "bash -lc 'cd /tmp && docker ps'\n", want: []string{"rig:1: docker inside a bash -lc string"}},
		{name: "command_line_for_tmux", rig: "tmux new-session -d \"cd /tmp; docker ps\"\n", want: []string{"rig:1: docker inside a command-line string"}},
		{name: "alias", rig: "shopt -s expand_aliases\nalias dk='docker -H unix:///run/x.sock'\ndk ps\n", want: []string{"rig:2: docker inside a shell alias string"}},
		{name: "script_the_rig_runs", rig: "bash \"$(dirname \"$0\")/lib/child.sh\"\n", files: map[string]string{"scripts/e2e/lib/child.sh": "docker ps\n"},
			want: []string{"scripts/e2e/lib/child.sh:1: runs docker outside the choke point"}},
		{name: "script_run_from_outside_the_trees", rig: "bash \"$root/packages/other/run.sh\"\n", want: []string{"packages/other/run.sh:0: a rig sources or runs this file from outside the judged trees"}},
		{name: "exported_variable_reaches_another_rig", rig: "export DK=docker\n", files: map[string]string{"scripts/e2e/other-rig.sh": ". \"$(dirname \"$0\")/lib/rig-services.sh\"\n\"$DK\" ps\n"},
			want: []string{"scripts/e2e/other-rig.sh:2: runs docker outside the choke point"}},
		{name: "note_defined_to_run_its_arguments", rig: "note() { \"$@\"; }\nnote \"$d\" ps\n", want: []string{"rig:1: defines note to run $…, and this test takes note never to run its arguments"}},
		{name: "fail_defined_to_eval_its_arguments", rig: "fail() { printf 'FAIL: %s\\n' \"$*\" >&2; eval \"$*\"; exit 1; }\nfail \"$d ps\"\n",
			want: []string{"rig:1: defines fail to run eval, and this test takes fail never to run its arguments"}},
		{name: "hash_p", rig: "hash -p \"$(command -v docker)\" dk\ndk ps\n", want: []string{"rig:1: docker is an argument of hash"}},
	})
}

// A docker program a command only prints, tests, looks up or holds is text, a note or fail a rig
// defines as printing stays a message, and a variable of one rig's shell does not reach another rig
// that sources the same library.
func TestTheCheckerKeepsTextQuiet(t *testing.T) {
	judgeRows(t, []fixtureRow{
		{name: "until_true_stop", rig: "note \"$until_true_stop\"\nprintf 'rig_docker: %s\\n' \"$until_true_stop\" >&2\n[ -z \"$until_true_stop\" ]\n"},
		{name: "rig_backend", rig: "printf '%s' \"$rig_backend\"\n"},
		{name: "printed_assignment", rig: "shown=\"docker -H unix:///run/x.sock\"\necho \"$shown\"\nprintf '%s\\n' \"$shown\"\n"},
		{name: "messages_defined_as_printing", rig: "note() { printf '   %s\\n' \"$*\"; }\nfail() { note \"FAIL: $*\" >&2; exit 1; }\nnote \"$d\" ps\nfail \"$d did not answer\"\n"},
		{name: "lookups", rig: "command -v docker >/dev/null\ncommand -V docker\ntype -P docker\nwhich docker\nhash docker\n"},
		{name: "variable_of_another_rig", rig: "for tool in jq docker; do command -v \"$tool\" >/dev/null; done\n",
			files: map[string]string{"scripts/e2e/other-rig.sh": ". \"$(dirname \"$0\")/lib/rig-services.sh\"\nview_tool \"$tool\"\n"}},
	})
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
		"packages/other/lib.sh:0: a rig sources or runs this file from outside the judged trees",
		"scripts/e2e/broken.sh:0: the shell parser could not read this file",
		"scripts/e2e/fixture-rig.sh:3: sources a file this test cannot name",
		"scripts/e2e/lib/missing.sh:0: a rig sources this file and this test cannot read it",
	}
	if got := sortedFindings(v.violations); !slices.Equal(got, want) {
		t.Errorf("findings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestTheCheckerFailsOnARootItCannotRead(t *testing.T) {
	v := judgeRigs(map[string]string{
		rigServices:                  fixtureServices,
		"scripts/e2e/fixture-rig.sh": ". \"$(dirname \"$0\")/lib/rig-services.sh\"\n",
	}, skillRig)
	want := []string{skillRig + ":0: this test judges this file and cannot read it"}
	if got := sortedFindings(v.violations); !slices.Equal(got, want) || slices.Contains(v.judged, skillRig) {
		t.Errorf("judged %v, findings:\n%s\nwant:\n%s", v.judged, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// An entry rig that moved out of the judged trees, or no longer sources rig-services.sh, is UNKNOWN
// even though the lib file that still sources it keeps the count of rigs up.
func TestTheCheckerNamesAnEntryRigItDidNotJudge(t *testing.T) {
	const sourcesServices = ". \"$(dirname \"$0\")/lib/rig-services.sh\"\nrig_docker ps\n"
	files := map[string]string{
		rigServices:                          fixtureServices,
		"scripts/e2e/lib/tmux-deployment.sh": ". \"$(dirname \"${BASH_SOURCE[0]}\")/rig-services.sh\"\n",
	}
	for _, e := range entryRigs {
		files[e] = sourcesServices
	}
	if got := unknown(judgeRigs(files), entryRigs); len(got) != 0 {
		t.Errorf("with every entry rig: %v; want none", got)
	}
	delete(files, "scripts/e2e/single-node-acceptance.sh")
	files["scripts/single-node-acceptance.sh"] = sourcesServices
	want := []string{"scripts/e2e/single-node-acceptance.sh is not among the rigs judged: it is gone, or it no longer sources " + rigServices}
	if got := unknown(judgeRigs(files), entryRigs); !slices.Equal(got, want) {
		t.Errorf("with single-node-acceptance.sh moved: %v; want %v", got, want)
	}
}

func TestTheCheckerFindsNoRigWhereNothingSourcesRigServices(t *testing.T) {
	v := judgeRigs(map[string]string{"scripts/e2e/lonely.sh": "docker ps\n"})
	if len(v.rigs) != 0 || v.dockerWords != 0 {
		t.Errorf("rigs %v, docker words %d; want none", v.rigs, v.dockerWords)
	}
}
