package delivery

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// attributionEvent is one stored issue.pull_request_attribution_changed event, as the API and the
// issue's timeline read it.
type attributionEvent struct {
	Seq     int
	Actor   model.Actor
	Notify  bool
	Payload struct {
		Repo   string  `json:"repo"`
		Number int     `json:"number"`
		URL    string  `json:"url"`
		From   *string `json:"from"`
		To     *string `json:"to"`
		Source string  `json:"source"`
		Reason string  `json:"reason"`
	}
}

// attributionEvents reads one issue's stored attribution events, oldest first.
func attributionEvents(t *testing.T, ctx context.Context, pool *store.Pool, issue string) []attributionEvent {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select seq, actor, notify, payload from events where issue_key = $1 and type = $2 order by id
	`, issue, AttributionEventType)
	if err != nil {
		t.Fatalf("read the events of %s: %v", issue, err)
	}
	defer rows.Close()
	var found []attributionEvent
	for rows.Next() {
		var event attributionEvent
		var actor, payload []byte
		if err := rows.Scan(&event.Seq, &actor, &event.Notify, &payload); err != nil {
			t.Fatalf("scan an event of %s: %v", issue, err)
		}
		if err := json.Unmarshal(actor, &event.Actor); err != nil {
			t.Fatalf("decode an event actor: %v", err)
		}
		if err := json.Unmarshal(payload, &event.Payload); err != nil {
			t.Fatalf("decode an event payload: %v", err)
		}
		found = append(found, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the events of %s: %v", issue, err)
	}
	return found
}

// attributedHeadRow is the head of an open pull request attributed to issue, complete, so the
// write may replace what the row holds.
func attributedHeadRow(number int, issue *string, source attributionSource) PullRequestHead {
	head := PullRequestHead{
		Repo: "acme/widgets", Number: number, HeadSHA: "7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a",
		HeadRef: "legion/work", BaseRef: "main", State: "open", IssueKey: issue,
		AttributionSource: string(source), AttributionComplete: true, Title: "feat: the work",
		AttributionReason: noAttributionReason,
		URL:               "https://github.com/acme/widgets/pull/" + strconv.Itoa(number),
	}
	if source == sourceBranch {
		head.AttributionReason = "the head branch " + head.HeadRef
	} else if issue != nil {
		head.Title = *issue + ": the work"
		head.AttributionReason = *issue + " mentioned in the title"
	}
	return head
}

// TestAnAttributionThatMovesIsRecordedOnBothIssues: a write that moves a pull request from one
// issue to another appends one event on the issue it left and one on the issue it reached, each
// naming both sides and the source that decided the new one. The issue's results are measured
// against the heads attributed to it (HeadsAttributedTo), so a move changes what both issues are
// measured against, and R8 of INFRA-1522 asks that neither change without a record of it.
func TestAnAttributionThatMovesIsRecordedOnBothIssues(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	left := seedHeadIssue(t, ctx, pool, 70)
	reached := seedHeadIssue(t, ctx, pool, 71)
	broker := events.NewBroker()

	if err := UpsertPullRequestHead(ctx, pool, broker, attributedHeadRow(170, &left, sourceTitleBody)); err != nil {
		t.Fatalf("store the head attributed to %s: %v", left, err)
	}
	// Reaching an issue from nobody is a move too: one event, on the issue it reached.
	first := attributionEvents(t, ctx, pool, left)
	if len(first) != 1 || first[0].Payload.From != nil || first[0].Payload.To == nil || *first[0].Payload.To != left {
		t.Fatalf("%s carries %+v, want one event reaching it from nobody", left, first)
	}
	if first[0].Actor != AttributionEventActor || first[0].Notify || first[0].Seq <= 0 {
		t.Fatalf("the event's actor %+v, notify %v, seq %d; want the delivery-attribution system actor, quiet, a positive sequence",
			first[0].Actor, first[0].Notify, first[0].Seq)
	}

	if err := UpsertPullRequestHead(ctx, pool, broker, attributedHeadRow(170, &reached, sourceBranch)); err != nil {
		t.Fatalf("move the head to %s: %v", reached, err)
	}
	moved := attributionEvents(t, ctx, pool, left)
	if len(moved) != 2 {
		t.Fatalf("%s carries %d events, want 2: the one that credited it and the one that moved the pull request away", left, len(moved))
	}
	reachedEvents := attributionEvents(t, ctx, pool, reached)
	if len(reachedEvents) != 1 {
		t.Fatalf("%s carries %d events, want 1: the move that reached it", reached, len(reachedEvents))
	}
	for _, event := range []attributionEvent{moved[1], reachedEvents[0]} {
		if event.Payload.From == nil || *event.Payload.From != left {
			t.Errorf("the move's `from` = %v, want %s", event.Payload.From, left)
		}
		if event.Payload.To == nil || *event.Payload.To != reached {
			t.Errorf("the move's `to` = %v, want %s", event.Payload.To, reached)
		}
		if event.Payload.Source != string(sourceBranch) {
			t.Errorf("the move's source = %q, want %q", event.Payload.Source, sourceBranch)
		}
		if event.Payload.Reason != "the head branch legion/work" {
			t.Errorf("the move's reason = %q, want the deciding head branch", event.Payload.Reason)
		}
		if event.Payload.Repo != "acme/widgets" || event.Payload.Number != 170 {
			t.Errorf("the move names %s#%d, want acme/widgets#170", event.Payload.Repo, event.Payload.Number)
		}
	}

	// A pull request that reaches nobody records that too, on the issue it left alone.
	if err := UpsertPullRequestHead(ctx, pool, broker, attributedHeadRow(170, nil, sourceNone)); err != nil {
		t.Fatalf("uncredit the head: %v", err)
	}
	uncredited := attributionEvents(t, ctx, pool, reached)
	if len(uncredited) != 2 || uncredited[1].Payload.To != nil {
		t.Fatalf("%s carries %+v, want a second event leaving it credited to nobody", reached, uncredited)
	}
}

// TestAnAttributionMoveWaitsForItsIssuesOutsideItsTransaction holds the issue a head write moves a
// pull request to, in another session, for storetest.HeldWaitSpan once the write's backend queues
// behind it (UpsertPullRequestHead), under each owner lock protocol (requireHeldDeliveryRunOutside):
// this build's owner lock, or, beside an earlier build, that build's writer's hold of the issue's
// row. The write tries both issues of the move inside its transaction (store.TryOwnerLocks), rolls
// back on finding that one held, and waits for that one outside any transaction: on the hold's
// statement with no transaction older than storetest.HeldWaitTransactionBound, its wait and its
// event append in different virtualtransactions. Once the lock is given back it writes again and
// records the move on the issue it reached.
func TestAnAttributionMoveWaitsForItsIssuesOutsideItsTransaction(t *testing.T) {
	// Not parallel: it checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold.
	for _, protocol := range heldOwnerProtocols {
		t.Run(protocol.name, func(t *testing.T) { requireHeldDeliveryRunOutside(t, protocol, readyHeldHeadMove) })
	}
}

// readyHeldHeadMove is a head row credited to one issue and the head write that moves it to
// another (UpsertPullRequestHead). The write upserts its head row before it tries the owners: the
// write the reached issue's owner guards is the move's event append.
func readyHeldHeadMove(t *testing.T) heldDeliveryRun {
	t.Helper()
	database := storetest.Open(t)
	pool, ctx := database.Pool, t.Context()
	left := seedHeadIssue(t, ctx, pool, 74)
	reached := seedHeadIssue(t, ctx, pool, 75)
	broker := events.NewBroker()
	if err := UpsertPullRequestHead(ctx, pool, broker, attributedHeadRow(174, &left, sourceTitleBody)); err != nil {
		t.Fatalf("store the head attributed to %s: %v", left, err)
	}
	return heldDeliveryRun{
		database: database,
		owner:    store.IssueOwner(reached),
		writes:   "events",
		run: func(ctx context.Context) error {
			return UpsertPullRequestHead(ctx, pool, broker, attributedHeadRow(174, &reached, sourceBranch))
		},
		wrote: func(t *testing.T) bool {
			return len(attributionEvents(t, context.Background(), pool, reached)) == 1
		},
	}
}

// TestAnAttributionMoveRecordsTheDecidingInput reads the actual inputs through the complete head
// refresh and checks the move's reason on both the issue left and the issue reached.
func TestAnAttributionMoveRecordsTheDecidingInput(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	for i, tc := range []struct {
		name, reason string
		pull         firstSourcePull
		want         string
	}{
		{"body trailer", `the body's trailer "dIsPaTcH:\t` + issues.own + `"`,
			firstSourcePull{body: "\t dIsPaTcH:\t" + issues.own + " \t\nDispatch: " + issues.other, branch: "topic"}, issues.own},
		{"commit trailer", `the trailer "Dispatch: ` + issues.own + `" of commit 2 of 3`,
			firstSourcePull{body: "Follows " + issues.bystander, branch: "topic",
				commits: []string{"dispatch: " + issues.own, "Do the work\n\n Dispatch: " + issues.own + "\t", "Again\n\nDispatch: " + issues.own}}, issues.own},
		{"branch", "the head branch legion/gdgt-48",
			firstSourcePull{body: "Dispatch: " + issues.other, branch: "legion/gdgt-48"}, issues.own},
		{"another repository", `the trailer "Dispatch: ` + issues.other + `" of commit 1 of 1, but ` + issues.other + " is not an issue of acme/gadgets",
			firstSourcePull{body: "Works on " + issues.own + "\n> Evidence: " + issues.bystander, branch: "topic",
				commits: []string{"Do the work\n\nDispatch: " + issues.other}}, ""},
		{"no candidate", noAttributionReason,
			firstSourcePull{branch: "topic", commits: []string{"Tidy"}}, ""},
		{"control characters", `the body's trailer "Dispatch: ` + issues.own + `\x00\x1b[0m"`,
			firstSourcePull{body: "Dispatch: " + issues.own + "\x00\x1b[0m", branch: "topic"}, issues.own},
		{"commit control characters", `the trailer "Dispatch: ` + issues.own + `\x00\x1b[0m" of commit 1 of 1`,
			firstSourcePull{body: "Follows " + issues.bystander, branch: "topic",
				commits: []string{"Do the work\n\nDispatch: " + issues.own + "\x00\x1b[0m"}}, issues.own},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Not parallel: each row reads and writes the test's shared issues' event streams.
			number := 1800 + i
			head := PullRequestHead{
				Repo: "acme/gadgets", Number: number, HeadSHA: firstSourceHead(number), HeadRef: "topic", BaseRef: "main",
				State: "open", IssueKey: &issues.bystander, AttributionSource: string(sourceTitleBody), AttributionComplete: true,
				AttributionReason: issues.bystander + " mentioned in the title", URL: firstSourceURL(number),
			}
			if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
				t.Fatalf("seed the head: %v", err)
			}
			fake := newFakeGitHub(t)
			pull := tc.pull
			serveFirstSourcePull(t, fake, number, &pull)
			if err := NewAttributor().RefreshPullRequestHead(ctx, pool, fake.newTestClient(), events.NewBroker(), nil, "acme/gadgets", number, time.Now()); err != nil {
				t.Fatalf("refresh the head: %v", err)
			}
			owners := []string{issues.bystander}
			if tc.want != "" {
				owners = append(owners, tc.want)
			}
			for _, owner := range owners {
				found := attributionEvents(t, ctx, pool, owner)
				event := found[len(found)-1].Payload
				if event.Number != number || event.Reason != tc.reason || creditedTo(event.From) != issues.bystander || creditedTo(event.To) != tc.want {
					t.Errorf("%s's move = %+v, want #%d from %s to %q because %q", owner, event, number, issues.bystander, tc.want, tc.reason)
				}
			}
		})
	}
}

