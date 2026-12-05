package delivery

import (
	"context"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The receipt fixtures: project RCPT, whose issues resolve to receiptRepo, and the commits its
// pull requests are at.
const (
	receiptProject = "RCPT"
	receiptRepo    = "acme/widgets"
	receiptHead    = "1111111111111111111111111111111111111111"
	receiptHeadTwo = "2222222222222222222222222222222222222222"
)

// seedReceiptIssues writes project RCPT and one open issue of it for each key, RCPT-<n>.
func seedReceiptIssues(t *testing.T, ctx context.Context, pool *store.Pool, keys ...string) {
	t.Helper()
	seedProjectRepository(t, ctx, pool, receiptProject, "Receipts", receiptRepo)
	for _, key := range keys {
		number, err := strconv.Atoi(strings.TrimPrefix(key, receiptProject+"-"))
		if err != nil {
			t.Fatalf("issue key %s is not %s-<n>", key, receiptProject)
		}
		if _, err := pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, $2, $3, $1, 'todo', '{"kind":"system","id":"test"}'::jsonb, $1)
		`, key, receiptProject, number); err != nil {
			t.Fatalf("seed issue %s: %v", key, err)
		}
	}
}

// linkMergeAfter writes dependent's merge_after link to predecessor, made at made: its
// generation.
func linkMergeAfter(t *testing.T, ctx context.Context, pool *store.Pool, dependent, predecessor string, made time.Time) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		insert into issue_links (issue_key, kind, target_key, created_at) values ($1, 'merge_after', $2, $3)
	`, dependent, predecessor, made); err != nil {
		t.Fatalf("link %s merge_after %s: %v", dependent, predecessor, err)
	}
}

