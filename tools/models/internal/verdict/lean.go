package verdict

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

var (
	leanError    = regexp.MustCompile(`(?m)^error: ([^:\n]+):([0-9]+):`)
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
	declarations := leanDeclarations(string(source))
	names := map[string]bool{}
	for _, issue := range errors {
		line, _ := strconv.Atoi(issue[2])
		i := slices.IndexFunc(declarations, func(d leanDeclaration) bool { return d.first <= line && line <= d.last })
		if i < 0 || !declarations[i].theorem {
			return unavailable(fmt.Sprintf("build error in %s:%s, which lies in no theorem", proofs, issue[2])), nil
		}
		names[declarations[i].name] = true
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
// A declaration runs from its first line, attributes and doc comment included, to the line before
// the next command, which starts unindented outside a comment as Lean sources lay commands out; a
// source that indents a command only lengthens the declaration before it, so a build error there
// counts for no theorem rather than for the wrong one.
func DeclaresTheorem(source, theorem string) bool {
	return slices.ContainsFunc(leanDeclarations(source), func(d leanDeclaration) bool { return d.theorem && d.name == theorem })
}

type leanDeclaration struct {
	name        string
	theorem     bool
	first, last int
}

var (
	leanAttributes = regexp.MustCompile(`^(?:@\[[^\]]*\]\s*)+`)
	leanModifiers  = regexp.MustCompile(`^(?:(?:private|protected|noncomputable|partial|unsafe|nonrec)\s+)+`)
	leanCommand    = regexp.MustCompile(`^(\S+)(?:\s+(\S+))?`)
)

func leanDeclarations(source string) []leanDeclaration {
	var declarations []leanDeclaration
	var scopes []string
	depth, lead, line := 0, 0, 0
	for text := range manifest.Lines(source) {
		line++
		starts := depth == 0 && text != "" && text[0] != ' ' && text[0] != '\t'
		var code string
		code, depth = leanCode(text, depth)
		code = strings.TrimSpace(code)
		if !starts && code != "" {
			lead = 0
		}
		rest := strings.TrimSpace(leanAttributes.ReplaceAllString(code, ""))
		if !starts || rest == "" {
			if starts && lead == 0 {
				lead = line
			}
			continue
		}
		if n := len(declarations); n > 0 {
			declarations[n-1].last = cmp.Or(lead, line) - 1
		}
		d := leanDeclaration{first: cmp.Or(lead, line), last: math.MaxInt}
		lead = 0
		command := leanCommand.FindStringSubmatch(leanModifiers.ReplaceAllString(rest, ""))
		switch keyword, name := command[1], command[2]; keyword {
		case "namespace":
			scopes = append(scopes, name)
		case "section", "mutual":
			scopes = append(scopes, "")
		case "end":
			if len(scopes) > 0 {
				scopes = scopes[:len(scopes)-1]
			}
		case "theorem", "lemma":
			d.theorem = true
			if root, ok := strings.CutPrefix(name, "_root_."); ok {
				d.name = root
			} else {
				d.name = strings.Join(append(slices.DeleteFunc(slices.Clone(scopes), func(s string) bool { return s == "" }), name), ".")
			}
		}
		declarations = append(declarations, d)
	}
	return declarations
}

func leanCode(text string, depth int) (string, int) {
	var code strings.Builder
	for i := 0; i < len(text); i++ {
		switch {
		case strings.HasPrefix(text[i:], "/-"):
			depth++
			i++
		case depth > 0 && strings.HasPrefix(text[i:], "-/"):
			depth--
			i++
		case depth > 0:
		case strings.HasPrefix(text[i:], "--"):
			return code.String(), depth
		case text[i] == '"':
			code.WriteString(`""`)
			for i++; i < len(text) && text[i] != '"'; i++ {
				if text[i] == '\\' {
					i++
				}
			}
		default:
			code.WriteByte(text[i])
		}
	}
	return code.String(), depth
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
