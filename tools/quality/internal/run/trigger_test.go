package run

import "testing"

// A workflow's `on:` filters decide, as GitHub's do, whether the pull request starts it:
// https://docs.github.com/en/actions/reference/workflows-and-actions/workflow-syntax#onpushpull_requestpull_request_targetpathspaths-ignore.
func TestTriggersMatchGitHubFilters(t *testing.T) {
	wf := func(tr Trigger) *Workflow {
		return &Workflow{Path: "w.yaml", On: []string{"pull_request"}, Triggers: map[string]Trigger{"pull_request": tr}}
	}
	for _, tc := range []struct {
		name    string
		trigger Trigger
		action  string
		base    string
		changed []string
		want    bool
	}{
		{"no filter", Trigger{}, "synchronize", "main", []string{"README.md"}, true},
		{"the default types leave edited out", Trigger{}, "edited", "main", []string{"a"}, false},
		{"a listed type", Trigger{Types: []string{"edited"}}, "edited", "main", []string{"a"}, true},
		{"a type not listed", Trigger{Types: []string{"edited"}}, "synchronize", "main", []string{"a"}, false},
		{"paths match a nested file", Trigger{Paths: []string{".github/workflows/**"}}, "synchronize", "main", []string{".github/workflows/ci.yaml"}, true},
		{"paths match no file", Trigger{Paths: []string{".github/workflows/**"}}, "synchronize", "main", []string{"README.md"}, false},
		{"a later ! pattern takes a path back", Trigger{Paths: []string{".github/**", "!.github/ci-notes/**"}}, "synchronize", "main", []string{".github/ci-notes/ci.md"}, false},
		{"one path of several matches", Trigger{Paths: []string{"*.md"}}, "synchronize", "main", []string{"a/b.go", "README.md"}, true},
		{"* does not cross a slash", Trigger{Paths: []string{"*.md"}}, "synchronize", "main", []string{"docs/a.md"}, false},
		{"paths-ignore of every file", Trigger{PathsIgnore: []string{"docs/**"}}, "synchronize", "main", []string{"docs/a.md"}, false},
		{"paths-ignore of some files", Trigger{PathsIgnore: []string{"docs/**"}}, "synchronize", "main", []string{"docs/a.md", "a.go"}, true},
		{"a base branch listed", Trigger{Branches: []string{"main", "release/**"}}, "synchronize", "release/1.2", []string{"a"}, true},
		{"a base branch not listed", Trigger{Branches: []string{"main"}}, "synchronize", "dev", []string{"a"}, false},
		{"a base branch ignored", Trigger{BranchesIgnore: []string{"dev"}}, "synchronize", "dev", []string{"a"}, false},
	} {
		e := &executor{sel: CISelection{Event: "pull_request", Action: tc.action, TargetRef: tc.base}, opts: ExecOptions{Changed: tc.changed}}
		got, err := e.triggered(wf(tc.trigger))
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%s: triggered %v, want %v", tc.name, got, tc.want)
		}
	}
}
