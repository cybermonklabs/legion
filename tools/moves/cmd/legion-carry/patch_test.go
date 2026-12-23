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
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/splittest"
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
	dir, base, first, preimage, diff string
	m                                manifest.Manifest
}

func patchBinary(t *testing.T) string {
	t.Helper()
	bin := testrepo.LegionCarry(t, ".")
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

// newPatchFixture makes the patch map's repository. Each of seeds writes files of the merge base
// into its directory before the map, symbolic links and executables among them.
func newPatchFixture(t *testing.T, bin, intervening string, seeds ...func(t *testing.T, dir string)) patchFixture {
	t.Helper()
	dir := testrepo.Init(t, map[string]string{
		"go.mod":            "module example.com/patch\n\ngo 1.27\n",
		"old/lib/lib.go":    "package lib\n\nconst Value = 1\n",
		patchFile:           patchSource,
		"clean.txt":         "clean base\n",
		"delete.txt":        "delete base\n",
		"unrelated/old.txt": "unrelated\n",
	})
	if len(seeds) > 0 {
		for _, seed := range seeds {
			seed(t, dir)
		}
		testrepo.Commit(t, dir, nil, nil, "base seeds")
	}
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
	return patchFixture{dir: dir, base: base, first: first, preimage: preimage, diff: diff, m: m}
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
	for _, tc := range []struct {
		name string
		want string // a detail the refusal must name, beside bad-move-map
	}{
		{name: "missing diff"},
		{name: "missing base"},
		{name: "short base"},
		{name: "base without patches"},
		{name: "unclean path"},
		{name: "invalid declared base"},
		{name: "conflicting declared base", want: "it conflicts at " + strconv.Quote(patchFile)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, diff := f.m, f.diff
			switch tc.name {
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
			case "conflicting declared base":
				// The patch's preimage blob exists, so git apply --3way merges it into this base
				// and stages a conflict on the line both change, with no error.
				testrepo.Git(t, f.dir, "checkout", "-q", "-b", "declared", f.m.PatchesBase)
				m.PatchesBase = testrepo.Commit(t, f.dir, map[string]string{patchFile: strings.Replace(patchSource, "base-line", "declared-line", 1)}, nil, "declared base changes the patched line")
				testrepo.Git(t, f.dir, "checkout", "-q", "move")
			}
			testrepo.Commit(t, f.dir, map[string]string{patchRegistry + "manifest.json": mapJSON(t, m), patchRegistry + "diffs/change.diff": diff}, nil, "invalid patch declaration")
			out := patchCLI(t, f.dir, bin, 1, "apply", "-C", f.dir, patchID)
			if !strings.Contains(out, "bad-move-map") {
				t.Fatalf("invalid declaration was not refused:\n%s", out)
			}
			if tc.want != "" && (!strings.Contains(out, tc.want) || strings.Contains(out, "<nil>")) {
				t.Fatalf("the refusal does not name %q:\n%s", tc.want, out)
			}
			if testrepo.Git(t, f.dir, "status", "--porcelain") != "" {
				t.Fatal("invalid declaration wrote the checkout")
			}
		})
	}
}

