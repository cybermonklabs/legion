package mergebot_test

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func rigPull(r *stagingRig, n int) *mergewindow.PullRequest {
	s := &r.readiness.Snapshot
	return &s.PullRequests[slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == n })]
}

func dropAdmission(r *stagingRig, n int) {
	e := &r.readiness.Evaluation
	e.Admissions = slices.DeleteFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == n })
}

// A landing refuses a member at once, before it waits for the stored observations of its members,
// where no later observation or window pass can admit the member at the head its staging tested:
// a member in the merge queue at that head, also where its rank is not read, and a member that the
// window no longer reads, such as a closed one.
func TestALandingRefusesAtOnceAMemberNoLaterPassCanAdmit(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(r *stagingRig)
		want string
	}{
		{"in the merge queue at its head, its rank not read", func(r *stagingRig) {
			p := rigPull(r, 2)
			p.Queued, p.QueueHead, p.Rank.Known = true, p.Head, false
			dropAdmission(r, 2)
		}, "member #2 has no current window admission"},
		{"at a changed head", func(r *stagingRig) {
			rigPull(r, 3).Head = "head-3-moved"
		}, "member #3 head changed"},
		{"closed", func(r *stagingRig) {
			s := &r.readiness.Snapshot
			s.PullRequests = slices.DeleteFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 4 })
			dropAdmission(r, 4)
		}, "member #4 is absent from the latest window read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			tc.edit(r)
			r.step(t)
			if failure := landingFailure(t, r); len(g.merges()) != 0 || !strings.Contains(failure, tc.want) {
				t.Fatalf("landing: merges %v, failure %q; want no merge and a failure that says %q; log %s", g.merges(), failure, tc.want, r.logs.String())
			}
		})
	}
}

// A landing waits for a member with no admission until the window's read bound has passed since
// its staging's run passed, and its log names the member it waits for; past the bound it refuses
// the member on the newest evaluation the bot has, also where the window's recorded input changed
// since that evaluation.
func TestALandingRefusesAMemberWithNoAdmissionPastItsBoundWhateverTheWindowsInput(t *testing.T) {
	for _, tc := range []struct {
		name    string
		age     string
		input   string
		refused bool
	}{
		{"within the bound", "14 minutes", "", false},
		{"within the bound, the window's input changed", "14 minutes", "a later input", false},
		{"past the bound", "16 minutes", "", true},
		{"past the bound, the window's input changed", "16 minutes", "a later input", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			dropAdmission(r, 2)
			if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set tested_at=now()-$2::interval where repo=$1`, stagingRepo, tc.age); err != nil {
				t.Fatal(err)
			}
			if tc.input != "" {
				if _, err := r.p.Exec(t.Context(), `update merge_window_passes set completed=$2, pending='' where repo=$1`, stagingRepo, tc.input); err != nil {
					t.Fatal(err)
				}
			}
			r.step(t)
			failure := landingFailure(t, r)
			if tc.refused {
				if len(g.merges()) != 0 || !strings.Contains(failure, "member #2 has no current window admission") {
					t.Fatalf("landing %s after its run passed: merges %v, failure %q; want no merge and a refusal of #2 for no current window admission; log %s", tc.age, g.merges(), failure, r.logs.String())
				}
				return
			}
			if len(g.merges()) != 0 || failure != "" || !strings.Contains(r.logs.String(), "member #2 has no current window admission yet") {
				t.Fatalf("landing %s after its run passed: merges %v, failure %q; want a wait for the next window pass that the log names; log %s", tc.age, g.merges(), failure, r.logs.String())
			}
		})
	}
}

// A landing that waits for a member's admission merges its group once a later window pass admits
// the member within the bound.
func TestALandingThatWaitsForAnAdmissionLandsOnceAPassGivesIt(t *testing.T) {
	r, g := newLandingRig(t)
	e := &r.readiness.Evaluation
	kept := slices.Clone(e.Admissions)
	dropAdmission(r, 2)
	r.step(t)
	if failure := landingFailure(t, r); len(g.merges()) != 0 || failure != "" {
		t.Fatalf("landing without #2's admission: merges %v, failure %q; want a wait", g.merges(), failure)
	}
	e.Admissions = kept
	r.landSteps(t, g, 4)
	want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
	if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) {
		t.Fatalf("landing after a pass admitted #2: merges %v, staging %+v; want %v and a finished landing; log %s", got, r.first(t), want, r.logs.String())
	}
}

// A stack merge that GitHub fails with a message longer than a check run's title holds still ends
// the landing: each failure post's title fits GitHub's bound of 255 bytes as valid text, its
// summary holds the whole message, and the staging is discarded.
func TestALandingWithALongReasonPostsFailuresGitHubTakesAndEnds(t *testing.T) {
	r, g := pendingStack(t)
	message := "merge conflict between base and head: " + strings.Repeat("é", 200)
	var failures []githubapp.CheckRunPost
	g.mu.Lock()
	g.requests["request-1"].status, g.requests["request-1"].reason = mergebot.StackMergeFailed, message
	g.onPost = func(post githubapp.CheckRunPost) {
		if post.Conclusion == "failure" {
			failures = append(failures, post)
		}
	}
	g.mu.Unlock()
	for range 8 {
		if discarded(t, r) {
			break
		}
		r.step(t)
	}
	if !discarded(t, r) || g.check("head-2") != "failure" || g.check("head-3") != "failure" {
		t.Fatalf("landing whose stack merge failed with a %d-byte message: discarded %t, head-2 at %q, head-3 at %q; want both failures posted and the staging discarded; calls %v",
			len(message), discarded(t, r), g.check("head-2"), g.check("head-3"), g.calls)
	}
	for _, post := range failures {
		if len(post.Title) > 255 || !utf8.ValidString(post.Title) || !strings.Contains(post.Summary, message) {
			t.Errorf("failure post on %s: title of %d bytes, valid text %t, summary holds the message %t; want at most 255 bytes of valid text and the whole message in the summary",
				post.HeadSHA, len(post.Title), utf8.ValidString(post.Title), strings.Contains(post.Summary, message))
		}
	}
}
