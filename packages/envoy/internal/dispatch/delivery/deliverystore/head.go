package deliverystore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var storedHeadSpellingStatement = store.NewStatement("delivery.storedHeadSpelling", `select repo from pull_request_heads where lower(repo) = lower($1) and number = $2 order by repo limit 1`, store.Read)
var pullRequestReadViaStatement = store.NewStatement("delivery.pullRequestReadVia", `select coalesce(read_via, ''), coalesce(pull_request_heads_moves_to(repo, number, url, read_via), '') from pull_request_heads where lower(repo) = lower($1) and number = $2 order by repo limit 1`, store.Read)
var headIssueBeforeStatement = store.NewStatement("delivery.headIssueBefore", `select issue_key from pull_request_heads where repo = $1 and number = $2 for no key update`, store.Lock)
var attributionBeforeStatement = store.NewStatement("delivery.attributionBefore", `
	select h.repo is not null, h.issue_key, h.attribution_source, r.issue_key,
		(select e.payload->>'source' from events e
		where e.issue_key = r.issue_key and e.type = $3 and e.payload->>'to' = r.issue_key
			and lower(e.payload->>'repo') = lower(pr.repo) and e.payload->>'number' = pr.number::text
		order by e.seq desc limit 1)
	from (select $1::text as repo, $2::int as number) pr
	`+followedHeadJoinPR+`
	`+ownerRowJoinPR, store.Read)
var lockHeadLinkReadStatement = store.NewStatement("delivery.lockHeadLinkRead", refs.PullRequestHeadLock, store.Lock)
var deleteReopenedDeliveryStatement = store.NewStatement("delivery.deleteReopenedDelivery", `delete from delivery_pull_requests where lower(repo) = lower($1) and number = $2 and coalesce(merge_event_at, merged_at) < $3`, store.Write)
var rekeyFormerHeadsStatement = store.NewStatement("delivery.rekeyFormerHeads", `select check_states_rekey_former_heads($1, $2, $3)`, store.Write)
var dropHeadStatement = store.NewStatement("delivery.dropHead", `delete from pull_request_heads where repo = $1 and number = $2`, store.Write)
var droppedHeadCreditsStatement = store.NewStatement("delivery.droppedHeadCredits", `select repo, issue_key, attribution_source, url from pull_request_heads where number = $1 and repo in ($2, $3) order by repo collate "C" for no key update`, store.Lock)
var unreadHeadsStatement = store.NewStatement("delivery.unreadHeads", `select repo, number from pull_request_heads where read_via is null and ((state = 'open' and checked_at is null) or (state = 'merged' and checked_at is null)) order by repo, number limit $1`, store.Read)
var rejudgedHeadsStatement = store.NewStatement("delivery.rejudgedHeads", `select repo, number from pull_request_heads where read_via is null and ((state = 'open' and attribution_rule < $1 and checked_at is not null) or (state = 'open' and attribution_rule = $1 and checked_at is not null and attribution_complete and read_inputs_digest is null) or (state = 'merged' and attribution_rule < $1 and checked_at is not null)) order by state <> 'open', checked_at, repo, number limit $2`, store.Read)
var leaveClosedHeadsUnreadStatement = store.NewStatement("delivery.leaveClosedHeadsUnread", `update pull_request_heads set checked_at = null where lower(repo) = lower($1) and state = 'open' and checked_at is not null and ((number = $2 and base_ref = $3) or ($4 and head_ref = $3))`, store.Write)

