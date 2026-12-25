package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// PullRequestHead is one pull request's current head, as pull_request_heads stores it, and the
// one shape every writer of that row fills in (UpsertPullRequestHead).
type PullRequestHead struct {
	Repo                string
	Number              int
	HeadSHA             string
	HeadRef             string
	BaseRef             string
	State               string
	IssueKey            *string
	AttributionSource   string
	AttributionReason   string
	AttributionComplete bool
	Title               string
	URL                 string
	EventAt             *time.Time
	CheckedAt           *time.Time
	MergeCommitSHA      string
	MergedAt            *time.Time
	ReadVia             string
	HeadRepo            string
	HeadRepoID          int64
	FromEvent           bool
	Before              string
	Reopened            bool
	attributionCheck    *headAttributionCheck
	// identity is what headIdentity answered of the write's read and its inputs, which the write
	// calls it with again on the locked row (The recheck, upsertPullRequestHeadInTx); nil for a write
	// that names its head repository as it is (HeadRepo, HeadRepoID).
	identity                 *headIdentityCheck
	windowClaimKey           string
	windowClaimRead          bool
	windowClaimInRepo        bool
	windowAttributionPending bool
	// historyKeys is the keys of the whole history the write's attribution read (attributeHead);
	// nil where it read none. upsertHeadKeys says when the row keeps them.
	historyKeys *commitKeys
	// historyDecided is whether the attempt is complete and its credit one the history decides: the
	// deciding rank is a commit trailer or below, or no source named an issue
	// (headAttributionResult.history).
	historyDecided bool
	// stamp is what a read-only caller's stamp carries of the row it stamps (headForRefresh), so the
	// stamp lays the row's proof as the writer's stamp leaves it; nil for every write.
	stamp *stampedProof
	// incomplete is the read whose attempt left the attribution incomplete: its id (ReadIDOf), the
	// moment it read at and why (headAttributionResult.incompleteRead). The row stores it beside an
	// attribution it leaves incomplete and none beside one it leaves complete
	// (attribution_incomplete_by, _cause and _at, headLaidRules). Zero where the write names none.
	incomplete EarlierRead
}

// commitKeys is the keys a whole history names, as attributionInputsFrom takes them: the commits'
// trailer keys and every key they mention, each in commit order.
type commitKeys struct {
	trailers, mentions []string
}

// stampedProof is the proof a row holds as a read-only caller's stamp of it carries it, and
// judged, whether the row is complete and its credit unproven (headProven): such a row is one the
// whole-read trigger, pull_request_heads_whole_read, judges at any update, the writer's stamp
// (MarkPullRequestHeadChecked) among them, so that stamp leaves it incomplete, at a rule of at
// most wholeReadJudgedRule, stamped with wholeReadJudgement.
type stampedProof struct {
	wholeRead, historyDecided, judged bool
}

// wholeReadJudgement is the cause pull_request_heads_whole_read stamps on a row it judges
// incomplete, with no read's id and the moment of the write, and wholeReadJudgedRule the rule it
// caps that row's at. wholeReadJudgedRule is the release before's AttributionRuleVersion: at or
// above that release's rule, so its reconcile's rule arm never offers the row, and below this
// build's, so this build's offers it.
const (
	wholeReadJudgement  = "judged before the whole commit-history read"
	wholeReadJudgedRule = 18
)

// headIdentityCheck is a write's headIdentity input (in), the answer on the row it read (first),
// and whether the no-issue guard left its commits unread (guarded). judge is what a complete write
// that carries no attribution check (the refresh) judges its credit with again where the locked row
// changed (The recheck, step 4); nil where the write carries one.
type headIdentityCheck struct {
	in      identityIn
	first   identityOut
	guarded bool
	judge   *headAttributionCheck
}

type headAttributionCheck struct {
	attributor *Attributor
	facts      attributionFacts
	headRepo   string
}

const storeWindowClaim = `
	with written as (
		insert into merge_bot_pull_request_claims as claim (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
		select h.repo, h.number, h.head_sha, h.event_at, $3, $4
		from pull_request_heads h where h.repo = $1 and h.number = $2 and h.state = 'open'
			and h.head_sha = $5 and h.event_at is not distinct from $6::timestamptz
		on conflict (repo, number) do update set
			(head_sha, updated_at, body_issue_key, head_in_repo) =
			(excluded.head_sha, excluded.updated_at, excluded.body_issue_key, excluded.head_in_repo)
		where (claim.head_sha, claim.updated_at, claim.body_issue_key, claim.head_in_repo) is distinct from
			(excluded.head_sha, excluded.updated_at, excluded.body_issue_key, excluded.head_in_repo)
		returning 1
	)
	select pg_notify($7, '') from written`

// PullRequestHeadState is the state a row stores for a pull request from GitHub's own word for
// it: state is GitHub's `state` of the pull request, open or closed, and merged whether it
// merged. A pull request that merged is merged, one that is closed without merging is closed,
// and any other is open. The merge is tested first because GitHub calls a merged pull request
// closed. Every writer passes GitHub's state, never an event's action (envelopeHeadState): GitHub
// sends a `pull_request` event with every action on a pull request already closed — a label, an
// edit, a lock, the auto-merge and merge-queue removals a close sets off — and an action names a
// state only for opened, reopened and closed, so a state read from the action stores a closed pull
// request as open again and makes it a subject of its issue's checks (headsAttributedQuery).
func PullRequestHeadState(state string, merged bool) string {
	if merged {
		return "merged"
	}
	if state == "closed" {
		return "closed"
	}
	return "open"
}

func envelopeHeadState(payload map[string]string) (state string, stated bool) {
	merged := payload["merged"] == "true"
	if given := payload["state"]; given != "" || merged {
		return PullRequestHeadState(given, merged), true
	}
	switch payload["action"] {
	case "closed":
		return "closed", true
	case "opened", "reopened":
		return "open", true
	}
	return "open", false
}

// ErrHeadNotStored marks a failure that left a pull request's head row unwritten and that
// making the same attempt again may get past, as against a failure to attribute one: nothing
// else in Dispatch repairs a head row that write did not reach — the reconcile's passes read only
// the rows a write left unread (ListStalePullRequestHeads), so a row no write ever made is offered
// to nothing, and a row the write did not reach keeps the head of the write before it until the
// pull request's next event. The `pull_request` envelope's handler tests for it and hands the
// envelope back for redelivery rather than acking it (Intake.handlePullRequestEnvelope,
// Intake.deliver), up to headWriteMaxDeliveries deliveries of it, since the write claims the
// envelope's delivery in its own transaction before it writes anything (claimEffect,
// effectPullRequestHead): a redelivery writes the head whole where the failed attempt wrote
// nothing, and nothing where that attempt had in fact landed.
//
// It marks every database failure on the way to that write and not the write alone, because
// they all end the same way and a connection-level outage reaches the earlier ones first.
// recordPullRequestHead's path to the write is one read and the write: the attribution's own read
// of the issues its candidates name (headAttribution, through resolveAttributionCandidates). A
// head row lost because Postgres refused that read is as lost as one lost at the insert,
// so recordPullRequestHead marks it (markHeadNotStored). Before it, for an `edited` envelope of a
// merged pull request, handlePullRequestEnvelope writes the forget of the delivery row's inputs
// (ForgetAttributionInputs), and marks its failure the same way, so the envelope is handed back
// before any head write and the redelivery makes both.
//
// A read of GitHub the App refused, a rate limit included, is no failure of that path at all:
// recordPullRequestHead writes the row from the envelope alone, as an incomplete write, which
// leaves it unread for the reconcile's own next pass (UpsertPullRequestHead). Handing a
// rate-limited envelope back instead would spend the limit over again on every redelivery.
var ErrHeadNotStored = errors.New("the pull request's head row was not stored")

func markHeadNotStored(err error) error {
	return fmt.Errorf("%w: %w", ErrHeadNotStored, err)
}

// UpsertPullRequestHead writes one pull request's head row. An event older than the one the row
// already holds changes nothing: GitHub redelivers and the reconcile reads concurrently, so the
// row keeps the newest `updated_at` either has seen rather than whichever write landed last.
// Every writer carries one — the envelope its own, the reconcile and the read-through the
// pull request's `updated_at` as GitHub answered it — so a write with no event time is only one
// whose envelope carried none; it always applies, as does one landing on a row that has none.
//
// Only a write that read every attribution source may replace the row's issue
// (AttributionComplete); an incomplete one leaves issue_key and attribution_source exactly as
// they stand, since it saw less of the pull request than the read that stored them may have, or
// met a source that moved after its read (upsertPullRequestHeadInTx). An incomplete write never
// carries an issue of its own, so keeping the stored pair costs it nothing.
// A write that did read every source and found nobody is complete, and clears: GitHub's answer is
// the whole truth about the row. So is a cut envelope of a fork's head: such a head attributes
// nobody whatever its body says (headAttribution), so the cut hides no source from it.
//
// The row stores the write's completeness (attribution_complete) under the guard every other
// column is written under, by headLaidRules' rule, which a read-only caller's laying of its
// request's answers shares: a complete write stores true, and an incomplete one false beside the
// issue it keeps, so a reader can tell an issue a full read decided from one an incomplete write
// left standing (HeadStoredAt). A write the guard refuses leaves it as it is.
//
// A complete write also stores a fresh whole-read marker (attribution_whole_read_at) and whether a
// whole history decided the credit (attribution_history_decided); upsertHeadKeys says which commit
// keys the row keeps. An incomplete write stores no marker.
//
// read_via is the fork a parent's pull request was learned through where the App is not installed
// on the parent (PullRequestHead.ReadVia, ReadCommitPulls): a write that names one stores it, a
// write that names none keeps the row's, and an event's copy of the pull request clears it, since an
// event of the row's own repository reaches Dispatch only once the App is installed on it, by
// headLaidRules' rule, which a read-only caller's laying shares. It holds no credit: head_repo and
// head_repo_id (PullRequestHead.HeadRepo, HeadRepoID) are the head's repository and its GitHub id,
// which every writer takes from headIdentity, so a fork's pull request's credit is held to its head
// repository whatever the key (planB-tables.md). A write that names no head repository keeps the
// row's. The write calls headIdentity again on the locked row (The recheck): a complete write whose
// identity changed under it stands only where the second call agrees.
//
// Every write replaces the row's read time with its own: checked_at becomes the time of the read
// the write carries, and none where it carries none. A row with none is unread, and the reconcile
// reads it at its next pass, an open row and a merged one alike, whatever its issue
// (ListStalePullRequestHeads); no pass reads a row a read has stamped. This is the one list of
// what leaves a row unread, and every other passage cites this function:
//
//   - a write that carries no read: an envelope or a read-through that did not read every
//     attribution source (AttributionComplete above), a refresh whose history read failed, though
//     not for good (commitReadRefusedForGood), with no stored keys standing in for it, but an open
//     parent's pull request's, which the parent pull requests step reads again an hour on
//     (readPullRequestHead), and an envelope that does not say the pull request's state
//     (envelopeHeadState);
//   - an event's copy no newer than the row that says open where the row says closed, closed
//     where it says open, or another head: two copies of one second delivered in the other
//     order cannot be ordered (headLaidRules);
//   - a read of GitHub in the row's own second whose head or state differs from the row's, unless
//     it says merged: it may have been answered before the event the row holds (headReadConflict);
//   - an issue write that adds or removes a link to the pull request's URL, which no GitHub event
//     reports (LeaveLinkedHeadsUnread);
//   - a branch push that says an open pull request may have closed or merged without its
//     closed event reaching Dispatch (LeaveClosedHeadsUnread);
//   - an event or refresh whose attribution a change of what it reads from Dispatch, a link most
//     often, overtook before its write (UpsertPullRequestHead, leaveUnreadIfOvertaken).
//
// An event's copy no newer than the row that agrees with its state and its head keeps the row's
// read time, complete or not. Keeping an earlier read's time over a write that carried none
// instead kept that read's issue, or a state an envelope only guessed, on the row for good, since
// nothing offered it again. No write un-merges a merged row (headWriteKeepsMerge).
//
// attribution_rule follows checked_at, and it is the bound of the reconcile's rule arm: a
// write carrying no read time leaves the stored rule alone, while a refresh that did read GitHub
// ends the row's offer to the current rule whether or not it could attribute it, but for one
// whose history read failed, though not for good, with no stored keys standing in for it, which
// carries no read time and so keeps the stored rule (readPullRequestHead). The rule
// written is AttributionRuleVersion, bound here and carried in no field of PullRequestHead, so
// every write stamps the rule this build judges by and no writer can leave a row claiming a
// rule that never judged it. An insert writes it outright: a row this build has just made was
// judged by this build's rule. A test that needs a row of an older rule sets attribution_rule
// itself, with one update.
//
// Every write, applied or refused by the event-time guard, ends the holds of its head commit:
// right after the row's advisory lock, in its own transaction, it deletes the commit_pull_reads
// rows of head.HeadSHA in head.Repo, the repository compared without case (endCommitPullReads).
// The delete takes the rows of one pair before any owner lock this write takes, so two head writes
// cannot each hold an owner lock while waiting on the other's rows. A refused write costs at most
// one more ask of GitHub, and a transaction that fails rolls the delete back with the write.
//
// A merged pull request's merge commit is recorded as on its base branch, for good, as soon as
// this row is written: GitHub completing the merge is itself the proof that the branch held
// that commit, and branch_commits keeps a yes for good (branch.go). A later compare may be
// impossible if the branch was rewritten or the App can no longer read the repository. An open
// pull request's test-merge commit proves nothing about branch membership.
//
// The row is written whether or not the `where` guard above applied this write's facts. The
// guard is about which event's facts the row keeps, not about whether the merge happened, and
// GitHub's merge proves the fact whatever order the events arrive in. The time recorded is
// time.Now() rather than a clock threaded through every caller of this function, which would
// buy nothing: a yes never goes stale, so checked_at only records when the fact was learned
// and no reader measures a yes against it.
//
// The head row and that seed are written in one transaction, so the two land together or
// neither does and the caller is told. branch.go logs its own failed writes and carries on,
// which is right for every answer it writes: those are answers a compare read can earn again a
// moment later. A merge is evidence even if GitHub cannot answer a compare read later, so failing
// the write lets the caller handle the missing proof. The reconcile logs it and retries later
// (reconcilePullRequestHeads); the results reader returns the error to the route
// (ReadThroughCommitPulls). Both statements are `on conflict … do update`, so a write made
// again writes the same pair and costs nothing.
//
// A write with a delivery id in ctx (deliveryIDOf: the intake's) claims its effect (claimEffect,
// effectPullRequestHead) in the same transaction, before it writes anything, so a delivery seen
// again writes nothing: not the head, its event, its branch commit, its lifetime or its former
// head, and so none of the check-state marks those rows' triggers make, and it drops no row of
// another case spelling (rekeyAndDropHead). A failed write records no claim, so its
// redelivery writes it all.
//
// broker is what the attribution's own events are appended through, and it may be nil: a nil
// broker writes the row and appends nothing, so a caller that holds none hands over nothing
// else. The two writers that hold one hand it over — the `pull_request` envelope the intake's
// (recordPullRequestHead) and the reconcile's refresh the reconcile's (RefreshPullRequestHead)
// — so every move either of them makes is recorded, and so does the results read's own
// read-through (api/results.go, api/results_comparison.go). A test is the caller that passes nil.
//
// The events are appended only where this write may replace the row's issue (AttributionComplete
// above), and only where it did: the row's issue is read under its own lock before the write, and
// the two are compared after it. An incomplete write cannot move an attribution, a write the
// event-time guard refused changed no row, and a write that stores the issue the row already
// held moved nothing — none of the three appends anything.
//
// An applied upsert batches the event appends with the unpark of the owed link read, and a
// complete one then writes the head row's issue to the pull request's delivery row
// (followHeadIssue) in a statement of its own, after that batch and every other write, as the last
// statement before the commit. An issue PATCH locks its owner before writing that same owed row,
// and RecordDeployedEvents locks its owner before it writes the delivery row, so the head write
// takes any owner locks before sending the batch.
//
// An event or a results read-through also supplies the attribution inputs it read. After taking
// the row lock, the write checks those inputs against Dispatch again, with no GitHub call. A
// changed answer cannot replace the row's issue: it leaves the row unread and owes only this
// pull request a new link read, in the same commit. Thus an older write cannot overwrite a link
// refresh that completed while its attribution waited. A link that commits after this check
// owes its own read; that read cannot publish its head row until this write releases the lock.
// The issue-link API still takes no head-row lock in its transaction.
//
// The row written is the one the pull request is already stored under where one exists
// (storedHeadSpelling): pull_request_heads keys a row by its repository as written, so a write
// under `acme/widgets` lands on the row stored as `Acme/Widgets` rather than making a second row
// of the same pull request. Where a row is also stored exactly as head.Repo, a second row under
// another spelling stored before writes landed on a stored spelling, the write drops it
// (rekeyAndDropHead): no write would refresh it, and the reconcile would offer it at every pass
// (ListStalePullRequestHeads); dropped, it leaves one pull request one row and one attribution.
// The drop takes the dropped row's lifetime bounds and former heads onto the surviving row first,
// so the cascade of the delete takes no former head that is still a head of the open lifetime,
// and it appends the move from the dropped row's issue to the surviving row's where the two
// differ, before the write's own move. Drop and write are one transaction, so a failure leaves the
// two rows as they were and the next write of either key drops the pair again.
//
// The write also keeps the pull request's current open lifetime and the heads that lifetime's
// pushes replaced (pull_request_former_heads), in the same transaction (writeHeadLifetime):
// closed_at and opened_at bound the lifetime, and a push belongs to it only when its event time
// is strictly after the later of the two. GitHub's updated_at counts whole seconds, so a push of
// the very second a pull request closed or reopened cannot be told from one before it without a
// read of GitHub, and the strict rule records no former head for it in any order of arrival: its
// head stays the open head, and a push one second later keeps its former head. A head the
// delivery reconcile or a read-through learns, which carry no `before`, records no former head.
//
// Every error this function answers is ErrHeadNotStored: nothing of the row, the seed and the
// events was written, and the caller may write all three again.
func UpsertPullRequestHead(ctx context.Context, pool *store.Pool, broker *events.Broker, head PullRequestHead) error {
	_, err := upsertPullRequestHead(ctx, pool, broker, head)
	return err
}

