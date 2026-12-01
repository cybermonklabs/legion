package prepush

//ci:reads .github/scripts/edited-migrations-base.sh TestFilterGenerationUsesTargetFirstParent runs the base helper under ../../../..
//ci:reads .github/scripts/fetch-depth-if-shallow.sh TestFilterGenerationUsesTargetFirstParent runs the fetch the helper calls under ../../../..
//ci:reads packages/daemon/docker/worker.Dockerfile TestSelectionRenameDeletionAndExcludedFixture reads the Node pin under ../../../..

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/fetch"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// checkout is a bare origin, the seed clone whose pushes move origin's main, and the caller, a
// clone of origin on a branch of its own.
type checkout struct{ origin, seed, caller string }

func newCheckout(t *testing.T, files map[string]string) checkout {
	t.Helper()
	seed := testgit.Init(t, files)
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	testgit.Git(t, root, "clone", "-q", "--bare", seed, origin)
	caller := filepath.Join(root, "caller")
	testgit.Git(t, root, "clone", "-q", origin, caller)
	testgit.Git(t, caller, "switch", "-q", "-c", "feat/x")
	return checkout{origin: origin, seed: seed, caller: caller}
}

func (c checkout) moveTarget(t *testing.T, files map[string]string) string {
	t.Helper()
	tip := testgit.Commit(t, c.seed, files, nil, "the target moves")
	testgit.Git(t, c.seed, "push", "-q", c.origin, "HEAD:refs/heads/main")
	return tip
}

// checked opens the caller's execution tree and checks its head against main.
func (c checkout) checked(t *testing.T) (*gitx.Tree, gitx.Checked) {
	t.Helper()
	tree, err := gitx.OpenTree(context.Background(), c.caller)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tree.Close() })
	checked, err := tree.Check(context.Background(), "main")
	if err != nil {
		t.Fatal(err)
	}
	return tree, checked
}

func TestEventIsAPullRequestOfTheCheckedMerge(t *testing.T) {
	checked := gitx.Checked{Head: "h", TargetRef: "main", Target: "t", MergeBase: "m", Merge: "c", TreeID: "tree"}
	dir := t.TempDir()
	// GitHub's pull request keeps the base sha it had when it was opened (or its base last
	// changed), not the base's tip at each push, and its events carry that: an open pull request's
	// payload carries the sha GitHub holds, and a pull request not yet opened the target's.
	for _, tc := range []struct {
		name   string
		pr     *PullRequest
		number float64
		action string
		labels []string
		base   string
	}{
		{"before a pull request exists", nil, 0, "opened", nil, "t"},
		{"with an open pull request", &PullRequest{Number: 42, Labels: []string{"lane:test"}, BaseSHA: "b0"}, 42, "synchronize", []string{"lane:test"}, "b0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(dir, tc.action+".json")
			sel, err := Event(EventInputs{Checked: checked, Repository: "acme/repo", Branch: "feat/x", PullRequest: tc.pr, Vars: map[string]string{}, VarsRead: true, Workspace: "/ws", EventPath: path, Changed: 3})
			if err != nil {
				t.Fatal(err)
			}
			if sel.Event != "pull_request" || sel.Action != tc.action || sel.Head != "h" || sel.Merge != "c" || sel.Target != "t" || sel.MergeBase != "m" {
				t.Fatalf("selection %+v", sel)
			}
			gh := sel.Contexts.Github
			if gh["sha"] != "c" || gh["event_name"] != "pull_request" || gh["head_ref"] != "feat/x" || gh["base_ref"] != "main" || gh["token"] != "" || gh["run_id"] != "" {
				t.Fatalf("github context %v", gh)
			}
			var payload map[string]any
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &payload); err != nil {
				t.Fatal(err)
			}
			pr := payload["pull_request"].(map[string]any)
			if pr["number"] != tc.number || pr["draft"] != false || pr["head"].(map[string]any)["sha"] != "h" || pr["base"].(map[string]any)["sha"] != tc.base {
				t.Fatalf("payload pull_request %v", pr)
			}
			var labels []string
			for _, l := range pr["labels"].([]any) {
				labels = append(labels, l.(map[string]any)["name"].(string))
			}
			if !slices.Equal(labels, tc.labels) {
				t.Fatalf("labels %v, want %v", labels, tc.labels)
			}
			// What this event carries reads as itself; what it does not carry reads as null; a
			// field this command does not build is unknown.
			for expr, want := range map[string]bool{
				"github.event.pull_request.base.sha == '" + tc.base + "'":      true,
				"github.event.merge_group.base_sha == ''":                      true,
				"github.event.pull_request.changed_files == 3":                 true,
				"!github.event.pull_request.draft":                             true,
				"github.event.pull_request.head.repo.full_name == 'acme/repo'": true,
			} {
				got, err := run.Condition(expr, sel.Contexts)
				if err != nil || got != want {
					t.Errorf("Condition(%q) = %v, %v; want %v", expr, got, err, want)
				}
			}
			// The title is the event's (the squash's subject), the body is not read.
			if got, err := run.Condition("github.event.pull_request.title == ''", sel.Contexts); err != nil || !got {
				t.Errorf("the title, given none, reads as %v, %v", got, err)
			}
			if _, err := run.Condition("github.event.pull_request.body != ''", sel.Contexts); err == nil {
				t.Error("the pull request's body, which the command does not read, is known")
			}
		})
	}
}

