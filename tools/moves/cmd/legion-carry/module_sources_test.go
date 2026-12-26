package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/mod/module"

	"github.com/sjawhar/legion/tools/moves/internal/check"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
)

const sourceOld = "example.com/replaced"
const sourceFork = "example.com/fork"

func sourceVersion(n string) string { return "v1.55.1-legion." + n }
func sourceReplace(n string) string {
	return "replace " + sourceOld + " => " + sourceFork + " " + sourceVersion(n) + "\n"
}

func sourceFixture(t *testing.T, origin string) moduleMergeFixture {
	t.Helper()
	f := newModuleMergeFixture(t)
	f.m.Sources = append(f.m.Sources, "a/alerts/check")
	f.m.ReplacementSources = moduleSourcePolicy()
	f.base = testrepo.Commit(t, f.dir, map[string]string{
		"go.work":                 "go 1.27.3\n\nuse (\n ./a\n ./a/nested\n ./a/alerts/check\n ./unfolded\n)\n",
		"a/go.mod":                strings.Replace(mergeModuleA, "example.com/fork v1.1.0", sourceFork+" "+sourceVersion(origin), 1),
		"a/nested/go.mod":         mergeModuleB + sourceReplace(origin),
		"a/alerts/check/go.mod":   "module example.com/check\n\ngo 1.24.0\n\nrequire example.com/replaced v1.0.0\n\n" + sourceReplace("17"),
		"a/alerts/check/check.go": "package check\n\nimport \"example.com/replaced\"\n\nconst Value = replaced.Value\n",
		"conflict.txt":            "base\n",
	}, nil, "replacement origin")
	return f
}

func sourceMove(t *testing.T, f moduleMergeFixture) {
	t.Helper()
	testrepo.Git(t, f.dir, "checkout", "-q", "-b", "move")
	f.mapCommit(t)
	f.run(t, "apply", "-C", f.dir, "--source-origin", f.base, moduleMergeID)
	testrepo.Commit(t, f.dir, nil, nil, "fold with source policy")
}

func sourceCLI(t *testing.T, f moduleMergeFixture, want int, args ...string) string {
	t.Helper()
	cmd := f.command(f.dir, args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	got := 0
	if err != nil {
		exit, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatal(err)
		}
		got = exit.ExitCode()
	}
	if got != want {
		t.Fatalf("CLI %q exit %d, want %d: %v\n%s", args, got, want, err, out.String())
	}
	return out.String()
}

func sourceObjects(t *testing.T, f moduleMergeFixture) (*gitx.Repo, manifest.Loaded, string) {
	t.Helper()
	ctx := testrepo.Context(t.Context())
	r, err := gitx.Open(ctx, f.dir)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := manifest.Read(ctx, r, "move", moduleMergeID)
	if err != nil {
		t.Fatal(err)
	}
	return r, loaded, testrepo.Git(t, f.dir, "rev-parse", "HEAD")
}

func requireSourceRefusal(t *testing.T, f moduleMergeFixture, origin string) {
	t.Helper()
	r, loaded, head := sourceObjects(t, f)
	ctx := testrepo.Context(t.Context())
	input := transform.SourceInput{Origin: origin}
	if out, err := transform.Apply(ctx, r, head, loaded.Manifest, input); err == nil || out != "" {
		t.Fatalf("conflicting apply returned %s, %v", out, err)
	}
	if out, origins, err := transform.ApplyWithOrigins(ctx, r, head, loaded.Manifest, transform.ImporterEligibility(""), input); err == nil || out != "" || origins.Source != nil {
		t.Fatalf("conflicting provenance returned %s, %+v, %v", out, origins, err)
	}
}