// upsertPullRequestHead drops the pull request's stored row from the read ctx carries (ReadScope)
// once the transaction has ended, so that read reads again a row this write may have changed.
func upsertPullRequestHead(ctx context.Context, pool *store.Pool, broker *events.Broker, head PullRequestHead) (headWritten, error) {
	defer readScopeOf(ctx).forgetStoredHistory(head.Repo, head.Number)
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return headWritten{}, fmt.Errorf("%w: open the write of the head of %s#%d: %w", ErrHeadNotStored, head.Repo, head.Number, err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if claimed, err := claimEffect(ctx, tx, effectPullRequestHead); err != nil || !claimed {
		if err != nil {
			return headWritten{}, fmt.Errorf("%w: record the delivery of the head of %s#%d: %w", ErrHeadNotStored, head.Repo, head.Number, err)
		}
		return headWritten{}, nil
	}
	written, err := upsertPullRequestHeadInTx(ctx, tx, broker, head)
	if err != nil {
		return headWritten{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return headWritten{}, fmt.Errorf("%w: store the head of %s#%d: %w", ErrHeadNotStored, written.repo, head.Number, err)
	}
	for _, event := range written.moved {
		broker.Publish(event)
	}
	return written, nil
}

type headWritten struct {
	repo    string
	applied bool
	moved   []model.Event
}

func upsertPullRequestHeadInTx(ctx context.Context, tx pgx.Tx, broker *events.Broker, head PullRequestHead) (headWritten, error) {
	seedsBranch := head.seedsBranch()
	if err := lockHeadLinkReadOf(ctx, tx, head.Repo, head.Number); err != nil {
		return headWritten{}, markHeadNotStored(err)
	}
	if err := endCommitPullReads(ctx, tx, head.Repo, head.HeadSHA); err != nil {
		return headWritten{}, markHeadNotStored(err)
	}
	repo, err := storedHeadSpelling(ctx, tx, head.Repo, head.Number)
	if err != nil {
		return headWritten{}, err
	}
	records := broker != nil && head.AttributionComplete
	var moved []model.Event
	if repo != head.Repo {
		var writes *string
		if records {
			writes = head.IssueKey
		}
		dropped, err := rekeyAndDropHead(ctx, tx, broker, head.Repo, repo, head.Number, writes)
		if err != nil {
			return headWritten{}, markHeadNotStored(err)
		}
		moved = dropped
	}
	head.Repo = repo
	left, locked, stored, err := headIssueBefore(ctx, tx, head.Repo, head.Number)
	if err != nil {
		return headWritten{}, err
	}
	if !stored {
		before, err := attributionBefore(ctx, tx, head.Repo, head.Number)
		if err != nil {
			return headWritten{}, markHeadNotStored(err)
		}
		left = before.issue
		if !head.AttributionComplete {
			head.IssueKey, head.AttributionSource = before.issue, before.source
		}
		if head.attributionCheck != nil {
			if _, err := tx.Exec(ctx, insertHeadForAttribution,
				head.Repo, head.Number, head.HeadSHA, head.HeadRef, head.BaseRef, head.State,
				head.EventAt, head.CheckedAt, AttributionRuleVersion, left, before.source); err != nil {
				return headWritten{}, markHeadNotStored(err)
			}
			if left, locked, _, err = headIssueBefore(ctx, tx, head.Repo, head.Number); err != nil {
				return headWritten{}, err
			}
		}
	}
	overtaken, err := recheckHeadWrite(ctx, tx, &head, locked)
	if err != nil {
		return headWritten{}, err
	}
	if overtaken {
		head.AttributionComplete, head.IssueKey = false, left
	}
	applied, err := upsertHeadRow(ctx, tx, head)
	if err != nil {
		return headWritten{}, err
	}
	written := headWritten{repo: head.Repo, applied: applied}
	if applied {
		if head.windowClaimRead {
			if _, err := tx.Exec(ctx, storeWindowClaim, head.Repo, head.Number, head.windowClaimKey,
				head.windowClaimInRepo, head.HeadSHA, head.EventAt, mergewindow.MergeWindowChannel); err != nil {
				return headWritten{}, markHeadNotStored(err)
			}
		}
		recordMove := records && !sameText(left, head.IssueKey)
		if recordMove {
			if _, err := claimEffect(ctx, tx, effectAttribution); err != nil {
				return headWritten{}, markHeadNotStored(err)
			}
		}
		if written.moved, err = writeHeadAttributionAndLinkRead(ctx, tx, broker, head, left, recordMove); err != nil {
			return headWritten{}, markHeadNotStored(err)
		}
	}
	if head.windowAttributionPending && applied {
		if _, err := tx.Exec(ctx, incompleteWindowAttribution, head.Repo, head.Number, windowLinkRetryAfter, mergewindow.MergeWindowChannel); err != nil {
			return headWritten{}, markHeadNotStored(err)
		}
	}
	if overtaken && applied && head.attributionCheck != nil {
		if unread, owed := head.attributionCheck.attributor.oweWindowReads(ctx, tx, head.Repo, head.Number, true); unread != nil || owed != nil {
			if unread != nil {
				return headWritten{}, markHeadNotStored(unread)
			}
			return headWritten{}, markHeadNotStored(owed)
		}
	}
	if err := writeHeadLifetime(ctx, tx, head); err != nil {
		return headWritten{}, err
	}
	if seedsBranch {
		if err := writeBranchCommit(ctx, tx, head.Repo, head.BaseRef, head.MergeCommitSHA, true, time.Now()); err != nil {
			return headWritten{}, fmt.Errorf("%w: %w", ErrHeadNotStored, err)
		}
	}
	if head.Reopened && head.EventAt != nil {
		if _, err := tx.Exec(ctx, `
			delete from delivery_pull_requests
			where lower(repo) = lower($1) and number = $2
				and coalesce(merge_event_at, merged_at) < $3
		`, head.Repo, head.Number, head.EventAt); err != nil {
			return headWritten{}, markHeadNotStored(err)
		}
	} else if applied && head.AttributionComplete {
		if _, err := tx.Exec(ctx, followHeadIssue, head.Repo, head.Number, head.IssueKey); err != nil {
			return headWritten{}, markHeadNotStored(err)
		}
	}
	written.moved = append(moved, written.moved...)
	return written, nil
}

func storedHeadSpelling(ctx context.Context, tx pgx.Tx, repo string, number int) (string, error) {
	var stored string
	err := tx.QueryRow(ctx, `
		select repo from pull_request_heads where lower(repo) = lower($1) and number = $2 order by repo limit 1
	`, repo, number).Scan(&stored)
	if err == nil {
		return stored, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("%w: read the spelling %s#%d is stored under: %w", ErrHeadNotStored, repo, number, err)
	}
	return repo, nil
}

// storedHeadOf reads, in one query, what a writer reads of repoFull#number's row before it
// attributes (storedHead): the identity function's stored inputs, read_via, and PR A's own, the
// repository a fork-keyed row's url names with the row's number where the row has no read_via (a
// parent's pull request a release before this one keyed under the fork, where the App is installed
// on the parent), by the rule the parent pull requests move reads such a row by
// (pull_request_heads_moves_to); of the first spelling, and zero where no row is stored. It reads
// through answers (newHeadsStatement), so a read-only caller judges a second answer of one pull
// request in one request against the row its first answer laid, as the writer judges it against
// the row it stored.
func storedHeadOf(ctx context.Context, db store.Queryer, repoFull string, number int, answers HeadAnswers) (storedHead, error) {
	query, args := storedHeadOfRead.query(answers, repoFull, number)
	var stored storedHead
	err := db.QueryRow(ctx, query, args...).Scan(&stored.name, &stored.readVia, &stored.id, &stored.issueKey, &stored.own)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedHead{}, nil
	}
	if err != nil {
		return storedHead{}, fmt.Errorf("read the stored head of %s#%d: %w", repoFull, number, err)
	}
	return stored, nil
}

var storedHeadOfQuery = `
	select coalesce(nullif(h.head_repo, ''), nullif(h.read_via, ''), ''), coalesce(h.read_via, ''), coalesce(h.head_repo_id, 0),
		coalesce(h.issue_key, ''),
		coalesce((select pull_request_heads_moves_to(p.repo, p.number, p.url, h.read_via) from public.pull_request_heads p
			where p.repo = h.repo and p.number = h.number), '')
	from pull_request_heads h where lower(h.repo) = lower($1) and h.number = $2 order by h.repo limit 1`

var storedHeadOfRead = newHeadsStatement("", storedHeadOfQuery, 2, "")

func writeHeadLifetime(ctx context.Context, tx pgx.Tx, head PullRequestHead) error {
	closes := head.State != "open"
	if closes || head.Reopened {
		if _, err := tx.Exec(ctx, endHeadLifetime, head.Repo, head.Number, closes, head.Reopened, head.EventAt); err != nil {
			return fmt.Errorf("%w: bound the open lifetime of %s#%d: %w", ErrHeadNotStored, head.Repo, head.Number, err)
		}
	}
	if head.Before != "" {
		if _, err := tx.Exec(ctx, recordFormerHead, head.Repo, head.Number, head.Before, head.EventAt); err != nil {
			return fmt.Errorf("%w: record the head %s#%d left: %w", ErrHeadNotStored, head.Repo, head.Number, err)
		}
	}
	return nil
}

const endHeadLifetime = `
	with bounds as (
		update pull_request_heads h set
			closed_at = case when $3::boolean
				then greatest(coalesce(h.closed_at, '-infinity'::timestamptz), coalesce($5::timestamptz, now()))
				else h.closed_at end,
			opened_at = case when $4::boolean
				then greatest(coalesce(h.opened_at, '-infinity'::timestamptz), coalesce($5::timestamptz, now()))
				else h.opened_at end,
			reopen_event_at = case when $4::boolean
				then greatest(h.reopen_event_at, $5::timestamptz)
				else h.reopen_event_at end
		where h.repo = $1 and h.number = $2
		returning greatest(h.closed_at, h.opened_at) as cutoff
	)
	delete from pull_request_former_heads f using bounds
	where lower(f.repo) = any(check_states_repo_spellings($1)) and f.number = $2
		and bounds.cutoff is not null and (f.event_at is null or f.event_at <= bounds.cutoff)`

const recordFormerHead = `
	insert into pull_request_former_heads (repo, number, head_sha, event_at)
	select h.repo, h.number, $3, $4::timestamptz from pull_request_heads h
	where h.repo = $1 and h.number = $2 and h.state = 'open'
		and (greatest(h.closed_at, h.opened_at) is null or $4::timestamptz > greatest(h.closed_at, h.opened_at))
	on conflict (repo, number, head_sha) do update
		set event_at = greatest(pull_request_former_heads.event_at, excluded.event_at)`

func (head PullRequestHead) seedsBranch() bool {
	return head.State == "merged" && head.BaseRef != "" && head.MergeCommitSHA != ""
}

// AttributionEventType is the event a head write appends when a pull request's issue changes:
// one on the issue the pull request left and one on the issue it reached, each carrying the
// same payload, so either issue's timeline shows the whole move. A pull request that reaches an
// issue from nobody appends one event, on the issue it reached, and one that is uncredited
// appends one on the issue it left.
const AttributionEventType = "issue.pull_request_attribution_changed"

// AttributionEventActor writes every issue.pull_request_attribution_changed: a system actor,
// since no person or session asked for the move — a link someone added, a branch GitHub
// reported, or this build's own ranking of the sources decided it. Broker.Notify is false for a
// system actor, which keeps the event out of inboxes and routed delivery; the outbox publishes
// it on the issue's subject as it does every unpublished event, and the event feed and the
// event log carry it.
var AttributionEventActor = model.Actor{Kind: "system", ID: "delivery-attribution"}

// IssuePullRequestAttributionEventPayload is an issue.pull_request_attribution_changed event's
// payload: the pull request (its repository, number and URL), the issue it left and the issue it
// reached — either is null, never both — the attribution source that decided the new issue
// (attributionSource, "none" where the pull request is now credited to nobody), and the actual
// deciding input as non-empty reason text.
type IssuePullRequestAttributionEventPayload struct {
	Repo   string  `json:"repo"`
	Number int     `json:"number"`
	URL    string  `json:"url"`
	From   *string `json:"from"`
	To     *string `json:"to"`
	Source string  `json:"source"`
	Reason string  `json:"reason"`
}

func attributionMoveEvents(repo string, number int, url string, from, to *string, source, reason string) []model.Event {
	payload := IssuePullRequestAttributionEventPayload{
		Repo: repo, Number: number, URL: url, From: from, To: to, Source: source, Reason: reason,
	}
	moves := make([]model.Event, 0, 2)
	for _, issue := range []*string{from, to} {
		if issue != nil {
			moves = append(moves, model.Event{IssueKey: issue, Type: AttributionEventType, Actor: AttributionEventActor, Payload: payload})
		}
	}
	return moves
}

func writeHeadAttributionAndLinkRead(
	ctx context.Context, tx pgx.Tx, broker *events.Broker, head PullRequestHead, left *string, recordMove bool,
) ([]model.Event, error) {
	var changes []model.Event
	if recordMove {
		changes = attributionMoveEvents(head.Repo, head.Number, head.URL, left, head.IssueKey, head.AttributionSource, head.AttributionReason)
		if err := broker.LockOwners(ctx, tx, changes...); err != nil {
			return nil, fmt.Errorf("record the attribution of %s#%d: %w", head.Repo, head.Number, err)
		}
	}
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for i, event := range changes {
			if err := broker.QueueAppend(batch, event, func(written model.Event) {
				changes[i] = written
			}); err != nil {
				return fmt.Errorf("record the attribution of %s#%d: %w", head.Repo, head.Number, err)
			}
		}
		batch.Queue("unpark the linked read", unparkLinkedRead, head.Repo, head.Number)
		return nil
	}); err != nil {
		return nil, err
	}
	return changes, nil
}

var followHeadIssue = `
	update delivery_pull_requests pr
	set issue_key = $3::text, attribution_inputs_stale = true, attribution_gone_since = null, attribution_retry_after = null,
		updated_at = greatest(clock_timestamp(), pr.updated_at + interval '1 microsecond')
	from (
		select stored.repo, stored.number, h.repo as head_repo
		from delivery_pull_requests stored
		` + followedHeadJoin("stored") + `
		where lower(stored.repo) = lower($1) and stored.number = $2
	) followed
	where pr.repo = followed.repo and pr.number = followed.number and followed.head_repo = $1
		and pr.issue_key is distinct from $3::text`

// headIssueBefore reads, under the row's lock, the row's issue and the identity function's stored
// inputs of the locked row (The recheck, step 1).
func headIssueBefore(ctx context.Context, tx pgx.Tx, repoFull string, number int) (*string, storedHead, bool, error) {
	var issue *string
	var locked storedHead
	err := tx.QueryRow(ctx, `
		select issue_key, coalesce(nullif(head_repo, ''), nullif(read_via, ''), ''), coalesce(read_via, ''), coalesce(head_repo_id, 0)
		from pull_request_heads where repo = $1 and number = $2 for no key update
	`, repoFull, number).Scan(&issue, &locked.name, &locked.readVia, &locked.id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, storedHead{}, false, nil
	}
	if err != nil {
		return nil, storedHead{}, false, fmt.Errorf("%w: read the issue of %s#%d: %w", ErrHeadNotStored, repoFull, number, err)
	}
	if issue != nil {
		locked.issueKey = *issue
	}
	return issue, locked, true, nil
}

// recheckHeadWrite is the locked recheck of head's write (planB-tables.md, "The recheck"), on the
// row as locked: it calls headIdentity again with the write's payload inputs and the locked row's,
// and answers whether a complete write is overtaken. A standing write, and an incomplete one, store
// the second call's name and id; an overtaken write stores the locked row's. A write that holds no
// identity check judges its attribution again as before (headAttributionCheck) and stores the head
// repository it names.
func recheckHeadWrite(ctx context.Context, tx pgx.Tx, head *PullRequestHead, locked storedHead) (bool, error) {
	check := head.attributionCheck
	judgeWith := func(c headAttributionCheck, heldName, keptIssue string, held bool) (bool, error) {
		facts, headRepo := c.facts, c.headRepo
		if held {
			if heldName != "" {
				facts.Repo, headRepo = heldName, heldName
			}
			facts.keptIssue = keptIssue
		}
		again, err := c.attributor.headAttribution(ctx, silentLog, tx, nil, facts, headRepo)
		if err != nil {
			return false, markHeadNotStored(err)
		}
		if sameText(again.issueKey, head.IssueKey) && again.source == head.AttributionSource {
			head.AttributionReason = again.reason
			return true, nil
		}
		return false, nil
	}
	identity := head.identity
	if identity == nil {
		if check == nil {
			return false, nil
		}
		held, err := judgeWith(*check, "", "", false)
		return !held, err
	}
	again := identity.in
	again.stored = locked
	second := headIdentity(again)
	if second.writeName != "" && !strings.EqualFold(second.writeName, head.Repo) {
		if err := endCommitPullReads(ctx, tx, second.writeName, head.HeadSHA); err != nil {
			return false, markHeadNotStored(err)
		}
	}
	head.HeadRepo, head.HeadRepoID = second.writeName, second.writeID
	judge := check
	if judge == nil {
		// A complete write that carries no attribution check (the refresh) stands on the row it read
		// as today (leaveUnreadIfOvertaken judges its credit again after the write); where the locked
		// row changed, it is judged again with the second call's heldName and keptIssue (step 4).
		if !head.AttributionComplete {
			return false, nil
		}
		judge = identity.judge
	}
	var judgeErr error
	judged := func(heldName, keptIssue string) bool {
		if judge == nil || check == nil && identity.in.stored.sameRow(locked) {
			return true
		}
		held, err := judgeWith(*judge, heldName, keptIssue, true)
		judgeErr = errors.Join(judgeErr, err)
		return held
	}
	outcome := identityRecheck(identity.first, second, identity.in.stored, locked, identity.guarded, judged)
	if judgeErr != nil {
		return false, judgeErr
	}
	if outcome == recheckOvertaken {
		head.HeadRepo, head.HeadRepoID, head.CheckedAt = locked.name, locked.id, nil
		return true, nil
	}
	return false, nil
}

type creditBefore struct {
	issue  *string
	source string
}

func attributionBefore(ctx context.Context, tx pgx.Tx, repoFull string, number int) (creditBefore, error) {
	var headed bool
	var headIssue, headSource, recordIssue, movedBy *string
	err := tx.QueryRow(ctx, `
		select h.repo is not null, h.issue_key, h.attribution_source, r.issue_key,
			(select e.payload->>'source' from events e
			where e.issue_key = r.issue_key and e.type = $3 and e.payload->>'to' = r.issue_key
				and lower(e.payload->>'repo') = lower(pr.repo) and e.payload->>'number' = pr.number::text
			order by e.seq desc limit 1)
		from (select $1::text as repo, $2::int as number) pr
		`+followedHeadJoin("pr")+`
		`+ownerRowJoin("pr"), repoFull, number, AttributionEventType).Scan(&headed, &headIssue, &headSource, &recordIssue, &movedBy)
	if err != nil {
		return creditBefore{}, fmt.Errorf("read what %s#%d is credited to: %w", repoFull, number, err)
	}
	switch {
	case headed:
		return creditBefore{issue: headIssue, source: *headSource}, nil
	case recordIssue != nil && movedBy != nil:
		return creditBefore{issue: recordIssue, source: *movedBy}, nil
	}
	return creditBefore{issue: recordIssue, source: string(sourceNone)}, nil
}

const ownContextRollbackBound = 2 * time.Second

func rollbackOnItsOwnContext(ctx context.Context, tx pgx.Tx) {
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), ownContextRollbackBound)
	defer cancel()
	_ = tx.Rollback(rollback)
}

const headLaidColumns = `head_sha, base_ref, state, issue_key, event_at, checked_at, head_ref, merge_commit_sha, merged_at, attribution_rule, attribution_complete, attribution_source, attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at, read_via, head_repo, head_repo_id`

// headProofColumns is what the reads of the results path read of a row's proof besides
// headLaidColumns, two booleans no table column holds as they are: attribution_whole_read, that the
// row is complete and holds the whole-read marker a complete write stores, and
// attribution_history_decided, that a whole history decided its credit, which holds only beside
// the marker. storedHeadsRelation derives both from the row; answeredHeadsRelation lays them.
const headProofColumns = `attribution_whole_read, attribution_history_decided`

const storedProof = `attribution_complete and attribution_whole_read_at is not null,
	coalesce(attribution_history_decided, false) and attribution_complete and attribution_whole_read_at is not null`

// safeSources is the sources whose credit no history read can change, the SQL list: headProven
// takes a row of any other source, a value no build names included, as proven only by its marker.
const safeSources = `('branch', 'external_link', 'github_issue_link')`

func headProven(alias string) string {
	return "(" + alias + ".attribution_whole_read or " + alias + ".attribution_source in " + safeSources + ")"
}

// headRefused is the SQL, over the results path's relation pull_request_heads aliased as alias,
// that the row's stamp was made at the row's read time (AttributedHead.Refused).
func headRefused(alias string) string {
	return "coalesce(" + alias + ".attribution_incomplete_at = " + alias + ".checked_at, false)"
}

type headComparisons struct {
	headColumn, baseColumn, stateColumn, merged string
}

// headLaying is headLaidRules' answer: rules, one for each of headLaidColumns, the guard,
// unmoved, the SQL that the row ends at the head and base it held, which each caller's commit keys
// follow (upsertHeadKeys, laid_heads' keys_kept), and facts, the rule of facts_at for a laying that
// names it: the read time of the write that last carried the pull request's facts. facts follows
// checked_at's rule branch for branch, taking the write's checked_at exactly where checked_at takes
// it and keeping the stored facts_at on every other branch, so a write the row keeps its own read
// time for proves nothing new.
type headLaying struct {
	rules                 []string
	guard, unmoved, facts string
}

func headLaidRules(complete, hasMerge, hasReadVia, hasHeadRepo, fromEvent, replacedHead string, compare headComparisons) headLaying {
	rowState, writeState := "stored."+compare.stateColumn, "excluded."+compare.stateColumn
	headDiffers := "excluded." + compare.headColumn + " <> stored." + compare.headColumn
	stateDiffers := writeState + " <> " + rowState
	writeMerged := writeState + " = " + compare.merged
	isRead := "true"
	if fromEvent != "" {
		isRead = "not " + fromEvent
	}
	readConflict := headReadConflict(isRead, writeMerged, headDiffers, stateDiffers)
	laying := headLaying{guard: headWriteApplies + " and " + headWriteKeepsMerge(rowState+" = "+compare.merged, writeMerged)}
	sameHeadAndBase := "excluded." + compare.headColumn + " = stored." + compare.headColumn + " and excluded." +
		compare.baseColumn + " = stored." + compare.baseColumn
	laying.unmoved = "(" + sameHeadAndBase + ")"
	state := "excluded.state"
	checked := "case when " + readConflict + " then null else excluded.checked_at end"
	laying.facts = "case when " + readConflict + " then stored.facts_at else excluded.checked_at end"
	rule := "case when excluded.checked_at is null then stored.attribution_rule else excluded.attribution_rule end"
	headSHA, baseRef, headRef := "excluded.head_sha", "excluded.base_ref", "excluded.head_ref"
	readVia := "case when " + hasReadVia + " then excluded.read_via else stored.read_via end"
	if fromEvent != "" {
		readVia = "case when " + fromEvent + " then null when " + hasReadVia + " then excluded.read_via else stored.read_via end"
		noNewer := "(" + fromEvent + " and not coalesce(excluded.event_at > stored.event_at, false))"
		unordered := "(" + noNewer + " and " + stateDiffers + " and " + writeState + " <> " + compare.merged + ")"
		state = "case when " + unordered + " then 'open' else excluded.state end"
		moved := "(" + noNewer + " and " + headDiffers + ")"
		checked = "case when " + unordered + " or " + moved + " or " + readConflict + " then null when " + noNewer + " then stored.checked_at else excluded.checked_at end"
		laying.facts = "case when " + unordered + " or " + moved + " or " + readConflict + " then stored.facts_at when " + noNewer + " then stored.facts_at else excluded.checked_at end"
		rule = "case when " + noNewer + " or excluded.checked_at is null then stored.attribution_rule else excluded.attribution_rule end"
		if replacedHead != "" {
			replaced := headCopyOfReplaced(fromEvent, replacedHead, compare.headColumn)
			headSHA = "case when " + replaced + " then stored.head_sha else excluded.head_sha end"
			baseRef = "case when " + replaced + " then stored.base_ref else excluded.base_ref end"
			headRef = "case when " + replaced + " then stored.head_ref else excluded.head_ref end"
			laying.unmoved = "(" + replaced + " or " + sameHeadAndBase + ")"
		}
	}
	laying.rules = []string{
		headSHA, baseRef, state,
		"case when " + complete + " then excluded.issue_key else stored.issue_key end",
		"coalesce(excluded.event_at, stored.event_at)",
		checked,
		headRef,
		"case when " + hasMerge + " then excluded.merge_commit_sha else stored.merge_commit_sha end",
		"coalesce(excluded.merged_at, stored.merged_at)",
		rule,
		complete,
		"case when " + complete + " then excluded.attribution_source else stored.attribution_source end",
		"case when " + complete + " then null else excluded.attribution_incomplete_by end",
		"case when " + complete + " then null else excluded.attribution_incomplete_cause end",
		"case when " + complete + " then null else excluded.attribution_incomplete_at end",
		readVia,
		"case when " + hasHeadRepo + " then excluded.head_repo else stored.head_repo end",
		"case when " + hasHeadRepo + " then excluded.head_repo_id else stored.head_repo_id end",
	}
	return laying
}

func headCopyOfReplaced(fromEvent, replacedHead, headColumn string) string {
	return "(" + fromEvent + " and not coalesce(excluded.event_at > stored.event_at, false) and coalesce(excluded." +
		headColumn + " = " + replacedHead + ", false))"
}

func headReadConflict(isRead, merged, headDiffers, stateDiffers string) string {
	return "(" + isRead + " and excluded.event_at = stored.event_at and not " + merged +
		" and (" + headDiffers + " or " + stateDiffers + "))"
}

func headWriteKeepsMerge(storedMerged, excludedMerged string) string {
	return "not (" + storedMerged + " and not " + excludedMerged + ")"
}

const headWriteApplies = `(excluded.event_at is null or stored.event_at is null or excluded.event_at >= stored.event_at)`

var upsertHeadLaying = headLaidRules("$13::boolean", "excluded.merge_commit_sha <> ''", "excluded.read_via is not null",
	"excluded.head_repo is not null", "$17::boolean", "stored.head_before_sha", headComparisons{headColumn: "head_sha", baseColumn: "base_ref", stateColumn: "state", merged: "'merged'"})

var upsertHeadReplaced = headCopyOfReplaced("$17::boolean", "stored.head_before_sha", "head_sha")

const upsertHeadPush = `($17::boolean and excluded.head_before_sha is not null)`

// upsertHeadKeys is the rule of one of the row's three commit key columns: the write's where it
// carries keys (PullRequestHead.historyKeys) and is no copy of the head a push replaced, the row's
// where the row keeps its head and base, and none where either moves, since the keys are of the
// history at one head and base.
func upsertHeadKeys(column string) string {
	return "case when $21::boolean and not " + upsertHeadReplaced + " then excluded." + column +
		" when " + upsertHeadLaying.unmoved + " then stored." + column + " end"
}

// insertHeadForAttribution is the row a write of a pull request Dispatch holds no row of inserts
// to lock before it judges the attribution again (upsertPullRequestHeadInTx), which the write then
// lands on. It is written incomplete: under the column's default, complete, the whole-read trigger
// would read a row of a source a history can change as a complete write with no marker and cap its
// rule at wholeReadJudgedRule, which an event's write no newer than this row keeps (headLaidRules),
// so the reconcile would read the pull request again.
const insertHeadForAttribution = `
	insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state,
		event_at, checked_at, facts_at, attribution_rule, issue_key, attribution_source, attribution_complete)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $8, $9, $10, $11, false) on conflict (repo, number) do nothing`

// LockPullRequestHead takes, in tx, the lock every write of repo#number's head row takes
// (refs.PullRequestHeadLock), held to tx's end: a writer outside this package that must not write
// while the pull request's head moves takes it before it reads the row, and a head write waits for
// it, so either that writer's read and write come before the move or the move comes before its
// read.
func LockPullRequestHead(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	if err := lockHeadLinkReadOf(ctx, tx, repo, number); err != nil {
		return fmt.Errorf("lock the head of %s#%d: %w", repo, number, err)
	}
	return nil
}

func lockHeadLinkReadOf(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	return store.ExecLockWait(ctx, tx, refs.PullRequestHeadLock, repo, number)
}

const linkReadHeadState = `h.state in ('open', 'merged')`

const unparkLinkedRead = `
	with made_due as (
		update pull_request_link_reads l set due_at = clock_timestamp()
		where l.repo = lower($1) and l.number = $2 and l.due_at = 'infinity'
			and exists (select from pull_request_heads h
				where h.repo = $1 and h.number = $2 and ` + linkReadHeadState + `)
		returning l.repo
	)
	select pg_notify('` + MergeWindowRefreshChannel + `', repo) from made_due`

// upsertHeadQuery's proof (migration 20261224055602): a complete write stores a fresh marker,
// attribution_whole_read_at, a moment past the row's own, as ForgetAttributionInputs moves
// updated_at, so the trigger pull_request_heads_whole_read sees the write name it; an incomplete
// one stores none. The commit keys follow the head the row ends with (upsertHeadKeys), so the check
// constraint never refuses a write. attribution_history_decided is true only where a complete write
// says its history decided the credit and the row ends with keys read at its head, the condition
// computed from the keys' own rule, since a write of one second may move the head under a write
// decided from stored keys; a copy of the head a push replaced was judged at that head, so it is
// never history decided.
var upsertHeadQuery = `
	with written as (insert into pull_request_heads as stored (
		repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
		title, url, event_at, checked_at, attribution_rule, merge_commit_sha, merged_at, head_before_sha,
		attribution_complete, attribution_whole_read_at, attribution_commit_trailer_keys, attribution_commit_keys,
		attribution_commit_keys_head, attribution_history_decided,
		attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at, read_via, facts_at,
		head_repo, head_repo_id
	)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $14, $15, $16, nullif($18::text, ''), $13,
		case when $13::boolean then clock_timestamp() end,
		case when $21::boolean then $19::text[] end, case when $21::boolean then $20::text[] end,
		case when $21::boolean then $3 end, $13::boolean and $21::boolean and $22::boolean,
		case when not $13::boolean then nullif($23::text, '') end, case when not $13::boolean then nullif($24::text, '') end,
		case when not $13::boolean then $25::timestamptz end, nullif($26::text, ''), $12,
		nullif($27::text, ''), case when $27::text <> '' then nullif($28::bigint, 0) end)
	on conflict (repo, number) do update set
		(` + headLaidColumns + `) = (` + strings.Join(upsertHeadLaying.rules, ", ") + `),
		facts_at = ` + upsertHeadLaying.facts + `,
		ci_head_version = case when ` + upsertHeadPush + `
			then coalesce(stored.ci_head_version, 0) + 1 else stored.ci_head_version end,
		ci_read_sha = case when ` + upsertHeadPush + ` then null else stored.ci_read_sha end,
		ci_read_version = case when ` + upsertHeadPush + ` then null else stored.ci_read_version end,
		title = excluded.title,
		url = excluded.url,
		head_before_sha = case when ` + upsertHeadReplaced + ` then stored.head_before_sha
			when excluded.head_before_sha is not null or excluded.head_sha <> stored.head_sha then excluded.head_before_sha
			else stored.head_before_sha end,
		attribution_whole_read_at = case when $13::boolean
			then greatest(clock_timestamp(), stored.attribution_whole_read_at + interval '1 microsecond') end,
		attribution_commit_trailer_keys = ` + upsertHeadKeys("attribution_commit_trailer_keys") + `,
		attribution_commit_keys = ` + upsertHeadKeys("attribution_commit_keys") + `,
		attribution_commit_keys_head = ` + upsertHeadKeys("attribution_commit_keys_head") + `,
		attribution_history_decided = $13::boolean and $22::boolean and not ` + upsertHeadReplaced + `
			and (` + upsertHeadKeys("attribution_commit_keys_head") + `) is not null
	where ` + upsertHeadLaying.guard + `
	returning 1)
	select exists (select from written)`