func TestPatchConflictGit(t *testing.T) {
	bin := patchBinary(t)
	for _, c := range patchCases() {
		t.Run(c.name, func(t *testing.T) {
			c.check(t, c.carryGit(t, bin))
		})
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
	t.Run("settled real path keeps companion", func(t *testing.T) {
		checkPatchSettleCompanion(t, bin, false)
	})
}

func (f *patchFixture) deletionPatch(t *testing.T) {
	t.Helper()
	if err := os.Remove(filepath.Join(f.dir, "delete.txt")); err != nil {
		t.Fatal(err)
	}
	f.patch(t, "delete.diff", "delete.txt")
}

// patch records the change of paths in the work tree as the map's next diff, as
// tools/moves/README.md, "Patches after a kind transform", says, and commits the map with that
// change, so the target holds the patch. git diff writes the diff to a file, whose bytes a binary
// patch needs whole, its closing empty line among them.
func (f *patchFixture) patch(t *testing.T, name string, paths ...string) {
	t.Helper()
	testrepo.Git(t, f.dir, append([]string{"add", "-A", "--"}, paths...)...)
	file := filepath.Join(t.TempDir(), "patch.diff")
	testrepo.Git(t, f.dir, append([]string{"diff", "--cached", "--full-index", "--binary", "--output=" + file, "--"}, paths...)...)
	diff, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	f.m.Patches = append(slices.Clone(f.m.Patches), "diffs/"+name)
	f.m.Writes = slices.Clone(f.m.Writes)
	for _, p := range paths {
		if !slices.Contains(f.m.Writes, p) {
			f.m.Writes = append(f.m.Writes, p)
		}
	}
	testrepo.Commit(t, f.dir, map[string]string{patchRegistry + "manifest.json": mapJSON(t, f.m), patchRegistry + "diffs/" + name: string(diff)}, nil, "patch "+name)
}

func TestPatchConflictJJ(t *testing.T) {
	testrepo.RequireJJ(t)
	bin := patchBinary(t)
	for _, c := range patchCases() {
		t.Run(c.name, func(t *testing.T) {
			c.check(t, c.carryJJ(t, bin))
		})
	}
	t.Run("settled real path keeps companion", func(t *testing.T) {
		checkPatchSettleCompanion(t, bin, true)
	})
}

// patchOutcome is what a carry of patchCases must leave at the patch's conflicted path.
type patchOutcome int

const (
	// patchRepaired: the agreeing-hunk repair gave stage 3 the target with the patch's change.
	patchRepaired patchOutcome = iota
	// patchKept: the merge's own stages hold every choice.
	patchKept
	// patchUnresolved: the final conflict stays at the real path, and a companion holds the
	// native patch conflict.
	patchUnresolved
	// patchRefused: native application refuses the patch on the carried head.
	patchRefused
)

// patchCase is one carry that TestPatchConflictGit makes in a fresh git clone and
// TestPatchConflictJJ in a jj workspace: the patch map of newPatchFixture, the base files of seed,
// the target commits of target after the map, the branch of patchFixture.branch with the commits
// of branch, and the untracked entries checkout writes before the carry.
type patchCase struct {
	name     string
	seed     func(t *testing.T, dir string)
	target   func(t *testing.T, f *patchFixture)
	conflict bool
	branch   func(t *testing.T, f patchFixture)
	checkout func(t *testing.T, dir string)
	outcome  patchOutcome
	// targetChoices are what stage 3 of a repaired path holds.
	targetChoices []string
	companions    []patchCompanion
	occupants     []patchOccupant
	// facts holds the carry to the case's own facts.
	facts func(t *testing.T, r patchRun)
	// recover follows the README's and the Next line's recovery of the first companion.
	recover bool
}

// patchCompanion is an unresolved path real and its companion name: the native stages there have
// modes (100644 each where modes is nil, "" a missing side); the companion's file holds has and
// none of lacks, and the real path's file holds realHas.
type patchCompanion struct {
	real, name          string
	modes               []string
	has, lacks, realHas []string
}

// patchOccupant is an entry that takes the first companion name: the carry leaves it as entry,
// and tracked or not.
type patchOccupant struct {
	path    string
	entry   patchSide
	tracked bool
}

// patchSide is one version of a path: its mode (120000 a symbolic link) and its content (a link's
// target) with no trailing newline, and its object where it is known. A missing side has no mode.
type patchSide struct{ mode, oid, content string }

// same reports whether a and b are one version: the same mode and content and, where both know
// their object, the same object, which also tells apart contents that differ only in trailing
// newlines.
func same(a, b patchSide) bool {
	return a.mode == b.mode && a.content == b.content && (a.oid == "" || b.oid == "" || a.oid == b.oid)
}

// patchCases are the cases of tools/moves/README.md's patch-conflict text: a repaired path, a
// kept path, each unresolved shape, each entry that takes the first companion name, and the
// recovery.
func patchCases() []patchCase {
	// edit commits on the target client.go with each old, new pair replaced, and a file of its own.
	edit := func(pairs ...string) func(*testing.T, *patchFixture) {
		return func(t *testing.T, f *patchFixture) {
			t.Helper()
			testrepo.Commit(t, f.dir, map[string]string{patchFile: replaced(t, testrepo.Read(t, f.dir, patchFile), pairs...), "target.txt": "independent target\n"}, nil, "target edit")
		}
	}
	finalTarget := []string{"main-slot: base", "main-slot: final-target"}
	// agree keeps the branch's line at the patched hunk and conflicts at the branch's slot.
	agree := edit(append([]string{`"patch-line"`, `"branch-line"`, "branch-slot: base", "branch-slot: target"}, finalTarget...)...)
	distinct := edit(append([]string{`"patch-line"`, `"target-line"`}, finalTarget...)...)
	distinctReal := []string{`const Choice = "target-line"`, `const Choice = "branch-line"`, "main-slot: final-target", "clean-slot: patch", "branch-slot: branch"}
	// companion is client.go's companion: the branch's line against the patch's, with the clean
	// hunks of both and none of the target's own lines.
	companion := func(name string, realHas []string, lacks ...string) patchCompanion {
		return patchCompanion{real: patchFile, name: name, realHas: realHas,
			has:   []string{`const Choice = "patch-line"`, `const Choice = "branch-line"`, "clean-slot: patch", "branch-slot: branch", "example.com/patch/new/lib"},
			lacks: append([]string{"main-slot: final-target"}, lacks...)}
	}
	write := func(files map[string]string) func(*testing.T, string) {
		return func(t *testing.T, dir string) {
			t.Helper()
			testrepo.Write(t, dir, files)
		}
	}
	link := func(path, target string) func(*testing.T, string) {
		return func(t *testing.T, dir string) {
			t.Helper()
			full := filepath.Join(dir, filepath.FromSlash(path))
			if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if err := os.Symlink(target, full); err != nil {
				t.Fatal(err)
			}
		}
	}
	commit := func(change func(*testing.T, string), message string) func(*testing.T, patchFixture) {
		return func(t *testing.T, f patchFixture) {
			t.Helper()
			change(t, f.dir)
			testrepo.Commit(t, f.dir, nil, nil, message)
		}
	}
	deleted := func(name string) patchCompanion {
		return patchCompanion{real: "delete.txt", name: name, modes: []string{"100644", "100644", ""},
			has: []string{"branch edit of deleted file"}, realHas: []string{"branch edit of deleted file"}}
	}
	const firstCompanion = ".legion-carry-patch-0"
	collision := func(name string, seed func(*testing.T, string), branch func(*testing.T, patchFixture), target func(*testing.T, *patchFixture), checkout func(*testing.T, string), occupants ...patchOccupant) patchCase {
		if target == nil {
			target = distinct
		}
		return patchCase{name: "collision " + name, seed: seed, target: target, conflict: true, branch: branch, checkout: checkout,
			outcome: patchUnresolved, companions: []patchCompanion{companion(".legion-carry-patch-1", distinctReal)}, occupants: occupants}
	}
	occupantFile := patchOccupant{path: firstCompanion, entry: patchSide{mode: "100644", content: "seed"}, tracked: true}
	return []patchCase{
		{name: "repaired agreeing hunk, ordinary conflict elsewhere", target: agree, conflict: true, outcome: patchRepaired,
			targetChoices: []string{`const Choice = "patch-line"`, "branch-slot: target"}},
		// The target also rewrites a line the patch wrote cleanly.
		{name: "repaired agreeing hunk, target re-edits a clean patch line",
			target:   edit(append([]string{`"patch-line"`, `"branch-line"`, "branch-slot: base", "branch-slot: target", "clean-slot: patch", "clean-slot: target"}, finalTarget...)...),
			conflict: true, outcome: patchRepaired,
			targetChoices: []string{`const Choice = "patch-line"`, "branch-slot: target", "clean-slot: target"}},
		{name: "kept base case", target: edit(finalTarget...), conflict: true, outcome: patchKept},
		{name: "kept patch line, ordinary conflict elsewhere", target: edit(append([]string{"branch-slot: base", "branch-slot: target"}, finalTarget...)...),
			conflict: true, outcome: patchKept},
		{name: "unresolved distinct target line", target: distinct, conflict: true, outcome: patchUnresolved,
			companions: []patchCompanion{companion(firstCompanion, distinctReal)}},
		// The target reverts the patch, and conflicts with the branch at the branch's slot.
		{name: "unresolved target never took the patch",
			target:   edit(`"patch-line"`, `"base-line"`, "clean-slot: patch", "clean-slot: base", "branch-slot: base", "branch-slot: target"),
			conflict: true, outcome: patchUnresolved,
			companions: []patchCompanion{companion(firstCompanion, []string{`const Choice = "branch-line"`, "clean-slot: patch", "branch-slot: target", "branch-slot: branch"}, "branch-slot: target")}},
		{name: "unresolved adjacent target edit",
			target:   edit(append([]string{"\"patch-line\"\n// spacer\n", "\"patch-line\"\n// target-adjacent\n"}, finalTarget...)...),
			conflict: true, outcome: patchUnresolved,
			companions: []patchCompanion{companion(firstCompanion, []string{`const Choice = "patch-line"`, "target-adjacent", `const Choice = "branch-line"`, "main-slot: final-target", "clean-slot: patch", "branch-slot: branch"}, "target-adjacent")}},
		{name: "unresolved overlapping target edit",
			target:   edit(append([]string{"\"patch-line\"\n// spacer\n", "\"target-overlap\"\n// target-overlap\n"}, finalTarget...)...),
			conflict: true, outcome: patchUnresolved,
			companions: []patchCompanion{companion(firstCompanion, []string{`const Choice = "target-overlap"`, "// target-overlap", `const Choice = "branch-line"`, "main-slot: final-target", "clean-slot: patch", "branch-slot: branch"}, "target-overlap")}},
		// The target agrees with the branch at the patched line, a zone the repair takes, and has
		// a line of its own where the patch and the branch also conflict at the clean slot.
		{name: "unresolved repairable and unresolved zones",
			target:   edit(append([]string{`"patch-line"`, `"branch-line"`, "clean-slot: patch", "clean-slot: target"}, finalTarget...)...),
			conflict: true,
			branch: func(t *testing.T, f patchFixture) {
				t.Helper()
				testrepo.Commit(t, f.dir, map[string]string{patchFile: replaced(t, testrepo.Read(t, f.dir, patchFile), "clean-slot: base", "clean-slot: branch")}, nil, "branch edits the clean slot")
			},
			outcome: patchUnresolved,
			companions: []patchCompanion{func() patchCompanion {
				c := companion(firstCompanion, []string{`const Choice = "branch-line"`, "clean-slot: target", "clean-slot: branch", "main-slot: final-target", "branch-slot: branch"}, "clean-slot: target")
				c.has = append(c.has, "clean-slot: branch")
				return c
			}()}},
		{name: "unresolved executable bit", target: edit(finalTarget...), conflict: true,
			branch: func(t *testing.T, f patchFixture) {
				t.Helper()
				if err := os.Chmod(filepath.Join(f.dir, patchFile), 0o755); err != nil {
					t.Fatal(err)
				}
				testrepo.Commit(t, f.dir, nil, nil, "branch makes the patched file executable")
			},
			outcome: patchUnresolved,
			// git apply --3way stages every side at the mode of the branch's input.
			companions: []patchCompanion{func() patchCompanion {
				c := companion(firstCompanion, []string{`const Choice = "patch-line"`, `const Choice = "branch-line"`, "main-slot: final-target", "clean-slot: patch", "branch-slot: branch"})
				c.modes = []string{"100755", "100755", "100755"}
				return c
			}()}},
		{name: "unresolved symlink", seed: link("link", "link-base"),
			target: func(t *testing.T, f *patchFixture) {
				t.Helper()
				link("link", "link-patch")(t, f.dir)
				f.patch(t, "link.diff", "link")
			},
			branch:     commit(link("link", "link-branch"), "branch retargets the link"),
			outcome:    patchUnresolved,
			companions: []patchCompanion{{real: "link", name: firstCompanion, modes: []string{"120000", "120000", "120000"}}}},
		{name: "unresolved merge attribute", seed: write(map[string]string{".gitattributes": patchFile + " merge=text\n"}),
			target: agree, conflict: true, outcome: patchUnresolved,
			companions: []patchCompanion{companion(firstCompanion, []string{`const Choice = "branch-line"`, "branch-slot: target", "branch-slot: branch", "main-slot: final-target", "clean-slot: patch"}, "branch-slot: target")}},
		{name: "unresolved merge attribute on companion name", seed: write(map[string]string{".gitattributes": "* merge=union\n" + patchFile + " merge=text\n"}),
			target: distinct, conflict: true, outcome: patchUnresolved,
			companions: []patchCompanion{companion(firstCompanion, distinctReal)}},
		{name: "unresolved delete-modify from the deletion fallback",
			target:     func(t *testing.T, f *patchFixture) { t.Helper(); f.deletionPatch(t) },
			branch:     commit(write(map[string]string{"delete.txt": "branch edit of deleted file\n"}), "modify deleted input"),
			outcome:    patchUnresolved,
			companions: []patchCompanion{deleted(firstCompanion)},
			facts: func(t *testing.T, r patchRun) {
				t.Helper()
				testrepo.Contains(t, patchFile, testrepo.Read(t, r.dir, patchFile), "patch-line")
				if got := testrepo.Read(t, r.dir, "clean.txt"); got != "clean patch\n" {
					t.Fatalf("the deletion conflict lost the other clean patch entries: clean.txt reads %q", got)
				}
			}},
		{name: "unresolved binary", seed: write(map[string]string{"blob.bin": "\x00\x01base\x00\n"}),
			target: func(t *testing.T, f *patchFixture) {
				t.Helper()
				testrepo.Write(t, f.dir, map[string]string{"blob.bin": "\x00\x01patch\x00\n"})
				f.patch(t, "binary.diff", "blob.bin")
			},
			branch:     commit(write(map[string]string{"blob.bin": "\x00\x01branch\x00\n"}), "branch edits the binary file"),
			outcome:    patchUnresolved,
			companions: []patchCompanion{{real: "blob.bin", name: firstCompanion}}},
		// Each unresolved path takes its own companion, the next unused name.
		{name: "unresolved two paths take two companions",
			target: func(t *testing.T, f *patchFixture) {
				t.Helper()
				distinct(t, f)
				f.deletionPatch(t)
			},
			conflict:   true,
			branch:     commit(write(map[string]string{"delete.txt": "branch edit of deleted file\n"}), "modify deleted input"),
			outcome:    patchUnresolved,
			companions: []patchCompanion{companion(firstCompanion, distinctReal), deleted(".legion-carry-patch-1")}},
		// git apply --3way refuses a new file whose path the branch also adds.
		{name: "refused add-add",
			target: func(t *testing.T, f *patchFixture) {
				t.Helper()
				testrepo.Write(t, f.dir, map[string]string{"added.txt": "the patch adds\n"})
				f.patch(t, "added.diff", "added.txt")
			},
			branch:  commit(write(map[string]string{"added.txt": "the branch adds\n"}), "branch adds the patch's new file"),
			outcome: patchRefused},
		collision("tracked file in the merge base", write(map[string]string{firstCompanion: "seed\n"}), nil, nil, nil, occupantFile),
		collision("tracked file in the branch", nil, commit(write(map[string]string{firstCompanion: "seed\n"}), "branch seed"), nil, nil, occupantFile),
		collision("tracked file in the target", nil, nil, func(t *testing.T, f *patchFixture) {
			t.Helper()
			distinct(t, f)
			testrepo.Commit(t, f.dir, map[string]string{firstCompanion: "seed\n"}, nil, "target seed")
		}, nil, occupantFile),
		collision("tracked directory", write(map[string]string{firstCompanion + "/child.txt": "seed child\n"}), nil, nil, nil,
			patchOccupant{path: firstCompanion + "/child.txt", entry: patchSide{mode: "100644", content: "seed child"}, tracked: true}),
		collision("tracked symlink", link(firstCompanion, "clean.txt"), nil, nil, nil,
			patchOccupant{path: firstCompanion, entry: patchSide{mode: "120000", content: "clean.txt"}, tracked: true}),
		collision("ignored file", write(map[string]string{".gitignore": "/" + firstCompanion + "\n"}), nil, nil, write(map[string]string{firstCompanion: "ignored seed\n"}),
			patchOccupant{path: firstCompanion, entry: patchSide{mode: "100644", content: "ignored seed"}}),
		collision("ignored directory", write(map[string]string{".gitignore": "/" + firstCompanion + "/\n"}), nil, nil, write(map[string]string{firstCompanion + "/inside.txt": "ignored seed\n"}),
			patchOccupant{path: firstCompanion + "/inside.txt", entry: patchSide{mode: "100644", content: "ignored seed"}}),
		{name: "recovery", target: distinct, conflict: true, outcome: patchUnresolved,
			companions: []patchCompanion{companion(firstCompanion, distinctReal)}, recover: true},
	}
}

// patchRun is one carry of a patchCase: the origin fixture, the checkout the carry wrote, whether
// it is a jj workspace, the branch head and the target it joined, and what the carry printed.
type patchRun struct {
	f              patchFixture
	dir            string
	jj             bool
	head, upstream string
	out            string
}

func (c patchCase) exit() int {
	if c.outcome == patchRefused {
		return 1
	}
	return 2
}

// fixture makes the case's origin repository, with the branch checked out.
func (c patchCase) fixture(t *testing.T, bin string) patchFixture {
	t.Helper()
	var seeds []func(*testing.T, string)
	if c.seed != nil {
		seeds = append(seeds, c.seed)
	}
	f := newPatchFixture(t, bin, "", seeds...)
	if c.target != nil {
		c.target(t, &f)
	}
	f.branch(t, c.conflict)
	if c.branch != nil {
		c.branch(t, f)
	}
	return f
}

// carryGit carries the case's branch onto origin/move in a fresh clone.
func (c patchCase) carryGit(t *testing.T, bin string) patchRun {
	t.Helper()
	origin := c.fixture(t, bin)
	clone := origin.fresh(t)
	if c.checkout != nil {
		c.checkout(t, clone.dir)
	}
	r := patchRun{f: origin, dir: clone.dir, head: testrepo.Git(t, clone.dir, "rev-parse", "HEAD"), upstream: testrepo.Git(t, clone.dir, "rev-parse", "origin/move")}
	r.out = patchCLI(t, clone.dir, bin, c.exit(), "-C", clone.dir, "origin/move")
	return r
}

// carryJJ carries the case's branch onto move@origin in a jj workspace on the branch, and checks
// that the carry pushed nothing and, for a conflict, that @ is a jj conflict.
func (c patchCase) carryJJ(t *testing.T, bin string) patchRun {
	t.Helper()
	origin := c.fixture(t, bin)
	remote := testrepo.Git(t, origin.dir, "show-ref")
	dir := filepath.Join(t.TempDir(), "jj")
	testrepo.JJ(t, filepath.Dir(dir), "git", "clone", origin.dir, dir)
	testrepo.JJ(t, dir, "new", "branch@origin")
	if c.checkout != nil {
		c.checkout(t, dir)
	}
	r := patchRun{f: origin, dir: dir, jj: true,
		head:     testrepo.JJ(t, dir, "log", "--no-graph", "-r", "branch@origin", "-T", "commit_id"),
		upstream: testrepo.JJ(t, dir, "log", "--no-graph", "-r", "move@origin", "-T", "commit_id")}
	r.out = patchCLI(t, dir, bin, c.exit(), "-C", dir, "move@origin")
	if after := testrepo.Git(t, origin.dir, "show-ref"); after != remote {
		t.Fatalf("the carry pushed to the fixture remote:\nbefore %s\nafter %s", remote, after)
	}
	if c.outcome != patchRefused {
		if !strings.Contains(r.out, "legion-carry: CONFLICT:") {
			t.Fatalf("missing conflict outcome:\n%s", r.out)
		}
		if got := testrepo.JJ(t, dir, "log", "-r", "@", "--no-graph", "-T", "conflict"); got != "true" {
			t.Fatalf("@ is not a real jj conflict: %q", got)
		}
	}
	return r
}

// check holds the carry r to the case's outcome, then to its occupants, its own facts and its recovery.
func (c patchCase) check(t *testing.T, r patchRun) {
	t.Helper()
	switch c.outcome {
	case patchRefused:
		testrepo.Contains(t, "the report", r.out, "patch-failed", patchID)
		if r.jj {
			if got := testrepo.JJ(t, r.dir, "log", "-r", "@", "--no-graph", "-T", `empty ++ " " ++ conflict ++ " " ++ parents.map(|c| c.commit_id()).join(" ")`); got != "true false "+r.head {
				t.Fatalf("the refusal wrote the workspace: @ reads %q", got)
			}
		} else if testrepo.Git(t, r.dir, "rev-parse", "HEAD") != r.head || testrepo.Git(t, r.dir, "status", "--porcelain") != "" || testrepo.Git(t, r.dir, "ls-files", "-u") != "" {
			t.Fatal("the refusal wrote the checkout")
		}
		r.requireNoCompanion(t)
	case patchRepaired, patchKept:
		r.requirePatched(t, c)
	case patchUnresolved:
		r.requireCompanions(t, c.companions)
	}
	for _, o := range c.occupants {
		if got := worktreeEntry(t, r.dir, o.path); !same(got, o.entry) {
			t.Fatalf("the carry changed %s from %+v to %+v", o.path, o.entry, got)
		}
		if tracked := slices.Contains(r.tracked(t), o.path); tracked != o.tracked {
			t.Fatalf("%s is tracked: %v, want %v", o.path, tracked, o.tracked)
		}
	}
	if c.facts != nil {
		c.facts(t, r)
	}
	if c.recover {
		if r.jj {
			r.recoverJJ(t, c.companions[0])
		} else {
			r.recoverGit(t, c.companions[0])
		}
	}
}

// requirePatched holds a repaired or a kept client.go: the one conflicted path, your branch's line
// at stage 2, and at stage 3 the target with the patch's change for a repaired path
// (c.targetChoices), the target's own version for a kept one; and no companion.
func (r patchRun) requirePatched(t *testing.T, c patchCase) {
	t.Helper()
	if got := r.conflicted(t); !slices.Equal(got, []string{patchFile}) {
		t.Fatalf("conflicted paths %q, want %s alone", got, patchFile)
	}
	testrepo.Contains(t, "stage 2, your branch,", r.side(t, patchFile, 2).content, `const Choice = "branch-line"`, "branch-slot: branch")
	theirs := r.side(t, patchFile, 3)
	content := testrepo.Read(t, r.dir, patchFile)
	testrepo.Contains(t, patchFile, content, "<<<<<<<", "branch-line", "patch-line", "clean-slot: patch", "branch-slot: branch", "example.com/patch/new/lib", "main-slot: final-target")
	if got := testrepo.Read(t, r.dir, "target.txt"); got != "independent target\n" {
		t.Fatalf("independent target file lost: %q", got)
	}
	if c.outcome == patchKept {
		if want := r.f.targetSide(t, patchFile); !same(theirs, want) {
			t.Fatalf("stage 3 of a kept path is %q, want the target's own version %q", theirs.content, want.content)
		}
		for line := range strings.Lines(r.out) {
			if strings.Contains(line, patchID) && strings.Contains(line, patchFile) {
				t.Fatalf("the report names the kept path as the patch's:\n%s", r.out)
			}
		}
	} else {
		testrepo.Contains(t, "stage 3, the target with the patch's change,", theirs.content, c.targetChoices...)
		r.requireLine(t, patchID, patchFile)
		// Each marker region shows the target's side first and the branch's after "=======".
		if !r.jj && !slices.ContainsFunc(strings.Split(content, "<<<<<<<")[1:], func(region string) bool {
			region, _, _ = strings.Cut(region, ">>>>>>>")
			target, branch, _ := strings.Cut(region, "=======")
			return strings.Contains(target, "branch-slot: target") && strings.Contains(branch, "branch-slot: branch")
		}) {
			t.Fatalf("not a visible target-versus-branch conflict at branch-slot:\n%s", content)
		}
	}
	if !r.jj {
		requirePatchConflict(t, r.dir, false)
	}
	r.requireNoCompanion(t)
}

// requireCompanions holds an unresolved carry: each real path and its companion conflicted, and no
// other path; at each real path the final conflict, whose stage 3 is the target's own version, and
// its clean hunks; at each companion the native patch stages, with their modes and missing sides,
// and the clean hunks of their merge; a line of the report naming the map, the real path and the
// companion; and, under git, a commit that refuses.
func (r patchRun) requireCompanions(t *testing.T, companions []patchCompanion) {
	t.Helper()
	var want []string
	for _, c := range companions {
		want = append(want, c.real, c.name)
	}
	slices.Sort(want)
	if got := r.conflicted(t); !slices.Equal(got, want) {
		t.Fatalf("conflicted paths %q, want %q", got, want)
	}
	for _, c := range companions {
		r.requireLine(t, patchID, c.real, c.name)
		native := r.f.nativeStages(t, c.real, r.f.input(t, c.real), c.modes)
		target := r.f.targetSide(t, c.real)
		if r.jj && native[1].mode == "120000" {
			// jj resolves no conflict of symbolic links: its materialized conflict names each
			// side's object.
			testrepo.Contains(t, c.name, testrepo.Read(t, r.dir, c.name), native[0].oid, native[1].oid, native[2].oid)
			testrepo.Contains(t, c.real, testrepo.Read(t, r.dir, c.real), target.oid)
		} else {
			for n := 1; n <= 3; n++ {
				if r.jj && n == 1 {
					continue // jj resolve has no tool that takes the base
				}
				if got := r.side(t, c.name, n); !same(got, native[n-1]) {
					t.Fatalf("side %d of the companion %s is %s %q, want the native patch stage, %s %q", n, c.name, got.mode, got.content, native[n-1].mode, native[n-1].content)
				}
			}
			// jj merges the executable bit of a conflict's sides apart from their content, so
			// its :theirs gives the target's content at that merged bit.
			if got := r.side(t, c.real, 3); got.content != target.content || (got.mode == "") != (target.mode == "") || (!r.jj && got.mode != target.mode) {
				t.Fatalf("stage 3 of %s is %s %q, want the target's own version, %s %q", c.real, got.mode, got.content, target.mode, target.content)
			}
		}
		if !r.jj {
			if c.real == patchFile {
				requirePatchConflictAt(t, r.dir, c.name, "patch-line", false)
			}
			if isTextSide(native[1]) && isTextSide(native[2]) {
				requireTextConflictMarkers(t, c.name, testrepo.Read(t, r.dir, c.name), native[2].content, native[1].content)
			}
		}
		if len(c.has)+len(c.lacks) > 0 {
			content := testrepo.Read(t, r.dir, c.name)
			testrepo.Contains(t, c.name, content, c.has...)
			for _, text := range c.lacks {
				if strings.Contains(content, text) {
					t.Fatalf("the companion %s holds %q, which is not the native patch conflict's:\n%s", c.name, text, content)
				}
			}
		}
		if len(c.realHas) > 0 {
			testrepo.Contains(t, c.real, testrepo.Read(t, r.dir, c.real), c.realHas...)
		}
	}
	if !r.jj {
		if out, err := testrepo.Try(r.dir, "git", "commit", "-m", "must refuse"); err == nil {
			t.Fatalf("git commit accepted the unresolved index:\n%s", out)
		}
	}
}

// isTextSide reports whether s is an existing regular file with no NUL byte.
func isTextSide(s patchSide) bool {
	return (s.mode == "100644" || s.mode == "100755") && !strings.ContainsRune(s.content, 0)
}

// requireTextConflictMarkers fails unless content holds native diff3/merge conflict markers with
// patchSide on the first (target/patch) side and branchSide on the second (branch) side.
func requireTextConflictMarkers(t *testing.T, path, content, patchSide, branchSide string) {
	t.Helper()
	blocks := strings.Split(content, "<<<<<<<")
	if len(blocks) < 2 {
		t.Fatalf("%s holds no native conflict markers:\n%s", path, content)
	}
	for _, block := range blocks[1:] {
		_, body, ok := strings.Cut(block, "\n")
		if !ok {
			continue
		}
		region, _, ok := strings.Cut(body, ">>>>>>>")
		if !ok {
			continue
		}
		top, branchChunk, ok := strings.Cut(region, "=======\n")
		if !ok {
			continue
		}
		patchChunk, _, _ := strings.Cut(top, "|||||||")
		patchText := strings.TrimSuffix(patchChunk, "\n")
		branchText := strings.TrimSuffix(branchChunk, "\n")
		if patchText == branchText {
			continue
		}
		if (patchText == "" || strings.Contains(patchSide, patchText)) && (branchText == "" || strings.Contains(branchSide, branchText)) {
			return
		}
	}
	t.Fatalf("%s holds no native patch-versus-branch conflict markers:\n%s", path, content)
}

// checkPatchSettleCompanion drives the CLI on a file_split map with settle ["appended"] that also
// patches an entry: the head patch conflicts natively, the final merge conflicts at that entry,
// the agreeing-hunk repair leaves it unresolved, and settle then resolves the real path. The
// carry must still exit 2, keep the companion with all native patch stages, keep the real path
// settled, and classify the real path as settled rather than conflicted in both the report and
// the Next line.
func checkPatchSettleCompanion(t *testing.T, bin string, jj bool) {
	t.Helper()
	const (
		guideID     = "20261201150000-guide"
		guideShared = "docs/guide.md"
		guideDir    = "docs/guide"
		alpha       = guideDir + "/entry-alpha"
		guide       = "# The guide.\nRead each entry.\n\n# Alpha's reason.\nentry alpha\n  value 1\n\nentry beta\n  value 2\n\n# Gamma's reason.\nentry gamma\n  value 3\n"
		companion   = ".legion-carry-patch-0"
	)
	dir := testrepo.Init(t, map[string]string{guideShared: guide, "README.md": "readme\n"})
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	m := splittest.Map(guideID, guideShared, guideDir, "^entry ", "appended")
	registry := manifest.RegistryDir + "/" + guideID + "/"
	testrepo.Git(t, dir, "checkout", "-q", "-b", "move")
	testrepo.Commit(t, dir, map[string]string{
		registry + "manifest.json": mapJSON(t, m),
		registry + "split.go":      splittest.Splitter,
	}, nil, "kind-only split map")
	patchCLI(t, dir, bin, 0, "apply", "-C", dir, guideID)
	preimageOID := testrepo.Git(t, dir, "rev-parse", ":"+alpha)
	alphaPreimage := testrepo.Read(t, dir, alpha)
	alphaPostimage := replaced(t, alphaPreimage, "# Alpha's reason.\n", "# Alpha's reason.\n#Patch\n")
	testrepo.Write(t, dir, map[string]string{alpha: alphaPostimage})
	diff := testrepo.Git(t, dir, "diff", "--full-index", "--no-ext-diff", "--", alpha) + "\n"
	testrepo.Git(t, dir, "restore", "--source=HEAD", "--staged", "--worktree", ".")
	m.Patches, m.PatchesBase = []string{"diffs/comment.diff"}, base
	testrepo.Commit(t, dir, map[string]string{
		registry + "manifest.json": mapJSON(t, m),
		registry + m.Patches[0]:    diff,
	}, nil, "split map with patch")
	patchCLI(t, dir, bin, 0, "apply", "-C", dir, guideID)
	testrepo.Commit(t, dir, nil, nil, "kind then patch")
	targetAlpha := replaced(t, alphaPostimage, "#Patch\n", "#Branch\n#TargetOther\n")
	testrepo.Commit(t, dir, map[string]string{alpha: targetAlpha}, nil, "target replaces patch comment")
	testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
	branchGuide := replaced(t, guide, "# Alpha's reason.\n", "# Alpha's reason.\n#Branch\n#HeadOther\n")
	testrepo.Commit(t, dir, map[string]string{guideShared: branchGuide}, nil, "branch adds comment lines")
	alphaBranch := replaced(t, alphaPreimage, "# Alpha's reason.\n", "# Alpha's reason.\n#Branch\n#HeadOther\n")
	wantSettled := "# Alpha's reason.\n#Branch\n#TargetOther\n#Branch\n#HeadOther\nentry alpha\n  value 1\n\n"

	var workDir, targetRef, remoteBefore string
	if jj {
		remoteBefore = testrepo.Git(t, dir, "show-ref")
		workDir = filepath.Join(t.TempDir(), "jj")
		testrepo.JJ(t, filepath.Dir(workDir), "git", "clone", dir, workDir)
		testrepo.JJ(t, workDir, "new", "branch@origin")
		targetRef = "move@origin"
	} else {
		workDir = filepath.Join(t.TempDir(), "clone")
		testrepo.Git(t, filepath.Dir(workDir), "clone", "-q", "--no-local", "--branch", "branch", dir, workDir)
		if _, err := testrepo.Try(workDir, "git", "cat-file", "-e", preimageOID); err == nil {
			t.Fatal("fresh clone already holds the kind-generated preimage")
		}
		targetRef = "origin/move"
	}

	out := patchCLI(t, workDir, bin, 2, "-C", workDir, targetRef)
	r := patchRun{dir: workDir, jj: jj, out: out}

	if got := r.conflicted(t); !slices.Equal(got, []string{companion}) {
		t.Fatalf("conflicted paths %q, want %q alone\n%s", got, companion, out)
	}
	if got := testrepo.Read(t, workDir, alpha); got != wantSettled {
		t.Fatalf("settled real path %s reads %q, want %q", alpha, got, wantSettled)
	}
	wantBranch := patchSide{mode: "100644", content: strings.TrimRight(alphaBranch, "\n")}
	wantPatch := patchSide{mode: "100644", content: strings.TrimRight(alphaPostimage, "\n")}
	if jj {
		if after := testrepo.Git(t, dir, "show-ref"); after != remoteBefore {
			t.Fatalf("the carry pushed to the fixture remote:\nbefore %s\nafter %s", remoteBefore, after)
		}
		if got := testrepo.JJ(t, workDir, "log", "-r", "@", "--no-graph", "-T", "conflict"); got != "true" {
			t.Fatalf("@ is not a real jj conflict: %q", got)
		}
		if got := r.side(t, companion, 2); !same(got, wantBranch) {
			t.Fatalf("jj :ours of %s is %+v, want %+v", companion, got, wantBranch)
		}
		if got := r.side(t, companion, 3); !same(got, wantPatch) {
			t.Fatalf("jj :theirs of %s is %+v, want %+v", companion, got, wantPatch)
		}
		testrepo.JJ(t, workDir, "bookmark", "create", "carried", "-r", "@")
		if pushOut, err := testrepo.Try(workDir, "jj", "git", "push", "--bookmark", "carried"); err == nil {
			t.Fatalf("jj pushed the conflicted merge:\n%s", pushOut)
		}
	} else {
		if unmerged := testrepo.Git(t, workDir, "ls-files", "-u", "--", alpha); unmerged != "" {
			t.Fatalf("settled real path %s still has unmerged stages:\n%s", alpha, unmerged)
		}
		if stage0 := testrepo.Git(t, workDir, "ls-files", "--stage", "--", alpha); !strings.Contains(stage0, " 0\t"+alpha) {
			t.Fatalf("settled real path %s is not staged at stage 0:\n%s", alpha, stage0)
		}
		wantPreimage := patchSide{mode: "100644", content: strings.TrimRight(alphaPreimage, "\n")}
		for n, want := range map[int]patchSide{1: wantPreimage, 2: wantBranch, 3: wantPatch} {
			if got := r.side(t, companion, n); !same(got, want) {
				t.Fatalf("stage %d of %s is %+v, want %+v", n, companion, got, want)
			}
		}
		requireTextConflictMarkers(t, companion, testrepo.Read(t, workDir, companion), alphaPostimage, alphaBranch)
		if commitOut, err := testrepo.Try(workDir, "git", "commit", "-m", "must refuse"); err == nil {
			t.Fatalf("git commit accepted the unresolved companion:\n%s", commitOut)
		}
	}

	r.requireLine(t, "legion-carry: SETTLED [appended]:", alpha)
	var companionLine, nextLine string
	for line := range strings.Lines(out) {
		if strings.HasPrefix(line, "legion-carry: PATCH COMPANION:") {
			companionLine = line
		}
		if strings.HasPrefix(line, "Next:") {
			nextLine = line
		}
	}
	if companionLine == "" {
		t.Fatalf("missing PATCH COMPANION report line:\n%s", out)
	}
	testrepo.Contains(t, "PATCH COMPANION line", companionLine, guideID, alpha, companion)
	if !strings.Contains(strings.ToLower(companionLine), "settled") || strings.Contains(companionLine, "keeps its final conflict") {
		t.Fatalf("PATCH COMPANION line misclassifies settled real path as conflicted:\n%s", companionLine)
	}
	if nextLine == "" {
		t.Fatalf("missing Next line:\n%s", out)
	}
	testrepo.Contains(t, "Next line", nextLine, alpha, companion)
	if !strings.Contains(strings.ToLower(nextLine), "settled") || strings.Contains(nextLine, "both conflicts") {
		t.Fatalf("Next line misclassifies settled real path as conflicted:\n%s", nextLine)
	}
}

// recoverGit follows the git recovery tools/moves/README.md and the Next line give: the real file
// reconciled from both conflicts and added by name, then the Next line's command that removes the
// companion, and its commit. The merge then holds the chosen choices and clean hunks, every other
// file as the carry left it, and no companion.
func (r patchRun) recoverGit(t *testing.T, c patchCompanion) {
	t.Helper()
	resolved := r.resolved(t, c.real)
	before := r.settled(t)
	testrepo.Write(t, r.dir, map[string]string{c.real: resolved})
	testrepo.Git(t, r.dir, "add", "--", c.real)
	if r.runNext(t, func(command string) bool { return strings.Contains(command, c.name) }) == 0 {
		t.Fatalf("the Next line gives no command that names the companion %s:\n%s", c.name, r.out)
	}
	if r.runNext(t, func(command string) bool { return strings.Contains(command, "commit --no-edit") }) == 0 {
		t.Fatalf("the Next line gives no command that commits the merge:\n%s", r.out)
	}
	if parents := testrepo.Git(t, r.dir, "log", "-1", "--format=%P"); parents != r.head+" "+r.upstream {
		t.Fatalf("the recovered merge's parents are %s, want %s %s", parents, r.head, r.upstream)
	}
	if got := testrepo.Show(t, r.dir, "HEAD", c.real); got != strings.TrimRight(resolved, "\n") {
		t.Fatalf("the recovered %s reads\n%s\nwant\n%s", c.real, got, resolved)
	}
	if status := testrepo.Git(t, r.dir, "status", "--porcelain"); status != "" {
		t.Fatalf("the recovery left changes:\n%s", status)
	}
	r.requireRecovered(t, before, c.real, testrepo.Paths(t, r.dir, "HEAD"))
}

// recoverJJ follows the jj recovery: jj refuses to push the conflicted merge; the real file
// reconciled in @, the Next line's removal of the companion, the merge described, then jj new.
// The merge then holds the chosen choices and clean hunks, every other file as the carry left it,
// no companion and no conflict, and pushes.
func (r patchRun) recoverJJ(t *testing.T, c patchCompanion) {
	t.Helper()
	resolved := r.resolved(t, c.real)
	before := r.settled(t)
	remote := testrepo.Git(t, r.f.dir, "show-ref")
	testrepo.JJ(t, r.dir, "bookmark", "create", "carried", "-r", "@")
	if out, err := testrepo.Try(r.dir, "jj", "git", "push", "--bookmark", "carried"); err == nil {
		t.Fatalf("jj pushed the conflicted merge:\n%s", out)
	}
	if after := testrepo.Git(t, r.f.dir, "show-ref"); after != remote {
		t.Fatalf("a push reached the fixture remote:\nbefore %s\nafter %s", remote, after)
	}
	testrepo.Write(t, r.dir, map[string]string{c.real: resolved})
	r.runNext(t, func(command string) bool { return strings.HasPrefix(command, "rm ") })
	testrepo.JJ(t, r.dir, "describe", "-m", "Merge the target into the branch, the patch's choice resolved")
	testrepo.JJ(t, r.dir, "new")
	if got := testrepo.JJ(t, r.dir, "log", "-r", "@-", "--no-graph", "-T", `conflict ++ " " ++ parents.map(|c| c.commit_id()).join(" ")`); got != "false "+r.head+" "+r.upstream {
		t.Fatalf("the recovered merge reads %q, want no conflict and parents %s %s", got, r.head, r.upstream)
	}
	if got := testrepo.JJ(t, r.dir, "file", "show", "-r", "@-", `root-file:"`+c.real+`"`); got != strings.TrimRight(resolved, "\n") {
		t.Fatalf("the recovered %s reads\n%s\nwant\n%s", c.real, got, resolved)
	}
	r.requireRecovered(t, before, c.real, strings.Split(testrepo.JJ(t, r.dir, "file", "list", "-r", "@-"), "\n"))
	testrepo.JJ(t, r.dir, "git", "push", "--bookmark", "carried")
	if after := testrepo.Git(t, r.f.dir, "show-ref"); !strings.Contains(after, "refs/heads/carried") {
		t.Fatalf("the recovered merge did not push:\n%s", after)
	}
}

// resolved is real reconciled from both conflicts: the target's version with the patch's line, from
// the companion, and the branch's own slot, from the real path's conflict.
func (r patchRun) resolved(t *testing.T, real string) string {
	t.Helper()
	return replaced(t, testrepo.Show(t, r.f.dir, "move", real)+"\n", `"target-line"`, `"patch-line"`, "branch-slot: base", "branch-slot: branch")
}

// requireRecovered holds the recovered merge's paths to the files before recovery and real, and
// each of those files to its version before recovery, with no companion in the work tree.
func (r patchRun) requireRecovered(t *testing.T, before map[string]patchSide, real string, paths []string) {
	t.Helper()
	want := []string{real}
	for p, entry := range before {
		want = append(want, p)
		if got := worktreeEntry(t, r.dir, p); !same(got, entry) {
			t.Fatalf("the recovery changed %s from %+v to %+v", p, entry, got)
		}
	}
	slices.Sort(want)
	slices.Sort(paths)
	if !slices.Equal(paths, want) {
		t.Fatalf("the recovered merge holds %q, want %q", paths, want)
	}
	if found, _ := filepath.Glob(filepath.Join(r.dir, ".legion-carry-patch-*")); len(found) > 0 {
		t.Fatalf("a companion remains after the recovery: %q", found)
	}
}

// runNext runs in the checkout, with sh, each command that the carry's Next line quotes in
// backticks and keep selects, and returns how many it ran.
func (r patchRun) runNext(t *testing.T, keep func(command string) bool) int {
	t.Helper()
	at := strings.LastIndex(r.out, "Next: ")
	if at < 0 {
		t.Fatalf("the report has no Next line:\n%s", r.out)
	}
	ran := 0
	for _, quoted := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(r.out[at:], -1) {
		if !keep(quoted[1]) {
			continue
		}
		cmd := exec.Command("sh", "-c", quoted[1])
		cmd.Dir = r.dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("the Next line's %s: %v\n%s", quoted[1], err, out)
		}
		ran++
	}
	return ran
}

