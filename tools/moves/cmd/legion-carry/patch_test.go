package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

const patchID = "20261211120000-patch"
const patchRegistry = manifest.RegistryDir + "/" + patchID + "/"
const laterPatchID = "20261211130000-later"
const patchFile = "client.go"

var patchSource = "package client\n\nimport \"example.com/patch/old/lib\"\n\nvar _ = lib.Value\n\nconst Choice = \"base-line\"\n" +
	strings.Repeat("// spacer\n", 6) + "// main-slot: base\n" +
	strings.Repeat("// spacer\n", 6) + "// branch-slot: base\n" +
	strings.Repeat("// spacer\n", 6) + "// clean-slot: base\n" +
	strings.Repeat("// spacer\n", 6) + "// side-token: BASEONLY\n"

type patchFixture struct {
	dir, bin, base, first, preimage, diff string
	m                                     manifest.Manifest
}

// buildCarry builds this package's legion-carry into a temporary directory, from the caller's
// module cache alone, and returns its path.
func buildCarry(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "legion-carry")
	build := exec.Command("go", "build", "-buildvcs=false", "-o", bin, ".")
	build.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build legion-carry: %v\n%s", err, out)
	}
	return bin
}

func patchBinary(t *testing.T) string {
	t.Helper()
	bin := buildCarry(t)
	dropPodEnvironment(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	testrepo.Isolate(t)
	return bin
}

// dropPodEnvironment unsets, for the rest of the test, the pod's repository pointers and
// credentials, before any fixture command.
func dropPodEnvironment(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		name, value, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "GIT_") || strings.HasPrefix(name, "JJ_") || strings.HasPrefix(name, "LEGION_") || strings.HasPrefix(name, "GH_") || strings.HasPrefix(name, "GITHUB_") || strings.HasPrefix(name, "OMP_SESSION_") || name == "SSH_AUTH_SOCK" || name == "SSH_ASKPASS" {
			t.Setenv(name, value)
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func patchCLI(t *testing.T, dir, bin string, want int, args ...string) string {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	code := 0
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatal(err)
		}
		code = exit.ExitCode()
	}
	if code != want {
		t.Fatalf("legion-carry %q: exit %d, want %d\n%s", args, code, want, out.String())
	}
	return out.String()
}

func newPatchFixture(t *testing.T, bin, intervening string) patchFixture {
	t.Helper()
	dir := testrepo.Init(t, map[string]string{
		"go.mod":            "module example.com/patch\n\ngo 1.27\n",
		"old/lib/lib.go":    "package lib\n\nconst Value = 1\n",
		patchFile:           patchSource,
		"clean.txt":         "clean base\n",
		"delete.txt":        "delete base\n",
		"unrelated/old.txt": "unrelated\n",
	})
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	if intervening != "" {
		content := "intervening main edit\n"
		if intervening == patchFile {
			content = strings.Replace(patchSource, "main-slot: base", "main-slot: intervening-main", 1)
		}
		testrepo.Commit(t, dir, map[string]string{intervening: content}, nil, "intervening main edit")
	}
	patchesBase := testrepo.Git(t, dir, "rev-parse", "HEAD")
	m := manifest.Manifest{ID: patchID, Kind: manifest.FileRename,
		Sources: []string{"old/lib"}, Destinations: []string{"new/lib"}, Writes: []string{"old", "new", patchFile, "clean.txt", "delete.txt"}}
	testrepo.Git(t, dir, "checkout", "-q", "-b", "move")
	testrepo.Commit(t, dir, map[string]string{patchRegistry + "manifest.json": mapJSON(t, m)}, nil, "kind-only map for diff creation")
	patchCLI(t, dir, bin, 0, "apply", "-C", dir, patchID)
	preimage := testrepo.Git(t, dir, "rev-parse", ":"+patchFile)
	kindSource := testrepo.Read(t, dir, patchFile)
	testrepo.Write(t, dir, map[string]string{
		patchFile:   strings.Replace(strings.Replace(kindSource, "base-line", "patch-line", 1), "clean-slot: base", "clean-slot: patch", 1),
		"clean.txt": "clean patch\n",
	})
	diff := testrepo.Git(t, dir, "diff", "--full-index", "--no-ext-diff", "--", patchFile, "clean.txt") + "\n"
	testrepo.Git(t, dir, "restore", "--source=HEAD", "--staged", "--worktree", ".")
	m.Patches, m.PatchesBase = []string{"diffs/change.diff"}, patchesBase
	testrepo.Commit(t, dir, map[string]string{patchRegistry + "manifest.json": mapJSON(t, m), patchRegistry + m.Patches[0]: diff}, nil, "full patch map")
	patchCLI(t, dir, bin, 0, "apply", "-C", dir, patchID)
	first := testrepo.Commit(t, dir, nil, nil, "kind then patches")
	return patchFixture{dir: dir, bin: bin, base: base, first: first, preimage: preimage, diff: diff, m: m}
}