func upsertHeadRow(ctx context.Context, db store.Queryer, head PullRequestHead) (bool, error) {
	mergeCommit, mergedAt := "", (*time.Time)(nil)
	if head.State == "merged" {
		mergeCommit, mergedAt = head.MergeCommitSHA, head.MergedAt
	}
	var trailers, mentions []string
	if head.historyKeys != nil {
		trailers, mentions = nonNil(head.historyKeys.trailers), nonNil(head.historyKeys.mentions)
	}
	var applied bool
	err := db.QueryRow(ctx, upsertHeadQuery,
		head.Repo, head.Number, head.HeadSHA, head.HeadRef, head.BaseRef, head.State,
		head.IssueKey, head.AttributionSource, head.Title, head.URL, head.EventAt, head.CheckedAt,
		head.AttributionComplete, AttributionRuleVersion, mergeCommit, mergedAt, head.FromEvent, head.Before,
		trailers, mentions, head.historyKeys != nil, head.historyDecided,
		head.incomplete.By, head.incomplete.Cause, head.incomplete.moment(), head.ReadVia,
		head.HeadRepo, head.HeadRepoID,
	).Scan(&applied)
	if err != nil {
		return false, fmt.Errorf("%w: store the head of %s#%d: %w", ErrHeadNotStored, head.Repo, head.Number, err)
	}
	return applied, nil
}

func rekeyAndDropHead(ctx context.Context, tx pgx.Tx, broker *events.Broker, dropped, survivingRepo string, number int, writes *string) ([]model.Event, error) {
	if err := lockHeadLinkReadOf(ctx, tx, survivingRepo, number); err != nil {
		return nil, err
	}
	var moved []model.Event
	if broker != nil {
		var err error
		if moved, err = dropMoveEvents(ctx, tx, broker, dropped, survivingRepo, number, writes); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(ctx, `select check_states_rekey_former_heads($1, $2, $3)`, dropped, survivingRepo, number); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `delete from pull_request_heads where repo = $1 and number = $2`, dropped, number); err != nil {
		return nil, err
	}
	return moved, nil
}

