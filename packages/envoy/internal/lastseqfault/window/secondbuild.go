package window

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

const (
	buildPlan     = "plan"
	buildManifest = "manifest"
	buildValue    = "build"
	buildVersion  = "nats-version"
	buildPatch    = "patch-sha256"
	buildSum      = "module-sum"
	buildReverted = "reverted"
	buildDigest   = "source-digest"
)

// An Identity is what a trial's record says of the build (2) it ran on (lastseqfault's Outcome, by
// these names): the module version it runs (EnvNATSVersion) with, where that names a cut, the
// cut's commit in 7 hex digits; by its kind (WithoutFix), the sha256 of the member's patch it
// reversed (ReverseMember), the module sum of the release it copied (LastRelease and
// RevertedRelease) and the commits it reverted (RevertedRelease), each "" for a kind that has none;
// and the digest of the source tree its server was compiled from.
type Identity struct {
	NATSVersion  string `json:"nats_version"`
	NATSCommit   string `json:"nats_commit"`
	PatchSHA256  string `json:"patch_sha256"`
	ModuleSum    string `json:"module_sum"`
	Reverted     string `json:"reverted"`
	SourceDigest string `json:"source_digest"`
}

func (i Identity) differences(want Identity) []string {
	var found []string
	for _, f := range []struct{ name, got, want string }{
		{"nats-server version", i.NATSVersion, want.NATSVersion},
		{"nats-server commit", i.NATSCommit, want.NATSCommit},
		{"sha256 of the member's patch", i.PatchSHA256, want.PatchSHA256},
		{"module sum", i.ModuleSum, want.ModuleSum},
		{"reverted commits", i.Reverted, want.Reverted},
	} {
		if f.got != f.want {
			found = append(found, fmt.Sprintf("its %s is %q, and build (2)'s is %q", f.name, f.got, f.want))
		}
	}
	return found
}

// CheckWithoutFixBuild is the identity of the build without the fix that p, the plan of h's files,
// decides, as dir, the build directory a target of build (2) runs, records it, or why dir is not
// that build. The directory's plan is p, so a build made from other files than the head's is
// refused: a directory that says the window is closed cannot hide a head whose files open it.
// Outside the window it holds no build, and the identity is empty; inside it, a build whose build
// value is BuildWithoutFix, with its source digest and the identity that p's kind of build (2)
// needs, and no other kind's. The patch hash and the reverted commits are those of h's own files
// under HookedDir, so a build made from another patch is refused.
func (h Head) CheckWithoutFixBuild(p Plan, dir string) (Identity, error) {
	data, err := os.ReadFile(filepath.Join(dir, buildPlan))
	if err != nil {
		return Identity{}, fmt.Errorf("the build directory %s holds no plan of the two-build window: %w", dir, err)
	}
	if got, want := strings.TrimRight(string(data), "\n"), strings.TrimRight(p.String(), "\n"); got != want {
		return Identity{}, fmt.Errorf("the head's files decide another plan than the build directory's, so its build was made from other files than the head's: the head's\n%s\nand the build directory %s's\n%s", want, dir, got)
	}
	_, err = os.Stat(filepath.Join(dir, buildManifest))
	switch built := err == nil; {
	case !p.Window && built:
		return Identity{}, fmt.Errorf("the head is outside the two-build window (%s), and the build directory %s holds a build", p.Why, dir)
	case !p.Window:
		return Identity{}, nil
	case !built:
		return Identity{}, fmt.Errorf("the head is inside the two-build window (%s), and the build directory %s holds no build", p.Why, dir)
	}
	recorded := func(name string) string {
		data, _ := os.ReadFile(filepath.Join(dir, name))
		return strings.TrimSpace(string(data))
	}
	if v := recorded(buildValue); v != BuildWithoutFix {
		return Identity{}, fmt.Errorf("the build directory %s is no build without the fix: its build value is %q", dir, v)
	}
	got := Identity{NATSVersion: recorded(buildVersion), PatchSHA256: recorded(buildPatch), ModuleSum: recorded(buildSum), Reverted: recorded(buildReverted), SourceDigest: recorded(buildDigest)}
	if got.SourceDigest == "" {
		return Identity{}, fmt.Errorf("the build directory %s records no source digest", dir)
	}
	want := Identity{NATSVersion: p.WithoutFixModule.Version}
	if p.WithoutFix == ReverseMember {
		patch, err := h.hookFile(p.Release, "loadlastseq-fix.patch")
		if err != nil {
			return Identity{}, err
		}
		want.PatchSHA256 = fmt.Sprintf("%x", sha256.Sum256(patch))
		got.NATSCommit, want.NATSCommit = p.Cut, p.Cut
	} else {
		if !strings.HasPrefix(got.ModuleSum, "h1:") {
			return Identity{}, fmt.Errorf("the build directory %s records %q as the module sum of %s, which its build (2), %s, needs", dir, got.ModuleSum, p.WithoutFixModule, p.WithoutFix)
		}
		want.ModuleSum = got.ModuleSum
	}
	if p.WithoutFix == RevertedRelease {
		commits, err := h.hookFile(p.FirstFixed, "revert.commits")
		if err != nil {
			return Identity{}, err
		}
		want.Reverted = strings.Join(strings.Fields(string(commits)), ",")
	}
	if wrong := got.differences(want); len(wrong) > 0 {
		return Identity{}, fmt.Errorf("the build directory %s is not the build without the fix that the head's files decide, %s: %s", dir, p.WithoutFix, strings.Join(wrong, "; "))
	}
	return got, nil
}

