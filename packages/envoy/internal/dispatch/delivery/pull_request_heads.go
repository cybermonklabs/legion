package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

//carry:part stored_heads.go

//carry:part head_attribution.go

//carry:part stored_heads.go

const storeWindowClaim = `
	with written as (
		insert into merge_bot_pull_request_claims as claim (
			repo, number, head_sha, updated_at, body_issue_key, head_in_repo,
			verified_pull_repository_id, verified_pull_request_id)
		select h.repo, h.number, h.head_sha, h.event_at, $3, $4,
			case when $8::bigint > 0 and $9::bigint > 0 then $8::bigint end,
			case when $8::bigint > 0 and $9::bigint > 0 then $9::bigint end
		from pull_request_heads h where h.repo = $1 and h.number = $2 and h.state = 'open'
			and h.head_sha = $5 and h.event_at is not distinct from $6::timestamptz
		on conflict (repo, number) do update set
			(head_sha, updated_at, body_issue_key, head_in_repo, verified_pull_repository_id, verified_pull_request_id) =
			(excluded.head_sha, excluded.updated_at, excluded.body_issue_key, excluded.head_in_repo,
			 excluded.verified_pull_repository_id, excluded.verified_pull_request_id)
		where (claim.head_sha, claim.updated_at, claim.body_issue_key, claim.head_in_repo,
		       claim.verified_pull_repository_id, claim.verified_pull_request_id) is distinct from
			(excluded.head_sha, excluded.updated_at, excluded.body_issue_key, excluded.head_in_repo,
			 excluded.verified_pull_repository_id, excluded.verified_pull_request_id)
		returning 1
	)
	select pg_notify($7, '') from written`

//carry:part stored_heads.go

//carry:part head_events.go

