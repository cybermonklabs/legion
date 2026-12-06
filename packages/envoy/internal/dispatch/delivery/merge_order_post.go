package delivery

// merge_order_post.go maps what a posted merge window verdict says of the merge order
// (mergewindow.OrderPost) to #6373's receipts and notices (merge_order_receipts.go), and records
// them in the transaction that records the post (dispatch://INFRA-7889/artifact/plan-md, "Receipts
// and notices (from #6373)"). The window's evaluator calls RecordMergeOrderPost through its
// Receipts callback, which cmd/dispatch sets: mergewindow cannot import this package, which
// imports it.

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// mergeOrderHoldWaits is the merge wait each reason an order holds a check
// (mergewindow.Holder.Reason) is written as.
var mergeOrderHoldWaits = map[string]string{
	mergewindow.HoldOrderPending:  MergeWaitOrderPending,
	mergewindow.HoldSeparateEntry: MergeWaitSeparateEntry,
	mergewindow.HoldUnenforceable: MergeWaitUnenforceable,
}

// mergeOrderCompletions is each reason a predecessor has not completed its merge
// (mergewindow.MergeCompletion.Reason) with the notice it reserves, "" for none: a predecessor
// closed without a merge or parked reserves a notice of its reason. Every one waits order_pending
// where the coverage gate leaves the order Not judged, since the predecessor's merge is still to
// come.
var mergeOrderCompletions = map[string]string{
	mergewindow.CompletionStillMerging:   "",
	mergewindow.CompletionNotMerged:      "",
	mergewindow.CompletionClosedUnmerged: MergeAttentionClosedUnmerged,
	mergewindow.CompletionParked:         MergeAttentionParked,
}

// reservedNotices is each merge_order_attention reason a post reserves beside the notices its
// receipts' waits reserve (mergeWaitNotices), and the only ones ReserveMergeOrderAttention takes:
// a predecessor closed without a merge, a predecessor parked, and an order whose coverage the
// window lost. The outbox's `cancelled` stays unwritten: Dispatch has no status for it.
var reservedNotices = []string{MergeAttentionClosedUnmerged, MergeAttentionParked, MergeAttentionCoverageLost}

// MergeOrderNotice is one notice reserved in merge_order_attention: the dependent, the predecessor
// its merge_after link names, the reason, and the row's detail, the window's own words
// (attentionDetail), which MergeOrderReceipts leaves to RecordMergeOrderPost.
type MergeOrderNotice struct {
	Dependent, Predecessor, Reason, Detail string
}

