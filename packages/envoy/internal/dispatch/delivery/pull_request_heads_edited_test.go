package delivery

import (
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/githubtest"
)

// TestTheHeadCommitMemoHoldsItsBound: each read of 1 MiB of messages counts 1 MiB and 1 KiB, so
// the memo holds fifteen of them in its 16 MiB; a sixteenth drops the read longest ago, and the
// others stay. A read past 1 MiB is not kept, and drops the read held before it for that pull
// request, which is no longer the newest. A memo that kept every read, or dropped the newest, fails.
func TestTheHeadCommitMemoHoldsItsBound(t *testing.T) {
	t.Parallel()
	var memo headCommitMessages
	message := strings.Repeat("m", headCommitMemoReadBytes)
	for number := 1; number <= 16; number++ {
		memo.keep("acme/widgets", number, "head", "main", []string{message})
	}
	if _, held := memo.at("acme/widgets", 1, "head", "main"); held {
		t.Fatal("the memo still holds #1's read after fifteen later reads of 1 MiB; want it dropped first")
	}
	for number := 2; number <= 16; number++ {
		if _, held := memo.at("ACME/Widgets", number, "head", "main"); !held {
			t.Fatalf("the memo dropped #%d's read; want the fifteen newest held", number)
		}
	}
	if memo.size > headCommitMemoBytes {
		t.Fatalf("the memo counts %d bytes; want at most %d", memo.size, headCommitMemoBytes)
	}
	memo.keep("acme/widgets", 16, "head", "main", []string{message + "m"})
	if _, held := memo.at("acme/widgets", 16, "head", "main"); held {
		t.Fatal("the memo holds #16's earlier read after a read of it past 1 MiB; want neither held")
	}
	if _, held := memo.at("acme/widgets", 15, "head", "other"); held {
		t.Fatal("the memo answered #15 at another base; want no answer")
	}
}

// TestAnEditedEnvelopeAtAnUnchangedHeadCallsGitHubNoMore: pull request #71's title, body and
// branch name no issue, so its head write reads its commits, and a commit's trailer credits it to
// HEAD-70. An `opened` envelope reads them once. An `edited` envelope at the same head and base
// changes its title and not its commits, and its write makes no call to GitHub at all and keeps
// the row credited to HEAD-70 by its commit. The controls each read the commits again: an edit that
// moves the base, whose commits GitHub lists against the new base, and an edit at a head no read
// of this process saw, as when the push's own envelope was missed.
func TestAnEditedEnvelopeAtAnUnchangedHeadCallsGitHubNoMore(t *testing.T) {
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
	// listed is the head GitHub lists the commits up to: the head of the envelope being handled.
	var listed atomic.Pointer[string]
	fake.handle("GET /repos/acme/widgets/pulls/"+strconv.Itoa(number)+"/commits", func(w http.ResponseWriter, _ *http.Request) {
		commitReads.Add(1)
		mustEncode(t, w, []any{map[string]any{"sha": *listed.Load(), "commit": map[string]any{"message": "fix: the typo\n\nDispatch: " + key}}})
	})
	client := newAppClient(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fake.mux.ServeHTTP(w, r)
	}})
	intake := newIntake(tuningFor(t), nil, pool, nil, client, nil, nil, NewAttributor())
	deliver := func(action, head, base, title string) int32 {
		t.Helper()
		before := calls.Load()
		listed.Store(&head)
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
		if row.IssueKey == nil || *row.IssueKey != key || row.AttributionSource != string(sourceCommitMessage) {
			t.Fatalf("%s: #%d is credited to %v by %q; want %s by its commit's trailer", when, number, row.IssueKey, row.AttributionSource, key)
		}
	}

	deliver("opened", headA, "main", "fix: the typo")
	if reads := commitReads.Load(); reads != 1 {
		t.Fatalf("the opened envelope read the commits %d times; want 1", reads)
	}
	requireCreditedByTheCommit("after the opened envelope")

	if made := deliver("edited", headA, "main", "fix: the typo in the README"); made != 0 {
		t.Fatalf("the edited envelope at an unchanged head and base made %d calls to GitHub; want none", made)
	}
	requireCreditedByTheCommit("after the edited envelope")

	if deliver("edited", headA, "release", "fix: the typo in the README"); commitReads.Load() != 2 {
		t.Fatalf("the edit that moved the base read the commits %d times in all; want 2", commitReads.Load())
	}
	if deliver("edited", headB, "release", "fix: the typo in the README"); commitReads.Load() != 3 {
		t.Fatalf("the edit at a head no read saw read the commits %d times in all; want 3", commitReads.Load())
	}
	requireCreditedByTheCommit("after the controls")
}