func TestSelectionRenameDeletionAndExcludedFixture(t *testing.T) {
	co := newCheckout(t, map[string]string{
		"a.go": "package a\n", "docs/x.md": "# x\n", "old.txt": "old\n", "fixtures/skip.txt": "1\n", "keep.txt": "k\n",
	})
	// The target moves on a.go after the branch left it: in the checked merge, not in the change.
	co.moveTarget(t, map[string]string{"a.go": "package a\n\nvar moved = 1\n"})
	if err := os.Rename(filepath.Join(co.caller, "old.txt"), filepath.Join(co.caller, "new.txt")); err != nil {
		t.Fatal(err)
	}
	testgit.Commit(t, co.caller, map[string]string{"fixtures/skip.txt": "2\n"}, []string{"docs/x.md"}, "rename, delete and edit")
	tree, checked := co.checked(t)

	changed, err := ChangedFiles(context.Background(), tree.Dir, checked.MergeBase, checked.Head)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"docs/x.md", "fixtures/skip.txt", "new.txt", "old.txt"}; !slices.Equal(changed, want) {
		t.Fatalf("changed %v, want %v: the rename as a deletion and an addition, and nothing the target moved", changed, want)
	}
	selectRepo := filepath.Join(t.TempDir(), "select.git")
	if err := SelectionRepo(context.Background(), tree.Dir, selectRepo, checked.Head); err != nil {
		t.Fatal(err)
	}
	if got := testgit.Git(t, selectRepo, "rev-parse", "HEAD"); got != checked.Head {
		t.Fatalf("the selection repository's HEAD is %s, want the branch head %s", got, checked.Head)
	}

	t.Run("the pinned paths filter", func(t *testing.T) {
		if os.Getenv("QUALITY_REQUIRE_TOOLS") != "1" {
			t.Skip("runs the pinned dorny/paths-filter on Node; set QUALITY_REQUIRE_TOOLS=1")
		}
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
		node, err := cache.Node(context.Background(), version, digest)
		if err != nil {
			t.Fatal(err)
		}
		action, err := cache.Action(context.Background(), "dorny/paths-filter", "ceb8a2b8f2d89434be7ff52d3de7ec3738c5cc9d")
		if err != nil {
			t.Fatal(err)
		}
		filters := filepath.Join(t.TempDir(), "filters.yaml")
		if err := os.WriteFile(filters, []byte("docs:\n  - 'docs/**'\nold:\n  - 'old.txt'\nnew:\n  - 'new.txt'\ncode:\n  - '**/*.go'\nfixtures:\n  - 'fixtures/**'\n  - '!fixtures/skip.txt'\nunrelated:\n  - 'keep.txt'\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		eventPath := filepath.Join(t.TempDir(), "event.json")
		if _, err := Event(EventInputs{Checked: checked, Repository: "acme/repo", Branch: "feat/x", VarsRead: true, Workspace: tree.Dir, EventPath: eventPath, Changed: len(changed)}); err != nil {
			t.Fatal(err)
		}
		act := PathsFilter(node, action, selectRepo, checked.MergeBase)
		effect, err := act(context.Background(), run.ActionCall{
			Uses:       "dorny/paths-filter@ceb8a2b8f2d89434be7ff52d3de7ec3738c5cc9d",
			With:       map[string]string{"predicate-quantifier": "some-with-excludes", "filters": filters, "base": "", "ref": ""},
			Env:        []string{"GITHUB_EVENT_NAME=pull_request", "GITHUB_EVENT_PATH=" + eventPath, "GITHUB_WORKSPACE=" + tree.Dir, "PATH=/usr/bin:/bin", "HOME=" + t.TempDir()},
			Workspace:  tree.Dir,
			RunnerTemp: t.TempDir(),
		})
		if err != nil || effect.Failed != "" || effect.Incomplete != "" {
			t.Fatalf("the paths filter: %v %+v", err, effect)
		}
		want := map[string]string{"docs": "true", "old": "true", "new": "true", "code": "false", "fixtures": "false", "unrelated": "false"}
		for k, v := range want {
			if effect.Outputs[k] != v {
				t.Errorf("filter %s = %q, want %q (outputs %v)", k, effect.Outputs[k], v, effect.Outputs)
			}
		}
		if effect.Tools["dorny/paths-filter"] == "" || effect.Tools["node"] != version {
			t.Errorf("tools %v", effect.Tools)
		}
	})
}

// The changes job's base step, the real helper, names the checked merge's first parent, the
// target, and the generation the step after it runs diffs that base against the merge.
func TestFilterGenerationUsesTargetFirstParent(t *testing.T) {
	helper, err := os.ReadFile(filepath.Join(repoRoot(t), ".github/scripts/edited-migrations-base.sh"))
	if err != nil {
		t.Fatal(err)
	}
	fetchHelper, err := os.ReadFile(filepath.Join(repoRoot(t), ".github/scripts/fetch-depth-if-shallow.sh"))
	if err != nil {
		t.Fatal(err)
	}
	workflow := `name: CI
on:
  pull_request:
jobs:
  changes:
    runs-on: x
    outputs:
      base: ${{ steps.base.outputs.sha }}
      generated: ${{ steps.generate.outputs.diff }}
      fast: ${{ steps.filter.outputs.fast }}
    steps:
      # prepush: prepare
      - id: base
        run: |
          sha=$(.github/scripts/edited-migrations-base.sh)
          echo "sha=$sha" >> "$GITHUB_OUTPUT"
      # prepush: prepare
      - id: generate
        env:
          CI_FILTERS_BASE: ${{ steps.base.outputs.sha }}
        run: echo "diff=$(git diff --name-only "$CI_FILTERS_BASE" HEAD | tr '\n' ' ')" >> "$GITHUB_OUTPUT"
      # prepush: prepare
      - id: filter
        uses: dorny/paths-filter@ceb8a2b8f2d89434be7ff52d3de7ec3738c5cc9d
        with:
          filters: f.yaml
  lint:
    needs: changes
    runs-on: x
    steps:
      # prepush: check
      - name: Read the base
        run: test "${{ needs.changes.outputs.base }}" = "$(git rev-parse HEAD^1)"
`
	co := newCheckout(t, map[string]string{
		".github/workflows/ci.yaml":                 workflow,
		".github/scripts/edited-migrations-base.sh": string(helper),
		".github/scripts/fetch-depth-if-shallow.sh": string(fetchHelper),
		"a.txt": "a\n",
	})
	for _, f := range []string{".github/scripts/edited-migrations-base.sh", ".github/scripts/fetch-depth-if-shallow.sh"} {
		if err := os.Chmod(filepath.Join(co.seed, f), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	testgit.Commit(t, co.seed, nil, nil, "executable helpers")
	testgit.Git(t, co.seed, "push", "-q", co.origin, "HEAD:refs/heads/main")
	testgit.Git(t, co.caller, "pull", "-q", "--rebase", "origin", "main")
	testgit.Commit(t, co.caller, map[string]string{"b.txt": "b\n"}, nil, "the change")
	target := co.moveTarget(t, map[string]string{"c.txt": "c\n"})
	tree, checked := co.checked(t)
	if checked.Target != target {
		t.Fatalf("checked target %s, want the moved tip %s", checked.Target, target)
	}
	plan, err := Load(context.Background(), tree.Dir)
	if err != nil {
		t.Fatal(err)
	}
	sel, err := Event(EventInputs{Checked: checked, Repository: "acme/repo", Branch: "feat/x", VarsRead: true, Workspace: tree.Dir, EventPath: filepath.Join(t.TempDir(), "event.json"), Changed: 1})
	if err != nil {
		t.Fatal(err)
	}
	res, err := run.ExecuteCI(context.Background(), plan, sel, run.ExecOptions{
		Workspace: tree.Dir, Home: t.TempDir(), Out: t.TempDir(), Jobs: 2,
		BasePath: filepath.SplitList(os.Getenv("PATH")),
		Actions: map[string]run.LocalAction{"dorny/paths-filter": func(context.Context, run.ActionCall) (run.ActionEffect, error) {
			return run.ActionEffect{Outputs: map[string]string{"fast": "true", "changes": `["fast"]`}}, nil
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict != run.StepPassed {
		t.Fatalf("verdict %s: %v", res.Verdict, res.Reasons)
	}
	if got := res.Filters.Changes["base"]; got != target {
		t.Fatalf("the generation's base is %s, want the target %s (the merge's first parent)", got, target)
	}
	if got := strings.Fields(res.Filters.Changes["generated"]); !slices.Equal(got, []string{"b.txt"}) {
		t.Fatalf("the generation diffs %v from its base to the merge, want the change's b.txt alone", got)
	}
}

// fakeGH is a gh that answers `gh api <path>` from answers, by path, and exits 1 for a path it
// does not hold.
func fakeGH(t *testing.T, answers map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	var script strings.Builder
	script.WriteString("#!/bin/sh\n")
	script.WriteString("[ \"$1\" = api ] || exit 2\ncase \"$2\" in\n")
	for path, body := range answers {
		file := filepath.Join(dir, strings.NewReplacer("/", "_", "?", "_", "&", "_", "=", "_", ":", "_").Replace(path))
		if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		script.WriteString("'" + path + "') cat '" + file + "' ;;\n")
	}
	script.WriteString("*) echo \"gh: Not Found (HTTP 404)\" >&2; exit 1 ;;\nesac\n")
	gh := filepath.Join(dir, "gh")
	if err := os.WriteFile(gh, []byte(script.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	return gh
}

func TestPullRequestAndVariablesAreReadFromGitHub(t *testing.T) {
	gh := fakeGH(t, map[string]string{
		"repos/acme/repo/pulls?head=acme%3Afeat%2Fx&state=open&per_page=100":    `[{"number":9,"draft":false,"base":{"ref":"other"},"labels":[]},{"number":7,"draft":false,"base":{"ref":"main","sha":"b0"},"labels":[{"name":"lane:test"},{"name":"full-ci"}]}]`,
		"repos/acme/repo/pulls?head=acme%3Afeat%2Fnone&state=open&per_page=100": `[]`,
		"repos/acme/repo/actions/variables?per_page=100":                        `{"total_count":1,"variables":[{"name":"QUALITY_REPORT","value":"off"}]}`,
	})
	ctx := context.Background()
	pr, err := ReadPullRequest(ctx, gh, "acme/repo", "feat/x", "main")
	if err != nil || pr == nil || pr.Number != 7 || pr.BaseSHA != "b0" || !slices.Equal(pr.Labels, []string{"lane:test", "full-ci"}) {
		t.Fatalf("ReadPullRequest = %+v, %v; want #7 into main, base sha b0, with its two labels", pr, err)
	}
	if pr, err := ReadPullRequest(ctx, gh, "acme/repo", "feat/none", "main"); err != nil || pr != nil {
		t.Fatalf("a branch with no pull request reads %+v, %v; want none", pr, err)
	}
	if _, err := ReadPullRequest(ctx, gh, "acme/repo", "feat/unreadable", "main"); err == nil {
		t.Fatal("a refused read of the pull requests is no error")
	}
	vars, err := ReadVariables(ctx, gh, "acme/repo")
	if err != nil || vars["QUALITY_REPORT"] != "off" {
		t.Fatalf("ReadVariables = %v, %v", vars, err)
	}
	if _, err := ReadVariables(ctx, gh, "acme/other"); err == nil {
		t.Fatal("a refused read of the variables is no error")
	}
}