// ReadKeptHead locks a complete read whose attribution inputs still stand for the event.
func ReadKeptHead(ctx context.Context, db any, repo string, number int, head, base string, rule int, digest string, named bool) (*deliverydata.KeptAttribution, error) {
	kept, err := WithTx(ctx, db, func(tx pgx.Tx) (*deliverydata.KeptAttribution, error) {
		var kept deliverydata.KeptAttribution
		err := keptHeadReadStatement.QueryRow(ctx, tx, repo, number, head, base, rule, digest, named).
			Scan(&kept.IssueKey, &kept.Source, &kept.Complete, &kept.CheckedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return &kept, err
	})
	if err != nil {
		return nil, fmt.Errorf("read whether the row of %s#%d keeps its read at %s: %w", repo, number, head, err)
	}
	return kept, nil
}

// StoredCommitKeys reads keys only at the head, base and parser version that produced them.
func StoredCommitKeys(ctx context.Context, db any, repo string, number int, head, base string, version int) (*deliverydata.CommitKeys, error) {
	keys, err := WithTx(ctx, db, func(tx pgx.Tx) (*deliverydata.CommitKeys, error) {
		var keys deliverydata.CommitKeys
		err := storedCommitKeysStatement.QueryRow(ctx, tx, repo, number, head, base, version).Scan(&keys.Keys, &keys.TrailerKeys)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return &keys, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the stored commit keys of %s#%d at %s: %w", repo, number, head, err)
	}
	return keys, nil
}

// StoreCommitKeys files keys only while the accepted head still has their head and base.
func StoreCommitKeys(ctx context.Context, tx pgx.Tx, repo string, number int, head, base string, keys, trailers []string, version int) error {
	_, err := storeCommitKeysStatement.Exec(ctx, tx, repo, number, head, base, keys, trailers, version)
	return err
}

// StoreReadInputs retains the distinction between an unread input, an unusable digest and a usable digest.
func StoreReadInputs(ctx context.Context, tx pgx.Tx, repo string, number int, digest *string) error {
	_, err := storeReadInputsStatement.Exec(ctx, tx, repo, number, digest)
	return err
}

// StoredHeadSpelling returns an existing repository spelling or the supplied spelling.
func StoredHeadSpelling(ctx context.Context, tx pgx.Tx, repo string, number int) (string, error) {
	var stored string
	err := storedHeadSpellingStatement.QueryRow(ctx, tx, repo, number).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return repo, nil
	}
	return stored, err
}

// PullRequestReadVia returns the installation repository and a pending parent-row destination.
func PullRequestReadVia(ctx context.Context, db any, repo string, number int) (string, string, error) {
	type result struct{ via, own string }
	read, err := WithTx(ctx, db, func(tx pgx.Tx) (result, error) {
		var read result
		err := pullRequestReadViaStatement.QueryRow(ctx, tx, repo, number).Scan(&read.via, &read.own)
		if errors.Is(err, pgx.ErrNoRows) {
			return result{}, nil
		}
		return read, err
	})
	if err != nil {
		return "", "", fmt.Errorf("read the repository %s#%d was learned through: %w", repo, number, err)
	}
	return read.via, read.own, nil
}

// HeadIssueBefore locks the row and reads its attribution before a head write.
func HeadIssueBefore(ctx context.Context, tx pgx.Tx, repo string, number int) (*string, bool, error) {
	var issue *string
	err := headIssueBeforeStatement.QueryRow(ctx, tx, repo, number).Scan(&issue)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	return issue, err == nil, err
}

// CreditBefore is the attribution to retain when a head row is first inserted incompletely.
type CreditBefore struct {
	Issue  *string
	Source string
}

// AttributionBefore reads the effective prior attribution and its event source.
func AttributionBefore(ctx context.Context, tx pgx.Tx, repo string, number int, eventType string) (CreditBefore, error) {
	var headed bool
	var headIssue, headSource, recordIssue, movedBy *string
	if err := attributionBeforeStatement.QueryRow(ctx, tx, repo, number, eventType).Scan(&headed, &headIssue, &headSource, &recordIssue, &movedBy); err != nil {
		return CreditBefore{}, fmt.Errorf("read what %s#%d is credited to: %w", repo, number, err)
	}
	if headed {
		return CreditBefore{Issue: headIssue, Source: *headSource}, nil
	}
	if recordIssue != nil && movedBy != nil {
		return CreditBefore{Issue: recordIssue, Source: *movedBy}, nil
	}
	return CreditBefore{Issue: recordIssue, Source: "none"}, nil
}

// InsertHeadForAttribution installs the row that serializes an attribution recheck.
func InsertHeadForAttribution(ctx context.Context, tx pgx.Tx, head deliverydata.HeadRecord, rule int, issue *string, source string) error {
	_, err := insertHeadForAttributionStatement.Exec(ctx, tx, head.Repo, head.Number, head.HeadSHA, head.HeadRef, head.BaseRef, head.State, head.EventAt, head.CheckedAt, rule, issue, source)
	return err
}

// UpsertHeadRow applies the event ordering, completeness, and merge-preservation guards.
func UpsertHeadRow(ctx context.Context, db any, head deliverydata.HeadRecord, rule int) (bool, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (bool, error) {
		mergeCommit, mergedAt := "", (*time.Time)(nil)
		if head.State == "merged" {
			mergeCommit, mergedAt = head.MergeCommitSHA, head.MergedAt
		}
		var applied bool
		err := upsertHeadStatement.QueryRow(ctx, tx, head.Repo, head.Number, head.HeadSHA, head.HeadRef, head.BaseRef, head.State,
			head.IssueKey, head.AttributionSource, head.Title, head.URL, head.EventAt, head.CheckedAt,
			head.AttributionComplete, rule, mergeCommit, mergedAt, head.FromEvent, head.Before, head.ReadVia).Scan(&applied)
		return applied, err
	})
}