// MergeOrderReceipts is what post says of the merge order, as #6373's receipts and outbox take it.
// Each issue of a pull request at the head gets one receipt where it holds a merge order, waits on
// a predecessor, or inherits a rank along the order, its RelationDigest left to the caller
// (RecordMergeOrderPost); one with none of these gets none, so the project's merge waits list it
// only where the order touches it. Where the window did not judge the head's order
// (OrderPost.Judged), no issue gets a receipt or a notice: an unread order is no empty wait.
//
// A subject that is queued lands, so its receipt waits on nothing and it reserves no notice.
// Every other subject waits, once for each predecessor and by the first reason that holds:
//   - on each order holder of its verdict, by the hold's reason (mergeOrderHoldWaits);
//   - on each predecessor its verdict lists as Unenforced, queued_alias;
//   - on each predecessor of the head's order whose completion was not read, order_unknown;
//   - where the repository's coverage is not enforced, on each other predecessor not complete,
//     order_pending, whatever its completion's reason (mergeOrderCompletions).
//
// It reserves, for each link of the subject's own merge order to a predecessor not complete, the
// notice of that predecessor's completion reason (closed_unmerged or parked,
// mergeOrderCompletions), and coverage_lost where the coverage is not enforced: every merge_after
// link was written while the window enforced the dependent's repository (the API refuses one
// otherwise), so an order the coverage gate holds lost its coverage since. The notices of the waits
// themselves (unreadable, unenforceable, queued_alias) are RecordIssueMergeReceipts'. A hold or
// completion reason it does not know is an error.
//
// Its receipt inherits, where the pull request counts at ranks lent along the merge order above
// its own (OrderSubject.Lenders), each of those ranks and each issue that lends one. Two pull
// requests of one issue at the head make one receipt.
func MergeOrderReceipts(post mergewindow.OrderPost) ([]IssueMergeReceipt, []MergeOrderNotice, error) {
	if !post.Judged {
		return nil, nil, nil
	}
	var receipts []IssueMergeReceipt
	var notices []MergeOrderNotice
	ordered := map[string]bool{}
	notice := func(dependent, predecessor, reason string) {
		if n := (MergeOrderNotice{Dependent: dependent, Predecessor: predecessor, Reason: reason}); !slices.Contains(notices, n) {
			notices = append(notices, n)
		}
	}
	for _, subject := range post.Subjects {
		if subject.IssueKey == "" {
			continue
		}
		index := slices.IndexFunc(receipts, func(r IssueMergeReceipt) bool { return r.IssueKey == subject.IssueKey })
		if index < 0 {
			index = len(receipts)
			receipts = append(receipts, IssueMergeReceipt{IssueKey: subject.IssueKey})
		}
		receipt := &receipts[index]
		ordered[subject.IssueKey] = len(subject.Order.After) > 0
		wait := func(predecessor, reason string) {
			if !slices.ContainsFunc(receipt.Waits, func(w MergeWait) bool { return w.Predecessor == predecessor }) {
				receipt.Waits = append(receipt.Waits, MergeWait{Predecessor: predecessor, Reason: reason})
			}
		}
		for _, lender := range subject.Lenders {
			if receipt.InheritedRank == nil {
				receipt.InheritedRank = &InheritedRank{}
			}
			if !slices.Contains(receipt.InheritedRank.Ranks, lender.Rank) {
				receipt.InheritedRank.Ranks = append(receipt.InheritedRank.Ranks, lender.Rank)
			}
			if !slices.Contains(receipt.InheritedRank.LentBy, lender.Issue) {
				receipt.InheritedRank.LentBy = append(receipt.InheritedRank.LentBy, lender.Issue)
			}
		}
		if subject.Verdict.Kind == mergewindow.Queued {
			continue
		}
		for _, holder := range subject.Verdict.Holders {
			if holder.Reason == "" {
				continue
			}
			reason, known := mergeOrderHoldWaits[holder.Reason]
			if !known {
				return nil, nil, fmt.Errorf("%s is held by %s for %q, which maps to no merge wait", subject.IssueKey, holder.IssueKey, holder.Reason)
			}
			wait(holder.IssueKey, reason)
		}
		for _, predecessor := range subject.Verdict.Unenforced {
			wait(predecessor, MergeWaitQueuedAlias)
		}
		for _, predecessor := range post.Predecessors {
			completion := predecessor.Completion
			if completion.Complete {
				continue
			}
			linked := slices.Contains(subject.Order.After, predecessor.IssueKey)
			if !completion.Known {
				wait(predecessor.IssueKey, MergeWaitOrderUnknown)
			} else {
				reserves, known := mergeOrderCompletions[completion.Reason]
				if !known {
					return nil, nil, fmt.Errorf("%s has not completed its merge for %q, which maps to no merge wait", predecessor.IssueKey, completion.Reason)
				}
				if !post.Coverage.Enforced {
					wait(predecessor.IssueKey, MergeWaitOrderPending)
				}
				if linked && reserves != "" {
					notice(subject.IssueKey, predecessor.IssueKey, reserves)
				}
			}
			if linked && !post.Coverage.Enforced {
				notice(subject.IssueKey, predecessor.IssueKey, MergeAttentionCoverageLost)
			}
		}
	}
	return slices.DeleteFunc(receipts, func(r IssueMergeReceipt) bool {
		return !ordered[r.IssueKey] && len(r.Waits) == 0 && r.InheritedRank == nil
	}), notices, nil
}

