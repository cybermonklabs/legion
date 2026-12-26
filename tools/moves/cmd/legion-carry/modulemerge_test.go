package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/zip"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
)

const moduleMergeID = "20261210120000-root-module"
const moduleMergeManifest = manifest.RegistryDir + "/" + moduleMergeID + "/manifest.json"

const mergeModuleA = `module "example.com/fold"

go 1.24.0

toolchain go1.27.1

require (
	example.com/fold/special v0.0.0
	example.com/outside v1.2.0
	example.com/replaced v1.0.0
	example.com/map-replaced v1.0.0
	example.com/tools v1.0.0
)

replace example.com/fold/special => ./nested
replace example.com/replaced => example.com/fork v1.1.0
replace example.com/unused-local => ../missing

tool example.com/tools/cmd/one
`

const mergeModuleB = `module example.com/fold/special

go 1.25.0

toolchain go1.27.2

require (
	example.com/fold v0.0.0
	example.com/outside v1.9.0
	example.com/tools v1.0.0
)

tool (
	example.com/tools/cmd/one
	example.com/tools/cmd/two
	example.com/fold/special/cmd/local
)
`

type moduleMergeFixture struct {
	dir, base, bin string
	m              manifest.Manifest
	files          map[string]string
	env            []string
}

func newModuleMergeFixture(t *testing.T) moduleMergeFixture {
	t.Helper()
	bin := testrepo.LegionCarry(t, ".")
	proxy := moduleMergeProxy(t)
	env := []string{
		"GOPROXY=" + (&url.URL{Scheme: "file", Path: filepath.ToSlash(proxy)}).String(),
		"GOMODCACHE=" + t.TempDir(),
		"GOSUMDB=off",
		"GONOSUMDB=*",
		"GONOPROXY=none",
		"GOPRIVATE=",
		"GOTOOLCHAIN=local",
		"GOENV=off",
		"GOVCS=*:off",
	}
	decoy := t.TempDir()
	testrepo.Write(t, decoy, map[string]string{
		"go.mod":  "module example.com/decoy\n\ngo 1.27.3\n",
		"go.work": "go 1.27.3\n\nuse .\n",
	})
	env = append(env, "GOWORK="+filepath.Join(decoy, "go.work"))
	t.Cleanup(func() { moduleMergeGo(t, decoy, env, "clean", "-modcache") })
	download := moduleMergeGo(t, decoy, env, "mod", "download", "-json", "example.com/unused@v1.0.0")
	var sums struct{ Sum, GoModSum string }
	if err := json.Unmarshal([]byte(download), &sums); err != nil || sums.Sum == "" || sums.GoModSum == "" {
		t.Fatalf("download stale-sum fixture: %v\n%s", err, download)
	}
	stale := "example.com/unused v1.0.0 " + sums.Sum + "\nexample.com/unused v1.0.0/go.mod " + sums.GoModSum + "\n"
	files := map[string]string{
		"a/go.mod":                   mergeModuleA,
		"a/go.sum":                   stale,
		"a/go.work":                  "folded workspace\n",
		"a/go.work.sum":              stale,
		"a/nested/go.mod":            mergeModuleB,
		"a/nested/go.sum":            stale,
		"a/nested/go.work":           "folded nested workspace\n",
		"a/nested/go.work.sum":       stale,
		"go.work":                    "root workspace\n",
		"go.work.sum":                stale,
		"a/nested/lib/lib.go":        "package lib\n\nimport \"example.com/outside\"\n\nconst Version = outside.Version\n",
		"a/nested/cmd/local/main.go": "package main\n\nimport \"example.com/fold/special/lib\"\n\nfunc main() { println(lib.Version) }\n",
		"BUILD.bazel":                "imports = [\"example.com/fold\", \"example.com/fold/special/lib\", \"example.com/folded\"]\n",
		"unselected.txt":             "example.com/fold/special/lib\n",
		"unfolded/go.mod":            "module example.com/unfolded\n\ngo 1.24.0\n",
		"unfolded/go.sum":            stale,
		"unfolded/go.work":           "unfolded workspace\n",
		"unfolded/go.work.sum":       stale,
		"unfolded/client.go":         "package client\n\nimport \"example.com/fold/special/lib\"\n\nvar Version = lib.Version\n",
		"ignored/poison.go":          "package poison\n\nimport _ \"example.com/never-fetch/poison\"\n",
		"a/a.go": `package a

import (
	"example.com/fold/special/lib"
	"example.com/map-replaced"
	"example.com/outside"
	"example.com/replaced"
)

const Literal = "example.com/fold/special/lib"
var Values = []any{lib.Version, outside.Version, replaced.Value, mapreplaced.Value}
`,
	}
	dir := testrepo.Init(t, files)
	return moduleMergeFixture{
		dir: dir, base: testrepo.Git(t, dir, "rev-parse", "HEAD"), bin: bin, files: files, env: env,
		m: manifest.Manifest{
			ID: moduleMergeID, Kind: manifest.ModuleMerge, Sources: []string{"a", "a/nested"}, Module: "example.com/root",
			Replace: []string{"example.com/map-replaced=example.com/mapfork@v1.0.0"}, Ignore: []string{"ignored"},
			NonGoTargets: []string{"BUILD.bazel"},
			Writes:       []string{"a", "unfolded/client.go", "go.mod", "go.sum", "go.work", "go.work.sum", "BUILD.bazel"},
		},
	}
}