func dropMoveEvents(ctx context.Context, tx pgx.Tx, broker *events.Broker, dropped, survivingRepo string, number int, writes *string) ([]model.Event, error) {
	rows, err := tx.Query(ctx, `
		select repo, issue_key, attribution_source, url from pull_request_heads
		where number = $1 and repo in ($2, $3)
		order by repo collate "C"
		for no key update`, number, dropped, survivingRepo)
	if err != nil {
		return nil, err
	}
	type row struct {
		issue       *string
		source, url string
	}
	found := map[string]row{}
	for rows.Next() {
		var repo string
		var r row
		if err := rows.Scan(&repo, &r.issue, &r.source, &r.url); err != nil {
			rows.Close()
			return nil, err
		}
		found[repo] = r
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	left, leftFound := found[dropped]
	kept, keptFound := found[survivingRepo]
	if !leftFound || !keptFound || sameText(left.issue, kept.issue) {
		return nil, nil
	}
	moved := attributionMoveEvents(survivingRepo, number, kept.url, left.issue, kept.issue, kept.source,
		"the head row stored as "+dropped+" was dropped for the one stored as "+survivingRepo)
	owners := moved
	if writes != nil {
		owners = append(moved[:len(moved):len(moved)], model.Event{IssueKey: writes})
	}
	if err := broker.LockOwners(ctx, tx, owners...); err != nil {
		return nil, err
	}
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for i, event := range moved {
			if err := broker.QueueAppend(batch, event, func(written model.Event) { moved[i] = written }); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return moved, nil
}

// AttributedHead is one pull request Dispatch holds for an issue, as the results read names it
// among the heads a `before_merge` check compares its results with: the repository of its head's
// commit, the pull request's number, whether it is open, the commit its head is, and the two times
// Dispatch may have learned that head by. Repo is the pull request's repository, the row's key,
// which a reader names beside the number and a read of the row takes (MergeTime); HeadRepo is the
// repository of its head commit (pull_request_head_repository: head_repo, else read_via), Repo
// where the head is the pull request's own. Names, CIRecordRepo and HeadAt are the one rule every
// reader asks of the two (INFRA-3663 PR B). CheckedAt is when Dispatch last read the pull
// request from GitHub and EventAt is the pull request's own update time as its newest webhook
// event carried it; each is nil where no writer has carried it. The reader shows the later of the
// two and names which it is (model.BasisLearnedReadAt, model.BasisLearnedUpdatedAt). LinkedRepo is
// the repository of a pull request the issue links in a repository it does not resolve to
// (linkedPullRequestTerms), as those terms read it, and "" for a pull request attributed to it:
// the reader names that repository beside the number, which alone would read as a pull request
// of the issue's own repository.
//
// MergedAt is when a merged pull request merged, as GitHub gave it (pull_request_heads.merged_at),
// and nil where Dispatch holds no time of its merge; AttributionRule is the rule that last judged
// the row (AttributionRuleVersion). The results read orders an issue's merged pull requests by the
// two (MergeTime): the newest is the one that merged last.
type AttributedHead struct {
	Repo            string
	Number          int
	HeadSHA         string
	HeadRef         string
	InRepo          bool
	Open            bool
	CheckedAt       *time.Time
	EventAt         *time.Time
	LinkedRepo      string
	HeadRepo        string
	MergedAt        *time.Time
	AttributionRule int
	// Proven is whether the row's credit is proven (headProven), or whether the row is of a pull
	// request the issue links in a repository it does not resolve to (LinkedRepo).
	Proven bool
	// Refused is whether the row's stamp was made at the row's read time (headRefused), and
	// Incomplete that stamp, zero where the row holds none.
	Refused    bool
	Incomplete EarlierRead
	MergeRank  int
}

// ApplicabilityBranch is the branch a check can name in the pull request's repository.
func (head AttributedHead) ApplicabilityBranch() string {
	if !head.InRepo {
		return ""
	}
	return head.HeadRef
}

// MergeTime is one merged pull request row as a read that orders merged pull requests by when
// each merged takes it: the row's repository and number, when it merged (nil where the row holds
// no time of its merge), and the rule that last judged the row (AttributionRuleVersion), which
// says whether a read of GitHub may still give it a time. An AttributedHead gives one (MergeTime).
type MergeTime struct {
	Repo            string
	Number          int
	MergedAt        *time.Time
	AttributionRule int
}

// MergeTime is head's row as a read orders merged pull requests by when each merged, keyed by the
// row's own repository (Repo), since a refresh of the merge time reads the row by its key.
func (head AttributedHead) MergeTime() MergeTime {
	return MergeTime{Repo: head.Repo, Number: head.Number, MergedAt: head.MergedAt, AttributionRule: head.AttributionRule}
}

// Names reports whether repo is either of head's repositories (refs.NamesEither): the one test of
// "a repository names this head", for a result's commit_repo, a ci_repo and a scope.
func (head AttributedHead) Names(repo string) bool {
	return refs.NamesEither(head.Repo, head.HeadRepo, repo)
}

// Newest is head as a CI read takes it.
func (head AttributedHead) Newest() NewestHead {
	return NewestHead{Repo: head.Repo, HeadRepo: head.HeadRepo, Number: head.Number, HeadSHA: head.HeadSHA, Proven: head.Proven}
}

// Names reports whether repo is either of h's repositories (refs.NamesEither).
func (h NewestHead) Names(repo string) bool { return refs.NamesEither(h.Repo, h.HeadRepo, repo) }

// headRepository is h's head repository, Repo where none is named.
func (h NewestHead) headRepository() string { return cmp.Or(h.HeadRepo, h.Repo) }

// CIRecordRepo is the repository whose CI record a check with no ci_repo reads at h: Repo where the
// head is the pull request's own; else Repo where hasFact(Repo) answers true or an error (a failed
// read answers Repo, so the check reads unread rather than from the head's repository); else
// HeadRepo. The two records are never merged.
func (h NewestHead) CIRecordRepo(hasFact func(repo string) (bool, error)) string {
	if strings.EqualFold(h.headRepository(), h.Repo) {
		return h.Repo
	}
	if fact, err := hasFact(h.Repo); fact || err != nil {
		return h.Repo
	}
	return h.headRepository()
}

// ScopedRepo is h's own spelling of scope where h.Names(scope), and scope otherwise.
func (h NewestHead) ScopedRepo(scope string) string {
	switch {
	case strings.EqualFold(scope, h.Repo):
		return h.Repo
	case strings.EqualFold(scope, h.headRepository()):
		return h.headRepository()
	}
	return scope
}

// lowerHead orders two heads by the lowest number, ties by Repo in byte order.
func lowerHead(a, b NewestHead) bool {
	if a.Number != b.Number {
		return a.Number < b.Number
	}
	return a.Repo < b.Repo
}

// HeadAt is the head among heads whose HeadSHA is sha with the lowest Number, ties by Repo in byte
// order; false where none is at sha.
func HeadAt(heads []NewestHead, sha string) (NewestHead, bool) {
	var best NewestHead
	found := false
	for _, head := range heads {
		if head.HeadSHA == sha && (!found || lowerHead(head, best)) {
			best, found = head, true
		}
	}
	return best, found
}

// AttributedHeadAt is HeadAt over AttributedHead.
func AttributedHeadAt(heads []AttributedHead, sha string) (AttributedHead, bool) {
	var best AttributedHead
	found := false
	for _, head := range heads {
		if head.HeadSHA == sha && (!found || lowerHead(head.Newest(), best.Newest())) {
			best, found = head, true
		}
	}
	return best, found
}

// CIHeadFor is the head whose CI record answers a check at its commit: among heads (all at that
// commit), those the check applies to (applies) and whose repositories name its ci_repo scope where
// it has one (Names), current heads before former ones (current), then proven heads first
// (proven), then the lowest Number, ties by Repo in byte order. false where none is.
func CIHeadFor(heads []NewestHead, scope string, applies, current, proven func(NewestHead) bool) (NewestHead, bool) {
	var best NewestHead
	found := false
	rank := func(h NewestHead) (bool, bool) { return current(h), proven(h) }
	for _, head := range heads {
		if !applies(head) || (scope != "" && !head.Names(scope)) {
			continue
		}
		if !found {
			best, found = head, true
			continue
		}
		hc, hp := rank(head)
		bc, bp := rank(best)
		switch {
		case hc != bc:
			if hc {
				best = head
			}
		case hp != bp:
			if hp {
				best = head
			}
		case lowerHead(head, best):
			best = head
		}
	}
	return best, found
}

type headsStatement struct {
	writer, answered string
}

func newHeadsStatement(terms, statement string, args int, keeps string) headsStatement {
	with := "with recursive "
	if terms != "" {
		with += terms + ",\n\t"
	}
	return headsStatement{
		writer:   with + storedHeadsRelation + "\n" + statement,
		answered: with + answeredHeadsRelation(args+1, keeps) + "\n" + statement,
	}
}

func (s headsStatement) query(answers HeadAnswers, args ...any) (string, []any) {
	if answers.empty() {
		return s.writer, args
	}
	return s.answered, append(args, answers.args()...)
}

const storedHeadsRelation = `pull_request_heads (repo, number, ` + headLaidColumns + `, ` + headProofColumns + `) as not materialized (
		select repo, number, ` + headLaidColumns + `, ` + storedProof + ` from public.pull_request_heads)`

func answeredHeadsRelation(first int, keeps string) string {
	parameters := make([]string, len(answerArrays))
	arrayOf := make(map[string]answerArray, len(answerArrays))
	for index, array := range answerArrays {
		parameters[index] = fmt.Sprintf("$%d::%s[] as %s", first+index, array.kind, array.name)
		arrayOf[array.name] = array
	}
	columns := strings.Split(headLaidColumns, ", ")
	read := headLaidRules("excluded.attribution_complete", "excluded.has_merge_commit", "excluded.has_read_via", "excluded.has_head_repo", "", "", headComparisons{
		headColumn: "head_code", baseColumn: "base_code", stateColumn: "state_code", merged: strconv.Itoa(int(headStateCode("merged"))),
	})
	rules := read.rules
	applies := "(" + read.guard + ")"
	layAs := func(column, inserted, rule string) string {
		return fmt.Sprintf("case when not stored.found then %s when %s then %s else stored.%s end",
			inserted, applies, rule, column)
	}
	lay := func(column, rule string) string { return layAs(column, "excluded."+column, rule) }
	started := make([]string, len(columns))
	excluded := make([]string, len(columns), len(columns)+9)
	laying := make([]string, len(columns))
	laid := make([]string, len(columns))
	var storedNames, stored, carried []string
	for index, column := range columns {
		laying[index] = lay(column, rules[index])
		if arrayOf[column].kind == "text" {
			started[index] = "0::bigint"
			excluded[index] = "stored.next_place as " + column
			laid[index] = fmt.Sprintf("case laid.%s when 0 then laid.stored_%s else %s end",
				column, column, arrayOf[column].at("laid."+column))
			storedNames = append(storedNames, "stored_"+column)
			stored = append(stored, "stored."+column)
			carried = append(carried, "stored.stored_"+column)
			continue
		}
		started[index] = "stored." + column
		excluded[index] = arrayOf[column].at("stored.next_place") + " as " + column
		laid[index] = "laid." + column
	}
	for _, column := range []string{"has_merge_commit", "head_code", "base_code", "state_code", "whole_read", "history_read", "history_decided", "has_read_via", "has_head_repo"} {
		excluded = append(excluded, arrayOf[column].at("stored.next_place")+" as "+column)
	}
	codeOf := func(textColumn, codeColumn string) string {
		return "coalesce((select code." + codeColumn + " from unnest(" + arrayOf[textColumn].sql() + ", " +
			arrayOf[codeColumn].sql() + ") as code (" + textColumn + ", " + codeColumn + ") where code." + textColumn +
			" = stored." + textColumn + " limit 1), 0)"
	}
	startedCodes := codeOf("head_sha", "head_code") + ", " + codeOf("base_ref", "base_code") + ", " + storedStateCode("stored.state")
	// The stored row's proof as the writer's statement reads it (upsertHeadLaying's comparisons),
	// attribution_history_decided only beside the marker, as storedProof answers it.
	startedProof := "stored.attribution_complete and stored.attribution_whole_read_at is not null, " +
		"coalesce(stored.attribution_commit_keys_head = stored.head_sha, false), " +
		"coalesce(stored.attribution_history_decided, false) and stored.attribution_complete and stored.attribution_whole_read_at is not null"
	if rules[slices.Index(columns, "head_sha")] != "excluded.head_sha" || rules[slices.Index(columns, "base_ref")] != "excluded.base_ref" ||
		rules[slices.Index(columns, "state")] != "excluded.state" {
		panic("answeredHeadsRelation: a read's head, base or state rule is no longer the write's own value, so head_code, base_code and state_code no longer follow it")
	}
	layingCodes := lay("head_code", "excluded.head_code") + ", " + lay("base_code", "excluded.base_code") + ", " +
		lay("state_code", "excluded.state_code")
	// The proof is laid by the rules upsertHeadQuery writes it by: the marker is the write's, fresh
	// where it is complete; the keys are the answer's where it read the whole history, and the row's
	// where its head and base stay; and the history decided the credit only beside the marker and
	// keys at the row's head.
	historyRead := "(excluded.history_read or (" + read.unmoved + " and stored.history_read))"
	layingProof := lay("whole_read", "excluded.whole_read") + ", " +
		lay("history_read", historyRead) + ", " +
		layAs("history_decided", "(excluded.whole_read and excluded.history_read and excluded.history_decided)",
			"excluded.whole_read and excluded.history_decided and "+historyRead)
	// keys_kept is whether the laid row still holds the stored row's commit keys, as upsertHeadKeys
	// keeps them: from the stored row, while every answer laid on applies at its head and base and
	// read no history, since a laid answer lays no key lists (answeredHistoryKeysRelation).
	layingKeys := layAs("keys_kept", "false", "(stored.keys_kept and not excluded.history_read and "+read.unmoved+")")
	unnest := func(names ...string) string {
		arrays := make([]string, len(names))
		for index, column := range names {
			arrays[index] = arrayOf[column].sql()
		}
		return `unnest(` + strings.Join(arrays, ", ") + `) with ordinality as answer (` +
			strings.Join(names, ", ") + `, place)`
	}
	kept, keptPulls := "true", ""
	if keeps != "" {
		kept = "(lower(answer.repo), answer.number) in (select pull.repo, pull.number from kept_pulls pull)"
		keptPulls = `kept_pulls as materialized (
		select distinct lower(answer.repo) as repo, answer.number from ` + unnest("repo", "number", "head_sha", "head_repo") + `
		where ` + keeps + `
	),
	`
	}
	return `answers as materialized (
		select ` + strings.Join(parameters, ", ") + `
	),
	answered_heads as (
		select answer.*,
			row_number() over pull as step,
			lead(answer.place, 1, 0::bigint) over pull as next_place
		from ` + unnest("repo", "number") + `
		window pull as (partition by lower(answer.repo), answer.number order by answer.place)
	),
	` + keptPulls + `answer_places as materialized (
		select array_agg(answer.next_place order by answer.place) as next_places from answered_heads answer
	),
	laid_heads (repo, number, next_place, found, head_code, base_code, state_code, whole_read, history_read, history_decided, keys_kept, ` + headLaidColumns + `, ` + strings.Join(storedNames, ", ") + `) as (
		select coalesce(stored.repo, answer.repo),
			answer.number, answer.place, stored.repo is not null, ` + startedCodes + `, ` + startedProof + `, stored.repo is not null,
			` + strings.Join(started, ", ") + `,
			` + strings.Join(stored, ", ") + `
		from answered_heads answer
		left join lateral (
			select spelled.* from public.pull_request_heads spelled
			where lower(spelled.repo) = lower(answer.repo) and spelled.number = answer.number
			order by spelled.repo
			limit 1
		) stored on true
		where answer.step = 1 and ` + kept + `
		union all
		select stored.repo, stored.number, (select places.next_places from answer_places places)[stored.next_place],
			true, ` + layingCodes + `, ` + layingProof + `, ` + layingKeys + `,
			` + strings.Join(laying, ",\n\t\t\t") + `,
			` + strings.Join(carried, ", ") + `
		from laid_heads stored
		cross join lateral (select ` + strings.Join(excluded, ", ") + `) excluded
		where stored.next_place <> 0
	),
	pull_request_heads (repo, number, ` + headLaidColumns + `, ` + headProofColumns + `) as not materialized (
		select repo, number, ` + headLaidColumns + `, ` + headProofColumns + ` from (
			select repo, number, ` + headLaidColumns + `, ` + storedProof + `, false as laid from public.pull_request_heads
			union all
			select laid.repo, laid.number, ` + strings.Join(laid, ", ") + `, laid.whole_read, laid.history_decided, true from laid_heads laid
			where laid.next_place = 0
		) heads (repo, number, ` + headLaidColumns + `, ` + headProofColumns + `, laid)
		where heads.laid or (heads.repo, heads.number) not in (
			select laid.repo, laid.number from laid_heads laid where laid.next_place = 0
			union all
			select answer.repo, answer.number from answered_heads answer where ` + kept + `)
	)`
}

// HeadAnswers is the pull request heads GitHub answered one results read's read-throughs and
// refreshes that the request lays on the stored rows (ReadCommitPulls, ReadPullRequestHead, Add),
// as that request's reads of the results path take them: column by column, the parameters of
// answeredHeadsRelation, in the order the request read them, and the merges among them, each of
// whose merge commits is on its base branch by the yes a writer's store of it would have written
// (mergeLearnedOnBranch). The request's reader makes one and drops it with the request, so no
// answer reaches another request. Its zero value holds no answer, and every read over it answers
// as a read of the stored rows does.
type HeadAnswers struct {
	columns              answerColumns
	merges               []PullRequestHead
	runs                 map[pullRequestKey]heldRun
	headCodes, baseCodes map[string]int32
}

type pullRequestKey struct {
	repo   string
	number int
}

type heldRun struct {
	place, held int
	version     uint64
}

// answerColumns' wholeRead, historyRead and historyDecided are the answer's proof as booleans,
// which a per-answer time would make no two answers equal by: that it writes a complete
// attribution with a fresh marker, that it carries the keys of a whole history, and that the
// history decided its credit (upsertHeadQuery's $13, $21 and $22); a read-only caller's stamp
// carries the row's own marker and decision and no keys (laidProof).
type answerColumns struct {
	repo, headSHA, baseRef, state, headRef, mergeCommit, source, readVia, headRepo      []string
	number, attributionRule, headCode, baseCode, stateCode                              []int32
	headRepoID                                                                          []int64
	issueKey, incompleteBy, incompleteCause                                             []*string
	complete, hasMerge, wholeRead, historyRead, historyDecided, hasReadVia, hasHeadRepo []bool
	eventAt, checkedAt, mergedAt, incompleteAt                                          moments
}

type answerArray struct {
	name, kind, present string
}

var answerArrays = [...]answerArray{
	{"repo", "text", ""}, {"number", "integer", ""}, {"head_sha", "text", ""}, {"base_ref", "text", ""},
	{"state", "text", ""}, {"issue_key", "text", ""}, {"attribution_complete", "boolean", ""},
	{"event_at", "timestamptz", "has_event_at"}, {"checked_at", "timestamptz", "has_checked_at"},
	{"has_event_at", "boolean", ""}, {"has_checked_at", "boolean", ""},
	{"head_ref", "text", ""}, {"merge_commit_sha", "text", ""},
	{"merged_at", "timestamptz", "has_merged_at"}, {"has_merged_at", "boolean", ""},
	{"attribution_rule", "integer", ""}, {"has_merge_commit", "boolean", ""},
	{"head_code", "integer", ""}, {"state_code", "integer", ""},
	{"attribution_source", "text", ""}, {"base_code", "integer", ""},
	{"whole_read", "boolean", ""}, {"history_read", "boolean", ""}, {"history_decided", "boolean", ""},
	{"attribution_incomplete_by", "text", ""}, {"attribution_incomplete_cause", "text", ""},
	{"attribution_incomplete_at", "timestamptz", "has_incomplete_at"}, {"has_incomplete_at", "boolean", ""},
	{"read_via", "text", "has_read_via"}, {"has_read_via", "boolean", ""},
	{"head_repo", "text", "has_head_repo"}, {"head_repo_id", "bigint", "has_head_repo"}, {"has_head_repo", "boolean", ""},
}

var headStates = [...]string{"open", "closed", "merged"}

// PullRequestHeadStates returns the states a head row may store.
func PullRequestHeadStates() []string { return slices.Clone(headStates[:]) }

func headStateCode(state string) int32 {
	return int32(slices.Index(headStates[:], state) + 1)
}

func storedStateCode(column string) string {
	code := "case " + column
	for index, state := range headStates {
		code += fmt.Sprintf(" when '%s' then %d", state, index+1)
	}
	return code + " else 0 end"
}

func (a answerArray) sql() string {
	return "(select answers." + a.name + " from answers)"
}

func (a answerArray) at(place string) string {
	element := a.sql() + "[" + place + "]"
	if a.present == "" {
		return element
	}
	return "case when " + answerArray{name: a.present}.sql() + "[" + place + "] then " + element + " end"
}

// Add lays pulls, the answer of one read-through or refresh of the request, after the answers the
// request read before it: each head GitHub named, in the order it named them, as the row
// StoreCommitPulls would write, or the row a refresh GitHub refused stamps, as the writer's stamp
// leaves it (ReadPullRequestHead). A read that failed part-way is passed the part it attributed,
// which a writer's read stores all the same (ReadThroughCommitPulls).
//
// A head equal in every column but checked_at and its stamp's moment to the last answer held for
// its pull request (answerColumns.equalsButCheckedAt) repeats it. A writer that upserted each
// answer of such a run would leave the row's read time and its stamp's moment as the run's last
// answer leaves them, and its rule as the run's answers lay it (laidRule) where any answer of the
// run carried a read time (headLaidRules).
// The event-time guard and the refusal of an un-merge let each answer through, or refuse each, as
// they let the first; the first may meet a row of its own second that it disagrees with, which
// leaves the row unread (headReadConflict); every answer after it meets the first's own facts, so
// it disagrees with nothing, and its read time is its own. So the run is held as at most three
// answers: the first; then one answer whose read time and stamp's moment each later repeat
// replaces, so it carries the last repeat's; and a third only where that second answer carries a
// read time and a repeat carries none, so the read time that raised the rule is not lost, after
// which each repeat replaces the third's. A run of equal answers, which every result commit behind
// one pull request's head makes, is so laid on as at most three, and the cost of laying a
// request's answers grows with its distinct answers alone. The merge of each head is
// kept all the same, as a writer's store of it writes its branch answer. Each answer carries the
// code of its head, one code for each head the request's answers name, of its base branch alike,
// and of its state (headStateCode), which answeredHeadsRelation compares where a step carries the
// head, the base and the state by place, its proof (laidProof) and its stamp (laidStamp). Each
// head it takes, a repeat it lays over a held answer included, gives its pull request's answers a
// new version (version).
func (a *HeadAnswers) Add(pulls CommitPulls) {
	c := &a.columns
	for _, head := range pulls.Heads {
		if head.State != "merged" {
			head.MergeCommitSHA, head.MergedAt = "", nil
		}
		if head.seedsBranch() && !pulls.stamped {
			a.merges = append(a.merges, head)
		}
		pull := pullRequestKey{repo: strings.ToLower(head.Repo), number: head.Number}
		run, known := a.runs[pull]
		version := answerVersions.Add(1)
		held := 1
		if known && c.equalsButCheckedAt(run.place, head) {
			appends := run.held == 1 || (run.held == 2 && c.checkedAt.present[run.place] && head.CheckedAt == nil)
			if !appends {
				_, _, stampedAt := head.laidStamp()
				c.checkedAt.set(run.place, head.CheckedAt)
				c.incompleteAt.set(run.place, stampedAt)
				run.version = version
				a.runs[pull] = run
				continue
			}
			held = run.held + 1
		}
		if a.runs == nil {
			a.runs, a.headCodes, a.baseCodes = map[pullRequestKey]heldRun{}, map[string]int32{}, map[string]int32{}
		}
		a.runs[pull] = heldRun{place: len(c.repo), held: held, version: version}
		headCode, coded := a.headCodes[head.HeadSHA]
		if !coded {
			headCode = int32(len(a.headCodes) + 1)
			a.headCodes[head.HeadSHA] = headCode
		}
		baseCode, coded := a.baseCodes[head.BaseRef]
		if !coded {
			baseCode = int32(len(a.baseCodes) + 1)
			a.baseCodes[head.BaseRef] = baseCode
		}
		wholeRead, historyRead, historyDecided := head.laidProof()
		c.repo = append(c.repo, head.Repo)
		c.number = append(c.number, int32(head.Number))
		c.headSHA = append(c.headSHA, head.HeadSHA)
		c.baseRef = append(c.baseRef, head.BaseRef)
		c.state = append(c.state, head.State)
		c.issueKey = append(c.issueKey, head.IssueKey)
		c.complete = append(c.complete, head.AttributionComplete)
		c.eventAt.add(head.EventAt)
		c.checkedAt.add(head.CheckedAt)
		c.headRef = append(c.headRef, head.HeadRef)
		c.mergeCommit = append(c.mergeCommit, head.MergeCommitSHA)
		c.mergedAt.add(head.MergedAt)
		c.attributionRule = append(c.attributionRule, head.laidRule())
		c.hasMerge = append(c.hasMerge, head.MergeCommitSHA != "")
		c.headCode = append(c.headCode, headCode)
		c.stateCode = append(c.stateCode, headStateCode(head.State))
		c.source = append(c.source, head.AttributionSource)
		c.baseCode = append(c.baseCode, baseCode)
		c.wholeRead = append(c.wholeRead, wholeRead)
		c.historyRead = append(c.historyRead, historyRead)
		c.historyDecided = append(c.historyDecided, historyDecided)
		stampedBy, stampedCause, stampedAt := head.laidStamp()
		c.incompleteBy = append(c.incompleteBy, stampedBy)
		c.incompleteCause = append(c.incompleteCause, stampedCause)
		c.incompleteAt.add(stampedAt)
		c.readVia = append(c.readVia, head.ReadVia)
		c.hasReadVia = append(c.hasReadVia, head.ReadVia != "")
		c.headRepo = append(c.headRepo, head.HeadRepo)
		c.headRepoID = append(c.headRepoID, head.HeadRepoID)
		c.hasHeadRepo = append(c.hasHeadRepo, head.HeadRepo != "")
	}
}

func (c *answerColumns) equalsButCheckedAt(place int, head PullRequestHead) bool {
	wholeRead, historyRead, historyDecided := head.laidProof()
	stampedBy, stampedCause, _ := head.laidStamp()
	return c.repo[place] == head.Repo && c.headSHA[place] == head.HeadSHA && c.baseRef[place] == head.BaseRef &&
		c.state[place] == head.State && c.headRef[place] == head.HeadRef && c.mergeCommit[place] == head.MergeCommitSHA &&
		sameText(c.issueKey[place], head.IssueKey) && c.source[place] == head.AttributionSource &&
		c.complete[place] == head.AttributionComplete &&
		sameMoment(c.mergedAt.at(place), head.MergedAt) &&
		sameMoment(c.eventAt.at(place), head.EventAt) && c.attributionRule[place] == head.laidRule() &&
		c.wholeRead[place] == wholeRead && c.historyRead[place] == historyRead && c.historyDecided[place] == historyDecided &&
		sameText(c.incompleteBy[place], stampedBy) && sameText(c.incompleteCause[place], stampedCause) &&
		c.readVia[place] == head.ReadVia && c.headRepo[place] == head.HeadRepo && c.headRepoID[place] == head.HeadRepoID
}

// laidRule is the rule head's answer lays (answerColumns): AttributionRuleVersion, which every
// write stamps, but for a read-only caller's stamp of a row the whole-read trigger judges
// (stampedProof.judged), which lays the rule that trigger caps the writer's stamp at.
func (head PullRequestHead) laidRule() int32 {
	if head.stamp != nil && head.stamp.judged {
		return min(AttributionRuleVersion, wholeReadJudgedRule)
	}
	return AttributionRuleVersion
}

// laidProof is the proof head's answer lays (answerColumns): a write's own, as upsertHeadQuery
// writes it from AttributionComplete, historyKeys and historyDecided, and a read-only caller's
// stamp's the row's, which the writer's stamp leaves as it stands (headForRefresh).
func (head PullRequestHead) laidProof() (wholeRead, historyRead, historyDecided bool) {
	if head.stamp != nil {
		return head.stamp.wholeRead, false, head.stamp.historyDecided
	}
	return head.AttributionComplete, head.historyKeys != nil, head.historyDecided
}

// laidStamp is the stamp head's answer lays (answerColumns), as upsertHeadQuery writes it: the read
// that left its attribution incomplete, its id and cause null where empty, and none at all beside a
// complete attribution.
func (head PullRequestHead) laidStamp() (by, cause *string, at *time.Time) {
	if head.AttributionComplete {
		return nil, nil, nil
	}
	return textOrNull(head.incomplete.By), textOrNull(head.incomplete.Cause), head.incomplete.moment()
}

func textOrNull(text string) *string {
	if text == "" {
		return nil
	}
	return &text
}

func sameText(left, right *string) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func sameMoment(left, right *time.Time) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return left.Equal(*right)
}

type moments struct {
	times   []time.Time
	present []bool
}

func (m *moments) add(moment *time.Time) {
	var held time.Time
	if moment != nil {
		held = *moment
	}
	m.times, m.present = append(m.times, held), append(m.present, moment != nil)
}

func (m *moments) set(place int, moment *time.Time) {
	m.times[place], m.present[place] = time.Time{}, moment != nil
	if moment != nil {
		m.times[place] = *moment
	}
}

func (m *moments) at(place int) *time.Time {
	if !m.present[place] {
		return nil
	}
	return &m.times[place]
}

func (a HeadAnswers) empty() bool {
	return len(a.columns.repo) == 0
}

// version is the version of the answers a holds for pull, 0 where it holds none: each Add of an
// answer of pull draws a new one (answerVersions), so two reads under one version lay the same
// answers on pull's row (ReadScope.storedHistories). It reads a's map, which Add writes, so no Add
// may run on a beside it: a read side by side with the walk takes a Clone.
func (a HeadAnswers) version(pull pullRequestKey) uint64 {
	return a.runs[pull].version
}

// answerVersions draws the versions of every HeadAnswers of the process (HeadAnswers.version): a
// copy (Clone) and the answers it was made from may each take answers after the copy, and a count
// of either's own would then give one version to two different answers of one pull request.
var answerVersions atomic.Uint64

func (a HeadAnswers) args() []any {
	c := a.columns
	return []any{
		c.repo, c.number, c.headSHA, c.baseRef, c.state, c.issueKey, c.complete, c.eventAt.times, c.checkedAt.times,
		c.eventAt.present, c.checkedAt.present,
		c.headRef, c.mergeCommit, c.mergedAt.times, c.mergedAt.present, c.attributionRule, c.hasMerge,
		c.headCode, c.stateCode,
		c.source, c.baseCode, c.wholeRead, c.historyRead, c.historyDecided,
		c.incompleteBy, c.incompleteCause, c.incompleteAt.times, c.incompleteAt.present,
		c.readVia, c.hasReadVia,
		c.headRepo, c.headRepoID, c.hasHeadRepo,
	}
}

// Clone is a copy of a that no later Add to either changes, for a reader that reads the answers as
// they stand while a takes more (the results read's fetches, which run beside its walk). Add writes
// in place only the read time and the stamp's moment of an answer it holds, and its maps, so those
// are copied; it only appends past every other column's length, so the copy shares those, clipped
// to their length so that an Add to the copy appends to arrays of its own.
func (a HeadAnswers) Clone() HeadAnswers {
	columns := a.columns.clipped()
	columns.checkedAt, columns.incompleteAt = a.columns.checkedAt.clone(), a.columns.incompleteAt.clone()
	return HeadAnswers{
		columns:   columns,
		merges:    slices.Clip(a.merges),
		runs:      maps.Clone(a.runs),
		headCodes: maps.Clone(a.headCodes),
		baseCodes: maps.Clone(a.baseCodes),
	}
}

func (c answerColumns) clipped() answerColumns {
	c.repo, c.headSHA, c.baseRef, c.state = slices.Clip(c.repo), slices.Clip(c.headSHA), slices.Clip(c.baseRef), slices.Clip(c.state)
	c.headRef, c.mergeCommit, c.source, c.readVia = slices.Clip(c.headRef), slices.Clip(c.mergeCommit), slices.Clip(c.source), slices.Clip(c.readVia)
	c.number, c.attributionRule, c.headCode = slices.Clip(c.number), slices.Clip(c.attributionRule), slices.Clip(c.headCode)
	c.baseCode, c.stateCode = slices.Clip(c.baseCode), slices.Clip(c.stateCode)
	c.issueKey, c.incompleteBy, c.incompleteCause = slices.Clip(c.issueKey), slices.Clip(c.incompleteBy), slices.Clip(c.incompleteCause)
	c.complete, c.hasMerge, c.wholeRead = slices.Clip(c.complete), slices.Clip(c.hasMerge), slices.Clip(c.wholeRead)
	c.historyRead, c.historyDecided, c.hasReadVia = slices.Clip(c.historyRead), slices.Clip(c.historyDecided), slices.Clip(c.hasReadVia)
	c.headRepo, c.headRepoID, c.hasHeadRepo = slices.Clip(c.headRepo), slices.Clip(c.headRepoID), slices.Clip(c.hasHeadRepo)
	c.eventAt = moments{times: slices.Clip(c.eventAt.times), present: slices.Clip(c.eventAt.present)}
	c.mergedAt = moments{times: slices.Clip(c.mergedAt.times), present: slices.Clip(c.mergedAt.present)}
	return c
}

func (m moments) clone() moments {
	return moments{times: slices.Clone(m.times), present: slices.Clone(m.present)}
}

// headsAttributedQuery's linked arm reads a pull request the issue links in a repository it does
// not resolve to, which is the issue's by the link, whatever wrote its attribution, so that arm
// answers it proven.
//
// Both arms answer the row's key as repo, the pull request's repository, and its head repository
// (pull_request_head_repository: head_repo, else read_via, else the key). in_repo tests the row as
// this read sees it, whose head repository must be its key, and pull_request_head_in_repo, which
// covers the merge-bot claim and the window's fact: a read-only caller's laid answer lives in this
// statement's relation alone, which that function's body cannot see (Table B's head note).
var headsAttributedQuery = `
	select repo, number, head_sha, head_ref, is_open, checked_at, event_at, linked_repo, head_repo, merged_at, attribution_rule, proven,
		refused, attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at,
		row_number() over (partition by is_open order by ` + NewestMergeFirst + `, repo) as merge_rank,
		lower(head_repo) = lower(repo) and pull_request_head_in_repo(repo, number) as in_repo from (
		select distinct on (lower(repo), number, head_sha, checked_at, event_at)
			repo, number, head_sha, head_ref, is_open, checked_at, event_at, linked_repo, head_repo, merged_at, attribution_rule, proven,
			refused, attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at
		from (
			select h.repo, h.number, h.head_sha, h.head_ref, h.state = 'open' as is_open,
				h.checked_at, h.event_at, '' as linked_repo,
				pull_request_head_repository(h.repo, h.head_repo, h.read_via) as head_repo, h.merged_at, h.attribution_rule,
				` + headProven("h") + ` as proven, ` + headRefused("h") + ` as refused,
				h.attribution_incomplete_by, h.attribution_incomplete_cause, h.attribution_incomplete_at
			from pull_request_heads h
			where h.issue_key = $1 and h.state in ('open', 'merged') and ` + HeadWinsItsSpellings + `
			union all
			select h.repo, h.number, h.head_sha, h.head_ref, h.state = 'open', h.checked_at, h.event_at, l.repo,
				pull_request_head_repository(h.repo, h.head_repo, h.read_via),
				h.merged_at, h.attribution_rule, true, ` + headRefused("h") + `,
				h.attribution_incomplete_by, h.attribution_incomplete_cause, h.attribution_incomplete_at
			from linked_pulls l
			` + linkedHeadJoin + `
			where h.state in ('open', 'merged') and ` + HeadWinsItsSpellings + `
		) arms
		order by lower(repo), number, head_sha, checked_at, event_at, linked_repo desc
	) heads
	order by greatest(checked_at, event_at) desc nulls last, number desc, repo`

// HeadWinsItsSpellings is true of the row h that wins among the rows of its pull request under
// every case spelling of its repository: the one whose repository sorts first, the order the CI
// reconcile and check_states_owe_pull_request read one pull request's rows in, so every reader of
// a pull request stored under two spellings reads the same row. It reads pull_request_heads as h
// and its other rows as other.
const HeadWinsItsSpellings = `not exists (
				select 1 from pull_request_heads other
				where lower(other.repo) = lower(h.repo) and other.number = h.number and other.repo < h.repo)`

var (
	headsAttributedWriterRead   = "with recursive " + linkedPullRequestTerms() + ",\n\t" + storedHeadsRelation + "\n" + headsAttributedQuery
	headsAttributedAnsweredRead = "with recursive " + linkedPullRequestTerms() + ",\n\t" + answeredHeadsRelation(2, "") + "\n" + headsAttributedQuery
)

// HeadsAttributedTo is every open or merged pull request that is issueKey's — attributed to it,
// or linked from it in a repository it does not resolve to (linkedPullRequestTerms) — newest
// learned first: the whole list HeadAttributedTo answers one commit of, which the results read
// names as what a `before_merge` check's results are compared with (R3). The two reads keep one
// rule, so a commit HeadAttributedTo answers yes for is a commit this list holds.
//
// The order is by the later of the two times either way, with a row carrying neither last; ties
// use the pull request's number, then its repository. A reader taking the first head takes the
// one Dispatch learned last.
//
// The attributed rows are read through pull_request_heads_issue_head's leading column, as
// MergeOfIssue's are: the rows one issue's key holds are the handful of pull requests
// attributed to that issue. The linked rows are read through pull_request_heads_repo_head's
// leading column, one repository's rows for each linked pull request.
//
// answers is the caller's request's answers (HeadAnswers), which the read lays on the stored rows.
func (a *Attributor) HeadsAttributedTo(ctx context.Context, q store.Queryer, issueKey string, answers HeadAnswers) ([]AttributedHead, error) {
	var rows pgx.Rows
	var err error
	if answers.empty() {
		rows, err = q.Query(ctx, headsAttributedWriterRead, issueKey)
	} else {
		rows, err = q.Query(ctx, headsAttributedAnsweredRead, append([]any{issueKey}, answers.args()...)...)
	}
	if err != nil {
		return nil, fmt.Errorf("read the pull request heads of %s: %w", issueKey, err)
	}
	defer rows.Close()
	var heads []AttributedHead
	for rows.Next() {
		var head AttributedHead
		var by, cause *string
		var at *time.Time
		if err := rows.Scan(&head.Repo, &head.Number, &head.HeadSHA, &head.HeadRef, &head.Open, &head.CheckedAt, &head.EventAt,
			&head.LinkedRepo, &head.HeadRepo, &head.MergedAt, &head.AttributionRule, &head.Proven, &head.Refused, &by, &cause, &at,
			&head.MergeRank, &head.InRepo); err != nil {
			return nil, fmt.Errorf("read the pull request heads of %s: %w", issueKey, err)
		}
		head.Incomplete = earlierReadOf(by, cause, at)
		heads = append(heads, head)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the pull request heads of %s: %w", issueKey, err)
	}
	return heads, nil
}

// NewestHead is the one pull request head the results read derives a check CI proves at: the pull
// request's repository (the row's key), the repository of its head commit, the pull request's
// number, its head commit, and whether its credit is proven (#11645).
type NewestHead struct {
	Repo     string
	HeadRepo string
	Number   int
	HeadSHA  string
	Proven   bool
}

// NewestPullRequestHead is the head of the open pull request of the highest number attributed
// to issueKey, or, where none is open, the final head of its merged pull request that merged
// last, and false where Dispatch holds neither. GitHub's numbers rise, so the highest is the
// newest open one; merged pull requests are ordered by NewestMergeFirst. A read that must not
// take the newest of rows it cannot order asks first whether each holds a time (api's
// fillMergeTimes). Both are heads
// HeadsAttributedTo lists, so a result at the commit answered here stands at one of the heads a
// `before_merge` check compares its results with. A closed-unmerged pull request is no head. The
// repository is the one to read the head's check runs from (api/results_ci.go): the row's own, or
// a parent's pull request's read_via, as HeadsAttributedTo's Repo is.
//
// The read uses pull_request_heads_issue_head's leading column, as HeadsAttributedTo's does, and
// takes the caller's request's answers as HeadsAttributedTo takes them.
func NewestPullRequestHead(ctx context.Context, q store.Queryer, issueKey string, answers HeadAnswers) (NewestHead, bool, error) {
	query, args := newestPullRequestHeadRead.query(answers, issueKey)
	var head NewestHead
	err := q.QueryRow(ctx, query, args...).Scan(&head.Repo, &head.HeadRepo, &head.Number, &head.HeadSHA)
	if errors.Is(err, pgx.ErrNoRows) {
		return NewestHead{}, false, nil
	}
	if err != nil {
		return NewestHead{}, false, fmt.Errorf("read the newest pull request head of %s: %w", issueKey, err)
	}
	return head, true, nil
}

var newestPullRequestHeadQuery = `
	select repo, pull_request_head_repository(repo, head_repo, read_via), number, head_sha from pull_request_heads
	where issue_key = $1 and state in ('open', 'merged')
	order by state = 'open' desc, ` + NewestMergeFirst + `
	limit 1`

var newestPullRequestHeadRead = newHeadsStatement("", newestPullRequestHeadQuery, 1, "")

// StoredHead is one open or merged pull request row stored at a commit (HeadStoredAt): its number,
// whether it is unattributed for the asking issue (Unattributed), and the stamp of the read that
// left its attribution incomplete (Incomplete, attribution_incomplete_by, _cause and _at), zero
// where the row names none.
type StoredHead struct {
	// Repo is the row's key, the pull request's repository: a parent's row found at the fork's
	// commit names the parent.
	Repo         string
	Number       int
	Unattributed bool
	Incomplete   EarlierRead
}

// HeadStoredAt is each open or merged pull request row stored for repoFull whose head is sha,
// whatever issue it is attributed to, by its number: none where Dispatch holds no pull request at
// that commit.
//
// Of each row it answers whether the row is unattributed for issueKey (Unattributed): a row
// whose attribution is incomplete (attribution_complete false, UpsertPullRequestHead), crediting
// another issue or none, with the stamp of the read that left it so where the row holds one
// (Incomplete). A row attributed to issueKey is none, whatever its completeness.
//
// The rows are one statement over the stored rows with the request's answers laid on, so the
// completeness and the stamp of a row an answer lays are that answer's, as those of a stored row
// are its write's.
//
// A closed-unmerged row is counted for nothing: it is no basis a result stands at, and a pull
// request closed at a commit does not stop another being opened from the same head.
//
// repoFull is compared without case, as every other comparison of a repository here is, since a
// row an envelope wrote carries GitHub's own spelling of the repository (`Acme/Widgets`). The read
// is one index lookup on pull_request_heads_repo_head (migration 20261105112616), which is built on
// `(lower(repo), head_sha)` for that reason.
//
// answers is the caller's request's (HeadAnswers). Of them it lays only the answers of the pull
// requests that can change its answer (storedAtAnswers), so a caller that reads many commits lays
// each commit's few pull requests and not every head learned before it. Each call still unnests,
// sorts and aggregates every answer of the request to pick those (answered_heads and answer_places
// in answeredHeadsRelation), so N calls cost N times the request's answers.
func HeadStoredAt(ctx context.Context, q store.Queryer, repoFull, sha, issueKey string, answers HeadAnswers) ([]StoredHead, error) {
	query, args := headStoredAtRead.query(answers, repoFull, sha, issueKey)
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read the stored pull request heads of %s at %s: %w", repoFull, sha, err)
	}
	defer rows.Close()
	var heads []StoredHead
	for rows.Next() {
		head, err := scanStoredHead(rows)
		if err != nil {
			return nil, fmt.Errorf("read the stored pull request heads of %s at %s: %w", repoFull, sha, err)
		}
		heads = append(heads, head)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the stored pull request heads of %s at %s: %w", repoFull, sha, err)
	}
	return heads, nil
}

// HeadsStoredAt is HeadStoredAt of each of shas in one statement, by commit: each commit's rows
// are the ones HeadStoredAt answers for it, by the same rule (storedHeadColumns), over the rows the
// read sees with the request's answers laid on, and a commit no row heads is absent.
// Its predicate is HeadStoredAt's, over the columns pull_request_heads_repo_head is built on,
// (lower(repo), head_sha), with one head_sha for each commit.
//
// answers is laid as HeadStoredAt lays it for each commit: the answers of the pull requests that
// can change any commit's answer (storedAtAnswers). Laying one commit's pull request changes no
// other commit's answer, since a pull request none of whose rows or answers heads a commit lays no
// row that heads it.
func HeadsStoredAt(ctx context.Context, q store.Queryer, repoFull string, shas []string, issueKey string, answers HeadAnswers) (map[string][]StoredHead, error) {
	query, args := headsStoredAtRead.query(answers, repoFull, shas, issueKey)
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read the stored pull request heads of %s at %d commits: %w", repoFull, len(shas), err)
	}
	defer rows.Close()
	heads := map[string][]StoredHead{}
	for rows.Next() {
		var sha string
		head, err := scanStoredHead(rows, &sha)
		if err != nil {
			return nil, fmt.Errorf("read the stored pull request heads of %s at %d commits: %w", repoFull, len(shas), err)
		}
		heads[sha] = append(heads[sha], head)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the stored pull request heads of %s at %d commits: %w", repoFull, len(shas), err)
	}
	return heads, nil
}

func scanStoredHead(rows pgx.Rows, leading ...any) (StoredHead, error) {
	var head StoredHead
	var by, cause *string
	var at *time.Time
	if err := rows.Scan(append(leading, &head.Repo, &head.Number, &head.Unattributed, &by, &cause, &at)...); err != nil {
		return StoredHead{}, err
	}
	head.Incomplete = earlierReadOf(by, cause, at)
	return head, nil
}

const storedHeadColumns = `repo, number, not attribution_complete and issue_key is distinct from $3::text,
		attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at`

// namesStoredAt is the test that a row's key or its head repository names $1: a parent's pull
// request whose head is the fork's commit is stored at that commit of the fork too (red-team
// finding 3), by head_repo (this build) or read_via (a row the release before wrote).
const namesStoredAt = `(lower(repo) = lower($1)
		or (head_repo is not null and lower(head_repo) <> lower(repo) and lower(head_repo) = lower($1))
		or (read_via is not null and lower(read_via) = lower($1)))`