// UpsertPullRequestHead writes one pull request's head row. An event older than the one the row
// already holds changes nothing: GitHub redelivers and the reconcile reads concurrently, so the
// row keeps the newest `updated_at` either has seen rather than whichever write landed last.
// Every writer carries one — the envelope its own, the reconcile and the read-through the
// pull request's `updated_at` as GitHub answered it — so a write with no event time is only one
// whose envelope carried none; it always applies, as does one landing on a row that has none.
//
// Only a write that read every attribution source may replace the row's issue
// (AttributionComplete); an incomplete one leaves issue_key and attribution_source exactly as
// they stand, unless GitHub's ids show that the row's issue is another pull request's, one that had
// the same repository name and number: then the write clears it. Three writes are incomplete: one
// whose envelope named no head repository and does not say GitHub named it null, which cannot tell
// a branch of this repository from a fork's and so attributes nobody; one whose commit-message read failed or ran past its part of the message's
// deadline, which for an envelope includes a rate limit (recordPullRequestHead) and for the
// reconcile's refresh does not, since a rate limit stops its batch and writes nothing
// (attributeHead); and an envelope of a head of this repository whose body the listener cut and
// that carries no inputs of the whole body of this build's parser (`body_inputs`, which an older
// listener sends none of), which attributes nothing (recordPullRequestHead). Each saw less of the
// pull request than the read that stored the row's issue may have, so it never replaces that
// issue, and the issue's results at its head keep their basis until a full read decides. An
// incomplete write never carries an issue of its own, so keeping the stored pair costs it nothing.
// A write that did read every source and found nobody is complete, and clears: GitHub's answer is
// the whole truth about the row. So is a cut envelope of a fork's head: such a head attributes
// nobody whatever its body says (headAttribution), so the cut hides no source from it; and so is
// an envelope whose head repository GitHub named null (`head_repo_deleted`), a deleted fork's head,
// cut or not, which a read of GitHub holds complete and crediting nobody too (attributePayload);
// both writers store such a pull request's merge-bot claim as no claim, of a head outside the
// repository. An envelope that carries the inputs of its whole body is attributed as one that
// carries the body, from those inputs (attributionFacts.body).
//
// A write that read the commit messages stores the keys they name with the head and base it read
// them at (storeCommitKeys) and attributiontext.Version, where it applies and the row stands at that head
// and base. The messages are that head's: a merged pull request's own list, a list whose commits
// all came from the first page and whose last commit is the head, or else GitHub's comparison
// of the base and the head (commitHead.proves, CommitMessageReads.readAt). A later envelope of
// that head and base is attributed from them and reads no commit list (storedCommitKeys). The keys
// name the head they were read at, so a write that moves the head leaves them standing, and they
// answer no other head.
//
// A complete write, one that read every source its issue can come from and stamps the row read,
// stores the digest of the inputs other than the commits (read_inputs_digest, readInputsDigest).
// A write that is not complete stores none, a commit list GitHub refused for good included, so
// every later event of that head reads the commit list again rather than keeping an issue decided
// without it: such a row owes the merge window nothing (refusalStands), and its event is its
// reader. An envelope whose commits can decide its issue, whose head and base hold no stored keys,
// and whose inputs the row's complete read stands for (keptHeadRead)
// reads no commit list and keeps that read: under the row's lock the write keeps the row's issue,
// source, completeness, read time and rule, and where the row no longer stands for it, a link
// change having left it unread or another write having moved it, the write is incomplete and
// unread instead.
//
// The row stores the write's completeness (attribution_complete) under the guard every other
// column is written under, by headLaidRules' rule, which a read-only caller's laying of its
// request's answers shares: a complete write stores true, and an incomplete one false beside the
// issue it keeps, so a reader can tell an issue a full read decided from one an incomplete write
// left standing (HeadStoredAt). A write the guard refuses leaves it as it is, and so does a stamp
// of checked_at alone (MarkPullRequestHeadChecked, and a read-only caller's stamp, which carries
// the completeness the row it stamps holds: ReadPullRequestHead). A row stored before the column
// reads true (migration 20261209140658).
//
// read_via is the repository a parent's pull request was learned through (PullRequestHead.ReadVia,
// ReadCommitPulls): a write that names one stores it, a write that names none keeps the row's, and
// an event's copy of the pull request clears it, since an event of the row's own repository reaches
// Dispatch only once the App is installed on it, by headLaidRules' rule, which a read-only caller's
// laying shares. Every refresh of such a row reads it first (pullRequestReadVia), mints its token
// for that repository and holds its attribution to it, so the refresh keeps the issue the
// read-through gave the row (readPullRequestHead), and its write names none, so an event that
// cleared it during the read stands.
//
// Every write replaces the row's read time with its own: checked_at becomes the time of the read
// the write carries, and none where it carries none. A row with none is unread, and the reconcile
// reads it at its next pass, an open row and a merged one alike, whatever its issue
// (StalePullRequestHeads); no pass reads a row a read has stamped. This is the one list of
// what leaves a row unread, and every other passage cites this function:
//
//   - a write that carries no read: an envelope or a read-through that did not read every
//     attribution source (AttributionComplete above), a refresh whose commit list GitHub failed
//     to return now (readPullRequestHead) but a parent's pull request's, which the timer reads
//     again an hour on (PullRequestHead.owesRead), and an envelope that does not say the pull
//     request's state (envelopeHeadState);
//   - an event's copy no newer than the row that conflicts on state, head, base branch, or an
//     observed base commit, or that changes the issue which a complete copy gave the row: copies with
//     the same event time cannot be ordered (headLaidRules);
//   - a read of GitHub in the row's own second whose head or state differs from the row's, unless
//     it says merged: it may have been answered before the event the row holds (headReadConflict);
//   - an issue write that adds or removes a link to the pull request's URL, which no GitHub event
//     reports (LeaveLinkedHeadsUnread);
//   - a branch push that says an open pull request may have closed or merged without its
//     closed event reaching Dispatch (LeaveClosedHeadsUnread);
//   - an event or refresh whose attribution a change of what it reads from Dispatch, a link most
//     often, overtook before its write (the write judges the pull request again in its own
//     transaction).
//
// The last three are marks: each takes the next number of the sequence pull_request_unread_marks as
// the row's unread_marks, on a row that is unread already too. A read of GitHub takes the
// sequence's newest number before it asks (unreadMarksMade), and its write leaves unread a row that
// holds a higher one (headLaidRules), as its stamp does (MarkPullRequestHeadChecked): GitHub can
// have answered before the change that the mark tells of. An event takes no number, and a mark holds
// it back only where it says open and the row is still unread: it can be an edit from before a merge
// whose closed event never comes, and the read that the mark causes is then all that learns of the
// merge. A write that a mark holds back owes the merge window a read of the pull request, since the
// window judges no unread row and a link's mark often lands during the window's own read of the
// link. Where a fork's row moves onto its parent's, the mark of the dropped row goes to the row
// that stays (rekeyAndDropHead).
//
// The reconcile's refresh (RefreshPullRequestHead) stamps every other read it makes, one whose
// commit list GitHub refused for good included (a status that is no outage, a page past
// commitPageLimit, a page that does not decode, a repository the App cannot read:
// commitReadRefusedForGood): such a row keeps the issue it holds, under the rule of a row that
// holds it, and does not come back every pass. A commit list GitHub failed to return now (any
// failure but those, such as an outage status, a timeout or a broken connection) leaves the row
// incomplete and unread instead, keeping its issue and its rule, so the next pass reads it again,
// as the intake leaves an envelope's row it could not complete (readPullRequestHead).
// An event's copy no newer than the row that agrees with its state, its head and its issue keeps
// the row's read time, complete or not. One that read every source also leaves the row the lower of
// the two rules, so that a pull request which the copy left waiting for an id is read again.
// Keeping an earlier read's time over a write that carried none instead kept that read's issue, or
// a state an envelope only guessed, on the row for good, since nothing offered it again. No write
// un-merges a merged row (headWriteKeepsMerge).
//
// attribution_rule follows checked_at, and it is the bound of the reconcile's rule arm: a write
// carrying no read time leaves the stored rule alone, while a refresh that did read GitHub ends
// the row's offer to the current rule whether or not it could attribute it. Where GitHub failed to
// return the commit list now, the refresh carries no read time and keeps the stored rule, but for
// a parent's pull request, whose refresh stores the read it owes (readPullRequestHead). The rule
// written is AttributionRuleVersion, or one of the two rules of a row that waits for a GitHub
// repository id or owes a read (PullRequestHead.attributionRules), as the issue that the row ends
// with asks. A write that did not read every source leaves the row's issue, so only the statement
// knows it. The rule is bound here, and no caller outside this package sets it, so no writer can
// leave a row claiming a rule that never judged it. An insert writes it outright: a row this build
// has just made was judged by this build's rule. A test that needs a row of an older rule sets
// attribution_rule itself, with one update.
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
// (reconcilePullRequestHeads); the write of a result logs it and goes on (issues'
// Server.readThroughPullRequests). Both statements are `on conflict … do update`, so a write made
// again writes the same pair and costs nothing.
//
// A write with a delivery id in ctx (deliveryIDOf: the intake's) claims its effect (claimEffect,
// effectPullRequestHead) in the same transaction, before it writes anything, so a delivery seen
// again writes nothing: not the head, its event, its branch commit, its lifetime or its former
// head, and so none of the check-state marks those rows' triggers make. A failed write records no
// claim, so its redelivery writes it all.
//
// broker is what the attribution's own events are appended through, and it may be nil: a nil
// broker writes the row and appends nothing, so a caller that holds none hands over nothing
// else. The two writers that hold one hand it over — the `pull_request` envelope the intake's
// (recordPullRequestHead) and the reconcile's refresh the reconcile's (RefreshPullRequestHead)
// — so every move either of them makes is recorded, and so do the read-throughs of a results read
// (checkkit's ComparisonReader.readThroughHead) and of a result's write (issues'
// Server.readThroughPullRequests). A test is the caller that passes nil.
//
// The events are appended only where this write may replace the row's issue (AttributionComplete
// above), and only where it did: the row's issue is read under its own lock before the write, and
// the two are compared after it. A pull request without a head row is credited to the issue of its
// delivery row, also where no read had that row's attribution inputs, since nothing else holds the
// issue then (attributionBefore). The write first inserts a row with that issue, dated before every
// event, so that its own event counts as newer than what stood before it. An incomplete write
// cannot move an attribution, a write the event-time guard refused changed no row, and a write that
// stores the issue the row already held moved nothing — none of the three appends anything.
//
// The row's triggers also write rows an issue's own write touches under its owner lock, so a
// write that moves the issue and records the move through its broker takes the owners of both issues
// before any head or dependent row lock. Otherwise the head write could hold the owed link read
// while the issue write held the owner lock, each waiting for the other. A write that keeps the
// issue takes none for it, which is safe only while nothing after it in its transaction takes one. The
// plan's binding (RecordObservedTaskPullHead) names no issue: it takes the owner of the stored one
// only where GitHub's id shows another pull request than the one credited to that issue. Every writer
// of a row's issue takes the pull request's advisory lock, so the row's reread rejects only an
// issue changed outside that protocol, whose owner this write did not lock.
//
// An applied upsert batches its commit-key and read-input metadata, any claim of the attribution's
// effect, the event appends and the unpark of the owed link read. A complete one then writes the
// head row's issue to the pull request's delivery row (followHeadIssue) in a statement of its own.
//
// An event, a refresh or a results read-through also supplies the attribution inputs it read. After
// taking the row lock, the write checks those inputs against Dispatch again, with no GitHub call. A
// changed answer cannot replace the row's issue: it leaves the row unread and owes only this
// pull request a new link read, in the same commit. Thus an older write cannot overwrite a link
// refresh that completed while its attribution waited. A link that commits after this check
// owes its own read; that read cannot publish its head row until this write releases the lock.
// The issue-link API still takes no head-row lock in its transaction.
//
// A pull request has one row whatever the spelling of its repository (the unique index
// pull_request_heads_one_row, the conflict target of each insert): a write under `acme/widgets`
// lands on the row stored as `Acme/Widgets`, which keeps its spelling. The write reads that spelling
// first (readStoredCredit), since some of its statements find the row by its exact key, as those of
// writeHeadLifetime do.
//
// The write also keeps the pull request's current open lifetime and the heads that lifetime's
// pushes replaced (pull_request_former_heads), in the same transaction (writeHeadLifetime):
// closed_at and opened_at bound the lifetime, and a push belongs to it only when its event time
// is strictly after the later of the two. GitHub's updated_at counts whole seconds, so a push of
// the very second a pull request closed or reopened cannot be told from one before it without a
// read of GitHub, and the strict rule records no former head for it in any order of arrival: its
// head stays the open head, and a push one second later keeps its former head. A head the
// delivery reconcile or a read-through learns, which carry no `before`, records no former head.
// A merge ends settlement at those heads but keeps them as sources for carried passes.
//
// After an error nothing of the row, the seed and the events was written, and the caller may write
// all three again. One that is duty.ErrFenced too
// ended ctx, whose lease's generation has moved past its holder's, and only a later pass can write.
func UpsertPullRequestHead(ctx context.Context, pool *store.Pool, broker *events.Broker, head PullRequestHead) error {
	_, err := upsertPullRequestHead(ctx, pool, broker, head)
	return err
}

