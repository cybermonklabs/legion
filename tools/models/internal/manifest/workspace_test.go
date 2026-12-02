package manifest

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func put(t *testing.T, root, path, text string) {
	t.Helper()
	full := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func link(t *testing.T, root, name, target string) {
	t.Helper()
	full := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, full); err != nil {
		t.Fatal(err)
	}
}

func TestWorkspaceBoundaryAndClosureControls(t *testing.T) {
	root := t.TempDir()
	put(t, root, "app/go.mod", "module example.com/app\ngo 1.22\nreplace example.com/lib => ../lib\n")
	put(t, root, "lib/go.mod", "module example.com/lib\ngo 1.24\nreplace example.com/dep => ../dep\n")
	put(t, root, "dep/go.mod", "module example.com/dep\ngo 1.23\nreplace example.com/app => ../app\n")
	put(t, root, "go.work", "go 1.23\n")
	// lib is reached through app's replacement, so Go reads no replacement in
	// lib's go.mod, and dep is not in the closure. The go line is the
	// go.work's, the highest of it and the member app; lib's raises nothing.
	w, err := Workspace(t.Context(), root, "app")
	if err != nil || !slices.Equal(w.Directories, []string{"app", "lib"}) || w.Go != "1.23" {
		t.Fatalf("closure/version control: %+v %v", w, err)
	}
	outside := t.TempDir()
	put(t, outside, "go.mod", "module example.com/lib\ngo 1.23\n")
	link(t, root, "escape", outside)
	for _, replacement := range []string{"../../outside", outside, "../escape"} {
		put(t, root, "app/go.mod", "module example.com/app\ngo 1.22\nreplace example.com/lib => "+replacement+"\n")
		_, err := Workspace(t.Context(), root, "app")
		if err == nil || !strings.Contains(err.Error(), "outside the repository") {
			t.Errorf("boundary %s not refused: %v", replacement, err)
		}
	}
}

// libTest logs the value of example.com/lib that app's build reads.
const libTest = "package app\nimport (\"testing\";\"example.com/lib\")\nfunc TestLib(t *testing.T) { t.Log(\"value\", lib.Value) }\n"

func libSource(value string) string { return "package lib\nconst Value = \"" + value + "\"\n" }

// goTestValue runs app's TestLib under the workspace at work ("" for the one Go
// finds above app), with env over the environment, and returns the value it
// logs, or Go's error with root written as <root>.
func goTestValue(t *testing.T, root, work string, env ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", "test", "-v", "-count=1", ".")
	cmd.Dir = filepath.Join(root, "app")
	cmd.Env = append(append(os.Environ(), "GOWORK="+work, "GOTOOLCHAIN=local", "GOFLAGS="), env...)
	out, _ := cmd.CombinedOutput()
	if _, value, ok := strings.Cut(string(out), "value "); ok {
		value, _, _ = strings.Cut(value, "\n")
		return value
	}
	return strings.ReplaceAll(OneLine(string(out)), root, "<root>")
}

// goResolution says how Go resolves app's build under the workspace at work:
// each module of the build list with its version and directory, then the
// value app's TestLib logs, or Go's error, with root written as <root>.
func goResolution(t *testing.T, root, work string, env ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", "list", "-m", "-f", "{{.Path}} {{.Version}} {{.Dir}}", "all")
	cmd.Dir = filepath.Join(root, "app")
	cmd.Env = append(append(os.Environ(), "GOWORK="+work, "GOTOOLCHAIN=local", "GOFLAGS="), env...)
	out, _ := cmd.CombinedOutput()
	return strings.ReplaceAll(string(out), root, "<root>") + "value " + goTestValue(t, root, work, env...)
}

// treeOf copies the modules the walk reached into a scratch tree, as the
// runner's copy plan does, with the links the walk passed through, and gives
// the tree its go.work and points its copies of the members' go.mod files at
// it, as the runner does.
func treeOf(t *testing.T, root string, w GoWorkspace) string {
	t.Helper()
	tree := t.TempDir()
	for _, directory := range w.Directories {
		if err := os.CopyFS(filepath.Join(tree, directory), os.DirFS(filepath.Join(root, directory))); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.CopyLinks(tree); err != nil {
		t.Fatal(err)
	}
	if err := w.Write(tree, tree); err != nil {
		t.Fatal(err)
	}
	if err := w.Mirror(t.Context(), tree); err != nil {
		t.Fatal(err)
	}
	return tree
}

// resolvesAsCheckout checks that Go resolves app's build in a scratch tree of
// the workspace at root as it does in the checkout, where the resolution holds
// want, and that the go.work the package listing writes, which reads the
// modules in place, gives want too.
func resolvesAsCheckout(t *testing.T, root string, want string, env ...string) {
	t.Helper()
	checkout := goResolution(t, root, "", env...)
	if !strings.Contains(checkout, want) {
		t.Fatalf("control: the checkout resolves as\n%s\nwant %q", checkout, want)
	}
	w, err := Workspace(t.Context(), root, "app")
	if err != nil {
		t.Fatalf("the walk of a workspace Go resolves: %v", err)
	}
	tree := treeOf(t, root, w)
	if got := goResolution(t, tree, filepath.Join(tree, "go.work"), env...); got != checkout {
		work, _ := os.ReadFile(filepath.Join(tree, "go.work"))
		t.Errorf("the scratch tree resolves as\n%s\nwant as the checkout does\n%s\nwith go.work:\n%s", got, checkout, work)
	}
	listing := t.TempDir()
	if err := w.Write(listing, root); err != nil {
		t.Fatal(err)
	}
	if got := goResolution(t, root, filepath.Join(listing, "go.work"), env...); !strings.Contains(got, want) {
		t.Errorf("the package listing's workspace resolves as\n%s\nwant %q", got, want)
	}
}

// The root go.work is part of the build: a module it uses is a member
// although no go.mod names it, and Go applies its replacement over the
// go.mod replacement of the same module. The walk copies both targets, lib
// too, which Go never reads, and the scratch tree resolves as the checkout.
func TestWorkspaceReadsGoWorkUseAndReplace(t *testing.T) {
	root := t.TempDir()
	put(t, root, "app/go.mod", "module example.com/app\ngo 1.22\nrequire example.com/lib v0.0.0\nreplace example.com/lib => ../lib\n")
	put(t, root, "app/app_test.go", libTest)
	put(t, root, "lib/go.mod", "module example.com/lib\ngo 1.23\n")
	put(t, root, "lib/lib.go", libSource("lib"))
	put(t, root, "fork/go.mod", "module example.com/lib\ngo 1.25\n")
	put(t, root, "fork/lib.go", libSource("fork"))
	put(t, root, "other/go.mod", "module example.com/other\ngo 1.24\n")
	put(t, root, "go.work", "go 1.24\n\nuse (\n\t./app\n\t./other\n)\n\nreplace example.com/lib => ./fork\n")
	w, err := Workspace(t.Context(), root, "app")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"app", "lib", "other", "fork"}; !slices.Equal(w.Directories, want) || w.Go != "1.24" {
		t.Fatalf("closure %v at go %s, want %v at the members' highest version 1.24", w.Directories, w.Go, want)
	}
	resolvesAsCheckout(t, root, "value fork")
}