func (f moduleMergeFixture) run(t *testing.T, args ...string) {
	t.Helper()
	if out, err := testrepo.TryCommand(f.command(f.dir, args...)); err != nil {
		t.Fatalf("legion-carry failed:\n%s\n%v", out, err)
	}
}

func (f moduleMergeFixture) command(dir string, args ...string) *exec.Cmd {
	cmd := testrepo.Command(dir, f.bin, args...)
	cmd.Env = append(cmd.Env, f.env...)
	return cmd
}

func (f moduleMergeFixture) useEnvironment(t *testing.T) {
	t.Helper()
	for _, setting := range f.env {
		name, value, _ := strings.Cut(setting, "=")
		t.Setenv(name, value)
	}
}

func (f moduleMergeFixture) mapCommit(t *testing.T) {
	t.Helper()
	testrepo.Commit(t, f.dir, map[string]string{moduleMergeManifest: mapJSON(t, f.m)}, nil, "module merge map")
}

func (f moduleMergeFixture) move(t *testing.T) {
	t.Helper()
	testrepo.Git(t, f.dir, "checkout", "-q", "-b", "move")
	f.mapCommit(t)
	f.run(t, "apply", "-C", f.dir, moduleMergeID)
	testrepo.Commit(t, f.dir, nil, nil, "fold the modules")
}