func upsertPullRequestHead(ctx context.Context, pool *store.Pool, broker *events.Broker, head PullRequestHead) (headWritten, error) {
	var claimed bool
	var written headWritten
	err := retryFinalizationOwners(ctx, func(ahead []store.Owner) error {
		var prepared headPreparation
		return pool.InBackground(ctx, store.BackgroundStep{
			Name: "pull-request-heads", Subject: store.PullRequestHeadLockArg(head.Repo, head.Number),
			Options: pgx.TxOptions{IsoLevel: pgx.ReadCommitted},
			Opening: func(ctx context.Context, tx pgx.Tx, _ int) (err error) {
				if err := duty.CheckFence(ctx, tx); err != nil {
					return err
				}
				if claimed, err = claimEffect(ctx, tx, head.deliveryEffect()); err != nil || !claimed {
					return err
				}
				return store.AsOwner(ctx, tx, store.OwnerStoresPullRequestHeads, func(tx pgx.Tx) (err error) {
					prepared, err = lockPreparedHead(ctx, tx, broker, head, ahead)
					return err
				})
			},
			Work: func(ctx context.Context, tx pgx.Tx) error {
				if !claimed {
					return tx.Rollback(ctx)
				}
				return store.AsOwner(ctx, tx, store.OwnerStoresPullRequestHeads, func(tx pgx.Tx) (err error) {
					written, err = writePreparedHead(ctx, tx, broker, prepared)
					return err
				})
			},
		})
	})
	if err != nil {
		return headWritten{}, fmt.Errorf("store the head of %s#%d: %w", head.Repo, head.Number, err)
	}
	committed := broker.CommitReturned()
	if !claimed {
		return headWritten{}, nil
	}
	if written.applied {
		projectionCommitted(ctx, projectionHead, time.Now())
	}
	broker.PublishAt(committed, written.moved...)
	return written, nil
}