// StoreWindowClaim records a body claim only for the facts the head write accepted.
func StoreWindowClaim(ctx context.Context, tx pgx.Tx, head deliverydata.HeadRecord, key string, inRepo bool, channel string) error {
	_, err := storeWindowClaimStatement.Exec(ctx, tx, head.Repo, head.Number, key, inRepo, head.HeadSHA, head.EventAt, channel)
	return err
}

// IncompleteWindowAttribution owes a delayed attribution read.
func IncompleteWindowAttribution(ctx context.Context, tx pgx.Tx, repo string, number int, retry time.Duration, channel string) error {
	_, err := incompleteWindowAttributionStatement.Exec(ctx, tx, repo, number, retry, channel)
	return err
}

// WriteHeadLifetime preserves strict open-lifetime bounds for former heads.
func WriteHeadLifetime(ctx context.Context, tx pgx.Tx, head deliverydata.HeadRecord) error {
	if head.State != "open" || head.Reopened {
		if _, err := endHeadLifetimeStatement.Exec(ctx, tx, head.Repo, head.Number, head.State, head.Reopened, head.EventAt); err != nil {
			return fmt.Errorf("bound the open lifetime of %s#%d: %w", head.Repo, head.Number, err)
		}
	}
	if head.Before != "" {
		if _, err := recordFormerHeadStatement.Exec(ctx, tx, head.Repo, head.Number, head.Before, head.EventAt); err != nil {
			return fmt.Errorf("record the head %s#%d left: %w", head.Repo, head.Number, err)
		}
	}
	return nil
}

// LockHeadLinkRead takes the shared advisory lock with the platform lock-wait policy.
func LockHeadLinkRead(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	return lockHeadLinkReadStatement.ExecLockWait(ctx, tx, repo, number)
}

// DeleteReopenedDelivery removes a delivery record from before a reopen event.
func DeleteReopenedDelivery(ctx context.Context, tx pgx.Tx, head deliverydata.HeadRecord) error {
	_, err := deleteReopenedDeliveryStatement.Exec(ctx, tx, head.Repo, head.Number, head.EventAt)
	return err
}

// FollowHeadIssue updates delivery records only where this spelling owns their head.
func FollowHeadIssue(ctx context.Context, tx pgx.Tx, head deliverydata.HeadRecord) error {
	_, err := followHeadIssueStatement.Exec(ctx, tx, head.Repo, head.Number, head.IssueKey)
	return err
}

// QueueUnparkLinkedRead keeps the queue change in the attribution event write phase.
func QueueUnparkLinkedRead(batch *store.WriteBatch, repo string, number int, channel string) {
	UnparkLinkedReadStatement.QueueWrite(batch, "unpark the linked read", repo, number, channel)
}