// RecordMergeOrderPost records, in tx, the transaction that records post's verdict
// (mergewindow.Evaluator.Receipts), what that verdict says of the merge order
// (MergeOrderReceipts): it replaces the receipts of post's head (RecordIssueMergeReceipts), each
// with its issue's relation digest as tx reads it, and reserves the notices beside them in one call
// (ReserveMergeOrderAttention). An issue whose merge_after links, as tx reads them, name other
// predecessors than the pass judged (OrderSubject.Order) gets no receipt and no notice: the write
// that changed them woke the evaluator, whose next pass judges them. It answers what publishes the
// issue.merge_wait_changed events it appended, which the caller calls once tx commits.
func RecordMergeOrderPost(ctx context.Context, tx pgx.Tx, broker *events.Broker, post mergewindow.OrderPost) (publish func(), err error) {
	failed := func(err error) (func(), error) {
		return nil, fmt.Errorf("record the merge order of %s@%s: %w", post.Repo, post.Head, err)
	}
	receipts, notices, err := MergeOrderReceipts(post)
	if err != nil {
		return failed(err)
	}
	judged := map[string][]string{}
	for _, subject := range post.Subjects {
		judged[subject.IssueKey] = subject.Order.After
	}
	keys := make([]string, len(receipts))
	for index, receipt := range receipts {
		keys[index] = receipt.IssueKey
	}
	digests, err := MergeOrderRelationDigests(ctx, tx, keys)
	if err != nil {
		return failed(err)
	}
	current := func(issue string) bool {
		return slices.Equal(digestPredecessors(digests[issue]), slices.Sorted(slices.Values(judged[issue])))
	}
	var kept []IssueMergeReceipt
	for _, receipt := range receipts {
		if current(receipt.IssueKey) {
			receipt.RelationDigest = digests[receipt.IssueKey]
			kept = append(kept, receipt)
		}
	}
	appended, err := RecordIssueMergeReceipts(ctx, tx, broker, post.Repo, post.Head, post.CheckRunID, post.Fingerprint, kept)
	if err != nil {
		return failed(err)
	}
	var reserved []MergeOrderNotice
	for _, notice := range notices {
		if !current(notice.Dependent) {
			continue
		}
		why := notice.Reason
		if why == MergeAttentionCoverageLost {
			why += " (" + cmp.Or(post.Coverage.Reason, mergewindow.CoverageUnread) + ")"
		}
		notice.Detail = attentionDetail(why, post.CheckRunID, post.Repo, post.Head)
		reserved = append(reserved, notice)
	}
	if err := ReserveMergeOrderAttention(ctx, tx, reserved); err != nil {
		return failed(err)
	}
	return func() {
		for _, event := range appended {
			broker.Publish(event)
		}
	}, nil
}

// digestPredecessors is the predecessors a relation digest (MergeOrderRelationDigests) names, in
// its order, nil for none.
func digestPredecessors(digest string) []string {
	if digest == "" {
		return nil
	}
	pairs := strings.Split(digest, ",")
	predecessors := make([]string, len(pairs))
	for index, pair := range pairs {
		predecessors[index], _, _ = strings.Cut(pair, "@")
	}
	return predecessors
}

// ReserveMergeOrderAttention reserves, in tx and in one statement, the one due notice of each of
// notices on its dependent's merge order after its predecessor, in merge_order_attention under
// #6373's key (reserveAttention): the dependent, the predecessor, the generation of the
// dependent's merge_after link to it (issue_links.created_at) and the reason, with the notice's
// Detail, the window's own words, beside it. The window's posting transaction calls it
// (RecordMergeOrderPost) for closed_unmerged, parked and coverage_lost, the reasons no wait of a
// receipt reserves (reservedNotices); a notice of any other reason is refused, and then none is
// reserved. `on conflict do nothing` makes a repeated post, a second pass or a restart reserve
// nothing more and keep the row's message id, and a link removed and added again is a new
// generation with a notice of its own. A dependent that holds no merge_after link to the
// predecessor reserves nothing. #6373's sweep (api.Background.RunMergeOrderAttention) sends each
// row.
func ReserveMergeOrderAttention(ctx context.Context, tx pgx.Tx, notices []MergeOrderNotice) error {
	for _, notice := range notices {
		if !slices.Contains(reservedNotices, notice.Reason) {
			return fmt.Errorf("reserve %s's notice on %s for %q, which is none of %v", notice.Dependent, notice.Predecessor, notice.Reason, reservedNotices)
		}
	}
	if err := reserveAttention(ctx, tx, notices); err != nil {
		return fmt.Errorf("reserve %d merge order notices: %w", len(notices), err)
	}
	return nil
}