func mergedModule(t *testing.T, dir string) *modfile.File {
	t.Helper()
	data := testrepo.Read(t, dir, "go.mod")
	f, err := modfile.Parse("go.mod", []byte(data), nil)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestModuleMergeRaisedRequirement(t *testing.T) {
	t.Parallel()
	f := newModuleMergeFixture(t)
	f.move(t)
	base := mergedModule(t, f.dir)
	requireModuleVersion(t, base, "example.com/outside", "v1.9.0")
	testrepo.Git(t, f.dir, "checkout", "-q", "-b", "branch", f.base)
	testrepo.Commit(t, f.dir, map[string]string{"a/go.mod": strings.Replace(mergeModuleA, "v1.2.0", "v1.10.0", 1)}, nil, "raise outside dependency while requiring folded module")
	f.run(t, "-C", f.dir, "move")
	root := mergedModule(t, f.dir)
	if root.Module == nil || root.Module.Mod.Path != "example.com/root" {
		t.Fatalf("root module = %+v, want example.com/root", root.Module)
	}
	requireModuleVersion(t, root, "example.com/outside", "v1.10.0")
	for _, req := range root.Require {
		if req.Mod.Path == "example.com/fold" || req.Mod.Path == "example.com/fold/special" {
			t.Fatalf("folded module remains required: %+v", req.Mod)
		}
	}
	if root.Go == nil || root.Go.Version != "1.25.0" || root.Toolchain == nil || root.Toolchain.Name != "go1.27.2" {
		t.Fatalf("highest folded versions lost: go %+v, toolchain %+v", root.Go, root.Toolchain)
	}
	gotReplaces := map[string]string{}
	for _, rep := range root.Replace {
		gotReplaces[rep.Old.Path] = rep.New.Path + "@" + rep.New.Version
	}
	wantReplaces := map[string]string{"example.com/replaced": "example.com/fork@v1.1.0", "example.com/map-replaced": "example.com/mapfork@v1.0.0"}
	if !maps.Equal(gotReplaces, wantReplaces) {
		t.Fatalf("replacements = %v, want %v (no local directories)", gotReplaces, wantReplaces)
	}
	if len(root.Ignore) != 1 || root.Ignore[0].Path != "ignored" {
		t.Fatalf("map ignore missing: %+v", root.Ignore)
	}
	t.Run("map settles folded replacement conflict", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct{ name, folded, replace, wantOld string }{
			{"module", "example.com/map-replaced", "example.com/map-replaced=example.com/mapfork@v1.0.0", "example.com/map-replaced"},
			{"every version", "example.com/map-replaced v1.0.0", "example.com/map-replaced=example.com/mapfork@v1.0.0", "example.com/map-replaced"},
			{"one version", "example.com/map-replaced v1.0.0", "example.com/map-replaced@v1.0.0=example.com/mapfork@v1.0.0", "example.com/map-replaced@v1.0.0"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				files := maps.Clone(f.files)
				files["a/go.mod"] = mergeModuleA + "replace " + tc.folded + " => example.com/fork v1.1.0\n"
				files["a/nested/go.mod"] = mergeModuleB + "replace " + tc.folded + " => example.com/outside v1.9.0\n"
				m := f.m
				m.Replace = []string{tc.replace}
				files[moduleMergeManifest] = mapJSON(t, m)
				c := f
				c.dir = testrepo.Init(t, files)
				c.run(t, "apply", "-C", c.dir, moduleMergeID)
				got := map[string]string{}
				for _, rep := range mergedModule(t, c.dir).Replace {
					got[rep.Old.String()] = rep.New.String()
				}
				want := map[string]string{"example.com/replaced": "example.com/fork@v1.1.0", tc.wantOld: "example.com/mapfork@v1.0.0"}
				if !maps.Equal(got, want) {
					t.Fatalf("replacements = %v, want %v", got, want)
				}
				moduleMergeGo(t, c.dir, slices.Concat(c.env, []string{"GOPROXY=off"}), "build", "./a")
			})
		}
	})
	moduleMergeGo(t, f.dir, slices.Concat(f.env, []string{"GOPROXY=off"}), "build", "./a")
}

func requireModuleVersion(t *testing.T, f *modfile.File, path, version string) {
	t.Helper()
	for _, req := range f.Require {
		if req.Mod.Path == path && req.Mod.Version == version {
			return
		}
	}
	t.Fatalf("root go.mod does not require %s@%s: %+v", path, version, f.Require)
}

