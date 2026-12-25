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
	"sync"
	"time"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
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

func withoutPodEnv(env []string) []string {
	return slices.DeleteFunc(env, func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return strings.HasPrefix(name, "LEGION_") || strings.HasPrefix(name, "GH_") || strings.HasPrefix(name, "GITHUB_") || strings.HasPrefix(name, "OMP_SESSION_") || name == "SSH_AUTH_SOCK" || name == "SSH_ASKPASS"
	})
}

func patchCommand(t *testing.T, dir, program string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(program, args...)
	cmd.Dir = dir
	home := t.TempDir()
	cmd.Env = append(testrepo.Env(withoutPodEnv(cmd.Environ())),
		"HOME="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, "config"),
		"XDG_STATE_HOME="+filepath.Join(home, "state"),
	)
	return cmd
}

func patchCLI(t *testing.T, dir, bin string, want int, args ...string) string {
	t.Helper()
	cmd := patchCommand(t, dir, bin, args...)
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

func patchCarry(t testing.TB, want int, args ...string) string {
	t.Helper()
	home := t.TempDir()
	ctx := gitx.WithCommandEnv(testrepo.Context(t.Context()),
		"HOME="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, "config"),
		"XDG_STATE_HOME="+filepath.Join(home, "state"),
	)
	var out bytes.Buffer
	if code := execute(ctx, args, &out, &out); code != want {
		t.Fatalf("legion-carry %q: exit %d, want %d\n%s", args, code, want, out.String())
	}
	return out.String()
}

func patchBaseFiles() map[string]string {
	return map[string]string{
		"go.mod":            "module example.com/patch\n\ngo 1.27\n",
		"old/lib/lib.go":    "package lib\n\nconst Value = 1\n",
		patchFile:           patchSource,
		"clean.txt":         "clean base\n",
		"delete.txt":        "delete base\n",
		"unrelated/old.txt": "unrelated\n",
	}
}

func patchMap() manifest.Manifest {
	return manifest.Manifest{ID: patchID, Kind: manifest.FileRename,
		Sources: []string{"old/lib"}, Destinations: []string{"new/lib"}, Writes: []string{"old", "new", patchFile, "clean.txt", "delete.txt"}}
}

func newPatchFixture(t testing.TB, intervening string) patchFixture {
	t.Helper()
	dir := testrepo.Init(t, patchBaseFiles())
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	if intervening != "" {
		content := "intervening main edit\n"
		if intervening == patchFile {
			content = strings.Replace(patchSource, "main-slot: base", "main-slot: intervening-main", 1)
		}
		testrepo.Commit(t, dir, map[string]string{intervening: content}, nil, "intervening main edit")
	}
	patchesBase := testrepo.Git(t, dir, "rev-parse", "HEAD")
	m := patchMap()
	testrepo.Git(t, dir, "checkout", "-q", "-b", "move")
	testrepo.Commit(t, dir, map[string]string{patchRegistry + "manifest.json": mapJSON(t, m)}, nil, "kind-only map for diff creation")
	patchCarry(t, 0, "apply", "-C", dir, patchID)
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
	patchCarry(t, 0, "apply", "-C", dir, patchID)
	first := testrepo.Commit(t, dir, nil, nil, "kind then patches")
	return patchFixture{dir: dir, base: base, first: first, preimage: preimage, diff: diff, m: m}
}

var preparedPatchFixtures struct {
	sync.Mutex
	byIntervening map[string]*sharedPatchFixture
}

type sharedPatchFixture struct {
	once  sync.Once
	f     patchFixture
	built bool
}

func preparedPatchFixture(t *testing.T, intervening string) patchFixture {
	t.Helper()
	preparedPatchFixtures.Lock()
	if preparedPatchFixtures.byIntervening == nil {
		preparedPatchFixtures.byIntervening = map[string]*sharedPatchFixture{}
	}
	s := preparedPatchFixtures.byIntervening[intervening]
	if s == nil {
		s = &sharedPatchFixture{}
		preparedPatchFixtures.byIntervening[intervening] = s
	}
	preparedPatchFixtures.Unlock()
	s.once.Do(func() {
		s.f = newPatchFixture(packageTB{t}, intervening)
		s.built = true
	})
	if !s.built {
		t.Fatalf("the patch fixture with the intervening edit %q did not build", intervening)
	}
	return s.f
}