// Go needs the go.work's go line at least each member's, and no higher for a
// replacement target. So the generated go.work takes the line of the root
// go.work and the members alone: a target Go never reads, at go 1.99, raises
// nothing (the tree would need a go 1.99 toolchain where the checkout
// builds), and one Go reads at go 1.26 builds under the members' 1.22.
func TestGeneratedWorkspaceTakesItsGoVersionFromTheMembers(t *testing.T) {
	for _, tc := range []struct{ name, work, mod, want string }{
		{"a target Go never reads", "replace example.com/lib => ./lib\n", "replace example.com/lib => ../shadowed\n", "value lib"},
		{"a target Go reads", "", "replace example.com/lib => ../lib\n", "value lib"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			put(t, root, "go.work", "go 1.22\n\nuse ./app\n\n"+tc.work)
			put(t, root, "app/go.mod", "module example.com/app\ngo 1.22\nrequire example.com/lib v0.0.0\n"+tc.mod)
			put(t, root, "app/app_test.go", libTest)
			put(t, root, "lib/go.mod", "module example.com/lib\ngo 1.26\n")
			put(t, root, "lib/lib.go", libSource("lib"))
			put(t, root, "shadowed/go.mod", "module example.com/lib\ngo 1.99\n")
			put(t, root, "shadowed/lib.go", libSource("shadowed"))
			w, err := Workspace(t.Context(), root, "app")
			if err != nil || w.Go != "1.22" {
				t.Fatalf("the workspace is at go %q (%v), want the members' 1.22", w.Go, err)
			}
			resolvesAsCheckout(t, root, tc.want)
		})
	}
}

// The runner adds tools as a member. Go refuses a workspace module the
// go.work replaces at every version ("workspace module ... is replaced at all
// versions"), so where the root go.work replaces tools that way with tools'
// own directory without using it, the line is left out: the tree builds as
// the checkout does, and Go loads the workspace from tools too, which nested
// model commands need. A replacement with another directory stays, and Go
// refuses the workspace, as it does where the root go.work uses the module.
func TestGeneratedWorkspaceLeavesOutAnAddedMembersOwnReplacement(t *testing.T) {
	for _, tc := range []struct {
		name, use, replacement, want string
	}{
		{"tools' own directory", "", "./tools", "value app"},
		{"another directory", "", "./fork", "is replaced at all versions in the go.work file"},
		{"a module the root go.work uses", "\t./tools\n", "./tools", "is replaced at all versions in the go.work file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			put(t, root, "go.work", "go 1.23\n\nuse (\n\t./app\n"+tc.use+")\n\nreplace example.com/tools => "+tc.replacement+"\n")
			put(t, root, "app/go.mod", "module example.com/app\ngo 1.23\n")
			put(t, root, "app/app_test.go", "package app\nimport \"testing\"\nfunc TestLib(t *testing.T) { t.Log(\"value\", \"app\") }\n")
			for _, dir := range []string{"tools", "fork"} {
				put(t, root, dir+"/go.mod", "module example.com/tools\ngo 1.23\n")
			}
			checkout := "value " + goTestValue(t, root, "")
			if want := map[bool]string{true: "value app", false: tc.want}[tc.use == ""]; !strings.Contains(checkout, want) {
				t.Fatalf("control: the checkout builds with %q, want %q", checkout, want)
			}
			w, err := Workspace(t.Context(), root, "app", "tools")
			if err != nil {
				t.Fatal(err)
			}
			tree := treeOf(t, root, w)
			work := filepath.Join(tree, "go.work")
			if got := "value " + goTestValue(t, tree, work); !strings.Contains(got, tc.want) {
				data, _ := os.ReadFile(work)
				t.Fatalf("the tree builds with %q, want %q:\n%s", got, tc.want, data)
			}
			if tc.replacement != "./tools" || tc.use != "" {
				return
			}
			cmd := exec.CommandContext(t.Context(), "go", "list", "-m")
			cmd.Dir = filepath.Join(tree, "tools")
			cmd.Env = append(os.Environ(), "GOWORK="+work, "GOTOOLCHAIN=local", "GOFLAGS=")
			if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "example.com/tools") {
				t.Errorf("go list -m from the tree's tools: %v %s", err, out)
			}
		})
	}
}