// RekeyAndDropHead transfers former heads before removing the redundant row.
func RekeyAndDropHead(ctx context.Context, tx pgx.Tx, dropped, surviving string, number int) error {
	if _, err := rekeyFormerHeadsStatement.Exec(ctx, tx, dropped, surviving, number); err != nil {
		return err
	}
	_, err := dropHeadStatement.Exec(ctx, tx, dropped, number)
	return err
}

// HeadCredit is a locked row's attribution used to build owner events outside the store.
type HeadCredit struct {
	Repo        string
	Issue       *string
	Source, URL string
}

// DroppedHeadCredits locks both repository spellings in byte order.
func DroppedHeadCredits(ctx context.Context, tx pgx.Tx, dropped, surviving string, number int) (map[string]HeadCredit, error) {
	rows, err := droppedHeadCreditsStatement.Query(ctx, tx, number, dropped, surviving)
	if err != nil {
		return nil, err
	}
	credits, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (HeadCredit, error) {
		var credit HeadCredit
		err := row.Scan(&credit.Repo, &credit.Issue, &credit.Source, &credit.URL)
		return credit, err
	})
	if err != nil {
		return nil, err
	}
	found := make(map[string]HeadCredit, len(credits))
	for _, credit := range credits {
		found[credit.Repo] = credit
	}
	return found, nil
}

// HeadsAttributedTo reads the stored or request-local effective heads in one statement.
func HeadsAttributedTo(ctx context.Context, db any, issue string, answers []any, proposed bool, repo *string, links *[]string, sharedCommits *[2]string) ([]deliverydata.AttributedHead, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.AttributedHead, error) {
		var rows pgx.Rows
		var err error
		switch {
		case sharedCommits != nil:
			rows, err = sharedAttributedHeadStatement.Query(ctx, tx, issue, sharedCommits[0], sharedCommits[1])
		case proposed:
			var urls []string
			if links != nil {
				urls = *links
			}
			rows, err = headsAttributedAfterStatement.Query(ctx, tx, issue, repo, links != nil, urls)
		case len(answers) == 0:
			rows, err = headsAttributedWriterStatement.Query(ctx, tx, issue)
		default:
			rows, err = headsAttributedAnsweredStatement.Query(ctx, tx, append([]any{issue}, answers...)...)
		}
		if err != nil {
			return nil, fmt.Errorf("read the pull request heads of %s: %w", issue, err)
		}
		heads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.AttributedHead, error) {
			var head deliverydata.AttributedHead
			err := row.Scan(&head.Repo, &head.Number, &head.HeadSHA, &head.HeadRef, &head.BaseRef, &head.MergeCommitSHA, &head.Open, &head.CheckedAt, &head.EventAt,
				&head.LinkedRepo, &head.PullRepo, &head.MergedAt, &head.AttributionRule, &head.MergeRank, &head.InRepo)
			return head, err
		})
		if err != nil {
			return nil, fmt.Errorf("read the pull request heads of %s: %w", issue, err)
		}
		return heads, nil
	})
}

// NewestPullRequestHead reads the newest effective attributed head.
func NewestPullRequestHead(ctx context.Context, db any, issue string, answers []any) (deliverydata.NewestHead, bool, error) {
	type result struct {
		head  deliverydata.NewestHead
		found bool
	}
	read, err := WithTx(ctx, db, func(tx pgx.Tx) (result, error) {
		var row pgx.Row
		if len(answers) == 0 {
			row = newestHeadWriterStatement.QueryRow(ctx, tx, issue)
		} else {
			row = newestHeadAnsweredStatement.QueryRow(ctx, tx, append([]any{issue}, answers...)...)
		}
		var head deliverydata.NewestHead
		err := row.Scan(&head.Repo, &head.Number, &head.HeadSHA)
		if errors.Is(err, pgx.ErrNoRows) {
			return result{}, nil
		}
		return result{head: head, found: err == nil}, err
	})
	if err != nil {
		return deliverydata.NewestHead{}, false, fmt.Errorf("read the newest pull request head of %s: %w", issue, err)
	}
	return read.head, read.found, nil
}