func TestModuleMergeSourceReplacement(t *testing.T) {
	for _, tc := range []struct {
		name, origin, input, wantValue string
		replica                        string
		fixture                        string
	}{
		{name: "older owner-only update", origin: "v1.55.1-legion.18", input: "v1.55.1-legion.19", wantValue: "19"},
		{name: "current owner-only update", origin: "v1.55.1-legion.28", input: "v1.55.1-legion.29", wantValue: "29"},
		{name: "compatible owner and copy update", origin: "v1.55.1-legion.18", input: "v1.55.1-legion.19", replica: "v1.55.1-legion.19", wantValue: "19"},
		{name: "fixture updated compatibly", origin: "v1.55.1-legion.18", input: "v1.55.1-legion.19", fixture: "v1.55.1-legion.19", wantValue: "19"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newModuleMergeFixture(t)
			owner := strings.Replace(mergeModuleA, "example.com/fork v1.1.0", "example.com/fork "+tc.origin, 1)
			f.useEnvironment(t)
			f.base = testrepo.Commit(t, f.dir, map[string]string{
				"go.work":         "go 1.27.3\n\nuse (\n ./a\n ./a/nested\n ./a/alerts/check\n ./unfolded\n)\n",
				"a/go.mod":        owner,
				"a/nested/go.mod": mergeModuleB + "replace example.com/replaced => example.com/fork " + tc.origin + "\n",
				"a/alerts/check/go.mod": `module example.com/alerts/check

go 1.24.0

require example.com/replaced v1.0.0

replace example.com/replaced => example.com/fork v1.55.1-legion.17
`,
				"a/alerts/check/check.go": "package check\n\nimport \"example.com/replaced\"\n\nconst Value = replaced.Value\n",
				"a/cmd/replacement/main.go": `package main

import (
	"fmt"

	"example.com/replaced"
)

func main() { fmt.Print(replaced.Value) }
`,
			}, nil, "record coherent owner and replica with stale fixture")
			origin := testrepo.Git(t, f.dir, "rev-parse", f.base+"^{tree}")
			f.m.Sources = slices.Concat(f.m.Sources, []string{"a/alerts/check"})
			f.m.ReplacementSources = moduleSourcePolicy()
			mapping := mapJSON(t, f.m)
			testrepo.Git(t, f.dir, "checkout", "-q", "-b", "move")
			testrepo.Commit(t, f.dir, map[string]string{moduleMergeManifest: mapping}, nil, "module source merge map")
			f.run(t, "apply", "-C", f.dir, "--source-origin", origin, moduleMergeID)
			old := module.Version{Path: "example.com/replaced"}
			requireModuleReplacement(t, mergedModule(t, f.dir), old, module.Version{Path: "example.com/fork", Version: tc.origin})
			testrepo.Commit(t, f.dir, nil, nil, "fold the modules")

			testrepo.Git(t, f.dir, "checkout", "-q", "-b", "branch", f.base)
			changes := map[string]string{
				"a/go.mod":          strings.Replace(owner, "example.com/fork "+tc.origin, "example.com/fork "+tc.input, 1),
				moduleMergeManifest: mapping,
			}
			if tc.replica != "" {
				changes["a/nested/go.mod"] = mergeModuleB + "replace example.com/replaced => example.com/fork " + tc.replica + "\n"
			}
			if tc.fixture != "" {
				changes["a/alerts/check/go.mod"] = "module example.com/alerts/check\n\ngo 1.24.0\n\nrequire example.com/replaced v1.0.0\n\nreplace example.com/replaced => example.com/fork " + tc.fixture + "\n"
			}
			head := testrepo.Commit(t, f.dir, changes, nil, "update source replacements")
			r, err := gitx.Open(testrepo.Context(t.Context()), f.dir)
			if err != nil {
				t.Fatal(err)
			}
			loaded, err := manifest.Read(testrepo.Context(t.Context()), r, head, moduleMergeID)
			if err != nil {
				t.Fatal(err)
			}
			provenanceTree, origins, err := transform.ApplyWithOrigins(testrepo.Context(t.Context()), r, head, loaded.Manifest, transform.ImporterEligibility(""), transform.SourceInput{Origin: origin})
			if err != nil {
				t.Fatal(err)
			}
			if origins.Source == nil || origins.Source.OriginTree != origin || origins.Source.InputTree != testrepo.Git(t, f.dir, "rev-parse", head+"^{tree}") {
				t.Fatalf("provenance source binding = %+v", origins.Source)
			}
			f.run(t, "-C", f.dir, "move")
			requireModuleReplacement(t, mergedModule(t, f.dir), old, module.Version{Path: "example.com/fork", Version: tc.input})
			if status := testrepo.Git(t, f.dir, "status", "--porcelain"); status != "" {
				t.Fatalf("clean owner update leaves checkout changes: %s", status)
			}
			carried := testrepo.Git(t, f.dir, "rev-parse", "HEAD^{tree}")
			probe := filepath.Join(t.TempDir(), "replacement")
			moduleMergeGo(t, f.dir, slices.Concat(f.env, []string{"GOPROXY=off"}), "build", "-o", probe, "./a/cmd/replacement")
			if out, err := testrepo.Try(f.dir, probe); err != nil || out != tc.wantValue {
				t.Fatalf("built replacement value = %q, want %q: %v", out, tc.wantValue, err)
			}

			testrepo.Git(t, f.dir, "checkout", "-q", "-b", "replay", head)
			f.run(t, "apply", "-C", f.dir, "--source-origin", origin, moduleMergeID)
			if replayed := testrepo.Git(t, f.dir, "write-tree"); replayed != carried {
				t.Fatalf("direct replay tree %s differs from clean carry tree %s for origin %s", replayed, carried, origin)
			}
			if provenanceTree != carried {
				t.Fatalf("origin-aware tree %s differs from clean carry %s", provenanceTree, carried)
			}
		})
	}
}