var headStoredAtQuery = `
	select ` + storedHeadColumns + `
	from pull_request_heads
	where ` + namesStoredAt + ` and head_sha = $2 and state in ('open', 'merged')
	order by number, repo`

var headStoredAtRead = newHeadsStatement("", headStoredAtQuery, 3, storedAtAnswers("= $2"))

var headsStoredAtQuery = `
	select head_sha, ` + storedHeadColumns + `
	from pull_request_heads
	where ` + namesStoredAt + ` and head_sha = any($2::text[]) and state in ('open', 'merged')
	order by head_sha, number, repo`

var headsStoredAtRead = newHeadsStatement("", headsStoredAtQuery, 3, storedAtAnswers("= any($2::text[])"))

func storedAtAnswers(commits string) string {
	return `lower(answer.repo) = lower($1) and answer.head_sha ` + commits + `
	or lower(answer.head_repo) = lower($1) and answer.head_sha ` + commits + `
	or (lower(answer.repo), answer.number) in (select lower(repo), number from public.pull_request_heads where ` + namesStoredAt + ` and head_sha ` + commits + `)`
}

// storedHistory is what one pull request's stored row, with the answers storedHistoryKeys takes
// laid on, says of its whole history: its base branch, the rule that judged it, whether its credit
// is proven (complete, with the marker), and the commit keys it holds, with the head they were
// read at, nil where it holds none; and head, what a writer reads of the row before it attributes
// (storedHead, as storedHeadOf reads it), so a commit's read takes both in one statement.
type storedHistory struct {
	baseRef  string
	rule     int
	proven   bool
	keys     *commitKeys
	keysHead string
	head     storedHead
}

// keysFor is the keys that stand in for the history of payload, GitHub's answer for the pull request
// the row is of, and nil where none does: the row's keys stand in only where it is proven
// (complete, with the marker) at payload's base branch and under AttributionRuleVersion, and its
// keys were read at payload's head. It matches the base branch by name, not the base commit, so a
// base branch that moved under one name since the keys were read (it took in some of the head's
// commits, or it was reset or rebased) keeps them.
func (r storedHistory) keysFor(payload pullRequestPayload) *commitKeys {
	if !r.proven || r.keys == nil || r.baseRef != payload.Base.Ref || r.rule != AttributionRuleVersion || r.keysHead != payload.Head.SHA {
		return nil
	}
	return r.keys
}

// storedHistoryKeysRelation and answeredHistoryKeysRelation are history_keys, the commit keys of
// each stored row as a read of the results path sees them, beside pull_request_heads in the two
// forms of storedHistoryKeysRead: the one with no answers, every stored row's keys; and the one
// with answers, the stored row's keys where the answers laid on it kept them (laid_heads'
// keys_kept, as upsertHeadKeys keeps them), and none where an answer moved its head or base or read
// the history, since a laid answer lays no key lists.
const (
	storedHistoryKeysRelation = `history_keys (repo, number, trailer_keys, mention_keys, keys_head) as not materialized (
		select repo, number, attribution_commit_trailer_keys, attribution_commit_keys, attribution_commit_keys_head
		from public.pull_request_heads)`
	answeredHistoryKeysRelation = `history_keys (repo, number, trailer_keys, mention_keys, keys_head) as not materialized (
		select stored.repo, stored.number, stored.attribution_commit_trailer_keys, stored.attribution_commit_keys,
			stored.attribution_commit_keys_head
		from public.pull_request_heads stored
		where not exists (
			select from laid_heads laid
			where laid.repo = stored.repo and laid.number = stored.number and laid.next_place = 0 and not laid.keys_kept))`
)

// storedHistoryKeysQuery is storedHistoryKeys' statement after its WITH list, $1 the repository and
// $2 the numbers of its pull requests: the row of each that wins among the spellings of its
// repository (HeadWinsItsSpellings), with its base branch, its rule, whether it is complete with
// the marker (attribution_whole_read; not headProven, which also trusts the safe sources) and the
// commit keys it holds (history_keys).
var storedHistoryKeysQuery = `
	select h.number, h.base_ref, h.attribution_rule, h.attribution_whole_read, k.trailer_keys, k.mention_keys, k.keys_head,
		coalesce(nullif(h.head_repo, ''), nullif(h.read_via, ''), ''), coalesce(h.read_via, ''), coalesce(h.head_repo_id, 0),
		coalesce(h.issue_key, ''),
		coalesce((select pull_request_heads_moves_to(p.repo, p.number, p.url, h.read_via) from public.pull_request_heads p
			where p.repo = h.repo and p.number = h.number), '')
	from pull_request_heads h
	left join history_keys k on k.repo = h.repo and k.number = h.number
	where lower(h.repo) = lower($1) and h.number = any($2::integer[]) and ` + HeadWinsItsSpellings

var storedHistoryKeysRead = headsStatement{
	writer: "with recursive " + storedHeadsRelation + ",\n\t" + storedHistoryKeysRelation + "\n" + storedHistoryKeysQuery,
	answered: "with recursive " + answeredHeadsRelation(3, `lower(answer.repo) = lower($1) and answer.number = any($2::integer[])`) +
		",\n\t" + answeredHistoryKeysRelation + "\n" + storedHistoryKeysQuery,
}

// storedHistoryKeys is what the stored row of each of repoFull's pull requests numbers says of its
// whole history (storedHistory), by number, over the stored rows with answers laid on
// (HeadAnswers). A pull request that no row is stored for and no answer lays a row for is not in
// the answer; a laid row with no stored keys answers no keys. The read ctx carries (ReadScope)
// answers each pull request it holds read under the same version of its answers
// (HeadAnswers.version), and the rest are read in one statement and kept there, but for one whose
// row a write dropped meanwhile (ReadScope.storedHistories); where ctx carries none, every pull
// request is read in one statement. It answers its failure as a StoreReadError.
func storedHistoryKeys(ctx context.Context, q store.Queryer, repoFull string, numbers []int32, answers HeadAnswers) (map[int]storedHistory, error) {
	failed := func(err error) error {
		return &StoreReadError{Err: fmt.Errorf("read the stored histories of the pull requests of %s: %w", repoFull, err)}
	}
	return readScopeOf(ctx).storedHistories(repoFull, numbers, answers.version, func(unread []int32) (map[int]storedHistory, error) {
		query, args := storedHistoryKeysRead.query(answers, repoFull, unread)
		rows, err := q.Query(ctx, query, args...)
		if err != nil {
			return nil, failed(err)
		}
		defer rows.Close()
		stored := map[int]storedHistory{}
		for rows.Next() {
			var number int
			var row storedHistory
			var trailers, mentions []string
			var keysHead *string
			if err := rows.Scan(&number, &row.baseRef, &row.rule, &row.proven, &trailers, &mentions, &keysHead,
				&row.head.name, &row.head.readVia, &row.head.id, &row.head.issueKey, &row.head.own); err != nil {
				return nil, failed(err)
			}
			if keysHead != nil {
				row.keys, row.keysHead = &commitKeys{trailers: nonNil(trailers), mentions: nonNil(mentions)}, *keysHead
			}
			stored[number] = row
		}
		if err := rows.Err(); err != nil {
			return nil, failed(err)
		}
		return stored, nil
	})
}

// StoreReadError is a read of Dispatch's own database that failed inside an attribution: of the
// stored rows of the pull requests it judges (storedHistoryKeys), or of the issues their candidates
// name (headAttribution).
type StoreReadError struct {
	Err error
}

func (e *StoreReadError) Error() string { return e.Err.Error() }

func (e *StoreReadError) Unwrap() error { return e.Err }

// PullRequestHeadBatch is how many rows the reconcile reads in one pass.
const PullRequestHeadBatch = 200

// ListStalePullRequestHeads is at most limit rows for the reconcile to read: every open or merged
// row no read has reached since its last write, whatever its issue, and every open or merged row
// a rule older than this build's judged (AttributionRuleVersion).
//
// A row a read has stamped is read again only when a write leaves it unread (UpsertPullRequestHead
// lists them) or a raised rule offers it, never on a timer but a parent's pull request, which the
// reconcile reads each ParentPullRequestReadEvery (parent_pull_requests.go), since no event of it
// reaches Dispatch. GitHub's `pull_request` events carry
// each change GitHub makes to an open pull request — a push is `synchronize`, a close or a merge
// `closed`, a reopen `reopened`, a new base branch `edited`, and a rename of its head branch
// closes it — and the intake writes the row from each (recordPullRequestHead). A delivery the
// listener failed is sent again by the redelivery sweep (redeliver) for as long as GitHub keeps
// it, 72 hours, and the intake's durable keeps what reached the stream while no process consumed
// it.
//
// This list is the one statement of the pass's limits; every other passage cites it. Each of these
// reaches an open pull request's row only at the pull request's next event or its merge:
//
//   - a close or a merge whose delivery was lost and that no branch push carries
//     (LeaveClosedHeadsUnread): a close that keeps its head branch, a merge whose base-branch
//     push names no number in its head commit's subject (a rebase merge, or every pull request
//     but the last of a batch one push lands), and one whose push was lost too. Each leaves the
//     row open and its issue's checks held back;
//   - a delivery GitHub stopped keeping (72 hours), an envelope that aged out of the stream (72
//     hours) before Dispatch consumed it, and a head write Postgres refused on every one of its
//     headWriteMaxDeliveries deliveries (an outage of Postgres longer than about five minutes);
//   - an issue's move to another repository, a link to a GitHub issue the pull request's body
//     cites, and an issue created after the pull request named its key;
//   - a refresh whose history read GitHub refused for good (commitReadRefusedForGood): it stamps
//     the row, so the history waits for the next event;
//   - a process that stops between an issue write's commit and its link mark, and a read whose
//     attribution was made before a link committed and whose write lands after the mark;
//   - GitHub's own retarget of a pull request whose base branch was deleted after its merge or
//     renamed, which GitHub's documentation does not say sends `edited`;
//   - a read in the row's own second that says closed over an open row, as a refresh answered
//     between a close and a reopen of one second does: it stores the row closed, and no pass reads
//     a closed row, so the row stays out of its issue's checks (headReadConflict).
//
// A lost `synchronize` heals in part: a result recorded at the new head reads GitHub through,
// since no stored row heads that commit (HeadStoredAt). A read in the row's own second that
// differs from an open row it leaves open, or from a closed row, leaves it unread, and the row is
// read until a read agrees with it or closes it: twice more where the stale read moved the head,
// once where it reopened a closed row. The pass
// reads at most limit rows, in the order of their repository and number, so a burst of unread rows
// larger than that, as the migration that left every open row unread makes, is read over several
// passes.
//
// A merged row is revisited from GitHub by nothing but this pass: a merged row is written once
// more at most, by an envelope or a read-through, and a recorded result reads through only for a
// commit no head Dispatch knows. The walk of the stored rows (AttributePullRequests) judges the
// issue of a merged pull request of the delivery population again from the inputs its delivery
// row stores, where those name the head repository, and so moves its head row when a link, a
// reparent or a project's default repository changes what those inputs name; it reads nothing from
// GitHub. So a merged row whose last write did not decide its issue, and that no stored inputs
// judge, stays as that write left it: a merge delivered by a `pull_request` envelope naming no head
// repository, or carrying a body the listener cut from a pull request whose head is this
// repository's, is one such row (recordPullRequestHead attributes nothing from either), and so is
// every pull request merged under an older attribution rule. Such a row credited to nobody leaves
// every `before_merge` result at its head standing at no basis for ever, and one that kept the
// issue an earlier read credited keeps it for ever, though the pull request was edited to name
// another before it merged.
//
// The unread term takes a row whatever its issue: an incomplete write may keep the attribution
// an earlier read chose. Restricting this term to uncredited rows could leave that attribution
// in place without a later full read.
//
// A change of attribution ranking can move a credited row, so rows already credited are read
// again with the rest. This includes open rows: no timer reads an open row a read has stamped.
// The rule term excludes rows offered by the unread term, which already offers them whenever
// there is room under the limit, so a row is not read twice in one pass.
//
// The bound is one offer per write that left the row unread and one per rule version, and the
// read ends the offer whatever it concluded, but for a read that itself leaves the row unread
// (headReadConflict, a refresh whose history read failed, though not for good, with no stored
// keys standing in for it, readPullRequestHead, and a refresh whose attribution a change in
// Dispatch overtook, leaveUnreadIfOvertaken). A refresh that writes the row (freshPullRequestHead)
// stamps it at AttributionRuleVersion whether or not GitHub's answer attributed it, or let it read
// every source (but for that unanswered history), and so does MarkPullRequestHeadChecked for a row
// a refresh could not read, but for a complete row whose credit is unproven, which the whole-read
// trigger leaves at a rule of at most wholeReadJudgedRule, so the rule term offers it once more;
// the row comes back only when a later write leaves it unread or a later build raises that
// constant, which is how a change to the attribution reaches the rows already stored. The
// `checked_at is null` of the unread term keeps that bound: without it every row would come back
// every pass for ever.
//
// Each term of each select below is a partial index: pull_request_heads_open_stale (checked_at)
// where `state = 'open'`, pull_request_heads_merged_unread, which 20261128191029 rebuilds on
// `state = 'merged' and checked_at is null`, and pull_request_heads_merged_rule, 20261111060005.
// So each select is a bitmap of the indexes its own terms name and never a read of every row of
// the table: the open rows are only the pull requests not yet merged or closed.
//
// The unread term takes up to limit rows first, and the rule term, a select of its own, what limit
// leaves, at most RejudgedHeadsPerPass, which bounds rows, not GitHub calls. The rule term offers
// incomplete rows first, then open rows before merged ones: an incomplete row is one whose credit
// no whole read proved, and an open row's head decides a live result and was stamped recently by
// its own events, so read-time order alone would leave it behind the merged backlog.
//
// A row with a read_via, a pull request of a fork's parent, is read with the fork's installation
// token whoever reads it (readPullRequestHead mints read_via's). The parent pull requests step
// (Reconcile.ReadParentPullRequests) reads such a row under its own caller kind: an open one once
// its last read is ParentPullRequestReadEvery old, whatever its rule, and a merged one no read has
// stamped, as a read-through leaves one where its attribution was incomplete (ReadCommitPulls
// stores no read time then), a read where its history went unanswered (readPullRequestHead), and
// the step where its read failed. So the unread term takes no row with a read_via, and the rule
// term only a merged one that is incomplete, as the whole-read migration and trigger leave an
// unproven one with its read time, and as a refresh whose read failed leaves it; a raised
// AttributionRuleVersion judges no complete merged parent row a read has stamped again. The
// rule term's `checked_at is not null` keeps it off every row the step takes, and the step runs
// before this pass's refresh (Reconcile.runOnce): a row the refresh leaves unread waits for the
// next pass's step, and the step leaves each row it reads unread or at AttributionRuleVersion, so
// no pass reads a row twice. A parent row the rule term offers counts under delivery_reconcile.
func ListStalePullRequestHeads(ctx context.Context, pool *store.Pool, limit int) ([]PullRequestHead, error) {
	heads, err := listStaleHeads(ctx, pool, `
		select repo, number from pull_request_heads
		where read_via is null
		  and ((state = 'open' and checked_at is null)
		    or (state = 'merged' and checked_at is null))
		order by repo, number
		limit $1
	`, limit)
	if err != nil {
		return nil, err
	}
	rejudge := min(RejudgedHeadsPerPass, limit-len(heads))
	if rejudge <= 0 {
		return heads, nil
	}
	rejudged, err := listStaleHeads(ctx, pool, `
		select repo, number from pull_request_heads
		where (read_via is null or (state = 'merged' and not attribution_complete))
		  and ((state = 'open' and attribution_rule < $1 and checked_at is not null)
		    or (state = 'merged' and attribution_rule < $1 and checked_at is not null))
		order by attribution_complete, state <> 'open', checked_at, repo, number
		limit $2
	`, AttributionRuleVersion, rejudge)
	if err != nil {
		return nil, err
	}
	return append(heads, rejudged...), nil
}

// RejudgedHeadsPerPass is how many rows one reconcile pass offers under the rule-version clause
// alone (ListStalePullRequestHeads). It bounds the one-off backfill a raised
// AttributionRuleVersion starts, which nothing live waits on, so the pass's own batch stays with
// the rows a reader meets now.
const RejudgedHeadsPerPass = 50

func listStaleHeads(ctx context.Context, pool *store.Pool, query string, args ...any) ([]PullRequestHead, error) {
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list the stale pull request heads: %w", err)
	}
	defer rows.Close()
	var heads []PullRequestHead
	for rows.Next() {
		var head PullRequestHead
		if err := rows.Scan(&head.Repo, &head.Number); err != nil {
			return nil, fmt.Errorf("list the stale pull request heads: %w", err)
		}
		heads = append(heads, head)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the stale pull request heads: %w", err)
	}
	return heads, nil
}

const headStampMessage = "dispatch delivery: a read stamps a pull request head it could not complete"

func logHeadStamp(ctx context.Context, logger *slog.Logger, repoFull string, number int, cause error) {
	logger.Info(headStampMessage, append([]any{"repo", repoFull, "number", number, "cause", cause}, readIDAttrs(ctx)...)...)
}

// stampPullRequestHeadChecked is MarkPullRequestHeadChecked's statement: $5 and $6 the id and the
// cause of the read stamped, which an incomplete row keeps as the read that left it so, and a
// complete row does not, since a stamp stands on an incomplete row alone.
const stampPullRequestHeadChecked = `
	update pull_request_heads set checked_at = $3, attribution_rule = $4,
		attribution_incomplete_by = case when attribution_complete or $6::text = '' then attribution_incomplete_by else nullif($5::text, '') end,
		attribution_incomplete_cause = case when attribution_complete or $6::text = '' then attribution_incomplete_cause else $6::text end,
		attribution_incomplete_at = case when attribution_complete or $6::text = '' then attribution_incomplete_at else $3 end
	where repo = $1 and number = $2`

// stampNamesRead is the SQL, over the row stampPullRequestHeadChecked wrote, that the row holds the
// stamp of the read the statement names, $5 its id and $3 its moment: none where the row was
// complete, where the read named no cause or no id, or where the whole-read trigger stamped its
// own judgement in its place.
const stampNamesRead = `coalesce(attribution_incomplete_by = nullif($5::text, '') and attribution_incomplete_at = $3, false)`

// MarkPullRequestHeadChecked stamps checked_at on a row a refresh could not read (the repository
// unreadable, the pull request gone, or a name GitHub does not allow), so one unreadable pull
// request does not hold the reconcile's batch every pass. It stamps attribution_rule with it, from
// the constant and not from a parameter, since the row the caller could not read is one the
// current rule has now been offered: that is the same bound the refresh carries, and without it a
// merged row credited to nobody whose pull request is gone would come back to the merged arm every
// pass for ever. It reads no attribution and writes neither the row's issue nor its
// attribution_complete, but the whole-read trigger judges the row it stamps as it judges any
// update: a complete row whose credit is unproven ends incomplete at a rule of at most
// wholeReadJudgedRule, stamped with that trigger's judgement (pull_request_heads_whole_read),
// which a read-only caller's stamp lays as well (ReadPullRequestHead). An incomplete row takes,
// where cause names one, the read's stamp: the id ctx names (ReadIDOf), now, and cause. A stamp
// that names the read (stampNamesRead) writes the read's line through logger (logHeadStamp).
func MarkPullRequestHeadChecked(ctx context.Context, logger *slog.Logger, pool *store.Pool, repoFull string, number int, now time.Time, cause error) error {
	var named bool
	err := pool.QueryRow(ctx, stampPullRequestHeadChecked+"\n\treturning "+stampNamesRead,
		repoFull, number, now, AttributionRuleVersion, ReadIDOf(ctx), causeText(cause)).Scan(&named)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stamp the head of %s#%d: %w", repoFull, number, err)
	}
	if named {
		logHeadStamp(ctx, logger, repoFull, number, cause)
	}
	return nil
}

func stampRefusedWindowHead(ctx context.Context, logger *slog.Logger, pool *store.Pool, repoFull string, number int, now time.Time, cause error) error {
	var named bool
	var notified int64
	err := pool.QueryRow(ctx, `
		with stamped as (`+stampPullRequestHeadChecked+`
			returning number, state, issue_key, `+stampNamesRead+` as named
		), owed as (
			insert into pull_request_link_reads (repo, number, generation, due_at)
			select lower($1), number, nextval('pull_request_link_read_generations'), clock_timestamp() + $7::interval
			from stamped where state = 'open' and issue_key is null
			on conflict (repo, number) do update set generation = excluded.generation
			returning repo
		)
		select stamped.named, (select count(pg_notify($8, '')) from owed) from stamped`,
		repoFull, number, now, AttributionRuleVersion, ReadIDOf(ctx), causeText(cause), windowLinkRetryAfter,
		mergewindow.MergeWindowChannel).Scan(&named, &notified)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stamp the unread head of %s#%d: %w", repoFull, number, err)
	}
	if named {
		logHeadStamp(ctx, logger, repoFull, number, cause)
	}
	return nil
}

var pullRequestLink = regexp.MustCompile(pullRequestURLPattern)