func (f patchFixture) branch(t *testing.T, conflict bool) {
	t.Helper()
	testrepo.Git(t, f.dir, "checkout", "-q", "-b", "branch", f.base)
	source := patchSource
	if conflict {
		source = strings.Replace(source, "base-line", "branch-line", 1)
	}
	source = strings.Replace(source, "branch-slot: base", "branch-slot: branch", 1)
	testrepo.Commit(t, f.dir, map[string]string{patchFile: source, "branch.txt": "independent branch\n"}, nil, "branch work")
}

func (f patchFixture) fresh(t *testing.T) patchFixture {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "clone")
	testrepo.Git(t, filepath.Dir(dir), "clone", "-q", "--no-local", "--branch", "branch", f.dir, dir)
	if _, err := testrepo.Try(dir, "git", "cat-file", "-e", f.preimage); err == nil {
		t.Fatal("fresh clone already holds the kind-generated preimage; fixture does not prove patches_base generation")
	}
	f.dir = dir
	return f
}

func requirePatchConflict(t *testing.T, dir string, intervening bool) {
	t.Helper()
	requirePatchConflictAt(t, dir, patchFile, "patch-line", intervening)
}

func requirePatchConflictAt(t *testing.T, dir, path, patchChoice string, intervening bool) {
	t.Helper()
	stages := testrepo.Git(t, dir, "ls-files", "-u", "--", path)
	for _, number := range []string{"1", "2", "3"} {
		if !strings.Contains(stages, " "+number+"\t"+path) {
			t.Fatalf("missing native stage %s:\n%s", number, stages)
		}
		blob := testrepo.Git(t, dir, "show", ":"+number+":"+path)
		if strings.Contains(blob, "<<<<<<<") || strings.Contains(blob, ">>>>>>>") {
			t.Fatalf("stage %s holds marker text:\n%s", number, blob)
		}
	}
	if ours := testrepo.Git(t, dir, "show", ":2:"+path); !strings.Contains(ours, "branch-line") {
		t.Fatalf("stage 2 lost the branch:\n%s", ours)
	}
	if theirs := testrepo.Git(t, dir, "show", ":3:"+path); !strings.Contains(theirs, "const Choice = \""+patchChoice+"\"") {
		t.Fatalf("stage 3 lost the patch:\n%s", theirs)
	}
	content := testrepo.Read(t, dir, path)
	first, middle, last := strings.Index(content, "<<<<<<<"), strings.Index(content, "======="), strings.Index(content, ">>>>>>>")
	if first < 0 || middle < first || last < middle || !strings.Contains(content[first:middle], "const Choice = \""+patchChoice+"\"") || !strings.Contains(content[middle:last], "branch-line") {
		t.Fatalf("not a visible branch-versus-patch conflict:\n%s", content)
	}
	for _, text := range []string{"branch-slot: branch", "clean-slot: patch", "example.com/patch/new/lib"} {
		if !strings.Contains(content, text) {
			t.Fatalf("conflict lost clean edit %q:\n%s", text, content)
		}
	}
	if intervening && !strings.Contains(content, "main-slot: intervening-main") {
		t.Fatalf("older branch lost main's intervening edit:\n%s", content)
	}
	if got := testrepo.Read(t, dir, "clean.txt"); got != "clean patch\n" {
		t.Fatalf("clean patch file lost: %q", got)
	}
	if got := testrepo.Read(t, dir, "branch.txt"); got != "independent branch\n" {
		t.Fatalf("independent branch file lost: %q", got)
	}
	if out, err := testrepo.Try(dir, "git", "commit", "-m", "must refuse"); err == nil {
		t.Fatalf("git commit accepted unmerged index:\n%s", out)
	}
}

