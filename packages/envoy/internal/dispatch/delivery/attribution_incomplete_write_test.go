package delivery

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// TestAMergedRowAlreadyCreditedIsReadAgainAfterAnIncompleteWrite: main's #6058 widened
// pull_request_heads_merged_unread to every merged row no read has reached, whatever its issue,
// because its merged arm read a merged row only while it was credited to nobody: a merged row that
// an incomplete write left crediting an earlier read's issue was offered again never, and a pull
// request edited before its merge kept that issue for good.
//
// This build has no merged arm and reads no such index: the facts line takes each open or merged
// results row whose texts are not current or whose commit messages are not read, whatever its
// issue (factsLineJudged, Reconcile.readFactsLine). The two shapes an incomplete write leaves are
// here, each on a merged row already credited to GDGT-647: texts whose messages a refused read
// left unread, and texts that describe another head, which an event-time guard that kept the
// stored row leaves behind. One pass reads each from GitHub and the credit moves to the issue the
// whole text names.
func TestAMergedRowAlreadyCreditedIsReadAgainAfterAnIncompleteWrite(t *testing.T) {
	fastPageRetries(t)
	for _, tc := range []struct {
		name   string
		number int
		// leave is the write the incomplete one left behind on the stored texts of the read that
		// credited the row: its messages unread, or texts of another head.
		leave string
	}{
		{
			name:   "the messages of its texts are not read",
			number: 601,
			leave:  `update pull_request_texts set commit_messages = null where repo = 'acme/gadgets' and number = $1`,
		},
		{
			name:   "its texts describe another head",
			number: 602,
			leave:  `update pull_request_texts set head_sha = 'dddddddddddddddddddddddddddddddddddddddd' where repo = 'acme/gadgets' and number = $1`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			issues := seedFirstSourceIssues(t, ctx, pool)
			seedDeliverySettings(t, ctx, pool)
			// The merge as a read credited it: the body's trailer names GDGT-647.
			pull := firstSourcePull{
				title: "feat: the work", body: "Dispatch: " + issues.bystander, branch: "topic",
				commits: []string{"Do the work"}, merged: true,
			}
			fake := newFakeGitHub(t)
			serveFirstSourcePull(t, fake, tc.number, &pull)
			if _, _, err := unrenamed().RefreshPullRequestHead(ctx, pool, fake.newTestClient(), nil, "acme/gadgets", tc.number, time.Now()); err != nil {
				t.Fatalf("read #%d at its merge: %v", tc.number, err)
			}
			storeFirstSourceDelivery(t, ctx, pool, tc.number, pull, nil)
			if _, err := unrenamed().SyncAttributions(ctx, pool); err != nil {
				t.Fatalf("write the issue of every stored pull request: %v", err)
			}
			if stored := storedAttributionOf(t, ctx, pool, "acme/gadgets", tc.number); stored != issues.bystander+" by title_body" {
				t.Fatalf("the merged row stores %s, want %s by title_body", stored, issues.bystander)
			}

			// The edit, and the incomplete write that followed it: GitHub holds the edited text,
			// and the stored rows are what that write left.
			pull.body, pull.updated = "Dispatch: "+issues.own, "2026-11-28T13:30:00Z"
			if _, err := pool.Exec(ctx, tc.leave, tc.number); err != nil {
				t.Fatalf("leave #%d as the incomplete write left it: %v", tc.number, err)
			}
			if answer := creditedTo(readHead(t, unrenamed(), ctx, pool, "acme/gadgets", tc.number).IssueKey); answer == issues.own {
				t.Fatalf("#%d already answers %s before the pass, so the pass proves nothing", tc.number, issues.own)
			}

			if err := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), unrenamed()).
				reconcilePullRequestHeads(ctx, time.Now(), newAbsenceBudget()); err != nil {
				t.Fatalf("one reconcile pass: %v", err)
			}
			head := creditedTo(readHead(t, unrenamed(), ctx, pool, "acme/gadgets", tc.number).IssueKey)
			if timeline := timelineIssueOf(t, ctx, pool, "acme/gadgets", tc.number); head != issues.own || timeline != issues.own {
				t.Fatalf("after one pass the merged #%d is credited to %q on its results row and %q on its timeline row, want both %s: the facts line reads a merged row whatever its issue",
					tc.number, head, timeline, issues.own)
			}
			if headSetHolds(t, ctx, pool, issues.bystander, tc.number) {
				t.Fatalf("%s's head set still holds the merged #%d after the pass", issues.bystander, tc.number)
			}
		})
	}
}