func (f patchFixture) seeded(t *testing.T, seed func(t *testing.T, dir string)) patchFixture {
	defer func(s time.Time) { t.Logf("TIMING seeded %dms", time.Since(s).Milliseconds()) }(time.Now())
	t.Helper()
	dir := testrepo.Init(t, patchBaseFiles())
	seed(t, dir)
	base := testrepo.Commit(t, dir, nil, nil, "base seeds")
	testrepo.Git(t, dir, "checkout", "-q", "-b", "move")
	testrepo.Commit(t, dir, map[string]string{patchRegistry + "manifest.json": mapJSON(t, patchMap())}, nil, "kind-only map for diff creation")
	m := f.m
	m.PatchesBase = base
	testrepo.Commit(t, dir, map[string]string{patchRegistry + "manifest.json": mapJSON(t, m), patchRegistry + m.Patches[0]: f.diff}, nil, "full patch map")
	patchCarry(t, 0, "apply", "-C", dir, patchID)
	first := testrepo.Commit(t, dir, nil, nil, "kind then patches")
	return patchFixture{dir: dir, base: base, first: first, preimage: f.preimage, diff: f.diff, m: m}
}

func (f patchFixture) cloneMove(t *testing.T) patchFixture {
	t.Helper()
	dir := t.TempDir()
	testrepo.Git(t, dir, "clone", "-q", "--local", "--branch", "move", f.dir, ".")
	testrepo.Git(t, dir, "branch", "main", "origin/main")
	testrepo.Git(t, dir, "remote", "remove", "origin")
	f.dir = dir
	return f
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
	t.Parallel()
	f := preparedPatchFixture(t, "").cloneMove(t)
	f.branch(t, false)
	patchCarry(t, 0, "-C", f.dir, "move")
	got := testrepo.Read(t, f.dir, patchFile)
	for _, text := range []string{"patch-line", "clean-slot: patch", "branch-slot: branch", "example.com/patch/new/lib"} {
		if !strings.Contains(got, text) {
			t.Fatalf("clean carry lost %q:\n%s", text, got)
		}
	}
	t.Run("immutable registry bytes", func(t *testing.T) {
		t.Parallel()
		f := preparedPatchFixture(t, "").cloneMove(t)
		f.branch(t, false)
		testrepo.Commit(t, f.dir, map[string]string{patchRegistry + "diffs/change.diff": "not a diff\n"}, nil, "branch replacement registry")
		patchCarry(t, 2, "-C", f.dir, "move")
		if got := testrepo.Read(t, f.dir, patchFile); !strings.Contains(got, "patch-line") {
			t.Fatalf("branch registry bytes replaced the target's patch:\n%s", got)
		}
		if stages := testrepo.Git(t, f.dir, "ls-files", "-u", "--", patchFile); stages != "" {
			t.Fatalf("only the replacement registry file should conflict:\n%s", stages)
		}
	})
	t.Run("ordered patches and zero object IDs", func(t *testing.T) {
		t.Parallel()
		f := preparedPatchFixture(t, "").cloneMove(t)
		testrepo.Write(t, f.dir, map[string]string{"clean.txt": "clean second\n", "added.txt": "new file\n"})
		testrepo.Git(t, f.dir, "add", "-N", "added.txt")
		second := testrepo.Git(t, f.dir, "diff", "--full-index", "--", "clean.txt", "added.txt") + "\n"
		m := f.m
		m.Patches = append(m.Patches, "diffs/second.diff")
		testrepo.Commit(t, f.dir, map[string]string{patchRegistry + "manifest.json": mapJSON(t, m), patchRegistry + "diffs/second.diff": second}, nil, "second ordered patch")
		f.branch(t, false)
		patchCarry(t, 0, "-C", f.dir, "move")
		if got := testrepo.Read(t, f.dir, "clean.txt"); got != "clean second\n" {
			t.Fatalf("patches applied out of order: %q", got)
		}
		if got := testrepo.Read(t, f.dir, "added.txt"); got != "new file\n" {
			t.Fatalf("new-file zero object ID refused: %q", got)
		}
	})
}