func (h Head) hookFile(release, name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(h.Root, filepath.FromSlash(HookedDir), "v"+release, name))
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
	Test           string              `json:"test"`
	Build          string              `json:"build"`
	Harm           bool                `json:"harm"`
	ControlExpects *ControlExpectation `json:"control_expects"`
	Identity
}

// CheckReport is each way report, the report one target of build (2) wrote, fails it. trials are
// the trials of their cases' fixed sets that the target selects, each by the full name of its
// subtest, and build the identity of build (2) that its directory records
// (Head.CheckWithoutFixBuild), which each target of a case runs, its planted controls' among them.
// The report holds one line of each of trials and no other: a trial that never ran, one that ran
// twice and a trial of another case each fail. Each line ran on BuildWithoutFix, on a server
// compiled from build's source tree and of build's identity, and a planted control records an
// expectation that build (2) can have, never ControlFree, and shows harm where that is ControlHarm,
// and none otherwise. It refuses a line that is no JSON.
func CheckReport(report []byte, trials []string, build Identity) ([]string, error) {
	var found []string
	ran := map[string]int{}
	for line := range bytes.Lines(report) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var l reportEntry
		if err := json.Unmarshal(line, &l); err != nil {
			return nil, fmt.Errorf("read the report's line %q: %w", line, err)
		}
		ran[l.Test]++
		name := l.Test
		if name == "" {
			name = "a trial whose line names no test"
		}
		if !slices.Contains(trials, l.Test) {
			found = append(found, fmt.Sprintf("the report holds %s, which the target does not select (%s)", name, strings.Join(trials, ", ")))
		}
		if l.Build != BuildWithoutFix {
			found = append(found, fmt.Sprintf("%s ran on the build %q, and a target of build (2) runs each trial on %s", name, l.Build, BuildWithoutFix))
		}
		if l.SourceDigest != build.SourceDigest {
			found = append(found, fmt.Sprintf("%s ran on a server built from the source tree %s, and its case's planted controls ran on build (2)'s, %s", name, l.SourceDigest, build.SourceDigest))
		}
		for _, wrong := range l.differences(build) {
			found = append(found, fmt.Sprintf("%s records another build without the fix: %s", name, wrong))
		}
		if variant := path.Base(l.Test); variant == "planted-success" || variant == "planted-no-gate" {
			switch c := l.ControlExpects; {
			case c == nil:
				found = append(found, fmt.Sprintf("the planted control %s records no expectation", name))
			case c.Shows == ControlNone || c.Shows == ControlNoneEveryBuild:
				if l.Harm {
					found = append(found, fmt.Sprintf("the planted control %s shows harm on build (2), and expects none", name))
				}
			case c.Shows != ControlHarm || len(c.Harms) == 0:
				found = append(found, fmt.Sprintf("the planted control %s records the expectation %q of the kinds %q, which no control has on build (2): it expects harm of a named kind there, or none", name, c.Shows, c.Harms))
			case !l.Harm:
				found = append(found, fmt.Sprintf("the planted control %s shows no harm on build (2), and expects harm: %s", name, strings.Join(c.Harms, ", ")))
			}
		}
	}
	if len(ran) == 0 {
		return []string{"no trial ran: the report holds no line"}, nil
	}
	for _, trial := range trials {
		switch n := ran[trial]; {
		case n == 0:
			found = append(found, fmt.Sprintf("no trial of %s ran: the report holds no line of it", trial))
		case n > 1:
			found = append(found, fmt.Sprintf("the report holds %d lines of %s, which the target runs once", n, trial))
		}
	}
	return found, nil
}

// CheckPassed is each test whose pass output, what the run of a target of build (2) printed, does
// not show. targets are the trials the target runs or its census counts, each a test or a subtest
// path under one, and each stands on the test that declares it, which go test passes only where
// every subtest it ran passed. A census runs no trial and so writes no report, and a trial's line
// is in the report before its verdict, so only that pass shows that either one passed.
func CheckPassed(output []byte, targets []string) []string {
	passed := map[string]bool{}
	for line := range bytes.Lines(output) {
		if verdict, ok := strings.CutPrefix(string(line), "--- PASS: "); ok {
			test, _, _ := strings.Cut(verdict, " ")
			passed[test] = true
		}
	}
	var found []string
	for _, target := range targets {
		test, _, _ := strings.Cut(target, "/")
		if !passed[test] {
			passed[test] = true
			found = append(found, fmt.Sprintf("%s did not pass: the run's output holds no pass of it", test))
		}
	}
	return found
}

// HookedDir is the directory, from the root, of the hook sets, the fix member's patches and the
// cut records (CutRecords) that forced-order.sh applies and the window reads.
const HookedDir = "packages/envoy/internal/testnats/testdata/hooked"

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

var plannerDirs = []string{
	"packages/envoy/internal/lastseqfault/cuts",
	"packages/envoy/internal/lastseqfault/window",
	"packages/envoy/internal/lastseqfault/window/cmd/plan",
}

// SecondBuildInputs are the files, by their paths from the root, that a target of build (2)
// declares: every file that decides the window and the build without the fix, read from h's
// checkout (go.work and the go.mod of each module it uses, every file of HookedDir, the planner's
// Go sources, the shipped-fix records, the hub rule, Declaration and the recipe and wrapper that
// make and run the build), and every file listing names, the files the target's test binaries were
// built from.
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