func requireModuleReplacement(t *testing.T, f *modfile.File, old, target module.Version) {
	t.Helper()
	count := 0
	for _, rep := range f.Replace {
		if rep.Old.Path != old.Path {
			continue
		}
		count++
		if rep.Old != old || rep.New != target {
			t.Fatalf("replacement = %s => %s, want %s => %s", rep.Old, rep.New, old, target)
		}
	}
	if count != 1 {
		t.Fatalf("replacement count for %s = %d, want 1", old.Path, count)
	}
}

func moduleSourcePolicy() []manifest.ReplacementSources {
	return []manifest.ReplacementSources{{
		Old:   manifest.ModuleVersion{Path: "example.com/replaced"},
		Owner: "a/go.mod", Replicas: []string{"a/nested/go.mod"},
		Stale: []manifest.StaleReplacement{{Source: "a/alerts/check/go.mod", Target: manifest.ModuleVersion{Path: "example.com/fork", Version: "v1.55.1-legion.17"}}},
	}}
}

func TestModuleMergeTidy(t *testing.T) {
	t.Parallel()
	f := newModuleMergeFixture(t)
	f.mapCommit(t)
	goEnv := filepath.Join(t.TempDir(), "env")
	redirect := filepath.Join(t.TempDir(), "redirect.mod")
	const redirected = "module example.com/redirect\n\ngo 1.27.3\n"
	if err := os.WriteFile(redirect, []byte(redirected), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(goEnv, []byte("GOFLAGS=-modfile="+redirect+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := f.command(f.dir, "apply", "-C", f.dir, moduleMergeID)
	cmd.Env = append(cmd.Env, "GOENV="+goEnv)
	out, err := testrepo.TryCommand(cmd)
	if got, readErr := os.ReadFile(redirect); readErr != nil || string(got) != redirected {
		t.Errorf("the fold followed the go env file's -modfile to %s: %v\n%s", redirect, readErr, got)
	}
	if err != nil {
		t.Fatalf("legion-carry failed:\n%s\n%v", out, err)
	}
	before := map[string]string{"go.mod": testrepo.Read(t, f.dir, "go.mod"), "go.sum": testrepo.Read(t, f.dir, "go.sum")}
	moduleMergeGo(t, f.dir, f.env, "mod", "tidy")
	for name, want := range before {
		if got := testrepo.Read(t, f.dir, name); got != want {
			t.Errorf("second tidy changes %s:\nbefore:\n%s\nafter:\n%s", name, want, got)
		}
	}
	for _, root := range []string{"", "a/", "a/nested/"} {
		for _, name := range []string{"go.mod", "go.sum", "go.work", "go.work.sum"} {
			if root == "" && (name == "go.mod" || name == "go.sum") {
				continue
			}
			if _, err := os.Lstat(filepath.Join(f.dir, root+name)); !os.IsNotExist(err) {
				t.Errorf("folded/workspace file %s still exists or cannot be checked: %v", root+name, err)
			}
		}
	}
	for _, name := range []string{"go.mod", "go.sum", "go.work", "go.work.sum"} {
		p := "unfolded/" + name
		if got := testrepo.Read(t, f.dir, p); got != f.files[p] {
			t.Errorf("unfolded module file %s changed", p)
		}
	}
	t.Run("repeat application", func(t *testing.T) {
		testrepo.Commit(t, f.dir, nil, nil, "folded")
		before := testrepo.Git(t, f.dir, "rev-parse", "HEAD^{tree}")
		f.run(t, "apply", "-C", f.dir, moduleMergeID)
		if after := testrepo.Git(t, f.dir, "write-tree"); after != before {
			t.Fatalf("repeat application changes tree %s to %s", before, after)
		}
	})
}

func TestModuleMergeTools(t *testing.T) {
	t.Parallel()
	f := newModuleMergeFixture(t)
	f.move(t)
	testrepo.Git(t, f.dir, "checkout", "-q", "-b", "branch", f.base)
	moduleMergeGo(t, f.dir, f.env, "mod", "edit", "-tool=example.com/tools/cmd/branch", "a/nested/go.mod")
	testrepo.Commit(t, f.dir, nil, nil, "branch adds a tool")
	f.run(t, "-C", f.dir, "move")
	var got []string
	for _, tool := range mergedModule(t, f.dir).Tool {
		got = append(got, tool.Path)
	}
	want := []string{"example.com/root/a/nested/cmd/local", "example.com/tools/cmd/branch", "example.com/tools/cmd/one", "example.com/tools/cmd/two"}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("folded tool union = %v, want %v", got, want)
	}
	offline := slices.Concat(f.env, []string{"GOPROXY=off"})
	for i, tool := range got {
		moduleMergeGo(t, f.dir, offline, "build", "-o", filepath.Join(t.TempDir(), fmt.Sprintf("tool-%d", i)), tool)
	}
}

func TestModuleMergeImports(t *testing.T) {
	t.Parallel()
	f := newModuleMergeFixture(t)
	f.mapCommit(t)
	f.run(t, "apply", "-C", f.dir, moduleMergeID)
	for _, p := range []string{"a/a.go", "a/nested/cmd/local/main.go", "unfolded/client.go"} {
		src := testrepo.Read(t, f.dir, p)
		testrepo.Contains(t, p, src, `"example.com/root/a/nested/lib"`)
		if strings.Contains(src, "import \"example.com/fold/") {
			t.Fatalf("%s keeps old import:\n%s", p, src)
		}
	}
	testrepo.Contains(t, "ordinary string", testrepo.Read(t, f.dir, "a/a.go"), `const Literal = "example.com/fold/special/lib"`)
	if got := testrepo.Read(t, f.dir, "BUILD.bazel"); got != "imports = [\"example.com/root/a\", \"example.com/root/a/nested/lib\", \"example.com/folded\"]\n" {
		t.Fatalf("selected non-Go references = %s", got)
	}
	if got := testrepo.Read(t, f.dir, "unselected.txt"); got != f.files["unselected.txt"] {
		t.Fatalf("unselected text changed: %s", got)
	}
	t.Run("module path with no dot", func(t *testing.T) {
		t.Parallel()
		const build = `go_library(
    name = "census",
    srcs = ["census.go"],
    importpath = "%[1]s",
    visibility = ["//tools/quality/internal/census:__pkg__"],
    deps = [":census", "//tools/quality/internal/census:all_files"],
)

go_library(name = "x", importpath = "%[1]s/internal/x")

go_test(name = "census_test", embed = [":census"], importpath="%[1]s")

go_test(name = "quoted_test", importpath='%[1]s/internal/x')

go_library(
    name = "quality_census",
    importpath = "github.com/cybermonklabs/legion/tools/quality/internal/census",
    data = ["//e2e:__tests__/census-scripts.test.ts"],
    go_importpath = "census",
)

# e2e/__tests__/census-scripts.test.ts runs the census's scripts group.
`
		const docs = "Package %s holds the version; the census module keeps its name.\n"
		files := maps.Clone(f.files)
		files["scripts/nats-census/go.mod"] = "module census\n\ngo 1.24.0\n"
		files["scripts/nats-census/census.go"] = "package census\n\nimport \"census/internal/x\"\n\nconst Name = \"census\"\n\nvar X = x.X\n"
		files["scripts/nats-census/internal/x/x.go"] = "package x\n\nconst X = 1\n"
		files["scripts/nats-census/BUILD.bazel"] = fmt.Sprintf(build, "census")
		files["docs/modules.md"] = fmt.Sprintf(docs, "example.com/fold/special/lib")
		m := f.m
		m.Sources = slices.Concat(f.m.Sources, []string{"scripts/nats-census"})
		m.NonGoTargets = slices.Concat(f.m.NonGoTargets, []string{"scripts/nats-census/BUILD.bazel", "docs"})
		m.Writes = slices.Concat(f.m.Writes, []string{"scripts/nats-census", "docs"})
		files[moduleMergeManifest] = mapJSON(t, m)
		c := f
		c.dir = testrepo.Init(t, files)
		c.run(t, "apply", "-C", c.dir, moduleMergeID)
		if got, want := testrepo.Read(t, c.dir, "scripts/nats-census/BUILD.bazel"), fmt.Sprintf(build, "example.com/root/scripts/nats-census"); got != want {
			t.Fatalf("non-Go references to the dotless module:\ngot:\n%s\nwant:\n%s", got, want)
		}
		if got, want := testrepo.Read(t, c.dir, "docs/modules.md"), fmt.Sprintf(docs, "example.com/root/a/nested/lib"); got != want {
			t.Fatalf("unquoted dotted reference = %q, want %q", got, want)
		}
		census := testrepo.Read(t, c.dir, "scripts/nats-census/census.go")
		testrepo.Contains(t, "dotless import", census, `import "example.com/root/scripts/nats-census/internal/x"`)
		testrepo.Contains(t, "dotless ordinary string", census, `const Name = "census"`)
	})
	t.Run("refusals leave checkout untouched", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name, want string
			change     func(*manifest.Manifest, map[string]string)
		}{
			{"missing module", "module", func(m *manifest.Manifest, _ map[string]string) { m.Module = "" }},
			{"destinations", "destinations", func(m *manifest.Manifest, _ map[string]string) { m.Destinations = []string{"root"} }},
			{"invalid module", "module", func(m *manifest.Manifest, _ map[string]string) { m.Module = "bad path" }},
			{"other kind", "module_merge", func(m *manifest.Manifest, _ map[string]string) { m.Kind = manifest.FileRename }},
			{"invalid replacement dialect", "-replace", func(m *manifest.Manifest, _ map[string]string) { m.Replace = []string{"not-a-replacement"} }},
			{"unrelated root module", "occupied-destination", func(_ *manifest.Manifest, files map[string]string) {
				files["go.mod"] = "module example.com/unrelated\n\ngo 1.27.3\n"
			}},
			{"malformed source module", "a/go.mod", func(_ *manifest.Manifest, files map[string]string) { files["a/go.mod"] = "module \"unterminated\n" }},
			{"tidy diagnostics", "example.com/missing/pkg", func(_ *manifest.Manifest, files map[string]string) {
				files["a/missing.go"] = "package a\n\nimport _ \"example.com/missing/pkg\"\n"
			}},
			{"unresolved replacement conflict", "conflicting replacements for example.com/replaced", func(_ *manifest.Manifest, files map[string]string) {
				files["a/nested/go.mod"] = mergeModuleB + "replace example.com/replaced => example.com/outside v1.9.0\n"
			}},
			{"one-version map replacement leaves module conflict", "conflicting replacements for example.com/map-replaced", func(m *manifest.Manifest, files map[string]string) {
				files["a/go.mod"] = mergeModuleA + "replace example.com/map-replaced => example.com/fork v1.1.0\n"
				files["a/nested/go.mod"] = mergeModuleB + "replace example.com/map-replaced => example.com/outside v1.9.0\n"
				m.Replace = []string{"example.com/map-replaced@v1.0.0=example.com/mapfork@v1.0.0"}
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				files := maps.Clone(f.files)
				m := f.m
				tc.change(&m, files)
				files[moduleMergeManifest] = mapJSON(t, m)
				dir := testrepo.Init(t, files)
				before := testrepo.Git(t, dir, "rev-parse", "HEAD")
				out, err := testrepo.TryCommand(f.command(dir, "apply", "-C", dir, moduleMergeID))
				if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "exit status 1") {
					t.Fatalf("expected refusal/failure containing %q, got %v\n%s", tc.want, err, out)
				}
				if after := testrepo.Git(t, dir, "rev-parse", "HEAD"); after != before {
					t.Fatalf("refusal moves HEAD from %s to %s", before, after)
				}
				if status := testrepo.Git(t, dir, "status", "--porcelain"); status != "" {
					t.Fatalf("refusal writes checkout: %s", status)
				}
			})
		}
	})
}

