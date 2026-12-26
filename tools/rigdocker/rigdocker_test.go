// Package rigdocker holds the guard on the e2e rigs' Docker calls.
//
// Every Docker call a rig makes goes through its rig's choke point: rig_docker
// (scripts/e2e/lib/rig-services.sh) runs only on the backend the run chose and always under a
// bound, and the skill-scenario rig passes its Docker calls to docker_call. The test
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
	"crypto/sha256"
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
	rigServices    = "scripts/e2e/lib/rig-services.sh"
	skillRig       = "packages/pi-legion/scripts/skill-scenarios/rig.sh"
	externalMarker = " rigdocker: external"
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
	"packages/dispatch/e2e/migrate-database.sh",
	"packages/envoy/scripts/lib/exec-env.sh",
	"packages/envoy/scripts/lib/nats-host.sh",
	"packages/envoy/scripts/lib/pg-url.sh",
	"scripts/daemon-contract.sh",
}

// Functions whose bodies may run docker themselves: the one decision and the one choke point.
var chokePoints = map[string][]string{
	rigServices: {"docker_daemon", "rig_docker"},
}

var (
	dockerWord        = regexp.MustCompile(`^(/\S*/)?docker(-compose)?$`)
	dockerTail        = regexp.MustCompile(`/docker(-compose)?$`)
	shellWord         = regexp.MustCompile(`^(/\S*/)?(ba)?sh$`)
	identifier        = regexp.MustCompile(`^[A-Za-z_][A-Za-z_0-9]*$`)
	commandFlag       = regexp.MustCompile(`^-[A-Za-z]*c[A-Za-z]*$`)
	hashPathFlag      = regexp.MustCompile(`^-[A-Za-z]*p[A-Za-z]*$`)
	variableReference = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z_0-9]*)`)
	pathSegment       = regexp.MustCompile(`^[a-zA-Z0-9_.-]+$`)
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
	external        []finding
	violations      []finding
}

type checker struct {
	files      map[string]string
	trees      map[string]*syntax.File
	sources    map[string][]string
	runs       map[string][]string
	unresolved map[string][]finding
	external   map[string][]finding
	root       string
	vars       map[string]map[string]bool // per judged file: the docker variables its shells can hold
	verdict    verdict
}

func parse(name, text string) (*syntax.File, error) {
	return syntax.NewParser(syntax.Variant(syntax.LangBash), syntax.KeepComments(true)).Parse(strings.NewReader(text), name)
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

// lastLiteralPart finds a direct command's suffix without resolving an expansion.
func lastLiteralPart(w *syntax.Word) string {
	parts := w.Parts
	for len(parts) != 0 {
		switch p := parts[len(parts)-1].(type) {
		case *syntax.DblQuoted:
			parts = p.Parts
		case *syntax.Lit:
			return p.Value
		case *syntax.SglQuoted:
			return p.Value
		default:
			return ""
		}
	}
	return ""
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

// literalChild accepts only a script-directory or checkout-root anchor with
// literal file-name components. It never substitutes the checkout for cwd.
func literalChild(file, word string) (string, bool) {
	const start = `"$(realpath -e -- "$(dirname -- "${BASH_SOURCE[0]}")`
	dir := "."
	var name string
	switch {
	case strings.HasPrefix(word, start+`")"/`):
		dir, name = path.Dir(file), word[len(start)+4:]
	default:
		prefix := start + strings.Repeat("/..", strings.Count(file, "/")) + `")"/`
		if !strings.HasPrefix(word, prefix) {
			return "", false
		}
		name = word[len(prefix):]
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "." || part == ".." || !pathSegment.MatchString(part) {
			return "", false
		}
	}
	return path.Join(dir, name), true
}

// childOperand finds explicit shell files, not data arguments to another
// program. The Docker-word check independently still inspects wrapper arguments.
func childOperand(args []*syntax.Word) *syntax.Word {
	first := excerpt(args[0])
	if strings.HasSuffix(lastLiteralPart(args[0]), ".sh") {
		return args[0]
	}
	switch path.Base(first) {
	case "command", "env", "exec", "start_process", "start_with_settings", "timeout", "tmux", "xargs", `"$bun_bin"`:
		for i, a := range args[1:] {
			w, _ := literal(a)
			if shellWord.MatchString(w) || excerpt(a) == `"$BASH"` {
				// exec hands Python and other interpreters their arguments, not commands.
				return shellScriptOperand(args[i+2:])
			}
			if first == "exec" && (w == "python3" || w == "bun") {
				break
			}
		}
	default:
		w, _ := literal(args[0])
		if shellWord.MatchString(w) || first == `"$BASH"` {
			return shellScriptOperand(args[1:])
		}
	}
	return nil
}

func (c *checker) childEdges(file string) {
	if _, done := c.sources[file]; done {
		return
	}
	c.sources[file] = nil
	t := c.tree(file)
	if t == nil {
		return
	}
	text := c.files[file]
	markers := map[uint]string{}
	syntax.Walk(t, func(n syntax.Node) bool {
		if comment, ok := n.(*syntax.Comment); ok && (comment.Text == externalMarker || strings.HasPrefix(comment.Text, externalMarker+" ")) {
			markers[comment.Pos().Line()] = strings.TrimSpace(strings.TrimPrefix(comment.Text, externalMarker))
		}
		return true
	})
	// A directory change taints the rest of its shell scope, not its parent.
	var walk func(syntax.Node, bool)
	walk = func(root syntax.Node, changed bool) {
		syntax.Walk(root, func(n syntax.Node) bool {
			if n != root {
				switch n.(type) {
				case *syntax.Subshell, *syntax.CmdSubst, *syntax.ProcSubst, *syntax.FuncDecl:
					walk(n, changed)
					return false
				}
			}
			call, ok := n.(*syntax.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			name := commandName(call)
			cwdCommand := name
			if (name == "builtin" || name == "command") && len(call.Args) > 1 {
				cwdCommand, _ = literal(call.Args[1])
			}
			if cwdCommand == "cd" || cwdCommand == "pushd" || cwdCommand == "popd" {
				changed = true
				return true
			}
			if neverRuns[name] {
				return true
			}
			line := call.Pos().Line()
			imports := name == "." || name == "source"
			var operand *syntax.Word
			if imports {
				if len(call.Args) > 1 {
					operand = call.Args[1]
				}
			} else {
				operand = childOperand(call.Args)
			}
			target, anchored := "", false
			fixed := false
			if operand != nil {
				word := text[operand.Pos().Offset():operand.End().Offset()]
				target, anchored = literalChild(file, word)
				_, fixed = literal(operand)
			}
			literalPath := anchored
			anchored = anchored && !changed
			if anchored && c.symlinkDirectory(target) {
				c.unresolved[file] = append(c.unresolved[file], finding{file, line, "use a literal path without a symlinked directory: " + target, excerpt(call)})
				return true
			}
			if reason, marked := markers[line-1]; marked {
				delete(markers, line-1)
				id, detail, ok := strings.Cut(reason, " - ")
				if !ok || !pathSegment.MatchString(id) || detail == "" || strings.EqualFold(strings.TrimSuffix(detail, "."), "unresolvable") || literalPath || fixed {
					c.unresolved[file] = append(c.unresolved[file], finding{file, line, "external marker requires a reason for a script outside the checked checkout; review this site", excerpt(call)})
				} else {
					c.external[file] = append(c.external[file], finding{file, line, reason, text[call.Pos().Offset():call.End().Offset()]})
				}
			} else if anchored {
				if imports {
					c.sources[file] = append(c.sources[file], target)
				} else {
					c.runs[file] = append(c.runs[file], target)
				}
			} else if operand != nil || imports {
				c.unresolved[file] = append(c.unresolved[file], finding{file, line,
					"use the documented script-directory or checkout-root anchor without a preceding cd; use a literal path after it, not ./ from the working directory; only for a runtime script outside this checkout, add # rigdocker: external <site> - <reason> above the call",
					excerpt(call)})
			}
			return true
		})
	}
	walk(t, false)
	for line := range markers {
		c.unresolved[file] = append(c.unresolved[file], finding{file, line, "external marker must immediately precede the command it describes; review this site", ""})
	}
}

func (c *checker) symlinkDirectory(file string) bool {
	if c.root == "" {
		return false
	}
	for dir := path.Dir(file); dir != "."; dir = path.Dir(dir) {
		entry, err := os.Lstat(filepath.Join(c.root, filepath.FromSlash(dir)))
		if err == nil && entry.Mode()&os.ModeSymlink != 0 {
			return true
		}
	}
	return false
}

// shellScriptOperand selects the file a direct sh or bash invocation reads, not the
// arguments to that script or to a shell reading from -c or stdin.
func shellScriptOperand(args []*syntax.Word) *syntax.Word {
	for i := 0; i < len(args); i++ {
		if len(args[i].Parts) == 1 {
			if _, isInput := args[i].Parts[0].(*syntax.ProcSubst); isInput {
				return nil // already judged as shell text
			}
		}
		word, _ := literal(args[i])
		switch {
		case word == "--" || word == "-":
			if i+1 < len(args) {
				return args[i+1]
			}
			return nil
		case strings.HasPrefix(word, "--"):
			if word == "--rcfile" || word == "--init-file" {
				i++
			}
		case len(word) > 1 && (word[0] == '-' || word[0] == '+'):
			flags := word[1:]
			if strings.Contains(flags, "c") || (word[0] == '-' && strings.Contains(flags, "s")) {
				return nil
			}
			if strings.HasSuffix(flags, "o") || strings.HasSuffix(flags, "O") {
				i++
			}
		default:
			return args[i]
		}
	}
	return nil
}

func (c *checker) reaches(file, goal string, seen map[string]bool) bool {
	if file == goal {
		return true
	}
	if _, ok := c.files[file]; !ok || seen[file] {
		return false
	}
	seen[file] = true
	c.childEdges(file)
	return slices.ContainsFunc(c.sources[file], func(target string) bool { return c.reaches(target, goal, seen) })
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
	exempt := lookup || neverRuns[name] || name == "rig_docker" || (within == "" && file == skillRig && name == "docker_call")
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
		why = "docker is an argument of " + cmp.Or(name, excerpt(args[0]))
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
				ran = cmp.Or(name, excerpt(call.Args[0]))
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
	return judgeRigsAt("", files, roots...)
}

func judgeRigsAt(root string, files map[string]string, roots ...string) verdict {
	c := &checker{root: root, files: files, trees: map[string]*syntax.File{}, sources: map[string][]string{},
		runs: map[string][]string{}, unresolved: map[string][]finding{}, external: map[string][]finding{}}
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
			c.verdict.violations = append(c.verdict.violations, finding{file, 0, "a rig sources or runs this file and this test cannot read it", ""})
			closure[file] = true
			continue
		}
		closure[file] = true
		c.verdict.judged = append(c.verdict.judged, file)
		c.childEdges(file)
		pending = append(pending, c.sources[file]...)
		pending = append(pending, c.runs[file]...)
		scopes = append(scopes, c.runs[file]...)
		c.verdict.external = append(c.verdict.external, c.external[file]...)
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
	for _, target := range c.sources[root] {
		c.closureOf(target, judged, files)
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

type externalCall struct{ file, digest string }

func commandDigest(text string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
}

// Bind each approved marker ID to its caller and the full call, including
// assignments and arguments. Do not copy a new digest without reviewing the call.
var reviewedExternal = map[string]externalCall{
	"scratch-control":           {"scripts/e2e/composed-workflows.sh", "0b144ff0c0712640093140916c9c1cf32cf86970fe00c5bc081e274fd88db60d"},
	"source-checkout-installer": {"scripts/e2e/single-node-acceptance.sh", "f7ddb673aad199deb2466af03ef85e035b75e8def143718d59cd889b5ba33284"},
	"release-composed-control":  {"scripts/e2e/workflow-production.sh", "2d2c72b229a5d60fc85a0de59478ca2248ef8d9262a9c72b9d9453018f8aefe4"},
	"hawk-preflight":            {"scripts/e2e/lib/hawk-token.sh", "4c9ed6d9e44c865304f17cb13b2be216d0f0c5fecdd7bd1b290995521caa1e4e"},
	"hawk-bounded-mint":         {"scripts/e2e/lib/hawk-token.sh", "c15b1177b06155b2125d5950b24057fc3cece88bb83d4c06dfd7c27e7b1aaca1"},
	"release-envoy-installer":   {"scripts/e2e/lib/tmux-proof.sh", "f5d21a9ff49d401553b7b5f096d81fa8e469753e6ff89bd7c4c30d88b3267f43"},
	"release-legion-installer":  {"scripts/e2e/lib/tmux-proof.sh", "2c33f3a8a3a05833a869e0382228db0cdfee880074f7f73dc0a094906bf8cf8d"},
	"bazel-go-wrapper":          {"packages/pi-legion/scripts/skill-scenarios/label-texts.sh", "f99622fe6f775e232be3d3022bc2a8398dd55dfc9d0e41f87f125fbe07292ab3"},
	"pane-bubblewrap":           {"packages/pi-legion/scripts/skill-scenarios/launch-pane.sh", "5ff96df71a8a1455721c3fc19f47cfa65c9ec8b858ad80753030b9034fd6d572"},
	"rpc-oh-my-pi":              {"packages/pi-legion/scripts/skill-scenarios/launch-rpc.sh", "be8adcb962c83c1a0f7daae2c21bc24fd3647ce0013f43cf2c400818117819c7"},
	"label-gateway-installer":   {skillRig, "f3fb3a2659570da444728c29fdc7f42288f202e07bd36647b4f8085c294a3a70"},
	"label-key-file-installer":  {skillRig, "9c68ae4c7fc0c91607704a94f175f832a802ffd2a5d1336507cace3309075572"},
	"label-omp-home":            {skillRig, "e299dbee786f71e8c0bb9ba49248e73bd032071c73ac5fe26b0b7ad99de8c81e"},
	"label-envoy-installer":     {skillRig, "a9a78a1564e57168d37462caea1b315e68aab94bea5b1aa5d2bae832deb6d5f6"},
	"label-legion-installer":    {skillRig, "847541abff73c49c25b92d6b7d922fb81dad94a97e54289bf5504c606521a338"},
	"profile-key-read":          {skillRig, "2ca5abaa58f2175726fb75d502f7fd969c1891c9d010166919c326dddcd859f7"},
	"profile-key-refresh":       {skillRig, "2ca5abaa58f2175726fb75d502f7fd969c1891c9d010166919c326dddcd859f7"},
	"scenario-dispatch":         {skillRig, "0d52f823e8821ad7dd11481deb0ae615d4f1545c74f01c5538bcbaba1ea41806"},
	"judge-key-read":            {skillRig, "c8df1833ab2a102a8b74f43cb23a549ebf28cdbec847ed5e90c7d1755f1a5b19"},
	"judge-key-refresh":         {skillRig, "c8df1833ab2a102a8b74f43cb23a549ebf28cdbec847ed5e90c7d1755f1a5b19"},
	"label-text-collector":      {skillRig, "a97ecebbbcc8f86a3ba42a9cdd400248dabf156adfb9e9bab4dec2dabb5c5809"},
	"label-daemon-entry":        {skillRig, "aeb6a64a553963f00d0ca2f5bbe661418962fc1dc0c967fb5838c2e7b6e5e725"},
	"input-plans-reader":        {skillRig, "9574d75f77fcccfcfe0a1a410764b7fccd84ea7f744201406f02209cdc72a439"},
	"dispatch-migrate":          {"packages/dispatch/e2e/migrate-database.sh", "701cbb4014bb36e0c272186a5cdf2a67b7e0d0f240e87515ba631571043fc056"},
	"dispatch-migrate-help":     {"packages/dispatch/e2e/run-server.sh", "68b963bf4ce1775282ab26a065c7aa0bece7d1b52e89e42bcb1cd22715e18772"},
	"dispatch-serve":            {"packages/dispatch/e2e/run-server.sh", "5d1b82dc94d3c1121b437405aaad82dd7a6486f05ce33260c2d8d86935b677df"},
}

func externalChanges(found []finding, expected map[string]externalCall) []string {
	remaining := maps.Clone(expected)
	var changes []string
	if len(found) != len(expected) {
		changes = append(changes, fmt.Sprintf("%d marked sites, want %d; review each added or removed site", len(found), len(expected)))
	}
	for _, site := range found {
		id, _, _ := strings.Cut(site.why, " - ")
		digest := commandDigest(site.text)
		if approved, ok := remaining[id]; !ok {
			changes = append(changes, fmt.Sprintf("%s: review this new or duplicate site (%q; command digest %s)", site, site.text, digest))
		} else if (externalCall{site.file, digest}) != approved {
			changes = append(changes, fmt.Sprintf("%s: review this changed marked site (%q; command digest %s; reviewed caller %s)", site, site.text, digest, approved.file))
		}
		delete(remaining, id)
	}
	for _, id := range slices.Sorted(maps.Keys(remaining)) {
		changes = append(changes, "review the missing marked site "+id)
	}
	return changes
}

func TestEveryRigDockerCallGoesThroughTheChokePoint(t *testing.T) {
	// A call into a selected checkout is marked instead of being silently
	// resolved to our own copy. Keep judging the first-party copies too.
	roots := append(slices.Clone(entryRigs), skillRig, "packages/dispatch/e2e/run-server.sh",
		"scripts/e2e/composed-workflows.sh", "scripts/e2e/plan-ratings.sh")
	v := judgeRigsAt(repoRoot(t), shellFiles(t), roots...)
	t.Logf("judged %d files (%s); rigs %s; %d docker words, %d rig_docker calls",
		len(v.judged), strings.Join(v.judged, ", "), strings.Join(v.rigs, ", "), v.dockerWords, v.chokePointCalls)
	t.Logf("marked %d outside-checkout sites", len(v.external))
	for _, change := range externalChanges(v.external, reviewedExternal) {
		t.Error(change)
	}
	for _, u := range unknown(v, entryRigs) {
		t.Errorf("UNKNOWN: %s", u)
	}
	for _, f := range v.violations {
		t.Errorf("%s: %s", f, f.text)
	}
}