// conflicted lists the paths the carry left conflicted, sorted.
func (r patchRun) conflicted(t *testing.T) []string {
	t.Helper()
	var listed string
	if r.jj {
		listed = testrepo.JJ(t, r.dir, "file", "list", "-r", "@", "-T", `if(conflict, path ++ "\n")`)
	} else {
		listed = testrepo.Git(t, r.dir, "diff", "--name-only", "--diff-filter=U")
	}
	paths := strings.Fields(listed)
	slices.Sort(paths)
	return paths
}

// tracked lists every path the checkout tracks: git's index, or jj's @.
func (r patchRun) tracked(t *testing.T) []string {
	t.Helper()
	if r.jj {
		return strings.Fields(testrepo.JJ(t, r.dir, "file", "list", "-r", "@"))
	}
	return strings.Fields(testrepo.Git(t, r.dir, "ls-files"))
}

// settled is each tracked path the carry did not leave conflicted, as the work tree holds it.
func (r patchRun) settled(t *testing.T) map[string]patchSide {
	t.Helper()
	conflicted := r.conflicted(t)
	entries := map[string]patchSide{}
	for _, p := range r.tracked(t) {
		if !slices.Contains(conflicted, p) {
			entries[p] = worktreeEntry(t, r.dir, p)
		}
	}
	return entries
}