func TestPatchCleanApply(t *testing.T) {
	bin := patchBinary(t)
	f := newPatchFixture(t, bin, "")
	f.branch(t, false)
	patchCLI(t, f.dir, bin, 0, "-C", f.dir, "move")
	got := testrepo.Read(t, f.dir, patchFile)
	for _, text := range []string{"patch-line", "clean-slot: patch", "branch-slot: branch", "example.com/patch/new/lib"} {
		if !strings.Contains(got, text) {
			t.Fatalf("clean carry lost %q:\n%s", text, got)
		}
	}
	t.Run("immutable registry bytes", func(t *testing.T) {
		f := newPatchFixture(t, bin, "")
		f.branch(t, false)
		testrepo.Commit(t, f.dir, map[string]string{patchRegistry + "diffs/change.diff": "not a diff\n"}, nil, "branch replacement registry")
		patchCLI(t, f.dir, bin, 2, "-C", f.dir, "move")
		if got := testrepo.Read(t, f.dir, patchFile); !strings.Contains(got, "patch-line") {
			t.Fatalf("branch registry bytes replaced the target's patch:\n%s", got)
		}
		if stages := testrepo.Git(t, f.dir, "ls-files", "-u", "--", patchFile); stages != "" {
			t.Fatalf("only the replacement registry file should conflict:\n%s", stages)
		}
	})
	t.Run("ordered patches and zero object IDs", func(t *testing.T) {
		f := newPatchFixture(t, bin, "")
		testrepo.Write(t, f.dir, map[string]string{"clean.txt": "clean second\n", "added.txt": "new file\n"})
		testrepo.Git(t, f.dir, "add", "-N", "added.txt")
		second := testrepo.Git(t, f.dir, "diff", "--full-index", "--", "clean.txt", "added.txt") + "\n"
		m := f.m
		m.Patches = append(m.Patches, "diffs/second.diff")
		testrepo.Commit(t, f.dir, map[string]string{patchRegistry + "manifest.json": mapJSON(t, m), patchRegistry + "diffs/second.diff": second}, nil, "second ordered patch")
		f.branch(t, false)
		patchCLI(t, f.dir, bin, 0, "-C", f.dir, "move")
		if got := testrepo.Read(t, f.dir, "clean.txt"); got != "clean second\n" {
			t.Fatalf("patches applied out of order: %q", got)
		}
		if got := testrepo.Read(t, f.dir, "added.txt"); got != "new file\n" {
			t.Fatalf("new-file zero object ID refused: %q", got)
		}
	})
}

func TestPatchRefusesShortIndex(t *testing.T) {
	bin := patchBinary(t)
	f := newPatchFixture(t, bin, "")
	index := regexp.MustCompile(`(?m)^index ([0-9a-f]{40})\.\.([0-9a-f]{40})(.*)$`)
	headers := index.FindAllString(f.diff, -1)
	masked := strings.Replace(f.diff, headers[0], headers[0]+"\n"+headers[0], 1)
	masked = strings.Replace(masked, headers[1], "", 1)
	for _, tc := range []struct{ name, diff string }{
		{"abbreviated index", index.ReplaceAllStringFunc(f.diff, func(s string) string {
			m := index.FindStringSubmatch(s)
			return "index " + m[1][:7] + ".." + m[2][:7] + m[3]
		})},
		{"missing index", index.ReplaceAllString(f.diff, "")},
		{"duplicate index masks missing section index", masked},
		{"stray index masks missing section index", headers[1] + "\n" + strings.Replace(f.diff, headers[1], "", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testrepo.Commit(t, f.dir, map[string]string{patchRegistry + "diffs/change.diff": tc.diff}, nil, "invalid patch")
			before := testrepo.Git(t, f.dir, "rev-parse", "HEAD^{tree}")
			out := patchCLI(t, f.dir, bin, 1, "apply", "-C", f.dir, patchID)
			if !strings.Contains(out, "bad-move-map") || !strings.Contains(out, "full") || !strings.Contains(out, "index") {
				t.Fatalf("map was not refused while loading:\n%s", out)
			}
			if testrepo.Git(t, f.dir, "status", "--porcelain") != "" || testrepo.Git(t, f.dir, "rev-parse", "HEAD^{tree}") != before {
				t.Fatal("invalid patch wrote the checkout")
			}
		})
	}
	for _, name := range []string{"missing diff", "missing base", "short base", "base without patches", "unclean path", "invalid declared base"} {
		t.Run(name, func(t *testing.T) {
			m, diff := f.m, f.diff
			switch name {
			case "missing diff":
				m.Patches = []string{"absent.diff"}
			case "missing base":
				m.PatchesBase = ""
			case "short base":
				m.PatchesBase = m.PatchesBase[:12]
			case "base without patches":
				m.Patches = nil
			case "unclean path":
				m.Patches = []string{"../outside.diff"}
			case "invalid declared base":
				diff = strings.Replace(diff, "-const Choice = \"base-line\"", "-const Choice = \"not-the-declared-base\"", 1)
			}
			testrepo.Commit(t, f.dir, map[string]string{patchRegistry + "manifest.json": mapJSON(t, m), patchRegistry + "diffs/change.diff": diff}, nil, "invalid patch declaration")
			out := patchCLI(t, f.dir, bin, 1, "apply", "-C", f.dir, patchID)
			if !strings.Contains(out, "bad-move-map") {
				t.Fatalf("invalid declaration was not refused:\n%s", out)
			}
			if testrepo.Git(t, f.dir, "status", "--porcelain") != "" {
				t.Fatal("invalid declaration wrote the checkout")
			}
		})
	}
}