// TestARateLimitedCommitReadWritesTheHeadIncompleteForEveryAction: the commit messages are the one
// source a head write reads with a call of its own, and GitHub can answer that call with a rate
// limit on any `pull_request` action, not only on an edit after a merge. The write then stores the
// head and its texts without the messages (storePullRequestFacts), which leaves the pull request in
// the facts line, and hands the envelope back so the read is owed: the statement answers that the
// issue is not known until a later read stores the messages, and no reader credits it meanwhile.
// One pass after the limit lifts credits it from its commit messages.
func TestARateLimitedCommitReadWritesTheHeadIncompleteForEveryAction(t *testing.T) {
	fastPageRetries(t)
	for _, tc := range []struct {
		action string
		merged bool
		number int
	}{
		{action: "opened", number: 611},
		{action: "synchronize", number: 612},
		{action: "edited", number: 613},
		{action: "closed", merged: true, number: 614},
	} {
		t.Run(tc.action, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			issues := seedFirstSourceIssues(t, ctx, pool)
			seedDeliverySettings(t, ctx, pool)
			// Only the commit messages name an issue, so every write reads them.
			pull := firstSourcePull{
				title: "feat: the work", body: "The work, described.", branch: "topic",
				commits: []string{"Do the work\n\nDispatch: " + issues.own}, merged: tc.merged,
			}
			fake := newFakeGitHub(t)
			limited := true
			serveFirstSourcePullIn(t, fake, "acme/gadgets", tc.number, &pull, func(w http.ResponseWriter) bool {
				if !limited {
					return false
				}
				w.Header().Set("Retry-After", "60")
				w.WriteHeader(http.StatusForbidden)
				return true
			})
			intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, unrenamed())
			settings := DeliverySettings{DeployRepo: "acme/widgets", PopulationAuthors: []string{"octocat"}}
			if _, err := intake.handlePullRequestEnvelope(ctx, &settings, firstSourceEnvelope(t, "acme/gadgets", tc.number, tc.action, pull)); err == nil {
				t.Fatalf("the rate-limited %s envelope of #%d was acknowledged, want it handed back so the read is owed", tc.action, tc.number)
			}
			texts, found := storedTextsOf(t, ctx, pool, "acme/gadgets", tc.number)
			if !found || texts.messagesRead {
				t.Fatalf("after the rate-limited %s of #%d its texts are stored %v with the messages read %v, want them stored with the messages not read",
					tc.action, tc.number, found, texts.messagesRead)
			}
			if answer := answerOf(t, unrenamed(), ctx, pool, "acme/gadgets", tc.number); answer != "nobody from none, no facts" {
				t.Fatalf("after the rate-limited %s of #%d the statement answers %q, want %q", tc.action, tc.number, answer, "nobody from none, no facts")
			}
			if headSetHolds(t, ctx, pool, issues.own, tc.number) {
				t.Fatalf("%s's head set holds #%d while its commit messages are not read", issues.own, tc.number)
			}

			limited = false
			if err := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), unrenamed()).
				reconcilePullRequestHeads(ctx, time.Now(), newAbsenceBudget()); err != nil {
				t.Fatalf("one reconcile pass after the %s: %v", tc.action, err)
			}
			if head := creditedTo(readHead(t, unrenamed(), ctx, pool, "acme/gadgets", tc.number).IssueKey); head != issues.own {
				t.Fatalf("after one pass the %s of #%d leaves it credited to %q, want %s from its commit messages", tc.action, tc.number, head, issues.own)
			}
		})
	}
}
