package verdict

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
)

// Failing names the theorems of the proofs file a failed build's errors fall in.
func (r BuildResult) Failing() []string {
	return slices.Sorted(maps.Keys(r.failing))
}

// BuildResultOf is the BuildResult with v and the failing theorems names, as a LakeLibrary records it.
func BuildResultOf(v Verdict, failing []string) BuildResult {
	result := BuildResult{Verdict: v}
	if len(failing) > 0 {
		result.failing = map[string]bool{}
		for _, name := range failing {
			result.failing[name] = true
		}
	}
	return result
}

// LakeRun is a command's captured output, as a Lake build action records it.
type LakeRun struct {
	Text    string  `json:"text"`
	Stderr  string  `json:"stderr,omitempty"`
	Problem string  `json:"problem,omitempty"`
	Code    int     `json:"code"`
	Seconds float64 `json:"seconds"`
}

func RunOf(out checker.Output) LakeRun {
	run := LakeRun{Text: out.Text, Stderr: out.Stderr, Problem: out.Problem, Code: out.Code}
	if out.Elapsed != nil {
		run.Seconds = out.Elapsed.Seconds()
	}
	return run
}

func (r LakeRun) Output() checker.Output {
	elapsed := time.Duration(r.Seconds * float64(time.Second))
	return checker.Output{Text: r.Text, Stderr: r.Stderr, Problem: r.Problem, Code: r.Code, Elapsed: &elapsed}
}

// LakeInput is one file a Lake build action copied into its tree, by its path from the checkout root.
type LakeInput struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// InputsDigest is the sha256 of the sorted list of inputs and their contents' sha256.
func InputsDigest(inputs []LakeInput) string {
	sorted := slices.Clone(inputs)
	slices.SortFunc(sorted, func(a, b LakeInput) int { return strings.Compare(a.Path, b.Path) })
	sum := sha256.New()
	for _, input := range sorted {
		fmt.Fprintf(sum, "%q %s\n", input.Path, input.SHA256)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// FileSHA256 is the hex sha256 of the file at path.
func FileSHA256(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// LakeLibrary is what `lakebuild build` records of a Lean model's build: the build's verdict and
// the theorems its errors fall in, the axioms script's output, and the inputs it built from.
type LakeLibrary struct {
	Model        string      `json:"model"`
	Package      string      `json:"package"`
	Proofs       string      `json:"proofs"`
	AxiomsScript string      `json:"axioms_script,omitempty"`
	Inputs       []LakeInput `json:"inputs"`
	InputsSHA256 string      `json:"inputs_sha256"`
	Build        Verdict     `json:"build"`
	Failing      []string    `json:"failing,omitempty"`
	BuildRun     LakeRun     `json:"build_run"`
	Axioms       *LakeRun    `json:"axioms,omitempty"`
}

// TheoremBuild is the build verdict of theorem, as TheoremBuild gives it from the build's output.
func (l LakeLibrary) TheoremBuild(theorem string) Verdict {
	return TheoremBuild(l.BuildRun.Output(), BuildResultOf(l.Build, l.Failing), theorem)
}

// TheoremAxioms is the axioms verdict of theorem, as Axioms gives it from the script's output.
func (l LakeLibrary) TheoremAxioms(theorem string) Verdict {
	if l.Axioms == nil {
		return Verdict{Status: NoResult, Detail: "the Lake build action ran no axioms script"}
	}
	return Axioms(l.Axioms.Output(), theorem)
}

func WriteJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

func ReadJSON(path string, value any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, value); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}
