package envoyload

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type buildCall struct {
	Dir  string
	Args []string
}

func writeBuildTestFile(t *testing.T, name string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// One commit at one set of build settings is one program: the directory its checkout lies in leaves
// no trace in the binary, so two runs of the commit record the same binary_sha256.
func TestOneCommitBuildsTheSameBinaryInAnyDirectory(t *testing.T) {
	t.Parallel()
	environment := append(os.Environ(), "GOWORK=off", "GOENV=off", "GOFLAGS=", "GOTOOLCHAIN=local", "CGO_ENABLED=0")
	run := func(_ context.Context, dir string, args ...string) error {
		switch {
		case slices.Equal(args[:min(3, len(args))], []string{"git", "worktree", "add"}):
			module := filepath.Join(args[4], "packages", "envoy")
			writeBuildTestFile(t, filepath.Join(module, "go.mod"), []byte("module example.test/envoy\n\ngo 1.27\n"))
			writeBuildTestFile(t, filepath.Join(module, "cmd", "listener", "main.go"), []byte("package main\n\nfunc main() {}\n"))
		case args[0] == "go":
			profileControlCommand(t, dir, environment, args[0], args[1:]...)
		}
		return nil
	}
	var hashes []string
	for range 2 {
		result, err := BuildProgram(t.Context(), BuildSpec{Program: programListener, Commit: testHarnessCommit}, filepath.Join(t.TempDir(), "listener"),
			nil, GitBuild{Repo: t.TempDir(), WorkDir: t.TempDir(), Run: run}.Build)
		if err != nil || result.BinarySHA256 == nil {
			t.Fatalf("the build is %+v (%v), want a recorded binary", result, err)
		}
		hashes = append(hashes, *result.BinarySHA256)
	}
	if hashes[0] != hashes[1] {
		t.Errorf("one commit built in two directories has the hashes %q, want one", hashes)
	}
}

func TestABuildKeepsItsCommitAndControlsWhateverItsGeneratorWrites(t *testing.T) {
	t.Parallel()
	repo := newBaselineRepo(t)
	module := filepath.Join(repo.dir, "packages", "envoy")
	writeBuildTestFile(t, filepath.Join(repo.dir, ".gitignore"), []byte("generated.go\n"))
	writeBuildTestFile(t, filepath.Join(module, "go.mod"), []byte("module example.test/envoy\n\ngo 1.27\n"))
	writeBuildTestFile(t, filepath.Join(module, "cmd", "listener", "main.go"), []byte("package main\n\nimport \"example.test/envoy/internal/window\"\nvar buildFlag = \"unset\"\nvar buildLabel = \"unset\"\nfunc main() { print(tracked, \" \", generated, \" \", buildFlag, \" \", buildLabel, \" \", window.Value()) }\n"))
	writeBuildTestFile(t, filepath.Join(module, "cmd", "listener", "tracked.go"), []byte("package main\nconst tracked = \"committed\"\n"))
	writeBuildTestFile(t, filepath.Join(module, "internal", "window", "window.go"), []byte("package window\n\nvar maxWindowBuild = \"unset\"\nfunc Value() string { return maxWindowBuild }\n"))
	writeBuildTestFile(t, filepath.Join(module, "cmd", "envoy-probe", "main.go"), []byte("package main\n\nimport \"example.test/envoy/internal/window\"\nvar buildFlag = \"unset\"\nvar buildLabel = \"unset\"\nfunc main() { print(\"probe \", buildFlag, \" \", buildLabel, \" \", window.Value()) }\n"))
	commit := repo.commit("the program")
	control := filepath.Join(t.TempDir(), "control.patch")
	writeBuildTestFile(t, control, []byte(`--- a/packages/envoy/cmd/listener/tracked.go
+++ b/packages/envoy/cmd/listener/tracked.go
@@ -1,2 +1,2 @@
 package main
-const tracked = "committed"
+const tracked = "controlled"
`))
	environment := append(gitFixtureEnv(), "GIT_CONFIG_COUNT=0", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GOWORK=off", "GOENV=off", "GOFLAGS=", "GOTOOLCHAIN=local", "CGO_ENABLED=0")
	for _, row := range []struct {
		name, program     string
		controls          []string
		printed, modified string
	}{
		{"the commit alone", programListener, nil, "committed generated flag linked cross", "false"},
		{"a control", programListener, []string{control}, "controlled generated flag linked cross", "true"},
		{"the probe entry point", programProbe, nil, "probe flag linked cross", "false"},
	} {
		t.Run(row.name, func(t *testing.T) {
			run := func(_ context.Context, dir string, args ...string) error {
				switch {
				case slices.Equal(args, []string{"bun", "run", "gen:go"}):
					listener := filepath.Join(dir, "..", "envoy", "cmd", "listener")
					writeBuildTestFile(t, filepath.Join(listener, "tracked.go"), []byte("package main\nconst tracked = \"drifted\"\n"))
					writeBuildTestFile(t, filepath.Join(listener, "generated.go"), []byte("//go:build buildfixture\n\npackage main\nconst generated = \"generated\"\n"))
				case args[0] != "bun":
					profileControlCommand(t, dir, environment, args[0], args[1:]...)
				}
				return nil
			}
			builder := GitBuild{Repo: repo.dir, WorkDir: t.TempDir(), Run: run}
			out := filepath.Join(t.TempDir(), row.program)
			if err := builder.Build(t.Context(), BuildSpec{
				Program: row.program, Commit: commit, Controls: row.controls,
				Tags: []string{"buildfixture"}, LDFlags: []string{"-X main.buildLabel=linked"},
				Flags: map[string]string{"buildFlag": "flag", "maxWindowBuild": "cross"},
			}, out); err != nil {
				t.Fatal(err)
			}
			if printed := string(profileControlCommand(t, filepath.Dir(out), environment, out)); printed != row.printed {
				t.Errorf("the built program prints %q, want %q", printed, row.printed)
			}
			info, err := buildinfo.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			settings := map[string]string{}
			for _, setting := range info.Settings {
				settings[setting.Key] = setting.Value
			}
			if settings["vcs.revision"] != commit || settings["vcs.modified"] != row.modified {
				t.Errorf("the binary records revision %q, modified %q, want revision %q, modified %q",
					settings["vcs.revision"], settings["vcs.modified"], commit, row.modified)
			}
		})
	}
}

func TestABuildIsFetchedByDigestOrBuiltFromItsCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	digest := "registry.example/envoy@sha256:" + strings.Repeat("ab", 32)
	commit := strings.Repeat("c0", 20)
	binary := []byte("the program's binary")
	sum := sha256.Sum256(binary)
	binarySHA := hex.EncodeToString(sum[:])
	noFetch := func(t *testing.T) DigestFetcher {
		return func(context.Context, string, string, string) error {
			t.Error("a digest was fetched")
			return nil
		}
	}
	noBuild := func(t *testing.T) CommitBuilder {
		return func(context.Context, BuildSpec, string) error {
			t.Error("a commit was built")
			return nil
		}
	}

	t.Run("by digest", func(t *testing.T) {
		t.Parallel()
		var calls []buildCall
		fetch := CraneExport{TempDir: t.TempDir(), Run: func(_ context.Context, dir string, args ...string) error {
			calls = append(calls, buildCall{dir, slices.Clone(args)})
			f, err := os.Create(args[len(args)-1])
			if err != nil {
				return err
			}
			tw := tar.NewWriter(f)
			for name, data := range map[string][]byte{"usr/local/bin/envoy-dispatch": []byte("another program"), "./usr/local/bin/envoy-listener": binary} {
				if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
					return err
				}
				if _, err := tw.Write(data); err != nil {
					return err
				}
			}
			return errors.Join(tw.Close(), f.Close())
		}}
		out := filepath.Join(t.TempDir(), "listener")
		r, err := BuildProgram(ctx, BuildSpec{Program: "listener", Digest: digest, BeforeCounters: true}, out, fetch.Fetch, noBuild(t))
		if err != nil {
			t.Fatal(err)
		}
		if len(calls) != 1 {
			t.Fatalf("calls %q, want one crane export", calls)
		}
		want := []string{"go", "run", cranePackage, "export", digest, filepath.Join(calls[0].Dir, "image.tar")}
		if !slices.Equal(calls[0].Args, want) {
			t.Errorf("crane ran %q, want %q", calls[0].Args, want)
		}
		if got, err := os.ReadFile(out); err != nil || string(got) != string(binary) {
			t.Errorf("out holds %q (%v), want the image's envoy-listener", got, err)
		}
		if r.Requested != (BuildRequest{Kind: "digest", Value: digest}) || r.Digest == nil || *r.Digest != digest || r.Commit != nil ||
			r.BinarySHA256 == nil || *r.BinarySHA256 != binarySHA || r.Error != nil || !r.BeforeCounters ||
			r.RelayLogSetting == nil || *r.RelayLogSetting != DefaultRelayLogSetting ||
			r.Tags == nil || r.LDFlags == nil || r.Flags == nil || r.Controls == nil || r.Settings == nil {
			t.Errorf("result %+v", r)
		}
	})

	for _, row := range []struct {
		name string
		spec BuildSpec
	}{
		{"from its commit", BuildSpec{
			Program: "listener",
			Tags:    []string{"envoyharnessfault", "envoy_observation_test"},
			LDFlags: []string{"-s", "-w"},
			Flags:   map[string]string{"presenceIntervalBuild": "1s", "maxWindowBuild": "2s"},
		}},
		{"the probe from cmd/envoy-probe", BuildSpec{
			Program: "probe",
			Tags:    []string{"envoy_observation_test"},
			Flags:   map[string]string{"presenceIntervalBuild": "3s", "heartbeatBuild": "4s"},
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			repo, work, patches := t.TempDir(), t.TempDir(), t.TempDir()
			var controls []string
			var refs []PatchRef
			for _, name := range []string{"a.patch", "b.patch"} {
				c, patch := filepath.Join(patches, name), []byte("patch "+name+"\n")
				writeBuildTestFile(t, c, patch)
				s := sha256.Sum256(patch)
				controls = append(controls, c)
				refs = append(refs, PatchRef{Path: c, SHA256: hex.EncodeToString(s[:])})
			}
			run := func(_ context.Context, _ string, args ...string) error {
				switch {
				case len(args) > 4 && args[1] == "worktree" && args[2] == "add":
					module := filepath.Join(args[4], "packages", "envoy")
					writeBuildTestFile(t, filepath.Join(module, "go.mod"), []byte("module example.test/envoy\n\ngo 1.27\n"))
					writeBuildTestFile(t, filepath.Join(module, "internal", "window", "window.go"), []byte("package window\n\nvar maxWindowBuild = \"30s\"\n"))
					writeBuildTestFile(t, filepath.Join(module, "cmd", "listener", "main.go"), []byte("package main\n\nvar presenceIntervalBuild string\n\nfunc main() {}\n"))
					writeBuildTestFile(t, filepath.Join(module, "cmd", "dispatch", "main.go"), []byte("package main\n\nvar presenceIntervalBuild string\n\nfunc main() {}\n"))
					writeBuildTestFile(t, filepath.Join(module, "cmd", "envoy-probe", "main.go"), []byte("package main\n\nvar presenceIntervalBuild string\n\nfunc main() {}\n"))
					writeBuildTestFile(t, filepath.Join(module, "cmd", "envoy-probe", "probe", "probe.go"), []byte("package probe\n\nvar heartbeatBuild = \"\"\n"))
				case args[0] == "go":
					writeBuildTestFile(t, args[slices.Index(args, "-o")+1], binary)
				}
				return nil
			}
			spec := row.spec
			spec.Commit, spec.Controls, spec.Settings = commit, controls, map[string]string{"ENVOY_EXAMPLE": "on"}
			out := filepath.Join(t.TempDir(), spec.Program)
			r, err := BuildProgram(ctx, spec, out, noFetch(t), GitBuild{Repo: repo, WorkDir: work, Run: run}.Build)
			if err != nil {
				t.Fatal(err)
			}
			if r.Error != nil {
				t.Fatalf("build error: %s", *r.Error)
			}
			if r.Program != spec.Program || r.Requested != (BuildRequest{Kind: "commit", Value: commit}) || r.Commit == nil || *r.Commit != commit || r.Digest != nil ||
				!reflect.DeepEqual(r.Tags, spec.Tags) || !reflect.DeepEqual(r.Controls, refs) || r.BinarySHA256 == nil || *r.BinarySHA256 != binarySHA ||
				!reflect.DeepEqual(r.Settings, spec.Settings) || !reflect.DeepEqual(r.Flags, spec.Flags) {
				t.Errorf("result %+v", r)
			}
		})
	}

	t.Run("a failed fetch is recorded", func(t *testing.T) {
		t.Parallel()
		fail := func(context.Context, string, string, string) error { return errors.New("no such digest") }
		r, err := BuildProgram(ctx, BuildSpec{Program: "listener", Digest: digest}, filepath.Join(t.TempDir(), "listener"), fail, noBuild(t))
		if err != nil {
			t.Fatal(err)
		}
		if r.Error == nil || *r.Error != "no such digest" || r.BinarySHA256 != nil {
			t.Errorf("result %+v, want the error and no binary_sha256", r)
		}
	})

	t.Run("refusals", func(t *testing.T) {
		t.Parallel()
		for name, spec := range map[string]BuildSpec{
			"tags on a digest":     {Program: "listener", Digest: digest, Tags: []string{"envoyharnessfault"}},
			"ldflags on a digest":  {Program: "listener", Digest: digest, LDFlags: []string{"-s"}},
			"flags on a digest":    {Program: "listener", Digest: digest, Flags: map[string]string{"maxWindowBuild": "2s"}},
			"controls on a digest": {Program: "listener", Digest: digest, Controls: []string{"controls/a.patch"}},
			"commit and digest":    {Program: "listener", Commit: commit, Digest: digest},
			"neither":              {Program: "listener"},
			"a short commit":       {Program: "listener", Commit: "c0c0c0c"},
			"a program path":       {Program: "../listener", Commit: commit},
			"an unbuilt program":   {Program: "envoy-probe", Commit: commit},
			"a spaced flag":        {Program: "listener", Commit: commit, Flags: map[string]string{"maxWindowBuild": "2 s"}},
		} {
			if _, err := BuildProgram(ctx, spec, filepath.Join(t.TempDir(), "out"), noFetch(t), noBuild(t)); err == nil {
				t.Errorf("%s: built %+v", name, spec)
			}
		}
	})
}

