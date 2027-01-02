package vcs

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/moves/internal/testrepo"
)

func TestRunQuotesGitArgumentsAndStderr(t *testing.T) {
	t.Parallel()
	dir := testrepo.Init(t, map[string]string{"f.txt": "f\n"})
	const missing = "ordinary name café"
	args := []string{"show", "--no-patch", missing}

	_, err := run(testrepo.Context(context.Background()), dir, "git", args...)
	if err == nil {
		t.Fatal("run succeeded for a missing Git revision")
	}
	diagnostic := err.Error()
	if !strings.HasPrefix(diagnostic, `git "show", "--no-patch", "ordinary name caf\u00e9":`) {
		t.Fatalf("run did not quote Git arguments with ASCII escapes: %q", diagnostic)
	}
	if strings.Count(diagnostic, `ordinary name caf\u00e9`) != 2 {
		t.Fatalf("run did not also escape the revision in Git stderr: %q", diagnostic)
	}
	if strings.Contains(diagnostic, missing) {
		t.Fatalf("run did not render the Git diagnostic as ASCII-only text: %q", diagnostic)
	}
}

func TestWholeSplitRecoveryNext(t *testing.T) {
	t.Parallel()
	const id = "20261201150000-guide"
	for _, adapter := range []struct {
		name string
		co   Checkout
	}{
		{"git", &gitCheckout{root: "/checkout"}},
		{"jj", &jjCheckout{root: "/checkout"}},
	} {
		for _, tc := range []struct {
			name                 string
			kindOnly, formatting bool
		}{
			{name: "unpatched map"},
			{name: "patched map", kindOnly: true},
			{name: "patched map with formatting pending", kindOnly: true, formatting: true},
		} {
			t.Run(adapter.name+"/"+tc.name, func(t *testing.T) {
				m := Merge{Target: "main", Unsplit: []SplitRecovery{{ID: id, KindOnly: tc.kindOnly, FormatPending: tc.formatting}}}
				next := adapter.co.Next(Conflicted, m)
				apply := "legion-carry -C '/checkout' apply " + id
				if tc.kindOnly {
					apply = "legion-carry -C '/checkout' apply --kind-only " + id
				}
				if !strings.Contains(next, apply) {
					t.Fatalf("Next has no recovery command %q:\n%s", apply, next)
				}
				if tc.formatting {
					for _, step := range []string{"buildozer", "Gazelle", "buildifier", "biome", "Formatting left pending by a patch conflict"} {
						if !strings.Contains(next, step) {
							t.Fatalf("Next omits pending formatting step %q:\n%s", step, next)
						}
					}
					quoted := false
					for command := range strings.SplitSeq(next, "`") {
						if quoted && strings.Contains(command, apply) && (strings.Contains(command, " commit ") || strings.Contains(command, " describe ")) {
							t.Fatalf("Next commits the kind-only split before the pending formatter steps:\n%s", next)
						}
						quoted = !quoted
					}
				}
			})
		}
	}
}