func TestModuleMergeSourceConflicts(t *testing.T) {
	for _, tc := range []struct {
		name, origin, owner, replica, fixture                                                                                             string
		removeOwner, removeReplica, removeFixture, deleteOwner, deleteReplica, deleteFixture, versioned, addedKey, fixtureVersioned, mode bool
	}{
		{name: "copy changed to historical preimage", origin: "19", owner: "19", replica: "18"},
		{name: "copy changed to fixture value", origin: "18", owner: "19", replica: "17"},
		{name: "copy only", origin: "18", owner: "18", replica: "19"},
		{name: "fixture edited", origin: "18", owner: "19", fixture: "20"},
		{name: "fixture edited to historical application value", origin: "19", owner: "19", fixture: "18"},
		{name: "owner replacement removed", origin: "18", removeOwner: true},
		{name: "replica replacement removed", origin: "18", owner: "19", removeReplica: true},
		{name: "fixture replacement removed", origin: "18", owner: "19", removeFixture: true},
		{name: "replica file deleted", origin: "18", owner: "19", deleteReplica: true},
		{name: "owner metadata deleted", origin: "18", deleteOwner: true},
		{name: "fixture metadata deleted", origin: "18", owner: "19", deleteFixture: true},
		{name: "fixture old key reshaped", origin: "18", owner: "19", fixtureVersioned: true},
		{name: "versioned old key", origin: "18", owner: "19", versioned: true},
		{name: "additional old key", origin: "18", owner: "19", addedKey: true},
		{name: "replica mode edited", origin: "18", owner: "19", mode: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := sourceFixture(t, tc.origin)
			sourceMove(t, f)
			testrepo.Git(t, f.dir, "checkout", "-q", "-b", "branch", f.base)
			owner := testrepo.Read(t, f.dir, "a/go.mod")
			if tc.removeOwner {
				owner = strings.Replace(owner, sourceReplace(tc.origin), "", 1)
			} else if tc.owner != "" {
				owner = strings.Replace(owner, sourceVersion(tc.origin), sourceVersion(tc.owner), 1)
			}
			replica := testrepo.Read(t, f.dir, "a/nested/go.mod")
			if tc.replica != "" {
				replica = strings.Replace(replica, sourceVersion(tc.origin), sourceVersion(tc.replica), 1)
			}
			if tc.removeReplica {
				replica = strings.Replace(replica, sourceReplace(tc.origin), "", 1)
			}
			if tc.versioned {
				replica = strings.Replace(replica, "replace "+sourceOld+" =>", "replace "+sourceOld+" v1.0.0 =>", 1)
			}
			if tc.addedKey {
				replica += "replace " + sourceOld + " v1.0.0 => " + sourceFork + " " + sourceVersion("17") + "\n"
			}
			fixture := testrepo.Read(t, f.dir, "a/alerts/check/go.mod")
			if tc.fixture != "" {
				fixture = strings.Replace(fixture, sourceVersion("17"), sourceVersion(tc.fixture), 1)
			}
			if tc.removeFixture {
				fixture = strings.Replace(fixture, sourceReplace("17"), "", 1)
			}
			if tc.fixtureVersioned {
				fixture = strings.Replace(fixture, "replace "+sourceOld+" =>", "replace "+sourceOld+" v1.0.0 =>", 1)
			}
			testrepo.Write(t, f.dir, map[string]string{"a/go.mod": owner, "a/nested/go.mod": replica, "a/alerts/check/go.mod": fixture})
			var removed []string
			if tc.deleteReplica {
				removed = []string{"a/nested/go.mod"}
			}
			if tc.deleteOwner {
				removed = append(removed, "a/go.mod")
			}
			if tc.deleteFixture {
				removed = append(removed, "a/alerts/check/go.mod")
			}
			if tc.mode {
				if err := os.Chmod(filepath.Join(f.dir, "a/nested/go.mod"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			head := testrepo.Commit(t, f.dir, nil, removed, "edit replacement sources")
			requireSourceRefusal(t, f, f.base)
			sourceCLI(t, f, 2, "-C", f.dir, "move")
			paths := strings.Fields(testrepo.Git(t, f.dir, "diff", "--name-only", "--diff-filter=U"))
			if !slices.Contains(paths, ".legion-carry-source-0") {
				t.Fatalf("missing first-class source conflict: %v", paths)
			}
			metadata := testrepo.Read(t, f.dir, ".legion-carry-source-0.json")
			var conflict transform.ModuleSourceConflict
			if err := json.Unmarshal([]byte(metadata), &conflict); err != nil {
				t.Fatal(err)
			}
			if conflict.Evidence.InputTree != testrepo.Git(t, f.dir, "rev-parse", head+"^{tree}") || conflict.Evidence.OriginTree != testrepo.Git(t, f.dir, "rev-parse", f.base+"^{tree}") {
				t.Fatalf("wrong invocation evidence: %+v", conflict)
			}
			for _, stage := range []struct {
				number string
				blob   transform.SourceBlob
			}{{"1", conflict.Base}, {"2", conflict.CopyNow}, {"3", conflict.OwnerNow}} {
				listed := testrepo.Git(t, f.dir, "ls-files", "-u", "--", ".legion-carry-source-0")
				if !stage.blob.Present {
					if strings.Contains(listed, " "+stage.number+"\t") {
						t.Fatalf("absent source has stage %s: %s", stage.number, listed)
					}
					continue
				}
				want := stage.blob.Mode + " " + stage.blob.OID + " " + stage.number + "\t.legion-carry-source-0"
				if !strings.Contains(listed, want) {
					t.Fatalf("native stage lost immutable source: %s; want %s", listed, want)
				}
			}
		})
	}
}

func TestModuleMergeSourceOriginIdentity(t *testing.T) {
	f := sourceFixture(t, "18")
	f.useEnvironment(t)
	sourceMove(t, f)
	testrepo.Git(t, f.dir, "checkout", "-q", "-b", "other-origin", f.base)
	other := testrepo.Commit(t, f.dir, map[string]string{"a/go.mod": strings.Replace(testrepo.Read(t, f.dir, "a/go.mod"), sourceVersion("18"), sourceVersion("19"), 1), "a/nested/go.mod": mergeModuleB + sourceReplace("19")}, nil, "different coherent origin")
	testrepo.Git(t, f.dir, "checkout", "-q", "-b", "branch", f.base)
	head := testrepo.Commit(t, f.dir, map[string]string{"a/go.mod": strings.Replace(testrepo.Read(t, f.dir, "a/go.mod"), sourceVersion("18"), sourceVersion("19"), 1), moduleMergeManifest: mapJSON(t, f.m)}, nil, "owner update")
	r, loaded, _ := sourceObjects(t, f)
	ctx := testrepo.Context(t.Context())
	_, clean, err := transform.ApplyWithOrigins(ctx, r, head, loaded.Manifest, transform.ImporterEligibility(""), transform.SourceInput{Origin: f.base})
	if err != nil || clean.Source == nil {
		t.Fatalf("original origin: %+v, %v", clean, err)
	}
	requireSourceRefusal(t, f, other)
	otherEvidence, err := transform.BindSourceEvidence(ctx, r, head, loaded.Manifest, transform.SourceInput{Origin: other})
	if err != nil {
		t.Fatal(err)
	}
	if otherEvidence.OriginTree == clean.Source.OriginTree || otherEvidence.MapDigest != clean.Source.MapDigest || otherEvidence.InputTree != clean.Source.InputTree {
		t.Fatalf("origin identity did not distinguish same input/map: %+v vs %+v", otherEvidence, clean.Source)
	}
	if tree, err := transform.Apply(ctx, r, head, loaded.Manifest, transform.SourceInput{Origin: f.base, OriginCommit: other}); err == nil || tree != "" {
		t.Fatalf("unrelated origin commit accepted for source tree: %s, %v", tree, err)
	}
	before := testrepo.Git(t, f.dir, "rev-parse", "HEAD")
	for _, args := range [][]string{{"apply", "-C", f.dir, moduleMergeID}, {"apply", "-C", f.dir, "--kind-only", moduleMergeID}, {"apply", "-C", f.dir, "--source-origin", strings.Repeat("0", 40), moduleMergeID}} {
		sourceCLI(t, f, 1, args...)
		if testrepo.Git(t, f.dir, "status", "--porcelain") != "" || testrepo.Git(t, f.dir, "rev-parse", "HEAD") != before {
			t.Fatal("origin refusal wrote caller state")
		}
	}
	f.run(t, "apply", "-C", f.dir, "--kind-only", "--source-origin", f.base, moduleMergeID)
	output := testrepo.Git(t, f.dir, "write-tree")
	if err := check.CheckRegeneratesTrees(ctx, r, output, head, loaded, transform.SourceInput{Origin: f.base}); err != nil {
		t.Fatal(err)
	}
}

func TestModuleMergeSourceMultipleChoicesAndLaterMap(t *testing.T) {
	f := sourceFixture(t, "18")
	f.m.Sources = append(f.m.Sources, "replica")
	f.m.Writes = append(f.m.Writes, "replica")
	f.m.ReplacementSources[0].Replicas = append(f.m.ReplacementSources[0].Replicas, "replica/go.mod")
	f.base = testrepo.Commit(t, f.dir, map[string]string{"replica/go.mod": "module example.com/replica\n\ngo 1.24.0\n\n" + sourceReplace("18")}, nil, "extra replica")
	sourceMove(t, f)
	later := manifest.Manifest{ID: "20261226120001-later", Kind: manifest.FileRename, Sources: []string{"a/a.go"}, Destinations: []string{"a/renamed.go"}, Writes: []string{"a"}}
	testrepo.Commit(t, f.dir, map[string]string{manifest.RegistryDir + "/" + later.ID + "/manifest.json": mapJSON(t, later)}, nil, "later map")
	f.run(t, "apply", "-C", f.dir, later.ID)
	testrepo.Commit(t, f.dir, nil, nil, "later kind output")
	targetModule := strings.Replace(testrepo.Read(t, f.dir, "go.mod"), "go 1.25.0", "go 1.26.0", 1)
	testrepo.Commit(t, f.dir, map[string]string{"go.mod": targetModule, "conflict.txt": "target\n", "target.txt": "target clean\n"}, nil, "ordinary upstream edits")
	testrepo.Git(t, f.dir, "checkout", "-q", "-b", "branch", f.base)
	owner := strings.Replace(testrepo.Read(t, f.dir, "a/go.mod"), sourceVersion("18"), sourceVersion("19"), 1) + "\nreplace example.com/branch => example.com/mapfork v1.0.0\n"
	head := testrepo.Commit(t, f.dir, map[string]string{"a/go.mod": owner, "a/nested/go.mod": mergeModuleB + sourceReplace("17"), "a/alerts/check/go.mod": "module example.com/check\n\ngo 1.24.0\n\n" + sourceReplace("20"), "replica/go.mod": "module example.com/replica\n\ngo 1.24.0\n\n" + sourceReplace("29"), "conflict.txt": "branch\n", "branch.txt": "branch clean\n"}, nil, "several source choices")
	sourceCLI(t, f, 2, "-C", f.dir, "move")
	for i := range 3 {
		name := ".legion-carry-source-" + strconv.Itoa(i)
		if listed := testrepo.Git(t, f.dir, "ls-files", "-u", "--", name); listed == "" {
			t.Fatalf("lost choice %d", i)
		}
		var c transform.ModuleSourceConflict
		if err := json.Unmarshal([]byte(testrepo.Read(t, f.dir, name+".json")), &c); err != nil {
			t.Fatal(err)
		}
		if c.Evidence.MapID != moduleMergeID || c.Evidence.InputTree != testrepo.Git(t, f.dir, "rev-parse", head+"^{tree}") {
			t.Fatalf("later map replaced conflict evidence: %+v", c)
		}
	}
	if testrepo.Git(t, f.dir, "ls-files", "-u", "--", "conflict.txt") == "" {
		t.Fatal("unrelated conflict disappeared")
	}
	if testrepo.Read(t, f.dir, "target.txt") != "target clean\n" || testrepo.Read(t, f.dir, "branch.txt") != "branch clean\n" {
		t.Fatal("clean paths disappeared")
	}
	if mergedModule(t, f.dir).Go.Version != "1.26.0" {
		t.Fatal("ordinary target go.mod hunk disappeared")
	}
	if !strings.Contains(testrepo.Read(t, f.dir, "go.mod"), "example.com/branch => example.com/mapfork v1.0.0") {
		t.Fatal("unrelated branch replacement disappeared")
	}
	if _, err := os.Stat(filepath.Join(f.dir, "a/renamed.go")); err != nil {
		t.Fatal(err)
	}
}

func TestModuleMergeSourceJJConflict(t *testing.T) {
	testrepo.RequireJJ(t)
	f := sourceFixture(t, "18")
	sourceMove(t, f)
	testrepo.Git(t, f.dir, "checkout", "-q", "-b", "branch", f.base)
	testrepo.Commit(t, f.dir, map[string]string{
		"a/go.mod":              strings.Replace(testrepo.Read(t, f.dir, "a/go.mod"), sourceVersion("18"), sourceVersion("19"), 1),
		"a/alerts/check/go.mod": "module example.com/check\n\ngo 1.24.0\n\n" + sourceReplace("20"),
	}, nil, "fixture diverges")
	owner := testrepo.Read(t, f.dir, "a/go.mod")
	fixture := testrepo.Read(t, f.dir, "a/alerts/check/go.mod")
	clone := filepath.Join(t.TempDir(), "jj")
	testrepo.JJ(t, filepath.Dir(clone), "git", "clone", f.dir, clone)
	testrepo.JJ(t, clone, "new", "branch@origin")
	f.dir = clone
	sourceCLI(t, f, 2, "-C", f.dir, "move@origin")
	paths := testrepo.JJ(t, f.dir, "file", "list", "-r", "@", "-T", `if(conflict, path ++ "\n")`)
	if !strings.Contains(paths, ".legion-carry-source-0") {
		t.Fatalf("no first-class jj source conflict: %s", paths)
	}
	r := patchRun{dir: f.dir, jj: true}
	for _, side := range []struct {
		number  int
		content string
	}{{2, fixture}, {3, owner}} {
		if got := r.side(t, ".legion-carry-source-0", side.number); got.content != strings.TrimRight(side.content, "\n") {
			t.Fatalf("jj source side %d = %+v, want %q", side.number, got, side.content)
		}
	}
	metadata := testrepo.Read(t, f.dir, ".legion-carry-source-0.json")
	var conflict transform.ModuleSourceConflict
	if err := json.Unmarshal([]byte(metadata), &conflict); err != nil {
		t.Fatal(err)
	}
	if conflict.Source != "a/alerts/check/go.mod" || conflict.Owner != "a/go.mod" || conflict.Evidence.OriginCommit != f.base {
		t.Fatalf("jj conflict lost source identity: %+v", conflict)
	}
}

func TestModuleMergeSourceDeclaredPreimageIsolation(t *testing.T) {
	f := sourceFixture(t, "18")
	f.m.Writes = append(f.m.Writes, "notes.txt")
	testrepo.Commit(t, f.dir, map[string]string{"notes.txt": "base\n"}, nil, "patch input")
	f.base = testrepo.Git(t, f.dir, "rev-parse", "HEAD")
	testrepo.Git(t, f.dir, "checkout", "-q", "-b", "declared")
	declared := testrepo.Commit(t, f.dir, map[string]string{
		"a/go.mod":        strings.Replace(testrepo.Read(t, f.dir, "a/go.mod"), sourceVersion("18"), sourceVersion("28"), 1),
		"a/nested/go.mod": mergeModuleB + sourceReplace("28"),
	}, nil, "distinct declared origin")
	f.mapCommit(t)
	f.run(t, "apply", "-C", f.dir, "--source-origin", declared, moduleMergeID)
	testrepo.Write(t, f.dir, map[string]string{"notes.txt": "patched\n"})
	diff := testrepo.Git(t, f.dir, "diff", "--full-index", "--", "notes.txt") + "\n"
	testrepo.Git(t, f.dir, "restore", "--source=HEAD", "--staged", "--worktree", ".")
	testrepo.Git(t, f.dir, "checkout", "-q", "main")
	f.m.Patches, f.m.PatchesBase = []string{"notes.diff"}, declared
	testrepo.Git(t, f.dir, "checkout", "-q", "-b", "move")
	testrepo.Commit(t, f.dir, map[string]string{moduleMergeManifest: mapJSON(t, f.m), manifest.RegistryDir + "/" + moduleMergeID + "/notes.diff": diff}, nil, "source map with declared patch")
	f.run(t, "apply", "-C", f.dir, "--source-origin", f.base, moduleMergeID)
	testrepo.Commit(t, f.dir, nil, nil, "patched fold")
	testrepo.Git(t, f.dir, "checkout", "-q", "-b", "branch", f.base)
	testrepo.Commit(t, f.dir, map[string]string{
		"a/go.mod":              strings.Replace(testrepo.Read(t, f.dir, "a/go.mod"), sourceVersion("18"), sourceVersion("19"), 1),
		"a/alerts/check/go.mod": "module example.com/check\n\ngo 1.24.0\n\n" + sourceReplace("20"),
	}, nil, "primary source conflict")
	sourceCLI(t, f, 2, "-C", f.dir, "move")
	if got := testrepo.Read(t, f.dir, "notes.txt"); got != "patched\n" {
		t.Fatalf("declared-preimage patch lost: %q", got)
	}
	var conflict transform.ModuleSourceConflict
	if err := json.Unmarshal([]byte(testrepo.Read(t, f.dir, ".legion-carry-source-0.json")), &conflict); err != nil {
		t.Fatal(err)
	}
	if conflict.Evidence.Role != transform.PrimarySource || conflict.Evidence.OriginTree != testrepo.Git(t, f.dir, "rev-parse", f.base+"^{tree}") {
		t.Fatalf("declared-preimage origin contaminated primary carry: %+v", conflict)
	}
	if _, err := os.Stat(filepath.Join(f.dir, ".legion-carry-source-1.json")); !os.IsNotExist(err) {
		t.Fatalf("declared-preimage produced extra primary evidence: %v", err)
	}
}

func TestModuleMergeSourceOfflineParity(t *testing.T) {
	f := sourceFixture(t, "18")
	f.useEnvironment(t)
	sourceMove(t, f)
	testrepo.Git(t, f.dir, "checkout", "-q", "-b", "branch", f.base)
	head := testrepo.Commit(t, f.dir, map[string]string{
		"a/go.mod":          strings.Replace(testrepo.Read(t, f.dir, "a/go.mod"), sourceVersion("18"), sourceVersion("19"), 1),
		moduleMergeManifest: mapJSON(t, f.m),
	}, nil, "offline owner update")
	r, loaded, _ := sourceObjects(t, f)
	ctx := testrepo.Context(t.Context())
	originTree := testrepo.Git(t, f.dir, "rev-parse", f.base+"^{tree}")
	want, expected, err := transform.ApplyWithOrigins(ctx, r, head, loaded.Manifest, transform.ImporterEligibility(""), transform.SourceInput{Origin: originTree})
	if err != nil {
		t.Fatal(err)
	}
	pack := filepath.Join(t.TempDir(), "trees.pack")
	file, err := os.Create(pack)
	if err != nil {
		t.Fatal(err)
	}
	cmd := testrepo.Command(f.dir, "git", "pack-objects", "--stdout", "--revs")
	cmd.Stdin = strings.NewReader(head + "^{tree}\n" + f.base + "^{tree}\n")
	cmd.Stdout = file
	runErr := cmd.Run()
	closeErr := file.Close()
	if runErr != nil || closeErr != nil {
		t.Fatalf("pack: %v, close: %v", runErr, closeErr)
	}
	store := t.TempDir()
	testrepo.Git(t, store, "init", "--bare", "-q")
	packed, err := os.Open(pack)
	if err != nil {
		t.Fatal(err)
	}
	cmd = testrepo.Command(store, "git", "index-pack", "--stdin")
	cmd.Stdin = packed
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("unpack: %v\n%s", err, out)
	}
	if err := packed.Close(); err != nil {
		t.Fatal(err)
	}
	offline := &gitx.Repo{Dir: store, GitDir: store}
	headTree := testrepo.Git(t, f.dir, "rev-parse", head+"^{tree}")
	actual, got, err := transform.ApplyWithOrigins(gitx.WithoutLazyFetch(ctx), offline, headTree, loaded.Manifest, transform.ImporterEligibility(""), transform.SourceInput{Origin: originTree})
	if err != nil || actual != want || got.Source == nil {
		t.Fatalf("offline replay = %s, %+v, %v; want %s", actual, got.Source, err, want)
	}
	onlineJSON, err := json.Marshal(expected.Source)
	if err != nil {
		t.Fatal(err)
	}
	offlineJSON, err := json.Marshal(got.Source)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(onlineJSON, offlineJSON) {
		t.Fatalf("same offline triple changed source evidence:\n%s\n%s", onlineJSON, offlineJSON)
	}
	if out, err := transform.Apply(gitx.WithoutLazyFetch(ctx), offline, headTree, loaded.Manifest, transform.SourceInput{Origin: strings.Repeat("1", 40)}); err == nil || out != "" {
		t.Fatalf("missing offline origin accepted: %s, %v", out, err)
	}
}

func TestModuleMergeSourceAbsentHistory(t *testing.T) {
	f := sourceFixture(t, "18")
	f.base = testrepo.Commit(t, f.dir, nil, []string{"a/alerts/check/go.mod", "a/alerts/check/check.go"}, "history predates fixture")
	sourceMove(t, f)
	testrepo.Git(t, f.dir, "checkout", "-q", "-b", "branch", f.base)
	testrepo.Commit(t, f.dir, map[string]string{"a/go.mod": strings.Replace(testrepo.Read(t, f.dir, "a/go.mod"), sourceVersion("18"), sourceVersion("19"), 1)}, nil, "older owner update")
	sourceCLI(t, f, 0, "-C", f.dir, "move")
}

func TestModuleMergeSourceOriginAfterEarlierMap(t *testing.T) {
	f := sourceFixture(t, "18")
	rename := manifest.Manifest{ID: "20261226110000-owner", Kind: manifest.FileRename,
		Sources: []string{"a"}, Destinations: []string{"service"}, Writes: []string{"a", "service", "BUILD.bazel", "unfolded/client.go"}}
	testrepo.Git(t, f.dir, "checkout", "-q", "-b", "move")
	testrepo.Commit(t, f.dir, map[string]string{manifest.RegistryDir + "/" + rename.ID + "/manifest.json": mapJSON(t, rename)}, nil, "owner path map")
	f.run(t, "apply", "-C", f.dir, rename.ID)
	before := testrepo.Commit(t, f.dir, nil, nil, "owner path transformed")
	f.m.Sources = []string{"service", "service/nested", "service/alerts/check"}
	f.m.Writes = append(f.m.Writes, "service")
	f.m.ReplacementSources[0].Owner = "service/go.mod"
	f.m.ReplacementSources[0].Replicas = []string{"service/nested/go.mod"}
	f.m.ReplacementSources[0].Stale[0].Source = "service/alerts/check/go.mod"
	f.mapCommit(t)
	f.run(t, "apply", "-C", f.dir, "--source-origin", before, moduleMergeID)
	testrepo.Commit(t, f.dir, nil, nil, "fold at renamed paths")
	testrepo.Git(t, f.dir, "checkout", "-q", "-b", "branch", f.base)
	testrepo.Commit(t, f.dir, map[string]string{
		"a/go.mod":              strings.Replace(testrepo.Read(t, f.dir, "a/go.mod"), sourceVersion("18"), sourceVersion("19"), 1),
		"a/alerts/check/go.mod": "module example.com/check\n\ngo 1.24.0\n\n" + sourceReplace("20"),
	}, nil, "branch source edits before path map")
	sourceCLI(t, f, 2, "-C", f.dir, "move")
	var conflict transform.ModuleSourceConflict
	if err := json.Unmarshal([]byte(testrepo.Read(t, f.dir, ".legion-carry-source-0.json")), &conflict); err != nil {
		t.Fatal(err)
	}
	if conflict.Owner != "service/go.mod" || conflict.Source != "service/alerts/check/go.mod" {
		t.Fatalf("source policy used stale path space: %+v", conflict)
	}
	if conflict.Evidence.OriginTree == testrepo.Git(t, f.dir, "rev-parse", f.base+"^{tree}") {
		t.Fatal("later map used untransformed original base")
	}
	if conflict.Evidence.OriginCommit != "" || conflict.Evidence.OriginAnchor != f.base {
		t.Fatalf("transformed origin misidentified as a commit: %+v", conflict.Evidence)
	}
	for _, source := range conflict.Evidence.Origin {
		if !strings.HasPrefix(source.Path, "service/") || !source.Present {
			t.Fatalf("origin before-tree source mismatch: %+v", source)
		}
	}
}

func TestModuleMergeSourceApplyOnto(t *testing.T) {
	f := sourceFixture(t, "18")
	sourceMove(t, f)
	testrepo.Git(t, f.dir, "checkout", "-q", "-b", "incoming", f.base)
	incoming := testrepo.Commit(t, f.dir, map[string]string{
		"a/go.mod": strings.Replace(testrepo.Read(t, f.dir, "a/go.mod"), sourceVersion("18"), sourceVersion("19"), 1),
	}, nil, "incoming owner-only update")
	testrepo.Git(t, f.dir, "checkout", "-q", "move")
	sourceCLI(t, f, 0, "apply", "-C", f.dir, "--source-origin", f.base, moduleMergeID, incoming)
	requireModuleReplacement(t, mergedModule(t, f.dir), module.Version{Path: sourceOld}, module.Version{Path: sourceFork, Version: sourceVersion("19")})
	if testrepo.Git(t, f.dir, "rev-parse", "MERGE_HEAD") != incoming {
		t.Fatal("apply onto did not stage the incoming parent")
	}
}

func TestModuleMergeSourceLaterMapChangesRoot(t *testing.T) {
	f := sourceFixture(t, "18")
	sourceMove(t, f)
	kind := testrepo.Git(t, f.dir, "rev-parse", "HEAD")
	testrepo.Write(t, f.dir, map[string]string{"go.mod": strings.Replace(testrepo.Read(t, f.dir, "go.mod"), "go 1.25.0", "go 1.26.0", 1)})
	diff := testrepo.Git(t, f.dir, "diff", "--full-index", "--", "go.mod") + "\n"
	testrepo.Git(t, f.dir, "restore", "--source=HEAD", "--staged", "--worktree", ".")
	later := manifest.Manifest{ID: "20261226130000-root-patch", Kind: manifest.FileRename,
		Sources: []string{"absent.txt"}, Destinations: []string{"also-absent.txt"}, Writes: []string{"go.mod"},
		Patches: []string{"root.diff"}, PatchesBase: kind}
	testrepo.Commit(t, f.dir, map[string]string{
		manifest.RegistryDir + "/" + later.ID + "/manifest.json": mapJSON(t, later),
		manifest.RegistryDir + "/" + later.ID + "/root.diff":     diff,
	}, nil, "later root patch map")
	f.run(t, "apply", "-C", f.dir, later.ID)
	testrepo.Commit(t, f.dir, nil, nil, "later root patch")
	testrepo.Git(t, f.dir, "checkout", "-q", "-b", "branch", f.base)
	testrepo.Commit(t, f.dir, map[string]string{
		"a/go.mod":              strings.Replace(testrepo.Read(t, f.dir, "a/go.mod"), sourceVersion("18"), sourceVersion("19"), 1),
		"a/alerts/check/go.mod": "module example.com/check\n\ngo 1.24.0\n\n" + sourceReplace("20"),
	}, nil, "conflicting source before root patch")
	sourceCLI(t, f, 2, "-C", f.dir, "move")
	if mergedModule(t, f.dir).Go.Version != "1.26.0" {
		t.Fatal("later map's clean root edit disappeared")
	}
	var conflict transform.ModuleSourceConflict
	if err := json.Unmarshal([]byte(testrepo.Read(t, f.dir, ".legion-carry-source-0.json")), &conflict); err != nil {
		t.Fatal(err)
	}
	if conflict.Evidence.MapID != moduleMergeID || conflict.Source != "a/alerts/check/go.mod" {
		t.Fatalf("later map replaced the unresolved source choice: %+v", conflict)
	}
}

func TestModuleMergeSourceDeletedMetadataDoesNotRestoreRequirements(t *testing.T) {
	f := sourceFixture(t, "18")
	f.base = testrepo.Commit(t, f.dir, map[string]string{
		"a/alerts/check/go.mod": testrepo.Read(t, f.dir, "a/alerts/check/go.mod") + "\nreplace example.com/no-longer-used => example.com/mapfork v1.0.0\n",
	}, nil, "fixture-only metadata")
	sourceMove(t, f)
	testrepo.Git(t, f.dir, "checkout", "-q", "-b", "branch", f.base)
	testrepo.Commit(t, f.dir, map[string]string{
		"a/go.mod": strings.Replace(testrepo.Read(t, f.dir, "a/go.mod"), sourceVersion("18"), sourceVersion("19"), 1),
	}, []string{"a/alerts/check/go.mod"}, "delete fixture metadata")
	sourceCLI(t, f, 2, "-C", f.dir, "move")
	for _, replacement := range mergedModule(t, f.dir).Replace {
		if replacement.Old.Path == "example.com/no-longer-used" {
			t.Fatal("temporary source namespace restored a deleted replacement")
		}
	}
	var conflict transform.ModuleSourceConflict
	if err := json.Unmarshal([]byte(testrepo.Read(t, f.dir, ".legion-carry-source-0.json")), &conflict); err != nil {
		t.Fatal(err)
	}
	if conflict.Source != "a/alerts/check/go.mod" || conflict.CopyNow.Present || !conflict.Base.Present {
		t.Fatalf("metadata deletion did not retain exact absence: %+v", conflict)
	}
}

func TestModuleMergeSourceOwnerKeyAndMode(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*testing.T, string)
	}{
		{name: "owner key version", change: func(t *testing.T, dir string) {
			testrepo.Write(t, dir, map[string]string{"a/go.mod": strings.Replace(testrepo.Read(t, dir, "a/go.mod"), "replace "+sourceOld+" =>", "replace "+sourceOld+" v1.0.0 =>", 1)})
		}},
		{name: "owner executable mode", change: func(t *testing.T, dir string) {
			if err := os.Chmod(filepath.Join(dir, "a/go.mod"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := sourceFixture(t, "18")
			sourceMove(t, f)
			testrepo.Git(t, f.dir, "checkout", "-q", "-b", "branch", f.base)
			tc.change(t, f.dir)
			testrepo.Commit(t, f.dir, nil, nil, "owner key or mode change")
			requireSourceRefusal(t, f, f.base)
			sourceCLI(t, f, 2, "-C", f.dir, "move")
			if listed := testrepo.Git(t, f.dir, "ls-files", "-u", "--", ".legion-carry-source-0"); listed == "" {
				t.Fatal("owner shape or mode intent lost")
			}
		})
	}
}

func TestModuleMergeSourceCompanionCollision(t *testing.T) {
	f := sourceFixture(t, "18")
	f.base = testrepo.Commit(t, f.dir, map[string]string{
		".legion-carry-source-0.json": "tracked occupant\n",
		".gitignore":                  "/.legion-carry-source-1\n",
	}, nil, "source companion occupants")
	sourceMove(t, f)
	testrepo.Git(t, f.dir, "checkout", "-q", "-b", "branch", f.base)
	testrepo.Commit(t, f.dir, map[string]string{
		"a/alerts/check/go.mod": "module example.com/check\n\ngo 1.24.0\n\n" + sourceReplace("20"),
	}, nil, "fixture changes")
	testrepo.Write(t, f.dir, map[string]string{".legion-carry-source-1": "ignored occupant\n"})
	sourceCLI(t, f, 2, "-C", f.dir, "move")
	if testrepo.Read(t, f.dir, ".legion-carry-source-0.json") != "tracked occupant\n" || testrepo.Read(t, f.dir, ".legion-carry-source-1") != "ignored occupant\n" {
		t.Fatal("source conflict overwrote an occupant")
	}
	if listed := testrepo.Git(t, f.dir, "ls-files", "-u", "--", ".legion-carry-source-2"); listed == "" {
		t.Fatal("source conflict did not choose an unoccupied companion")
	}
}

func TestModuleMergeSourceDeletedFixtureJJ(t *testing.T) {
	testrepo.RequireJJ(t)
	f := sourceFixture(t, "18")
	sourceMove(t, f)
	testrepo.Git(t, f.dir, "checkout", "-q", "-b", "branch", f.base)
	testrepo.Commit(t, f.dir, map[string]string{
		"a/go.mod": strings.Replace(testrepo.Read(t, f.dir, "a/go.mod"), sourceVersion("18"), sourceVersion("19"), 1),
	}, []string{"a/alerts/check/go.mod"}, "delete source metadata")
	clone := filepath.Join(t.TempDir(), "jj")
	testrepo.JJ(t, filepath.Dir(clone), "git", "clone", f.dir, clone)
	testrepo.JJ(t, clone, "new", "branch@origin")
	f.dir = clone
	sourceCLI(t, f, 2, "-C", f.dir, "move@origin")
	if got := testrepo.JJ(t, f.dir, "log", "--no-graph", "-r", "@", "-T", "conflict"); got != "true" {
		t.Fatalf("deletion source carry is not a jj conflict: %s", got)
	}
	r := patchRun{dir: f.dir, jj: true}
	if branch := r.side(t, ".legion-carry-source-0", 2); branch.mode != "" {
		t.Fatalf("jj deletion alternative became present: %+v", branch)
	}
}