// side reads side n of the conflict at path: 2 your branch's, 3 the target slot's. Under git it is
// index stage n; under jj the version `jj resolve --tool :ours` or `:theirs` takes, read in a
// child of @ that is then abandoned.
func (r patchRun) side(t *testing.T, path string, n int) patchSide {
	t.Helper()
	if !r.jj {
		for line := range strings.Lines(testrepo.Git(t, r.dir, "ls-files", "-u", "--", path)) {
			meta, _, _ := strings.Cut(line, "\t")
			if fields := strings.Fields(meta); len(fields) == 3 && fields[2] == strconv.Itoa(n) {
				return patchSide{mode: fields[0], oid: fields[1], content: testrepo.Git(t, r.dir, "cat-file", "blob", fields[1])}
			}
		}
		return patchSide{}
	}
	tool := ":ours"
	if n == 3 {
		tool = ":theirs"
	}
	testrepo.JJ(t, r.dir, "new", "@")
	testrepo.JJ(t, r.dir, "resolve", "--tool", tool, `root-file:"`+path+`"`)
	side := worktreeEntry(t, r.dir, path)
	testrepo.JJ(t, r.dir, "abandon", "@")
	testrepo.JJ(t, r.dir, "edit", "@-")
	return side
}

// requireLine fails unless one line of the carry's report names each of parts.
func (r patchRun) requireLine(t *testing.T, parts ...string) {
	t.Helper()
	for line := range strings.Lines(r.out) {
		if !slices.ContainsFunc(parts, func(part string) bool { return !strings.Contains(line, part) }) {
			return
		}
	}
	t.Fatalf("no line of the report names each of %q:\n%s", parts, r.out)
}

