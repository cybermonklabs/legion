//go:build citoolsproof_workflow

package citoolsproof

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func init() { wfJobs["aarch64"] = armJob() }

func armObjects(objects ...wfObject) func(Inventory, string) []wfObject {
	return func(Inventory, string) []wfObject { return objects }
}

func armJob() *wfJob {
	tool := func(row, caller, name string, args ...string) wfObject {
		return wfObject{Row: row, Caller: caller, Path: wfOnPath(name), Version: args, Exec: true}
	}
	bun := wfBunObject("bun-linux-aarch64")
	bun.Check = func(r *wfReading, path string) error {
		if r.mark.Probed < 0 {
			return errors.New("Bun's npm install has no preceding fault probe")
		}
		refused := false
		for _, line := range wfProxyLines(r.t, filepath.Join(r.dir, "fault.log"), r.mark.Probed) {
			refused = refused || line.Host == "github.com" && line.Status == "504"
		}
		if !refused {
			return errors.New("Bun's npm install met no github.com 504 after its own probe")
		}
		return wfBunReading(r, path)
	}
	installs := map[string]wfInstall{
		"healthy-models": wfModelInstall(false, "github-release"), "healthy-java-models": wfModelInstall(true, "github-release"),
		"fallback-models": wfModelInstall(false, "ghcr-mirror"), "fallback-java-models": wfModelInstall(true, "ghcr-mirror"),
		"fallback-bun": {Test: "TestInstalledTool", Source: "npm", Objects: armObjects(bun)},
		"fallback-jj": {Test: "TestInstalledTool", Source: "ghcr-mirror", Objects: armObjects(
			wfObject{Row: "mise-aarch64", Caller: ".github/actions/install-jj", Path: wfOnPathAt("mise", wfHome(".local/bin/mise")), Version: []string{"--version"}, Exec: true},
			wfObject{Row: "jj-aarch64", Caller: ".github/actions/install-jj", Path: wfOnPathAt("jj", wfHome(".local/bin/jj")), Version: []string{"--version"}, Mode: 0o755, Exec: true})},
		"healthy-bazel":  {Test: "TestInstalledTool", Source: "github-release", Objects: wfBazelObjects},
		"fallback-bazel": {Test: "TestInstalledTool", Source: "ghcr-mirror", Objects: wfBazelObjects},
	}
	for _, name := range []string{"crane", "changie", "elan"} {
		version := "--version"
		if name == "crane" {
			version = "version"
		}
		object := tool(name+"-aarch64", ".github/actions/install-"+name, name, version)
		object.Written = name == "elan"
		for _, source := range []struct{ prefix, source string }{{"healthy", "github-release"}, {"fallback", "ghcr-mirror"}} {
			installs[source.prefix+"-"+name] = wfInstall{Test: "TestInstalledTool", Source: source.source, Objects: armObjects(object)}
		}
	}
	// The copier bootstraps ORAS and jv is a native ci_tool binding: no case here installs either,
	// so the stage fetches neither.
	unstaged := []string{"bazel-remote-aarch64", "uv-aarch64", "pulumi-cli-aarch64", "pulumi-docker-aarch64", "helm-aarch64", "oras-aarch64", "jv-aarch64"}
	return &wfJob{Installs: installs, Unstaged: unstaged}
}

// TestArmBaselineReading reads the healthy upstream Bun install, whose real caller exposes no
// source receipt. It never manufactures a source or install record. TestHealthyJJ reads the
// healthy mise/jj install on both carriers.
func TestArmBaselineReading(t *testing.T) {
	if os.Getenv("CASE") == "" {
		return
	}
	r := wfBegin(t)
	if r.machine != "aarch64" {
		t.Fatal("this reading belongs to the arm job")
	}
	tree := r.tree()
	var objects []wfObject
	switch r.id {
	case "healthy-bun":
		objects = []wfObject{wfBunObject("bun-linux-aarch64")}
	default:
		t.Fatalf("unknown arm baseline case %q", r.id)
	}
	if wfOutcomeExit(t) != 0 {
		t.Fatal("the healthy action did not succeed")
	}
	for _, object := range objects {
		if err := armBaselineObject(r, tree, object); err != nil {
			t.Error(err)
		}
	}
}

func armBaselineObject(r *wfReading, tree *PayloadTree, object wfObject) error {
	path, err := object.Path(r)
	if err != nil {
		return err
	}
	row := wfPayloadRow(r.t, tree, object.Row)
	if _, err := wfPinnedDigest(tree, row, path, object.Member); err != nil {
		return err
	}
	if object.Version != nil {
		answer := wfVersionOf(r.t, object.Row, path, object.Version)
		if err := CheckVersion(row.Version, answer.Status, wfVersionAnswer(object.Row, answer.Stdout), answer.Stderr); err != nil {
			return err
		}
	}
	if object.Check != nil {
		return object.Check(r, path)
	}
	return nil
}

// armWrite is used only before a process starts, in this serial package.
func armWrite(t testing.TB, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
}