func TestPatchRefusesShortIndex(t *testing.T) {
	t.Parallel()
	f := preparedPatchFixture(t, "").cloneMove(t)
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
			out := patchCarry(t, 1, "apply", "-C", f.dir, patchID)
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
		want string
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
				testrepo.Git(t, f.dir, "checkout", "-q", "-b", "declared", f.m.PatchesBase)
				m.PatchesBase = testrepo.Commit(t, f.dir, map[string]string{patchFile: strings.Replace(patchSource, "base-line", "declared-line", 1)}, nil, "declared base changes the patched line")
				testrepo.Git(t, f.dir, "checkout", "-q", "move")
			}
			testrepo.Commit(t, f.dir, map[string]string{patchRegistry + "manifest.json": mapJSON(t, m), patchRegistry + "diffs/change.diff": diff}, nil, "invalid patch declaration")
			out := patchCarry(t, 1, "apply", "-C", f.dir, patchID)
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
	t.Parallel()
	prepared := preparedPatchFixture(t, "")
	for _, c := range patchCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.check(t, c.carryGit(t, prepared))
		})
	}
	for _, tc := range []struct {
		name, renames string
		filler        bool
	}{
		{"later patch in same map renames conflict", "--find-renames", false},
		{"later patch in same map renames conflict below default similarity", "--find-renames=1%", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := prepared.cloneMove(t)
			const destination = "renamed.go"
			testrepo.Git(t, f.dir, "mv", patchFile, destination)
			renamed := strings.Replace(testrepo.Read(t, f.dir, destination), "side-token: BASEONLY", "side-token: second-patch", 1)
			if tc.filler {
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
			patchCarry(t, 2, "-C", f.dir, "origin/move")
			requirePatchConflictAt(t, f.dir, destination, "patch-line", false)
			got := testrepo.Read(t, f.dir, destination)
			if !strings.Contains(got, "side-token: second-patch") {
				t.Fatalf("second patch edit lost:\n%s", got)
			}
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
		t.Parallel()
		f := preparedPatchFixture(t, patchFile).cloneMove(t)
		testrepo.Write(t, f.dir, map[string]string{
			patchFile: strings.Replace(testrepo.Read(t, f.dir, patchFile), "const Choice = \"patch-line\"", "const Choice = \"base-line\"", 1),
		})
		second := testrepo.Git(t, f.dir, "diff", "--full-index", "--", patchFile) + "\n"
		m := f.m
		m.Patches = append(m.Patches, "diffs/reverse.diff")
		testrepo.Commit(t, f.dir, map[string]string{patchRegistry + "manifest.json": mapJSON(t, m), patchRegistry + "diffs/reverse.diff": second}, nil, "second patch reverses conflicting line")
		f.branch(t, true)
		f = f.fresh(t)
		patchCarry(t, 2, "-C", f.dir, "origin/move")
		requirePatchConflictAt(t, f.dir, patchFile, "base-line", true)
		if ancestor := testrepo.Git(t, f.dir, "show", ":1:"+patchFile); !strings.Contains(ancestor, "const Choice = \"patch-line\"") {
			t.Fatalf("latest patch conflict lost its native pre-patch ancestor:\n%s", ancestor)
		}
	})
	t.Run("target agrees with head probe", func(t *testing.T) {
		t.Parallel()
		f := prepared.cloneMove(t)
		source := strings.Replace(testrepo.Read(t, f.dir, patchFile), "patch-line", "branch-line", 1)
		source = strings.Replace(source, "main-slot: base", "main-slot: final-target", 1)
		testrepo.Commit(t, f.dir, map[string]string{patchFile: source, "target.txt": "independent target\n"}, nil, "target agrees on conflicting line")
		f.branch(t, true)
		f = f.fresh(t)
		patchCarry(t, 2, "-C", f.dir, "origin/move")
		requirePatchConflict(t, f.dir, false)
		if got := testrepo.Read(t, f.dir, patchFile); !strings.Contains(got, "main-slot: final-target") {
			t.Fatalf("independent target hunk lost:\n%s", got)
		}
		if got := testrepo.Read(t, f.dir, "target.txt"); got != "independent target\n" {
			t.Fatalf("independent target file lost: %q", got)
		}
	})
	t.Run("base deletion mismatch stays an error", func(t *testing.T) {
		t.Parallel()
		f := newPatchFixture(t, "delete.txt")
		f.deletionPatch(t)
		f.branch(t, false)
		head := testrepo.Git(t, f.dir, "rev-parse", "HEAD")
		out := patchCarry(t, 1, "-C", f.dir, "move")
		if !strings.Contains(out, "patch-failed") || !strings.Contains(out, "merge base") {
			t.Fatalf("base-side patch failure became a head conflict:\n%s", out)
		}
		if testrepo.Git(t, f.dir, "rev-parse", "HEAD") != head || testrepo.Git(t, f.dir, "status", "--porcelain") != "" {
			t.Fatal("base-side deletion failure wrote the checkout")
		}
	})
	t.Run("settled real path keeps companion", func(t *testing.T) {
		t.Parallel()
		checkPatchSettleCompanion(t, false)
	})
}