type headWritten struct {
	repo      string
	applied   bool
	moved     []model.Event
	overtaken bool
	refused   bool
}

type headPreparation struct {
	settled  *headWritten
	head     PullRequestHead
	clears   bool
	credited *string
	owners   []store.Owner
	left     *string
	stored   bool
	wasOpen  bool
}

func prepareHead(ctx context.Context, tx pgx.Tx, broker *events.Broker, head PullRequestHead) (headPreparation, error) {
	credit, err := readStoredCredit(ctx, tx, head.Repo, head.Number, head.PullRequestID)
	if err != nil {
		return headPreparation{}, err
	}
	prepared := headPreparation{clears: credit.otherPull, credited: credit.issue}
	completes := head.completes()
	if credit.repo != "" {
		head.Repo = credit.repo
	} else if completes {
		before, err := attributionBefore(ctx, tx, head.Repo, head.Number)
		if err != nil {
			return headPreparation{}, err
		}
		prepared.credited = before.issue
	}
	if broker != nil {
		if prepared.owners, err = predictedFinalizationOwners(ctx, tx, head, credit); err != nil {
			return headPreparation{}, err
		}
		if completes && !sameText(prepared.credited, head.IssueKey) {
			prepared.owners = append(prepared.owners, issueOwners(prepared.credited, head.IssueKey)...)
		}
		if prepared.clears {
			prepared.owners = append(prepared.owners, issueOwners(credit.issue)...)
		}
	}
	prepared.head = head
	return prepared, nil
}

