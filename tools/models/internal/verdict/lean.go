package verdict

import (
	"fmt"
	"maps"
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

type leanDiagnosis struct {
	failing map[string]bool
}

var noFailingTheorems leanDiagnosis

// LeanBuild classifies a build and retains its diagnosis for TheoremBuild.
func LeanBuild(out checker.Output, proofs, directory string) (Verdict, error) {
	early, names, err := analyzeLeanBuild(out, proofs, directory)
	if err != nil {
		return Verdict{}, err
	}
	if len(names) == 0 {
		early.leanBuild = &noFailingTheorems
	} else {
		early = Unavailable(out, "build failed in "+strings.Join(sortedNames(names), ", "))
		early.leanBuild = &leanDiagnosis{failing: names}
	}
	return early, nil
}

// TheoremBuild uses the baseline from the same build, unless the error is
// attributable to this theorem. A separately supplied baseline is also accepted
// (for example, a build that finished but did not make the expected executable).
func TheoremBuild(out checker.Output, baseline Verdict, proofs, directory, theorem string) (Verdict, error) {
	if baseline.Status == Pass {
		return baseline, nil
	}
	if baseline.leanBuild == nil {
		classified, err := LeanBuild(out, proofs, directory)
		if err != nil {
			return Verdict{}, err
		}
		if classified.Status == Pass {
			return baseline, nil
		}
		baseline = classified
	}
	if out.Code != 0 && baseline.leanBuild.failing[theorem[strings.LastIndexByte(theorem, '.')+1:]] {
		return Verdict{Status: Fail, Detail: "lake build failed in " + theorem, Trace: out.Text, Counterexample: true}, nil
	}
	return baseline, nil
}

// analyzeLeanBuild returns either an early verdict or the failing theorem names.
func analyzeLeanBuild(out checker.Output, proofs, directory string) (Verdict, map[string]bool, error) {
	if out.Incomplete() {
		return Unavailable(out, "lake build did not complete"), nil, nil
	}
	errors := leanError.FindAllStringSubmatch(out.Text, -1)
	if len(errors) == 0 {
		if out.Code == 0 && leanComplete.MatchString(out.Text) {
			return Verdict{Status: Pass, Detail: "lake build completed successfully"}, nil, nil
		}
		return Unavailable(out, "lake did not report a completed build"), nil, nil
	}
	proofPath := filepath.Join(directory, proofs)
	resolvedProof := resolved(proofPath)
	for _, issue := range errors {
		path := issue[1]
		if !filepath.IsAbs(path) {
			path = filepath.Join(directory, path)
		}
		if path != proofPath && resolved(path) != resolvedProof {
			return Unavailable(out, fmt.Sprintf("build error outside %s: %s:%s", proofs, issue[1], issue[2])), nil, nil
		}
	}
	source, err := manifest.ReadSource(proofPath)
	if err != nil {
		return Verdict{}, nil, err
	}
	var declarations []struct {
		line int
		name string
	}
	lineNum := 0
	for line := range strings.SplitSeq(string(source), "\n") {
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
			return Unavailable(out, fmt.Sprintf("build error before any theorem: %s:%s", proofs, issue[2])), nil, nil
		}
		names[name] = true
	}
	return Verdict{}, names, nil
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
	matched := pattern.FindAllStringSubmatch(out.Text, -1)
	if len(matched) == 0 {
		errors := slices.AppendSeq(axiomError.FindAllString(out.Text, -1), checker.Lines(out.Stderr))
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

func sortedNames(set map[string]bool) []string { return slices.Sorted(maps.Keys(set)) }
