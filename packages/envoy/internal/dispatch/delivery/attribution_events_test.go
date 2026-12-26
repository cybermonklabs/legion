package delivery

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

func TestAnAttributionThatMovesIsRecordedOnBothIssues(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	left := seedHeadIssue(t, ctx, pool, 70)
	reached := seedHeadIssue(t, ctx, pool, 71)
	broker := events.NewBroker()

	if err := UpsertPullRequestHead(ctx, pool, broker, attributedHeadRow(170, &left, sourceTitleBody)); err != nil {
		t.Fatalf("store the head attributed to %s: %v", left, err)
	}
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

	if err := UpsertPullRequestHead(ctx, pool, broker, attributedHeadRow(170, nil, sourceNone)); err != nil {
		t.Fatalf("uncredit the head: %v", err)
	}
	uncredited := attributionEvents(t, ctx, pool, reached)
	if len(uncredited) != 2 || uncredited[1].Payload.To != nil {
		t.Fatalf("%s carries %+v, want a second event leaving it credited to nobody", reached, uncredited)
	}
}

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
		attributedHeadRow(172, &issue, sourceTitleBody),
	} {
		if err := UpsertPullRequestHead(ctx, pool, broker, again); err != nil {
			t.Fatalf("write the head again: %v", err)
		}
	}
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

// If this test fails because it is brittle, delete it.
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
			if _, err := writeHeadAttributionAndLinkRead(ctx, tx, events.NewBroker(), head, &high, true, nil); err != nil {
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

type eligibilityNotice struct {
	Notify  bool
	Payload struct {
		Key           string   `json:"key"`
		Eligible      *bool    `json:"eligible"`
		UnmetBlockers []string `json:"unmet_blockers"`
	}
}

func eligibilityNotices(t *testing.T, ctx context.Context, pool *store.Pool, issue string) []eligibilityNotice {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select notify, payload from events where issue_key = $1 and type = $2 order by seq
	`, issue, model.IssueEligibilityChangedEventType)
	if err != nil {
		t.Fatalf("read the eligibility notices of %s: %v", issue, err)
	}
	defer rows.Close()
	var found []eligibilityNotice
	for rows.Next() {
		var notice eligibilityNotice
		var payload []byte
		if err := rows.Scan(&notice.Notify, &payload); err != nil {
			t.Fatalf("scan an eligibility notice of %s: %v", issue, err)
		}
		if err := json.Unmarshal(payload, &notice.Payload); err != nil {
			t.Fatalf("decode an eligibility notice of %s: %v", issue, err)
		}
		found = append(found, notice)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the eligibility notices of %s: %v", issue, err)
	}
	return found
}

// A head write that changes whether an issue's planned protected integrations all qualify tells
// each open issue that waits on it, in the transaction of that write, with one quiet
// issue.eligibility_changed carrying the waiting issue's eligibility after it. So a dependent
// whose blocker delivers wakes from the write of the delivery itself, with no controller tick
// reading a blocker. A write that leaves the answer where it was tells nobody.
func TestAProtectedMergeTellsEachOpenDependentItsEligibility(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	blocker := seedHeadIssue(t, ctx, pool, 60)
	dependent := seedHeadIssue(t, ctx, pool, 61)
	if _, err := pool.Exec(ctx, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/widgets', 'main', $1, '{}', now())`, strings.Repeat("0", 40)); err != nil {
		t.Fatalf("seed the merge window of acme/widgets: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, dependent, blocker); err != nil {
		t.Fatalf("make %s wait on %s: %v", dependent, blocker, err)
	}
	broker := events.NewBroker()
	opened := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	head := attributedHeadRow(160, &blocker, sourceBranch)
	head.EventAt = &opened
	if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
		t.Fatalf("store the open pull request of %s: %v", blocker, err)
	}
	if told := eligibilityNotices(t, ctx, pool, dependent); len(told) != 0 {
		t.Fatalf("the open pull request of %s told %s %+v, want nothing: an open pull request delivers nothing", blocker, dependent, told)
	}

	merged := opened.Add(time.Hour)
	head.State, head.MergeCommitSHA, head.MergedAt, head.EventAt = "merged", strings.Repeat("a", 40), &merged, &merged
	if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
		t.Fatalf("merge the pull request of %s: %v", blocker, err)
	}
	told := eligibilityNotices(t, ctx, pool, dependent)
	if len(told) != 1 {
		t.Fatalf("the merge of %s's pull request told %s %+v, want one issue.eligibility_changed", blocker, dependent, told)
	}
	if told[0].Notify || told[0].Payload.Key != dependent || told[0].Payload.Eligible == nil || !*told[0].Payload.Eligible ||
		len(told[0].Payload.UnmetBlockers) != 0 {
		t.Fatalf("the notice on %s is %+v, want a quiet notice naming it eligible with no unmet blocker", dependent, told[0])
	}
	if own := eligibilityNotices(t, ctx, pool, blocker); len(own) != 0 {
		t.Fatalf("the merge told %s itself %+v, want nothing: it waits on nobody", blocker, own)
	}

	// A merged row never moves back to a non-merged state (headWriteKeepsMerge), so the evidence
	// goes away here as the writer does take it away: the pull request is credited to nobody.
	moved := merged.Add(time.Hour)
	away := attributedHeadRow(160, nil, sourceNone)
	away.State, away.MergeCommitSHA, away.MergedAt, away.EventAt = "merged", strings.Repeat("a", 40), &merged, &moved
	if err := UpsertPullRequestHead(ctx, pool, broker, away); err != nil {
		t.Fatalf("credit the pull request of %s to nobody: %v", blocker, err)
	}
	back := eligibilityNotices(t, ctx, pool, dependent)
	if len(back) != 2 {
		t.Fatalf("taking the merge away from %s told %s %+v, want a second issue.eligibility_changed", blocker, dependent, back)
	}
	if back[1].Payload.Eligible == nil || *back[1].Payload.Eligible ||
		len(back[1].Payload.UnmetBlockers) != 1 || back[1].Payload.UnmetBlockers[0] != blocker {
		t.Fatalf("the notice of the uncredited merge on %s is %+v, want it waiting on %s again", dependent, back[1], blocker)
	}
}
