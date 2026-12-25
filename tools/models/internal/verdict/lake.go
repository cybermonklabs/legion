package verdict

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
)

// LakeInput is one file a Lake build action staged, by its path from the checkout root, and the
// sha256 of the bytes it staged.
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

func SHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func FileSHA256(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return SHA256(data), nil
}

// LakeTheorem is the build and axioms verdict of one theorem the axioms script printed.
type LakeTheorem struct {
	Theorem string  `json:"theorem"`
	Build   Verdict `json:"build"`
	Axioms  Verdict `json:"axioms"`
}

// LakeLibrary is what `lakebuild build` records of a Lean model's build. It holds only what the
// inputs decide, so the action's output is the same wherever it runs.
type LakeLibrary struct {
	Model        string        `json:"model"`
	Package      string        `json:"package"`
	Proofs       string        `json:"proofs"`
	AxiomsScript string        `json:"axioms_script,omitempty"`
	Inputs       []LakeInput   `json:"inputs"`
	InputsSHA256 string        `json:"inputs_sha256"`
	Build        Verdict       `json:"build"`
	Theorems     []LakeTheorem `json:"theorems"`
}

// theorem is the one row of name, and false when the verdict holds none or holds more than one:
// two rows of one theorem say two things, and taking the first would let a passing row cover a
// failing one.
func (l LakeLibrary) theorem(name string) (LakeTheorem, bool) {
	found := LakeTheorem{}
	rows := 0
	for _, t := range l.Theorems {
		if t.Theorem == name {
			found, rows = t, rows+1
		}
	}
	return found, rows == 1
}

func (l LakeLibrary) TheoremBuild(name string) Verdict {
	if t, ok := l.theorem(name); ok {
		return t.Build
	}
	return Verdict{Status: NoResult, Detail: "the Lean build verdict holds no result for " + name + ": its axioms script printed none"}
}

func (l LakeLibrary) TheoremAxioms(name string) Verdict {
	if t, ok := l.theorem(name); ok {
		return t.Axioms
	}
	return Verdict{Status: NoResult, Detail: "the Lean build verdict holds no result for " + name + ": its axioms script printed none"}
}

// LakeFault is the verdict of one Lean planted fault, bound to the fault, its patch and the Lean
// build's inputs so the runner can refuse one that is not the manifest's; it passes when the build
// caught the fault.
type LakeFault struct {
	Model        string  `json:"model"`
	Fault        string  `json:"fault"`
	Patch        string  `json:"patch"`
	PatchSHA256  string  `json:"patch_sha256"`
	Violates     string  `json:"violates"`
	Theorem      string  `json:"theorem"`
	Package      string  `json:"package"`
	InputsSHA256 string  `json:"inputs_sha256"`
	Stage        string  `json:"stage"`
	Verdict      Verdict `json:"verdict"`
}

func (f LakeFault) Caught() bool { return f.Verdict.Status == Pass }

func (f LakeFault) Uncaught() string {
	return fmt.Sprintf("planted fault %s was not caught: %s", f.Fault, f.Verdict.Detail)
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