func upsertPullRequestHeadInTx(ctx context.Context, tx pgx.Tx, broker *events.Broker, head PullRequestHead) (headWritten, error) {
	prepared, err := lockPreparedHead(ctx, tx, broker, head, nil)
	if err != nil {
		return headWritten{}, err
	}
	return writePreparedHead(ctx, tx, broker, prepared)
}

func lockPreparedHead(ctx context.Context, tx pgx.Tx, broker *events.Broker, head PullRequestHead, ahead []store.Owner) (headPreparation, error) {
	if err := lockObservedPullHead(ctx, tx, head); err != nil {
		return headPreparation{}, err
	}
	if head.eventOnly {
		if written, err := effectClaimed(ctx, tx, effectPullRequestHead); err != nil || written {
			return headPreparation{settled: &headWritten{}}, err
		}
	}
	staleRoute, err := olderSettledTaskMergeObservation(ctx, tx, head)
	if err != nil {
		return headPreparation{}, err
	}
	if staleRoute {
		return headPreparation{settled: &headWritten{repo: head.Repo}}, nil
	}
	if err := endCommitPullReads(ctx, tx, head.Repo, head.HeadSHA); err != nil {
		return headPreparation{}, err
	}
	prepared, err := prepareHead(ctx, tx, broker, head)
	if err != nil {
		return headPreparation{}, err
	}
	prepared.owners = slices.Concat(ahead, prepared.owners)
	if err := store.LockOwners(ctx, tx, prepared.owners...); err != nil {
		return headPreparation{}, fmt.Errorf("record the attribution of %s#%d: %w", prepared.head.Repo, head.Number, err)
	}
	if head.taskBase != nil {
		current, err := head.taskBase.lock(ctx, tx, prepared.head.Repo, head.Number)
		if err != nil {
			return headPreparation{}, err
		}
		if !current {
			return headPreparation{settled: &headWritten{repo: prepared.head.Repo, overtaken: true}}, nil
		}
	}
	prepared.left, prepared.stored, prepared.wasOpen, err = headIssueBefore(ctx, tx, prepared.head.Repo, head.Number)
	return prepared, err
}

func upsertPreparedHeadInTx(ctx context.Context, tx pgx.Tx, broker *events.Broker, head PullRequestHead, held []store.Owner) (headWritten, error) {
	if err := lockHeadWrite(ctx, tx, head.Repo, head.Number); err != nil {
		return headWritten{}, err
	}
	staleRoute, err := olderSettledTaskMergeObservation(ctx, tx, head)
	if err != nil {
		return headWritten{}, err
	}
	if staleRoute {
		return headWritten{repo: head.Repo}, nil
	}
	if err := endCommitPullReads(ctx, tx, head.Repo, head.HeadSHA); err != nil {
		return headWritten{}, err
	}
	prepared, err := prepareHead(ctx, tx, broker, head)
	if err != nil {
		return headWritten{}, err
	}
	if err := requirePreparedOwners(held, prepared.owners); err != nil {
		return headWritten{}, err
	}
	prepared.owners = held
	if prepared.left, prepared.stored, prepared.wasOpen, err = headIssueBefore(ctx, tx, prepared.head.Repo, head.Number); err != nil {
		return headWritten{}, err
	}
	return writePreparedHead(ctx, tx, broker, prepared)
}

