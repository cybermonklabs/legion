package delivery

// merge_order_receipts.go owns what the merge window last posted about each issue's merge order
// (dispatch://INFRA-6597, "Receipt reads and one architect notice"): the per-issue projection of a
// posted verdict (merge_window_issue_receipts), the one notice an abnormal wait gets
// (merge_order_attention), and the reads that tell a current receipt from a stale one. It is a
// projection, never a second evaluator: the window's successful-post recording transaction is its
// one writer (RecordMergeOrderPost, through RecordIssueMergeReceipts and
// ReserveMergeOrderAttention). Nothing here decides a status, a hold or a merge, and a reader
// takes a receipt as current only while the issue's head and merge order are the ones the window
// judged. A missing or stale receipt reads UNKNOWN, never an empty wait.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// The reasons a dependent waits on a predecessor in the window's verdict: the predecessor's merge
// is still to come (MergeWaitOrderPending); the window could not read the order
// (MergeWaitOrderUnknown); the two must enter the queue separately (MergeWaitSeparateEntry); the
// order cannot be enforced, at a shared head or through a stored cycle (MergeWaitUnenforceable);
// or a request at the same head stays queued, so the check cannot hold the order
// (MergeWaitQueuedAlias).
const (
	MergeWaitOrderPending  = "order_pending"
	MergeWaitOrderUnknown  = "order_unknown"
	MergeWaitSeparateEntry = "separate_entry"
	MergeWaitUnenforceable = "unenforceable"
	MergeWaitQueuedAlias   = "queued_alias"
)

// The reasons of a merge_order_attention row, the one notice an abnormal merge wait gets: the
// predecessor was closed without merging (MergeAttentionClosedUnmerged), was cancelled
// (MergeAttentionCancelled) or is parked (MergeAttentionParked); the window could not read whether
// it merged (MergeAttentionUnreadable); the dependent's repository no longer requires the window's
// check (MergeAttentionCoverageLost); the order cannot be enforced (MergeAttentionUnenforceable);
// or a request at the dependent's head stays queued (MergeAttentionQueuedAlias). The table's check
// holds the same seven.
const (
	MergeAttentionClosedUnmerged = "closed_unmerged"
	MergeAttentionCancelled      = "cancelled"
	MergeAttentionParked         = "parked"
	MergeAttentionUnreadable     = "unreadable"
	MergeAttentionCoverageLost   = "coverage_lost"
	MergeAttentionUnenforceable  = "unenforceable"
	MergeAttentionQueuedAlias    = "queued_alias"
)

// mergeWaitNotices is each wait reason with the merge_order_attention reason it reserves a notice
// under, "" for a wait that is the normal course of a merge order and needs nobody to read it. An
// order the window could not read is the outbox's MergeAttentionUnreadable.
var mergeWaitNotices = map[string]string{
	MergeWaitOrderPending:  "",
	MergeWaitSeparateEntry: "",
	MergeWaitOrderUnknown:  MergeAttentionUnreadable,
	MergeWaitUnenforceable: MergeAttentionUnenforceable,
	MergeWaitQueuedAlias:   MergeAttentionQueuedAlias,
}

// MergeWait is one predecessor a dependent waits on in a posted verdict, and why.
type MergeWait struct {
	Predecessor string `json:"predecessor"`
	Reason      string `json:"reason"`
}

// InheritedRank is the rank an issue takes from the issues that wait on it, where that exceeds
// its own: the effective rank and the issues lending it.
type InheritedRank struct {
	Ranks  []string `json:"ranks"`
	LentBy []string `json:"lent_by"`
}

// IssueMergeReceipt is one judged dependent of a posted check run: the issue, its merge order as
// the pass read it (MergeOrderRelationDigests' value for the issue), its waits, and the rank it
// inherits, nil where its effective rank is its own.
type IssueMergeReceipt struct {
	IssueKey       string
	RelationDigest string
	Waits          []MergeWait
	InheritedRank  *InheritedRank
}

// MergeWaitChangedEventType is the display event RecordIssueMergeReceipts appends on an issue
// whose receipt at a head changed. It is quiet (events.Quiet) and its actor a system one, so it
// wakes nobody: the web reloads the issue's Legion view on it, and the window's check settlement
// stays the only merger wake.
const MergeWaitChangedEventType = "issue.merge_wait_changed"

// MergeWaitEventActor writes every issue.merge_wait_changed: the merge window's posting
// transaction, which no person or session asked for.
var MergeWaitEventActor = model.Actor{Kind: "system", ID: "merge-window"}