// unlinkMergeAfter removes dependent's merge_after link to predecessor.
func unlinkMergeAfter(t *testing.T, ctx context.Context, pool *store.Pool, dependent, predecessor string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		delete from issue_links where issue_key = $1 and kind = 'merge_after' and target_key = $2
	`, dependent, predecessor); err != nil {
		t.Fatalf("unlink %s merge_after %s: %v", dependent, predecessor, err)
	}
}

// storeHead writes pull request number of receiptRepo at sha in state, attributed to issue.
func storeHead(t *testing.T, ctx context.Context, pool *store.Pool, issue string, number int, sha, state string) {
	t.Helper()
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: receiptRepo, Number: number, HeadSHA: sha, HeadRef: "legion/" + issue, BaseRef: "main",
		State: state, IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true,
		Title: issue + ": the work", URL: "https://github.com/" + receiptRepo + "/pull/" + strconv.Itoa(number),
	}); err != nil {
		t.Fatalf("store pull request %d of %s at %s: %v", number, issue, sha, err)
	}
}

// digestOf is issue's relation digest as MergeOrderRelationDigests reads it now.
func digestOf(t *testing.T, ctx context.Context, pool *store.Pool, issue string) string {
	t.Helper()
	digests, err := MergeOrderRelationDigests(ctx, pool, []string{issue})
	if err != nil {
		t.Fatalf("read the relation digest of %s: %v", issue, err)
	}
	return digests[issue]
}

// post records receipts as the window's posting transaction does, at head of receiptRepo under
// check run checkRun, commits, and answers the events it appended.
func post(t *testing.T, ctx context.Context, pool *store.Pool, broker *events.Broker, head string, checkRun int64, receipts ...IssueMergeReceipt) []model.Event {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the post: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	appended, err := RecordIssueMergeReceipts(ctx, tx, broker, receiptRepo, head, checkRun, "fingerprint-"+strconv.FormatInt(checkRun, 10), receipts)
	if err != nil {
		t.Fatalf("record the receipts of check run %d: %v", checkRun, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the post: %v", err)
	}
	return appended
}

// waitsOf is ReadIssueMergeWaits' answer for issue alone.
func waitsOf(t *testing.T, ctx context.Context, pool *store.Pool, issue string) IssueMergeWaits {
	t.Helper()
	read, err := ReadIssueMergeWaits(ctx, pool, []string{issue})
	if err != nil {
		t.Fatalf("read the merge waits of %s: %v", issue, err)
	}
	waits, ok := read[issue]
	if !ok {
		t.Fatalf("ReadIssueMergeWaits answers nothing for %s: %v", issue, read)
	}
	return waits
}

// requireUnknown fails t unless got is unknown for why, with no wait and no inherited rank.
func requireUnknown(t *testing.T, got IssueMergeWaits, issue, why string) {
	t.Helper()
	if got.Issue != issue || got.State != "unknown" || got.Unknown != why {
		t.Fatalf("%s reads issue %q state %q unknown %q, want %s unknown %q", issue, got.Issue, got.State, got.Unknown, issue, why)
	}
	if got.Waits == nil || len(got.Waits) != 0 || got.InheritedRank != nil {
		t.Fatalf("%s unknown %s carries waits %#v and inherited rank %+v, want [] and none: an unread receipt is no empty wait", issue, why, got.Waits, got.InheritedRank)
	}
}

// TestMergeOrderRelationDigestsNameEachLinkAndItsGeneration: an issue's digest is each of its
// merge_after links in key order, as predecessor@generation, the generation being the link's
// created_at in RFC 3339 UTC; an issue with none answers "", and so does its blocked_by link.
func TestMergeOrderRelationDigestsNameEachLinkAndItsGeneration(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedReceiptIssues(t, ctx, pool, "RCPT-1", "RCPT-2", "RCPT-3", "RCPT-4")
	first := time.Date(2026, 11, 30, 4, 5, 6, 123456000, time.UTC)
	second := time.Date(2026, 11, 30, 4, 5, 7, 0, time.UTC)
	linkMergeAfter(t, ctx, pool, "RCPT-1", "RCPT-3", second)
	linkMergeAfter(t, ctx, pool, "RCPT-1", "RCPT-2", first)
	if _, err := pool.Exec(ctx, `insert into issue_links (issue_key, kind, target_key) values ('RCPT-4', 'blocked_by', 'RCPT-2')`); err != nil {
		t.Fatalf("link RCPT-4 blocked_by RCPT-2: %v", err)
	}
	digests, err := MergeOrderRelationDigests(ctx, pool, []string{"RCPT-1", "RCPT-4"})
	if err != nil {
		t.Fatalf("read the digests: %v", err)
	}
	want := map[string]string{
		"RCPT-1": "RCPT-2@2026-11-30T04:05:06.123456Z,RCPT-3@2026-11-30T04:05:07Z",
		"RCPT-4": "",
	}
	if !reflect.DeepEqual(digests, want) {
		t.Fatalf("digests = %q, want %q", digests, want)
	}
}

// TestAnIssueWithNoReceiptReadsUnknown: an issue with a merge order and an open pull request that
// the window never posted about reads unknown, no_receipt, never an empty wait.
func TestAnIssueWithNoReceiptReadsUnknown(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedReceiptIssues(t, ctx, pool, "RCPT-1", "RCPT-2")
	linkMergeAfter(t, ctx, pool, "RCPT-1", "RCPT-2", time.Now())
	storeHead(t, ctx, pool, "RCPT-1", 11, receiptHead, "open")
	requireUnknown(t, waitsOf(t, ctx, pool, "RCPT-1"), "RCPT-1", "no_receipt")
}

// TestAReceiptAtTheIssuesHeadReadsCurrent: a receipt at the head of the issue's open pull request,
// of the merge order the issue holds now, reads current, with its waits and the rank the issue
// inherits, and the post that wrote it; one with no wait reads current with [] waits.
func TestAReceiptAtTheIssuesHeadReadsCurrent(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedReceiptIssues(t, ctx, pool, "RCPT-1", "RCPT-2", "RCPT-3", "RCPT-4")
	linkMergeAfter(t, ctx, pool, "RCPT-1", "RCPT-2", time.Now())
	linkMergeAfter(t, ctx, pool, "RCPT-1", "RCPT-3", time.Now())
	storeHead(t, ctx, pool, "RCPT-1", 11, receiptHead, "open")
	storeHead(t, ctx, pool, "RCPT-4", 14, receiptHead, "open")
	waits := []MergeWait{{Predecessor: "RCPT-2", Reason: MergeWaitOrderPending}, {Predecessor: "RCPT-3", Reason: MergeWaitSeparateEntry}}
	rank := &InheritedRank{Ranks: []string{"P0"}, LentBy: []string{"RCPT-9"}}
	post(t, ctx, pool, events.NewBroker(), receiptHead, 701,
		IssueMergeReceipt{IssueKey: "RCPT-1", RelationDigest: digestOf(t, ctx, pool, "RCPT-1"), Waits: waits, InheritedRank: rank},
		IssueMergeReceipt{IssueKey: "RCPT-4", RelationDigest: digestOf(t, ctx, pool, "RCPT-4")})

	got := waitsOf(t, ctx, pool, "RCPT-1")
	if got.State != "current" || got.Unknown != "" || got.Repo != receiptRepo || got.HeadSHA != receiptHead || got.CheckRunID != 701 ||
		got.ReceiptSeq <= 0 || got.PostedAt == nil {
		t.Fatalf("RCPT-1 reads %+v, want current at %s@%s from check run 701 with its sequence and post time", got, receiptRepo, receiptHead)
	}
	if !reflect.DeepEqual(got.Waits, waits) || !reflect.DeepEqual(got.InheritedRank, rank) {
		t.Fatalf("RCPT-1 reads waits %+v and inherited rank %+v, want %+v and %+v", got.Waits, got.InheritedRank, waits, rank)
	}
	none := waitsOf(t, ctx, pool, "RCPT-4")
	if none.State != "current" || none.Waits == nil || len(none.Waits) != 0 || none.InheritedRank != nil {
		t.Fatalf("RCPT-4 reads %+v, want current with [] waits and no inherited rank", none)
	}
	encoded, err := json.Marshal(none)
	if err != nil {
		t.Fatalf("encode RCPT-4's waits: %v", err)
	}
	if !strings.Contains(string(encoded), `"waits":[]`) || !strings.Contains(string(encoded), `"inherited_rank":null`) {
		t.Fatalf("RCPT-4's waits encode as %s, want \"waits\":[] and \"inherited_rank\":null", encoded)
	}
}

// TestAReceiptReadsUnknownOnceItsHeadOrItsMergeOrderMoves: a receipt is current only while its
// head is the issue's open pull request's head and its digest the issue's merge order now. A head
// that moved reads stale_head, a closed pull request no_head, and a merge order changed after the
// post stale_relation.
func TestAReceiptReadsUnknownOnceItsHeadOrItsMergeOrderMoves(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedReceiptIssues(t, ctx, pool, "RCPT-1", "RCPT-2", "RCPT-3")
	linkMergeAfter(t, ctx, pool, "RCPT-1", "RCPT-2", time.Now())
	storeHead(t, ctx, pool, "RCPT-1", 11, receiptHead, "open")
	post(t, ctx, pool, events.NewBroker(), receiptHead, 701, IssueMergeReceipt{
		IssueKey: "RCPT-1", RelationDigest: digestOf(t, ctx, pool, "RCPT-1"),
		Waits: []MergeWait{{Predecessor: "RCPT-2", Reason: MergeWaitOrderPending}},
	})
	if got := waitsOf(t, ctx, pool, "RCPT-1"); got.State != "current" {
		t.Fatalf("RCPT-1 reads %+v before anything moved, want current", got)
	}

	linkMergeAfter(t, ctx, pool, "RCPT-1", "RCPT-3", time.Now())
	requireUnknown(t, waitsOf(t, ctx, pool, "RCPT-1"), "RCPT-1", "stale_relation")
	unlinkMergeAfter(t, ctx, pool, "RCPT-1", "RCPT-3")
	if got := waitsOf(t, ctx, pool, "RCPT-1"); got.State != "current" {
		t.Fatalf("RCPT-1 reads %+v with its merge order as posted again, want current", got)
	}

	storeHead(t, ctx, pool, "RCPT-1", 11, receiptHeadTwo, "open")
	requireUnknown(t, waitsOf(t, ctx, pool, "RCPT-1"), "RCPT-1", "stale_head")

	storeHead(t, ctx, pool, "RCPT-1", 11, receiptHeadTwo, "closed")
	requireUnknown(t, waitsOf(t, ctx, pool, "RCPT-1"), "RCPT-1", "no_head")
}

// TestTheReceiptOfTheCurrentHeadIsRead: with receipts at two heads, the one at the issue's head
// is read, even where the other was posted later.
func TestTheReceiptOfTheCurrentHeadIsRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedReceiptIssues(t, ctx, pool, "RCPT-1", "RCPT-2")
	linkMergeAfter(t, ctx, pool, "RCPT-1", "RCPT-2", time.Now())
	storeHead(t, ctx, pool, "RCPT-1", 11, receiptHeadTwo, "open")
	digest := digestOf(t, ctx, pool, "RCPT-1")
	broker := events.NewBroker()
	post(t, ctx, pool, broker, receiptHeadTwo, 702, IssueMergeReceipt{
		IssueKey: "RCPT-1", RelationDigest: digest, Waits: []MergeWait{{Predecessor: "RCPT-2", Reason: MergeWaitOrderPending}},
	})
	post(t, ctx, pool, broker, receiptHead, 703, IssueMergeReceipt{
		IssueKey: "RCPT-1", RelationDigest: digest, Waits: []MergeWait{{Predecessor: "RCPT-2", Reason: MergeWaitUnenforceable}},
	})
	got := waitsOf(t, ctx, pool, "RCPT-1")
	if got.State != "current" || got.HeadSHA != receiptHeadTwo || got.CheckRunID != 702 || got.Waits[0].Reason != MergeWaitOrderPending {
		t.Fatalf("RCPT-1 reads %+v, want the receipt of check run 702 at its head %s", got, receiptHeadTwo)
	}
}

// TestAPostReplacesTheReceiptsOfItsHead: a later post at a head replaces every receipt of that
// head: its rows carry the new post, with a later sequence, and an issue it no longer judges has
// no receipt there.
func TestAPostReplacesTheReceiptsOfItsHead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedReceiptIssues(t, ctx, pool, "RCPT-1", "RCPT-2", "RCPT-3")
	linkMergeAfter(t, ctx, pool, "RCPT-1", "RCPT-2", time.Now())
	storeHead(t, ctx, pool, "RCPT-1", 11, receiptHead, "open")
	storeHead(t, ctx, pool, "RCPT-3", 13, receiptHead, "open")
	digest := digestOf(t, ctx, pool, "RCPT-1")
	broker := events.NewBroker()
	post(t, ctx, pool, broker, receiptHead, 701,
		IssueMergeReceipt{IssueKey: "RCPT-1", RelationDigest: digest, Waits: []MergeWait{{Predecessor: "RCPT-2", Reason: MergeWaitOrderPending}}},
		IssueMergeReceipt{IssueKey: "RCPT-3", RelationDigest: digestOf(t, ctx, pool, "RCPT-3")})
	first := waitsOf(t, ctx, pool, "RCPT-1")

	post(t, ctx, pool, broker, receiptHead, 704, IssueMergeReceipt{IssueKey: "RCPT-1", RelationDigest: digest})
	got := waitsOf(t, ctx, pool, "RCPT-1")
	if got.State != "current" || got.CheckRunID != 704 || len(got.Waits) != 0 || got.ReceiptSeq <= first.ReceiptSeq {
		t.Fatalf("RCPT-1 reads %+v after the second post, want check run 704's receipt, no wait, a sequence above %d", got, first.ReceiptSeq)
	}
	requireUnknown(t, waitsOf(t, ctx, pool, "RCPT-3"), "RCPT-3", "no_receipt")
}

// attention is one merge_order_attention row as a test compares it.
type attention struct {
	Dependent, Predecessor, Reason string
	Generation                     time.Time
	MessageID                      string
}

// attentionRows reads every merge_order_attention row, in key order.
func attentionRows(t *testing.T, ctx context.Context, pool *store.Pool) []attention {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select dependent, predecessor, reason, relation_created_at, message_id::text from merge_order_attention
		order by dependent, predecessor, relation_created_at, reason`)
	if err != nil {
		t.Fatalf("read the attention rows: %v", err)
	}
	defer rows.Close()
	var found []attention
	for rows.Next() {
		var row attention
		if err := rows.Scan(&row.Dependent, &row.Predecessor, &row.Reason, &row.Generation, &row.MessageID); err != nil {
			t.Fatalf("scan an attention row: %v", err)
		}
		row.Generation = row.Generation.UTC()
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the attention rows: %v", err)
	}
	return found
}