// A go.mod replacement whose target does not exist is left out of the walk,
// and the path is recorded as missing, so a tree lacks it as the checkout
// does. Go reads no such replacement where the go.work stands over it (with
// or without a version) and builds; where Go reads it, it reports the
// missing go.mod, in the tree as in the checkout.
func TestGoWorkReplacementStandsOverTheGoModReplacementsGoSkips(t *testing.T) {
	for _, tc := range []struct{ name, work, mod, want string }{
		{"go.work without a version", "replace example.com/lib => ./fork", "replace example.com/lib v1.2.3 => ../gone", "value fork"},
		{"go.work with a version", "replace example.com/lib v1.2.3 => ./fork", "replace example.com/lib => ../gone", "value fork"},
		{"no go.work replacement", "", "replace example.com/lib => ../gone", "gone/go.mod: no such file or directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			put(t, root, "app/go.mod", "module example.com/app\ngo 1.23\nrequire example.com/lib v1.2.3\n"+tc.mod+"\n")
			put(t, root, "app/app_test.go", libTest)
			put(t, root, "fork/go.mod", "module example.com/lib\ngo 1.23\n")
			put(t, root, "fork/lib.go", libSource("fork"))
			put(t, root, "go.work", "go 1.23\n\nuse ./app\n\n"+tc.work+"\n")
			w, err := Workspace(t.Context(), root, "app")
			if err != nil {
				t.Fatalf("a replacement whose target does not exist is refused: %v", err)
			}
			dirs := []string{"app"}
			if tc.work != "" {
				dirs = append(dirs, "fork")
			}
			if !slices.Equal(w.Directories, dirs) || !slices.Equal(w.Missing, []string{"gone"}) || !slices.Contains(w.Inputs, "gone") {
				t.Fatalf("the walk reaches %v, missing %v, inputs %v; want %v, missing gone, and gone an input", w.Directories, w.Missing, w.Inputs, dirs)
			}
			resolvesAsCheckout(t, root, tc.want)
		})
	}
}

// The workspace Go builds has as members the test's module and the modules
// the root go.work uses; a replacement's target is reached through its replace
// line alone, and only a member's go.mod replacements apply. So the generated
// workspace uses only the members, and the walk reads and copies only the
// targets of their replacements: not the target of a non-member's
// replacement, which may not exist.
func TestGeneratedWorkspaceUsesOnlyMembers(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
		dirs  []string // the modules the walk reaches, in its order
		// the declared paths the walk read, and what it found missing: none
		// of a non-member's replacement
		inputs, missing []string
	}{
		{"two versions of one module", map[string]string{
			"go.work":    "go 1.23\n\nuse ./app\n\nreplace example.com/lib v1.2.3 => ./a\n",
			"app/go.mod": "module example.com/app\ngo 1.23\nrequire example.com/lib v1.2.4\nreplace example.com/lib v1.2.4 => ../b\n",
			"a/go.mod":   "module example.com/lib\ngo 1.23\n",
			"a/lib.go":   libSource("a"),
			"b/go.mod":   "module example.com/lib\ngo 1.23\n",
			"b/lib.go":   libSource("b"),
		}, "b", []string{"app", "b", "a"}, []string{"a", "b"}, nil},
		{"a target's own replacement", map[string]string{
			"go.work":      "go 1.23\n\nuse ./app\n",
			"app/go.mod":   "module example.com/app\ngo 1.23\nrequire (\n\texample.com/lib v0.0.0\n\texample.com/dep v0.0.0\n)\nreplace example.com/lib => ../lib\nreplace example.com/dep => ../dep\n",
			"lib/go.mod":   "module example.com/lib\ngo 1.23\nrequire example.com/dep v0.0.0\nreplace example.com/dep => ../other\n",
			"lib/lib.go":   "package lib\nimport \"example.com/dep\"\nconst Value = dep.Value\n",
			"dep/go.mod":   "module example.com/dep\ngo 1.23\n",
			"dep/dep.go":   "package dep\nconst Value = \"dep\"\n",
			"other/go.mod": "module example.com/dep\ngo 1.23\n",
			"other/dep.go": "package dep\nconst Value = \"other\"\n",
		}, "dep", []string{"app", "lib", "dep"}, []string{"dep", "lib"}, nil},
		{"a target's replacement to a missing directory", map[string]string{
			"go.work":    "go 1.23\n\nuse ./app\n",
			"app/go.mod": "module example.com/app\ngo 1.23\nrequire example.com/lib v0.0.0\nreplace example.com/lib => ../lib\n",
			"lib/go.mod": "module example.com/lib\ngo 1.23\nreplace example.com/unrelated => ../missing\n",
			"lib/lib.go": libSource("lib"),
		}, "lib", []string{"app", "lib"}, []string{"lib"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for name, text := range tc.files {
				put(t, root, name, text)
			}
			put(t, root, "app/app_test.go", libTest)
			w, err := Workspace(t.Context(), root, "app")
			if err != nil {
				t.Fatalf("the walk of a workspace Go builds: %v", err)
			}
			if !slices.Equal(w.Directories, tc.dirs) || !slices.Equal(w.Inputs, tc.inputs) || !slices.Equal(w.Missing, tc.missing) {
				t.Errorf("the walk reaches %v, reads %v and finds %v missing; want %v, %v and %v, the modules and paths Go reads", w.Directories, w.Inputs, w.Missing, tc.dirs, tc.inputs, tc.missing)
			}
			resolvesAsCheckout(t, root, "value "+tc.want)
		})
	}
}