// LeaveLinkedHeadsUnread leaves unread the open or merged head row of each pull request whose own
// URL is one of urls, the links an issue write added or removed (api's writeIssue). A link is the
// first source of a pull request's attribution
// (attributionCandidates), and no GitHub event reports one, while no pass reads a row a read has
// stamped (ListStalePullRequestHeads): without this a link would reach the row only at the pull
// request's next event. The delivery reconcile's next pass reads each such row once and judges it
// with the links as they now stand; until then the row keeps the issue its last read gave it. The
// merge window's read of such a pull request is owed by the write itself, in its transaction
// (QueueLinkedReads), not by this.
//
// A URL is matched as the attribution matches it, without case. A URL that is no pull request's
// own URL names no row. A closed row is left as it is, since no pass reads one, and so is a row
// already unread.
//
// The caller writes this after the issue write commits, not inside its transaction. That
// transaction holds the issue's owner lock, and a head write that moves an attribution locks the
// row first and the owners after it (UpsertPullRequestHead), so a row locked under the owner lock
// could make each wait for the other. A process that stops between the commit and this write
// loses the mark, and the link then reaches the row at the pull request's next event, as the
// attribution inputs no write reaches do; the window's read, owed in the transaction, is not lost.
// The mark commits in a transaction of the shared pool of its own, which takes no commit step a
// keyed request's context carries (store.WithoutBeforeCommit): it is the reconcile's bookkeeping of
// a write that has committed and marked its request's Idempotency-Key, and no part of that write.
func (a *Attributor) LeaveLinkedHeadsUnread(ctx context.Context, pool *store.Pool, urls []string) error {
	repos, numbers := linkedPulls(urls)
	if len(repos) == 0 {
		return nil
	}
	tx, err := pool.Begin(store.WithoutBeforeCommit(ctx))
	if err != nil {
		return fmt.Errorf("begin leaving the heads of %d linked pull requests unread: %w", len(repos), err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := leaveHeadsUnread(ctx, tx, repos, numbers); err != nil {
		return fmt.Errorf("leave the heads of %d linked pull requests unread: %w", len(repos), err)
	}
	return tx.Commit(ctx)
}

func linkedPulls(urls []string) (repos []string, numbers []int64) {
	repos = make([]string, 0, len(urls))
	numbers = make([]int64, 0, len(urls))
	for _, url := range urls {
		part := pullRequestLink.FindStringSubmatch(strings.ToLower(url))
		if part == nil || part[2] == "." || part[2] == ".." {
			continue
		}
		number, _ := strconv.ParseInt(part[3], 10, 64)
		repos = append(repos, part[1]+"/"+part[2])
		numbers = append(numbers, number)
	}
	return repos, numbers
}

func leaveHeadsUnread(ctx context.Context, db refs.Execer, repos []string, numbers []int64) error {
	_, err := db.Exec(ctx, `
		update pull_request_heads h set checked_at = null
		from unnest($1::text[], $2::bigint[]) as linked(repo, number)
		where lower(h.repo) = lower(linked.repo) and h.number = linked.number
			and h.state in ('open', 'merged') and h.checked_at is not null
	`, repos, numbers)
	return err
}

// QueueLinkedReads queues on b, the batch of an issue write's transaction (api's writeIssue), the
// merge window's reads that the change of the links urls owes (linkedReadsOwed).
// A configured repository owes the read even before the first head is visible.
// The read is owed with the links in one commit, so neither a late head nor a
// process that dies after the commit loses the read.
// The caller queues it last in its batch: the statement reads heads without
// locking them and locks only the owed rows it writes.
// With no window it queues nothing.
func (a *Attributor) QueueLinkedReads(b *store.WriteBatch, urls []string) {
	if len(a.mergeWindow) == 0 {
		return
	}
	repos, numbers := linkedPulls(urls)
	if len(repos) == 0 {
		return
	}
	b.Queue("owe the merge window the reads of the linked pull requests", linkedReadsOwed,
		repos, numbers, a.mergeWindow, MergeWindowRefreshChannel, mergewindow.MergeWindowChannel)
}

const linkedReadsOwed = `
	with owed as (
		select distinct lower(linked.repo) as repo, linked.number
		from unnest($1::text[], $2::bigint[]) as linked(repo, number)
		left join lateral (
			select h.state from pull_request_heads h
			where lower(h.repo) = lower(linked.repo) and h.number = linked.number
				and ` + linkReadHeadState + `
			order by (h.state = 'open') desc limit 1
		) h on true
		where lower(linked.repo) in (select lower(w) from unnest($3::text[]) w)
			and (h.state is null or h.state = 'open')
	), written as (
		insert into pull_request_link_reads (repo, number, generation, due_at)
		select repo, number, nextval('pull_request_link_read_generations'), clock_timestamp()
		from owed order by repo, number
		on conflict (repo, number) do update set generation = excluded.generation, due_at = excluded.due_at
		returning repo
	)
	select pg_notify($4, notified.repo), pg_notify($5, '') from (select distinct repo from written) notified`

const incompleteWindowAttribution = `
	with owed as (
		insert into pull_request_link_reads (repo, number, generation, due_at)
		values (lower($1), $2, nextval('pull_request_link_read_generations'), clock_timestamp() + $3::interval)
		on conflict (repo, number) do update set generation = excluded.generation
		returning repo
	)
	select pg_notify($4, '') from owed`

func (a *Attributor) oweWindowReads(ctx context.Context, db refs.Execer, repo string, number int, stopOnError bool) (unread, owed error) {
	repos, numbers := []string{repo}, []int64{int64(number)}
	unread = leaveHeadsUnread(ctx, db, repos, numbers)
	if (stopOnError && unread != nil) || len(a.mergeWindow) == 0 {
		return unread, nil
	}
	_, owed = db.Exec(ctx, linkedReadsOwed, repos, numbers, a.mergeWindow, MergeWindowRefreshChannel, mergewindow.MergeWindowChannel)
	return unread, owed
}

func (a *Attributor) leaveUnreadIfOvertaken(ctx context.Context, pool *store.Pool, read *headRead) error {
	again, err := a.headAttribution(ctx, silentLog, pool, nil, read.facts, read.headRepo)
	if read.commitReadRefused && again.commitMessagesCanDecide() {
		again.refuseCommitRead()
	}
	held := err == nil && sameText(again.issueKey, read.head.IssueKey) && again.source == read.head.AttributionSource
	if held {
		return nil
	}
	unread, owed := a.oweWindowReads(ctx, pool, read.head.Repo, read.head.Number, false)
	return errors.Join(errors.Join(err, unread), owed)
}

var silentLog = slog.New(slog.DiscardHandler)

var mergedPullRequestSubject = regexp.MustCompile(`^Merge pull request #([1-9][0-9]{0,8}) from |\(#([1-9][0-9]{0,8})\)$`)

func pushMergedNumber(subject string) int64 {
	match := mergedPullRequestSubject.FindStringSubmatch(strings.TrimSpace(subject))
	if match == nil {
		return 0
	}
	number, _ := strconv.ParseInt(match[1]+match[2], 10, 64)
	return number
}

// LeaveClosedHeadsUnread leaves unread each open head row of repository whose close or merge a
// branch push says may have happened without its `pull_request` event reaching Dispatch, and
// answers how many rows it left unread:
//
//   - a push to branch whose head commit's subject is a merge GitHub wrote, naming a pull request
//     (pushMergedNumber), where that pull request's row is open with branch as its base;
//   - a push that deleted branch (after is GitHub's zero commit, commitid.Zero), where an open row has branch as
//     its head: a pull request's head branch is deleted once it has merged or closed.
//
// The `closed` event of such a pull request reaches the intake beside the push, in either order,
// and stamps the row with its state; so a row this leaves unread is read by the reconcile's next
// pass only where that event never came (ListStalePullRequestHeads), and a push whose pull request
// closed normally costs no GitHub call at all. A row that names the deleted branch but stays open
// -- a fork's branch of the same name, a branch pushed again -- costs one read of it, which stamps
// it open again.
//
// The repository is matched as every row is keyed, without case. A row already unread is left as
// it is, and so is a closed or merged one.
func (a *Attributor) LeaveClosedHeadsUnread(ctx context.Context, pool *store.Pool, repository, branch, after, subject string) (int64, error) {
	merged := pushMergedNumber(subject)
	deleted := commitid.Zero(after)
	if merged == 0 && !deleted {
		return 0, nil
	}
	tag, err := pool.Exec(ctx, `
		update pull_request_heads set checked_at = null
		where lower(repo) = lower($1) and state = 'open' and checked_at is not null
		  and ((number = $2 and base_ref = $3) or ($4 and head_ref = $3))
	`, repository, merged, branch, deleted)
	if err != nil {
		return 0, fmt.Errorf("leave the open heads a push to %s of %s names unread: %w", branch, repository, err)
	}
	return tag.RowsAffected(), nil
}

func headInOwnRepository(repoFull, headRepo string) bool {
	return headRepo != "" && strings.EqualFold(headRepo, repoFull)
}

// storedHead is what a writer reads of a pull request's row before it attributes
// (storedHeadOf), the identity function's stored inputs: name, the head repository the row records
// (head_repo, else read_via: a row the release before wrote holds a fork only in read_via), id,
// head_repo_id, and issueKey, the row's issue; each "" or 0 where the row holds none or no row is
// stored. readVia is the row's read_via alone, and own PR A's: the repository a fork-keyed row's url
// names (pull_request_heads_moves_to), which readOwnRepository reads.
type storedHead struct {
	name, readVia, own string
	id                 int64
	issueKey           string
}

// sameRow is whether two reads of a row hold the same identity inputs (The recheck, step 3).
func (s storedHead) sameRow(other storedHead) bool {
	return s.name == other.name && s.id == other.id && s.issueKey == other.issueKey
}

// identitySource is the writer kind whose payload headIdentity judges: an event's envelope, a read
// of GitHub (the refresh, a read-through, the close step, the merge window's read, the move's guard,
// a read-only caller's read) or the stored pass's delivery row. Only the source tells a deleted
// fork's head with nothing recorded apart (Table A, rows A26 and A27).
type identitySource int

const (
	identityEvent identitySource = iota
	identityGitHubRead
	identityStoredPass
)

// identityAnswer is whether a payload's head is the repository the row records (same), another
// repository (other), or cannot be told (unknown: a name change with no id to prove it).
type identityAnswer int

const (
	identitySame identityAnswer = iota
	identityOther
	identityUnknown
)

// identityIn is headIdentity's input (planB-tables.md, "The identity function"): rowKey the row's
// key, which a base head's issue resolves against; pullRepo the payload's base repository, else
// rowKey; headName and headID the payload's head repository and its GitHub id ("" and 0 where it
// names none); stored the row as the writer read it; source the writer kind.
type identityIn struct {
	rowKey, pullRepo, headName string
	headID                     int64
	stored                     storedHead
	source                     identitySource
}

// identityOut is headIdentity's answer: answer (Table A's answer column); fork, that the head is
// not the pull request's own repository's, so its title and body are no source (F2); heldName, the
// repository a credited issue must resolve to; keptIssue, the row's issue a fork's pull request keeps
// while it names it; and writeName and writeID, the head repository and id the row stores.
type identityOut struct {
	answer              identityAnswer
	fork                bool
	heldName, keptIssue string
	writeName           string
	writeID             int64
}

// headIdentity is the one place a pull request head's identity is decided: whether the payload's
// head is the repository the row records (by GitHub's repository id, R3, or by name where either
// id is missing), whether it is a fork's head, the name the credit is held to, the issue the row
// keeps, and the head repository and id the row stores. Its answers are the signed tables' Table A
// (rows A1 to A34b, S1 to S11); every writer, the stored pass and the move call it.
func headIdentity(in identityIn) identityOut {
	stored := in.stored
	pullRepo := cmp.Or(in.pullRepo, in.rowKey)
	if in.headName != "" && strings.EqualFold(in.headName, pullRepo) {
		id := in.headID
		if id == 0 {
			id = stored.id
		}
		return identityOut{answer: identitySame, heldName: in.rowKey, writeName: in.rowKey, writeID: id}
	}
	out := identityOut{fork: true, writeName: stored.name, writeID: stored.id}
	if stored.name == "" {
		out.writeID = 0
	}
	switch {
	case in.headName == "" && strings.EqualFold(stored.name, in.rowKey):
		// The tables leave out a base head whose payload names no head repository; an envelope can
		// still name none (an older listener, a cut payload), so the event's write is incomplete as
		// before, and a read of GitHub, whose answer names none only for a deleted fork, credits nobody.
		out.answer, out.writeName, out.writeID = identityOther, stored.name, stored.id
		if in.source == identityEvent {
			out.answer = identityUnknown
		}
		return out
	case in.headName == "" && stored.name == "":
		out.answer = identityOther
		if in.source == identityEvent {
			out.answer = identityUnknown
		}
		return out
	case in.headName == "":
		out.answer, out.heldName = identitySame, stored.name
	case in.headID != 0 && stored.id != 0 && in.headID != stored.id:
		out.answer = identityOther
		return out
	case in.headID == 0 && stored.name != "" && !strings.EqualFold(in.headName, stored.name):
		out.answer = identityUnknown
		return out
	default:
		out.answer, out.heldName, out.writeName, out.writeID = identitySame, in.headName, in.headName, in.headID
		if in.headID == 0 {
			out.writeID = 0
			if strings.EqualFold(in.headName, stored.name) {
				out.writeID = stored.id
			}
		}
	}
	if stored.id != 0 && stored.issueKey != "" {
		out.keptIssue = stored.issueKey
	}
	return out
}

// storedPassIdentity is the stored pass's input to headIdentity for a delivery row of repo whose
// stored head repository is attributionHeadRepo, following the head row head: false where the
// delivery row holds none (S10: the backfill reads it first). A delivery row that names its own
// repository while the head row records another (a goneHeadRepository value of the release before)
// is judged by the head row's name (S11).
func storedPassIdentity(repo string, attributionHeadRepo *string, head storedHead) (identityIn, bool) {
	if attributionHeadRepo == nil {
		return identityIn{}, false
	}
	name := *attributionHeadRepo
	if strings.EqualFold(name, repo) && head.name != "" && !strings.EqualFold(head.name, repo) {
		name = head.name
	}
	return identityIn{rowKey: repo, pullRepo: repo, headName: name, stored: head, source: identityStoredPass}, true
}

// recheckOutcome is what "The recheck" decides of a complete write.
type recheckOutcome int

const (
	recheckSameRow recheckOutcome = iota
	recheckAgrees
	recheckOvertaken
)

// identityRecheck is "The recheck" of a complete write: first is headIdentity's answer on the row
// the writer read (read), second its answer on the row locked for the write (locked); guarded is
// that the writer read no commits because no issue could resolve to the head's repository (the
// no-issue guard); judged reports whether headAttributionCheck, judged with a held name and a kept
// issue, gives the write's issue and source. An unchanged row keeps the first call; a changed one
// stands where the second call answers as the first and judging by it agrees; anything else is
// overtaken.
func identityRecheck(first, second identityOut, read, locked storedHead, guarded bool, judged func(heldName, keptIssue string) bool) recheckOutcome {
	if read.sameRow(locked) {
		if judged(first.heldName, first.keptIssue) {
			return recheckSameRow
		}
		return recheckOvertaken
	}
	if guarded && second.keptIssue != "" {
		return recheckOvertaken
	}
	if second.answer == first.answer && judged(second.heldName, second.keptIssue) {
		return recheckAgrees
	}
	return recheckOvertaken
}

type headAttributionResult struct {
	// guarded is that the no-issue guard (forkGuarded) left the commits unread: no issue can resolve
	// to the fork's repository the credit is held to, and no kept issue holds it (rows A9, A18).
	guarded              bool
	issueKey             *string
	source               string
	reason               string
	rank                 int
	named                bool
	messages             []string
	ownHead              bool
	complete             bool
	commitReadRefused    bool
	commitReadUnanswered bool
	incompleteErr        error
}

func (r *headAttributionResult) commitMessagesCanDecide() bool {
	return r.ownHead && !(r.named && r.rank < rankCommitTrailer)
}

func (r *headAttributionResult) refuseCommitRead() {
	r.issueKey, r.source, r.complete = nil, string(sourceNone), false
	r.commitReadRefused = true
}

// history is what a write stores of the history the attempt read (PullRequestHead.historyKeys and
// historyDecided): the keys of the whole history it read, nil where it read none, and whether that
// history decided the credit, a complete attempt whose deciding rank is a commit trailer or below,
// or that no source named an issue in. A complete attempt that read no history and names none (a
// fork's head) says so too; the write stores it only beside keys (upsertHeadQuery).
func (r headAttributionResult) history() (*commitKeys, bool) {
	var keys *commitKeys
	if r.messages != nil {
		keys = &commitKeys{trailers: commitTrailerKeys(r.messages), mentions: uniqueKeys(r.messages...)}
	}
	return keys, r.complete && (!r.named || r.rank >= rankCommitTrailer)
}

func (r headAttributionResult) incompleteRead(by string, at time.Time) EarlierRead {
	if r.complete {
		return EarlierRead{}
	}
	return EarlierRead{By: by, At: at, Cause: causeText(r.incompleteErr)}
}

// errNoHeadRepository is why an attempt that names no head repository is incomplete
// (headAttribution): an envelope's, since a GitHub answer that names none is a deleted fork's,
// which attributePayload and readCommitPulls complete (payloadAttribution.finished).
var errNoHeadRepository = errors.New("the envelope names no head repository, so a fork's head cannot be told from a branch of the repository")

var errEnvelopeBodyCut = errors.New("the envelope's body was cut, so a trailer past the cut may name another issue")

// errHeadUnknown is why an attempt whose head repository headIdentity cannot tell from the one the
// row records is incomplete: a name change with no repository id to prove it (Table A, rows A16,
// A20), which a later read of GitHub with the id decides.
var errHeadUnknown = errors.New("the head names another repository than the row records and no repository id to prove it is the same one")

func commitReadRefusedForGood(err error) bool {
	var refused *githubapp.StatusError
	var tooLarge *githubapp.ResponseTooLargeError
	switch {
	case RepositoryUnreadable(err), errors.Is(err, githubapp.ErrCommitPageUndecodable), errors.As(err, &tooLarge), historyRefusedForGood(err):
		return true
	case errors.As(err, &refused):
		return !httpoutage.Is(refused.Status)
	}
	return false
}

// headAttribution's scope is the read scope whose candidates read for the same bound inputs it
// takes in place of a statement of its own (readScopeOf), nil where the inputs must be read again.
func (a *Attributor) headAttribution(ctx context.Context, logger *slog.Logger, db store.Queryer, scope *ReadScope, facts attributionFacts, headRepo string) (headAttributionResult, error) {
	attributed := headAttributionResult{
		ownHead:  headInOwnRepository(facts.Repo, headRepo),
		complete: headRepo != "",
	}
	if headRepo == "" {
		attributed.incompleteErr = errNoHeadRepository
	}
	inputs := attributionInputsFrom(facts)
	candidates, err := scope.attributionCandidates(ctx, candidatesKey(facts.Repo, facts.keptIssue, facts.URL, inputs), func() ([]attributionCandidate, error) {
		candidates, err := a.resolveAttributionCandidates(ctx, db, facts.Repo, facts.keptIssue, facts.URL, inputs)
		if err != nil {
			return nil, &StoreReadError{Err: err}
		}
		return candidates, nil
	})
	var picked, passed *attributionCandidate
	held := -1
	if len(candidates) > 0 {
		passed = &candidates[0]
		if held = firstHeldCandidate(candidates); held >= 0 {
			picked = &candidates[held]
		}
	}
	issue, source := attributedTo(facts.Repo, headRepo, picked)
	attributed.issueKey, attributed.source = issue, string(source)
	attributed.reason = attributionReasonOf(facts.Repo, headRepo, picked, passed, func(candidate attributionCandidate) string {
		texts := &facts
		if facts.CommitMessages == nil && (candidate.rank == rankCommitTrailer || candidate.rank == rankCommitMention) {
			// A commit rank with no messages read is one stored keys decided
			// (attributionFacts.historyKeys), so no commit text names its input.
			texts = nil
		}
		return candidate.decidingInput(facts.URL, facts.HeadRef, inputs.CitedIssues, texts)
	})
	if err != nil || len(candidates) == 0 {
		return attributed, err
	}
	attributed.named = true
	attributed.rank = candidates[0].rank
	if !attributed.ownHead {
		logger.Info("dispatch delivery: a pull request whose head is in another repository names an issue",
			"repo", facts.Repo, "head_repo", headRepo, "issue", candidates[0].key, "source", string(candidates[0].source))
		return attributed, nil
	}
	passedOver := candidates
	if held >= 0 {
		passedOver = candidates[:held]
	}
	if len(passedOver) > 0 {
		keys := make([]string, 0, len(passedOver))
		for _, candidate := range passedOver {
			keys = append(keys, candidate.key)
		}
		settled := ""
		if attributed.issueKey != nil {
			settled = *attributed.issueKey
		}
		logger.Info("dispatch delivery: a pull request names an issue of another repository",
			"repo", facts.Repo, "passed_over", strings.Join(keys, " "), "issue", settled, "source", attributed.source)
	}
	return attributed, nil
}

// attributeHead reads no history where facts.historyKeys, the keys of a stored whole read at this
// head and base (storedHistory.keysFor), stand in for it: the attribution judges with them.
func (a *Attributor) attributeHead(ctx context.Context, waits pageClock, logger *slog.Logger, pool *store.Pool, client *githubapp.Client, token func() (string, error), messages *CommitMessageReads, facts attributionFacts, headRepo, pullRepo string, number int, history historyOptions) (headAttributionResult, error) {
	attributed, err := a.headAttribution(ctx, logger, pool, readScopeOf(ctx), facts, headRepo)
	if err != nil || !attributed.commitMessagesCanDecide() || facts.historyKeys != nil {
		return attributed, err
	}
	if guarded, err := forkGuarded(ctx, pool, facts); err != nil || guarded {
		attributed.guarded = guarded
		return attributed, err
	}
	owner, repo, err := refs.SplitGitHubRepo(pullRepo)
	if err != nil {
		return headAttributionResult{source: string(sourceNone)}, err
	}
	read, readErr := a.readHistory(ctx, waits, client, token, messages, owner, repo, number, history)
	return a.attributeWithHistory(ctx, logger, pool, facts, headRepo, pullRepo, number, attributed, read, readErr)
}

func (a *Attributor) readHistory(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), messages *CommitMessageReads, owner, repo string, number int, history historyOptions) ([]string, error) {
	history.memo = a.histories
	return messages.read(ctx, waits, client, token, owner, repo, number, history)
}

func (a *Attributor) attributeWithHistory(ctx context.Context, logger *slog.Logger, pool *store.Pool, facts attributionFacts, headRepo, pullRepo string, number int, attributed headAttributionResult, read []string, readErr error) (headAttributionResult, error) {
	if readErr != nil {
		if limited, ok := githubapp.AsRateLimit(readErr); ok {
			logger.Info("dispatch delivery: a pull request's history read met a rate limit",
				append([]any{"repo", pullRepo, "number", number, "error", readErr}, readIDAttrs(ctx)...)...)
			return headAttributionResult{source: string(sourceNone)}, limited
		}
		logger.Info("dispatch delivery: a pull request head is attributed without its commit messages",
			append([]any{"repo", pullRepo, "number", number, "error", readErr}, readIDAttrs(ctx)...)...)
		githubreads.NoteFailuref(ctx, "attribute the head of %s PR #%d without its commit messages: %w", pullRepo, number, readErr)
		attributed.refuseCommitRead()
		attributed.commitReadUnanswered = !commitReadRefusedForGood(readErr)
		attributed.incompleteErr = readErr
		return attributed, nil
	}
	facts.CommitMessages = read
	attributed, err := a.headAttribution(ctx, logger, pool, readScopeOf(ctx), facts, headRepo)
	attributed.messages = read
	return attributed, err
}

// headStandIn is how a write whose history read failed (headAttributionResult.commitReadRefused)
// takes the commit keys of the pull request's stored whole read in place of the history:
// attributor judges with facts and headRepo, what the write's attribution read. repo is the key of
// the pull request's row, facts.Repo for every pull request but a parent's, whose row is keyed
// under its own repository while facts.Repo is the fork it was learned through. judge records the
// keys it judged with and the attribution they gave, which the writer's rechecks judge with too
// (headAttributionCheck, leaveUnreadIfOvertaken).
type headStandIn struct {
	attributor *Attributor
	facts      attributionFacts
	headRepo   string
	repo       string
	keys       *commitKeys
	judged     headAttributionResult
}

func (s *headStandIn) judge(ctx context.Context, q store.Queryer, answers HeadAnswers, number int, baseRef, headSHA string) error {
	stored, err := storedHistoryKeys(ctx, q, s.repo, []int32{int32(number)}, answers)
	if err != nil {
		return err
	}
	var at pullRequestPayload
	at.Base.Ref, at.Head.SHA = baseRef, headSHA
	keys := stored[number].keysFor(at)
	if keys == nil {
		return nil
	}
	facts := s.facts
	facts.historyKeys = keys
	judged, err := s.attributor.headAttribution(ctx, silentLog, q, readScopeOf(ctx), facts, s.headRepo)
	if err != nil {
		return err
	}
	s.keys, s.judged = keys, judged
	return nil
}

func headRow(repoFull, readVia string, payload pullRequestPayload, attributed headAttributionResult, checkedAt *time.Time, by string, at time.Time) PullRequestHead {
	head := PullRequestHead{
		Repo: repoFull, Number: payload.Number, HeadSHA: payload.Head.SHA, HeadRef: payload.Head.Ref,
		BaseRef: payload.Base.Ref, State: PullRequestHeadState(payload.State, payload.Merged || payload.MergedAt != nil),
		IssueKey: attributed.issueKey, AttributionSource: attributed.source, AttributionReason: attributed.reason,
		AttributionComplete: attributed.complete, Title: payload.Title, URL: payload.HTMLURL,
		ReadVia: readVia,
		EventAt: payload.UpdatedAt, CheckedAt: checkedAt, MergeCommitSHA: mergeCommitOf(payload),
		MergedAt: payload.MergedAt, incomplete: attributed.incompleteRead(by, at),
	}
	head.historyKeys, head.historyDecided = attributed.history()
	return head
}

func headRepositoryOf(payload pullRequestPayload, repoFull string) string {
	if payload.Head.Repo == nil {
		return ""
	}
	if base := payload.Base.Repo.FullName; base != "" && strings.EqualFold(payload.Head.Repo.FullName, base) {
		return repoFull
	}
	return payload.Head.Repo.FullName
}

func crossRepositoryBase(payload pullRequestPayload, repoFull string) string {
	base := payload.Base.Repo.FullName
	if payload.Head.Repo == nil || base == "" || strings.EqualFold(base, repoFull) || !strings.EqualFold(payload.Head.Repo.FullName, repoFull) {
		return ""
	}
	return base
}

func parentRepositoryOf(payload pullRequestPayload, repoFull, forkParent string) string {
	base := crossRepositoryBase(payload, repoFull)
	if base == "" || !strings.EqualFold(base, forkParent) {
		return ""
	}
	return base
}

// readThroughRowKey answers the key of payload's row in a read of repoFull's commit, the repository
// it is read via, and the installation token its commits are paged with: a parent's pull request is
// keyed under the parent, installed or not (F1). Where the App is installed on the parent, it is
// read with the parent's token and read via nothing; where it is not, it is read via repoFull, the
// fork, with the fork's token ("" for the caller's own); a pull request of repoFull's own is keyed
// under repoFull. Its reads, of repoFull's parent and of the parent's installation, end at the
// GitHub deadline ctx carries (GitHubCall): the client bounds the installation lookup only by its
// own limit of one call, so a lookup a results read makes near its deadline would otherwise run
// past it.
func readThroughRowKey(ctx context.Context, client *githubapp.Client, payload pullRequestPayload, repoFull string, forkParent func(context.Context) (string, error)) (key, readVia, token string, skip bool, err error) {
	base := crossRepositoryBase(payload, repoFull)
	if base == "" {
		return repoFull, "", "", false, nil
	}
	ctx, keyed := GitHubCall(ctx)
	defer func() { err = keyed(err) }()
	parentOfFork, err := forkParent(ctx)
	if err != nil {
		if errors.Is(err, githubapp.ErrRepositoryUnreadable) {
			return "", "", "", true, nil
		}
		_, limited := githubapp.AsRateLimit(err)
		return "", "", "", !limited, fmt.Errorf("read the parent of %s, which %s#%d may be a pull request of: %w", repoFull, base, payload.Number, err)
	}
	parent := parentRepositoryOf(payload, repoFull, parentOfFork)
	if parent == "" {
		slog.Info("dispatch delivery: a commit's pull request is of a repository neither its own nor its parent",
			"repo", repoFull, "number", payload.Number, "base_repo", base, "parent", parentOfFork)
		return "", "", "", true, nil
	}
	parentOwner, parentName, splitErr := refs.SplitGitHubRepo(parent)
	if splitErr != nil {
		return repoFull, "", "", false, nil
	}
	installed, err := installedForEvents(ctx, client, parentOwner, parentName)
	if err != nil {
		if errors.Is(err, githubapp.ErrRepositoryUnreadable) {
			return "", "", "", true, nil
		}
		_, limited := githubapp.AsRateLimit(err)
		return "", "", "", !limited, fmt.Errorf("read whether the App is installed on %s, the repository of %s#%d: %w", parent, parent, payload.Number, err)
	}
	if !installed {
		return parent, repoFull, "", false, nil
	}
	token, err = client.RepositoryToken(ctx, parentOwner, parentName)
	if err != nil {
		_, limited := githubapp.AsRateLimit(err)
		return "", "", "", !limited, fmt.Errorf("mint the installation token of %s, the repository of %s#%d: %w", parent, parent, payload.Number, err)
	}
	return parent, "", token, false, nil
}

func mergeCommitOf(payload pullRequestPayload) string {
	if payload.MergeCommitSHA == nil {
		return ""
	}
	return *payload.MergeCommitSHA
}

// attributePayload attributes payload, a read of GitHub of the pull request keyed under key, whose
// row the writer read as stored (storedHeadOf): headIdentity (source githubRead) decides the name
// its credit is held to, the issue it keeps and whether its title and body are a source (Table A),
// and its history is paged from key's `/pulls/{n}/commits`, the pull request's own repository, with
// token. Its payload of the pull request's own read (`GET pulls/{n}`) gives the history read its
// count, base and head; a payload of the list of a commit's pull requests carries no count, and the
// history read reads the pull request where it needs them.
func (a *Attributor) attributePayload(ctx context.Context, waits pageClock, logger *slog.Logger, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads, writer bool, token func() (string, error), key string, stored storedHead, payload pullRequestPayload, keys *commitKeys) (headAttributionResult, error) {
	read := payloadRead(key, stored, payload, keys, messages == nil, writer, logger)
	read.token = token
	attributed, err := a.attributeHead(ctx, waits, logger, pool, client, read.token, messages, read.facts, read.headRepo, read.commitsRepo, payload.Number, read.history)
	return read.finished(attributed, err)
}

// payloadAttribution's commitsRepo is the repository the pull request's history is paged from,
// with token: the row's key, the pull request's own repository. in and out are headIdentity's input
// and answer for the read.
type payloadAttribution struct {
	facts       attributionFacts
	headRepo    string
	pullRepo    string
	commitsRepo string
	token       func() (string, error)
	history     historyOptions
	in          identityIn
	out         identityOut
}

// payloadIdentity is headIdentity's input for payload, a read of GitHub of the pull request keyed
// under key whose row the writer read as stored.
func payloadIdentity(key string, stored storedHead, payload pullRequestPayload) identityIn {
	in := identityIn{rowKey: key, pullRepo: payload.Base.Repo.FullName, stored: stored, source: identityGitHubRead}
	if payload.Head.Repo != nil {
		in.headName, in.headID = payload.Head.Repo.FullName, payload.Head.Repo.ID
	}
	return in
}

// payloadRead is payload's attribution's inputs (payloadAttribution) for a pull request keyed
// under key whose row the writer read as stored: delivery, a read with no request's memo, writes
// its line of calls to logger, and writer is its history read's fills option
// (historyOptions.fills). Its history is paged from key with key's token until the caller says
// otherwise.
func payloadRead(key string, stored storedHead, payload pullRequestPayload, keys *commitKeys, delivery, writer bool, logger *slog.Logger) payloadAttribution {
	in := payloadIdentity(key, stored, payload)
	out := headIdentity(in)
	read := payloadAttribution{
		facts: heldFacts(payloadFacts(key, payload), out), headRepo: out.heldRepository(in.headName), pullRepo: key, commitsRepo: key,
		in: in, out: out,
	}
	read.facts.historyKeys = keys
	read.history = historyOptions{head: payload.Head.SHA, base: payload.Base.SHA, fills: writer}
	if payload.Commits != nil {
		pull := historyOf(payload)
		read.history.pull = &pull
	}
	if delivery {
		read.history.logger = logger
	}
	return read
}

// finished is attributed and err as attributePayload answers them: incomplete where headIdentity
// cannot tell the head (unknown), and else complete where the answer names no head repository (a
// deleted fork's that the row records nothing of: Table A, row A26).
func (p payloadAttribution) finished(attributed headAttributionResult, err error) (headAttributionResult, error) {
	switch {
	case err != nil:
	case p.out.answer == identityUnknown:
		attributed.issueKey, attributed.source, attributed.complete = nil, string(sourceNone), false
		attributed.incompleteErr = errHeadUnknown
	case p.headRepo == "":
		attributed.complete = true
	}
	return attributed, err
}

// identified is head with what headIdentity answered of its read (in, out) and whether the no-issue
// guard left its commits unread: the name and id it writes, and the inputs of the locked recheck
// (upsertPullRequestHeadInTx).
func (p payloadAttribution) identified(head PullRequestHead, guarded bool) PullRequestHead {
	return head.identifiedBy(p.in, p.out, guarded)
}

// identifiedBy is head with headIdentity's answer out for in: the name and id it writes and the
// inputs of the locked recheck (upsertPullRequestHeadInTx).
func (head PullRequestHead) identifiedBy(in identityIn, out identityOut, guarded bool) PullRequestHead {
	head.HeadRepo, head.HeadRepoID = out.writeName, out.writeID
	head.identity = &headIdentityCheck{in: in, first: out, guarded: guarded}
	return head
}

func tokenFor(ctx context.Context, client *githubapp.Client, repoFull string) func() (string, error) {
	return func() (string, error) {
		owner, repo, err := refs.SplitGitHubRepo(repoFull)
		if err != nil {
			return "", err
		}
		return mintToken(ctx, client, owner, repo)
	}
}

func payloadFacts(repoFull string, payload pullRequestPayload) attributionFacts {
	return attributionFacts{
		Repo: repoFull, URL: payload.HTMLURL, Title: payload.Title, Body: payload.Body,
		HeadRef: payload.Head.Ref,
	}
}

// heldFacts is facts held to out.heldName (headIdentity): Repo that name where the head is
// identified (the row key's facts otherwise), the kept issue, and the title and body dropped where
// the head is a fork's (F2: its maintainers can edit them). forkGuard marks a fork's head with no
// kept issue, whose commits are read only where an issue can resolve to its repository.
func heldFacts(facts attributionFacts, out identityOut) attributionFacts {
	if out.answer == identitySame {
		facts.Repo = out.heldName
	}
	facts.keptIssue = out.keptIssue
	facts.forkGuard = out.answer == identitySame && out.fork && out.keptIssue == ""
	if out.fork {
		facts.Title, facts.Body = "", ""
	}
	return facts
}

// heldRepository is the head repository headAttribution judges a read with, given the payload's
// head name: the held name where the head is identified, so the credit is held to it; the payload's
// name where it is another repository, which credits nobody; and "" where it cannot be told.
func (out identityOut) heldRepository(headName string) string {
	switch out.answer {
	case identitySame:
		return out.heldName
	case identityOther:
		return headName
	}
	return ""
}

// forkGuarded is the no-issue guard: true where facts are a fork's head held to its repository
// with no kept issue (heldFacts) and no issue can resolve to that repository, so its commits are
// not read (rows A9, A18).
func forkGuarded(ctx context.Context, db store.Queryer, facts attributionFacts) (bool, error) {
	if !facts.forkGuard {
		return false, nil
	}
	holds, err := headRepositoryHoldsIssues(ctx, db, []string{facts.Repo})
	if err != nil {
		return false, &StoreReadError{Err: err}
	}
	return !holds, nil
}

// headRepositoryHoldsIssues reports whether any issue can resolve to one of repos: a project
// defaults to one, or an issue names one, compared without case.
func headRepositoryHoldsIssues(ctx context.Context, db store.Queryer, repos []string) (bool, error) {
	lowered := make([]string, len(repos))
	for index, repo := range repos {
		lowered[index] = strings.ToLower(repo)
	}
	var holds bool
	if err := db.QueryRow(ctx, `select exists (select 1 from projects where lower(default_repo) = any($1))
		or exists (select 1 from issues where lower(repo) = any($1))`, lowered).Scan(&holds); err != nil {
		return false, fmt.Errorf("read whether an issue can resolve to %v: %w", repos, err)
	}
	return holds, nil
}

// RefreshPullRequestHead reads one pull request through the App and writes its head row
// (freshPullRequestHead). A pull request GitHub cannot find, and a repository the App cannot read
// (no installation, or a repository or resource its token is refused), stamp the row read
// (MarkPullRequestHeadChecked), which keeps its attribution but for a complete row whose credit is
// unproven, which the whole-read trigger leaves incomplete, and come back as that refusal
// (PullRequestRefused). A name GitHub does not allow (refs.SplitGitHubRepo's refs.ErrNotGitHubRepo)
// is stamped the same way, before any GitHub call, and comes back as that error; a rate limit
// remains available through githubapp.AsRateLimit. readPullRequestHead says what a write keeps of
// a history read that failed.
//
// repoFull is the key ListStalePullRequestHeads read off the row: the token is minted for it, the
// attribution holds the pull request's issue to it, and the row is written under it as it is
// given, on the row stored under another spelling of it where one is, which drops the row under
// repoFull (rekeyAndDropHead). The stamp stays on that key too, since that is the row the
// batch must stop offering.
//
// broker is the reconcile's own, so a row this pass re-judges under a newer attribution rule
// records the move on both issues (UpsertPullRequestHead).
//
// Once the row is written, the pull request is judged again from the same read
// (leaveUnreadIfOvertaken), and the row is left unread where a change in Dispatch, such as a
// link, overtook the read's attribution, so the next read applies it. A refused commit read stays
// refused in this check while commits could still decide, so a provisional title or body mention
// does not force another read. Its reads wait between their tries on the Attributor's page clock
// (readGitHubPage, Attributor.WithPageWaits: the real clock NewAttributor gives it), as the
// results route that calls it needs; the reconcile's own refresh and the merge window reconcile's
// head reads wait on that reconcile's clock (refreshPullRequestHead).
//
// messages is the results read's memo of its history reads, so a merge-time refresh and a
// discovery of the same read read one pull request's history once (CommitMessageReads), and nil
// for every other caller.
func (a *Attributor) RefreshPullRequestHead(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, broker *events.Broker, messages *CommitMessageReads,
	repoFull string, number int, now time.Time,
) error {
	read, err := a.freshPullRequestHead(ctx, a.waits, messages.logger(), pool, client, broker, messages, repoFull, number, now, headReadMode{})
	if read.refusal != nil {
		return errors.Join(read.refusal, err)
	}
	return err
}

// FreshHead is one pull request as a read of GitHub answered it a moment ago, after its row was stored.
type FreshHead struct {
	PullRequestHead
	HeadRepository        string
	Locked                bool
	BaseArchived          bool
	CloseCommitReadFailed bool
	CommitReadUnanswered  bool
}

// FromFork reports whether the head is outside the pull request's own repository, including a deleted fork.
func (h FreshHead) FromFork() bool { return !headInOwnRepository(h.Repo, h.HeadRepository) }

// Callers can recognize rate limits with githubapp.AsRateLimit. Its reads wait between their
// tries on the Attributor's page clock, as RefreshPullRequestHead's do.
func (a *Attributor) FreshPullRequestHead(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, broker *events.Broker,
	repoFull string, number int, now time.Time,
) (FreshHead, bool, error) {
	read, err := a.freshPullRequestHead(ctx, a.waits, slog.Default(), pool, client, broker, nil, repoFull, number, now, headReadMode{forClose: true})
	return read.head, read.answered, err
}

func (a *Attributor) servesWindow(repo string) bool {
	return slices.ContainsFunc(a.mergeWindow, func(configured string) bool { return strings.EqualFold(configured, repo) })
}

func (a *Attributor) refreshPullRequestHead(
	ctx context.Context, waits pageClock, logger *slog.Logger, pool *store.Pool, client *githubapp.Client, broker *events.Broker,
	repoFull string, number int, now time.Time, owedRead bool,
) (attributed bool, err error) {
	read, err := a.freshPullRequestHead(ctx, waits, logger, pool, client, broker, nil, repoFull, number, now, headReadMode{owedRead: owedRead, ownPullRequest: owedRead})
	return read.answered && read.head.AttributionComplete, err
}

type headRefresh struct {
	head     FreshHead
	answered bool
	refusal  error
}

// headReadMode is how a caller reads a row. ownPullRequest marks a caller that names the
// repository's own pull request of the number (the merge window's list of the repository, a link
// to it, the close step): its read never follows the row's url to a parent's pull request keyed
// under the fork (readOwnRepository), which would answer another pull request than the one the
// caller acts on. forClose implies it, since the close step closes repoFull's own pull request.
type headReadMode struct {
	owedRead       bool
	forClose       bool
	ownPullRequest bool
}

// freshPullRequestHead drops the pull request's stored row from the read ctx carries (ReadScope)
// once its writes have ended, as upsertPullRequestHead does, since its stamp and its mark of the
// row unread write the row too.
func (a *Attributor) freshPullRequestHead(
	ctx context.Context, waits pageClock, logger *slog.Logger, pool *store.Pool, client *githubapp.Client, broker *events.Broker,
	messages *CommitMessageReads, repoFull string, number int, now time.Time, mode headReadMode,
) (headRefresh, error) {
	defer readScopeOf(ctx).forgetStoredHistory(repoFull, number)
	read, stamp, err := a.readPullRequestHead(ctx, waits, logger, pool, client, messages, HeadAnswers{}, repoFull, number, now, mode.forClose, mode.forClose || mode.ownPullRequest)
	if stamp {
		refused := errors.Join(read.refusal, err)
		if !mode.owedRead && a.servesWindow(repoFull) {
			return headRefresh{refusal: read.refusal}, errors.Join(err, stampRefusedWindowHead(ctx, logger, pool, repoFull, number, now, refused))
		}
		return headRefresh{refusal: read.refusal}, errors.Join(err, MarkPullRequestHeadChecked(ctx, logger, pool, repoFull, number, now, refused))
	}
	if err != nil {
		return headRefresh{}, err
	}
	head := &read.head
	head.windowAttributionPending = !mode.owedRead && head.State == "open" && !head.AttributionComplete &&
		a.servesWindow(head.Repo)
	if err := UpsertPullRequestHead(ctx, pool, broker, *head); err != nil {
		return headRefresh{}, err
	}
	if err := a.leaveUnreadIfOvertaken(ctx, pool, &read); err != nil {
		return headRefresh{}, err
	}
	return headRefresh{
		head: FreshHead{
			PullRequestHead:       *head,
			HeadRepository:        read.headRepo,
			Locked:                read.locked,
			BaseArchived:          read.baseArchived,
			CloseCommitReadFailed: read.closeCommitReadErr != nil,
			CommitReadUnanswered: read.commitReadUnanswered ||
				(read.closeCommitReadErr != nil && !commitReadRefusedForGood(read.closeCommitReadErr)),
		},
		answered: true,
	}, nil
}

type headRead struct {
	head                 PullRequestHead
	refusal              error
	facts                attributionFacts
	headRepo             string
	commitReadRefused    bool
	commitReadUnanswered bool
	closeCommitReadErr   error
	locked               bool
	baseArchived         bool
}

func (a *Attributor) readPullRequestHead(
	ctx context.Context, waits pageClock, logger *slog.Logger, pool *store.Pool, client *githubapp.Client,
	messages *CommitMessageReads, answers HeadAnswers, repoFull string, number int, now time.Time, forClose, ownPullRequest bool,
) (headRead, bool, error) {
	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return headRead{}, true, err
	}
	stored, err := storedHeadOf(ctx, pool, repoFull, number, answers)
	if err != nil {
		return headRead{}, false, err
	}
	// The token is the row key's installation; where the App has none there, or a suspended one,
	// the installation of the head repository the row records where that is another repository (a
	// parent's pull request read through the fork).
	tokenOwner, tokenRepo := owner, repo
	if _, err := mintToken(ctx, client, tokenOwner, tokenRepo); err != nil {
		fallback := stored.name != "" && !strings.EqualFold(stored.name, repoFull) &&
			(RepositoryUnreadable(err) || errors.Is(err, githubapp.ErrInstallationSuspended))
		if fallback {
			if tokenOwner, tokenRepo, err = refs.SplitGitHubRepo(stored.name); err != nil {
				return headRead{}, true, err
			}
			_, err = mintToken(ctx, client, tokenOwner, tokenRepo)
		}
		if err != nil {
			if RepositoryUnreadable(err) {
				return headRead{refusal: err}, true, nil
			}
			return headRead{}, false, fmt.Errorf("mint installation token for %s PR #%d: %w", repoFull, number, err)
		}
	}
	token := func() (string, error) { return mintToken(ctx, client, tokenOwner, tokenRepo) }
	commitsRepo, commitsToken := repoFull, token
	var payload pullRequestPayload
	// A caller that acts on repoFull's own pull request of the number (the close step closes it,
	// the merge window repairs it: headReadMode.ownPullRequest) must read that pull request, never
	// the parent's the row's url may name.
	if stored.own != "" && stored.readVia == "" && !ownPullRequest {
		own, ownPayload, ownToken, err := a.readOwnRepository(ctx, waits, client, repoFull, stored.own, number)
		if err != nil {
			return headRead{}, false, err
		}
		if own != "" {
			payload, commitsRepo = ownPayload, own
			commitsToken = func() (string, error) { return ownToken, nil }
		}
	}
	if commitsRepo == repoFull {
		if payload, _, err = messages.pullRequest(ctx, waits, client, token, owner, repo, number); err != nil {
			if PullRequestRefused(err) {
				return headRead{refusal: err}, true, nil
			}
			return headRead{}, false, err
		}
	}
	read := payloadRead(repoFull, stored, payload, nil, messages == nil, messages == nil, logger)
	read.commitsRepo, read.token = commitsRepo, commitsToken
	attributed, err := a.attributeHead(ctx, waits, logger, pool, client, read.token, messages, read.facts, read.headRepo, read.commitsRepo, payload.Number, read.history)
	if attributed, err = read.finished(attributed, err); err != nil {
		return headRead{}, false, err
	}
	// A close a title alone credits needs a read of the pull request's commits. The row stores the
	// whole history that read gives, and where a later such read fails, a proven whole read stored
	// at this head and base branch under this rule stands in for it, as for a failed history read
	// (headStandIn).
	var closeCommitReadErr error
	if forClose && attributed.ownHead && attributed.named && attributed.rank == rankSingleTitle {
		var messagesRead []string
		messagesRead, closeCommitReadErr = a.readHistory(ctx, waits, client, token, messages, owner, repo, number, read.history)
		if limited, ok := githubapp.AsRateLimit(closeCommitReadErr); ok {
			return headRead{}, false, limited
		}
		if closeCommitReadErr == nil {
			attributed.messages = messagesRead
		}
		if closeCommitReadErr != nil {
			stored, err := storedHistoryKeys(ctx, pool, repoFull, []int32{int32(number)}, answers)
			if err != nil {
				return headRead{}, false, err
			}
			if stored[number].keysFor(payload) != nil {
				closeCommitReadErr = nil
			} else {
				githubreads.NoteFailuref(ctx, "read commits before closing %s PR #%d: %w", repoFull, number, closeCommitReadErr)
			}
		}
	}
	facts, headRepo := read.facts, read.headRepo
	if attributed.commitReadRefused {
		stand := &headStandIn{attributor: a, facts: facts, headRepo: headRepo, repo: repoFull}
		if err := stand.judge(ctx, pool, answers, payload.Number, payload.Base.Ref, payload.Head.SHA); err != nil {
			return headRead{}, false, err
		}
		if stand.keys != nil {
			attributed, facts.historyKeys = stand.judged, stand.keys
		}
	}
	// A history read that failed is judged from the stored keys where they stand in (headStandIn),
	// which leaves the commit read neither refused nor unanswered, and the recheck
	// (leaveUnreadIfOvertaken) judges with those keys, which facts carry.
	facts.CommitMessages = attributed.messages
	head := read.identified(headRow(repoFull, "", payload, attributed, &now, ReadIDOf(ctx), now), attributed.guarded)
	if head.identity != nil {
		head.identity.judge = &headAttributionCheck{attributor: a, facts: facts, headRepo: headRepo}
	}
	// An unanswered history leaves the row unread, so a pass reads it again: the head refresh a row
	// with no read_via, the parent pull requests step a merged parent row. An open parent row stays
	// stamped, since that step reads it again a period on whatever its read left.
	if attributed.commitReadUnanswered && (stored.readVia == "" || head.State == "merged") {
		head.CheckedAt = nil
	}
	if head.State == "open" && a.readsMergeBotClaims(repoFull) {
		head.windowClaimKey, head.windowClaimRead = dispatchClaimKey(payload.Body), true
		head.windowClaimInRepo = headInOwnRepository(repoFull, headRepositoryOf(payload, repoFull))
	}
	return headRead{
		head:                 head,
		facts:                facts,
		headRepo:             headRepo,
		locked:               payload.Locked,
		baseArchived:         payload.Base.Repo.Archived,
		commitReadRefused:    attributed.commitReadRefused,
		commitReadUnanswered: attributed.commitReadUnanswered,
		closeCommitReadErr:   closeCommitReadErr,
	}, false, nil
}