// IssueMergeWaitChangedEventPayload is an issue.merge_wait_changed event's payload: the issue, the
// post that judged it (repository, head and check run), and its waits and inherited rank as that
// post recorded them. Mirrors packages/contracts/src/dispatch-api-events.ts's
// IssueMergeWaitChangedEventPayload.
type IssueMergeWaitChangedEventPayload struct {
	Issue         string         `json:"issue"`
	Repo          string         `json:"repo"`
	HeadSHA       string         `json:"head_sha"`
	CheckRunID    int64          `json:"check_run_id"`
	Waits         []MergeWait    `json:"waits"`
	InheritedRank *InheritedRank `json:"inherited_rank"`
}

// storedReceipt is a receipt as the row RecordIssueMergeReceipts replaces held it: what it
// compares a new receipt with to tell whether the issue's receipt changed.
type storedReceipt struct {
	digest string
	waits  []MergeWait
	rank   *InheritedRank
}

// RecordIssueMergeReceipts replaces, in tx, every receipt of repo's head with receipts, the
// dependents check run checkRunID judged in the pass of input fingerprint. Its one caller is the
// window's successful-post recording transaction (RecordMergeOrderPost), so a receipt is never
// written for a verdict GitHub did not take. Each receipt row is new, so its receipt_seq is above
// every row before it.
//
// For each wait the window cannot settle by itself (mergeWaitNotices), it reserves the one due
// notice of that link's generation in merge_order_attention (reserveAttention), keyed by the
// dependent, the predecessor, the merge_after link's issue_links.created_at and the reason; `on
// conflict do nothing` makes a replayed or repeated post reserve nothing more, and a link removed
// and added again is a new generation with a notice of its own. A wait whose predecessor the
// dependent holds no merge_after link to names no generation and reserves nothing.
//
// For each issue whose receipt changed from the row it replaces at this head (none there, another
// merge order, other waits or another inherited rank), it appends one issue.merge_wait_changed,
// and answers those events: the caller publishes them through broker once tx commits. A changed
// merge order is a change too, since it moves the issue's read from stale_relation to current
// (ReadIssueMergeWaits) even where the waits stay as they were.
//
// An advisory lock on repo and head serializes two posts at one head, so the second replaces the
// first's rows whole rather than colliding with them. repo is stored lower-cased, as the table
// requires.
func RecordIssueMergeReceipts(
	ctx context.Context, tx pgx.Tx, broker *events.Broker, repo, head string, checkRunID int64, fingerprint string, receipts []IssueMergeReceipt,
) ([]model.Event, error) {
	repo = strings.ToLower(repo)
	failed := func(err error) ([]model.Event, error) {
		return nil, fmt.Errorf("record the merge window's receipts of %s@%s: %w", repo, head, err)
	}
	for _, receipt := range receipts {
		for _, wait := range receipt.Waits {
			if _, known := mergeWaitNotices[wait.Reason]; !known {
				return failed(fmt.Errorf("%s waits on %s for %q, which is no merge wait reason", receipt.IssueKey, wait.Predecessor, wait.Reason))
			}
		}
	}
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('merge-window-receipts:' || $1 || '@' || $2, 0))`, repo, head); err != nil {
		return failed(err)
	}
	before, err := deleteHeadReceipts(ctx, tx, repo, head)
	if err != nil {
		return failed(err)
	}

	keys := make([]string, len(receipts))
	digests := make([]string, len(receipts))
	waits := make([]string, len(receipts))
	ranks := make([]string, len(receipts))
	var notices []MergeOrderNotice
	var changed []model.Event
	for index, receipt := range receipts {
		receipt.Waits = nonNilWaits(receipt.Waits)
		receipt.InheritedRank = nonNilRank(receipt.InheritedRank)
		encodedWaits, err := json.Marshal(receipt.Waits)
		if err != nil {
			return failed(err)
		}
		encodedRank, err := json.Marshal(receipt.InheritedRank)
		if err != nil {
			return failed(err)
		}
		keys[index], digests[index], waits[index], ranks[index] = receipt.IssueKey, receipt.RelationDigest, string(encodedWaits), string(encodedRank)
		for _, wait := range receipt.Waits {
			if reason := mergeWaitNotices[wait.Reason]; reason != "" {
				notices = append(notices, MergeOrderNotice{Dependent: receipt.IssueKey, Predecessor: wait.Predecessor, Reason: reason,
					Detail: attentionDetail(wait.Reason, checkRunID, repo, head)})
			}
		}
		if stored, held := before[receipt.IssueKey]; held && stored.digest == receipt.RelationDigest &&
			slices.Equal(stored.waits, receipt.Waits) && sameRank(stored.rank, receipt.InheritedRank) {
			continue
		}
		key := receipt.IssueKey
		changed = append(changed, model.Event{
			IssueKey: &key, Type: MergeWaitChangedEventType, Actor: MergeWaitEventActor,
			Payload: IssueMergeWaitChangedEventPayload{
				Issue: key, Repo: repo, HeadSHA: head, CheckRunID: checkRunID, Waits: receipt.Waits, InheritedRank: receipt.InheritedRank,
			},
		})
	}
	if _, err := tx.Exec(ctx, `
		insert into merge_window_issue_receipts
			(repo, head_sha, issue_key, check_run_id, fingerprint, relation_digest, waits, inherited_rank)
		select $1, $2, r.issue_key, $3, $4, r.digest, r.waits::jsonb, nullif(r.rank::jsonb, 'null'::jsonb)
		from unnest($5::text[], $6::text[], $7::text[], $8::text[]) with ordinality as r(issue_key, digest, waits, rank, place)
		order by r.place
	`, repo, head, checkRunID, fingerprint, keys, digests, waits, ranks); err != nil {
		return failed(err)
	}
	if err := reserveAttention(ctx, tx, notices); err != nil {
		return failed(err)
	}
	if len(changed) == 0 {
		return nil, nil
	}
	// Each event has an issue of its own as its owner, so every owner is locked in one sorted
	// call before the first append (events.Broker.LockOwners).
	if err := broker.LockOwners(ctx, tx, changed...); err != nil {
		return failed(err)
	}
	appended := make([]model.Event, 0, len(changed))
	for _, event := range changed {
		written, err := broker.Append(ctx, tx, event)
		if err != nil {
			return failed(err)
		}
		appended = append(appended, written)
	}
	return appended, nil
}

// attentionDetail is a merge_order_attention row's detail, the window's own words: why, then the
// check run that said it and the repository, lower-cased, and head it was posted at.
func attentionDetail(why string, checkRunID int64, repo, head string) string {
	return fmt.Sprintf("%s: check run %d at %s@%s", why, checkRunID, strings.ToLower(repo), head)
}

// reserveAttention reserves, in tx and in one statement, the one due merge_order_attention row of
// each of notices, under #6373's key: the dependent, the predecessor, the generation of the
// dependent's merge_after link to it (issue_links.created_at) and the reason, with the notice's
// detail beside it. `on conflict do nothing` keeps a row already reserved, with its message id, and
// a notice whose dependent holds no merge_after link to its predecessor reserves nothing. It reads
// no reason: each caller writes only its own (RecordIssueMergeReceipts, ReserveMergeOrderAttention).
func reserveAttention(ctx context.Context, tx pgx.Tx, notices []MergeOrderNotice) error {
	if len(notices) == 0 {
		return nil
	}
	dependents := make([]string, len(notices))
	predecessors := make([]string, len(notices))
	reasons := make([]string, len(notices))
	details := make([]string, len(notices))
	for index, notice := range notices {
		dependents[index], predecessors[index], reasons[index], details[index] = notice.Dependent, notice.Predecessor, notice.Reason, notice.Detail
	}
	_, err := tx.Exec(ctx, `
		insert into merge_order_attention (dependent, predecessor, relation_created_at, reason, detail)
		select l.issue_key, l.target_key, l.created_at, w.reason, w.detail
		from unnest($1::text[], $2::text[], $3::text[], $4::text[]) as w(dependent, predecessor, reason, detail)
		join issue_links l on l.issue_key = w.dependent and l.kind = 'merge_after' and l.target_key = w.predecessor
		on conflict do nothing
	`, dependents, predecessors, reasons, details)
	return err
}

// deleteHeadReceipts deletes every receipt of repo's head in tx and answers what each held, by
// issue.
func deleteHeadReceipts(ctx context.Context, tx pgx.Tx, repo, head string) (map[string]storedReceipt, error) {
	rows, err := tx.Query(ctx, `
		delete from merge_window_issue_receipts where repo = $1 and head_sha = $2
		returning issue_key, relation_digest, waits, inherited_rank
	`, repo, head)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	before := map[string]storedReceipt{}
	for rows.Next() {
		var key string
		var stored storedReceipt
		var waits, rank []byte
		if err := rows.Scan(&key, &stored.digest, &waits, &rank); err != nil {
			return nil, err
		}
		if stored.waits, stored.rank, err = decodeReceipt(waits, rank); err != nil {
			return nil, fmt.Errorf("the receipt of %s: %w", key, err)
		}
		before[key] = stored
	}
	return before, rows.Err()
}

// decodeReceipt decodes a row's waits and inherited rank, [] and nil where it holds none.
func decodeReceipt(waits, rank []byte) ([]MergeWait, *InheritedRank, error) {
	var decodedWaits []MergeWait
	if err := json.Unmarshal(waits, &decodedWaits); err != nil {
		return nil, nil, fmt.Errorf("decode its waits: %w", err)
	}
	var decodedRank *InheritedRank
	if rank != nil {
		if err := json.Unmarshal(rank, &decodedRank); err != nil {
			return nil, nil, fmt.Errorf("decode its inherited rank: %w", err)
		}
	}
	return nonNilWaits(decodedWaits), nonNilRank(decodedRank), nil
}

// nonNilWaits is waits, [] for none, so a receipt and an answer say [] rather than null.
func nonNilWaits(waits []MergeWait) []MergeWait {
	if waits == nil {
		return []MergeWait{}
	}
	return waits
}

// nonNilRank is rank with [] for each list it holds none of, and nil for no rank.
func nonNilRank(rank *InheritedRank) *InheritedRank {
	if rank == nil {
		return nil
	}
	held := *rank
	if held.Ranks == nil {
		held.Ranks = []string{}
	}
	if held.LentBy == nil {
		held.LentBy = []string{}
	}
	return &held
}

// sameRank is whether two inherited ranks are one, nil equal to nil.
func sameRank(left, right *InheritedRank) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return slices.Equal(left.Ranks, right.Ranks) && slices.Equal(left.LentBy, right.LentBy)
}

// MergeOrderRelationDigests is each issue of issueKeys' merge order as one string: its merge_after
// links in predecessor key order (byte order), each `predecessor@generation`, the generation being
// the link's issue_links.created_at in UTC as time.RFC3339Nano writes it, joined by ","; "" for an
// issue with none. The window's pass reads it into each receipt, and ReadIssueMergeWaits reads it
// again, so a receipt is current only while the issue's merge order is the one the pass judged: a
// link added, removed, or removed and added again changes the digest.
func MergeOrderRelationDigests(ctx context.Context, q refs.Queryer, issueKeys []string) (map[string]string, error) {
	digests := make(map[string]string, len(issueKeys))
	for _, key := range issueKeys {
		digests[key] = ""
	}
	if len(issueKeys) == 0 {
		return digests, nil
	}
	rows, err := q.Query(ctx, `
		select issue_key, target_key, created_at from issue_links
		where kind = 'merge_after' and issue_key = any($1::text[])
		order by issue_key, target_key collate "C"
	`, issueKeys)
	if err != nil {
		return nil, fmt.Errorf("read the merge orders of %d issues: %w", len(issueKeys), err)
	}
	defer rows.Close()
	pairs := map[string][]string{}
	for rows.Next() {
		var issue, predecessor string
		var made time.Time
		if err := rows.Scan(&issue, &predecessor, &made); err != nil {
			return nil, fmt.Errorf("read the merge orders of %d issues: %w", len(issueKeys), err)
		}
		pairs[issue] = append(pairs[issue], predecessor+"@"+made.UTC().Format(time.RFC3339Nano))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the merge orders of %d issues: %w", len(issueKeys), err)
	}
	for issue, held := range pairs {
		digests[issue] = strings.Join(held, ",")
	}
	return digests, nil
}

// The states and unknown reasons of IssueMergeWaits.
const (
	MergeWaitsCurrent = "current"
	MergeWaitsUnknown = "unknown"

	// MergeWaitsNoReceipt: the window never posted about the issue, or its last post no longer
	// judges it.
	MergeWaitsNoReceipt = "no_receipt"
	// MergeWaitsNoHead: Dispatch attributes no open pull request to the issue.
	MergeWaitsNoHead = "no_head"
	// MergeWaitsStaleHead: no receipt is at the head of the issue's open pull request.
	MergeWaitsStaleHead = "stale_head"
	// MergeWaitsStaleRelation: the receipt at the issue's head judged another merge order than the
	// issue holds now.
	MergeWaitsStaleRelation = "stale_relation"
)

// IssueMergeWaits is one issue's merge waits as the merge window last posted them. State is
// MergeWaitsCurrent only for a receipt at the head of the issue's open pull request that judged the
// merge order the issue holds now; otherwise it is MergeWaitsUnknown with the reason in Unknown,
// and Waits is [] and InheritedRank nil, since an unread receipt is no empty wait. Repo, HeadSHA,
// CheckRunID, ReceiptSeq and PostedAt name the receipt read: the current one, or the stale one an
// unknown answer names (none for no_receipt).
type IssueMergeWaits struct {
	Issue         string         `json:"issue"`
	State         string         `json:"state"`
	Unknown       string         `json:"unknown,omitempty"`
	Repo          string         `json:"repo,omitempty"`
	HeadSHA       string         `json:"head_sha,omitempty"`
	CheckRunID    int64          `json:"check_run_id,omitempty"`
	ReceiptSeq    int64          `json:"receipt_seq,omitempty"`
	PostedAt      *time.Time     `json:"posted_at,omitempty"`
	Waits         []MergeWait    `json:"waits"`
	InheritedRank *InheritedRank `json:"inherited_rank"`
}

// receiptRow is one merge_window_issue_receipts row as ReadIssueMergeWaits reads it.
type receiptRow struct {
	repo, head, digest string
	seq, checkRun      int64
	postedAt           time.Time
	waits              []MergeWait
	rank               *InheritedRank
}

// repoHead is one pull request head: its repository, lower-cased, and its commit.
type repoHead struct{ repo, sha string }

// ReadIssueMergeWaits is each issue of issueKeys' merge waits (IssueMergeWaits), by issue. A
// receipt is current while its head is the head of an open pull request Dispatch attributes to
// the issue in that repository (pull_request_heads.issue_key, the one attribution every reader of
// an issue's pull request takes) and its relation digest is the issue's MergeOrderRelationDigests
// value now. Of several receipts, the newest at a current head is read. Otherwise the issue reads
// unknown: no_receipt where it has none, no_head where no open pull request is attributed to it,
// stale_head where none of its receipts is at such a head (naming the newest), and stale_relation
// where the one at its head judged another merge order.
//
// It reads the receipts first, and the digests and heads only of the issues that have one, since
// an issue with none reads no_receipt whatever they hold: one statement where no issue has a
// receipt, and three otherwise. A caller that needs one moment's answer passes a repeatable-read
// transaction, as the issue's Legion read and the project route do.
func ReadIssueMergeWaits(ctx context.Context, q refs.Queryer, issueKeys []string) (map[string]IssueMergeWaits, error) {
	answers := make(map[string]IssueMergeWaits, len(issueKeys))
	if len(issueKeys) == 0 {
		return answers, nil
	}
	receipts, err := issueReceipts(ctx, q, issueKeys)
	if err != nil {
		return nil, err
	}
	received := make([]string, 0, len(receipts))
	for _, key := range issueKeys {
		if len(receipts[key]) == 0 {
			// No digest or head can make an issue with no receipt read other than no_receipt.
			answers[key] = judgeReceipts(key, "", nil, nil)
			continue
		}
		received = append(received, key)
	}
	if len(received) == 0 {
		return answers, nil
	}
	digests, err := MergeOrderRelationDigests(ctx, q, received)
	if err != nil {
		return nil, err
	}
	heads, err := openAttributedHeads(ctx, q, received)
	if err != nil {
		return nil, err
	}
	for _, key := range received {
		answers[key] = judgeReceipts(key, digests[key], receipts[key], heads[key])
	}
	return answers, nil
}

// judgeReceipts is one issue's IssueMergeWaits from its receipts, newest first, its merge order's
// digest now, and the heads of its attributed open pull requests.
func judgeReceipts(key, digest string, receipts []receiptRow, heads map[repoHead]bool) IssueMergeWaits {
	if len(receipts) == 0 {
		return unknownWaits(key, MergeWaitsNoReceipt, nil)
	}
	for _, receipt := range receipts {
		if !heads[repoHead{receipt.repo, receipt.head}] {
			continue
		}
		if receipt.digest != digest {
			return unknownWaits(key, MergeWaitsStaleRelation, &receipt)
		}
		answer := unknownWaits(key, "", &receipt)
		answer.State, answer.Waits, answer.InheritedRank = MergeWaitsCurrent, receipt.waits, receipt.rank
		return answer
	}
	if len(heads) == 0 {
		return unknownWaits(key, MergeWaitsNoHead, &receipts[0])
	}
	return unknownWaits(key, MergeWaitsStaleHead, &receipts[0])
}

// unknownWaits is key unknown for why, naming receipt where one was read.
func unknownWaits(key, why string, receipt *receiptRow) IssueMergeWaits {
	answer := IssueMergeWaits{Issue: key, State: MergeWaitsUnknown, Unknown: why, Waits: []MergeWait{}}
	if receipt != nil {
		posted := receipt.postedAt.UTC()
		answer.Repo, answer.HeadSHA, answer.CheckRunID, answer.ReceiptSeq, answer.PostedAt =
			receipt.repo, receipt.head, receipt.checkRun, receipt.seq, &posted
	}
	return answer
}

// openAttributedHeads is the head of every open pull request attributed to each issue of
// issueKeys, by issue, each repository lower-cased as the receipts store theirs.
func openAttributedHeads(ctx context.Context, q refs.Queryer, issueKeys []string) (map[string]map[repoHead]bool, error) {
	rows, err := q.Query(ctx, `
		select issue_key, lower(repo), head_sha from pull_request_heads
		where issue_key = any($1::text[]) and state = 'open'
	`, issueKeys)
	if err != nil {
		return nil, fmt.Errorf("read the open pull request heads of %d issues: %w", len(issueKeys), err)
	}
	defer rows.Close()
	heads := map[string]map[repoHead]bool{}
	for rows.Next() {
		var issue string
		var head repoHead
		if err := rows.Scan(&issue, &head.repo, &head.sha); err != nil {
			return nil, fmt.Errorf("read the open pull request heads of %d issues: %w", len(issueKeys), err)
		}
		if heads[issue] == nil {
			heads[issue] = map[repoHead]bool{}
		}
		heads[issue][head] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the open pull request heads of %d issues: %w", len(issueKeys), err)
	}
	return heads, nil
}

// issueReceipts is every receipt of each issue of issueKeys, by issue, newest first.
func issueReceipts(ctx context.Context, q refs.Queryer, issueKeys []string) (map[string][]receiptRow, error) {
	rows, err := q.Query(ctx, `
		select issue_key, repo, head_sha, receipt_seq, check_run_id, relation_digest, waits, inherited_rank, posted_at
		from merge_window_issue_receipts
		where issue_key = any($1::text[])
		order by issue_key, receipt_seq desc
	`, issueKeys)
	if err != nil {
		return nil, fmt.Errorf("read the merge window receipts of %d issues: %w", len(issueKeys), err)
	}
	defer rows.Close()
	receipts := map[string][]receiptRow{}
	for rows.Next() {
		var issue string
		var receipt receiptRow
		var waits, rank []byte
		if err := rows.Scan(&issue, &receipt.repo, &receipt.head, &receipt.seq, &receipt.checkRun, &receipt.digest,
			&waits, &rank, &receipt.postedAt); err != nil {
			return nil, fmt.Errorf("read the merge window receipts of %d issues: %w", len(issueKeys), err)
		}
		if receipt.waits, receipt.rank, err = decodeReceipt(waits, rank); err != nil {
			return nil, fmt.Errorf("the receipt of %s at %s@%s: %w", issue, receipt.repo, receipt.head, err)
		}
		receipts[issue] = append(receipts[issue], receipt)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the merge window receipts of %d issues: %w", len(issueKeys), err)
	}
	return receipts, nil
}

// ReadProjectMergeWaits is the merge waits (ReadIssueMergeWaits) of every open issue of project
// that holds a merge_after link or has a receipt, sorted by issue key in byte order, and [] for a
// project with none. A closed issue is left out: its merge is done or abandoned, and the window
// judges it no more.
func ReadProjectMergeWaits(ctx context.Context, q refs.Queryer, project string) ([]IssueMergeWaits, error) {
	rows, err := q.Query(ctx, `
		select i.key from issues i
		where i.project_key = $1 and i.status <> 'done'
			and (exists (select 1 from issue_links l where l.issue_key = i.key and l.kind = 'merge_after')
				or exists (select 1 from merge_window_issue_receipts r where r.issue_key = i.key))
		order by i.key collate "C"
	`, project)
	if err != nil {
		return nil, fmt.Errorf("read the issues of %s with a merge order: %w", project, err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the issues of %s with a merge order: %w", project, err)
	}
	read, err := ReadIssueMergeWaits(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	listed := make([]IssueMergeWaits, len(keys))
	for index, key := range keys {
		listed[index] = read[key]
	}
	return listed, nil
}