func TestPatchConflictGit(t *testing.T) {
	bin := patchBinary(t)
	f := newPatchFixture(t, bin, "")
	// The final target has a clean edit in the same file after the patch map.
	testrepo.Commit(t, f.dir, map[string]string{patchFile: strings.Replace(testrepo.Read(t, f.dir, patchFile), "main-slot: base", "main-slot: final-target", 1)}, nil, "target independent edit")
	f.branch(t, true)
	f = f.fresh(t)
	patchCLI(t, f.dir, bin, 2, "-C", f.dir, "origin/move")
	requirePatchConflict(t, f.dir, false)
	if got := testrepo.Read(t, f.dir, patchFile); !strings.Contains(got, "main-slot: final-target") {
		t.Fatalf("final target edit lost:\n%s", got)
	}
	for _, tc := range []struct {
		name, renames string
		filler        bool
	}{
		{"later patch in same map renames conflict", "--find-renames", false},
		// Git records the rename in the patch, so apply follows it at any similarity.
		{"later patch in same map renames conflict below default similarity", "--find-renames=1%", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPatchFixture(t, bin, "")
			const destination = "renamed.go"
			testrepo.Git(t, f.dir, "mv", patchFile, destination)
			renamed := strings.Replace(testrepo.Read(t, f.dir, destination), "side-token: BASEONLY", "side-token: second-patch", 1)
			if tc.filler {
				// Rewrite every spacer except those beside a line the branch or the first
				// patch changes, so Git's three-way apply stays clean on the carried head.
				lines := strings.SplitAfter(renamed, "\n")
				for i, line := range lines {
					if line == "// spacer\n" && !slices.ContainsFunc(lines[max(i-1, 0):min(i+2, len(lines))], func(near string) bool {
						return strings.Contains(near, "Choice") || strings.Contains(near, "branch-slot") || strings.Contains(near, "clean-slot")
					}) {
						lines[i] = fmt.Sprintf("// rewritten filler %02d\n", i)
					}
				}
				renamed = strings.Join(lines, "")
			}
			testrepo.Write(t, f.dir, map[string]string{destination: renamed})
			testrepo.Git(t, f.dir, "add", destination)
			if tc.filler && strings.Contains(testrepo.Git(t, f.dir, "diff", "--cached", "--find-renames"), "rename from ") {
				t.Fatal("fixture rename must be below Git's default rename similarity")
			}
			second := testrepo.Git(t, f.dir, "diff", "--cached", "--full-index", tc.renames) + "\n"
			if !strings.Contains(second, "rename from "+patchFile) || !strings.Contains(second, "\nindex ") {
				t.Fatalf("fixture needs a rename with full index IDs:\n%s", second)
			}
			t.Logf("explicit rename: %s", regexp.MustCompile(`(?m)^similarity index [0-9]+%$`).FindString(second))
			m := f.m
			m.Patches = append(m.Patches, "diffs/rename.diff")
			m.Writes = append(m.Writes, destination)
			testrepo.Commit(t, f.dir, map[string]string{patchRegistry + "manifest.json": mapJSON(t, m), patchRegistry + "diffs/rename.diff": second}, nil, "ordered patch renames conflicted input")
			testrepo.Commit(t, f.dir, map[string]string{
				destination:  strings.Replace(testrepo.Read(t, f.dir, destination), "main-slot: base", "main-slot: final-target", 1),
				"target.txt": "independent target\n",
			}, nil, "target independent edit after rename")
			f.branch(t, true)
			f = f.fresh(t)
			patchCLI(t, f.dir, bin, 2, "-C", f.dir, "origin/move")
			requirePatchConflictAt(t, f.dir, destination, "patch-line", false)
			got := testrepo.Read(t, f.dir, destination)
			if !strings.Contains(got, "side-token: second-patch") {
				t.Fatalf("second patch edit lost:\n%s", got)
			}
			// Git may repeat unchanged lines in both sides of a conflict marker region.
			// Each marker-free side must retain every filler hunk of the second patch.
			for _, number := range []string{"2", "3"} {
				stage := testrepo.Git(t, f.dir, "show", ":"+number+":"+destination)
				if strings.Count(stage, "// rewritten filler ") != strings.Count(renamed, "// rewritten filler ") {
					t.Fatalf("stage %s lost second patch filler:\n%s", number, stage)
				}
			}
			if !strings.Contains(got, "main-slot: final-target") {
				t.Fatalf("independent target hunk lost:\n%s", got)
			}
			if target := testrepo.Read(t, f.dir, "target.txt"); target != "independent target\n" {
				t.Fatalf("independent target file lost: %q", target)
			}
			if stages := testrepo.Git(t, f.dir, "ls-files", "-u"); strings.Count(stages, "\n") != 2 || strings.Contains(stages, "\t"+patchFile) {
				t.Fatalf("conflict must exist only at destination:\n%s", stages)
			}
			if tracked := testrepo.Git(t, f.dir, "ls-files", "--", patchFile); tracked != "" {
				t.Fatalf("stale conflict source remains tracked: %s", tracked)
			}
			if _, err := os.Stat(filepath.Join(f.dir, patchFile)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("stale conflict source remains in worktree: %v", err)
			}
		})
	}
	t.Run("later patch in same map reverses conflicting line", func(t *testing.T) {
		f := newPatchFixture(t, bin, patchFile)
		testrepo.Write(t, f.dir, map[string]string{
			patchFile: strings.Replace(testrepo.Read(t, f.dir, patchFile), "const Choice = \"patch-line\"", "const Choice = \"base-line\"", 1),
		})
		second := testrepo.Git(t, f.dir, "diff", "--full-index", "--", patchFile) + "\n"
		m := f.m
		m.Patches = append(m.Patches, "diffs/reverse.diff")
		testrepo.Commit(t, f.dir, map[string]string{patchRegistry + "manifest.json": mapJSON(t, m), patchRegistry + "diffs/reverse.diff": second}, nil, "second patch reverses conflicting line")
		f.branch(t, true)
		f = f.fresh(t)
		patchCLI(t, f.dir, bin, 2, "-C", f.dir, "origin/move")
		requirePatchConflictAt(t, f.dir, patchFile, "base-line", true)
		if ancestor := testrepo.Git(t, f.dir, "show", ":1:"+patchFile); !strings.Contains(ancestor, "const Choice = \"patch-line\"") {
			t.Fatalf("latest patch conflict lost its native pre-patch ancestor:\n%s", ancestor)
		}
	})
	t.Run("target agrees with head probe", func(t *testing.T) {
		f := newPatchFixture(t, bin, "")
		source := strings.Replace(testrepo.Read(t, f.dir, patchFile), "patch-line", "branch-line", 1)
		source = strings.Replace(source, "main-slot: base", "main-slot: final-target", 1)
		testrepo.Commit(t, f.dir, map[string]string{patchFile: source, "target.txt": "independent target\n"}, nil, "target agrees on conflicting line")
		f.branch(t, true)
		f = f.fresh(t)
		patchCLI(t, f.dir, bin, 2, "-C", f.dir, "origin/move")
		requirePatchConflict(t, f.dir, false)
		if got := testrepo.Read(t, f.dir, patchFile); !strings.Contains(got, "main-slot: final-target") {
			t.Fatalf("independent target hunk lost:\n%s", got)
		}
		if got := testrepo.Read(t, f.dir, "target.txt"); got != "independent target\n" {
			t.Fatalf("independent target file lost: %q", got)
		}
	})
	// The target keeps the branch's line at the patched hunk, so only the patch carries its
	// choice there, and the target and the branch also conflict at another hunk of the file.
	for _, tc := range []struct {
		name   string
		reEdit bool
	}{
		{"target agrees with head probe, ordinary conflict elsewhere", false},
		// The target also rewrites a line the patch wrote cleanly.
		{"target re-edits a clean patch line, ordinary conflict elsewhere", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPatchFixture(t, bin, "")
			source := strings.Replace(testrepo.Read(t, f.dir, patchFile), "patch-line", "branch-line", 1)
			source = strings.Replace(source, "main-slot: base", "main-slot: final-target", 1)
			source = strings.Replace(source, "branch-slot: base", "branch-slot: target", 1)
			targetChoices := []string{"const Choice = \"patch-line\"", "branch-slot: target"}
			if tc.reEdit {
				source = strings.Replace(source, "clean-slot: patch", "clean-slot: target", 1)
				targetChoices = append(targetChoices, "clean-slot: target")
			}
			testrepo.Commit(t, f.dir, map[string]string{patchFile: source, "target.txt": "independent target\n"}, nil, "target agrees on conflicting line, edits branch slot")
			f.branch(t, true)
			f = f.fresh(t)
			patchCLI(t, f.dir, bin, 2, "-C", f.dir, "origin/move")
			if conflicted := testrepo.Git(t, f.dir, "diff", "--name-only", "--diff-filter=U"); conflicted != patchFile {
				t.Fatalf("conflicted paths %q, want %s alone", conflicted, patchFile)
			}
			requirePatchConflict(t, f.dir, false)
			testrepo.Contains(t, "stage 2, the branch,", testrepo.Git(t, f.dir, "show", ":2:"+patchFile), "branch-line", "branch-slot: branch")
			testrepo.Contains(t, "stage 3, the target,", testrepo.Git(t, f.dir, "show", ":3:"+patchFile), targetChoices...)
			content := testrepo.Read(t, f.dir, patchFile)
			// Each marker region shows the target's side first and the branch's after "=======".
			if !slices.ContainsFunc(strings.Split(content, "<<<<<<<")[1:], func(region string) bool {
				region, _, _ = strings.Cut(region, ">>>>>>>")
				target, branch, _ := strings.Cut(region, "=======")
				return strings.Contains(target, "branch-slot: target") && strings.Contains(branch, "branch-slot: branch")
			}) {
				t.Fatalf("not a visible target-versus-branch conflict at branch-slot:\n%s", content)
			}
			testrepo.Contains(t, patchFile, content, "main-slot: final-target")
			if got := testrepo.Read(t, f.dir, "target.txt"); got != "independent target\n" {
				t.Fatalf("independent target file lost: %q", got)
			}
		})
	}
	t.Run("head modifies a deleted file", func(t *testing.T) {
		f := newPatchFixture(t, bin, "")
		f.deletionPatch(t)
		f.branch(t, false)
		testrepo.Commit(t, f.dir, map[string]string{"delete.txt": "branch edit of deleted file\n"}, nil, "modify deleted input")
		f = f.fresh(t)
		patchCLI(t, f.dir, bin, 2, "-C", f.dir, "origin/move")
		stages := testrepo.Git(t, f.dir, "ls-files", "-u", "--", "delete.txt")
		if !strings.Contains(stages, " 1\tdelete.txt") || !strings.Contains(stages, " 2\tdelete.txt") || strings.Contains(stages, " 3\tdelete.txt") {
			t.Fatalf("not a native modify/delete conflict:\n%s", stages)
		}
		if got := testrepo.Read(t, f.dir, "delete.txt"); got != "branch edit of deleted file\n" {
			t.Fatalf("modify/delete conflict lost the branch file: %q", got)
		}
		if !strings.Contains(testrepo.Read(t, f.dir, patchFile), "patch-line") || testrepo.Read(t, f.dir, "clean.txt") != "clean patch\n" {
			t.Fatal("deletion conflict lost the other clean patch entries")
		}
		if _, err := testrepo.Try(f.dir, "git", "commit", "-m", "must refuse deletion conflict"); err == nil {
			t.Fatal("git commit accepted a deletion conflict")
		}
	})
	t.Run("base deletion mismatch stays an error", func(t *testing.T) {
		f := newPatchFixture(t, bin, "delete.txt")
		f.deletionPatch(t)
		f.branch(t, false)
		head := testrepo.Git(t, f.dir, "rev-parse", "HEAD")
		out := patchCLI(t, f.dir, bin, 1, "-C", f.dir, "move")
		if !strings.Contains(out, "patch-failed") || !strings.Contains(out, "merge base") {
			t.Fatalf("base-side patch failure became a head conflict:\n%s", out)
		}
		if testrepo.Git(t, f.dir, "rev-parse", "HEAD") != head || testrepo.Git(t, f.dir, "status", "--porcelain") != "" {
			t.Fatal("base-side deletion failure wrote the checkout")
		}
	})
}