// fileProxy serves example.com/fork v1.2.3, whose lib.go sets Value to "fork",
// from a GOPROXY directory, and returns the environment that reads it offline
// and the go.sum lines for it, which go mod download computes.
func fileProxy(t *testing.T) (env []string, sums string) {
	t.Helper()
	proxy := t.TempDir()
	const mod = "module example.com/fork\ngo 1.23\n"
	put(t, proxy, "example.com/fork/@v/list", "v1.2.3\n")
	put(t, proxy, "example.com/fork/@v/v1.2.3.info", `{"Version":"v1.2.3","Time":"2024-01-01T00:00:00Z"}`+"\n")
	put(t, proxy, "example.com/fork/@v/v1.2.3.mod", mod)
	archive, err := os.Create(filepath.Join(proxy, "example.com/fork/@v/v1.2.3.zip"))
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(archive)
	for name, text := range map[string]string{"go.mod": mod, "lib.go": libSource("fork")} {
		w, err := z.Create("example.com/fork@v1.2.3/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(z.Close(), archive.Close()); err != nil {
		t.Fatal(err)
	}
	env = []string{"GOPROXY=file://" + filepath.ToSlash(proxy), "GOSUMDB=off", "GOMODCACHE=" + t.TempDir(), "GOFLAGS=-modcacherw", "GONOSUMDB=", "GOPRIVATE="}
	cmd := exec.CommandContext(t.Context(), "go", "mod", "download", "-json", "example.com/fork@v1.2.3")
	cmd.Dir = t.TempDir()
	cmd.Env = append(append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=local"), env...)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go mod download from the file proxy: %v", err)
	}
	var download struct{ Sum, GoModSum string }
	if err := json.Unmarshal(out, &download); err != nil {
		t.Fatal(err)
	}
	return env, "example.com/fork v1.2.3 " + download.Sum + "\nexample.com/fork v1.2.3/go.mod " + download.GoModSum + "\n"
}

// A member's go.mod replaces example.com/lib v1.2.3 with the module version
// example.com/fork v1.2.3, and, in one case, every other version with
// ../local. Go takes the exact entry for v1.2.3 (the build reads fork), from
// the member's go.mod, which the tree copies as it is.
func TestTreeResolvesAMembersModuleReplacement(t *testing.T) {
	env, sums := fileProxy(t)
	for _, tc := range []struct{ name, local string }{
		{"beside a local replacement of the module", "replace example.com/lib => ../local\n"},
		{"alone", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			put(t, root, "go.work", "go 1.23\n\nuse ./app\n")
			put(t, root, "app/go.mod", "module example.com/app\ngo 1.23\nrequire example.com/lib v1.2.3\nreplace example.com/lib v1.2.3 => example.com/fork v1.2.3\n"+tc.local)
			put(t, root, "app/go.sum", sums)
			put(t, root, "app/app_test.go", libTest)
			put(t, root, "local/go.mod", "module example.com/lib\ngo 1.23\n")
			put(t, root, "local/lib.go", libSource("local"))
			resolvesAsCheckout(t, root, "value fork", env...)
		})
	}
}

// Go looks a module version up in the go.work's replacements, then member by
// member in the order of the use lines (replacementFrom in
// cmd/go/internal/modload): a later member's replacement without a version
// stands over an earlier member's exact one, and an exact one after a
// wildcard is a conflict Go reports. And its eager check of the members'
// replacements skips every replacement of a path the go.work replaces
// (replacedByWorkFile), so two members' different targets for one unused
// version build. The tree leaves each of those to Go, in the root go.work's
// order of members, whichever module the caller named.
func TestTwoMembersReplacingOneModuleResolveAsGoDoes(t *testing.T) {
	env, sums := fileProxy(t)
	for _, tc := range []struct {
		name, use, work, app, other, want string
	}{
		{"a module version, then a member's wildcard", "./app ./other", "",
			"replace example.com/lib v1.2.3 => example.com/fork v1.2.3\n", "replace example.com/lib => ../local\n", "value local"},
		{"a member's wildcard, then a module version", "./other ./app", "",
			"replace example.com/lib v1.2.3 => example.com/fork v1.2.3\n", "replace example.com/lib => ../local\n", "conflicting replacements found for example.com/lib@v1.2.3"},
		{"a directory, then a member's wildcard", "./app ./other", "",
			"replace example.com/lib v1.2.3 => ../a\n", "replace example.com/lib => ../local\n", "value local"},
		{"a member's wildcard, then a directory", "./other ./app", "",
			"replace example.com/lib v1.2.3 => ../a\n", "replace example.com/lib => ../local\n", "conflicting replacements found for example.com/lib@v1.2.3"},
		{"two targets for an unused version, beside a go.work replacement", "./app ./other", "replace example.com/lib v1.2.3 => ./a\n",
			"replace example.com/lib v1.9.9 => ../local\n", "replace example.com/lib v1.9.9 => ../b\n", "value a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			put(t, root, "go.work", "go 1.23\n\nuse ("+strings.ReplaceAll(" "+tc.use, " ", "\n\t")+"\n)\n\n"+tc.work)
			put(t, root, "app/go.mod", "module example.com/app\ngo 1.23\nrequire example.com/lib v1.2.3\n"+tc.app)
			put(t, root, "app/go.sum", sums)
			put(t, root, "app/app_test.go", libTest)
			put(t, root, "other/go.mod", "module example.com/other\ngo 1.23\n"+tc.other)
			for _, name := range []string{"a", "b", "local"} {
				put(t, root, name+"/go.mod", "module example.com/lib\ngo 1.23\n")
				put(t, root, name+"/lib.go", libSource(name))
			}
			resolvesAsCheckout(t, root, tc.want, env...)
		})
	}
}

