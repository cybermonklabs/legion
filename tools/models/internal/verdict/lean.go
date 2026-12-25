package verdict

import (
	"cmp"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

var (
	leanError    = regexp.MustCompile(`(?m)^error: ([^:\n]+):([0-9]+):(?:([0-9]+):)?`)
	leanComplete = regexp.MustCompile(`(?m)^Build completed successfully(?: \([0-9]+ jobs?\))?\.$`)
	axiomError   = regexp.MustCompile(`(?m)^(?:error:|.+:[0-9]+:[0-9]+: error:).*$`)
)

type BuildResult struct {
	Verdict
	failing map[string]bool
}

func LeanBuild(out checker.Output, proofs, directory string) (BuildResult, error) {
	unavailable := func(detail string) BuildResult {
		return BuildResult{Verdict: Unavailable(out, detail)}
	}
	if out.Incomplete() {
		return unavailable("lake build did not complete"), nil
	}
	text := manifest.NormalizeLines(out.Text)
	errors := leanError.FindAllStringSubmatch(text, -1)
	if len(errors) == 0 {
		if out.Code == 0 && leanComplete.MatchString(text) {
			return BuildResult{Verdict: Verdict{Status: Pass, Detail: "lake build completed successfully"}}, nil
		}
		return unavailable("lake did not report a completed build"), nil
	}
	proofPath := filepath.Join(directory, proofs)
	resolvedProof := resolved(proofPath)
	for _, issue := range errors {
		path := issue[1]
		if !filepath.IsAbs(path) {
			path = filepath.Join(directory, path)
		}
		if path != proofPath && resolved(path) != resolvedProof {
			return unavailable(fmt.Sprintf("build error outside %s: %s:%s", proofs, issue[1], issue[2])), nil
		}
	}
	source, err := manifest.ReadSource(proofPath)
	if err != nil {
		return BuildResult{}, err
	}
	scan := scanLean(string(source))
	names := map[string]bool{}
	for _, issue := range errors {
		line, _ := strconv.Atoi(issue[2])
		column, _ := strconv.Atoi(issue[3])
		name, why := scan.theoremAt(leanPos{line, column})
		if name == "" {
			return unavailable(fmt.Sprintf("build error in %s:%s, which %s", proofs, issue[2], why)), nil
		}
		names[name] = true
	}
	result := unavailable("build failed in " + strings.Join(slices.Sorted(maps.Keys(names)), ", "))
	result.failing = names
	return result, nil
}

func TheoremBuild(out checker.Output, result BuildResult, theorem string) Verdict {
	if out.Code != 0 && result.failing[theorem] {
		return Verdict{Status: Fail, Detail: "lake build failed in " + theorem, Trace: out.Text, Counterexample: true}
	}
	return result.Verdict
}

// DeclaresTheorem reports whether the Lean source declares the theorem of the fully qualified name.
// The scan fails closed: a declaration runs from its first modifier, attribute or doc comment to
// the next declaration or command, which may start at any column; a command away from the margin
// ends the declaration before it, because Lean reads it as a command there and this scan cannot
// say which declaration an error after it belongs to; a `where` starts helpers that belong to no
// theorem; a private theorem matches no name; and a scope closed against Lean's rules leaves every
// name unknown. So a build error counts for no theorem rather than for the wrong one.
func DeclaresTheorem(source, theorem string) bool {
	scan := scanLean(source)
	return scan.reliable && slices.ContainsFunc(scan.spans, func(s leanSpan) bool { return s.theorem == theorem })
}

type leanPos struct{ line, column int }

func (p leanPos) before(q leanPos) bool {
	return p.line < q.line || p.line == q.line && p.column < q.column
}

type leanToken struct {
	text string
	pos  leanPos
}

type leanSpan struct {
	start   leanPos
	theorem string
	why     string
}

type leanScan struct {
	spans    []leanSpan
	reliable bool
}

func (s leanScan) theoremAt(p leanPos) (string, string) {
	i := -1
	for j, span := range s.spans {
		if p.before(span.start) {
			break
		}
		i = j
	}
	switch {
	case !s.reliable:
		return "", "lies in a source whose scopes do not close as Lean closes them"
	case i < 0:
		return "", "lies in no theorem"
	case s.spans[i].theorem == "":
		return "", cmp.Or(s.spans[i].why, "lies in no theorem")
	}
	return s.spans[i].theorem, ""
}

var (
	leanDeclarations = words("theorem", "lemma", "def", "abbrev", "instance", "example", "structure", "inductive", "class", "axiom", "opaque",
		"macro", "macro_rules", "syntax", "notation", "infix", "infixl", "infixr", "prefix", "postfix", "elab", "elab_rules", "declare_syntax_cat",
		"initialize", "builtin_initialize", "deriving", "where", "termination_by", "decreasing_by")
	leanScopes    = words("namespace", "section", "end", "mutual")
	leanCommands  = words("import", "open", "export", "variable", "universe", "set_option", "attribute")
	leanModifiers = words("private", "protected", "noncomputable", "partial", "unsafe", "nonrec", "scoped", "local")
)

func words(list ...string) map[string]bool {
	m := map[string]bool{}
	for _, w := range list {
		m[w] = true
	}
	return m
}

func leanCommand(text string) bool {
	return leanCommands[text] || len(text) > 1 && strings.HasPrefix(text, "#")
}

func scanLean(source string) leanScan {
	tokens := leanTokens(source)
	scan := leanScan{reliable: true}
	type scope struct{ kind, name string }
	var scopes []scope
	var prefix *leanPos
	private := false
	qualify := func(name string) string {
		if root, ok := strings.CutPrefix(name, "_root_."); ok {
			return root
		}
		var parts []string
		for _, s := range scopes {
			if s.kind == "namespace" {
				parts = append(parts, s.name)
			}
		}
		return strings.Join(append(parts, name), ".")
	}
	open := func(t leanToken) {
		start := t.pos
		if prefix != nil {
			start = *prefix
		}
		scan.spans = append(scan.spans, leanSpan{start: start})
		prefix, private = nil, false
	}
	for i, t := range tokens {
		next := ""
		if i+1 < len(tokens) && leanIdent(tokens[i+1].text) {
			next = tokens[i+1].text
		}
		switch {
		case t.text == "/--" || t.text == "@[" || leanModifiers[t.text]:
			if prefix == nil {
				prefix = &tokens[i].pos
			}
			private = private || t.text == "private"
		case leanDeclarations[t.text]:
			theorem := (t.text == "theorem" || t.text == "lemma") && !private && next != ""
			open(t)
			if theorem {
				scan.spans[len(scan.spans)-1].theorem = qualify(next)
			}
		case leanScopes[t.text]:
			open(t)
			if next != "" && tokens[i+1].pos.line != t.pos.line {
				next = ""
			}
			var parts []string
			if next != "" {
				parts = strings.Split(next, ".")
			}
			switch t.text {
			case "namespace", "section":
				if len(parts) == 0 {
					if t.text == "namespace" {
						scan.reliable = false
					}
					parts = []string{""}
				}
				for _, part := range parts {
					scopes = append(scopes, scope{t.text, part})
				}
			case "mutual":
				scopes = append(scopes, scope{"mutual", ""})
			case "end":
				if len(parts) == 0 {
					parts = []string{""}
				}
				for j := len(parts) - 1; j >= 0; j-- {
					top := len(scopes) - 1
					if top < 0 || scopes[top].name != parts[j] {
						scan.reliable = false
						break
					}
					scopes = scopes[:top]
				}
			}
		case leanCommand(t.text):
			open(t)
			if t.pos.column > 0 {
				scan.spans[len(scan.spans)-1].why = "lies after the command " + t.text + " away from the margin, so this scan cannot say which declaration owns it"
			}
		case t.pos.column == 0 && leanIdent(t.text):
			// Lean's commands are open: a package, and any macro of it, can add one, so no list of
			// them is complete. A word at the margin is either such a command, which ends the
			// declaration above it, or that declaration's own text carried to the margin. This scan
			// cannot tell the two apart, so it ends the declaration and credits nothing from here
			// to the next one it recognizes, rather than credit an error to a theorem the word may
			// have closed.
			open(t)
			scan.spans[len(scan.spans)-1].why = "lies after " + t.text + " at the margin, which this scan cannot tell apart from a command that ends the declaration above it, so it cannot say which declaration owns it"
		}
	}
	return scan
}

func leanIdent(text string) bool {
	r := []rune(text)
	return len(r) > 0 && (r[0] == '_' || r[0] == '«' || unicode.IsLetter(r[0])) && !leanDeclarations[text] && !leanScopes[text] && !leanModifiers[text]
}

func leanIdentRune(r rune) bool {
	return r == '_' || r == '\'' || r == '!' || r == '?' || r == '.' || unicode.IsLetter(r) || unicode.IsDigit(r) || r >= 0x2080 && r <= 0x209C
}

func leanTokens(source string) []leanToken {
	var tokens []leanToken
	text := []rune(manifest.NormalizeLines(source))
	line, column := 1, 0
	advance := func(n int) {
		for range min(n, len(text)) {
			if text[0] == '\n' {
				line, column = line+1, 0
			} else {
				column++
			}
			text = text[1:]
		}
	}
	has := func(prefix string) bool { return strings.HasPrefix(string(text[:min(len(text), len(prefix))]), prefix) }
	literal := func(quote rune, word string, pos leanPos) {
		advance(1)
		for len(text) > 0 && text[0] != quote {
			if text[0] == '\\' {
				advance(1)
			}
			advance(1)
		}
		advance(1)
		tokens = append(tokens, leanToken{word, pos})
	}
	for len(text) > 0 {
		pos := leanPos{line, column}
		r := text[0]
		switch {
		case unicode.IsSpace(r):
			advance(1)
		case has("--"):
			for len(text) > 0 && text[0] != '\n' {
				advance(1)
			}
		case has("/-"):
			if has("/--") && !has("/--/") {
				tokens = append(tokens, leanToken{"/--", pos})
			}
			for depth := 0; len(text) > 0; {
				if has("/-") {
					depth++
					advance(2)
				} else if has("-/") {
					depth--
					advance(2)
					if depth == 0 {
						break
					}
				} else {
					advance(1)
				}
			}
		case r == '"':
			literal('"', `""`, pos)
		case r == '\'' && len(text) > 2 && (text[2] == '\'' || text[1] == '\\'):
			literal('\'', "''", pos)
		case has("@["):
			advance(2)
			tokens = append(tokens, leanToken{"@[", pos})
		case r == '#' || r == '_' || r == '«' || unicode.IsLetter(r):
			n := 1
			if r == '«' {
				n = slices.Index(text, '»') + 1
			}
			for n > 0 && n < len(text) && (leanIdentRune(text[n]) || text[n] == '«') {
				if text[n] == '«' {
					n += max(slices.Index(text[n:], '»'), 0)
				}
				n++
			}
			n = max(n, 1)
			tokens = append(tokens, leanToken{strings.TrimRight(string(text[:n]), "."), pos})
			advance(n)
		default:
			tokens = append(tokens, leanToken{string(r), pos})
			advance(1)
		}
	}
	return tokens
}

func resolved(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	return filepath.Clean(path)
}

func Axioms(out checker.Output, theorem string) Verdict {
	if out.Incomplete() {
		return Unavailable(out, "axioms script did not complete")
	}
	pattern := regexp.MustCompile(`(?m)^'` + regexp.QuoteMeta(theorem) + `' (?:depends on axioms: \[([^\]\n]*)\]|does not depend on any axioms)\.?$`)
	text := manifest.NormalizeLines(out.Text)
	matched := pattern.FindAllStringSubmatch(text, -1)
	if len(matched) == 0 {
		errors := slices.AppendSeq(axiomError.FindAllString(text, -1), manifest.Lines(out.Stderr))
		if out.Code != 0 || len(errors) > 0 {
			for i, line := range errors {
				errors[i] = strconv.Quote(line)
			}
			detail := strings.Join(errors, "; ")
			if detail == "" {
				detail = "no error lines"
			}
			return Unavailable(out, fmt.Sprintf("axioms script failed (exit %d): %s", out.Code, detail))
		}
	}
	if len(matched) != 1 {
		return Unavailable(out, "expected one axioms line for "+theorem)
	}
	var extra, axioms []string
	for _, name := range strings.Split(matched[0][1], ", ") {
		if name == "" || slices.Contains(axioms, name) {
			continue
		}
		axioms = append(axioms, name)
		if name != "propext" && name != "Classical.choice" && name != "Quot.sound" {
			extra = append(extra, name)
		}
	}
	if len(extra) > 0 {
		slices.Sort(extra)
		return Verdict{Status: Fail, Detail: theorem + " depends on additional axioms: " + strings.Join(extra, ", "), Trace: out.Text + out.Stderr, Counterexample: true}
	}
	slices.Sort(axioms)
	detail := strings.Join(axioms, ", ")
	if detail == "" {
		detail = "none"
	}
	return Verdict{Status: Pass, Detail: theorem + " axioms: " + detail}
}
