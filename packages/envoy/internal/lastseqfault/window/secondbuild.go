package window

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	buildPlan     = "plan"
	buildManifest = "manifest"
	buildValue    = "build"
	buildDigest   = "source-digest"
)

// CheckWithoutFixBuild is why dir, the build directory a target of build (2) runs, is not the
// build without the fix that p, the plan of the head's files, decides, or nil where it is. The
// directory's plan is p, so a build made from other files than the head's is refused: a directory
// that says the window is closed cannot hide a head whose files open it. Outside the window it
// holds no build; inside it, a build whose build value is BuildWithoutFix, with its source digest.
func CheckWithoutFixBuild(p Plan, dir string) error {
	data, err := os.ReadFile(filepath.Join(dir, buildPlan))
	if err != nil {
		return fmt.Errorf("the build directory %s holds no plan of the two-build window: %w", dir, err)
	}
	if got, want := strings.TrimRight(string(data), "\n"), strings.TrimRight(p.String(), "\n"); got != want {
		return fmt.Errorf("the head's files decide another plan than the build directory's, so its build was made from other files than the head's: the head's\n%s\nand the build directory %s's\n%s", want, dir, got)
	}
	_, err = os.Stat(filepath.Join(dir, buildManifest))
	switch built := err == nil; {
	case !p.Window && built:
		return fmt.Errorf("the head is outside the two-build window (%s), and the build directory %s holds a build", p.Why, dir)
	case !p.Window:
		return nil
	case !built:
		return fmt.Errorf("the head is inside the two-build window (%s), and the build directory %s holds no build", p.Why, dir)
	}
	value, _ := os.ReadFile(filepath.Join(dir, buildValue))
	if v := strings.TrimSpace(string(value)); v != BuildWithoutFix {
		return fmt.Errorf("the build directory %s is no build without the fix: its build value is %q", dir, v)
	}
	_, err = ReadSourceDigest(dir)
	return err
}

// ReadSourceDigest is the digest of the hooked source tree the server of the build directory dir
// was compiled from, as forced-order.sh -build-only records it.
func ReadSourceDigest(dir string) (string, error) {
	data, _ := os.ReadFile(filepath.Join(dir, buildDigest))
	if digest := strings.TrimSpace(string(data)); digest != "" {
		return digest, nil
	}
	return "", fmt.Errorf("the build directory %s records no source digest", dir)
}

// A ControlExpectation is what a planted control's trial expects on the build it ran on, as the
// report records it beside the expectation's words (lastseqfault's Outcome.ControlExpects): Shows is
// ControlHarm, with Harms the kinds its plant produces; ControlNone or ControlNoneEveryBuild where
// it states that its plant shows none; or ControlFree on a build with the fix, where a control may
// show harm or not.
type ControlExpectation struct {
	Shows string   `json:"shows"`
	Harms []string `json:"harms,omitempty"`
}

// The values of ControlExpectation.Shows.
const (
	ControlHarm           = "harm"
	ControlNone           = "none"
	ControlNoneEveryBuild = "none-on-every-build"
	ControlFree           = "harm-or-none"
)

type reportEntry struct {
	Fault          string              `json:"fault"`
	Placement      string              `json:"placement"`
	Variant        string              `json:"variant"`
	Build          string              `json:"build"`
	SourceDigest   string              `json:"source_digest"`
	Harm           bool                `json:"harm"`
	ControlExpects *ControlExpectation `json:"control_expects"`
}