// A member's go.mod replaces modules with absolute paths in the repository,
// and the root go.work replaces one module with a relative path and one with
// an absolute path. The tree keeps the form the checkout writes: each absolute
// path becomes the tree's absolute path of the same directory, so the tree
// builds from its own copy of lib, not the checkout's, and a relative path
// keeps its text, so every tree writes it the same. An absolute path outside
// the repository is refused (TestWorkspaceBoundaryAndClosureControls).
func TestTreePointsAMembersAbsoluteReplacementsAtTheTree(t *testing.T) {
	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	put(t, root, "go.work", "go 1.23\n\nuse ./app\n\nreplace example.com/fork => ./fork\n\nreplace example.com/abs => "+filepath.Join(root, "abs")+"\n")
	put(t, root, "app/go.mod", "module example.com/app\ngo 1.23\nrequire example.com/lib v1.2.3\nreplace example.com/lib v1.2.3 => "+filepath.Join(root, "lib")+"\nreplace example.com/unused => "+filepath.Join(root, "unused")+"\nreplace example.com/near => ../near\n")
	put(t, root, "app/app_test.go", libTest)
	put(t, root, "lib/go.mod", "module example.com/lib\ngo 1.23\n")
	put(t, root, "lib/lib.go", libSource("lib"))
	for _, name := range []string{"unused", "fork", "abs", "near"} {
		put(t, root, name+"/go.mod", "module example.com/"+name+"\ngo 1.23\n")
	}
	resolvesAsCheckout(t, root, "value lib")
	w, err := Workspace(t.Context(), root, "app")
	if err != nil {
		t.Fatal(err)
	}
	tree := treeOf(t, root, w)
	mod, err := os.ReadFile(filepath.Join(tree, "app", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	work, err := os.ReadFile(filepath.Join(tree, "go.work"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"example.com/lib v1.2.3 => " + filepath.Join(tree, "lib"), "example.com/unused => " + filepath.Join(tree, "unused"), "example.com/near => ../near"} {
		if !strings.Contains(string(mod), want) {
			t.Errorf("the tree's app/go.mod lacks %q:\n%s", want, mod)
		}
	}
	for _, want := range []string{`"./app"`, `replace "example.com/fork" => "./fork"`, `replace "example.com/abs" => "` + filepath.Join(tree, "abs") + `"`} {
		if !strings.Contains(string(work), want) {
			t.Errorf("the tree's go.work lacks %s:\n%s", want, work)
		}
	}
}

// Go compares replacement paths as text. replacementFrom compares the raw
// paths two members give one exact version, so two members' equal absolute
// paths are one replacement; checkMultiplePathsUncached compares a go.work
// path as written with a member's path made relative to the workspace, so an
// absolute go.work path and a member's relative path to one directory are two
// sources. Written in another form than the checkout's, either layout makes
// Go decide otherwise in the tree (measured: ../lib and ../../lib give
// "conflicting replacements found"; ./lib in the go.work, once the test
// imports the module, gives "./lib@ used for two different module paths").
// The tree keeps the checkout's form, and resolves as the checkout does.
func TestTreeKeepsTheFormGoComparesReplacementsIn(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files func(root string) map[string]string
		want  string
	}{
		{"two members replace one version with one absolute directory", func(root string) map[string]string {
			return map[string]string{
				"go.work":             "go 1.23\n\nuse (\n\t./app\n\t./nested/other\n)\n",
				"app/go.mod":          "module example.com/app\ngo 1.23\nrequire example.com/lib v1.2.3\nreplace example.com/lib v1.2.3 => " + filepath.Join(root, "lib") + "\n",
				"app/app_test.go":     libTest,
				"nested/other/go.mod": "module example.com/other\ngo 1.23\nreplace example.com/lib v1.2.3 => " + filepath.Join(root, "lib") + "\n",
				"lib/go.mod":          "module example.com/lib\ngo 1.23\n",
				"lib/lib.go":          libSource("lib"),
			}
		}, "value lib"},
		{"a go.work absolute replacement beside a member's relative one to the same directory", func(root string) map[string]string {
			return map[string]string{
				"go.work":         "go 1.23\n\nuse ./app\n\nreplace example.com/a => " + filepath.Join(root, "lib") + "\n",
				"app/go.mod":      "module example.com/app\ngo 1.23\nrequire (\n\texample.com/a v0.0.0\n\texample.com/b v0.0.0\n)\nreplace example.com/b => ../lib\n",
				"app/app_test.go": "package app\nimport (\"testing\"; _ \"example.com/a\")\nfunc TestLib(t *testing.T) { t.Log(\"value\", \"app\") }\n",
				"lib/go.mod":      "module example.com/lib\ngo 1.23\n",
				"lib/lib.go":      "package lib\n",
			}
		}, "value app"},
		{"a root and member spell the same absolute directory differently", func(root string) map[string]string {
			return map[string]string{
				"go.work":         "go 1.23\n\nuse ./app\n\nreplace example.com/a => " + root + "/lib\n",
				"app/go.mod":      "module example.com/app\ngo 1.23\nrequire (\n\texample.com/a v0.0.0\n\texample.com/b v0.0.0\n)\nreplace example.com/b => " + root + "/lib/\n",
				"app/app_test.go": "package app\nimport (\"testing\"; _ \"example.com/a\")\nfunc TestLib(t *testing.T) { t.Log(\"value\", \"app\") }\n",
				"lib/go.mod":      "module example.com/lib\ngo 1.23\n",
				"lib/lib.go":      "package lib\n",
			}
		}, "value app"},
		{"two members spell one exact replacement differently", func(root string) map[string]string {
			return map[string]string{
				"go.work":             "go 1.23\n\nuse (\n\t./app\n\t./nested/other\n)\n",
				"app/go.mod":          "module example.com/app\ngo 1.23\nrequire example.com/lib v1.2.3\nreplace example.com/lib v1.2.3 => " + root + "/lib\n",
				"app/app_test.go":     libTest,
				"nested/other/go.mod": "module example.com/other\ngo 1.23\nreplace example.com/lib v1.2.3 => " + root + "/./lib\n",
				"lib/go.mod":          "module example.com/lib\ngo 1.23\n",
				"lib/lib.go":          libSource("lib"),
			}
		}, "conflicting replacements"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			for name, text := range tc.files(root) {
				put(t, root, name, text)
			}
			resolvesAsCheckout(t, root, tc.want)
		})
	}
}

// go mod edit -replace of a path without a version rewrites every line of
// that path (measured: replace M v1.2.3 => ../exact beside replace M =>
// /abs/wild left only the rewritten wildcard). So a member's exact line for
// a module whose wildcard is absolute, and the wildcard beside an absolute
// exact line, must reach the tree's copy as they are, and the tree resolve
// M v1.2.3 as the checkout does.
func TestTreeKeepsEachLineOfAModuleBesideAnAbsoluteReplacement(t *testing.T) {
	env, sums := fileProxy(t)
	for _, tc := range []struct{ name, exact, wildcard, want string }{
		{"a relative exact line beside an absolute wildcard", "../exact", "{root}/wild", "value exact"},
		{"a module-version exact line beside an absolute wildcard", "example.com/fork v1.2.3", "{root}/wild", "value fork"},
		{"an absolute exact line beside a relative wildcard", "{root}/exact", "../wild", "value exact"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			expand := strings.NewReplacer("{root}", root).Replace
			put(t, root, "go.work", "go 1.23\n\nuse ./app\n")
			put(t, root, "app/go.mod", "module example.com/app\ngo 1.23\nrequire example.com/lib v1.2.3\nreplace example.com/lib v1.2.3 => "+expand(tc.exact)+"\nreplace example.com/lib => "+expand(tc.wildcard)+"\n")
			put(t, root, "app/go.sum", sums)
			put(t, root, "app/app_test.go", libTest)
			for _, name := range []string{"exact", "wild"} {
				put(t, root, name+"/go.mod", "module example.com/lib\ngo 1.23\n")
				put(t, root, name+"/lib.go", libSource(name))
			}
			resolvesAsCheckout(t, root, tc.want, env...)
		})
	}
}

