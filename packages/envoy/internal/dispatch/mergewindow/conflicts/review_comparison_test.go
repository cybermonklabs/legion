package conflicts_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestReviewComparisonProvesOnlyTheExactRepositoryAndRange(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	root := o.SHA("main")
	base := o.Commit(t, work, root, "New target", map[string]string{"target.txt": "target\n"})
	previous := o.Commit(t, work, root, "Previous review", map[string]string{"review.txt": "previous\n"})
	head := o.Commit(t, work, previous, "Current review", map[string]string{"review.txt": "current\n"})
	tree := o.Git(t, work, "rev-parse", root+"^{tree}")
	merged := func(message string, parents ...string) string {
		t.Helper()
		args := []string{"commit-tree", tree, "-m", message}
		for _, p := range parents {
			args = append(args, "-p", p)
		}
		commit := o.Git(t, work, args...)
		o.Push(t, work, commit)
		return commit
	}
	left, right := merged("Left merge", base, previous), merged("Right merge", previous, base)
	if bases := strings.Fields(o.Git(t, work, "merge-base", "--all", left, right)); len(bases) != 2 {
		t.Fatalf("control: fixture has %d best common ancestors, want two", len(bases))
	}
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 1))
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())
	for _, tc := range []struct {
		name, base, head, previous, want string
		ambiguous                        bool
		ancestor                         *bool
	}{
		{name: "full", base: base, head: head, want: root},
		{name: "incremental", base: base, head: head, previous: previous, want: root, ancestor: new(true)},
		{name: "previous diverged", base: base, head: head, previous: base, want: root, ancestor: new(false)},
		{name: "no previous proof", base: base, head: head, previous: strings.Repeat("1", 40), want: root},
		{name: "ambiguous", base: left, head: right, ambiguous: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			subject := conflicts.ReviewSubject{Repo: mergewindowtest.Repo, RepositoryID: 91, Base: tc.base, Head: tc.head, Previous: tc.previous}
			got, err := client.ReviewComparison(t.Context(), conflicts.ReviewRequest{ReviewSubject: subject})
			if err != nil || got.Subject != subject || got.MergeBase != tc.want || got.Ambiguous != tc.ambiguous ||
				(got.PreviousAncestor == nil) != (tc.ancestor == nil) || tc.ancestor != nil && *got.PreviousAncestor != *tc.ancestor {
				t.Fatalf("comparison = %+v (%v), want base %s ambiguous=%t and previous ancestry %v", got, err, tc.want, tc.ambiguous, tc.ancestor)
			}
		})
	}
}

func TestReviewComparisonRefusesAnotherSubject(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/review-comparison" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"subject":{"repo":"o/r","repository_id":12,"base":"1111111111111111111111111111111111111111","head":"2222222222222222222222222222222222222222"},"merge_base":"1111111111111111111111111111111111111111"}`))
	}))
	defer server.Close()
	client := conflicts.NewClient(server.URL, server.Client())
	if _, err := client.ReviewComparison(t.Context(), conflicts.ReviewRequest{ReviewSubject: conflicts.ReviewSubject{
		Repo: "o/r", RepositoryID: 13, Base: strings.Repeat("1", 40), Head: strings.Repeat("2", 40),
	}}); err == nil || !strings.Contains(err.Error(), "inconsistent review evidence") {
		t.Fatalf("response for the wrong repository identity returned %v", err)
	}
}