// CheckReport is each way report, the report one target of build (2) wrote, fails it. selection is
// the target's forced-order.sh -tests, a subtest path of one test, and digest the source digest
// build (2)'s directory records (ReadSourceDigest), which each target of a case runs, its planted
// controls' among them. A report with no line is a target that ran no trial, and a selection no
// line answers a trial that never ran; each line is of a trial the selection holds, ran on
// BuildWithoutFix and on a server compiled from that digest's source tree, and a planted control
// records what it expects and shows harm where that is ControlHarm. It refuses a line that is no
// JSON.
func CheckReport(report []byte, selection, digest string) ([]string, error) {
	test, _, _ := strings.Cut(selection, "/")
	var found []string
	lines, selected := 0, false
	for line := range bytes.Lines(report) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var l reportEntry
		if err := json.Unmarshal(line, &l); err != nil {
			return nil, fmt.Errorf("read the report's line %q: %w", line, err)
		}
		lines++
		path := l.Fault + "/"
		if l.Placement != "" {
			path += l.Placement + "/"
		}
		name := test + "/" + path + l.Variant
		if name == selection || strings.HasPrefix(name, selection+"/") {
			selected = true
		} else {
			found = append(found, fmt.Sprintf("the report holds %s, which the target does not select (%s)", name, selection))
		}
		if l.Build != BuildWithoutFix {
			found = append(found, fmt.Sprintf("%s ran on the build %q, and a target of build (2) runs each trial on %s", name, l.Build, BuildWithoutFix))
		}
		if l.SourceDigest != digest {
			found = append(found, fmt.Sprintf("%s ran on a server built from the source tree %s, and its case's planted controls ran on build (2)'s, %s", name, l.SourceDigest, digest))
		}
		if l.Variant == "planted-success" || l.Variant == "planted-no-gate" {
			switch c := l.ControlExpects; {
			case c == nil:
				found = append(found, fmt.Sprintf("the planted control %s records no expectation", name))
			case c.Shows == ControlHarm && !l.Harm:
				found = append(found, fmt.Sprintf("the planted control %s shows no harm on build (2), and expects harm: %s", name, strings.Join(c.Harms, ", ")))
			}
		}
	}
	switch {
	case lines == 0:
		found = append(found, "no trial ran: the report holds no line")
	case !selected:
		found = append(found, fmt.Sprintf("no trial of %s ran: the report holds no line of it", selection))
	}
	return found, nil
}

// HookedDir is the directory, from the root, of the hook sets, the fix member's patches and the
// cut records (CutRecords) that forced-order.sh applies and the window reads.
const HookedDir = "packages/envoy/internal/testnats/testdata/hooked"

// Each decides the window or the build without the fix: the shipped-fix records, the hub rule's
// minimum and general value, the declaration of the second build, and the recipe and wrapper that
// make and run it.
var secondBuildFiles = []string{
	"packages/envoy/internal/lastseqfault/asks/asks.go",
	"packages/envoy/natsversion/hubbuild.go",
	"packages/envoy/natsversion/natsversion.go",
	Declaration,
	"packages/envoy/scripts/forced-order.sh",
	"packages/envoy/scripts/hooked_binaries.bzl",
	"packages/envoy/scripts/hooked-binaries.sh",
	"packages/envoy/scripts/lastseqfault-without-fix.sh",
}

// The planner compiles these packages' Go sources beside asks and natsversion.
var plannerDirs = []string{
	"packages/envoy/internal/lastseqfault/cuts",
	"packages/envoy/internal/lastseqfault/window",
	"packages/envoy/internal/lastseqfault/window/cmd/plan",
}

// SecondBuildInputs are the files, by their paths from the root, that a target of build (2)
// declares: every file that decides the window and the build without the fix, read from h's
// checkout (go.work and the go.mod of each module it uses, every file of HookedDir, the planner's
// Go sources and secondBuildFiles), and every file listing names, the files the target's test
// binaries were built from.
func (h Head) SecondBuildInputs(listing []string) ([]string, error) {
	inputs := map[string]bool{}
	for _, f := range h.Files {
		inputs[f.Path] = true
	}
	for _, path := range append(slices.Clone(secondBuildFiles), listing...) {
		inputs[path] = true
	}
	for _, dir := range plannerDirs {
		entries, err := os.ReadDir(filepath.Join(h.Root, filepath.FromSlash(dir)))
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if name := e.Name(); !e.IsDir() && strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
				inputs[dir+"/"+name] = true
			}
		}
	}
	err := filepath.WalkDir(filepath.Join(h.Root, filepath.FromSlash(HookedDir)), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(h.Root, path)
		inputs[filepath.ToSlash(rel)] = true
		return err
	})
	if err != nil {
		return nil, err
	}
	return slices.Sorted(maps.Keys(inputs)), nil
}

// MissingInputs are the inputs, by their paths from the root, that dir, a runfiles tree's
// directory of this repository, does not hold.
func MissingInputs(dir string, inputs []string) []string {
	var missing []string
	for _, path := range inputs {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(path))); err != nil {
			missing = append(missing, path)
		}
	}
	return missing
}