// Go joins a member's relative replacement path to the path its use line
// names (makeMainModules in cmd/go/internal/modload): with pk -> deep/real and
// ./pk/mod a member, ../../lib is lib, where from deep/real/mod, where the
// link leads and a scratch tree names the member, it is deep/lib. So the walk
// refuses the member by name. The same member named where it lies resolves
// as the checkout does.
func TestWorkspaceRefusesAMemberUnderALink(t *testing.T) {
	for _, linked := range []bool{true, false} {
		t.Run(map[bool]string{true: "under a link", false: "control: under no link"}[linked], func(t *testing.T) {
			root := t.TempDir()
			use := "./deep/real/mod"
			if linked {
				use = "./pk/mod"
				link(t, root, "pk", "deep/real")
			}
			put(t, root, "go.work", "go 1.23\n\nuse (\n\t./app\n\t"+use+"\n)\n")
			put(t, root, "app/go.mod", "module example.com/app\ngo 1.23\nrequire example.com/lib v0.0.0\n")
			put(t, root, "app/app_test.go", libTest)
			put(t, root, "deep/real/mod/go.mod", "module example.com/other\ngo 1.23\nreplace example.com/lib => ../../lib\n")
			for dir, value := range map[string]string{"lib": "lib", "deep/lib": "deep/lib"} {
				put(t, root, dir+"/go.mod", "module example.com/lib\ngo 1.23\n")
				put(t, root, dir+"/lib.go", libSource(value))
			}
			if !linked {
				resolvesAsCheckout(t, root, "value deep/lib")
				return
			}
			if got := goTestValue(t, root, ""); got != "lib" {
				t.Fatalf("control: the checkout builds with %q, want lib", got)
			}
			w, err := Workspace(t.Context(), root, "app")
			if err == nil {
				tree := treeOf(t, root, w)
				t.Fatalf("a member under a link is not refused; the tree builds with %q where the checkout builds with lib", goTestValue(t, tree, filepath.Join(tree, "go.work")))
			}
			if want := "Go module pk/mod is under the symbolic link pk: Go joins"; !strings.Contains(err.Error(), want) {
				t.Fatalf("a member under a link gives %v, want %q", err, want)
			}
		})
	}
}

// A used directory without a go.mod inside another module is refused, as Go
// refuses it ("cannot load module sub listed in go.work file"), rather than
// read as the enclosing module.
func TestWorkspaceReadsEachPinByItsPath(t *testing.T) {
	root := t.TempDir()
	put(t, root, "go.work", "go 1.23\n\nuse (\n\t./app\n\t./app/sub\n)\n")
	put(t, root, "app/go.mod", "module example.com/app\ngo 1.23\n")
	put(t, root, "app/sub/sub.go", "package sub\n")
	put(t, root, "app/app_test.go", "package app\nimport \"testing\"\nfunc TestLib(t *testing.T) { t.Log(\"value\", \"app\") }\n")
	if got := goTestValue(t, root, ""); !strings.Contains(got, "cannot load module") {
		t.Fatalf("control: go builds the workspace with %q, want it refused", got)
	}
	if w, err := Workspace(t.Context(), root, "app"); err == nil || !strings.Contains(err.Error(), filepath.Join("sub", "go.mod")) {
		t.Fatalf("a used directory without a go.mod gives %v (%v), want it refused for sub/go.mod", w.Directories, err)
	}
}

