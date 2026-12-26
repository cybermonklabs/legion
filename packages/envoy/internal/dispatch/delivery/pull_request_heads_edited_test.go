package delivery

import (
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// TestAnEditedEnvelopeAtAnUnchangedHeadReadsItsCommitListAndNothingElse: #N's issue comes from its
// commit's `Dispatch:` trailer, so each of its events reads the commit list: an intake's read
// takes its base from the envelope, which no list names, so the write files no keys and stores no
// digest (readCommitKeys, readInputsOf), and the next event has nothing to keep. The edit at the
// unchanged head and base reads that list and nothing else, no pull request and no repository, and
// the row keeps the issue its commit names; an edit that moves the base, and one at a head no read
// saw, each read it again. Once an intake reads the head's own commits through GitHub's comparison
// of the base and the head, which names both (dispatch://INFRA-10045), such a read files its keys,
// and the counts here become none for the edit at the unchanged head and one in all.
func TestAnEditedEnvelopeAtAnUnchangedHeadReadsItsCommitListAndNothingElse(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	key := seedHeadIssue(t, ctx, pool, 70)
	const (
		number = 71
		headA  = "7171717171717171717171717171717171717171"
		headB  = "7272727272727272727272727272727272727272"
	)
	fake := newFakeGitHub(t)
	var calls, commitReads atomic.Int32
	var standsAt atomic.Value
	fake.handle("GET /repos/acme/widgets/pulls/"+strconv.Itoa(number)+"/commits", func(w http.ResponseWriter, _ *http.Request) {
		commitReads.Add(1)
		head, _ := standsAt.Load().(string)
		mustEncode(t, w, []any{map[string]any{"sha": head, "commit": map[string]any{"message": "fix: the typo\n\nDispatch: " + key}}})
	})
	client := newAppClient(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fake.mux.ServeHTTP(w, r)
	}})
	intake := newIntake(tuningFor(t), nil, pool, nil, client, nil, nil, NewAttributor())
	deliver := func(action, head, base, title string) int32 {
		t.Helper()
		standsAt.Store(head)
		before := calls.Load()
		payload := map[string]string{
			"kind": "pr", "action": action, "repo": "acme/widgets", "number": strconv.Itoa(number),
			"title": title, "body": "", "head_ref": "fix/typo", "head_repo": "acme/widgets",
			"head_sha": head, "base_ref": base, "state": "open", "merged": "false",
			"url": "https://github.com/acme/widgets/pull/" + strconv.Itoa(number), "updated_at": "2026-12-16T12:00:00Z",
		}
		if _, err := intake.handlePullRequestEnvelope(ctx, nil, payload); err != nil {
			t.Fatalf("handle the %s envelope at %s on %s: %v", action, head[:7], base, err)
		}
		return calls.Load() - before
	}
	requireCreditedByTheCommit := func(when string) {
		t.Helper()
		row := readHead(t, ctx, pool, "acme/widgets", number)
		if row.IssueKey == nil || *row.IssueKey != key || row.AttributionSource != string(deliverydata.AttributionSourceCommitMessage) {
			t.Fatalf("%s: #%d is credited to %v by %q; want %s by its commit's trailer", when, number, row.IssueKey, row.AttributionSource, key)
		}
	}

	deliver("opened", headA, "main", "fix: the typo")
	if reads := commitReads.Load(); reads != 1 {
		t.Fatalf("the opened envelope read the commits %d times; want 1", reads)
	}
	requireCreditedByTheCommit("after the opened envelope")

	if made := deliver("edited", headA, "main", "fix: the typo in the README"); made != 1 {
		t.Fatalf("the edited envelope at an unchanged head and base made %d calls to GitHub; want 1, its commit list: an intake's read is of a base no list names, so it files no keys and stores no digest (readCommitKeys, readInputsOf)", made)
	}
	if reads := commitReads.Load(); reads != 2 {
		t.Fatalf("the edited envelope read the commits %d times in all; want 2", reads)
	}
	requireCreditedByTheCommit("after the edited envelope")

	if deliver("edited", headA, "release", "fix: the typo in the README"); commitReads.Load() != 3 {
		t.Fatalf("the edit that moved the base read the commits %d times in all; want 3", commitReads.Load())
	}
	if deliver("edited", headB, "release", "fix: the typo in the README"); commitReads.Load() != 4 {
		t.Fatalf("the edit at a head no read saw read the commits %d times in all; want 4", commitReads.Load())
	}
	requireCreditedByTheCommit("after the controls")
}