// requireNoCompanion fails where the report, the work tree or the tracked paths name a companion.
func (r patchRun) requireNoCompanion(t *testing.T) {
	t.Helper()
	if strings.Contains(r.out, ".legion-carry-patch-") {
		t.Fatalf("the report names a companion:\n%s", r.out)
	}
	if found, _ := filepath.Glob(filepath.Join(r.dir, ".legion-carry-patch-*")); len(found) > 0 {
		t.Fatalf("the work tree holds a companion: %q", found)
	}
	for _, p := range r.tracked(t) {
		if strings.HasPrefix(p, ".legion-carry-patch-") {
			t.Fatalf("the checkout tracks a companion, %s", p)
		}
	}
}

// nativeStages are the stages git apply --3way leaves at path for the latest of the map's diffs
// that changes it: 1 the patch preimage, 2 your branch's input (input, an object of the origin)
// and 3 the patch postimage, at modes (100644 each where modes is nil); a side whose mode is "" is
// missing.
func (f patchFixture) nativeStages(t *testing.T, path, input string, modes []string) [3]patchSide {
	t.Helper()
	if modes == nil {
		modes = []string{"100644", "100644", "100644"}
	}
	var pre, post string
	for _, p := range f.m.Patches {
		section := false
		for line := range strings.Lines(testrepo.Show(t, f.dir, "move", patchRegistry+p)) {
			line = strings.TrimSuffix(line, "\n")
			if strings.HasPrefix(line, "diff --git ") {
				section = line == "diff --git a/"+path+" b/"+path
			}
			if ids, ok := strings.CutPrefix(line, "index "); ok && section {
				pre, post, _ = strings.Cut(strings.Fields(ids)[0], "..")
			}
		}
	}
	var stages [3]patchSide
	for i, oid := range []string{pre, input, post} {
		if modes[i] != "" {
			stages[i] = patchSide{mode: modes[i], oid: oid, content: testrepo.Git(t, f.dir, "cat-file", "blob", oid)}
		}
	}
	return stages
}