// TestAnAttributionThatStaysIsRecordedNowhere: a write that stores the issue the row already
// holds appends nothing, and neither does a write that carries no issue at all. Every
// `pull_request` event of a pull request writes its row, and the reconcile reads each row a write
// leaves unread, so an event per write would bury each issue's timeline under writes that moved
// nothing.
func TestAnAttributionThatStaysIsRecordedNowhere(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 72)
	broker := events.NewBroker()

	if err := UpsertPullRequestHead(ctx, pool, broker, attributedHeadRow(172, &issue, sourceBranch)); err != nil {
		t.Fatalf("store the head attributed to %s: %v", issue, err)
	}
	for _, again := range []PullRequestHead{
		attributedHeadRow(172, &issue, sourceBranch),
		// The same issue from another source is no move either: the row credits the same issue.
		attributedHeadRow(172, &issue, sourceTitleBody),
	} {
		if err := UpsertPullRequestHead(ctx, pool, broker, again); err != nil {
			t.Fatalf("write the head again: %v", err)
		}
	}
	// An incomplete write cannot replace the row's issue, so it cannot move one either.
	incomplete := attributedHeadRow(172, nil, sourceNone)
	incomplete.AttributionComplete = false
	if err := UpsertPullRequestHead(ctx, pool, broker, incomplete); err != nil {
		t.Fatalf("write the head from an incomplete read: %v", err)
	}
	if found := attributionEvents(t, ctx, pool, issue); len(found) != 1 {
		t.Fatalf("%s carries %d events, want 1: only the write that first credited it moved anything", issue, len(found))
	}
	if stored := readHead(t, ctx, pool, "acme/widgets", 172); stored.IssueKey == nil || *stored.IssueKey != issue {
		t.Fatalf("the row = %+v, want it still credited to %s", stored, issue)
	}
}

