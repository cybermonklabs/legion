package verdict

import (
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
)

var (
	leanError    = regexp.MustCompile(`(?m)^error: ([^:\n]+):([0-9]+):`)
	leanComplete = regexp.MustCompile(`(?m)^Build completed successfully(?: \([0-9]+ jobs?\))?\.$`)
	axiomError   = regexp.MustCompile(`(?m)^(?:error:|.+:[0-9]+:[0-9]+: error:).*$`)
)

// BuildResult holds the baseline verdict and the theorems named by build errors.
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
	var declarations []struct {
		line int
		name string
	}
	lineNum := 0
	for line := range manifest.Lines(string(source)) {
		lineNum++
		if name := manifest.LeanTheoremName(line); name != "" {
			declarations = append(declarations, struct {
				line int
				name string
			}{lineNum, name})
		}
	}
	names := map[string]bool{}
	for _, issue := range errors {
		line, _ := strconv.Atoi(issue[2])
		name := ""
		for _, decl := range declarations {
			if decl.line > line {
				break
			}
			name = decl.name
		}
		if name == "" {
			return unavailable(fmt.Sprintf("build error before any theorem: %s:%s", proofs, issue[2])), nil
		}
		names[name] = true
	}
	result := unavailable("build failed in " + strings.Join(slices.Sorted(maps.Keys(names)), ", "))
	result.failing = names
	return result, nil
}

// TheoremBuild uses the baseline unless a failed build names this theorem.
func TheoremBuild(out checker.Output, result BuildResult, theorem string) Verdict {
	if out.Code != 0 && result.failing[theorem[strings.LastIndexByte(theorem, '.')+1:]] {
		return Verdict{Status: Fail, Detail: "lake build failed in " + theorem, Trace: out.Text, Counterexample: true}
	}
	return result.Verdict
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