func (f *patchFixture) deletionPatch(t *testing.T) {
	t.Helper()
	if err := os.Remove(filepath.Join(f.dir, "delete.txt")); err != nil {
		t.Fatal(err)
	}
	f.patch(t, "delete.diff", "delete.txt")
}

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
	t.Parallel()
	testrepo.RequireJJ(t)
	prepared := preparedPatchFixture(t, "")
	for _, c := range patchCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.check(t, c.carryJJ(t, prepared))
		})
	}
	t.Run("settled real path keeps companion", func(t *testing.T) {
		t.Parallel()
		checkPatchSettleCompanion(t, true)
	})
}

type patchOutcome int

const (
	patchRepaired patchOutcome = iota
	patchKept
	patchUnresolved
	patchRefused
)

type patchCase struct {
	name          string
	seed          func(t *testing.T, dir string)
	target        func(t *testing.T, f *patchFixture)
	conflict      bool
	branch        func(t *testing.T, f patchFixture)
	checkout      func(t *testing.T, dir string)
	outcome       patchOutcome
	targetChoices []string
	companions    []patchCompanion
	occupants     []patchOccupant
	facts         func(t *testing.T, r patchRun)
	recover       bool
}

type patchCompanion struct {
	real, name          string
	modes               []string
	has, lacks, realHas []string
}

type patchOccupant struct {
	path    string
	entry   patchSide
	tracked bool
}

type patchSide struct{ mode, oid, content string }

func same(a, b patchSide) bool {
	return a.mode == b.mode && a.content == b.content && (a.oid == "" || b.oid == "" || a.oid == b.oid)
}