// TestAnAbnormalWaitReservesOneNoticeForItsLinksGeneration: a post whose waits name an order the
// window cannot enforce, a queued alias or an order it could not read inserts one due notice for
// each, keyed by the link's generation and a stable reason (order_unknown's is unreadable); a
// pending order inserts none. An identical post inserts nothing more and keeps each reserved
// message id; a link removed and added again is a new generation, and the next post inserts its
// notice.
func TestAnAbnormalWaitReservesOneNoticeForItsLinksGeneration(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedReceiptIssues(t, ctx, pool, "RCPT-1", "RCPT-2", "RCPT-3", "RCPT-4", "RCPT-5")
	made := time.Date(2026, 11, 30, 5, 0, 0, 0, time.UTC)
	for index, predecessor := range []string{"RCPT-2", "RCPT-3", "RCPT-4", "RCPT-5"} {
		linkMergeAfter(t, ctx, pool, "RCPT-1", predecessor, made.Add(time.Duration(index)*time.Second))
	}
	storeHead(t, ctx, pool, "RCPT-1", 11, receiptHead, "open")
	waits := []MergeWait{
		{Predecessor: "RCPT-2", Reason: MergeWaitUnenforceable},
		{Predecessor: "RCPT-3", Reason: MergeWaitQueuedAlias},
		{Predecessor: "RCPT-4", Reason: MergeWaitOrderUnknown},
		{Predecessor: "RCPT-5", Reason: MergeWaitOrderPending},
	}
	broker := events.NewBroker()
	receipt := func() IssueMergeReceipt {
		return IssueMergeReceipt{IssueKey: "RCPT-1", RelationDigest: digestOf(t, ctx, pool, "RCPT-1"), Waits: waits}
	}
	post(t, ctx, pool, broker, receiptHead, 701, receipt())
	first := attentionRows(t, ctx, pool)
	want := []attention{
		{Dependent: "RCPT-1", Predecessor: "RCPT-2", Reason: "unenforceable", Generation: made},
		{Dependent: "RCPT-1", Predecessor: "RCPT-3", Reason: "queued_alias", Generation: made.Add(time.Second)},
		{Dependent: "RCPT-1", Predecessor: "RCPT-4", Reason: "unreadable", Generation: made.Add(2 * time.Second)},
	}
	if len(first) != len(want) {
		t.Fatalf("the first post inserted %+v, want %d rows: %+v", first, len(want), want)
	}
	for index, row := range first {
		if row.MessageID == "" {
			t.Fatalf("attention row %+v reserved no message id", row)
		}
		row.MessageID = ""
		if row != want[index] {
			t.Fatalf("attention row %d = %+v, want %+v", index, row, want[index])
		}
	}

	post(t, ctx, pool, broker, receiptHead, 702, receipt())
	if again := attentionRows(t, ctx, pool); !reflect.DeepEqual(again, first) {
		t.Fatalf("an identical post left %+v, want the first post's rows and message ids %+v", again, first)
	}

	unlinkMergeAfter(t, ctx, pool, "RCPT-1", "RCPT-2")
	readded := made.Add(time.Hour)
	linkMergeAfter(t, ctx, pool, "RCPT-1", "RCPT-2", readded)
	post(t, ctx, pool, broker, receiptHead, 703, receipt())
	after := attentionRows(t, ctx, pool)
	if len(after) != len(first)+1 {
		t.Fatalf("the post after RCPT-2's link came back left %d rows (%+v), want %d: one more, of the new generation", len(after), after, len(first)+1)
	}
	added := after[1]
	if added.Predecessor != "RCPT-2" || added.Reason != "unenforceable" || !added.Generation.Equal(readded) || added.MessageID == first[0].MessageID {
		t.Fatalf("the new row is %+v, want RCPT-2 unenforceable of generation %s with a message id of its own", added, readded)
	}
}

