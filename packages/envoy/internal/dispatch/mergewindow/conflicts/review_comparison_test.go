package conflicts_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/runlimit"
	"github.com/sjawhar/envoy/internal/testwait"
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

type notedEnds struct {
	*clocktest.Fake
	ends chan time.Time
}

func (c notedEnds) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	c.ends <- at
	return c.Fake.WithDeadline(ctx, at)
}

func TestAReviewComparisonEndsNoLaterThanTheRequestThatAskedForIt(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	root := o.SHA("main")
	base := o.Commit(t, work, root, "New target", map[string]string{"target.txt": "target\n"})
	head := o.Commit(t, work, root, "Current review", map[string]string{"review.txt": "current\n"})
	arrived := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name            string
		unlimited       bool
		left, allowed   time.Duration
		wantedMergeBase string
	}{
		{name: "a request without a run limit", unlimited: true, allowed: 2 * time.Minute, wantedMergeBase: root},
		{name: "a request with nine minutes left", left: 9 * time.Minute, allowed: 2 * time.Minute, wantedMergeBase: root},
		{name: "a request with 30 seconds left", left: 30 * time.Second, allowed: 30 * time.Second, wantedMergeBase: root},
		{name: "a request whose limit has come", left: 0, allowed: 0, wantedMergeBase: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			timing := notedEnds{Fake: clocktest.New(arrived), ends: make(chan time.Time, 1)}
			server := httptest.NewServer(conflicts.NewHandlerOn(t.TempDir(), o.URL(), 1, timing, nil))
			t.Cleanup(server.Close)
			ctx := t.Context()
			if !tc.unlimited {
				limited, end := (runlimit.Limit{Clock: clocktest.New(arrived.Add(-time.Minute)), Until: arrived.Add(tc.left)}).End(ctx)
				defer end()
				ctx = limited
			}
			subject := conflicts.ReviewSubject{Repo: mergewindowtest.Repo, RepositoryID: 91, Base: base, Head: head}
			got, err := conflicts.NewClient(server.URL, server.Client()).ReviewComparison(ctx, conflicts.ReviewRequest{ReviewSubject: subject})
			if err != nil || got.MergeBase != tc.wantedMergeBase {
				t.Fatalf("comparison = %+v (%v), want merge base %q", got, err, tc.wantedMergeBase)
			}
			if end := testwait.Receive(t, "the comparison to set its end", timing.ends); !end.Equal(arrived.Add(tc.allowed)) {
				t.Fatalf("the comparison ends %s after its request arrived, want %s", end.Sub(arrived), tc.allowed)
			}
		})
	}
}