// TestTheMergedArmTakesARowAnOlderRuleCredited: the one-off re-judging R8 asks for. A merged row
// an older attribution rule credited is offered to this build's rule once — under rule 1 the arm
// took the rows credited to nobody alone, which would have left a child's pull request on its
// parent for good — and a row this rule has already judged is not taken again.
func TestTheMergedArmTakesARowAnOlderRuleCredited(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	parent := seedHeadIssue(t, ctx, pool, 73)
	eventAt := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	read := time.Now().Add(-time.Hour)
	merged := func(number int) PullRequestHead {
		head := attributedHeadRow(number, &parent, sourceTitleBody)
		head.State, head.EventAt, head.CheckedAt = "merged", &eventAt, &read
		return head
	}
	// #173 was judged by the rule before this one, #174 by this one.
	for _, number := range []int{173, 174} {
		if err := UpsertPullRequestHead(ctx, pool, nil, merged(number)); err != nil {
			t.Fatalf("store the merged head #%d: %v", number, err)
		}
	}
	stampLegacyAttributionRule(t, ctx, pool, "acme/widgets", 173)

	batch, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("list the stale heads: %v", err)
	}
	var offered, judged bool
	for _, head := range batch {
		switch {
		case head.Repo == "acme/widgets" && head.Number == 173:
			offered = true
		case head.Repo == "acme/widgets" && head.Number == 174:
			judged = true
		}
	}
	if !offered {
		t.Errorf("the batch = %+v, want #173: a merged row an older rule credited is re-judged once", batch)
	}
	if judged {
		t.Errorf("the batch = %+v, want no #174: this rule has judged it already", batch)
	}
}