func TestWorkspaceCopiesImmediateLinkTargets(t *testing.T) {
	f := newFixture(t)
	f.write("app/go.mod", "module example.com/app\ngo 1.23\nreplace example.com/lib => ../linkedlib\n")
	f.write("lib/go.mod", "module example.com/lib\ngo 1.23\n")
	if err := os.Symlink(filepath.Join(f.root, "lib"), filepath.Join(f.root, "choice")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("./choice", filepath.Join(f.root, "linkedlib")); err != nil {
		t.Fatal(err)
	}
	w, err := Workspace(t.Context(), f.root, "app")
	if err != nil {
		t.Fatal(err)
	}
	tree := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tree, "lib"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := w.CopyLinks(tree); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"choice": "lib", "linkedlib": "./choice"} {
		got, err := os.Readlink(filepath.Join(tree, name))
		if err != nil || got != want {
			t.Errorf("copied link %s targets %q (%v), want immediate target %q", name, got, err, want)
		}
	}
}

// A ".." in link text goes up from where the text before it leads, so
// "sub/../lib" with sub -> deep/dir is deep/lib. Discovery must read the module
// the kernel reads, and must record the link it passed through, so a change to
// that link selects the model.
func TestWorkspaceFollowsLinksBeforeDotDot(t *testing.T) {
	f := newFixture(t)
	f.write("app/go.mod", "module example.com/app\ngo 1.23\nreplace example.com/lib => ../linkedlib\n")
	f.write("lib/go.mod", "module example.com/lib\ngo 1.23\n")
	f.write("deep/lib/go.mod", "module example.com/lib\ngo 1.24\n")
	f.write("deep/dir/keep", "")
	link(t, f.root, "sub", "deep/dir")
	link(t, f.root, "linkedlib", "sub/../lib")
	kernel, err := os.ReadFile(filepath.Join(f.root, "linkedlib", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(kernel), "go 1.24") {
		t.Fatalf("kernel control: linkedlib/go.mod is %q, want deep/lib", kernel)
	}
	w, err := Workspace(t.Context(), f.root, "app")
	if err != nil {
		t.Fatal(err)
	}
	if len(w.Directories) != 2 || w.Directories[1] != "deep/lib" {
		t.Errorf("discovery read %v, want deep/lib, the module the kernel reads", w.Directories)
	}
	if !slices.Contains(w.Inputs, "sub") {
		t.Errorf("Inputs are %v, want the passed link sub among them", w.Inputs)
	}
}

// The kernel goes up from deep/dir when it reads "sub/../lib" with
// sub -> deep/dir, so deep/dir is an input of the model, and a copy of the
// workspace needs deep/dir for its copied links to lead to deep/lib.
func TestWorkspaceCopiesDirectoryLeftByDotDot(t *testing.T) {
	f := newFixture(t)
	f.write("app/go.mod", "module example.com/app\ngo 1.23\nreplace example.com/lib => ../linkedlib\n")
	f.write("lib/go.mod", "module example.com/lib\ngo 1.23\n")
	f.write("deep/lib/go.mod", "module example.com/lib\ngo 1.24\n")
	f.write("deep/dir/keep", "")
	link(t, f.root, "sub", "deep/dir")
	link(t, f.root, "linkedlib", "sub/../lib")
	w, err := Workspace(t.Context(), f.root, "app")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(w.Inputs, "deep/dir") {
		t.Errorf("Inputs are %v, want deep/dir, the directory the \"..\" leaves", w.Inputs)
	}
	tree := t.TempDir()
	for _, directory := range w.Directories { // The runner copies each module.
		data, err := os.ReadFile(filepath.Join(f.root, directory, "go.mod"))
		if err != nil {
			t.Fatal(err)
		}
		put(t, tree, filepath.Join(directory, "go.mod"), string(data))
	}
	if err := w.CopyLinks(tree); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(tree, "linkedlib", "go.mod")); err != nil || !strings.Contains(string(data), "go 1.24") {
		t.Errorf("the copy reads linkedlib/go.mod as %q (%v), want deep/lib's", data, err)
	}
	if _, err := w.InTree(t.Context(), tree, nil); err != nil {
		t.Errorf("the copy's workspace cannot be read: %v", err)
	}
}

// The boundary holds for every step of the walk, not for the cleaned text: the
// kernel leaves the repository through "up/../lib" when up points outside it,
// and through relative link text whose ".." goes up past the root. For the
// relative text the ".." step is the only check that stops the walk.
func TestWorkspaceRefusesDotDotThroughOutsideLink(t *testing.T) {
	for _, tc := range []struct {
		name     string
		up, text string // up is the middle link's text, if any; text is linkedlib's
	}{
		{"absolute middle link", "{outside}/inner", "up/../lib"},
		{"relative middle link", "{relative}/inner", "up/../lib"},
		{"relative link text", "", "{relative}/lib"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			outside := t.TempDir()
			relative, err := filepath.Rel(f.root, outside)
			if err != nil || !strings.HasPrefix(relative, "..") {
				t.Fatalf("outside %s is not reached from %s through \"..\": %s (%v)", outside, f.root, relative, err)
			}
			expand := strings.NewReplacer("{outside}", outside, "{relative}", relative).Replace
			put(t, outside, "inner/keep", "")
			put(t, outside, "lib/go.mod", "module example.com/lib\ngo 1.24\n")
			f.write("app/go.mod", "module example.com/app\ngo 1.23\nreplace example.com/lib => ../linkedlib\n")
			f.write("lib/go.mod", "module example.com/lib\ngo 1.23\n")
			if tc.up != "" {
				link(t, f.root, "up", expand(tc.up))
			}
			link(t, f.root, "linkedlib", expand(tc.text))
			kernel, err := filepath.EvalSymlinks(filepath.Join(f.root, "linkedlib"))
			if err != nil {
				t.Fatal(err)
			}
			if Within(f.root, kernel) || !RegularFile(filepath.Join(kernel, "go.mod")) {
				t.Fatalf("kernel control: linkedlib resolves to %s, want a module outside %s", kernel, f.root)
			}
			if _, err := Workspace(t.Context(), f.root, "app"); err == nil || !strings.Contains(err.Error(), "outside the repository") {
				t.Errorf("replacement through linkedlib -> %s not refused: %v", expand(tc.text), err)
			}
		})
	}
}