func moduleMergeGo(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(append(cmd.Environ(), env...), "GOWORK=off", "GOFLAGS=", "GO111MODULE=on")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func moduleMergeProxy(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("testdata/modulemerge/proxy.json")
	if err != nil {
		t.Fatal(err)
	}
	var modules []struct {
		Path, Version string
		Files         map[string]string
	}
	if err := json.Unmarshal(data, &modules); err != nil {
		t.Fatal(err)
	}
	proxy := t.TempDir()
	versions := map[string][]string{}
	for _, mod := range modules {
		source := t.TempDir()
		testrepo.Write(t, source, mod.Files)
		escaped, err := module.EscapePath(mod.Path)
		if err != nil {
			t.Fatal(err)
		}
		v, err := module.EscapeVersion(mod.Version)
		if err != nil {
			t.Fatal(err)
		}
		prefix := escaped + "/@v/" + v
		testrepo.Write(t, proxy, map[string]string{
			prefix + ".mod":  mod.Files["go.mod"],
			prefix + ".info": fmt.Sprintf("{\"Version\":%q,\"Time\":\"2026-01-01T00:00:00Z\"}\n", mod.Version),
		})
		file, err := os.Create(filepath.Join(proxy, filepath.FromSlash(prefix+".zip")))
		if err != nil {
			t.Fatal(err)
		}
		zipErr := zip.CreateFromDir(file, module.Version{Path: mod.Path, Version: mod.Version}, source)
		closeErr := file.Close()
		if zipErr != nil || closeErr != nil {
			t.Fatalf("proxy zip %s@%s: %v, close: %v", mod.Path, mod.Version, zipErr, closeErr)
		}
		versions[escaped] = append(versions[escaped], mod.Version)
	}
	for p, versions := range versions {
		testrepo.Write(t, proxy, map[string]string{p + "/@v/list": strings.Join(versions, "\n") + "\n"})
	}
	return proxy
}