// A listener built from a commit for a run that selects an observer other than core keeps each line
// of the served-series list its worktree holds, read before the builder removes the worktree, and
// its build record names them; a commit that holds no list, another program, a build by digest and
// a run of core alone keep none, and their build records have no served_series.
func TestAListenerBuildFromACommitKeepsTheServedSeriesItsWorktreeHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	commit := strings.Repeat("c0", 20)
	list := "# TYPE envoy_a counter\n# TYPE envoy_b gauge\n"
	build := func(t *testing.T, program string, worktreeList, observed bool) BuildResult {
		t.Helper()
		run := func(_ context.Context, _ string, args ...string) error {
			switch {
			case len(args) > 4 && args[1] == "worktree" && args[2] == "add" && worktreeList:
				writeBuildTestFile(t, filepath.Join(args[4], filepath.FromSlash(servedSeriesPath)), []byte(list))
			case len(args) > 4 && args[1] == "worktree" && args[2] == "remove":
				return os.RemoveAll(args[4])
			case args[0] == "go":
				writeBuildTestFile(t, args[slices.Index(args, "-o")+1], []byte("binary"))
			}
			return nil
		}
		builder := GitBuild{Repo: t.TempDir(), WorkDir: t.TempDir(), Run: run, ServedSeries: observed}
		r, err := BuildProgram(ctx, BuildSpec{Program: program, Commit: commit}, filepath.Join(t.TempDir(), program), nil, builder.Build)
		if err != nil || r.Error != nil {
			t.Fatalf("the build answered %v, error %v", err, r.Error)
		}
		return r
	}
	recorded := func(t *testing.T, r BuildResult) bool {
		t.Helper()
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(workloadRaw(r), &fields); err != nil {
			t.Fatal(err)
		}
		_, ok := fields["served_series"]
		return ok
	}
	observed := build(t, programListener, true, true)
	if got, want := observed.ServedSeries, []string{"# TYPE envoy_a counter", "# TYPE envoy_b gauge"}; !slices.Equal(got, want) || !recorded(t, observed) {
		t.Errorf("the listener's served series are %q, recorded %t, want each line of its worktree's list %q, recorded", got, recorded(t, observed), want)
	}
	for _, row := range []struct {
		name                   string
		program                string
		worktreeList, observed bool
	}{
		{"a commit that holds no list", programListener, false, true},
		{"another program", programProbe, true, true},
		{"a run of core alone", programListener, true, false},
	} {
		if r := build(t, row.program, row.worktreeList, row.observed); r.ServedSeries != nil || recorded(t, r) {
			t.Errorf("%s: the build's served series are %q, recorded %t, want none and no served_series in its record", row.name, r.ServedSeries, recorded(t, r))
		}
	}
	fetch := func(_ context.Context, _, _, out string) error { return os.WriteFile(out, []byte("binary"), 0o755) }
	digest := "registry.example/envoy@sha256:" + strings.Repeat("ab", 32)
	r, err := BuildProgram(ctx, BuildSpec{Program: programListener, Digest: digest}, filepath.Join(t.TempDir(), programListener), fetch, nil)
	if err != nil || r.Error != nil || r.ServedSeries != nil || recorded(t, r) {
		t.Errorf("a build by digest answered %v, error %v, served series %q, want none and no served_series in its record", err, r.Error, r.ServedSeries)
	}
}

// One entry of tags is one build tag: an entry that go would read as several, or as none, is
// refused, so no entry compiles a tag that the checks on the entries do not see.
func TestEachEntryOfTagsIsOneBuildTag(t *testing.T) {
	t.Parallel()
	spec := BuildSpec{Program: programListener, Commit: testHarnessCommit}
	for _, tag := range []string{dropBuildTag, faultBuildTag, observationBuildTag, "go1.26"} {
		spec.Tags = []string{tag}
		if err := spec.Validate(); err != nil {
			t.Errorf("tag %q: %v", tag, err)
		}
	}
	for _, tag := range []string{faultBuildTag + ",other", faultBuildTag + " other", "!" + faultBuildTag, "", "-race"} {
		spec.Tags = []string{dropBuildTag, tag}
		if err := spec.Validate(); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("tags[1] %q is not one build tag", tag)) {
			t.Errorf("tag %q: %v, want a refusal naming the entry", tag, err)
		}
	}
}