func (f patchFixture) deletionPatch(t *testing.T) {
	t.Helper()
	testrepo.Git(t, f.dir, "rm", "-q", "delete.txt")
	diff := testrepo.Git(t, f.dir, "diff", "--cached", "--full-index") + "\n"
	m := f.m
	m.Patches = append(m.Patches, "diffs/delete.diff")
	testrepo.Commit(t, f.dir, map[string]string{patchRegistry + "manifest.json": mapJSON(t, m), patchRegistry + "diffs/delete.diff": diff}, nil, "patch deletes input")
}

func TestPatchConflictJJ(t *testing.T) {
	bin := patchBinary(t)
	testrepo.RequireJJ(t)
	f := newPatchFixture(t, bin, "")
	f.branch(t, true)
	remoteBefore := testrepo.Git(t, f.dir, "show-ref")
	dir := filepath.Join(t.TempDir(), "jj")
	testrepo.JJ(t, filepath.Dir(dir), "git", "clone", f.dir, dir)
	testrepo.JJ(t, dir, "new", "branch@origin")
	out := patchCLI(t, dir, bin, 2, "-C", dir, "move@origin")
	if !strings.Contains(out, "legion-carry: CONFLICT:") {
		t.Fatalf("missing conflict outcome:\n%s", out)
	}
	if got := testrepo.JJ(t, dir, "log", "-r", "@", "--no-graph", "-T", "conflict"); got != "true" {
		t.Fatalf("@ is not a real JJ conflict: %q", got)
	}
	content := testrepo.Read(t, dir, patchFile)
	for _, text := range []string{"<<<<<<<", "branch-line", "patch-line", "clean-slot: patch", "branch-slot: branch"} {
		if !strings.Contains(content, text) {
			t.Fatalf("JJ conflict lost %q:\n%s", text, content)
		}
	}
	if after := testrepo.Git(t, f.dir, "show-ref"); after != remoteBefore {
		t.Fatalf("carry pushed to the fixture remote:\nbefore %s\nafter %s", remoteBefore, after)
	}
}