func writePreparedHead(ctx context.Context, tx pgx.Tx, broker *events.Broker, prepared headPreparation) (headWritten, error) {
	if prepared.settled != nil {
		return *prepared.settled, nil
	}
	head := prepared.head
	seedsBranch, completes := head.seedsBranch(), head.completes()
	records := broker != nil && completes
	readIssue, readSource := head.IssueKey, head.AttributionSource
	if head.keep != nil {
		kept, err := readKeptHead(ctx, tx, head.Repo, head.Number, head.HeadSHA, head.BaseRef, *head.keep)
		if err != nil {
			return headWritten{}, err
		}
		if kept != nil {
			head.IssueKey, head.AttributionSource, head.AttributionComplete, head.CheckedAt = kept.issueKey, kept.source, kept.complete, kept.checkedAt
		} else {
			head.AttributionComplete, head.CheckedAt = false, nil
		}
	}
	left, stored, wasOpen := prepared.left, prepared.stored, prepared.wasOpen
	var before creditBefore
	var err error
	if !stored {
		if before, err = attributionBefore(ctx, tx, head.Repo, head.Number); err != nil {
			return headWritten{}, err
		}
		left = before.issue
		if !head.AttributionComplete {
			head.IssueKey, head.AttributionSource = before.issue, before.source
		}
	}
	if (completes || prepared.clears) && !sameText(left, prepared.credited) {
		return headWritten{}, headIssueChanged(head.Repo, head.Number)
	}
	if err := lockUnfoundItemSources(ctx, tx, []string{head.Repo}, []int{head.Number}, head.itemSources()); err != nil {
		return headWritten{}, err
	}
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
=======
	if err := lockHeadNumber(ctx, tx, head.Repo, head.Number); err != nil {
		return headWritten{}, fmt.Errorf("lock the number of %s#%d: %w", head.Repo, head.Number, err)
	}
>>>>>>> 7d74987e09d8
	if !stored && head.attributionCheck != nil {
		credited, uncredited := head.attributionRules()
		if _, err := tx.Exec(ctx, insertHeadForAttribution,
			head.Repo, head.Number, head.HeadSHA, head.HeadRef, head.BaseRef, head.State,
			head.CheckedAt, credited, left, before.source, uncredited, head.EventAt != nil); err != nil {
			return headWritten{}, err
		}
		if left, _, _, err = headIssueBefore(ctx, tx, head.Repo, head.Number); err != nil {
			return headWritten{}, err
		}
	}
	overtaken := false
	if check := head.attributionCheck; check != nil {
		var again headAttributionResult
		if again, overtaken, err = check.judge(ctx, tx, head.Repo, head.Number, readIssue, readSource); err != nil {
			return headWritten{}, err
		}
		if overtaken {
			head.AttributionComplete, head.IssueKey = false, left
		} else {
			head.AttributionReason, head.keptForID = again.reason, again.keptForID
			head.creditableByID = head.creditableByID || again.creditableByID
		}
	}
	if head.taskBase != nil {
		if overtaken || !head.AttributionComplete || head.keptForID || head.owesRead ||
			head.IssueKey == nil || *head.IssueKey != head.taskBase.issue || head.AttributionSource != string(sourceTaskBinding) {
			return headWritten{repo: head.Repo, overtaken: true}, nil
		}
	}
	settled, applied, err := replaySettledTaskMerge(ctx, tx, head, left, overtaken)
	if err != nil {
		return headWritten{}, err
	}
	if settled {
		// The settled replay matched the stored IDs. A direct event confirms them
		// even when the replay does not need to update the head row.
		if head.FromEvent && !overtaken {
			if err := writeCommitReadMark(ctx, tx, head, true, nil); err != nil {
				return headWritten{}, err
			}
		}
		if overtaken {
			if err := oweChangedHeadReads(ctx, tx, head, true); err != nil {
				return headWritten{}, err
			}
			applied = true
		}
		written := headWritten{repo: head.Repo, applied: applied, overtaken: overtaken}
		return written, writeHeadLifetime(ctx, tx, head)
	}
	idsBefore, err := commitReadIdentityBefore(ctx, tx, head, stored)
	if err != nil {
		return headWritten{}, err
	}
	applied, marked, issue, err := upsertHeadRow(ctx, tx, head)
	if err != nil {
		return headWritten{}, err
	}
	if applied && stored && !head.AttributionComplete && left != nil && issue == nil {
		records, head.IssueKey, head.AttributionSource = broker != nil, nil, string(sourceNone)
		head.AttributionReason = "GitHub's id shows another pull request than the one credited to " + *left
	}
	written := headWritten{repo: head.Repo, applied: applied, overtaken: overtaken,
		refused: !applied && !overtaken && head.taskBase == nil}
	if head.taskBase != nil && !applied {
		return written, nil
	}
	if err := writeCommitReadMark(ctx, tx, head, applied, idsBefore); err != nil {
		return headWritten{}, err
	}
	if applied {
		if head.windowClaimRead {
			if _, err := tx.Exec(ctx, storeWindowClaim, head.Repo, head.Number, head.windowClaimKey,
				head.windowClaimInRepo, head.HeadSHA, head.EventAt, mergewindow.MergeWindowChannel,
				head.PullRepositoryID, head.PullRequestID); err != nil {
				return headWritten{}, err
			}
		}
		if head.keep == nil && overtaken {
			head.readInputs = nil
		}
		recordMove := records && !sameText(left, head.IssueKey)
		if written.moved, err = writeHeadAttributionAndLinkRead(ctx, tx, broker, head, left, true, recordMove, prepared.owners); err != nil {
			return headWritten{}, err
		}
		if !wasOpen && head.State == "open" {
			if _, err := tx.Exec(ctx, wakeReadinessRepairOfOpenedHead, head.Repo, head.Number); err != nil {
				return headWritten{}, err
			}
		}
	}
	if head.windowAttributionPending && applied {
		if _, err := tx.Exec(ctx, incompleteWindowAttribution, head.Repo, head.Number, windowLinkRetryAfter, mergewindow.MergeWindowChannel); err != nil {
			return headWritten{}, err
		}
	}
	if head.attributionCheck != nil && applied && (overtaken || marked) {
		if err := oweChangedHeadReads(ctx, tx, head, overtaken); err != nil {
			return headWritten{}, err
		}
	}
	if err := writeHeadLifetime(ctx, tx, head); err != nil {
		return headWritten{}, err
	}
	if seedsBranch {
		if err := writeBranchCommit(ctx, tx, head.Repo, head.BaseRef, head.MergeCommitSHA, true, time.Now()); err != nil {
			return headWritten{}, err
		}
	}
	if head.Reopened && head.EventAt != nil {
		if err := lockPullRequestRows(ctx, tx, PullRequestKey{Repo: head.Repo, Number: head.Number}); err != nil {
			return headWritten{}, err
		}
		if _, err := tx.Exec(ctx, `
			delete from delivery_pull_requests
			where lower(repo) = lower($1) and number = $2
				and coalesce(merge_event_at, merged_at) < $3
		`, head.Repo, head.Number, head.EventAt); err != nil {
			return headWritten{}, err
		}
	} else if applied && head.AttributionComplete {
		if _, err := tx.Exec(ctx, followHeadIssue, head.Repo, head.Number, head.IssueKey); err != nil {
			return headWritten{}, err
		}
	}
	if applied {
		if err := storeReadWords(ctx, tx, head); err != nil {
			return headWritten{}, err
		}
	}
	return written, nil
}