// HeadStoredAt reads completeness and commit presence from the same effective row set.
func HeadStoredAt(ctx context.Context, db any, repo, sha, issue string, answers []any) (bool, bool, error) {
	type result struct{ stored, unattributed bool }
	read, err := WithTx(ctx, db, func(tx pgx.Tx) (result, error) {
		var row pgx.Row
		if len(answers) == 0 {
			row = headStoredAtWriterStatement.QueryRow(ctx, tx, repo, sha, issue)
		} else {
			row = headStoredAtAnsweredStatement.QueryRow(ctx, tx, append([]any{repo, sha, issue}, answers...)...)
		}
		var read result
		err := row.Scan(&read.stored, &read.unattributed)
		return read, err
	})
	if err != nil {
		return false, false, fmt.Errorf("read the stored pull request heads of %s at %s: %w", repo, sha, err)
	}
	return read.stored, read.unattributed, nil
}

// UnreadHeads reads the live unread arm of the reconcile pass.
func UnreadHeads(ctx context.Context, db any, limit int) ([]deliverydata.HeadRecord, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.HeadRecord, error) {
		rows, err := unreadHeadsStatement.Query(ctx, tx, limit)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, scanHeadKey)
	})
}

// RejudgedHeads reads the bounded old-rule arm of the reconcile pass.
func RejudgedHeads(ctx context.Context, db any, rule, limit int) ([]deliverydata.HeadRecord, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.HeadRecord, error) {
		rows, err := rejudgedHeadsStatement.Query(ctx, tx, rule, limit)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, scanHeadKey)
	})
}

func scanHeadKey(row pgx.CollectableRow) (deliverydata.HeadRecord, error) {
	var head deliverydata.HeadRecord
	err := row.Scan(&head.Repo, &head.Number)
	return head, err
}

// StampHeadChecked stamps a refused discovery independently of the caller's write attempt.
func StampHeadChecked(ctx context.Context, pool *store.Pool, repo string, number int, now time.Time, rule int) error {
	return Do(store.WithoutAttempt(ctx), pool, func(tx pgx.Tx) error {
		_, err := stampHeadCheckedStatement.Exec(ctx, tx, repo, number, now, rule)
		return err
	})
}

// StampRefusedWindowHead also preserves a delayed unowned open-head read.
func StampRefusedWindowHead(ctx context.Context, pool *store.Pool, repo string, number int, now time.Time, rule int, retry time.Duration, channel string) error {
	return Do(store.WithoutAttempt(ctx), pool, func(tx pgx.Tx) error {
		_, err := stampRefusedWindowHeadStatement.Exec(ctx, tx, repo, number, now, rule, retry, channel)
		return err
	})
}

// LeaveHeadsUnread invalidates the attribution read of the named pull requests.
func LeaveHeadsUnread(ctx context.Context, db any, repos []string, numbers []int64) error {
	return Do(ctx, db, func(tx pgx.Tx) error { _, err := leaveHeadsUnreadStatement.Exec(ctx, tx, repos, numbers); return err })
}

// QueueLinkedReads owes the configured repositories' reads in the caller's write phase.
func QueueLinkedReads(batch *store.WriteBatch, repos []string, numbers []int64, window []string, refresh, channel string) {
	linkedReadsOwedStatement.QueueWrite(batch, "owe the merge window the reads of the linked pull requests", repos, numbers, window, refresh, channel)
}

// OweLinkedReads owes reads in an existing transaction or an operation's own transaction.
func OweLinkedReads(ctx context.Context, db any, repos []string, numbers []int64, window []string, refresh, channel string) error {
	return Do(ctx, db, func(tx pgx.Tx) error {
		_, err := linkedReadsOwedStatement.Exec(ctx, tx, repos, numbers, window, refresh, channel)
		return err
	})
}

// LeaveClosedHeadsUnread invalidates open heads named by branch deletion or merge evidence.
func LeaveClosedHeadsUnread(ctx context.Context, pool *store.Pool, repo string, merged int64, branch string, deleted bool) (int64, error) {
	return WithTx(ctx, pool, func(tx pgx.Tx) (int64, error) {
		tag, err := leaveClosedHeadsUnreadStatement.Exec(ctx, tx, repo, merged, branch, deleted)
		return tag.RowsAffected(), err
	})
}