func TestPatchOlderBranchBase(t *testing.T) {
	bin := patchBinary(t)
	f := newPatchFixture(t, bin, patchFile)
	f.branch(t, true)
	f = f.fresh(t)
	patchCLI(t, f.dir, bin, 2, "-C", f.dir, "origin/move")
	requirePatchConflict(t, f.dir, true)
}

func TestPatchConflictLaterMap(t *testing.T) {
	bin := patchBinary(t)
	for _, name := range []string{"a later rename", "b later removal", "c base-only change", "d head-only change", "e unrelated later map", "f one merge brings both"} {
		t.Run(name, func(t *testing.T) {
			intervening := patchFile
			if name[0] == 'b' {
				// Git applies deletion diffs directly: keep their preimage identical on
				// T(B), while the intervening main commit changes another file.
				intervening = "intervening.txt"
			}
			f := newPatchFixture(t, bin, intervening)
			later := manifest.Manifest{ID: laterPatchID, Kind: manifest.FileRename,
				Sources: []string{"unrelated/old.txt"}, Destinations: []string{"unrelated/new.txt"}, Writes: []string{"unrelated", patchFile, "renamed.go"}}
			registry := manifest.RegistryDir + "/" + laterPatchID + "/"
			files := map[string]string{}
			switch name[0] {
			case 'a', 'f':
				later.Sources, later.Destinations = []string{patchFile}, []string{"renamed.go"}
			case 'b':
				later.Patches, later.PatchesBase = []string{"remove.diff"}, f.first
				testrepo.Git(t, f.dir, "rm", "-q", patchFile)
				files[registry+"remove.diff"] = testrepo.Git(t, f.dir, "diff", "--cached", "--full-index") + "\n"
				testrepo.Git(t, f.dir, "restore", "--source=HEAD", "--staged", "--worktree", patchFile)
			case 'c', 'd':
				from := "BASEONLY"
				if name[0] == 'd' {
					from = "HEADONLY"
				}
				later.NonGoTargets, later.Symbols = []string{patchFile}, map[string]string{from: "settled"}
			}
			files[registry+"manifest.json"] = mapJSON(t, later)
			testrepo.Commit(t, f.dir, files, nil, "later map")
			patchCLI(t, f.dir, bin, 0, "apply", "-C", f.dir, laterPatchID)
			target := testrepo.Commit(t, f.dir, nil, nil, "later transform")
			if name[0] == 'f' {
				// Main's first-parent history sees both maps in this one merge; their
				// individual commits remain ordered along its second parent.
				testrepo.Git(t, f.dir, "checkout", "-q", "main")
				testrepo.Commit(t, f.dir, map[string]string{"main.txt": "main\n"}, nil, "main work")
				testrepo.Git(t, f.dir, "merge", "-q", "--no-ff", "-m", "both maps", "move")
				target = testrepo.Git(t, f.dir, "rev-parse", "HEAD")
			}
			f.branch(t, true)
			if name[0] == 'c' || name[0] == 'd' {
				testrepo.Commit(t, f.dir, map[string]string{patchFile: strings.Replace(testrepo.Read(t, f.dir, patchFile), "BASEONLY", "HEADONLY", 1)}, nil, "head-only token")
			}
			head, status := testrepo.Git(t, f.dir, "rev-parse", "HEAD"), testrepo.Git(t, f.dir, "status", "--porcelain=v1")
			if name[0] == 'e' {
				patchCLI(t, f.dir, bin, 2, "-C", f.dir, target)
				requirePatchConflict(t, f.dir, true)
				if got := testrepo.Read(t, f.dir, "unrelated/new.txt"); got != "unrelated\n" {
					t.Fatal(got)
				}
				return
			}
			out := patchCLI(t, f.dir, bin, 1, "-C", f.dir, "--base", f.base, target)
			refusal := ""
			for line := range strings.Lines(out) {
				if strings.HasPrefix(line, "legion-carry: REFUSED [") {
					refusal = line
				}
			}
			for _, text := range []string{"patch-conflict-later-map", patchFile, patchID, laterPatchID} {
				if !strings.Contains(refusal, text) {
					t.Fatalf("refusal lost %q:\n%s", text, out)
				}
			}
			if testrepo.Git(t, f.dir, "rev-parse", "HEAD") != head || testrepo.Git(t, f.dir, "status", "--porcelain=v1") != status || testrepo.Git(t, f.dir, "ls-files", "-u") != "" {
				t.Fatal("later-map refusal wrote the checkout")
			}
			_, next, hasNext := strings.Cut(out, "Next: ")
			if !hasNext {
				t.Fatalf("missing recovery command:\n%s", out)
			}
			next = strings.TrimSpace(next)
			if name[0] == 'f' {
				if !strings.Contains(next, "by hand") || strings.Contains(next, "&&") {
					t.Fatalf("false recovery parent:\n%s", next)
				}
				// Execute the printed hand-merge command, then resolve the native merge.
				start, end := strings.Index(next, "(`"), strings.Index(next, "`)")
				if start < 0 || end <= start {
					t.Fatalf("missing hand-merge command: %s", next)
				}
				cmd := exec.Command("sh", "-c", next[start+2:end])
				cmd.Dir = f.dir
				mergeOut, mergeErr := cmd.CombinedOutput()
				if mergeErr == nil || testrepo.Git(t, f.dir, "ls-files", "-u") == "" {
					t.Fatalf("hand merge should stage conflicts: %v\n%s", mergeErr, mergeOut)
				}
				for _, p := range strings.Split(testrepo.Git(t, f.dir, "diff", "--name-only", "--diff-filter=U"), "\n") {
					if content, err := testrepo.Try(f.dir, "git", "show", target+":"+p); err == nil {
						testrepo.Write(t, f.dir, map[string]string{p: content + "\n"})
						testrepo.Git(t, f.dir, "add", "--", p)
					} else {
						testrepo.Git(t, f.dir, "rm", "-f", "--", p)
					}
				}
				testrepo.Git(t, f.dir, "commit", "-q", "--no-edit")
				if testrepo.Git(t, f.dir, "status", "--porcelain") != "" {
					t.Fatal("hand recovery left changes")
				}
				return
			}
			parts := strings.Split(next, " && ")
			if len(parts) != 2 || !strings.Contains(parts[0], f.first[:12]) || !strings.Contains(parts[0], "--base '"+f.base+"'") || !strings.Contains(parts[1], target) {
				t.Fatalf("incorrect two-step recovery:\n%s", next)
			}
			// Run the literal printed commands with this test's built binary on PATH.
			t.Setenv("PATH", filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
			first := exec.Command("sh", "-c", parts[0])
			first.Dir = f.dir
			firstOut, firstErr := first.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(firstErr, &exit) || exit.ExitCode() != 2 {
				t.Fatalf("first recovery must exit 2: %v\n%s", firstErr, firstOut)
			}
			requirePatchConflict(t, f.dir, name[0] != 'b')
			if name[0] == 'b' && testrepo.Read(t, f.dir, "intervening.txt") != "intervening main edit\n" {
				t.Fatal("first recovery lost the intervening main edit")
			}
			// Resolving to the target version explicitly accepts deletion in the removal
			// case on the second carry, and avoids inventing a second resolution policy.
			resolved := testrepo.Show(t, f.dir, f.first, patchFile) + "\n"
			testrepo.Write(t, f.dir, map[string]string{patchFile: resolved})
			testrepo.Git(t, f.dir, "add", "--", patchFile)
			testrepo.Git(t, f.dir, "commit", "-q", "--no-edit")
			second := exec.Command("sh", "-c", parts[1])
			second.Dir = f.dir
			if secondOut, secondErr := second.CombinedOutput(); secondErr != nil {
				t.Fatalf("second recovery must exit 0: %v\n%s", secondErr, secondOut)
			}
			if testrepo.Git(t, f.dir, "status", "--porcelain") != "" || testrepo.Git(t, f.dir, "ls-files", "-u") != "" {
				t.Fatal("two-step recovery left conflicts")
			}
			if name[0] == 'a' {
				if _, err := os.Stat(filepath.Join(f.dir, "renamed.go")); err != nil {
					t.Fatal(err)
				}
			} else if name[0] == 'b' {
				if _, err := os.Stat(filepath.Join(f.dir, patchFile)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("later map did not remove file: %v", err)
				}
			}
		})
	}
}