func (h PullRequestHead) itemSources() itemSources {
	sources := itemSources{keys: attributiontext.Keys(h.Title, strings.ToUpper(h.HeadRef))}
	if h.commitKeys != nil {
		sources.keys = slices.Concat(sources.keys, h.commitKeys.keys, h.commitKeys.trailerKeys)
	}
	if h.attributionCheck != nil {
		sources = sources.with(attributionInputsFrom(h.attributionCheck.facts))
	}
	if h.itemEvidence != nil {
		sources = sources.with(h.itemEvidence.inputs)
	}
	return sources
}

const endCommitReadMark = `delete from pull_request_commit_read_heads where repo = lower($1) and number = $2`

// commitReadIdentityBefore is the IDs of the stored row that a commit read writes, nil where it
// writes no stored row.
func commitReadIdentityBefore(ctx context.Context, tx pgx.Tx, head PullRequestHead, stored bool) (*pullIdentity, error) {
	if !head.commitRead || !stored {
		return nil, nil
	}
	var ids pullIdentity
	if err := tx.QueryRow(ctx, `select coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0)
		from pull_request_heads where repo = $1 and number = $2`, head.Repo, head.Number).Scan(&ids.repositoryID, &ids.pullID); err != nil {
		return nil, fmt.Errorf("read the IDs of %s#%d: %w", head.Repo, head.Number, err)
	}
	return &ids, nil
}