func patchCases() []patchCase {
	edit := func(pairs ...string) func(*testing.T, *patchFixture) {
		return func(t *testing.T, f *patchFixture) {
			t.Helper()
			testrepo.Commit(t, f.dir, map[string]string{patchFile: replaced(t, testrepo.Read(t, f.dir, patchFile), pairs...), "target.txt": "independent target\n"}, nil, "target edit")
		}
	}
	finalTarget := []string{"main-slot: base", "main-slot: final-target"}
	agree := edit(append([]string{`"patch-line"`, `"branch-line"`, "branch-slot: base", "branch-slot: target"}, finalTarget...)...)
	distinct := edit(append([]string{`"patch-line"`, `"target-line"`}, finalTarget...)...)
	distinctReal := []string{`const Choice = "target-line"`, `const Choice = "branch-line"`, "main-slot: final-target", "clean-slot: patch", "branch-slot: branch"}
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
		{name: "repaired agreeing hunk, target re-edits a clean patch line",
			target:   edit(append([]string{`"patch-line"`, `"branch-line"`, "branch-slot: base", "branch-slot: target", "clean-slot: patch", "clean-slot: target"}, finalTarget...)...),
			conflict: true, outcome: patchRepaired,
			targetChoices: []string{`const Choice = "patch-line"`, "branch-slot: target", "clean-slot: target"}},
		{name: "kept base case", target: edit(finalTarget...), conflict: true, outcome: patchKept},
		{name: "kept patch line, ordinary conflict elsewhere", target: edit(append([]string{"branch-slot: base", "branch-slot: target"}, finalTarget...)...),
			conflict: true, outcome: patchKept},
		{name: "unresolved distinct target line", target: distinct, conflict: true, outcome: patchUnresolved,
			companions: []patchCompanion{companion(firstCompanion, distinctReal)}},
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

func (c patchCase) fixture(t *testing.T, prepared patchFixture) patchFixture {
	t.Helper()
	var f patchFixture
	if c.seed == nil {
		f = prepared.cloneMove(t)
	} else {
		f = prepared.seeded(t, c.seed)
	}
	if c.target != nil {
		c.target(t, &f)
	}
	f.branch(t, c.conflict)
	if c.branch != nil {
		c.branch(t, f)
	}
	return f
}

func (c patchCase) carryGit(t *testing.T, prepared patchFixture) patchRun {
	t.Helper()
	origin := c.fixture(t, prepared)
	clone := origin.fresh(t)
	if c.checkout != nil {
		c.checkout(t, clone.dir)
	}
	r := patchRun{f: origin, dir: clone.dir, head: testrepo.Git(t, clone.dir, "rev-parse", "HEAD"), upstream: testrepo.Git(t, clone.dir, "rev-parse", "origin/move")}
	r.out = patchCarry(t, c.exit(), "-C", clone.dir, "origin/move")
	return r
}

func (c patchCase) carryJJ(t *testing.T, prepared patchFixture) patchRun {
	t.Helper()
	s := time.Now()
	origin := c.fixture(t, prepared)
	t.Logf("TIMING case-fixture %dms", time.Since(s).Milliseconds())
	s = time.Now()
	remote := testrepo.Git(t, origin.dir, "show-ref")
	dir := filepath.Join(t.TempDir(), "jj")
	testrepo.JJ(t, filepath.Dir(dir), "git", "clone", origin.dir, dir)
	t.Logf("TIMING jj-clone %dms", time.Since(s).Milliseconds())
	s = time.Now()
	testrepo.JJ(t, dir, "new", "branch@origin")
	t.Logf("TIMING jj-new %dms", time.Since(s).Milliseconds())
	if c.checkout != nil {
		c.checkout(t, dir)
	}
	refs := map[string]string{}
	for line := range strings.Lines(remote) {
		oid, ref, _ := strings.Cut(strings.TrimSpace(line), " ")
		refs[ref] = oid
	}
	r := patchRun{f: origin, dir: dir, jj: true, head: refs["refs/heads/branch"], upstream: refs["refs/heads/move"]}
	s = time.Now()
	r.out = patchCarry(t, c.exit(), "-C", dir, "move@origin")
	t.Logf("TIMING carry %dms", time.Since(s).Milliseconds())
	s = time.Now()
	defer func() { t.Logf("TIMING post-carry %dms", time.Since(s).Milliseconds()) }()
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

func (c patchCase) check(t *testing.T, r patchRun) {
	t.Helper()
	defer func(s time.Time) { t.Logf("TIMING check %dms", time.Since(s).Milliseconds()) }(time.Now())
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

func (r patchRun) requirePatched(t *testing.T, c patchCase) {
	t.Helper()
	if got := r.conflicted(t); !slices.Equal(got, []string{patchFile}) {
		t.Fatalf("conflicted paths %q, want %s alone", got, patchFile)
	}
	sides := r.sides(t, sideKey{patchFile, 2}, sideKey{patchFile, 3})
	testrepo.Contains(t, "stage 2, your branch,", sides[sideKey{patchFile, 2}].content, `const Choice = "branch-line"`, "branch-slot: branch")
	theirs := sides[sideKey{patchFile, 3}]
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
	natives := make([][3]patchSide, len(companions))
	var keys []sideKey
	for i, c := range companions {
		natives[i] = r.f.nativeStages(t, c.real, r.f.input(t, c.real), c.modes)
		if r.jj && natives[i][1].mode == "120000" {
			continue
		}
		for n := 1; n <= 3; n++ {
			if !r.jj || n > 1 {
				keys = append(keys, sideKey{c.name, n})
			}
		}
		keys = append(keys, sideKey{c.real, 3})
	}
	sides := r.sides(t, keys...)
	for i, c := range companions {
		r.requireLine(t, patchID, c.real, c.name)
		native := natives[i]
		target := r.f.targetSide(t, c.real)
		if r.jj && native[1].mode == "120000" {
			testrepo.Contains(t, c.name, testrepo.Read(t, r.dir, c.name), native[0].oid, native[1].oid, native[2].oid)
			testrepo.Contains(t, c.real, testrepo.Read(t, r.dir, c.real), target.oid)
		} else {
			for n := 1; n <= 3; n++ {
				if r.jj && n == 1 {
					continue
				}
				if got := sides[sideKey{c.name, n}]; !same(got, native[n-1]) {
					t.Fatalf("side %d of the companion %s is %s %q, want the native patch stage, %s %q", n, c.name, got.mode, got.content, native[n-1].mode, native[n-1].content)
				}
			}
			if got := sides[sideKey{c.real, 3}]; got.content != target.content || (got.mode == "") != (target.mode == "") || (!r.jj && got.mode != target.mode) {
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

func isTextSide(s patchSide) bool {
	return (s.mode == "100644" || s.mode == "100755") && !strings.ContainsRune(s.content, 0)
}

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

func checkPatchSettleCompanion(t *testing.T, jj bool) {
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
	patchCarry(t, 0, "apply", "-C", dir, guideID)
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
	patchCarry(t, 0, "apply", "-C", dir, guideID)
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

	out := patchCarry(t, 2, "-C", workDir, targetRef)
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
		jjSides := r.sides(t, sideKey{companion, 2}, sideKey{companion, 3})
		if got := jjSides[sideKey{companion, 2}]; !same(got, wantBranch) {
			t.Fatalf("jj :ours of %s is %+v, want %+v", companion, got, wantBranch)
		}
		if got := jjSides[sideKey{companion, 3}]; !same(got, wantPatch) {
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

func (r patchRun) resolved(t *testing.T, real string) string {
	t.Helper()
	return replaced(t, testrepo.Show(t, r.f.dir, "move", real)+"\n", `"target-line"`, `"patch-line"`, "branch-slot: base", "branch-slot: branch")
}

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
		cmd := patchCommand(t, r.dir, "sh", "-c", quoted[1])
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("the Next line's %s: %v\n%s", quoted[1], err, out)
		}
		ran++
	}
	return ran
}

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

func (r patchRun) tracked(t *testing.T) []string {
	t.Helper()
	if r.jj {
		return strings.Fields(testrepo.JJ(t, r.dir, "file", "list", "-r", "@"))
	}
	return strings.Fields(testrepo.Git(t, r.dir, "ls-files"))
}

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

type sideKey struct {
	path string
	n    int
}

func (r patchRun) sides(t *testing.T, keys ...sideKey) map[sideKey]patchSide {
	defer func(s time.Time) { t.Logf("TIMING sides %dms", time.Since(s).Milliseconds()) }(time.Now())
	t.Helper()
	got := map[sideKey]patchSide{}
	if !r.jj {
		for _, k := range keys {
			got[k] = r.side(t, k.path, k.n)
		}
		return got
	}
	resolving := false
	for _, side := range []struct {
		n    int
		tool string
	}{{2, ":ours"}, {3, ":theirs"}} {
		var filesets []string
		for _, k := range keys {
			if k.n == side.n {
				filesets = append(filesets, `root-file:"`+k.path+`"`)
			}
		}
		if len(filesets) == 0 {
			continue
		}
		if resolving {
			testrepo.JJ(t, r.dir, "abandon", "@")
		} else {
			testrepo.JJ(t, r.dir, "new", "@")
			resolving = true
		}
		testrepo.JJ(t, r.dir, append([]string{"resolve", "--tool", side.tool}, filesets...)...)
		for _, k := range keys {
			if k.n == side.n {
				got[k] = worktreeEntry(t, r.dir, k.path)
			}
		}
	}
	if resolving {
		testrepo.JJ(t, r.dir, "abandon", "@")
		testrepo.JJ(t, r.dir, "edit", "@-")
	}
	return got
}

func (r patchRun) side(t *testing.T, path string, n int) patchSide {
	t.Helper()
	for line := range strings.Lines(testrepo.Git(t, r.dir, "ls-files", "-u", "--", path)) {
		meta, _, _ := strings.Cut(line, "\t")
		if fields := strings.Fields(meta); len(fields) == 3 && fields[2] == strconv.Itoa(n) {
			return patchSide{mode: fields[0], oid: fields[1], content: testrepo.Git(t, r.dir, "cat-file", "blob", fields[1])}
		}
	}
	return patchSide{}
}

func (r patchRun) requireLine(t *testing.T, parts ...string) {
	t.Helper()
	for line := range strings.Lines(r.out) {
		if !slices.ContainsFunc(parts, func(part string) bool { return !strings.Contains(line, part) }) {
			return
		}
	}
	t.Fatalf("no line of the report names each of %q:\n%s", parts, r.out)
}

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

func (f patchFixture) targetSide(t *testing.T, path string) patchSide {
	t.Helper()
	meta, _, found := strings.Cut(testrepo.Git(t, f.dir, "ls-tree", "move", "--", path), "\t")
	if !found {
		return patchSide{}
	}
	fields := strings.Fields(meta)
	return patchSide{mode: fields[0], oid: fields[2], content: testrepo.Git(t, f.dir, "cat-file", "blob", fields[2])}
}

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

func TestPatchConflictLaterMap(t *testing.T) {
	t.Parallel()
	bin := testrepo.LegionCarry(t, ".")
	for _, name := range []string{"a later rename", "b later removal", "c base-only change", "d head-only change", "e unrelated later map", "f one merge brings both"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			intervening := patchFile
			if name[0] == 'b' {
				intervening = "intervening.txt"
			}
			f := preparedPatchFixture(t, intervening).cloneMove(t)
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
			patchCarry(t, 0, "apply", "-C", f.dir, laterPatchID)
			target := testrepo.Commit(t, f.dir, nil, nil, "later transform")
			if name[0] == 'f' {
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
				patchCarry(t, 2, "-C", f.dir, target)
				requirePatchConflict(t, f.dir, true)
				if got := testrepo.Read(t, f.dir, "unrelated/new.txt"); got != "unrelated\n" {
					t.Fatal(got)
				}
				return
			}
			out := patchCarry(t, 1, "-C", f.dir, "--base", f.base, target)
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
				start, end := strings.Index(next, "(`"), strings.Index(next, "`)")
				if start < 0 || end <= start {
					t.Fatalf("missing hand-merge command: %s", next)
				}
				cmd := patchCommand(t, f.dir, "sh", "-c", next[start+2:end])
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
			commandPath := "PATH=" + filepath.Dir(bin) + string(os.PathListSeparator) + os.Getenv("PATH")
			first := patchCommand(t, f.dir, "sh", "-c", parts[0])
			first.Env = append(first.Env, commandPath)
			firstOut, firstErr := first.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(firstErr, &exit) || exit.ExitCode() != 2 {
				t.Fatalf("first recovery must exit 2: %v\n%s", firstErr, firstOut)
			}
			requirePatchConflict(t, f.dir, name[0] != 'b')
			if name[0] == 'b' && testrepo.Read(t, f.dir, "intervening.txt") != "intervening main edit\n" {
				t.Fatal("first recovery lost the intervening main edit")
			}
			resolved := testrepo.Show(t, f.dir, f.first, patchFile) + "\n"
			testrepo.Write(t, f.dir, map[string]string{patchFile: resolved})
			testrepo.Git(t, f.dir, "add", "--", patchFile)
			testrepo.Git(t, f.dir, "commit", "-q", "--no-edit")
			second := patchCommand(t, f.dir, "sh", "-c", parts[1])
			second.Env = append(second.Env, commandPath)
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

func TestPatchOlderBranchBase(t *testing.T) {
	t.Parallel()
	f := preparedPatchFixture(t, patchFile).cloneMove(t)
	f.branch(t, true)
	f = f.fresh(t)
	patchCarry(t, 2, "-C", f.dir, "origin/move")
	requirePatchConflict(t, f.dir, true)
}