// One pass offers at most RejudgedHeadsPerPass of the rows a raised rule brings back, and the rest
// of the batch goes to the rows a reader meets now, the rows a write left unread. A raised rule
// offers every row of a deployment once, so without the bound the backfill would fill every pass
// until it drained, and no row an event left unread would be read meanwhile.
func TestOnePassOffersBoundedlyManyRowsARaisedRuleBroughtBack(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 75)
	eventAt := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	read := time.Now().Add(-time.Hour)
	for number := 300; number < 300+RejudgedHeadsPerPass+10; number++ {
		head := attributedHeadRow(number, &issue, sourceTitleBody)
		head.State, head.EventAt, head.CheckedAt = "merged", &eventAt, &read
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatalf("store the merged head #%d: %v", number, err)
		}
		stampLegacyAttributionRule(t, ctx, pool, "acme/widgets", number)
	}
	// An open row an event left unread: its read is what a reader of its head waits on.
	open := attributedHeadRow(400, &issue, sourceTitleBody)
	open.State, open.EventAt = "open", &eventAt
	if err := UpsertPullRequestHead(ctx, pool, nil, open); err != nil {
		t.Fatalf("store the open head: %v", err)
	}

	batch, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("list the stale heads: %v", err)
	}
	rejudged, openOffered := 0, false
	for _, head := range batch {
		if head.Number == 400 {
			openOffered = true
			continue
		}
		rejudged++
	}
	if rejudged != RejudgedHeadsPerPass {
		t.Errorf("the pass offered %d rows a raised rule brought back, want %d", rejudged, RejudgedHeadsPerPass)
	}
	if !openOffered {
		t.Errorf("the batch = %+v, want the unread open head among them: the backfill never takes the whole pass", batch)
	}
}