// writeCommitReadMark marks a row whose IDs a result's commit read wrote: the row it made, or the
// stored row whose IDs it changed. No launch or report takes the pull request's identity from a
// marked row, and an event of the pull request ends the mark.
func writeCommitReadMark(ctx context.Context, tx pgx.Tx, head PullRequestHead, applied bool, before *pullIdentity) error {
	var err error
	switch {
	case head.FromEvent && applied && head.PullRepositoryID > 0 && head.PullRequestID > 0:
		_, err = tx.Exec(ctx, endCommitReadMark, head.Repo, head.Number)
	case head.commitRead && applied:
		var was pullIdentity
		if before != nil {
			was = *before
		}
		_, err = tx.Exec(ctx, `insert into pull_request_commit_read_heads (repo, number)
			select lower(h.repo), h.number from pull_request_heads h
			where h.repo = $1 and h.number = $2 and ($3::boolean
				or (coalesce(h.pull_repository_id, 0), coalesce(h.pull_request_id, 0)) <> ($4::bigint, $5::bigint))
			on conflict do nothing`, head.Repo, head.Number, before == nil, was.repositoryID, was.pullID)
	}
	if err != nil {
		return fmt.Errorf("write the commit read mark of %s#%d: %w", head.Repo, head.Number, err)
	}
	return nil
}

type storedCredit struct {
	repo      string
	issue     *string
	state     string
	complete  bool
	otherPull bool
}

func readStoredCredit(ctx context.Context, tx pgx.Tx, repo string, number int, pullID int64) (storedCredit, error) {
	var credit storedCredit
	err := tx.QueryRow(ctx, `
		select h.repo, h.issue_key, h.state, h.attribution_complete,
			`+anotherPullRequest("h.pull_request_id", "$3::bigint")+`
		from pull_request_heads h
		where lower(h.repo) = lower($1) and h.number = $2
	`, repo, number, pullID).Scan(&credit.repo, &credit.issue, &credit.state, &credit.complete, &credit.otherPull)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedCredit{}, nil
	}
	if err != nil {
		return storedCredit{}, fmt.Errorf("read the spelling %s#%d is stored under: %w", repo, number, err)
	}
	return credit, nil
}

func issueOwners(issues ...*string) []store.Owner {
	owners := make([]store.Owner, 0, len(issues))
	for _, issue := range issues {
		if issue != nil {
			owners = append(owners, store.IssueOwner(*issue))
		}
	}
	return owners
}

func headIssueChanged(repo string, number int) error {
	return fmt.Errorf("the issue of %s#%d changed while the write waited for its issues' owner locks", repo, number)
}

func oweChangedHeadReads(ctx context.Context, tx pgx.Tx, head PullRequestHead, overtaken bool) error {
	if overtaken {
		if _, err := tx.Exec(ctx, leaveHeadUnread, head.Repo, head.Number); err != nil {
			return err
		}
	}
	if err := head.attributionCheck.attributor.oweWindowReads(ctx, tx, head.Repo, head.Number); err != nil {
		return err
	}
	return nil
}

//carry:part stored_heads.go

//carry:part head_attribution.go

//carry:part stored_heads.go

//carry:part head_attribution.go

//carry:part stored_heads.go

//carry:part stale_heads.go

//carry:part stored_heads.go

//carry:part attributed_heads.go

//carry:part head_answers.go

//carry:part attributed_heads.go

//carry:part stale_heads.go

//carry:part stored_heads.go

//carry:part stale_heads.go

//carry:part head_attribution.go

//carry:part stale_heads.go

//carry:part head_attribution.go

//carry:part head_refresh.go

//carry:part stored_heads.go

//carry:part head_refresh.go

//carry:part commit_pulls.go

//carry:part head_refresh.go

//carry:part commit_pulls.go

//carry:part head_answers.go

//carry:part head_events.go