// readOwnRepository reads a parent's pull request a fork's commit read keyed under the fork
// (repoFull), where the App is installed on the parent (readThroughRowKey), from own, the
// repository the row's url names (storedHeadOf), with that repository's installation token:
// the fork's pull request of the same number is another pull request. It answers own, the pull
// request and the token, or "" where the App cannot read own, or own's pull request of the number
// is not one of another repository whose head lives in repoFull (crossRepositoryBase: a fork's
// rename or a transfer names another head repository; a parent's rename keeps the head in
// repoFull and is read). The refresh then reads repoFull as for any other row. A rate limit, or a
// read that failed, is answered as the error.
func (a *Attributor) readOwnRepository(ctx context.Context, waits pageClock, client *githubapp.Client, repoFull, own string, number int) (string, pullRequestPayload, string, error) {
	owner, repo, err := refs.SplitGitHubRepo(own)
	if err != nil {
		return "", pullRequestPayload{}, "", nil
	}
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		if RepositoryUnreadable(err) || errors.Is(err, githubapp.ErrInstallationSuspended) {
			return "", pullRequestPayload{}, "", nil
		}
		return "", pullRequestPayload{}, "", fmt.Errorf("mint installation token for %s PR #%d, the pull request %s#%d is: %w", own, number, repoFull, number, err)
	}
	payload, err := fetchPullRequestPayload(ctx, waits, client, token, owner, repo, number)
	if err != nil {
		if errors.Is(err, ErrPullRequestNotFound) || RepositoryUnreadable(err) {
			return "", pullRequestPayload{}, "", nil
		}
		return "", pullRequestPayload{}, "", err
	}
	if crossRepositoryBase(payload, repoFull) == "" {
		return "", pullRequestPayload{}, "", nil
	}
	return own, payload, token, nil
}

// ReadPullRequestHead makes the GitHub reads RefreshPullRequestHead makes, but writes no head row.
// Its caller adds the answer to its request's HeadAnswers, and a failed history read's stand-in
// reads the stored rows as those answers lay them (headStandIn.judge). Where readPullRequestHead
// answers a stamp, it answers the row as the request reads it, stamped as the writer's stamp
// (MarkPullRequestHeadChecked) leaves it, writes the read's line through the memo's logger where
// the stamp names the read (logHeadStamp), and answers the refusal as its error. Its reads wait
// between their tries on the Attributor's page clock, and its history read goes through messages.
func (a *Attributor) ReadPullRequestHead(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads,
	repoFull string, number int, now time.Time, answers HeadAnswers,
) (CommitPulls, error) {
	read, stamp, err := a.readPullRequestHead(ctx, a.waits, messages.logger(), pool, client, messages, answers, repoFull, number, now, false, false)
	if !stamp {
		if err != nil {
			return CommitPulls{}, err
		}
		return CommitPulls{Heads: []PullRequestHead{read.head}}, nil
	}
	refused := errors.Join(read.refusal, err)
	// A row the whole-read trigger judges ends incomplete with the trigger's judgement, which names
	// no moment: this read makes no write to take one from, and a moment at the read time would read
	// as a refusal (headRefused), which the writer's, at its write's moment, does not.
	head, found, readErr := headForRefresh(ctx, pool, repoFull, number, answers)
	if readErr != nil || !found {
		return CommitPulls{}, errors.Join(refused, readErr)
	}
	head.CheckedAt = &now
	named := false
	switch cause := causeText(refused); {
	case head.stamp.judged:
		head.AttributionComplete, head.incomplete = false, EarlierRead{Cause: wholeReadJudgement}
	case cause != "" && !head.AttributionComplete:
		head.incomplete = EarlierRead{By: ReadIDOf(ctx), At: now, Cause: cause}
		named = head.incomplete.By != ""
	}
	if named {
		logHeadStamp(ctx, messages.logger(), repoFull, number, refused)
	}
	return CommitPulls{Heads: []PullRequestHead{head}, stamped: true}, refused
}