// A move's two events take both issues' owner locks in one statement, sorted by lock key, before
// the first append (events.Broker.LockOwners). The other writer in this test holds the issue
// whose lock sorts first, and once the move waits, takes the other. If the move locked the issue
// it left first, as its appends reach it, it would hold that lock while waiting for the one the
// test holds, and Postgres would break the cycle as a deadlock. The move runs on a connection of
// its own and the wait watches that backend (storetest.WaitForQueuedBehind), so no other backend
// queued on the lock lets the test take the second lock before the move waits.
func TestAnAttributionMoveTakesBothIssuesLocksInLockKeyOrder(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	first, second := seedHeadIssue(t, ctx, pool, 72), seedHeadIssue(t, ctx, pool, 73)
	var firstSortsFirst bool
	if err := pool.QueryRow(ctx, `select hashtext($1) < hashtext($2)`,
		store.IssueOwner(first).LockKey(), store.IssueOwner(second).LockKey()).Scan(&firstSortsFirst); err != nil {
		t.Fatalf("order the two issues' lock keys: %v", err)
	}
	low, high := first, second
	if !firstSortsFirst {
		low, high = second, first
	}
	// The move leaves the issue whose lock sorts last for the one whose lock sorts first, so its
	// own appends would reach the two in the opposite order to the lock key's.
	head := PullRequestHead{Repo: "acme/widgets", Number: 7300, URL: "https://github.com/acme/widgets/pull/7300",
		IssueKey: &low, AttributionSource: "branch"}

	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the other writer: %v", err)
	}
	defer holder.Rollback(ctx)
	if err := store.LockOwner(ctx, holder, store.IssueOwner(low)); err != nil {
		t.Fatalf("hold %s's owner lock: %v", low, err)
	}
	movePool, movePID := oneConnectionPool(t, pool)
	moved := make(chan error, 1)
	go func() {
		moved <- func() error {
			tx, err := movePool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
				_, err := writeHeadAttributionAndLinkRead(ctx, tx, batch, events.NewBroker(), head, &high, true, nil)
				return err
			}); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}()
	}()
	if early, answered := storetest.WaitForQueuedBehind(t, holder, movePID, moved); answered {
		t.Fatalf("the move answered (%v) while this test held %s's owner lock", early, low)
	}
	if err := store.LockOwner(ctx, holder, store.IssueOwner(high)); err != nil {
		t.Fatalf("the other writer could not take %s's owner lock behind %s's: %v; the move held %s's lock while "+
			"it waited for %s's, against the lock-key order", high, low, err, high, low)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the other writer: %v", err)
	}
	if err := testwait.Receive(t, "the move to finish once the other writer committed", moved); err != nil {
		t.Fatalf("the move once the other writer committed: %v", err)
	}
}