// input is the object of path that the branch's head holds with the moves applied: client.go with
// the rename's import path, any other path as the branch holds it.
func (f patchFixture) input(t *testing.T, path string) string {
	t.Helper()
	if path != patchFile {
		return testrepo.Git(t, f.dir, "rev-parse", "branch:"+path)
	}
	file := filepath.Join(t.TempDir(), patchFile)
	moved := strings.Replace(testrepo.Show(t, f.dir, "branch", patchFile)+"\n", "example.com/patch/old/lib", "example.com/patch/new/lib", 1)
	if err := os.WriteFile(file, []byte(moved), 0o644); err != nil {
		t.Fatal(err)
	}
	return testrepo.Git(t, f.dir, "hash-object", "-w", "--no-filters", "--", file)
}

// targetSide is path as the target holds it, or no side where it holds none.
func (f patchFixture) targetSide(t *testing.T, path string) patchSide {
	t.Helper()
	meta, _, found := strings.Cut(testrepo.Git(t, f.dir, "ls-tree", "move", "--", path), "\t")
	if !found {
		return patchSide{}
	}
	fields := strings.Fields(meta)
	return patchSide{mode: fields[0], oid: fields[2], content: testrepo.Git(t, f.dir, "cat-file", "blob", fields[2])}
}

// worktreeEntry is path's entry in the work tree of dir: a symbolic link's target or a file's
// content, and its mode; no side where nothing is there.
func worktreeEntry(t *testing.T, dir, path string) patchSide {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(path))
	info, err := os.Lstat(full)
	if errors.Is(err, os.ErrNotExist) {
		return patchSide{}
	}
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(full)
		if err != nil {
			t.Fatal(err)
		}
		return patchSide{mode: "120000", content: target}
	}
	mode := "100644"
	if info.Mode()&0o111 != 0 {
		mode = "100755"
	}
	return patchSide{mode: mode, content: strings.TrimRight(testrepo.Read(t, dir, path), "\n")}
}

// replaced is s with each old of pairs (old, new, old, new...) replaced once by its new, failing
// the test where s holds no old.
func replaced(t *testing.T, s string, pairs ...string) string {
	t.Helper()
	for i := 0; i+1 < len(pairs); i += 2 {
		if !strings.Contains(s, pairs[i]) {
			t.Fatalf("no %q to replace in\n%s", pairs[i], s)
		}
		s = strings.Replace(s, pairs[i], pairs[i+1], 1)
	}
	return s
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
