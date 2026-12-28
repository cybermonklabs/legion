package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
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
		Repo         string  `json:"repo"`
		RepositoryID int64   `json:"repository_id"`
		Number       int     `json:"number"`
		URL          string  `json:"url"`
		From         *string `json:"from"`
		To           *string `json:"to"`
		Source       string  `json:"source"`
		Reason       string  `json:"reason"`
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

// withReadInputs gives head the digest of the inputs a complete read of it decides from, which
// every complete read this build writes stores (readInputsOf). A row that holds none is a row an
// older build wrote, which the reconcile offers once to fill (ListStalePullRequestHeads).
func withReadInputs(head PullRequestHead) PullRequestHead {
	digest := readInputsDigest(attributionInputsFrom(attributionFacts{
		Repo: head.Repo, URL: head.URL, Title: head.Title, HeadRef: head.HeadRef,
	}))
	head.readInputs = &digest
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

func TestAnAttributionMoveNamesTheRepositoryIDTheWebhookGaveTheHead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	const number, repositoryID = 1920, 1296269
	pull := firstSourcePull{title: "feat: the work", body: "Dispatch: " + issues.bystander, branch: "topic"}
	fake := newFakeGitHub(t)
	serveFirstSourcePull(t, fake, number, &pull)
	client := fake.newTestClient()
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), nil, NewAttributor())
	envelope := envelopePayload(t, map[string]any{
		"action": "opened", "repository": map[string]any{"full_name": "acme/gadgets", "id": repositoryID, "node_id": "R_gadgets"},
		"pull_request": firstSourcePullJSON(number, pull),
	})
	if envelope["repository_id"] != strconv.Itoa(repositoryID) {
		t.Fatalf("the listener's envelope names the repository id %q, want %d", envelope["repository_id"], repositoryID)
	}
	if _, err := intake.recordPullRequestHead(ctx, envelope, number); err != nil {
		t.Fatalf("write the head the webhook delivered: %v", err)
	}
	var stored *int64
	if err := pool.QueryRow(ctx, `select repository_id from pull_request_heads where repo = 'acme/gadgets' and number = $1`, number).Scan(&stored); err != nil {
		t.Fatalf("read the head row's repository id: %v", err)
	}
	if stored == nil || *stored != repositoryID {
		t.Fatalf("the head row holds the repository id %v, want the webhook's %d", stored, repositoryID)
	}
	credited := attributionEvents(t, ctx, pool, issues.bystander)
	if len(credited) != 1 || creditedTo(credited[0].Payload.To) != issues.bystander || credited[0].Payload.RepositoryID != repositoryID {
		t.Fatalf("%s carries %+v, want one move reaching it that names the repository id %d", issues.bystander, credited, repositoryID)
	}

	pull.body = "Dispatch: " + issues.own
	if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, events.NewBroker(), nil, "acme/gadgets", number, time.Now()); err != nil {
		t.Fatalf("refresh the head: %v", err)
	}
	for _, owner := range []string{issues.bystander, issues.own} {
		found := attributionEvents(t, ctx, pool, owner)
		moved := found[len(found)-1].Payload
		if creditedTo(moved.From) != issues.bystander || creditedTo(moved.To) != issues.own || moved.RepositoryID != repositoryID {
			t.Errorf("%s's move = %+v, want from %s to %s naming the repository id %d the row kept through a read that names none",
				owner, moved, issues.bystander, issues.own, repositoryID)
		}
	}

	left := seedHeadIssue(t, ctx, pool, 72)
	if err := UpsertPullRequestHead(ctx, pool, events.NewBroker(), attributedHeadRow(172, &left, sourceTitleBody)); err != nil {
		t.Fatalf("store a head no write named a repository id for: %v", err)
	}
	var named int
	if err := pool.QueryRow(ctx, `select count(*) from events where issue_key = $1 and type = $2 and payload ? 'repository_id'`,
		left, AttributionEventType).Scan(&named); err != nil {
		t.Fatalf("read %s's events: %v", left, err)
	}
	if found := attributionEvents(t, ctx, pool, left); len(found) != 1 || named != 0 {
		t.Errorf("%s carries %d moves, %d naming a repository id; want one naming none", left, len(found), named)
	}
}

type repositoryHead struct {
	repositoryID *int64
	state        string
	issue        *string
}

func readRepositoryHead(t *testing.T, ctx context.Context, pool *store.Pool, number int) repositoryHead {
	t.Helper()
	var head repositoryHead
	if err := pool.QueryRow(ctx, `select repository_id, state, issue_key from pull_request_heads where repo = 'acme/gadgets' and number = $1`,
		number).Scan(&head.repositoryID, &head.state, &head.issue); err != nil {
		t.Fatalf("read the head row of acme/gadgets#%d: %v", number, err)
	}
	return head
}

func (h repositoryHead) String() string {
	id := "null"
	if h.repositoryID != nil {
		id = strconv.FormatInt(*h.repositoryID, 10)
	}
	return fmt.Sprintf("repository %s, %s, credited to %q", id, h.state, creditedTo(h.issue))
}