// PullRequestRefused reports whether err is GitHub's refusal of a refresh's read of a pull request
// (RefreshPullRequestHead, ReadPullRequestHead): a 404 for the pull request
// (ErrPullRequestNotFound), or a repository the App cannot read (RepositoryUnreadable).
func PullRequestRefused(err error) bool {
	return errors.Is(err, ErrPullRequestNotFound) || RepositoryUnreadable(err)
}

// RepositoryUnreadable reports whether err is the App saying it cannot read a repository: it is
// installed on none that covers it (githubapp.ErrNoInstallation), or its token is refused the
// repository or the resource (githubapp.ErrRepositoryUnreadable, a 403 or 404 that
// githubapp.RateLimit does not read as a rate limit; the pull request read makes its own 404
// ErrPullRequestNotFound instead). Both are GitHub's answer about the repository and not a read
// that failed: no retry changes either until someone gives the App the repository, while a rate
// limit, a 5xx and a transport failure are reads to make again. So the reconcile stamps the row
// read rather than warning about it and reading it again at every pass, and the results route
// counts a pull request an issue links in such a repository for nothing, as it counts one GitHub
// answers 404 for (api/results_linked.go, linkedRepositoryHolds).
func RepositoryUnreadable(err error) bool {
	return errors.Is(err, githubapp.ErrNoInstallation) || errors.Is(err, githubapp.ErrRepositoryUnreadable)
}

// ReadThroughCommitPulls teaches Dispatch the pull requests GitHub names for one commit
// (`GET /repos/{o}/{r}/commits/{sha}/pulls`) and writes each one's head row, so a result
// recorded at the head of a pull request no event has reached Dispatch for stands at it at once.
// It is its two halves in turn: ReadCommitPulls asks GitHub and answers the rows, and
// StoreCommitPulls writes them. It answers how many rows it wrote and whether any pull request
// it saw has sha as its head (atHead). A repository the App cannot read writes nothing and comes
// back as the App's own error, which each caller logs at Info and carries on from (api/results.go's
// readThroughPullRequests): the answer about that result stands as its stored rows leave it.
//
// Record-time repair calls this. A results read calls ReadCommitPulls and StoreCommitPulls in turn
// for a writer (api/results_comparison.go's readThroughHead), or ReadCommitPulls alone for a
// read-only caller, passing the answer to the rest of its own request (HeadAnswers.Add).
//
// atHead reports whether a retained pull request heads the commit. If no retained
// row heads the commit, the results reader may hold the read until a head is stored
// where it hears the events that write that head, bounded by CommitPullHeldMost.
// Otherwise it settles for CommitPullSettledFor only if it stored a row; an empty
// answer holds only for the claim's span.
// The rows written say nothing of it on their own: the row of a pull request whose head has
// moved on is written at the head it has now, not at the commit that was asked about.
//
// An attribution that fails part-way leaves the rows attributed before it written, as it always
// has, and answers its error. A write that fails stops the store and answers its error; by then
// every pull request GitHub named has been attributed, since the read comes first, so that
// failure can cost the history reads of the pull requests after the failed row, which change
// nothing stored.
//
// It reads its histories in turn, with no request's memo (ReadCommitPulls), under the history
// deadline and the GitHub deadline ctx carries where it carries them (WithHistoryDeadline,
// WithGitHubDeadline).
//
// broker is the caller's own event broker, which a row this read re-attributes records its move
// through (UpsertPullRequestHead); a caller that holds none hands over nil and the move is
// written with no event.
func (a *Attributor) ReadThroughCommitPulls(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, broker *events.Broker,
	repoFull, sha string, now time.Time,
) (written int, atHead bool, err error) {
	pulls, readErr := a.readCommitPulls(ctx, pool, client, nil, true, HeadAnswers{}, repoFull, sha, now)
	written, err = StoreCommitPulls(ctx, pool, broker, pulls, nil)
	if err == nil {
		err = readErr
	}
	return written, pulls.AtHead, err
}

// CommitPulls is what one read of GitHub found for one commit (Attributor.ReadCommitPulls), or the
// stamp of one refresh GitHub refused (Attributor.ReadPullRequestHead): the head row each pull
// request GitHub named and the read keeps would be written as, in the order GitHub named them,
// whether any pull request it keeps has the commit as its head (AtHead, readThroughRowKey), and
// whether GitHub named any pull request whose base repository is missing or differs from the
// repository read (OtherBase), even one it keeps no row for. StoreCommitPulls stores it, and
// HeadAnswers.Add lays it for the rest of its own request, whose reads of the results path lay it
// on the stored rows (Branches.ApplyCommitOnBranch among them).
type CommitPulls struct {
	Heads     []PullRequestHead
	AtHead    bool
	OtherBase bool
	stamped   bool
}

// ReadCommitPulls is the read half of ReadThroughCommitPulls, and writes no head row: it asks
// GitHub for the pull requests of one commit (`GET /repos/{o}/{r}/commits/{sha}/pulls`) and answers
// the head row each one would be written as. An attribution that fails answers the rows attributed
// before it with its error, so a writer's read still stores those.
//
// Each row is attributed through all five sources, the pull request's whole history included
// (attributeHead), where the commit keys of a stored row a whole history read proved at the pull
// request's head and base branch stand in for that history (below): attributing from fewer and
// calling it complete would let its write delete an attribution it cannot make. A row whose whole
// history could not be read is answered incomplete and with no read time instead, which keeps the
// attribution the row holds and, where the write's guard applies it, leaves the row unread
// (UpsertPullRequestHead). A complete row is stamped read at now.
//
// repoFull comes from outside — the repository the check's issue resolves to — and every row is
// keyed under it as it is given, but a parent's pull request of a repository the App is installed
// on nowhere. GitHub lists, for a fork's commit, the parent's pull request whose head is that
// commit: its head lives in repoFull and its base is the repository GitHub names as repoFull's
// parent (parentRepositoryOf), which one read of repoFull answers (GET /repos/{o}/{r}, its
// `parent`), made only where an answer has that shape. The row is keyed under the parent, as GitHub
// spells it, installed or not (F1). Where the App is not installed on the parent, ReadVia names
// repoFull, the fork whose installation reads it; where it is, the parent's own `pull_request`
// events write the row too, and the read pages the pull request's commits from the parent with the
// parent's installation token (readThroughRowKey). Either way the row's head is the fork's
// (head_repo, head_repo_id), and its credit is held to the fork by headIdentity, by its branch and
// commits alone (heldFacts); its history is read from the parent (attributePayload), and its stored
// keys from its own row (storedHeadOf, read through answers). Each such answer costs one installation lookup
// (installedForEvents), which nothing caches. A rate limit on that lookup, on the parent's token, or
// on the read of repoFull's parent, answers the rows of the pull requests before it with the limit,
// as a failed attribution does. Other lookup errors leave that pull request unstored and make the
// discovery incomplete, while the read goes on. A pull request of that shape whose base is any
// other repository is another fork's: it is stored nowhere (readThroughRowKey). The read keys every
// pull request before it attributes any. Its reads wait between their tries on the Attributor's page
// clock (readGitHubPage, Attributor.WithPageWaits).
//
// messages is the results read's memo of the history reads its attributions make
// (CommitMessageReads.read), or nil. answers is the caller's request's (HeadAnswers), which the
// read of the stored rows takes.
//
// Before it attributes the pull requests, the read reads their stored rows, in one statement for
// each repository they are keyed under, those the read ctx carries (ReadScope) does not hold
// (storedHistoryKeys): a row's keys stand in for its pull request's history read where
// storedHistory.keysFor says they do. A failure of that read, or of an attribution's read of the
// issues its candidates name, comes back as a StoreReadError.
//
// On a context that carries call slots (WithCallSlots), with a request's memo, the read reads the
// histories its pull requests need side by side: it attributes each from what GitHub answered for
// it, up to the first attribution that fails, starts the history of each whose commits can decide
// and whose stored keys do not stand in, in a goroutine of its own on a hold mark of its own
// (poolguard.ForConcurrentRead), through the request's memo, and then attributes them in GitHub's
// order, waiting for each history it needs. It never cancels a history it started, and returns
// only once every one of them has ended, on every path. Without both, it reads its histories in
// turn.
func (a *Attributor) ReadCommitPulls(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads, answers HeadAnswers, repoFull, sha string, now time.Time,
) (CommitPulls, error) {
	return a.readCommitPulls(ctx, pool, client, messages, false, answers, repoFull, sha, now)
}

// readCommitPulls is ReadCommitPulls, writer the fills option (historyOptions.fills) of each
// history read it makes with no request's memo. Its fetch of the commit's pull requests, whose
// pages the client mints a token for each, runs under the GitHub deadline ctx carries where it
// carries one (GitHubCall), the mint's own request included, and so do the reads that key each
// pull request it answers (readThroughRowKey): a results read stops waiting on GitHub at that
// deadline while it keys a parent's pull request too.
func (a *Attributor) readCommitPulls(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads, writer bool, answers HeadAnswers, repoFull, sha string, now time.Time,
) (CommitPulls, error) {
	owner, repo, token, err := repositoryRead(ctx, client, repoFull)
	if err != nil {
		return CommitPulls{}, err
	}
	fetch, done := GitHubCall(ctx)
	payloads, err := fetchCommitPullPayloads(fetch, a.waits, client, owner, repo, sha)
	err = done(err)
	if err != nil || len(payloads) == 0 {
		return CommitPulls{}, err
	}
	var pulls CommitPulls
	var parentOfRepo string
	parentRead := false
	forkParent := func(ctx context.Context) (string, error) {
		if !parentRead {
			parent, err := fetchRepositoryParent(ctx, a.waits, client, token, owner, repo)
			if err != nil {
				return "", err
			}
			parentOfRepo, parentRead = parent, true
		}
		return parentOfRepo, nil
	}
	// kept is the pull requests the read keeps a row of, in GitHub's order, and keys the key and the
	// read_via each is stored under; stopErr is a lookup's error that ends the keying there.
	var kept []pullRequestPayload
	var keys []readThroughKey
	var lookupErr, stopErr error
	for _, payload := range payloads {
		if base := payload.Base.Repo.FullName; base == "" || !strings.EqualFold(base, repoFull) {
			pulls.OtherBase = true
		}
		key, readVia, keyToken, skip, err := readThroughRowKey(ctx, client, payload, repoFull, forkParent)
		if err != nil && !skip {
			stopErr = err
			break
		}
		if err != nil && lookupErr == nil {
			lookupErr = err
		}
		if !skip {
			kept, keys = append(kept, payload), append(keys, readThroughKey{repo: key, readVia: readVia, token: keyToken})
		}
	}
	repos, numbers := storedHistoryNumbers(kept, keys)
	stored := make(map[string]map[int]storedHistory, len(repos))
	for _, keyed := range repos {
		rows, err := storedHistoryKeys(ctx, pool, keyed, numbers[keyed], answers)
		if err != nil {
			return CommitPulls{}, err
		}
		stored[keyed] = rows
	}
	reads := make([]payloadAttribution, len(kept))
	for index, payload := range kept {
		key := keys[index]
		history := stored[key.repo][payload.Number]
		reads[index] = payloadRead(key.repo, history.head, payload, history.keysFor(payload),
			messages == nil, writer, messages.logger())
		reads[index].token = tokenFor(ctx, client, repoFull)
		if keyToken := key.token; keyToken != "" {
			reads[index].token = func() (string, error) { return keyToken, nil }
		}
	}
	attribute := func(index int) (headAttributionResult, error) {
		read := reads[index]
		attributed, err := a.attributeHead(ctx, a.waits, messages.logger(), pool, client, read.token, messages,
			read.facts, read.headRepo, read.commitsRepo, kept[index].Number, read.history)
		return read.finished(attributed, err)
	}
	if messages != nil && hasCallSlots(ctx) {
		histories := a.startHistories(ctx, pool, client, messages, kept, reads)
		defer histories.started.Wait()
		attribute = histories.attribute
	}
	for index, payload := range kept {
		if payload.Head.SHA == sha {
			pulls.AtHead = true
		}
		attributed, err := attribute(index)
		if err != nil {
			return pulls, err
		}
		head := reads[index].identified(headRow(keys[index].repo, keys[index].readVia, payload, attributed, nil, ReadIDOf(ctx), now), attributed.guarded)
		if attributed.complete {
			facts := reads[index].facts
			facts.CommitMessages = attributed.messages
			head.CheckedAt = &now
			head.attributionCheck = &headAttributionCheck{attributor: a, facts: facts, headRepo: reads[index].headRepo}
		}
		pulls.Heads = append(pulls.Heads, head)
	}
	if stopErr != nil {
		return pulls, stopErr
	}
	return pulls, lookupErr
}

// readThroughKey is the key and read_via a commit read stores a pull request under, and token the
// installation token its history is paged with from the key, "" for the read's own
// (readThroughRowKey).
type readThroughKey struct {
	repo, readVia, token string
}

func storedHistoryNumbers(payloads []pullRequestPayload, keys []readThroughKey) (repos []string, numbers map[string][]int32) {
	numbers = map[string][]int32{}
	for index, payload := range payloads {
		repo := keys[index].repo
		if _, seen := numbers[repo]; !seen {
			repos = append(repos, repo)
		}
		numbers[repo] = append(numbers[repo], int32(payload.Number))
	}
	return repos, numbers
}

// sideBySideHistories is the histories one commit-pulls read started side by side
// (Attributor.startHistories): for each pull request it reached, its attribution from what GitHub
// answered for it and that attribution's error, and its history, nil where it needs none; the
// count of the goroutines still reading; and where its attributions write their lines, the request
// memo's logger (CommitMessageReads.logger).
type sideBySideHistories struct {
	ctx        context.Context
	logger     *slog.Logger
	attributor *Attributor
	pool       *store.Pool
	payloads   []pullRequestPayload
	reads      []payloadAttribution
	first      []headAttributionResult
	errs       []error
	histories  []*startedHistory
	started    sync.WaitGroup
}

// startedHistory is one history a commit-pulls read started: done is closed once messages and
// err hold its answer.
type startedHistory struct {
	done     chan struct{}
	messages []string
	err      error
}

// startHistories attributes each of payloads in GitHub's order from what GitHub answered for it
// (headAttribution), and starts the history read of each whose commits can decide and whose stored
// keys do not stand in, each in a goroutine of its own, through messages: from the repository the
// pull request is in (payloadAttribution.pullRepo), with the token of the repository its
// attribution is held to, as attributePayload reads it. It stops at the first attribution that
// fails, which ends the read.
func (a *Attributor) startHistories(ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads,
	payloads []pullRequestPayload, reads []payloadAttribution,
) *sideBySideHistories {
	s := &sideBySideHistories{
		ctx: ctx, logger: messages.logger(), attributor: a, pool: pool, payloads: payloads, reads: reads,
		first: make([]headAttributionResult, len(payloads)), errs: make([]error, len(payloads)), histories: make([]*startedHistory, len(payloads)),
	}
	for index, read := range reads {
		s.first[index], s.errs[index] = a.headAttribution(ctx, s.logger, pool, readScopeOf(ctx), read.facts, read.headRepo)
		if s.errs[index] != nil {
			break
		}
		if !s.first[index].commitMessagesCanDecide() || read.facts.historyKeys != nil {
			continue
		}
		if guarded, err := forkGuarded(ctx, pool, read.facts); err != nil || guarded {
			s.first[index].guarded, s.errs[index] = guarded, err
			if err != nil {
				break
			}
			continue
		}
		owner, repo, err := refs.SplitGitHubRepo(read.commitsRepo)
		if err != nil {
			s.first[index], s.errs[index] = headAttributionResult{source: string(sourceNone)}, err
			break
		}
		history := &startedHistory{done: make(chan struct{})}
		s.histories[index] = history
		s.started.Add(1)
		go func() {
			defer s.started.Done()
			defer close(history.done)
			readCtx, err := poolguard.ForConcurrentRead(ctx)
			if err != nil {
				history.err = err
				return
			}
			history.messages, history.err = a.readHistory(readCtx, a.waits, client, read.token, messages,
				owner, repo, payloads[index].Number, read.history)
		}()
	}
	return s
}

func (s *sideBySideHistories) attribute(index int) (headAttributionResult, error) {
	read := s.reads[index]
	attributed, err := s.first[index], s.errs[index]
	if err == nil {
		if history := s.histories[index]; history != nil {
			<-history.done
			attributed, err = s.attributor.attributeWithHistory(s.ctx, s.logger, s.pool, read.facts, read.headRepo, read.pullRepo,
				s.payloads[index].Number, attributed, history.messages, history.err)
		}
	}
	return read.finished(attributed, err)
}

// StoreCommitPulls is the store half of ReadThroughCommitPulls: it writes each head row pulls
// holds, in order, under the key its read gave it (ReadCommitPulls: the repository the read was
// asked under, as it is given, or a parent's pull request's own), on the row
// stored under another spelling of it where one is, which drops the row under that repository
// (rekeyAndDropHead). Each write records its attribution move through broker and a merge's
// branch answer with it (UpsertPullRequestHead). It stops at the first write that fails, and
// answers how many rows it took up before it: each one sent, which its write's guard applied or
// refused, or one written holds as sent already.
//
// written is the results read's memo of the rows it sent (ReadScope), nil for every other caller.
// A row whose facts, all but its read time, are the ones the read last sent for its pull request
// is not sent again: the commits a read stores name the same pull requests over and over, with
// the same facts. It still counts.
func StoreCommitPulls(ctx context.Context, pool *store.Pool, broker *events.Broker, pulls CommitPulls, written *ReadScope) (int, error) {
	count := 0
	for _, head := range pulls.Heads {
		if !written.wrote(head) {
			if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
				return count, err
			}
			written.keepWritten(head)
		}
		count++
	}
	return count, nil
}

func mergeLearnedOnBranch(answers HeadAnswers, repoFull, branch, sha string) bool {
	for _, head := range answers.merges {
		if strings.EqualFold(head.Repo, repoFull) && head.BaseRef == branch && head.MergeCommitSHA == sha {
			return true
		}
	}
	return false
}

// recordPullRequestHead's history read runs under the writer's historyBound, where it sets one:
// the intake's is a deadline of its own inside the handler's (intakeTuning.historyTimeout), so the
// head write keeps its time.
func (w pullRequestWriter) recordPullRequestHead(ctx context.Context, payload map[string]string, number int) ([]string, error) {
	repoFull := payload["repo"]
	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return nil, err
	}
	if written, err := effectClaimed(ctx, w.pool, effectPullRequestHead); err != nil {
		return nil, markHeadNotStored(fmt.Errorf("read whether the delivery wrote the head of %s#%d: %w", repoFull, number, err))
	} else if written {
		return nil, nil
	}
	stored, err := storedHeadOf(ctx, w.pool, repoFull, number, HeadAnswers{})
	if err != nil {
		return nil, markHeadNotStored(err)
	}
	in := identityIn{rowKey: repoFull, pullRepo: repoFull, headName: payload["head_repo"], stored: stored, source: identityEvent}
	in.headID, _ = strconv.ParseInt(payload["head_repo_id"], 10, 64)
	out := headIdentity(in)
	facts := heldFacts(attributionFacts{
		Repo: repoFull, URL: payload["url"], Title: payload["title"], Body: payload["body"],
		HeadRef: payload["head_ref"],
	}, out)
	headRepo := out.heldRepository(in.headName)
	attributed := headAttributionResult{source: string(sourceNone)}
	// A head headIdentity cannot tell is incomplete; another repository's credits nobody; a cut
	// body matters only at a base head, since a fork's title and body are no source (F2).
	switch {
	case out.answer == identityUnknown && in.headName == "":
		attributed.incompleteErr = errNoHeadRepository
	case out.answer == identityUnknown:
		attributed.incompleteErr = errHeadUnknown
	case out.answer == identityOther:
		attributed.complete = true
	case payload["body_truncated"] == "true" && !out.fork:
		attributed.incompleteErr = errEnvelopeBodyCut
	default:
		var commitReads *CommitMessageReads
		if w.headCommits != nil {
			commitReads = w.headCommits.commitReads(repoFull, number, payload)
		}
		history := historyOptions{head: payload["head_sha"], fills: true, logger: w.log, bound: w.historyBound}
		attributed, err = w.attributor.attributeHead(ctx, w.clock, w.log, w.pool, w.github,
			func() (string, error) { return w.github.RepositoryToken(ctx, owner, repo) },
			commitReads, facts, headRepo, repoFull, number, history)
		if limited, ok := githubapp.AsRateLimit(err); ok {
			w.log.Warn("dispatch delivery: a pull request head is written without its commit messages: rate limit",
				"repo", repoFull, "number", number, "error", limited)
			attributed, err = headAttributionResult{source: string(sourceNone), commitReadRefused: true, incompleteErr: err}, nil
		}
		if err != nil {
			return nil, markHeadNotStored(err)
		}
		if attributed.commitReadRefused {
			stand := &headStandIn{attributor: w.attributor, facts: facts, headRepo: headRepo, repo: repoFull}
			if err := stand.judge(ctx, w.pool, HeadAnswers{}, number, payload["base_ref"], payload["head_sha"]); err != nil {
				return nil, markHeadNotStored(err)
			}
			if stand.keys != nil {
				attributed, facts.historyKeys = stand.judged, stand.keys
			}
		}
		if w.headCommits != nil && attributed.messages != nil && payload["head_sha"] != "" {
			w.headCommits.keep(repoFull, number, payload["head_sha"], payload["base_ref"], attributed.messages)
		}
	}
	state, stated := envelopeHeadState(payload)
	var checkedAt *time.Time
	if attributed.complete && stated {
		now := time.Now()
		checkedAt = &now
	}
	var check *headAttributionCheck
	if attributed.complete {
		facts.CommitMessages = attributed.messages
		check = &headAttributionCheck{attributor: w.attributor, facts: facts, headRepo: headRepo}
	}
	before, reopened := envelopeHeadMove(payload)
	var claim string
	claimRead := state == "open" && payload["body_truncated"] != "true" && in.headName != "" && w.attributor.readsMergeBotClaims(repoFull)
	if claimRead {
		claim = dispatchClaimKey(payload["body"])
	}
	head := PullRequestHead{
		Repo: repoFull, Number: number, HeadSHA: payload["head_sha"], HeadRef: payload["head_ref"],
		BaseRef: payload["base_ref"], State: state,
		IssueKey: attributed.issueKey, AttributionSource: attributed.source, AttributionReason: attributed.reason,
		AttributionComplete: attributed.complete, Title: payload["title"], URL: payload["url"],
		EventAt: envelopeEventTime(payload["updated_at"], receivedAt(ctx)), CheckedAt: checkedAt,
		MergeCommitSHA: payload["merge_commit_sha"], MergedAt: envelopeTime(payload["merged_at"]),
		FromEvent: true, Before: before, Reopened: reopened, attributionCheck: check,
		windowClaimKey: claim, windowClaimRead: claimRead, windowClaimInRepo: headInOwnRepository(repoFull, in.headName),
		incomplete: attributed.incompleteRead(ReadIDOf(ctx), time.Now()),
	}
	head = head.identifiedBy(in, out, attributed.guarded)
	head.historyKeys, head.historyDecided = attributed.history()
	written, err := upsertPullRequestHead(ctx, w.pool, w.events, head)
	if err != nil {
		return attributed.messages, err
	}
	// A cut body and a missing head repository leave the attribution incomplete with no read of
	// GitHub's that writes a line of its own, as a failed history read does (attributeWithHistory).
	// The stamp names the read only where the write applied and ctx named the delivery.
	cutOrHeadless := errors.Is(attributed.incompleteErr, errEnvelopeBodyCut) || errors.Is(attributed.incompleteErr, errNoHeadRepository) ||
		errors.Is(attributed.incompleteErr, errHeadUnknown)
	if written.applied && head.incomplete.By != "" && cutOrHeadless {
		logHeadStamp(ctx, w.log, repoFull, number, attributed.incompleteErr)
	}
	return attributed.messages, nil
}

func envelopeTime(value string) *time.Time {
	if value == "" {
		return nil
	}
	at, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return nil
	}
	return &at
}

const envelopeClockLead = 5 * time.Minute

func envelopeEventTime(value string, received time.Time) *time.Time {
	at := envelopeTime(value)
	if at != nil && at.After(received.Add(envelopeClockLead)) {
		return &received
	}
	return at
}

type receivedAtKey struct{}

func withReceivedAt(ctx context.Context, at time.Time) context.Context {
	if at.IsZero() {
		return ctx
	}
	return context.WithValue(ctx, receivedAtKey{}, at)
}

func receivedAt(ctx context.Context) time.Time {
	if at, ok := ctx.Value(receivedAtKey{}).(time.Time); ok {
		return at
	}
	return time.Now()
}
