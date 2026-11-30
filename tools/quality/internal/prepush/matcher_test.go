package prepush

import (
	"archive/zip"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/tools/quality/internal/fetch"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// zipMember is the content of name in the archive.
func zipMember(t *testing.T, r *zip.ReadCloser, name string) []byte {
	t.Helper()
	for _, f := range r.File {
		if f.Name != name {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		defer rc.Close()
		data, err := io.ReadAll(rc)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	t.Fatalf("the evidence holds no %s", name)
	return nil
}

// The pinned paths filter, run as prepush runs it, selects for each of the 240 recorded pushes
// exactly the filters the frozen selector record holds, over the frozen filters. The evidence is
// private history and stays outside the repository: QUALITY_MATCHER_EVIDENCE names the replay
// archive (the delivery replay evidence's zip, which holds replay-push-inputs.json,
// current-filters.yaml and selector-actual.json).
func TestIntegrationMatcher240Inputs(t *testing.T) {
	if os.Getenv("QUALITY_REQUIRE_TOOLS") != "1" {
		t.Skip("runs the pinned paths filter 241 times; set QUALITY_REQUIRE_TOOLS=1 and QUALITY_MATCHER_EVIDENCE")
	}
	evidence := os.Getenv("QUALITY_MATCHER_EVIDENCE")
	if evidence == "" {
		t.Fatal("QUALITY_MATCHER_EVIDENCE names no replay archive")
	}
	archive, err := zip.OpenReader(evidence)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	var pushes []struct {
		PR      string   `json:"pr"`
		Version string   `json:"version"`
		Paths   []string `json:"paths"`
	}
	if err := json.Unmarshal(zipMember(t, archive, "replay-push-inputs.json"), &pushes); err != nil {
		t.Fatal(err)
	}
	var expected map[string]struct {
		Filters []string `json:"filters"`
	}
	if err := json.Unmarshal(zipMember(t, archive, "selector-actual.json"), &expected); err != nil {
		t.Fatal(err)
	}
	filtersYAML := zipMember(t, archive, "current-filters.yaml")
	if len(pushes) != 240 || len(expected) != 240 {
		t.Fatalf("the evidence holds %d pushes and %d recorded selections, want 240 each", len(pushes), len(expected))
	}

	ctx := context.Background()
	cache, err := fetch.DefaultCache()
	if err != nil {
		t.Fatal(err)
	}
	dockerfile, err := os.ReadFile(filepath.Join(repoRoot(t), "packages/daemon/docker/worker.Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	version, digest, err := fetch.NodePin(dockerfile)
	if err != nil {
		t.Fatal(err)
	}
	node, err := cache.Node(ctx, version, digest)
	if err != nil {
		t.Fatal(err)
	}
	action, err := cache.Action(ctx, "dorny/paths-filter", "ceb8a2b8f2d89434be7ff52d3de7ec3738c5cc9d")
	if err != nil {
		t.Fatal(err)
	}
	filters := filepath.Join(t.TempDir(), "ci-filters.yaml")
	if err := os.WriteFile(filters, filtersYAML, 0o644); err != nil {
		t.Fatal(err)
	}

	// matched is the filters the pinned action selects for a change of paths, over filtersFile.
	matched := func(paths []string, filtersFile string) []string {
		t.Helper()
		before, after := map[string]string{}, map[string]string{}
		for _, p := range paths {
			before[p], after[p] = "m\n", "h\n"
		}
		repo := testgit.Init(t, before)
		base := testgit.Git(t, repo, "rev-parse", "HEAD")
		head := testgit.Commit(t, repo, after, nil, "the push")
		selectRepo := filepath.Join(t.TempDir(), "select.git")
		if err := SelectionRepo(ctx, repo, selectRepo, head); err != nil {
			t.Fatal(err)
		}
		eventPath := filepath.Join(t.TempDir(), "event.json")
		if _, err := Event(EventInputs{Checked: gitxChecked(head, base), Repository: "acme/repo", Branch: "feat", VarsRead: true, Workspace: repo, EventPath: eventPath, Changed: len(paths)}); err != nil {
			t.Fatal(err)
		}
		effect, err := PathsFilter(node, action, selectRepo, base)(ctx, run.ActionCall{
			Uses:      "dorny/paths-filter@ceb8a2b8f2d89434be7ff52d3de7ec3738c5cc9d",
			With:      map[string]string{"predicate-quantifier": "some-with-excludes", "filters": filtersFile},
			Env:       []string{"GITHUB_EVENT_NAME=pull_request", "GITHUB_EVENT_PATH=" + eventPath, "GITHUB_WORKSPACE=" + repo, "PATH=/usr/bin:/bin", "HOME=" + t.TempDir()},
			Workspace: repo, RunnerTemp: t.TempDir(),
		})
		if err != nil || effect.Failed != "" || effect.Incomplete != "" {
			t.Fatalf("the paths filter: %v %+v", err, effect)
		}
		var got []string
		if err := json.Unmarshal([]byte(effect.Outputs["changes"]), &got); err != nil {
			t.Fatalf("the paths filter's changes output %q: %v", effect.Outputs["changes"], err)
		}
		slices.Sort(got)
		return got
	}

	mismatches := 0
	for _, p := range pushes {
		key := p.PR + ":" + p.Version
		want := slices.Clone(expected[key].Filters)
		slices.Sort(want)
		if got := matched(p.Paths, filters); !slices.Equal(got, want) {
			mismatches++
			t.Errorf("push %s: the pinned filter selects %v, the record %v", key, got, want)
		}
	}
	t.Logf("%d of %d pushes select exactly the recorded filters", len(pushes)-mismatches, len(pushes))

	// Control: the same comparison with one filter's patterns changed to match nothing must
	// disagree on a push that filter selected, or the comparison could not fail.
	var doc map[string][]any
	if err := yaml.Unmarshal(filtersYAML, &doc); err != nil {
		t.Fatal(err)
	}
	for _, p := range pushes {
		want := expected[p.PR+":"+p.Version].Filters
		if len(want) == 0 {
			continue
		}
		changed := want[0]
		doc[changed] = []any{"no/such/path/" + changed}
		raw, err := yaml.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		broken := filepath.Join(t.TempDir(), "broken.yaml")
		if err := os.WriteFile(broken, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		if got := matched(p.Paths, broken); slices.Contains(got, changed) {
			t.Fatalf("with filter %s changed to match nothing, push %s:%s still selects it: the comparison cannot fail", changed, p.PR, p.Version)
		}
		t.Logf("control: with filter %s changed, push %s:%s no longer selects it", changed, p.PR, p.Version)
		return
	}
	t.Fatal("UNKNOWN: no recorded push selects a filter, so the control has nothing to change")
}

// gitxChecked is a checked merge whose head and merge are head and whose target and merge base
// are base: a change with no target movement.
func gitxChecked(head, base string) gitx.Checked {
	return gitx.Checked{Head: head, TargetRef: "main", Target: base, MergeBase: base, Merge: head}
}