// mergeWaitEvent is one stored issue.merge_wait_changed event.
type mergeWaitEvent struct {
	Actor   model.Actor
	Notify  bool
	Payload map[string]json.RawMessage
}

// mergeWaitEvents reads issue's stored merge-wait events, oldest first.
func mergeWaitEvents(t *testing.T, ctx context.Context, pool *store.Pool, issue string) []mergeWaitEvent {
	t.Helper()
	rows, err := pool.Query(ctx, `select actor, notify, payload from events where issue_key = $1 and type = $2 order by id`,
		issue, MergeWaitChangedEventType)
	if err != nil {
		t.Fatalf("read the events of %s: %v", issue, err)
	}
	defer rows.Close()
	var found []mergeWaitEvent
	for rows.Next() {
		var event mergeWaitEvent
		var actor, payload []byte
		if err := rows.Scan(&actor, &event.Notify, &payload); err != nil {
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

// TestAPostAppendsAQuietEventOnlyWhereAnIssuesWaitsChanged: the first post about an issue appends
// one issue.merge_wait_changed on it, by a system actor, notify false and quiet, carrying the post
// and its waits; an identical post appends none; a post that changes the waits appends one more.
func TestAPostAppendsAQuietEventOnlyWhereAnIssuesWaitsChanged(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedReceiptIssues(t, ctx, pool, "RCPT-1", "RCPT-2")
	linkMergeAfter(t, ctx, pool, "RCPT-1", "RCPT-2", time.Now())
	storeHead(t, ctx, pool, "RCPT-1", 11, receiptHead, "open")
	digest := digestOf(t, ctx, pool, "RCPT-1")
	pending := []MergeWait{{Predecessor: "RCPT-2", Reason: MergeWaitOrderPending}}
	broker := events.NewBroker()

	appended := post(t, ctx, pool, broker, receiptHead, 701, IssueMergeReceipt{IssueKey: "RCPT-1", RelationDigest: digest, Waits: pending})
	stored := mergeWaitEvents(t, ctx, pool, "RCPT-1")
	if len(appended) != 1 || len(stored) != 1 {
		t.Fatalf("the first post appended %d events and stored %d on RCPT-1, want 1", len(appended), len(stored))
	}
	if stored[0].Actor != MergeWaitEventActor || stored[0].Notify || !events.Quiet(appended[0]) {
		t.Fatalf("the event's actor %+v, notify %v, quiet %v; want the merge window's system actor, notify false, quiet",
			stored[0].Actor, stored[0].Notify, events.Quiet(appended[0]))
	}
	wantPayload := map[string]string{
		"issue": `"RCPT-1"`, "repo": `"` + receiptRepo + `"`, "head_sha": `"` + receiptHead + `"`, "check_run_id": `701`,
		"waits": `[{"predecessor":"RCPT-2","reason":"order_pending"}]`, "inherited_rank": `null`,
	}
	if len(stored[0].Payload) != len(wantPayload) {
		t.Fatalf("the payload holds %d fields (%v), want %d", len(stored[0].Payload), stored[0].Payload, len(wantPayload))
	}
	// jsonb keeps an object's keys in its own order, so each field is compared as decoded JSON.
	for field, want := range wantPayload {
		var got, wanted any
		if err := json.Unmarshal(stored[0].Payload[field], &got); err != nil || json.Unmarshal([]byte(want), &wanted) != nil || !reflect.DeepEqual(got, wanted) {
			t.Errorf("the payload's %s = %s, want %s", field, stored[0].Payload[field], want)
		}
	}

	if again := post(t, ctx, pool, broker, receiptHead, 702, IssueMergeReceipt{IssueKey: "RCPT-1", RelationDigest: digest, Waits: pending}); len(again) != 0 {
		t.Fatalf("an identical post appended %d events, want none", len(again))
	}
	changed := post(t, ctx, pool, broker, receiptHead, 703, IssueMergeReceipt{
		IssueKey: "RCPT-1", RelationDigest: digest, Waits: pending, InheritedRank: &InheritedRank{Ranks: []string{"P0"}, LentBy: []string{"RCPT-2"}},
	})
	if len(changed) != 1 || len(mergeWaitEvents(t, ctx, pool, "RCPT-1")) != 2 {
		t.Fatalf("a post that changed the inherited rank appended %d events, want 1 more", len(changed))
	}
}

// TestReadProjectMergeWaitsListsEachOpenIssueWithAnOrderOrAReceipt: a project's read lists every
// open issue of it that holds a merge_after link or has a receipt, by key, and no other issue.
func TestReadProjectMergeWaitsListsEachOpenIssueWithAnOrderOrAReceipt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedReceiptIssues(t, ctx, pool, "RCPT-1", "RCPT-2", "RCPT-3", "RCPT-4", "RCPT-10")
	linkMergeAfter(t, ctx, pool, "RCPT-10", "RCPT-2", time.Now())
	linkMergeAfter(t, ctx, pool, "RCPT-4", "RCPT-2", time.Now())
	if _, err := pool.Exec(ctx, `update issues set status = 'done', closed_at = now() where key = 'RCPT-4'`); err != nil {
		t.Fatalf("close RCPT-4: %v", err)
	}
	storeHead(t, ctx, pool, "RCPT-3", 13, receiptHead, "open")
	post(t, ctx, pool, events.NewBroker(), receiptHead, 701, IssueMergeReceipt{IssueKey: "RCPT-3", RelationDigest: ""})

	listed, err := ReadProjectMergeWaits(ctx, pool, receiptProject)
	if err != nil {
		t.Fatalf("read the project's merge waits: %v", err)
	}
	var keys []string
	for _, issue := range listed {
		keys = append(keys, issue.Issue)
	}
	if want := []string{"RCPT-10", "RCPT-3"}; !reflect.DeepEqual(keys, want) {
		t.Fatalf("the project's read lists %v, want %v", keys, want)
	}
	if listed[0].Unknown != "no_receipt" || listed[1].State != "current" {
		t.Fatalf("the project's read answers %+v, want RCPT-10 unknown no_receipt and RCPT-3 current", listed)
	}
	if none, err := ReadProjectMergeWaits(ctx, pool, "NONE"); err != nil || none == nil || len(none) != 0 {
		t.Fatalf("a project with no merge order reads %#v, %v; want [] and no error", none, err)
	}
}