type creditedMove struct {
	from, to     string
	repositoryID int64
}

func movesOf(t *testing.T, ctx context.Context, pool *store.Pool, issue string, number int) []creditedMove {
	t.Helper()
	var moves []creditedMove
	for _, event := range attributionEvents(t, ctx, pool, issue) {
		if event.Payload.Number == number {
			moves = append(moves, creditedMove{creditedTo(event.Payload.From), creditedTo(event.Payload.To), event.Payload.RepositoryID})
		}
	}
	return moves
}

func TestTwoRepositoriesOfOneNameAreTwoPullRequestsToTheWebhookIntake(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	fake := newFakeGitHub(t)
	client := fake.newTestClient()
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), nil, NewAttributor())
	pulls := map[int]*firstSourcePull{}
	deliver := func(number, repositoryID int, action string, pull firstSourcePull) {
		t.Helper()
		if served, ok := pulls[number]; ok {
			*served = pull
		} else {
			pulls[number] = &pull
			serveFirstSourcePull(t, fake, number, pulls[number])
		}
		repository := map[string]any{"full_name": "acme/gadgets"}
		if repositoryID != 0 {
			repository["id"] = repositoryID
		}
		envelope := envelopePayload(t, map[string]any{"action": action, "repository": repository, "pull_request": firstSourcePullJSON(number, pull)})
		// The listener of an earlier release sends no body_inputs, so a cut body is an incomplete write.
		delete(envelope, "body_inputs")
		if _, err := intake.recordPullRequestHead(ctx, envelope, number); err != nil {
			t.Fatalf("write acme/gadgets#%d of repository %d: %v", number, repositoryID, err)
		}
	}
	const later = "2026-11-28T13:30:00Z"

	deliver(1922, 101, "opened", firstSourcePull{title: "feat: the work", body: "Dispatch: " + issues.own, branch: "topic"})
	deliver(1922, 202, "opened", firstSourcePull{title: "feat: the work", body: "Dispatch: " + issues.own, branch: "topic", updated: later})
	if head := readRepositoryHead(t, ctx, pool, 1922); head.repositoryID == nil || *head.repositoryID != 202 {
		t.Errorf("after repository 202's #1922 the head row is %s; want repository 202's", head)
	}
	if got, want := movesOf(t, ctx, pool, issues.own, 1922), []creditedMove{{"", issues.own, 101}, {"", issues.own, 202}}; !slices.Equal(got, want) {
		t.Errorf("%s's moves of #1922 = %+v, want %+v: one credit for each repository's pull request", issues.own, got, want)
	}

	deliver(1942, 101, "opened", firstSourcePull{title: "feat: the work", body: "Dispatch: " + issues.own, branch: "topic", updated: "2026-11-28T12:00:00Z"})
	deliver(1942, 202, "edited", firstSourcePull{title: "feat: the work", body: strings.Repeat("x", 50_000) + "\n\nDispatch: " + issues.own,
		branch: "topic", updated: "2026-11-28T12:01:00Z"})
	if head := readRepositoryHead(t, ctx, pool, 1942); head.repositoryID == nil || *head.repositoryID != 101 {
		t.Errorf("after repository 202's cut body of #1942 the head row is %s; want repository 101's still: an incomplete write leaves the id", head)
	}
	deliver(1942, 202, "edited", firstSourcePull{title: "feat: the work", body: "Dispatch: " + issues.own, branch: "topic", updated: "2026-11-28T12:02:00Z"})
	if got, want := movesOf(t, ctx, pool, issues.own, 1942), []creditedMove{{"", issues.own, 101}, {"", issues.own, 202}}; !slices.Equal(got, want) {
		t.Errorf("%s's moves of #1942 = %+v, want %+v: repository 202's complete write after its incomplete one credits it", issues.own, got, want)
	}

	deliver(1923, 0, "opened", firstSourcePull{title: "feat: the work", body: "Dispatch: " + issues.own, branch: "topic"})
	deliver(1923, 101, "synchronize", firstSourcePull{title: "feat: the work", body: "Dispatch: " + issues.own, branch: "topic", updated: later})
	deliver(1923, 0, "edited", firstSourcePull{title: "feat: the work", body: "Dispatch: " + issues.bystander, branch: "topic", updated: "2026-11-28T14:00:00Z"})
	if head := readRepositoryHead(t, ctx, pool, 1923); head.repositoryID == nil || *head.repositoryID != 101 || creditedTo(head.issue) != issues.bystander {
		t.Errorf("after deliveries of #1923 with no id, then 101, then none, the head row is %s; want repository 101's, credited to %s", head, issues.bystander)
	}
	if got, want := movesOf(t, ctx, pool, issues.own, 1923), []creditedMove{{"", issues.own, 0}, {issues.own, issues.bystander, 101}}; !slices.Equal(got, want) {
		t.Errorf("%s's moves of #1923 = %+v, want %+v: a delivery with no id is the same pull request, and its move names the row's id", issues.own, got, want)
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
			if _, err := writeHeadAttributionAndLinkRead(ctx, tx, events.NewBroker(), head, &high, true); err != nil {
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