// A link cycle ends at the kernel's limit of 40 links, with ELOOP, naming the
// link past it.
func TestWorkspaceRefusesLinkCycle(t *testing.T) {
	f := newFixture(t)
	f.write("app/go.mod", "module example.com/app\ngo 1.23\nreplace example.com/lib => ../a\n")
	link(t, f.root, "a", "b")
	link(t, f.root, "b", "a")
	if _, err := os.ReadFile(filepath.Join(f.root, "a", "go.mod")); !errors.Is(err, syscall.ELOOP) {
		t.Fatalf("kernel control: reading a/go.mod gives %v, want ELOOP", err)
	}
	if _, err := Workspace(t.Context(), f.root, "app"); !errors.Is(err, syscall.ELOOP) || !strings.Contains(err.Error(), "symlink a ") {
		t.Errorf("cycle a -> b -> a not refused with ELOOP naming a: %v", err)
	}
}

// An absolute target is read as text against the repository boundary, which
// cleans a ".." in it away from the link it follows. Such a target is refused,
// so no link text is ever read where the kernel would follow a link.
func TestWorkspaceRefusesDotDotInAbsoluteLinkText(t *testing.T) {
	f := newFixture(t)
	root, err := filepath.EvalSymlinks(f.root)
	if err != nil {
		t.Fatal(err)
	}
	f.write("app/go.mod", "module example.com/app\ngo 1.23\nreplace example.com/lib => ../linkedlib\n")
	f.write("lib/go.mod", "module example.com/lib\ngo 1.23\n")
	f.write("deep/lib/go.mod", "module example.com/lib\ngo 1.24\n")
	f.write("deep/dir/keep", "")
	link(t, f.root, "sub", "deep/dir")
	text := root + "/sub/../lib"
	link(t, f.root, "linkedlib", text)
	kernel, err := os.ReadFile(filepath.Join(f.root, "linkedlib", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(kernel), "go 1.24") {
		t.Fatalf("kernel control: linkedlib/go.mod is %q, want deep/lib", kernel)
	}
	_, err = Workspace(t.Context(), f.root, "app")
	if err == nil || !strings.Contains(err.Error(), "linkedlib") || !strings.Contains(err.Error(), text) || !strings.Contains(err.Error(), `".."`) {
		t.Errorf("absolute link text %q not refused by name: %v", text, err)
	}
}

// The kernel reads no component after one that is not a directory: with f a
// file, "f/../lib" gives ENOTDIR where a walk that steps into f and back out
// would read lib.
func TestWorkspaceRefusesNonDirectoryBeforeMoreComponents(t *testing.T) {
	for _, text := range []string{"f/../lib", "lf/../lib"} {
		t.Run(text, func(t *testing.T) {
			f := newFixture(t)
			f.write("app/go.mod", "module example.com/app\ngo 1.23\nreplace example.com/lib => ../linkedlib\n")
			f.write("lib/go.mod", "module example.com/lib\ngo 1.23\n")
			f.write("f", "")
			link(t, f.root, "lf", "f")
			link(t, f.root, "linkedlib", text)
			if _, err := os.ReadFile(filepath.Join(f.root, "linkedlib", "go.mod")); !errors.Is(err, syscall.ENOTDIR) {
				t.Fatalf("kernel control: reading linkedlib/go.mod gives %v, want ENOTDIR", err)
			}
			w, err := Workspace(t.Context(), f.root, "app")
			if !errors.Is(err, syscall.ENOTDIR) || !strings.Contains(err.Error(), "linkedlib: f: ") {
				t.Errorf("linkedlib -> %s read %v (%v), want ENOTDIR naming linkedlib and f", text, w.Directories, err)
			}
		})
	}
}

// Linux follows at most 40 links in one lookup (MAXSYMLINKS), where
// filepath.EvalSymlinks follows 255: a chain of 41 links gives ELOOP.
func TestWorkspaceFollowsAtMostFortyLinks(t *testing.T) {
	for _, n := range []int{40, 41} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			f := newFixture(t)
			f.write("app/go.mod", "module example.com/app\ngo 1.23\nreplace example.com/lib => ../c1\n")
			f.write("lib/go.mod", "module example.com/lib\ngo 1.23\n")
			for i := 1; i <= n; i++ {
				target := fmt.Sprintf("c%d", i+1)
				if i == n {
					target = "lib"
				}
				link(t, f.root, fmt.Sprintf("c%d", i), target)
			}
			_, kernel := os.ReadFile(filepath.Join(f.root, "c1", "go.mod"))
			w, err := Workspace(t.Context(), f.root, "app")
			if n <= 40 {
				if kernel != nil {
					t.Fatalf("kernel control: reading c1/go.mod through %d links gives %v", n, kernel)
				}
				if err != nil || len(w.Directories) != 2 || w.Directories[1] != "lib" {
					t.Errorf("%d links read %v (%v), want lib", n, w.Directories, err)
				}
				return
			}
			if !errors.Is(kernel, syscall.ELOOP) {
				t.Fatalf("kernel control: reading c1/go.mod through %d links gives %v, want ELOOP", n, kernel)
			}
			if !errors.Is(err, syscall.ELOOP) || !strings.Contains(err.Error(), "symlink c41 ") {
				t.Errorf("%d links read %v (%v), want ELOOP naming c41", n, w.Directories, err)
			}
		})
	}
}
