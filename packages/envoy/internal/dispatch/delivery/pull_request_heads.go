package delivery

import (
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

// A pull request's head is what a recorded check result is measured against: a `before_merge`
// result's commit is compared with the head of an open pull request, or the final head of a
// merged one, attributed to the check's own issue or linked from it in another repository
// (linkedPullRequestTerms). pull_request_heads holds that head for every pull request Dispatch
// has seen an event for, in any repository and by any author — not the merged population
// delivery_pull_requests keeps — and the issue Dispatch's own attribution picks for it
// (attribution.go): of the first of its ranked sources that names an issue, the first issue that
// resolves to the repository the pull request is in, nobody where that source names none, and
// only where the head branch is in that same repository, never a fork's (headAttribution). A
// child's pull request is attributed to the child, so it answers for the child's own checks alone
// and never for a check of an issue above it.
//
// Its writers keep it: the `pull_request` envelope (intake.go, every action); the read-through
// made for a commit that is no head Dispatch knows (ReadThroughCommitPulls, StoreCommitPulls) — by
// a recorded result, and by a writer's read of an issue's results for a `before_merge` result's
// commit, at most once every CommitPullReadStaleAfter; a writer's results read's refresh of an
// unproven head or merge of the issue it reads again (api's resolveUnproven) and of a merged row
// whose time or commit of merge it needs and the row holds none of (api's refreshMerge), through
// RefreshPullRequestHead; the reconcile's pass (reconcile.go), which reads a row only while it is
// unread, and once per rule version (ListStalePullRequestHeads, which states the pass's limits),
// and its close step (prclose), which reads a pull request it may close (FreshPullRequestHead);
// and the merge window reconcile, in the repositories it runs for, which reads a pull request an
// issue link owes it a read of, and one its own read of GitHub finds apart from its open row, or
// open with none (WindowReconcile.headRow). The walk of the stored rows
// (AttributePullRequests) moves a row's issue (below), and a link change or a branch push leaves
// a row unread (LeaveLinkedHeadsUnread, LeaveClosedHeadsUnread). UpsertPullRequestHead says which
// writes leave a row unread; no timer does. A read-only caller's read of an issue's results reads
// GitHub the same way and writes nothing: it passes GitHub's answer to the rest of its own request
// alone (ReadCommitPulls, HeadAnswers), and each of the five reads of these rows on the results
// path runs its one statement over the stored rows with that request's answers laid on
// (headsStatement).
//
// A write that moves a row from one issue to another, or gives an unattributed row an issue, or
// takes one away, appends AttributionEventType on the issue the row left and on the issue it
// reached, in the transaction that writes the row (upsertHeadRow, UpsertPullRequestHead, and the
// walk of the stored rows, AttributePullRequests): what an issue's `before_merge` results are
// measured against is the heads attributed to it, so no issue's measurement changes without a
// record of it on its own timeline. This row's issue is the pull request's issue: the delivery
// row of a merged pull request (delivery_pull_requests.issue_key) is its copy, which each of
// those writes writes in the same transaction (followHeadIssue, AttributePullRequests). Until a
// pull request has a head row, the first of its delivery rows by the repository's byte order
// (ownerRowJoin) is its record, whose moves the walk appends, and the first head row's move is
// from that row's issue (attributionBefore).

// PullRequestHead is one pull request's current head, as pull_request_heads stores it, and the
// one shape every writer of that row fills in (UpsertPullRequestHead).
type PullRequestHead struct {
	Repo              string
	Number            int
	HeadSHA           string
	HeadRef           string
	BaseRef           string
	State             string
	IssueKey          *string
	AttributionSource string
	AttributionReason string
	// AttributionComplete is whether IssueKey, AttributionSource and AttributionReason come from
	// a read of every source that can decide this pull request, which is what lets the write
	// replace the attribution the row holds. Only the attribution can answer it (attributeHead,
	// headStandIn, and recordPullRequestHead for an envelope whose body was cut), so the
	// zero value is the careful one: a writer that does not set it deletes nobody's issue. The row
	// stores it as attribution_complete (UpsertPullRequestHead).
	AttributionComplete bool
	Title               string
	URL                 string
	EventAt             *time.Time
	CheckedAt           *time.Time
	// MergeCommitSHA is the commit GitHub made when this pull request merged, and MergedAt the
	// time it merged. Each is set only for a merged pull request, and only by a writer that read
	// it; one that did not read it leaves it empty, which keeps what the row holds
	// (upsertHeadRow). The row stores both (merge_commit_sha, merged_at), which is how a read
	// names the merge of the work and orders two merges by when each merged (MergeOfIssue), and
	// the merge commit also seeds branch_commits with the one fact the merge itself proves, that
	// the base branch held this commit (UpsertPullRequestHead).
	MergeCommitSHA string
	MergedAt       *time.Time
	// FromEvent is whether State is GitHub's copy of the pull request at one event (a
	// `pull_request` envelope), as against its answer to a read of the pull request now. Two
	// events in one second can arrive in either order, and EventAt, GitHub's updated_at, counts
	// whole seconds, so it cannot order their copies: such a copy no newer than the row settles
	// no state it disagrees with, and is no read of the pull request (headLaidRules). The zero
	// value is a read's. A read stores the state it read, except that one saying a merged row is
	// not merged stores nothing (headWriteKeepsMerge); and one in the row's own second whose head
	// or state differs from the row's leaves the row unread, unless it says merged
	// (headReadConflict).
	FromEvent bool
	// Before is the head a `synchronize` push replaced, the event's whole-commit `before`, and "" for
	// every other write: an envelope of another action, the reconcile's refresh and a
	// read-through, none of which names a push. A write that carries it records it as a former
	// head of the pull request while the push belongs to the pull request's current open
	// lifetime, and stores it as the row's head_before_sha where it applies the push's head
	// (UpsertPullRequestHead).
	Before string
	// Reopened is whether the write is a `reopened` event's, the one write that moves the
	// pull request's opened_at and so starts a new open lifetime (UpsertPullRequestHead).
	Reopened bool
	// attributionCheck is an event's attribution inputs, for the database-only recheck under
	// the head row's publication lock. Other callers supply no check.
	attributionCheck *headAttributionCheck
	windowClaimKey   string
	windowClaimRead  bool
	// windowClaimInRepo is whether the read of the claim found the head branch in the pull
	// request's own repository (headInOwnRepository), stored beside the claim.
	windowClaimInRepo bool
	// windowAttributionPending fences incomplete refreshes without changing checked_at's
	// delivery reconcile semantics.
	windowAttributionPending bool
	// historyKeys is the keys of the whole history the write's attribution read (attributeHead),
	// nil where it read no history, a write the stored keys of a whole read judged among them
	// (headStandIn). The row stores them, with the head they were read at, where the row ends at
	// that head (upsertHeadKeys; a copy of the head a push replaced keeps the row's own keys, and
	// the whole-read trigger drops the keys where an incomplete write moves the head or base of a
	// row that holds no marker). A later commit-pulls read takes them in place of the history
	// (storedHistoryKeys), and so do a refresh and an intake whose own history read failed
	// (headStandIn).
	historyKeys *commitKeys
	// historyDecided is whether the attempt is complete and its credit one the history decides: the
	// deciding rank is a commit trailer or below, or no source named an issue
	// (headAttributionResult.history). The row stores it only beside keys read at the head it ends
	// with (upsertHeadQuery).
	historyDecided bool
	// stamp is what a read-only caller's stamp carries of the row it stamps (headForRefresh), so the
	// stamp lays the row's proof as the writer's stamp leaves it; nil for every write.
	stamp *stampedProof
	// incomplete is the read whose attempt left the attribution incomplete: its id (ReadIDOf), the
	// moment it read at and why (headAttributionResult.incompleteRead). The row stores it beside an
	// attribution it leaves incomplete and none beside one it leaves complete
	// (attribution_incomplete_by, _cause and _at, headLaidRules), so a read that names the stamp
	// names that read: another issue's default results read that meets the row at a result's commit
	// (api's unattributedCauses), a read that finds the merged row with no time of merge (api's
	// noMergeTime), and the credited issue's own default read of a row whose read GitHub refused
	// (api's refusedRecently, nameRefusals and recordRefresh). Otherwise the credited issue's own
	// default read reads an unproven row again and names its own read, or reads it not known naming
	// none (api's resolveUnproven), and trusts a row of a source no history changes. Zero where the
	// write names none.
	incomplete EarlierRead
}

// commitKeys is the keys a whole history names, as attributionInputsFrom takes them: the commits'
// trailer keys and every key they mention, each in commit order.
type commitKeys struct {
	trailers, mentions []string
}

// stampedProof is the proof a row holds as a read-only caller's stamp of it carries it.
type stampedProof struct {
	wholeRead, historyDecided bool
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

// envelopeHeadState is the state a `pull_request` envelope's head write stores
// (PullRequestHeadState), and whether the envelope says it: from the pull request's state the
// listener copied from the webhook (contracts' githubPayload). An envelope with no state is one
// a listener published before it copied the field, which the stream can still hold, or
// redeliver, when this build starts. Its merge, and its action where that is opened, reopened
// or closed, still say the state. Any other action says nothing of it, and the write stores
// open, as every build before this one did, without stating it: recordPullRequestHead stamps
// no read for it, which leaves the row unread (UpsertPullRequestHead), so the guess holds only
// until the reconcile's next pass reads the row.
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

// markHeadNotStored marks err, a failure of Postgres on the way to the head write, as
// ErrHeadNotStored.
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
// they stand. Four writes are incomplete: one whose envelope named no head repository, which
// cannot tell a branch of this repository from a fork's and so attributes nobody; one whose
// history read failed or did not read the pull request's whole history
// (fetchCommitMessagesWithToken) where no stored keys of the pull request's whole read stand in
// for it (headStandIn), which for an envelope includes a rate limit (recordPullRequestHead) and
// for a refresh does not, since a rate limit stops it before it writes (readPullRequestHead); an
// envelope of a head of this repository whose body the listener cut, which attributes nothing
// (recordPullRequestHead); and one whose recheck under the row's lock found its attribution
// overtaken (upsertPullRequestHeadInTx). Each of the first three saw less of the pull request than
// the read that stored the row's issue may have, and the fourth met a source that moved after its
// read, so it never replaces that issue: the row stays credited to it. Where the write left it
// unproven, the issue's next results read that names no commit reads it again (below; api's
// resolveUnproven), but reads it not known where it makes no such read: with no GitHub App, where
// its read of the issue's heads failed, where the request's end or the pool guard passed the read
// over, and for a row whose stamp records a read GitHub refused within CommitPullSettledFor
// (refusedRecently). A read that names a commit (`?at=`, the merge bot gate's) takes the row as it
// stands, and a read at a cut reads no head. An incomplete write never carries an issue of its
// own, so keeping the stored pair costs it nothing.
// A write that did read every source and found nobody is complete, and clears: GitHub's answer is
// the whole truth about the row. So is a cut envelope of a fork's head: such a head attributes
// nobody whatever its body says (headAttribution), so the cut hides no source from it.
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
// A complete write also stores a fresh whole-read marker (attribution_whole_read_at), and where it
// read the whole history at the head it writes, that history's commit keys; and whether a whole
// history decided the credit (attribution_history_decided), which it stores also where the row's
// stored keys stood in for the history and the row keeps them. A later commit-pulls read at that
// head and base branch takes those keys in place of the history while the row stays proven there
// under AttributionRuleVersion, and a refresh or an intake takes them where its own history read
// fails (storedHistoryKeys, storedHistory.keysFor, headStandIn); an incomplete write stores no
// marker. A row of a source a history can change (any but branch, external_link and
// github_issue_link) is proven only while it is complete and holds the marker (headProven). Every
// other such row is unproven, a credit no default read of the issue it credits trusts (a read that
// names a commit, `?at=` and the merge bot gate's, the record path's HeadAttributedTo and the arm
// of an issue that links the pull request take it as it stands): each open or merged one migration
// 20261220230601 found complete, each one whose head, base, issue, source or completeness the
// release before writes, which names no marker, so the trigger pull_request_heads_whole_read leaves
// it unmarked and incomplete, and each one an incomplete write left.
//
// Every write replaces the row's read time with its own: checked_at becomes the time of the read
// the write carries, and none where it carries none. A row with none is unread, and the reconcile
// reads it at its next pass, an open row and a merged one alike, whatever its issue
// (ListStalePullRequestHeads); no pass reads a row a read has stamped. This is the one list of
// what leaves a row unread, and every other passage cites this function:
//
//   - a write that carries no read: an envelope or a read-through that did not read every
//     attribution source (AttributionComplete above), a refresh whose history GitHub failed to
//     return whole now with no stored keys standing in for it (readPullRequestHead), and an
//     envelope that does not say the pull request's state (envelopeHeadState);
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
// The reconcile's refresh (refreshPullRequestHead) stamps every other read GitHub answers, one
// whose history GitHub refused for good included (a status that is no outage, a page past
// commitPageLimit, a page that does not decode, a repository the App cannot read, a history that
// does not add up for a pull request that is not open, one past maxHistoryCommits:
// commitReadRefusedForGood): such a row keeps the issue it holds, under the current rule, and
// does not come back every pass. A read whose token mint, pull request read or read of the stored
// rows fails, or that meets a rate limit, writes nothing and leaves the row as it was. A history
// GitHub failed to return whole now (any failure but those, such as an outage status, a timeout, a
// broken connection or a history that does not add up for an open pull request) leaves the row
// incomplete and unread instead, keeping its issue and its rule, so the next pass reads it again,
// as the intake leaves an envelope's row it could not complete (readPullRequestHead). Either
// failure is judged instead from the stored keys of the pull request's whole read where they stand
// in, which completes the write (headStandIn).
// An event's copy no newer than the row that agrees with its state and its head keeps the row's
// read time, complete or not. Keeping an earlier read's time over a write that carried none
// instead kept that read's issue, or a state an envelope only guessed, on the row for good, since
// nothing offered it again. No write un-merges a merged row (headWriteKeepsMerge).
//
// attribution_rule follows checked_at, and it is the bound of the reconcile's rule arm: a
// write carrying no read time leaves the stored rule alone, while a refresh that did read GitHub
// ends the row's offer to the current rule whether or not it could attribute it, but for one
// whose history GitHub failed to return whole now with no stored keys standing in for it, which
// carries no read time and so keeps the stored rule (readPullRequestHead). The rule
// written is AttributionRuleVersion, bound here and carried in no field of PullRequestHead, so
// every write stamps the rule this build judges by and no writer can leave a row claiming a
// rule that never judged it. An insert writes it outright: a row this build has just made was
// judged by this build's rule. A test that needs a row of an older rule sets attribution_rule
// itself, with one update.
//
// ci_read_sha is the head commit the CI reconcile last took up for the row (cireconcile's Pass,
// migration 20261130021129), and no write here touches it: every write that moves head_sha leaves
// the row's head unread for CI, since the two then differ, and a write that keeps the head keeps
// the head the reconcile took up. An unread head is one way the CI reconcile takes a head up; it
// also takes up a head whose CI record's deadline has passed (ci_record_expires_at), and never a
// head it gave up for good (ci_gave_up_sha), and no write here names those two columns either.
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
// that commit, and branch_commits keeps a yes for good (branch.go). Nothing can prove it
// later. In a repository that deletes a branch when its pull request merges and merges by
// squash, by the time an `after_merge` result of an issue that merged into an integration
// branch is measured — once the integration branch has itself landed on the default branch and
// been deleted — no compare read can show that commit on the base branch, because the branch is
// gone, and the default branch holds only a squash of it. Without the row written here such a
// result could never stand at its base branch. Only a merged row writes one: GitHub answers a
// test-merge commit for an open pull request too, and that commit is on no branch at all.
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
// moment later. This one can never be earned again — the paragraph above is the whole argument
// that nothing proves it once the base branch is gone — so a seed lost behind a Warn line
// leaves every `after_merge` result of that issue standing at no basis for good, with the
// merged head row stored beside it as if all was well. Failing the write instead puts that in
// front of the caller: the reconcile logs it and leaves the row for its next pass
// (reconcilePullRequestHeads), and the results read's read-through hands it back to the route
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

// upsertPullRequestHead is UpsertPullRequestHead's transaction, which answers what it wrote once it
// commits (headWritten): the exact key the pull request's row is stored under, head.Repo or the
// spelling a row already held (upsertPullRequestHeadInTx), and whether the write applied. It
// claims the delivery ctx carries before the write (claimEffect), and answers the zero headWritten
// with no error, having written nothing, where that delivery wrote the head before.
func upsertPullRequestHead(ctx context.Context, pool *store.Pool, broker *events.Broker, head PullRequestHead) (headWritten, error) {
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

// headWritten is what upsertPullRequestHeadInTx wrote: the exact key, repo, of the row it wrote,
// whether the write applied (upsertHeadRow), and the attribution events it appended, for the
// caller to publish once the transaction commits.
type headWritten struct {
	repo    string
	applied bool
	moved   []model.Event
}

// upsertPullRequestHeadInTx is UpsertPullRequestHead's write inside tx, which the caller commits:
// UpsertPullRequestHead's own, which claims the delivery's head effect in tx first
// (upsertPullRequestHead), and the fold test's oracle, which stores a read-only request's answers
// as the writer stores them in a transaction it rolls back. It answers the key of the row it
// wrote, which is the spelling the pull request was already stored under where that differs from
// head.Repo in letter case alone (storedHeadSpelling).
func upsertPullRequestHeadInTx(ctx context.Context, tx pgx.Tx, broker *events.Broker, head PullRequestHead) (headWritten, error) {
	seedsBranch := head.seedsBranch()
	if _, err := tx.Exec(ctx, refs.PullRequestHeadLock, head.Repo, head.Number); err != nil {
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
	// A legacy second row under another spelling of the repository, stored before writes landed on
	// a stored spelling, is dropped here, before this write moves the row it lands on, so the pull
	// request's moves read as one chain: the dropped row's issue to the surviving row's, then the
	// surviving row's to this write's. Dropping after the write would compare the dropped row's
	// issue with the issue this write had just given, and append this write's own move a second
	// time. In this transaction a failure rolls both back, which leaves the two rows as they were:
	// the next write of either key is handed the same pair and drops it again. The drop locks the
	// owners of its move and of this write's together (rekeyAndDropHead): this write's move is from
	// the surviving row's issue, which the drop holds for no key update, to head.IssueKey or back to
	// that issue, so the write's own LockOwners below takes no lock the drop's call did not.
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
	// The issue the pull request is credited to before this write, the move's "from": its head
	// row's, read under the row's lock, or, where it has no head row yet, the one it is credited to
	// (attributionBefore). An incomplete write that makes the row keeps that issue and the source
	// that named it, as one that lands on a stored row keeps the row's. The advisory lock above is
	// the one the walk of the stored rows takes before it moves a pull request
	// (AttributePullRequests), and the walk reads under it again which head row each delivery row
	// follows: so the walk moves no pull request while this write holds it, and never moves one by
	// a head row it no longer follows once this write has committed.
	left, stored, err := headIssueBefore(ctx, tx, head.Repo, head.Number)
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
			// There is no row to lock yet. Insert a row credited as the pull request is, or wait
			// for the concurrent first writer, then take that row's lock before checking the inputs.
			if _, err := tx.Exec(ctx, insertHeadForAttribution,
				head.Repo, head.Number, head.HeadSHA, head.HeadRef, head.BaseRef, head.State,
				head.EventAt, head.CheckedAt, AttributionRuleVersion, left, before.source); err != nil {
				return headWritten{}, markHeadNotStored(err)
			}
			if left, _, err = headIssueBefore(ctx, tx, head.Repo, head.Number); err != nil {
				return headWritten{}, err
			}
		}
	}
	overtaken := false
	if check := head.attributionCheck; check != nil {
		again, err := check.attributor.headAttribution(ctx, silentLog, tx, nil, check.facts, check.headRepo)
		if err != nil {
			return headWritten{}, markHeadNotStored(err)
		}
		overtaken = !sameText(again.issueKey, head.IssueKey) || again.source != head.AttributionSource
		if overtaken {
			head.AttributionComplete, head.IssueKey = false, left
		} else {
			head.AttributionReason = again.reason
		}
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
	if overtaken && applied {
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
	// The last statement before the commit: the delivery row's change trigger takes the change
	// log's lock, which a writer takes only in its last statement (lockChangesStatement).
	if applied && head.AttributionComplete {
		if _, err := tx.Exec(ctx, followHeadIssue, head.Repo, head.Number, head.IssueKey); err != nil {
			return headWritten{}, markHeadNotStored(err)
		}
	}
	written.moved = append(moved, written.moved...)
	return written, nil
}

// storedHeadSpelling is the repository the write of repo's pull request number lands on, inside
// the write's transaction and under its lock (refs.PullRequestHeadLock, which is keyed by the
// repository in lower case): the first row stored for the pull request under repo in any letter
// case, so a write never makes a second row that differs from a stored one in case alone, and else
// repo. The write then lands on the pull request's stored facts, and its own rules decide which
// stand (upsertHeadRow). A read-only caller's read lays its answers on the same row
// (answeredHeadsRelation's laid_heads).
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

// writeHeadLifetime keeps the open lifetime of head's pull request and the former heads of that
// lifetime, on the row the write landed on, whether or not its event-time guard applied the write
// (upsertHeadRow):
//
//   - a write that says closed or merged advances closed_at to its event time, now where it
//     carries none. Where the write applied a close, the row's own trigger did so already and
//     deleted every former head (20261206090015_pull_request_former_heads); a close the guard
//     refused, behind a newer push, or a close of the row's own second that stored open, still
//     ends the lifetime it closed;
//   - a `reopened` write advances opened_at the same way, also where the row already says open or
//     holds a newer push;
//   - either then deletes each former head of the pull request, under every case spelling of its
//     repository, whose push is not strictly after the later of the two, or carries no time: a
//     head of the lifetime the close or the reopen ended. Each deletion marks the issues that hold
//     the pull request (20261206090024_check_states_owe_pull_request_former_heads);
//   - a `synchronize` write records its `before` as a former head of the row while the row is open
//     and the push belongs to the current lifetime: no bound is set, or the push carries a time
//     strictly after the later one. It records it whether or not the push's head is the row's
//     head, so a push delivered after a newer one still names the head it replaced, and keeps the
//     later of two times a duplicate delivery carries. The push's own head is never a former head.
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

// endHeadLifetime advances closed_at where $3 and opened_at where $4 of the row ($1, $2) to the
// event time $5, now() where it is null, and deletes each former head of the pull request under
// every case spelling of $1 whose push is not strictly after the later of the two
// (writeHeadLifetime). The update names no state, so the row's closed_at trigger does not run on
// it.
const endHeadLifetime = `
	with bounds as (
		update pull_request_heads h set
			closed_at = case when $3::boolean
				then greatest(coalesce(h.closed_at, '-infinity'::timestamptz), coalesce($5::timestamptz, now()))
				else h.closed_at end,
			opened_at = case when $4::boolean
				then greatest(coalesce(h.opened_at, '-infinity'::timestamptz), coalesce($5::timestamptz, now()))
				else h.opened_at end
		where h.repo = $1 and h.number = $2
		returning greatest(h.closed_at, h.opened_at) as cutoff
	)
	delete from pull_request_former_heads f using bounds
	where lower(f.repo) = any(check_states_repo_spellings($1)) and f.number = $2
		and bounds.cutoff is not null and (f.event_at is null or f.event_at <= bounds.cutoff)`

// recordFormerHead records $3, a push's `before`, as a former head of the row ($1, $2) at the
// push's event time $4 where the row is open and the push is strictly after the later of
// closed_at and opened_at, or neither is set (writeHeadLifetime).
const recordFormerHead = `
	insert into pull_request_former_heads (repo, number, head_sha, event_at)
	select h.repo, h.number, $3, $4::timestamptz from pull_request_heads h
	where h.repo = $1 and h.number = $2 and h.state = 'open'
		and (greatest(h.closed_at, h.opened_at) is null or $4::timestamptz > greatest(h.closed_at, h.opened_at))
	on conflict (repo, number, head_sha) do update
		set event_at = greatest(pull_request_former_heads.event_at, excluded.event_at)`

// seedsBranch is whether writing head records its merge commit as on its base branch, for good:
// the one rule UpsertPullRequestHead's doc comment argues, kept here so a read-only read that
// stores nothing reads the same yes a writer's store of the same head would have written
// (mergeLearnedOnBranch).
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

// attributionMoveEvents is a move of pull request repo#number, read at url, from issue from to
// issue to, decided by source with the deciding input reason: one AttributionEventType event on
// each of from and to that is set, each carrying the same payload, so either issue's timeline shows
// the whole move. Both writers of a move build it here (writeHeadAttributionAndLinkRead,
// AttributePullRequests), so a field added to the payload is a parameter both must pass.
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

// writeHeadAttributionAndLinkRead batches the move's event appends, if any, before the unpark.
// It returns the stored events for publication after commit.
//
// LockOwners sorts the owner locks in a separate call before the batch so that opposite moves
// take the locks in the same order. This also matches an issue PATCH's owner-before-owed-row
// lock order.
//
// The head row lock blocks a delete of the old issue from nulling the attribution. The upsert's
// foreign key check rejects an attribution to a missing destination issue.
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

// followHeadIssue writes the issue of head row $1#$2, $3, to the delivery row that follows that
// head row (followedHeadJoin), where it holds another: a pull request's issue is its head row's,
// and the delivery row is its copy (AttributePullRequests). UpsertPullRequestHead runs it as the
// last statement of a complete write, after the owners its events lock, as AttributePullRequests
// and RecordDeployedEvents write a delivery row after theirs.
//
// It also marks the row's stored inputs stale, as an edit's forget does (ForgetAttributionInputs),
// and moves updated_at as that forget does, past the value the row holds. The write read GitHub
// after the inputs were stored, so where it credits another issue the stored text is older than
// it: an edit whose envelope never arrived, a read that answered gone after an edit. Without the
// mark the walk would judge that older text and move the head row back; with it, the walk waits
// for the backfill's read, and a store already in flight stores nothing (StoreAttributionInputs).
// The same mark ends a gone row's stored empty head repository once a read of GitHub credits its
// head row again, since a complete read credits only a head in the pull request's own repository,
// and since the write read GitHub, it also ends any back-off a gone answer set
// (attributionGoneBackOff), so the next pass reads the inputs again.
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

// headIssueBefore is the issue the stored row credits the pull request to, read for no key
// update so that no other writer moves it between this read and the write that follows: the
// "from" of the move, and whether a row was stored. A stored row may credit nobody.
func headIssueBefore(ctx context.Context, tx pgx.Tx, repoFull string, number int) (*string, bool, error) {
	var issue *string
	err := tx.QueryRow(ctx, `
		select issue_key from pull_request_heads where repo = $1 and number = $2 for no key update
	`, repoFull, number).Scan(&issue)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("%w: read the issue of %s#%d: %w", ErrHeadNotStored, repoFull, number, err)
	}
	return issue, true, nil
}

// creditBefore is the issue a pull request is credited to and the source that named it.
type creditBefore struct {
	issue  *string
	source string
}

// attributionBefore is what pull request repoFull#number is credited to, for a write that makes its
// first head row under that spelling: the head row's of another spelling, where the pull request has
// one (followedHeadJoin); else its owner row's (ownerRowJoin), which the walk of the
// stored rows credits and records the moves of while no head row exists (AttributePullRequests),
// with the source of the newest of those moves that names the issue it holds; nobody, with the
// source "none", where no delivery row is stored. A record a release before this one credited
// holds an issue no move named, and answers that issue with the source "none".
// The caller holds the pull request's advisory lock (refs.PullRequestHeadLock), which that walk
// takes before it moves a pull request, so the issue does not move under this read.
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

// ownContextRollbackBound bounds a rollback rollbackOnItsOwnContext runs, which runs on a context
// of its own and so is bounded by nothing else. A rollback discards what its transaction wrote
// without undoing it statement by statement, and two seconds is far inside any caller's own
// patience.
const ownContextRollbackBound = 2 * time.Second

// rollbackOnItsOwnContext rolls tx back on a context of its own, not the caller's: the caller's
// is cancelled exactly when the rollback matters — a webhook consumer shutting down mid-write, a
// results read whose browser went away — and pgx answers a rollback on a cancelled context by
// destroying the connection instead of returning it to the pool, which leaves a backend on the
// database for as long as the process lives (api/duplicates.go makes the same argument for its
// own read). A commit that already ran absorbs this one (store.Pool's trackedTx).
func rollbackOnItsOwnContext(ctx context.Context, tx pgx.Tx) {
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), ownContextRollbackBound)
	defer cancel()
	_ = tx.Rollback(rollback)
}

// headLaidColumns is the columns of a pull_request_heads row that the reads of the results path
// read besides its key, (repo, number), in the order headLaidRules writes them.
const headLaidColumns = `head_sha, base_ref, state, issue_key, event_at, checked_at, head_ref, merge_commit_sha, merged_at, attribution_rule, attribution_complete, attribution_source, attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at`

// headProofColumns is what the reads of the results path read of a row's proof besides
// headLaidColumns, two booleans no table column holds as they are: attribution_whole_read, that a
// write which read every source whole stored the row's complete attribution (the marker), and
// attribution_history_decided, that a whole history read decided it, which holds only beside the
// marker. storedHeadsRelation derives both from the row; answeredHeadsRelation lays them.
const headProofColumns = `attribution_whole_read, attribution_history_decided`

// storedProof is headProofColumns over a stored row of pull_request_heads.
const storedProof = `attribution_complete and attribution_whole_read_at is not null,
	coalesce(attribution_history_decided, false) and attribution_complete and attribution_whole_read_at is not null`

// safeSources is the sources whose credit no history read can change, the SQL list: a row of any
// other source, a value no build names included, is proven only by its marker.
const safeSources = `('branch', 'external_link', 'github_issue_link')`

// headProven is the SQL, over the results path's relation pull_request_heads aliased as alias, that
// the row's credit is one to trust for its own issue: a whole read stored it, or its source is one
// no history can change. A row that is not is unproven: its issue's default reads read it again or
// read it not known (api's comparison reader), and every other issue reads it unattributed, as it
// reads any incomplete row.
func headProven(alias string) string {
	return "(" + alias + ".attribution_whole_read or " + alias + ".attribution_source in " + safeSources + ")"
}

// headRefused is the SQL, over the results path's relation pull_request_heads aliased as alias,
// that the row's stamp records a read GitHub refused (AttributedHead.Refused): the stamp's moment
// is the row's read time. A read-only caller's laid row holds both from the one answer that wrote
// them, as the writer's row holds both from its one write.
func headRefused(alias string) string {
	return "coalesce(" + alias + ".attribution_incomplete_at = " + alias + ".checked_at, false)"
}

// headComparisons is how a caller of headLaidRules compares a write with the row it lands on, over
// its own columns, given once: headColumn, baseColumn and stateColumn are the columns both sides
// hold the head, the base branch and the state in, never null, and merged is the state column's
// value for a merged pull request. The writer compares its own columns (upsertHeadQuery); the
// read-only caller, which carries its text columns by place, compares the codes it carries for the
// head, the base and the state (answeredHeadsRelation, headStateCode).
type headComparisons struct {
	headColumn, baseColumn, stateColumn, merged string
}

// headLaying is headLaidRules' answer: rules, one for each of headLaidColumns, the guard, and
// unmoved, the SQL that the row ends at the head and base it held, which each caller's commit keys
// follow (upsertHeadKeys, laid_heads' keys_kept).
type headLaying struct {
	rules          []string
	guard, unmoved string
}

// headLaidRules is upsertHeadRow's rule for each of headLaidColumns, one expression a column, in
// their order, and beside them the guard a write applies under: stored is the row a write lands on
// and excluded the row it writes, as `on conflict … do update` names them, and complete is the SQL
// that says whether the write read every attribution source (PullRequestHead.AttributionComplete).
// The commit and the base branch are the write's; the issue is the write's only where it read
// every source, and the completeness is the write's own (complete), so a read-only caller's stamp
// keeps the row's by carrying it (ReadPullRequestHead); the read time is the write's, none
// included, except where UpsertPullRequestHead's list of unread rows says otherwise: an event's
// copy no newer than the row that agrees with it keeps the row's, and a conflict the list names
// leaves none; and any other time the write carries none of keeps the row's. The guard is the
// event-time guard (headWriteApplies) and the refusal of an un-merge (headWriteKeepsMerge).
// upsertHeadRow's `do update set` runs the rules under the guard, and so does a read-only caller's
// read as it lays each answer of its request on the stored row (answeredHeadsRelation). Each
// builds them here from its own comparisons alone, compare, so the two lay one answer one way.
//
// The state is the write's, except where it is an event's copy of the pull request: fromEvent is
// the SQL that says so (PullRequestHead.FromEvent), and every write it does not say is one is a
// read of GitHub (headReadConflict). It is empty for a caller whose every write is a read — the
// read-only caller's, whose answers are reads, which carries the state by place and compares it
// through state_code. An event's copy is the pull request as it stood at that
// event, and its event time counts whole seconds, so a copy at the row's own event time, or one
// that carries no time or lands on a row that holds none, may be older than the copy the row
// holds. Such a copy no newer than the row that says open where the row says closed, or closed
// where it says open, cannot be ordered against the row's: that write stores open with no read
// time, and the reconcile reads the pull request at its next pass (ListStalePullRequestHeads) and
// stores GitHub's state. Of the two, open is the state the reconcile reads, and only while a write
// leaves the row unread: a closed row is never read again, so a stale copy that closed an open
// pull request would take it out of its issue's checks for good, while one left open holds those
// checks back only until that read. That read comes wherever such a write is made: the intakes
// alone store an event's copy, and they are idle without the GitHub App client the reconcile
// reads with (startIntakes, Reconcile.HasApp). A copy that says merged is no disagreement, since
// a merge is final and so newer than any copy that says otherwise. A copy no newer than the row
// that agrees with its state and its head is no read either, so it leaves the row's read time and
// the rule that judged it, and a row such a conflict left due stays due however often the copy is
// delivered again. One that names another head cannot be ordered against the row's head either:
// two copies of one second delivered in the other order write the older head over the newer one,
// since the event-time guard applies a copy of the row's own second (headWriteApplies). So it
// leaves the row unread, and the next pass reads the head GitHub holds; stamped, the older head
// would stand until the pull request's next event. A write that says a merged row is not merged
// changes nothing at all (headWriteKeepsMerge), so these rules never meet a merged row with
// another state.
//
// An event's copy no newer than the row that names as its head the head the row's own push
// replaced (replacedHead, the SQL of that head, headCopyOfReplaced) keeps the row's head, head
// branch and base branch, whatever its action: the push is the newer fact, and a same-second
// `reopened`, `closed`, `labeled` or earlier `synchronize` copy of the head before it would put
// back the head the push replaced. The state and read-time rules above stand for it unchanged,
// so it still leaves the row unread where its head or state differs. replacedHead is "" for a
// caller that stores no push's `before`, the read-only caller's, whose rules stay as above.
//
// The stamp of the read that left the attribution incomplete (attribution_incomplete_by, _cause
// and _at) follows the completeness the write stores: none where it is complete, and the write's
// own where it is incomplete.
func headLaidRules(complete, hasMerge, fromEvent, replacedHead string, compare headComparisons) headLaying {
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
	rule := "case when excluded.checked_at is null then stored.attribution_rule else excluded.attribution_rule end"
	headSHA, baseRef, headRef := "excluded.head_sha", "excluded.base_ref", "excluded.head_ref"
	if fromEvent != "" {
		noNewer := "(" + fromEvent + " and not coalesce(excluded.event_at > stored.event_at, false))"
		unordered := "(" + noNewer + " and " + stateDiffers + " and " + writeState + " <> " + compare.merged + ")"
		state = "case when " + unordered + " then 'open' else excluded.state end"
		moved := "(" + noNewer + " and " + headDiffers + ")"
		checked = "case when " + unordered + " or " + moved + " or " + readConflict + " then null when " + noNewer + " then stored.checked_at else excluded.checked_at end"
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
	}
	return laying
}

// headCopyOfReplaced is the SQL, over stored and excluded as headLaidRules names them, that a write
// is an event's copy (fromEvent) no newer than the row whose head, in headColumn, is replacedHead,
// the head the row's stored push replaced: such a copy keeps the row's head (headLaidRules) and the
// head_before_sha that names it (upsertHeadQuery).
func headCopyOfReplaced(fromEvent, replacedHead, headColumn string) string {
	return "(" + fromEvent + " and not coalesce(excluded.event_at > stored.event_at, false) and coalesce(excluded." +
		headColumn + " = " + replacedHead + ", false))"
}

// headReadConflict is the rule for a read of GitHub that lands in the row's own second, over stored
// and excluded as headLaidRules names them. GitHub's updated_at counts whole seconds, a read's as an
// event's, so such a read may have been answered before the event the row holds. Where its head or
// its state differs from the row's, it leaves the row unread, so the next pass reads the pull
// request again if the read left it open. A read that says merged is no conflict, since a merge is
// final.
//
// A read that says closed over an open row stores closed, and no pass reads a closed row: a refresh
// answered between a close and a reopen of one second leaves the row closed, out of its issue's
// checks, until the pull request's next event (ListStalePullRequestHeads states it among the
// limits). Storing open instead would read again, at every pass, a pull request GitHub keeps
// answering closed in that second.
//
// isRead is the SQL that the write is a read; merged is the SQL that it says merged; headDiffers
// and stateDiffers say whether its head and its state differ from the row's. headLaidRules builds
// all four from its caller's comparisons, and is its one caller.
func headReadConflict(isRead, merged, headDiffers, stateDiffers string) string {
	return "(" + isRead + " and excluded.event_at = stored.event_at and not " + merged +
		" and (" + headDiffers + " or " + stateDiffers + "))"
}

// headWriteKeepsMerge is the refusal of any write that says a merged row is not merged, which
// headLaidRules puts in the guard of both upsertHeadRow and a read-only caller's laying, beside the
// event-time guard (headWriteApplies); upsertHeadQuery says why. storedMerged and excludedMerged
// say whether the row and the write say merged, which headLaidRules builds from its caller's
// comparisons.
func headWriteKeepsMerge(storedMerged, excludedMerged string) string {
	return "not (" + storedMerged + " and not " + excludedMerged + ")"
}

// headWriteApplies is upsertHeadRow's event-time guard, over stored and excluded as headLaidRules
// names them: a write applies unless it carries an event older than the one the row holds. A
// write at the row's own event time applies, since GitHub's updated_at counts whole seconds and
// two events of one second are both news; headLaidRules says what such a write's state settles.
// A read-only caller's read tests it as it lays an answer of its request on the stored row, and
// keeps the row as it stands where it is false (answeredHeadsRelation).
const headWriteApplies = `(excluded.event_at is null or stored.event_at is null or excluded.event_at >= stored.event_at)`

// upsertHeadLaying is headLaidRules over the writer's own columns, for upsertHeadQuery, with
// head_before_sha as the head the row's push replaced; upsertHeadReplaced is the copy of that head,
// which keeps head_before_sha and the row's commit keys too.
var upsertHeadLaying = headLaidRules("$13::boolean", "excluded.merge_commit_sha <> ''", "$17::boolean",
	"stored.head_before_sha", headComparisons{headColumn: "head_sha", baseColumn: "base_ref", stateColumn: "state", merged: "'merged'"})

var upsertHeadReplaced = headCopyOfReplaced("$17::boolean", "stored.head_before_sha", "head_sha")

// upsertHeadKeys is the rule of one of the row's three commit key columns: the write's where it read
// the whole history at the head it writes, the row's where the row keeps its head and base, and
// none where either moves, since the keys are of the history at one head and base.
func upsertHeadKeys(column string) string {
	return "case when $21::boolean and not " + upsertHeadReplaced + " then excluded." + column +
		" when " + upsertHeadLaying.unmoved + " then stored." + column + " end"
}

// insertHeadForAttribution is the row a write of a pull request Dispatch holds no row of inserts
// to lock before it judges the attribution again (upsertPullRequestHeadInTx), which the write then
// lands on. It is written incomplete: under the column's default, complete, the whole-read trigger
// would read a row of a source a history can change as a complete write with no marker and cap its
// rule at 14, which an event's write no newer than this row keeps (headLaidRules), so the
// reconcile would read the pull request again.
const insertHeadForAttribution = `
	insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state,
		event_at, checked_at, attribution_rule, issue_key, attribution_source, attribution_complete)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, false) on conflict (repo, number) do nothing`

// LockPullRequestHead takes, in tx, the lock every write of repo#number's head row takes
// (refs.PullRequestHeadLock), held to tx's end: a writer outside this package that must not write
// while the pull request's head moves takes it before it reads the row, and a head write waits for
// it, so either that writer's read and write come before the move or the move comes before its
// read.
func LockPullRequestHead(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	if _, err := tx.Exec(ctx, refs.PullRequestHeadLock, repo, number); err != nil {
		return fmt.Errorf("lock the head of %s#%d: %w", repo, number, err)
	}
	return nil
}

// A head in either state lets the window settle an owed read.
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

// upsertHeadQuery is upsertHeadRow's statement: its parameters are the head's columns in the
// order of the insert, then $13 the attribution's completeness, $14 AttributionRuleVersion, $15
// and $16 the merge commit and time, $17 whether the state is an event's copy (FromEvent),
// $18 the `before` of a `synchronize` push, "" for every other write (PullRequestHead.Before), $19
// and $20 the trailer keys and the mentioned keys of the whole history the write read, $21 whether
// it read one (PullRequestHead.historyKeys), $22 whether that history decided the credit
// (PullRequestHead.historyDecided), and $23, $24 and $25 the id, the cause and the moment of the
// read that left the attribution incomplete (PullRequestHead.incomplete). The row stores $13 itself
// as attribution_complete, the write's own under the guard (headLaidRules), beside the issue and the
// source that $13 decides, and the read's stamp beside an attribution it leaves incomplete.
//
// Besides the event-time guard, it refuses any write that says a merged row is not merged. A merge
// is final and every later event and read says merged, so such a write is from before the merge:
// an event's copy at the merge's own second (a redelivered unmerged close, a label applied just
// before the merge), or a read GitHub answered before it. None of its facts is the merged pull
// request's: its head is not the final head, and it judged nothing, so a merged row an older rule
// judged stays offered to the reconcile.
//
// head_before_sha is the `before` of the push whose head the row stores: a push's write that
// applies sets it, any other write that changes head_sha clears it, and a write that keeps the
// head keeps it, as does a copy of the head it names (upsertHeadReplaced), which keeps the head.
// ci_record_expires_at is when the CI record of the row's head expires, which the CI reconcile, the
// check states settler and the CI record watch write and this statement never names: the trigger
// pull_request_heads_ci_record_expiry (migration 20261206090013) clears it on a write that moves
// head_sha to another commit, since that time is of the head the row no longer holds, whichever
// release writes the head, and every other write keeps it.
//
// The proof (migration 20261220230601): a complete write stores a fresh marker,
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
		attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at
	)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $14, $15, $16, nullif($18::text, ''), $13,
		case when $13::boolean then clock_timestamp() end,
		case when $21::boolean then $19::text[] end, case when $21::boolean then $20::text[] end,
		case when $21::boolean then $3 end, $13::boolean and $21::boolean and $22::boolean,
		case when not $13::boolean then nullif($23::text, '') end, case when not $13::boolean then nullif($24::text, '') end,
		case when not $13::boolean then $25::timestamptz end)
	on conflict (repo, number) do update set
		(` + headLaidColumns + `) = (` + strings.Join(upsertHeadLaying.rules, ", ") + `),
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

// upsertHeadRow writes the head. The caller makes a parked link read due separately.
//
// It answers whether the write applied: false where the event-time guard (headWriteApplies), or
// the refusal of a write that says a merged row is not merged (headWriteKeepsMerge), left the row
// exactly as it was, which are the ways this statement writes nothing and reports no error. Only
// an applied write can have moved the row's attribution, so that is what UpsertPullRequestHead
// tests before it appends an event.
//
// The merge commit and the merge time are written only for a merged row, and a write that
// carries neither keeps what the row holds: an envelope of the release before this one carries
// no merge time, and an edit of a merged pull request is a write too, so a write that carries
// none says nothing about the merge, which never changes once made. An open row stores neither:
// GitHub answers a merge_commit_sha for an open pull request too, its test merge (mergeCommitOf),
// which is no merge.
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
		head.incomplete.By, head.incomplete.Cause, head.incomplete.moment(),
	).Scan(&applied)
	if err != nil {
		return false, fmt.Errorf("%w: store the head of %s#%d: %w", ErrHeadNotStored, head.Repo, head.Number, err)
	}
	return applied, nil
}

// rekeyAndDropHead deletes the row (dropped, number) in tx, once its lifetime bounds and its former
// heads have moved onto the surviving row (survivingRepo, number), the exact key the write landed
// on (check_states_rekey_former_heads), under the surviving row's lock (refs.PullRequestHeadLock),
// which every write of that row takes before it reads the bounds a former head is kept by.
//
// Where the dropped row credits another issue than the surviving row, it appends, through broker,
// the move of the pull request from the dropped row's issue to the surviving row's
// (attributionMoveEvents), and answers the stored events for publication after the commit. It
// locks both rows for no key update, in key order, and then the move's owners, before the delete,
// the order a head write takes its row and its owners in. writes is the issue the head write the
// drop runs in will append its own move on, or nil where it appends none: its owner is locked in
// the same call as the drop's, since a transaction that locks several owners takes them all in one
// call sorted by lock key (store.LockOwners), and a second call that took a new owner could wait
// for it while holding an owner another writer's sorted call is waiting for. A nil broker appends
// nothing.
func rekeyAndDropHead(ctx context.Context, tx pgx.Tx, broker *events.Broker, dropped, survivingRepo string, number int, writes *string) ([]model.Event, error) {
	if _, err := tx.Exec(ctx, refs.PullRequestHeadLock, survivingRepo, number); err != nil {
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

// dropMoveEvents appends, in tx, the move a drop of the head row (dropped, number) makes where it
// credits another issue than the surviving row (survivingRepo, number), and answers the stored
// events; none where the two credit one issue, or either row is gone. It locks the move's owners
// and that of writes, the issue the head write appends its own move on (rekeyAndDropHead), in one
// call.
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
// among the heads a `before_merge` check compares its results with: the repository its row is
// stored under, the pull request's number, whether it is open, the commit its head is, and the
// two times Dispatch may have learned that head by. Repo is the row's own, as NewestHead.Repo is:
// the repository to read the head's check runs from, which for a pull request an issue links may
// be another than the issue's. CheckedAt is when Dispatch last read the pull request from GitHub
// and EventAt is the pull request's own update time as its newest webhook event carried it; each
// is nil where no writer has carried it. The reader shows the later of the two and names which it
// is (model.BasisLearnedReadAt, model.BasisLearnedUpdatedAt). LinkedRepo is the repository of a
// pull request the issue links in a repository it does not resolve to (linkedPullRequestTerms),
// as those terms read it, and "" for a pull request attributed to it: the
// reader names that repository beside the number, which alone would read as a pull request of
// the issue's own repository.
//
// MergedAt is when a merged pull request merged, as GitHub gave it (pull_request_heads.merged_at),
// and nil where Dispatch holds no time of its merge; AttributionRule is the rule that last judged
// the row (AttributionRuleVersion). The results read orders an issue's merged pull requests by the
// two (MergeTime): the newest is the one that merged last.
type AttributedHead struct {
	Repo    string
	Number  int
	HeadSHA string
	HeadRef string
	// Open is whether the pull request is open; a merged one's head is its final head.
	Open            bool
	CheckedAt       *time.Time
	EventAt         *time.Time
	LinkedRepo      string
	MergedAt        *time.Time
	AttributionRule int
	// Proven is whether the row's credit is one to trust for the issue it credits (headProven):
	// written by a whole read, of a source no history changes, or the issue's by its link. The
	// default read of the issue reads an unproven head's pull request again, its history where the
	// commits can still decide, or reads it not known (api's comparison reader); a read that names
	// a commit, and the record path, ignore it.
	Proven bool
	// Refused is whether the row's stamp records a read GitHub refused (headRefused): the stamp of
	// the read that left its attribution incomplete was made at the row's read time, one moment,
	// as a refused read writes them both: a stamp of a pull request or a repository GitHub refused
	// (MarkPullRequestHeadChecked, ReadPullRequestHead) and a refresh whose history GitHub refused
	// for good (readPullRequestHead). An incomplete write whose read GitHub did not refuse carries
	// no read time (UpsertPullRequestHead), and an event's copy of the row's own second keeps the
	// row's read time beside a stamp of its own moment (headLaidRules), so neither reads refused.
	// Incomplete is that stamp, zero where the row holds none.
	Refused    bool
	Incomplete EarlierRead
	// MergeRank is the SQL merge order within the issue (NewestMergeFirst), not a second Go
	// ordering rule. The lowest rank in any subset identifies its newest merged head: among the
	// issue's merged rows, among one repository's, its name compared without case, which the
	// results read of a check that names the repository its CI runs in (`ci_repo`) reads, and
	// among the rows on a check's branches.
	MergeRank int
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

// MergeTime is head's row as a read orders merged pull requests by when each merged.
func (head AttributedHead) MergeTime() MergeTime {
	return MergeTime{Repo: head.Repo, Number: head.Number, MergedAt: head.MergedAt, AttributionRule: head.AttributionRule}
}

// The results path reads pull_request_heads in five places, each through one statement and one
// function that both of its callers call: headsAttributedQuery (Attributor.HeadsAttributedTo),
// headStoredAtQuery (HeadStoredAt), baseBranchMergedForQuery (BaseBranchMergedFor),
// baseBranchMergedInQuery (Attributor.BaseBranchMergedIn) and newestPullRequestHeadQuery
// (NewestPullRequestHead). Each function takes the answers GitHub gave the caller's own request
// (HeadAnswers). A writer's read passes none, and its statement reads the table; a read-only
// caller's read passes what its read-throughs learned and stored nowhere, and its statement reads
// the stored rows with those answers laid on (answeredHeadsRelation), as the rows would stand had
// a writer's read stored each answer when it learned it. The statement after the WITH list is one
// text, so a change to it reaches both callers, and no copy of a read in Go answers for either.
// The two that read the issue's linked pull requests read them through linkedPullRequestTerms in
// both forms, so a read-only caller's read names a linked repository as a writer's read names it.

// headsStatement is one of those reads whole, in its two forms: writer, over the stored rows, and
// answered, over the stored rows with one request's answers laid on.
type headsStatement struct {
	writer, answered string
}

// newHeadsStatement makes both forms of the read whose text after the WITH list is statement:
// `with recursive`, then terms, which is linkedPullRequestTerms for a statement that reads
// linked_pulls and "" for one that does not, then the relation pull_request_heads
// (storedHeadsRelation, or answeredHeadsRelation), then statement. args is how
// many parameters statement takes, and the answers' parameters are numbered after them. keeps is
// answeredHeadsRelation's: "" for a read that lays every answer of its request.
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

// query is the form of the read to run with answers, and its arguments, args first: the writer's
// form where answers holds none, which is every writer's read, and else the answered form, with
// the answers' arrays after args.
func (s headsStatement) query(answers HeadAnswers, args ...any) (string, []any) {
	if answers.empty() {
		return s.writer, args
	}
	return s.answered, append(args, answers.args()...)
}

// storedHeadsRelation is the relation a writer's read of the results path reads its heads from:
// the table alone, named with its schema since the relation takes its name. `not materialized`
// inlines it at each reference, so the statement's own predicates reach the table's indexes as
// they would were the table read by name.
const storedHeadsRelation = `pull_request_heads (repo, number, ` + headLaidColumns + `, ` + headProofColumns + `) as not materialized (
		select repo, number, ` + headLaidColumns + `, ` + storedProof + ` from public.pull_request_heads)`

// answeredHeadsRelation is the relation a read-only caller's read of the results path reads its
// heads from: the stored rows with each answer of its request laid on (HeadAnswers), the arrays of
// HeadAnswers.args its parameters, numbered from first. keeps is "" where the read lays every
// answer, and else the SQL, over one answer named `answer` (its repo, number and head_sha), that
// names the answers of the pull requests the read lays (storedAtAnswers):
// a pull request one of whose answers it names is laid with all of its answers, and the answers of
// every other pull request are left out, as though the request had not read them. Its terms:
//
//   - answers is the arrays, one row: every other term reads them from it, so the statement names
//     each parameter once, and a plan made for the parameters' values holds one copy of each.
//   - answered_heads is the answers, one row an answer, numbered in the order the request read
//     them (place, the answer's place in the arrays), each numbered among its pull request's
//     answers in that order (step), with the place of its pull request's next answer (next_place,
//     0 for the last), over the answers alone. A pull request is its repository in lower case and
//     its number, as the writer's spelling rule lands two answers that differ in the case of
//     their repository alone on one row (storedHeadSpelling). It reads only the arrays that name
//     the pull request, so its rows stay narrow.
//   - kept_pulls, where keeps is given, is the pull requests the read lays, listed once.
//   - answer_places is next_place by place, one array made once, so each step of laid_heads
//     reaches its pull request's next answer by its place in the arrays and never scans
//     answered_heads again: a step that joined answered_heads would scan it once a step, and the
//     laying's time would grow with the square of the answers of one pull request.
//   - laid_heads lays each kept pull request's answers on its stored row in turn, by upsertHeadRow's
//     own rules: the row the writer's write of the first answer lands on (storedHeadSpelling),
//     read once, which is the first row stored under the answer's repository in any case, and
//     then, with no row stored, the answer as the insert writes it, and
//     with a row, headLaidRules where the writer's guard holds (headWriteApplies and
//     headWriteKeepsMerge) and the row as it stands where it does not, each column in one
//     expression, so a step is one row made from the row before it. So two answers of one request
//     for one pull request give what the upsert gives when it stores both in turn. Its repo is the
//     key the writer's row ends under, from the first step on: the stored row's where one is
//     stored, and else the first answer's repository. The guard and the
//     rule for a read of the row's own second (headReadConflict) compare heads and states, which a
//     step carries by place, so each row also carries head_code and state_code, the codes of its
//     head and its state (HeadAnswers.Add): the stored row's from its own head, looked up once
//     among the answers' heads, 0 where no answer names it, and from its state (storedStateCode).
//     It also carries keys_kept, whether it still holds the stored row's commit keys as the
//     writer's write keeps them (upsertHeadKeys): true from the stored row, and kept only while
//     each answer laid on applies at the row's head and base and read no history, since an answer
//     lays no key lists; the stored keys stand in for a history only where it holds
//     (answeredHistoryKeysRelation).
//     Each row names the place of the answer it lays next
//     (next_place, 0 after the last). The rules carry each text column over and never read it, so
//     a row holds in each text column the place of the answer whose value it is, or 0 for the
//     stored row's (carried along beside it, as stored_head_sha and the like), and a step reads
//     from the arrays only the columns the rules read, each by its place. PostgreSQL finds an
//     element by its place at once only in an array of one-size elements that holds no null: in a
//     text array, or in any array that holds a null, it walks every element before it, and a step
//     that did so would make a long laying's time grow with the square of its answers. So the
//     arrays a step reads hold no null. An answer may carry no event time (headRow takes it from
//     pullRequestPayload.UpdatedAt, nil where GitHub's answer has no updated_at) and no read time
//     (ReadCommitPulls stamps none where the attribution was incomplete): event_at and checked_at
//     hold the zero time there, and has_event_at and has_checked_at, false there, give the step
//     back its null (answerArray.present). On the one path that makes answers today complete is
//     false exactly where checked_at is null, but the statement does not rely on that. Plan D33's
//     measure of the five reads, at 2,000 and 8,000 answers of one pull request: 9 to 14 ms and 35
//     to 59 ms with every tenth answer incomplete and every twentieth with no event time, 9 to 21
//     and 35 to 62 with one incomplete answer, and 9 to 14 and 38 to 66 with none. With
//     checked_at's null in the array, one incomplete answer took 83 to 117 ms at 8,000.
//   - pull_request_heads is two arms of a `union all`, the stored rows and each pull request's last
//     laid row, its text columns read at their places, less the stored rows an answer lands on or
//     drops. The writer drops the row stored exactly under each answer's repository where that is
//     not the row it landed on (rekeyAndDropHead). The arms carry no predicate of their own,
//     since PostgreSQL keeps a `union all` arm that has one as a subquery that a join cannot drive
//     by an index (a linked read then scanned the whole table, 95 ms on 60,000 rows): with none, the
//     stored arm takes the statement's predicates, its joins' among them, to the table's indexes.
//     The rows an answer replaces are left out by a filter over both arms, which the laid arm
//     passes, `not in` the keys of the laid rows and the kept answers' own repositories: a list
//     PostgreSQL hashes once and which holds no null.
func answeredHeadsRelation(first int, keeps string) string {
	parameters := make([]string, len(answerArrays))
	arrayOf := make(map[string]answerArray, len(answerArrays))
	for index, array := range answerArrays {
		parameters[index] = fmt.Sprintf("$%d::%s[] as %s", first+index, array.kind, array.name)
		arrayOf[array.name] = array
	}
	// Each of headLaidColumns as laid_heads' first row of a pull request holds it (started), as
	// the answer a step lays gives it (excluded), as the step lays it (laying), and as the last
	// laid row gives it to the read (laid): a text column by place, beside the stored row's value
	// (stored, carried), and every other by value.
	columns := strings.Split(headLaidColumns, ", ")
	read := headLaidRules("excluded.attribution_complete", "excluded.has_merge_commit", "", "", headComparisons{
		headColumn: "head_code", baseColumn: "base_code", stateColumn: "state_code", merged: strconv.Itoa(int(headStateCode("merged"))),
	})
	rules := read.rules
	applies := "(" + read.guard + ")"
	// layAs is one column of a step's row: inserted where no row is stored, rule where the guard
	// holds, and the row's as it stands where it does not; lay inserts the answer's own value.
	layAs := func(column, inserted, rule string) string {
		return fmt.Sprintf("case when not stored.found then %s when %s then %s else stored.%s end",
			inserted, applies, rule, column)
	}
	lay := func(column, rule string) string { return layAs(column, "excluded."+column, rule) }
	started := make([]string, len(columns))
	excluded := make([]string, len(columns), len(columns)+7)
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
	for _, column := range []string{"has_merge_commit", "head_code", "base_code", "state_code", "whole_read", "history_read", "history_decided"} {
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
	// A code is laid by its column's rule, which for a read is the write's own value.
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
	// unnest is the answers as rows, with only the columns names lists, and their places.
	unnest := func(names ...string) string {
		arrays := make([]string, len(names))
		for index, column := range names {
			arrays[index] = arrayOf[column].sql()
		}
		return `unnest(` + strings.Join(arrays, ", ") + `) with ordinality as answer (` +
			strings.Join(names, ", ") + `, place)`
	}
	// kept is whether an answer's pull request is one the read lays, and keptPulls, where keeps
	// names some, the term that lists them, once for the statement.
	kept, keptPulls := "true", ""
	if keeps != "" {
		kept = "(lower(answer.repo), answer.number) in (select pull.repo, pull.number from kept_pulls pull)"
		keptPulls = `kept_pulls as materialized (
		select distinct lower(answer.repo) as repo, answer.number from ` + unnest("repo", "number", "head_sha") + `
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

// HeadAnswers is the pull request heads one read-only results read's read-throughs learned from
// GitHub and stored nowhere (ReadCommitPulls), as that request's reads of the results path take
// them: column by column, the parameters of answeredHeadsRelation, in the order the request read
// them, and the merges among them, each of whose merge commits is on its base branch by the yes a
// writer's store of it would have written (mergeLearnedOnBranch). The request's reader makes one
// and drops it with the request, so no answer reaches another request. Its zero value holds no
// answer, which is what a writer's read passes, and every read over it answers as a writer's read
// of the stored rows does.
type HeadAnswers struct {
	columns answerColumns
	merges  []PullRequestHead
	// runs is each pull request's heldRun (Add).
	runs map[pullRequestKey]heldRun
	// headCodes is the code of each head the answers name, 1 for the first named, and baseCodes of
	// each base branch (Add).
	headCodes, baseCodes map[string]int32
}

// pullRequestKey is one pull request as one row of pull_request_heads holds it: the repository in
// lower case, since a write lands every spelling of it on one row (storedHeadSpelling), and the
// number.
type pullRequestKey struct {
	repo   string
	number int
}

// heldRun is the last answer HeadAnswers holds for one pull request, by its place in the columns,
// and how many answers the run of equal answers it ends holds, one to three (HeadAnswers.Add).
type heldRun struct {
	place, held int
}

// answerColumns is the answers column by column, in the order the request read them, as
// answeredHeadsRelation unnests them: the head's own columns, as the row its answer would write
// (ReadCommitPulls). eventAt and checkedAt are times an answer may carry none of, each held as
// moments, so that their arrays hold no null (answerArray.present). wholeRead, historyRead and
// historyDecided are the answer's proof as booleans, which a per-answer time would make no two
// answers equal by: that it writes a complete attribution with a fresh marker, that it read the
// whole history, and that the history decided its credit (upsertHeadQuery's $13, $21 and $22); a
// read-only caller's stamp carries the row's own marker and decision and no history read
// (laidProof).
// incompleteBy, incompleteCause and incompleteAt are the stamp of the read that left an incomplete
// answer's attribution so (PullRequestHead.incomplete), null beside a complete one.
type answerColumns struct {
	repo, headSHA, baseRef, state, headRef, mergeCommit, source []string
	number, attributionRule, headCode, baseCode, stateCode      []int32
	issueKey, incompleteBy, incompleteCause                     []*string
	complete, hasMerge, wholeRead, historyRead, historyDecided  []bool
	eventAt, checkedAt, mergedAt, incompleteAt                  moments
}

// answerArray is one array HeadAnswers.args answers: its name, which answeredHeadsRelation gives
// the parameter, the type of its elements, and, for an array of times an answer may carry none of,
// present, the name of the boolean array that is false for each answer that carries none.
// HeadAnswers.args passes the times and the present of each moments as such a pair: event_at with
// has_event_at, and checked_at with has_checked_at. The times array holds no null, so a step of
// answeredHeadsRelation finds its element at once by its place, and the step reads the null back
// from present (at).
type answerArray struct {
	name, kind, present string
}

// answerArrays is each array HeadAnswers.args answers, in its order.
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
}

// headStates is each state a head row stores, its code its place plus one: the state codes
// answeredHeadsRelation compares states by (state_code), as HeadAnswers.Add codes an answer's
// state and storedStateCode a stored row's.
var headStates = [...]string{"open", "closed", "merged"}

// PullRequestHeadStates returns the states a head row may store.
func PullRequestHeadStates() []string { return slices.Clone(headStates[:]) }

// headStateCode is state's code (headStates), 0 for a state it does not name.
func headStateCode(state string) int32 {
	return int32(slices.Index(headStates[:], state) + 1)
}

// storedStateCode is the SQL of headStateCode over the state column, 0 for a state headStates does
// not name, a missing row's null included.
func storedStateCode(column string) string {
	code := "case " + column
	for index, state := range headStates {
		code += fmt.Sprintf(" when '%s' then %d", state, index+1)
	}
	return code + " else 0 end"
}

// sql is the array as answeredHeadsRelation's terms read it: from the one row of its answers
// term.
func (a answerArray) sql() string {
	return "(select answers." + a.name + " from answers)"
}

// at is the SQL of the array's element at place: the element, or null where the array names a
// present array and that array is false at place.
func (a answerArray) at(place string) string {
	element := a.sql() + "[" + place + "]"
	if a.present == "" {
		return element
	}
	return "case when " + answerArray{name: a.present}.sql() + "[" + place + "] then " + element + " end"
}

// Add lays pulls, the answer of one read-through of the request, after the answers the request
// read before it: each head GitHub named, in the order it named them, as the row StoreCommitPulls
// would write. A read that failed part-way is passed the part it attributed, which a writer's read
// stores all the same (ReadThroughCommitPulls).
//
// A head equal in every column but checked_at and its stamp's moment to the last answer held for
// its pull request (answerColumns.equalsButCheckedAt) repeats it. A writer that upserted each
// answer of such a run would leave the row's read time and its stamp's moment as the run's last
// answer leaves them, and its rule as AttributionRuleVersion where any answer of the run carried a
// read time (headLaidRules); the results read's writer skips a repeat that differs from its last
// write in read time alone (StoreCommitPulls, ReadScope), so its row keeps the first such answer's
// read time.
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
// head, the base and the state by place, its proof (laidProof) and its stamp (laidStamp).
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
		held := 1
		if known && c.equalsButCheckedAt(run.place, head) {
			appends := run.held == 1 || (run.held == 2 && c.checkedAt.present[run.place] && head.CheckedAt == nil)
			if !appends {
				_, _, stampedAt := head.laidStamp()
				c.checkedAt.set(run.place, head.CheckedAt)
				c.incompleteAt.set(run.place, stampedAt)
				continue
			}
			held = run.held + 1
		}
		if a.runs == nil {
			a.runs, a.headCodes, a.baseCodes = map[pullRequestKey]heldRun{}, map[string]int32{}, map[string]int32{}
		}
		a.runs[pull] = heldRun{place: len(c.repo), held: held}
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
		c.attributionRule = append(c.attributionRule, int32(AttributionRuleVersion))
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
	}
}

// equalsButCheckedAt is whether the answer at place of c equals head in every column
// answeredHeadsRelation reads but checked_at and the stamp's moment: the repository as written,
// which names the row its write drops where it lands on another spelling, the commit, the base
// branch, the head branch, the state, the merge commit and its time, the issue and its source,
// whether the attribution was complete, the event time, the proof and the stamp's read and cause.
// The pull request itself, its repository in lower case and its number, is the caller's to match.
func (c *answerColumns) equalsButCheckedAt(place int, head PullRequestHead) bool {
	wholeRead, historyRead, historyDecided := head.laidProof()
	stampedBy, stampedCause, _ := head.laidStamp()
	return c.repo[place] == head.Repo && c.headSHA[place] == head.HeadSHA && c.baseRef[place] == head.BaseRef &&
		c.state[place] == head.State && c.headRef[place] == head.HeadRef && c.mergeCommit[place] == head.MergeCommitSHA &&
		sameText(c.issueKey[place], head.IssueKey) && c.source[place] == head.AttributionSource &&
		c.complete[place] == head.AttributionComplete &&
		sameMoment(c.mergedAt.at(place), head.MergedAt) &&
		sameMoment(c.eventAt.at(place), head.EventAt) &&
		c.wholeRead[place] == wholeRead && c.historyRead[place] == historyRead && c.historyDecided[place] == historyDecided &&
		sameText(c.incompleteBy[place], stampedBy) && sameText(c.incompleteCause[place], stampedCause)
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

// textOrNull is text as a nullable column holds it, null for "".
func textOrNull(text string) *string {
	if text == "" {
		return nil
	}
	return &text
}

// sameText is whether two nullable text columns hold one value, null equal to null.
func sameText(left, right *string) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

// sameMoment is whether two nullable times are one moment, null equal to null.
func sameMoment(left, right *time.Time) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return left.Equal(*right)
}

// moments is one column of times an answer may carry none of, as answeredHeadsRelation reads it:
// times, each answer's time, and present, whether the answer carries one. Where it carries none,
// times holds the zero time and present false, so times holds no null (answerArray.present).
type moments struct {
	times   []time.Time
	present []bool
}

// add appends moment, the time of one answer, nil where the answer carries none.
func (m *moments) add(moment *time.Time) {
	var held time.Time
	if moment != nil {
		held = *moment
	}
	m.times, m.present = append(m.times, held), append(m.present, moment != nil)
}

// set makes moment the time of the answer at place, nil where the answer carries none.
func (m *moments) set(place int, moment *time.Time) {
	m.times[place], m.present[place] = time.Time{}, moment != nil
	if moment != nil {
		m.times[place] = *moment
	}
}

// at is the time of the answer at place, and nil where it carries none.
func (m *moments) at(place int) *time.Time {
	if !m.present[place] {
		return nil
	}
	return &m.times[place]
}

// empty is whether a holds no answer.
func (a HeadAnswers) empty() bool {
	return len(a.columns.repo) == 0
}

// args is the columns in answerArrays' order, as answeredHeadsRelation numbers its
// parameters.
func (a HeadAnswers) args() []any {
	c := a.columns
	return []any{
		c.repo, c.number, c.headSHA, c.baseRef, c.state, c.issueKey, c.complete, c.eventAt.times, c.checkedAt.times,
		c.eventAt.present, c.checkedAt.present,
		c.headRef, c.mergeCommit, c.mergedAt.times, c.mergedAt.present, c.attributionRule, c.hasMerge,
		c.headCode, c.stateCode,
		c.source, c.baseCode, c.wholeRead, c.historyRead, c.historyDecided,
		c.incompleteBy, c.incompleteCause, c.incompleteAt.times, c.incompleteAt.present,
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

// clipped is c with each column Add only appends to clipped to its length (HeadAnswers.Clone).
func (c answerColumns) clipped() answerColumns {
	c.repo, c.headSHA, c.baseRef, c.state = slices.Clip(c.repo), slices.Clip(c.headSHA), slices.Clip(c.baseRef), slices.Clip(c.state)
	c.headRef, c.mergeCommit, c.source = slices.Clip(c.headRef), slices.Clip(c.mergeCommit), slices.Clip(c.source)
	c.number, c.attributionRule, c.headCode = slices.Clip(c.number), slices.Clip(c.attributionRule), slices.Clip(c.headCode)
	c.baseCode, c.stateCode = slices.Clip(c.baseCode), slices.Clip(c.stateCode)
	c.issueKey, c.incompleteBy, c.incompleteCause = slices.Clip(c.issueKey), slices.Clip(c.incompleteBy), slices.Clip(c.incompleteCause)
	c.complete, c.hasMerge, c.wholeRead = slices.Clip(c.complete), slices.Clip(c.hasMerge), slices.Clip(c.wholeRead)
	c.historyRead, c.historyDecided = slices.Clip(c.historyRead), slices.Clip(c.historyDecided)
	c.eventAt = moments{times: slices.Clip(c.eventAt.times), present: slices.Clip(c.eventAt.present)}
	c.mergedAt = moments{times: slices.Clip(c.mergedAt.times), present: slices.Clip(c.mergedAt.present)}
	return c
}

// clone is a copy of m that shares no array with it (HeadAnswers.Clone).
func (m moments) clone() moments {
	return moments{times: slices.Clone(m.times), present: slices.Clone(m.present)}
}

// headsAttributedQuery is HeadsAttributedTo's statement after its WITH list, its two arms
// HeadAttributedTo's: the attributed rows and the linked ones, the linked ones naming their
// repository. `distinct on` the repository's name compared without case, the number, the head and
// both times drops a row both arms read, which a stale attribution can make — one judged while the
// issue resolved to the pull request's repository — and `linked_repo desc` keeps the linked arm's
// copy: the row is of a repository the issue does not resolve to, which is what the name says. Two
// pull requests of two repositories that share a number, a head and both times stay two rows.
//
// Of the rows of one pull request under several case spellings of its repository, each arm keeps
// only the one that wins (HeadWinsItsSpellings), so a second spelling never answers beside the row
// the pull request's writes keep current.
//
// Each row answers whether its credit is proven (headProven); a row an issue's link names is the
// issue's by the link, whatever wrote its attribution, so the linked arm answers it proven. Each
// also answers whether its stamp records a read GitHub refused (headRefused), and the stamp.
var headsAttributedQuery = `
	select repo, number, head_sha, head_ref, is_open, checked_at, event_at, linked_repo, merged_at, attribution_rule, proven,
		refused, attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at,
		row_number() over (partition by is_open order by ` + NewestMergeFirst + `) as merge_rank from (
		select distinct on (lower(repo), number, head_sha, checked_at, event_at)
			repo, number, head_sha, head_ref, is_open, checked_at, event_at, linked_repo, merged_at, attribution_rule, proven,
			refused, attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at
		from (
			select h.repo, h.number, h.head_sha, h.head_ref, h.state = 'open' as is_open, h.checked_at, h.event_at,
				'' as linked_repo, h.merged_at, h.attribution_rule, ` + headProven("h") + ` as proven, ` + headRefused("h") + ` as refused,
				h.attribution_incomplete_by, h.attribution_incomplete_cause, h.attribution_incomplete_at
			from pull_request_heads h
			where h.issue_key = $1 and h.state in ('open', 'merged') and ` + HeadWinsItsSpellings + `
			union all
			select h.repo, h.number, h.head_sha, h.head_ref, h.state = 'open', h.checked_at, h.event_at, l.repo,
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

// headsAttributedWriterRead and headsAttributedAnsweredRead are headsAttributedQuery whole, in the
// two forms newHeadsStatement makes of a read (headsStatement's writer and answered), its linked
// pull requests read by linkedPullRequestTerms. They are variables, not a headsStatement, so the
// keyed-write guard (api's keyed_write_guard_test.go) reads their text where HeadsAttributedTo
// sends them; TestTheHeadsAttributedReadsAreTheFormsOfTheirHeadsStatement holds them to
// newHeadsStatement's.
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
// answers is what the caller's own request learned from GitHub and stored nowhere (HeadAnswers): a
// writer's read passes none and reads the stored rows, and a read-only caller's read passes its
// own and reads the stored rows with them laid on.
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
			&head.LinkedRepo, &head.MergedAt, &head.AttributionRule, &head.Proven, &head.Refused, &by, &cause, &at, &head.MergeRank); err != nil {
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

// NewestHead is the one pull request head the results read derives a check CI proves at: the
// repository the row is stored under, the pull request's number and its head commit.
type NewestHead struct {
	Repo    string
	Number  int
	HeadSHA string
}

// NewestPullRequestHead is the head of the open pull request of the highest number attributed
// to issueKey, or, where none is open, the final head of its merged pull request that merged
// last, and false where Dispatch holds neither. GitHub's numbers rise, so the highest is the
// newest open one; merged pull requests are ordered by NewestMergeFirst. A read that must not
// take the newest of rows it cannot order asks first whether each holds a time (api's
// fillMergeTimes). Both are heads
// HeadsAttributedTo lists, so a result at the commit answered here stands at one of the heads a
// `before_merge` check compares its results with. A closed-unmerged pull request is no head. The
// repository is the row's own, which is the one to read the head's check runs from
// (api/results_ci.go).
//
// The read uses pull_request_heads_issue_head's leading column, as HeadsAttributedTo's does, and
// takes the caller's request's answers as HeadsAttributedTo takes them.
func NewestPullRequestHead(ctx context.Context, q store.Queryer, issueKey string, answers HeadAnswers) (NewestHead, bool, error) {
	query, args := newestPullRequestHeadRead.query(answers, issueKey)
	var head NewestHead
	err := q.QueryRow(ctx, query, args...).Scan(&head.Repo, &head.Number, &head.HeadSHA)
	if errors.Is(err, pgx.ErrNoRows) {
		return NewestHead{}, false, nil
	}
	if err != nil {
		return NewestHead{}, false, fmt.Errorf("read the newest pull request head of %s: %w", issueKey, err)
	}
	return head, true, nil
}

// newestPullRequestHeadQuery is NewestPullRequestHead's statement after its WITH list.
var newestPullRequestHeadQuery = `
	select repo, number, head_sha from pull_request_heads
	where issue_key = $1 and state in ('open', 'merged')
	order by state = 'open' desc, ` + NewestMergeFirst + `
	limit 1`

// newestPullRequestHeadRead is newestPullRequestHeadQuery whole, for both callers.
var newestPullRequestHeadRead = newHeadsStatement("", newestPullRequestHeadQuery, 1, "")

// StoredHead is one open or merged pull request row stored at a commit (HeadStoredAt): its number,
// whether it is unattributed for the asking issue (Unattributed), and the stamp of the read that
// left its attribution incomplete (Incomplete, attribution_incomplete_by, _cause and _at), zero
// where the row names none.
type StoredHead struct {
	Number       int
	Unattributed bool
	Incomplete   EarlierRead
}

// HeadStoredAt is each open or merged pull request row stored for repoFull whose head is sha,
// whatever issue it is attributed to, by its number: none where Dispatch holds no pull request at
// that commit, a row the pull request's own events keep current and the reconcile reads whenever
// a write leaves it unread. It is a weaker question than HeadAttributedTo's and it is asked for
// another purpose — the results read asks it before it reads GitHub for a commit, since a read
// from there repairs nothing about a commit such a row already heads
// (api/results_comparison.go, comparisonReader.readThroughHead).
//
// Of each row it answers whether the row is unattributed for issueKey (Unattributed): a row
// whose attribution is incomplete (attribution_complete false, UpsertPullRequestHead), crediting
// another issue or none, an unproven row among them, which reads incomplete. Such a row may be
// issueKey's pull request, since the source its write could not read, a commit of its whole
// history among them, may name issueKey, so the results read reads the commit through past it,
// and where it still stands after that read, answers the discovery failed, naming the read that
// left the row so where the row holds that read's stamp (Incomplete); a row the migration or the
// release before left incomplete, or one a write left incomplete because its recheck under the
// row's lock found the attribution overtaken (upsertPullRequestHeadInTx), holds none. A row
// attributed to issueKey is no such row, whatever its completeness: it is one of issueKey's heads,
// and where its credit is unproven, the read of issueKey's heads that names no commit reads it
// again (api's resolveUnproven), or reads it not known where it cannot (no GitHub App, a failed
// read of its heads, or a row whose stamp records a read GitHub refused within
// CommitPullSettledFor: refusedRecently), rather than the read of the commit.
//
// The rows are one statement over the rows the read sees, the request's answers laid on, so a
// read-only caller reads the completeness and the stamp its own answers lay as a writer's read
// reads the completeness and the stamp its store wrote.
//
// A closed-unmerged row is counted for nothing, as HeadAttributedTo counts it for nothing: it
// is no basis a result stands at, the reconcile keeps no such row in its passes
// (ListStalePullRequestHeads takes the open and the merged), and a pull request closed at a
// commit does not stop another being opened from the same head. Counting one would leave every
// result at that commit standing at no basis for good.
//
// repoFull is the repository, compared without case, as every other comparison of a repository
// here is: a row written from a `pull_request` envelope carries GitHub's own spelling of the
// repository (`Acme/Widgets`), while the results read is passed the lowercased spelling an issue's
// own repository and a project's default repository are stored under (refs.ExternalRepo), so an
// exact comparison would answer "no row" for a repository whose owner writes their name with
// capitals. The read is one index lookup on pull_request_heads_repo_head (migration
// 20261105112616), which is built on `(lower(repo), head_sha)` for that reason:
// pull_request_heads_issue_head is partial on `issue_key is not null` and keyed on the issue, so it
// serves no lookup by repository and head commit.
//
// answers is the caller's request's, as HeadsAttributedTo takes them: a head an earlier
// read-through of a read-only caller's request learned holds that read off GitHub, as the row a
// writer's read-through stored holds the writer's off. Of them it lays only the answers of the
// pull requests that can change its answer (storedAtAnswers), so a learn that reads many
// commits through lays each commit's few pull requests and not every head learned before it. Each
// call still unnests, sorts and aggregates every answer of the request to pick those
// (answered_heads and answer_places in answeredHeadsRelation), so one learn of N commits costs N
// times the request's answers.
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
// read sees with the request's answers laid on, and a commit no row heads is absent. A results read
// plans the commits it fetches by it, once for each repository and issue, before it asks GitHub
// about any (api's comparisonReader.prefetchCommitPulls); the walk that applies each answer still
// reads each commit's rows itself (HeadStoredAt), since a row can land at a commit between the two.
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

// scanStoredHead is the row rows is at as a StoredHead, its storedHeadColumns after the columns
// leading reads.
func scanStoredHead(rows pgx.Rows, leading ...any) (StoredHead, error) {
	var head StoredHead
	var by, cause *string
	var at *time.Time
	if err := rows.Scan(append(leading, &head.Number, &head.Unattributed, &by, &cause, &at)...); err != nil {
		return StoredHead{}, err
	}
	head.Incomplete = earlierReadOf(by, cause, at)
	return head, nil
}

// storedHeadColumns is what HeadStoredAt and HeadsStoredAt read of each row, $3 the asking issue:
// its number, whether it is unattributed for the issue, and the stamp of the read that left it so.
const storedHeadColumns = `number, not attribution_complete and issue_key is distinct from $3::text,
		attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at`

// headStoredAtQuery is HeadStoredAt's statement after its WITH list, $2 the commit.
var headStoredAtQuery = `
	select ` + storedHeadColumns + `
	from pull_request_heads
	where lower(repo) = lower($1) and head_sha = $2 and state in ('open', 'merged')
	order by number, repo`

// headStoredAtRead is headStoredAtQuery whole, for both callers.
var headStoredAtRead = newHeadsStatement("", headStoredAtQuery, 3, storedAtAnswers("= $2"))

// headsStoredAtQuery is HeadsStoredAt's statement after its WITH list, $2 the commits.
var headsStoredAtQuery = `
	select head_sha, ` + storedHeadColumns + `
	from pull_request_heads
	where lower(repo) = lower($1) and head_sha = any($2::text[]) and state in ('open', 'merged')
	order by head_sha, number, repo`

// headsStoredAtRead is headsStoredAtQuery whole, for both callers.
var headsStoredAtRead = newHeadsStatement("", headsStoredAtQuery, 3, storedAtAnswers("= any($2::text[])"))

// storedAtAnswers is the answers HeadStoredAt and HeadsStoredAt lay (answeredHeadsRelation's
// keeps), over one answer named `answer`, $1 the repository and commits the test of a head against
// the read's commits, `= $2` or `= any($2::text[])`: those of each pull request of the repository
// that an answer names at one of the commits, or one of whose rows stored under the answer's
// repository, in any case, heads one of them. Only these can change the answer: an answer can move
// a stored row's head off the commit, close it, or lay a newer answer it refuses on a row of
// another spelling of the repository, which then heads the commit under that row's spelling
// (storedHeadSpelling); and a pull request none of whose rows or answers heads the commit lays no
// row that heads it. The stored rows at the commits are read by an uncorrelated subquery over the
// columns pull_request_heads_repo_head is built on, (lower(repo), head_sha).
func storedAtAnswers(commits string) string {
	return `lower(answer.repo) = lower($1) and answer.head_sha ` + commits + `
	or (lower(answer.repo), answer.number) in (select lower(repo), number from public.pull_request_heads where lower(repo) = lower($1) and head_sha ` + commits + `)`
}

// storedHistory is what one pull request's stored row, as the reads of the caller's request see it
// (HeadAnswers), says of the whole history a write read (storedHistoryKeys): its base branch, the
// rule that judged it, whether its credit is proven (complete, with the marker), and the keys of the
// whole history its write read, with the head they were read at, nil where it holds none.
type storedHistory struct {
	baseRef  string
	rule     int
	proven   bool
	keys     *commitKeys
	keysHead string
}

// keysFor is the keys that stand in for the history of payload, GitHub's answer for the pull request
// the row is of, and nil where none does. The row's keys stand in only where it is proven
// (complete, with the marker) at payload's base branch and under AttributionRuleVersion, and its
// keys were read at payload's head: then they are the keys of the whole history a read at that
// head and base branch read, which a whole read now reads again unless the base branch has moved
// since in a way that changes which commits are the pull request's: it took in some of the head's
// commits (below), or it was reset or rebased, which adds commits. The stand-in is for the commit
// history alone: the attribution ranks its keys with the links, the cited issue, the branch, the
// title and the body of payload in the ranks' one order (headAttribution). It matches the base
// branch, not the base commit the process's memo keys on (CommitHistories), so a base that takes
// in some of the head's commits, as a stacked parent merged with a merge commit does, keeps the
// keys of the larger history until a write reads the history whole again at that head, or the
// head or the base branch moves.
func (r storedHistory) keysFor(payload pullRequestPayload) *commitKeys {
	if !r.proven || r.keys == nil || r.baseRef != payload.Base.Ref || r.rule != AttributionRuleVersion || r.keysHead != payload.Head.SHA {
		return nil
	}
	return r.keys
}

// storedHistoryKeysRelation and answeredHistoryKeysRelation are history_keys, the commit keys of
// each stored row as a read of the results path sees them, beside pull_request_heads in the two
// forms of storedHistoryKeysRead: the writer's, every stored row's keys; and the read-only
// caller's, the stored row's keys where the request's answers laid on it kept them (laid_heads'
// keys_kept, as upsertHeadKeys keeps them), and none where an answer moved its head or base or read
// the history, since a laid answer lays no key lists. A history an answer read is in the request's
// memo of its history reads (CommitMessageReads), so the read-only caller makes no call for it.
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
// repository (HeadWinsItsSpellings), with its base branch, its rule, whether a whole read stored
// its credit (attribution_whole_read: complete, with the marker; not headProven, which also
// trusts the safe sources) and the commit keys it holds (history_keys).
var storedHistoryKeysQuery = `
	select h.number, h.base_ref, h.attribution_rule, h.attribution_whole_read, k.trailer_keys, k.mention_keys, k.keys_head
	from pull_request_heads h
	left join history_keys k on k.repo = h.repo and k.number = h.number
	where lower(h.repo) = lower($1) and h.number = any($2::integer[]) and ` + HeadWinsItsSpellings

// storedHistoryKeysRead is storedHistoryKeysQuery whole, for both callers, laying the answers of the
// pull requests it reads alone.
var storedHistoryKeysRead = headsStatement{
	writer: "with recursive " + storedHeadsRelation + ",\n\t" + storedHistoryKeysRelation + "\n" + storedHistoryKeysQuery,
	answered: "with recursive " + answeredHeadsRelation(3, `lower(answer.repo) = lower($1) and answer.number = any($2::integer[])`) +
		",\n\t" + answeredHistoryKeysRelation + "\n" + storedHistoryKeysQuery,
}

// storedHistoryKeys is what the stored row of each of repoFull's pull requests numbers says of the
// whole history a write read (storedHistory), by number, one statement over the rows the caller's
// request sees, its answers laid on (HeadAnswers): what a commit-pulls read's pull requests' stored
// keys stand in for their histories from (readCommitPulls), and a failed history read's
// (headStandIn). A pull request that no row is stored for, and, for a read-only caller, that no
// answer of its request lays a row for, is not in the answer; a laid row with no stored keys
// answers no keys. Its failure is the database's (StoreReadError).
func storedHistoryKeys(ctx context.Context, q store.Queryer, repoFull string, numbers []int32, answers HeadAnswers) (map[int]storedHistory, error) {
	failed := func(err error) error {
		return &StoreReadError{Err: fmt.Errorf("read the stored histories of the pull requests of %s: %w", repoFull, err)}
	}
	query, args := storedHistoryKeysRead.query(answers, repoFull, numbers)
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
		if err := rows.Scan(&number, &row.baseRef, &row.rule, &row.proven, &trailers, &mentions, &keysHead); err != nil {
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
}

// StoreReadError is a read of Dispatch's own database that failed inside an attribution: of the
// stored rows of the pull requests it judges (storedHistoryKeys), or of the issues their candidates
// name (headAttribution). A commit-pulls read (ReadCommitPulls) answers it as it is, so its caller
// tells the database's failure from GitHub's (errors.As); a failure of GitHub's inside the same
// read, such as a rate limit its history read meets, is none.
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
// lists them) or a raised rule offers it, never on a timer. GitHub's `pull_request` events carry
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
//   - a refresh whose read of the commit messages failed: it stamps the row, so the commit
//     messages wait for the next event;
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
// (headReadConflict, and a refresh whose commit list GitHub failed to return now,
// readPullRequestHead). Only a reader of GitHub stamps attribution_rule and checked_at — the
// reconcile's own refresh (RefreshPullRequestHead), MarkPullRequestHeadChecked for a row it could
// not read at all, the read-through, and an envelope only when its payload was a complete read
// that said the state. So the refresh stamps a row at AttributionRuleVersion
// whether or not GitHub's answer attributed it, or let it read every source (but for a commit
// list GitHub failed to return now, above), and the row comes
// back only when a later write leaves it unread or a later build raises that constant, which is
// how a change to the attribution reaches the rows already stored, and how a column a merged row
// gains is filled: rule 6's refresh stores each merged row's merge commit and merge time from
// GitHub's answer (headRow, upsertHeadRow). The `checked_at is null` of the unread term keeps
// that bound: without it every row would come back every pass for ever.
//
// Each term of each select below is a partial index: pull_request_heads_open_stale (checked_at)
// where `state = 'open'`, pull_request_heads_merged_unread, which 20261128191029 rebuilds on
// `state = 'merged' and checked_at is null`, and pull_request_heads_merged_rule, 20261111060005.
// So each select is a bitmap of the indexes its own terms name and never a read of every row of
// the table: the open rows are only the pull requests not yet merged or closed.
//
// The rule half is read in a pass of its own, bounded by RejudgedHeadsPerPass, and the rest of
// limit goes to the rows a reader meets now, the rows a write left unread, whose read decides a
// live result or ends an offer. A production-shaped table was measured at 12,000 merged rows,
// against an installation's 5,000 reads an hour.
// That population is not a current API-call count: each refreshed row costs one pull-request read
// plus commit pages when no rank above commit trailers names an issue, even when title or body
// mentions already do (attributeHead), at most 100 commits per page. RejudgedHeadsPerPass bounds
// rows per pass, not calls per pass. At most one pass runs in each 4.5-minute period of the
// reconcile's lease; that row bound alone does not reserve API calls for live reads. It applies
// to the sum of the two selects, so a pass never offers more than limit rows. The rule half
// offers incomplete rows first, then open rows before merged ones, within that same bound: an
// incomplete row is one whose credit no whole read proved, every row 20261220230601 took trust from
// among them; one of a source a history can change is unproven, which its issue's default reads
// read again or read not known until a complete write proves it (any writer's: this pass, the
// merge window reconcile, the close step, an intake, the record-time read-through, or a writer's
// results read, through its discoveries or api's resolveUnproven); and an open row's head decides
// a live result and was stamped recently by its own events, so read-time order alone would leave
// it behind the merged backlog. That migration stamps at rule 15 the open and merged rows of the
// sources no history decides that rule 14 judged, so of the rows rule 14 judged the rule half
// offers the at-risk ones alone; a row below rule 14 is offered whatever its source, and a write of
// the release before, which stamps 14, only offers its row again.
func ListStalePullRequestHeads(ctx context.Context, pool *store.Pool, limit int) ([]PullRequestHead, error) {
	heads, err := listStaleHeads(ctx, pool, `
		select repo, number from pull_request_heads
		where (state = 'open' and checked_at is null)
		   or (state = 'merged' and checked_at is null)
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
		where (state = 'open' and attribution_rule < $1 and checked_at is not null)
		   or (state = 'merged' and attribution_rule < $1 and checked_at is not null)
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

// listStaleHeads reads one of ListStalePullRequestHeads's two selects.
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

// logHeadStamp writes, at Info through logger, the caller's, the line of the read ctx carries that
// stamps repoFull's pull request number with itself and cause (headStampMessage): its id
// (readIDAttrs), which the stamp names, and why, so a later read that names the stamp's read (api's
// earlier_log_id) finds the line. A caller writes it only where its stamp names the read.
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

// MarkPullRequestHeadChecked stamps checked_at on a row a refresh read but could not complete
// (freshPullRequestHead; stampRefusedWindowHead stamps a merge window repository's row for every
// refresh but the window's own owed read) — the repository unreadable, the pull request gone, or a
// name GitHub does not allow — so one unreadable pull request does not hold the reconcile's batch
// every pass. It stamps attribution_rule with it, from the constant and not from a parameter,
// since the row the caller could not read is one the current rule has now been offered: that is
// the same bound the refresh carries, and without it a merged row credited to nobody whose pull
// request is gone would come back to the merged arm every pass for ever. It reads no attribution,
// so it leaves the row's issue and its attribution_complete as the last write left them
// (UpsertPullRequestHead). An incomplete row takes, where cause names one, the read's stamp: the
// id ctx names where it names one (ReadIDOf: a results read's log_id, a reconcile pass's id, which
// its close step shares, or a merge window refresh's or pass's), now, and cause, why the read
// could not complete it. So a read that names the stamp names this read: another issue's default
// read that meets the row at a result's commit, a read that finds the merge with no time under
// the current rule, and, within CommitPullSettledFor, the credited issue's own default read of an
// unproven row, which reads it not known for this refusal (api's refusedRecently). A stamp that
// names the read (stampNamesRead) writes the read's line through logger (logHeadStamp).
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

// stampRefusedWindowHead preserves the delivery batch's stamp without changing
// an unread issue into a known lack of attribution in the merge window. A stamp that names the
// read writes the read's line through logger, as MarkPullRequestHeadChecked's does.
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

// pullRequestLink is pullRequestURLPattern for Go, over a link lowercased: the first source of the
// attribution compares a link with a pull request's URL lowercased (attributionCandidates).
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

// linkedPulls is the pull request each of urls is the own URL of: its repository's name and its
// number, in urls' order, matched as the attribution matches a link, without case. A URL that is
// no pull request's own URL names none.
func linkedPulls(urls []string) (repos []string, numbers []int64) {
	repos = make([]string, 0, len(urls))
	numbers = make([]int64, 0, len(urls))
	for _, url := range urls {
		part := pullRequestLink.FindStringSubmatch(strings.ToLower(url))
		if part == nil || part[2] == "." || part[2] == ".." {
			continue
		}
		// The pattern holds the number to nine digits, so it always parses.
		number, _ := strconv.ParseInt(part[3], 10, 64)
		repos = append(repos, part[1]+"/"+part[2])
		numbers = append(numbers, number)
	}
	return repos, numbers
}

// leaveHeadsUnread leaves unread the open or merged head row of each pull request repos[i] and
// numbers[i] name, a repository matched without case.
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

// linkedReadsOwed records link changes for configured pull requests unless they
// have merged. An open head is required to spend a read, not to record the change.
// The new generation keeps earlier reads from settling the change.
// At commit it wakes the repository's refresh ($4) and the evaluator ($5).
// The evaluator treats the issue as unread while the debt exists.
// The statement reads heads without a lock
// and writes its own rows in (repo, number) order.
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

// An older answer must not settle a failure that reached the canonical head after
// it. Keep an existing read's due time, including a link change due immediately.
const incompleteWindowAttribution = `
	with owed as (
		insert into pull_request_link_reads (repo, number, generation, due_at)
		values (lower($1), $2, nextval('pull_request_link_read_generations'), clock_timestamp() + $3::interval)
		on conflict (repo, number) do update set generation = excluded.generation
		returning repo
	)
	select pg_notify($4, '') from owed`

// oweWindowReads leaves a head unread and owes the window its link read when enabled.
// A transactional caller stops on the first error; the post-commit caller tries both writes.
func (a *Attributor) oweWindowReads(ctx context.Context, db refs.Execer, repo string, number int, stopOnError bool) (unread, owed error) {
	repos, numbers := []string{repo}, []int64{int64(number)}
	unread = leaveHeadsUnread(ctx, db, repos, numbers)
	if (stopOnError && unread != nil) || len(a.mergeWindow) == 0 {
		return unread, nil
	}
	_, owed = db.Exec(ctx, linkedReadsOwed, repos, numbers, a.mergeWindow, MergeWindowRefreshChannel, mergewindow.MergeWindowChannel)
	return unread, owed
}

// leaveUnreadIfOvertaken judges a refresh's pull request again once its write is in, from the
// facts its read of GitHub had and the database at the recheck (headAttribution, the rule the
// read's own attribution ran), and leaves the row unread where that answer differs from the one
// the write stored: something the attribution reads from Dispatch, an issue's links most often,
// changed between the read's attribution and its write. That change's own mark can find the row
// unread still, from the mark that asked for this read, and change nothing the delivery reconcile
// reads, and the write then stamps the row with what the change overtook; this check is what gets
// the row read again. For an open row of a repository the merge window runs for it also owes the
// window a new read (linkedReadsOwed), so the window's read that selected an older generation ends
// nothing. A change that commits after the check finds the row stamped, and its own mark leaves it
// unread, as its transaction owes the window its read. The row keeps what the write stored until
// the next read, which reads every source again, the commit messages included where the new
// answer wants them. A check that fails leaves the row unread too, since what it would have found
// is unknown. The check logs nothing: the read's own attribution logged what it passed over.
//
// A refused commit read is also applied to the recheck while commits could still decide, so a
// provisional title or body mention alone does not overtake the write. A source above commit
// trailers that names an issue can still overtake that refused read.
func (a *Attributor) leaveUnreadIfOvertaken(ctx context.Context, pool *store.Pool, read *headRead) error {
	again, err := a.headAttribution(ctx, silentLog, pool, nil, read.facts, read.headRepo)
	if read.commitReadRefused && again.commitMessagesCanDecide() {
		again.refuseCommitRead()
	}
	if err == nil && sameText(again.issueKey, read.head.IssueKey) && again.source == read.head.AttributionSource {
		return nil
	}
	unread, owed := a.oweWindowReads(ctx, pool, read.head.Repo, read.head.Number, false)
	return errors.Join(errors.Join(err, unread), owed)
}

// silentLog is a logger that writes nothing, for a judgement whose lines another call has
// written already.
var silentLog = slog.New(slog.DiscardHandler)

// mergedPullRequestSubject is the pull request number a merge GitHub itself wrote names in its
// commit's subject, in the two shapes GitHub writes: a squash merge, the merge queue's included,
// ends its subject with ` (#123)`, and a merge commit, the merge queue's included where it merges,
// begins `Merge pull request #123 from `. A number named anywhere else in a subject (`the harness
// of #2402 lands`) is a mention, and names no merge. Nine digits at most, as a pull request's link
// is read.
var mergedPullRequestSubject = regexp.MustCompile(`^Merge pull request #([1-9][0-9]{0,8}) from |\(#([1-9][0-9]{0,8})\)$`)

// pushMergedNumber is the number of the pull request a merge GitHub wrote names in subject
// (mergedPullRequestSubject), and zero where the subject is no such merge's.
func pushMergedNumber(subject string) int64 {
	match := mergedPullRequestSubject.FindStringSubmatch(strings.TrimSpace(subject))
	if match == nil {
		return 0
	}
	// The pattern holds the number to nine digits, so it always parses.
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

// headInOwnRepository reports whether a pull request's head branch lives in the repository the
// pull request is in, which is what GitHub's `head.repo.full_name` names. A head outside it is a
// fork's, and an answer that names no head repository at all — GitHub's null for a fork whose
// repository was deleted, or a `pull_request` envelope published before Dispatch carried the
// field — does not say that it is this repository, so neither one is.
func headInOwnRepository(repoFull, headRepo string) bool {
	return headRepo != "" && strings.EqualFold(headRepo, repoFull)
}

// headAttributionResult is one attribution attempt's answer: the issue it picked and the source
// that named it ("none" when none did), whether any rank it read names an issue Dispatch holds
// (named) and that rank, and the commit messages it read (nil when it read none, which a merge
// that follows reuses rather than paging them again). named ends the walk only when rank is
// above commit trailers; otherwise their read may still decide it. ownHead says whether the head
// is a branch of the pull request's own repository. complete says the attempt read enough to
// decide, and is the write's leave to replace a stored attribution: an envelope naming no head
// repository or a refused commit read makes the attempt incomplete, which adds no issue and
// deletes none (UpsertPullRequestHead). commitReadRefused says the commit read was wanted and
// GitHub refused it, which a successful read of a pull request with no commits does not say.
// commitReadUnanswered says GitHub failed to return that list now, any failure but those it
// refuses for good (commitReadRefusedForGood): the reconcile's refresh then writes the attempt
// with no read time (readPullRequestHead), as the intake and the read-through write every refused
// commit read. incompleteErr is why an incomplete attempt is so, the history read's error among
// them, which its write's stamp names (incompleteRead).
type headAttributionResult struct {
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

// commitMessagesCanDecide reports whether reading commit trailers could change the answer.
func (r *headAttributionResult) commitMessagesCanDecide() bool {
	return r.ownHead && !(r.named && r.rank < rankCommitTrailer)
}

// refuseCommitRead keeps an unread commit trailer from being replaced by a weaker mention.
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

// incompleteRead is the stamp an incomplete attempt's write carries (PullRequestHead.incomplete):
// the read by, at, and why the attempt is incomplete; none for a complete attempt.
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

// errEnvelopeBodyCut is why an envelope's attempt is incomplete where the listener cut its body
// (recordPullRequestHead).
var errEnvelopeBodyCut = errors.New("the envelope's body was cut, so a trailer past the cut may name another issue")

// commitReadRefusedForGood reports whether err, a failed read of a pull request's history, is
// GitHub's lasting answer, which the same read meets again: a *githubapp.StatusError
// CheckResponse made of a page whose status is no outage (httpoutage.Is counts a 5xx, a 408 and a
// 429, and attributeHead returns a rate limit before it calls this), a page past commitPageLimit
// (*githubapp.ResponseTooLargeError), a page that does not decode (githubapp.ErrCommitPageUndecodable),
// a repository the App cannot read (RepositoryUnreadable: githubapp.ErrNoInstallation or
// githubapp.ErrRepositoryUnreadable, which the intake's token mint answers), a history whose
// answers do not add up for a pull request that is not open (a *commitListIncompleteError that is
// Final), or a comparison past maxHistoryCommits (errHistoryTooLong): historyRefusedForGood. Every
// other failure is one a later read may answer: GitHub failing to return the history now (an
// outage status, a history that does not add up for an open pull request, whose head may move
// again, a timeout, and a transport failure that is no timeout, such as a refused dial, a reset or
// closed connection, a GOAWAY, a DNS failure or a body cut off mid-read, which readGitHubPage does
// not ask again for: retryGitHubPage), or the read's own end: its caller's deadline or
// cancellation, or a pool guard's refusal (poolguard.ForConcurrentRead).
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

// headAttribution resolves the issue a pull request belongs to from what GitHub said about it,
// through the same ranked candidates every other attribution reads
// (resolveAttributionCandidates): of the first rank that names an issue, the first candidate
// whose issue resolves to the repository the pull request is in (firstHeldCandidate). It holds
// the head to that repository too.
//
// Both holdings are what keep the results read honest. A pull request's title, body and branch
// are text any account that can open one writes, this row is written for any author and any
// repository the App watches, and an attributed row is exactly what a `before_merge` result's
// commit stands at (HeadAttributedTo), which is the reviewer's approval condition. So a pull
// request whose first source that names an issue names none that resolves here attributes
// nobody, rather than an issue a weaker source mentions; and neither does a pull request whose
// head is not in this repository, since on a public repository anyone may open one from a fork at
// any commit of their choosing — including an earlier one that already carries a recorded pass —
// and title it after an issue, which would make that commit a basis the recorded pass stands at
// again. Either way the row is still written, since the reconcile and the head itself are wanted
// either way, but with no issue and the source "none".
//
// The head is tested before any candidate is taken, since a fork's head attributes nobody
// whatever the title names. The verdict, the issue, its source and the reason, comes from the two
// functions every attribution that reads the text shares with the walk of the stored rows
// (attributedTo, attributionReasonOf), and the head's test rides back as ownHead, which with named
// and rank tells attributeHead whether reading commit trailers could still decide ahead of
// title/body mentions, and as complete, which is false when no head repository was named, since
// an envelope naming none may come from a publisher older than the field: that attempt may
// attribute nobody but delete nobody either. GitHub's own read of the pull request says which
// repository the head is in, a deleted fork's none, so the attribution of that read is complete
// (attributePayload). An envelope whose body the listener cut reads no text, and takes this
// answer for a fork's head without asking for it: complete, crediting nobody
// (recordPullRequestHead).
//
// A log line is written per call, not per attribution, to logger, the caller's: the fork's head
// names the first candidate it refused, and a pull request that passed candidates of its first
// source over names them and the issue it settled on, if any. attributeHead calls this a second
// time after reading the commit messages when no source above commit trailers named an issue.
//
// scope is the results read's (readScopeOf), whose candidates read for the same bound inputs it
// takes in place of a statement of its own: a read's commits name the same pull requests again
// and again. A check of inputs that must read them again, the write's own under the row's lock
// and the recheck of a refused read (leaveUnreadIfOvertaken), passes nil.
func (a *Attributor) headAttribution(ctx context.Context, logger *slog.Logger, db store.Queryer, scope *ReadScope, facts attributionFacts, headRepo string) (headAttributionResult, error) {
	attributed := headAttributionResult{
		ownHead:  headInOwnRepository(facts.Repo, headRepo),
		complete: headRepo != "",
	}
	if headRepo == "" {
		attributed.incompleteErr = errNoHeadRepository
	}
	inputs := attributionInputsFrom(facts)
	candidates, err := scope.attributionCandidates(ctx, candidatesKey(facts.Repo, facts.URL, inputs), func() ([]attributionCandidate, error) {
		candidates, err := a.resolveAttributionCandidates(ctx, db, facts.Repo, facts.URL, inputs)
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
			// A commit rank with no messages read is one stored keys decided (attributionFacts.historyKeys):
			// its input is named as the walk of the stored rows names it.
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
	// passedOver is every candidate ranked above the one taken, and every candidate when none
	// was held: the keys the log line below names. The candidates are the first source's alone
	// (attributionCandidates), so a later source's are never named.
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

// attributeHead reads the pull request's whole history (fetchCommitMessagesWithToken) when its
// commit trailers can still decide: no source above commit trailers has named an issue, even when
// title or body prose already mentions one. Links, a cited issue, the branch or a body trailer end
// the walk without that read, even when they credit nobody. A pull request whose head is not this
// repository's is not read at all: it attributes nobody whatever its commits say, which is
// headAttribution's own ownHead and not a second test here.
//
// A history read that fails or does not add up to the whole history answers nobody with source
// "none", incomplete and marked as refused (commitReadRefused) so leaveUnreadIfOvertaken applies
// the same rule, and marked as unanswered where GitHub failed to return it now, any failure but
// those it refuses for good (commitReadUnanswered, commitReadRefusedForGood). The intake and the
// refresh then judge the pull request from the commit keys of its stored whole read where they
// stand in (headStandIn), which gives a complete attribution. Where none do, the
// caller's write adds no issue and deletes none (UpsertPullRequestHead). The intake and the
// read-through carry no read time on it, and neither does a refresh for an unanswered read
// (readPullRequestHead): the row is left incomplete and unread, keeping its issue and its rule,
// for the reconcile's next pass to read again, but for an intake's event copy of the row's own
// second that agrees with its head and state, which keeps the row's read time (headLaidRules). A
// history GitHub refuses for good (a status that is no outage, a page past commitPageLimit, a page
// that does not decode, a repository the App cannot read, a closed or merged pull request's
// history that does not add up, one past maxHistoryCommits) the refresh stamps under the current
// rule, keeping the row's issue, so the row is not read again at every pass. A rate limit is
// returned rather than swallowed: the reconcile's refresh stops its batch on it, and the intake
// writes the envelope's row from the stored keys where they stand in, and else incomplete
// (recordPullRequestHead), so no caller persists an attribution the stored keys do not give and
// then stamps the row read. The read given up is written at Info, and so is a rate limit it
// returns, and noted on the attempt ctx carries (githubreads), which only the reconcile's leased
// pass carries: the intakes, the merge window and the results routes call this too, and their
// contexts carry none, so the note changes nothing there; a results read finds the error in its
// request's memo (CommitMessageReads.ReadError).
//
// Its lines go to logger, the caller's: the intake passes its own (intakeTuning.log), so they
// reach whoever reads that intake's lines; the reconcile its own (Reconcile.log) and the merge
// window reconcile its own (WindowReconcile.logger); the results reads their request memo's
// (CommitMessageReads.Logger), which names the read's log_id; and the record-time read-through
// (POST /results) and the close step (prclose, FreshPullRequestHead) slog.Default(). Those last
// lines carry no log_id, and a failed history read's line names its read by read_id: the request's
// log_id for the read-through, and the reconcile pass's id for the close step. The history's
// pages wait between their tries on waits, the caller's clock (readGitHubPage). messages is the
// results read's memo of its history reads, so one read reads one pull request's history at one
// head once however many of its commits name that pull request, but for a read whose caller went
// away under it, which a caller waiting on it reads again (CommitMessageReads.read), the intake's
// last read of a pull request's history for an `edited` envelope at that read's head and base
// (headCommitMessages.commitReads), and nil for every other caller. history is what the caller
// holds of the pull request: the head it writes, its count, base and head where it read the pull
// request, the intake's deadline of the read's own, whether a whole read fills the process's memo
// of whole histories and where it writes its history line (historyReadMessage); the read takes
// the memo itself (Attributor.WithCommitHistories).
//
// facts.historyKeys, the keys of a stored whole read at this head and base (storedHistory.keysFor),
// stand in for the history: the attribution judges with them and reads none.
func (a *Attributor) attributeHead(ctx context.Context, waits pageClock, logger *slog.Logger, pool *store.Pool, client *githubapp.Client, token func() (string, error), messages *CommitMessageReads, facts attributionFacts, headRepo string, number int, history historyOptions) (headAttributionResult, error) {
	attributed, err := a.headAttribution(ctx, logger, pool, readScopeOf(ctx), facts, headRepo)
	if err != nil || !attributed.commitMessagesCanDecide() || facts.historyKeys != nil {
		return attributed, err
	}
	owner, repo, err := refs.SplitGitHubRepo(facts.Repo)
	if err != nil {
		return headAttributionResult{source: string(sourceNone)}, err
	}
	read, readErr := a.readHistory(ctx, waits, client, token, messages, owner, repo, number, history)
	return a.attributeWithHistory(ctx, logger, pool, facts, headRepo, number, attributed, read, readErr)
}

// readHistory is the history attributeHead reads of owner/repo's pull request number, through
// messages, the process's memo of whole histories with it.
func (a *Attributor) readHistory(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), messages *CommitMessageReads, owner, repo string, number int, history historyOptions) ([]string, error) {
	history.memo = a.histories
	return messages.read(ctx, waits, client, token, owner, repo, number, history)
}

// attributeWithHistory is attributeHead's attribution once its history read answered read and
// readErr, from attributed, the attribution before it. A read that failed writes its line at Info
// with the id of the read it is part of (ReadIDOf, read_id), where ctx carries one. Where the write
// that follows leaves the row incomplete, its stamp names the same id (incompleteRead), so a later
// read that names the stamp finds this line by it: another issue's default read that meets the row
// at a result's commit (api's unattributedCauses), a read that finds the merge with no time (api's
// noMergeTime), and, where GitHub refused a refresh's history for good, the credited issue's own
// default read within CommitPullSettledFor (api's refusedRecently). A rate limit writes no row
// where a refresh or a commit-pulls read returns it, while the intake writes its row as for any
// failed read (recordPullRequestHead); a read-only caller writes none.
func (a *Attributor) attributeWithHistory(ctx context.Context, logger *slog.Logger, pool *store.Pool, facts attributionFacts, headRepo string, number int, attributed headAttributionResult, read []string, readErr error) (headAttributionResult, error) {
	if readErr != nil {
		if limited, ok := githubapp.AsRateLimit(readErr); ok {
			logger.Info("dispatch delivery: a pull request's history read met a rate limit",
				append([]any{"repo", facts.Repo, "number", number, "error", readErr}, readIDAttrs(ctx)...)...)
			return headAttributionResult{source: string(sourceNone)}, limited
		}
		logger.Info("dispatch delivery: a pull request head is attributed without its commit messages",
			append([]any{"repo", facts.Repo, "number", number, "error", readErr}, readIDAttrs(ctx)...)...)
		githubreads.NoteFailuref(ctx, "attribute the head of %s PR #%d without its commit messages: %w", facts.Repo, number, readErr)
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

// headStandIn is how a write whose history read failed (headAttributionResult.commitReadRefused:
// GitHub's failure, its refusal for good, or the rate limit the intake met) takes the commit keys
// of the pull request's stored whole read in place of the history: attributor judges with facts
// and headRepo, what the write's attribution read. judge records the keys it judged with and the
// attribution they gave. The refresh and the intake make one only once their history read has
// failed, before any transaction of their write, as a commit-pulls read reads the keys before it
// attributes (readCommitPulls): keys read at one head and base under one rule are the keys of that
// history, whatever the write then meets, and the recheck under the row's lock judges with them
// (headAttributionCheck, leaveUnreadIfOvertaken).
type headStandIn struct {
	attributor *Attributor
	facts      attributionFacts
	headRepo   string
	keys       *commitKeys
	judged     headAttributionResult
}

// judge reads, on q, the stored row of facts.Repo's pull request number as the caller's request
// sees the rows (answers), and where its keys stand in at headSHA on baseRef under
// AttributionRuleVersion (storedHistory.keysFor), judges the pull request from them:
// headAttribution ranks those keys with the facts' own links, cited issue, branch, title and body,
// as a commit-pulls read judges with them (readCommitPulls). It records the keys and that
// attribution, and leaves both unset where no keys stand in. A writer reads the stored rows on the
// pool and a read-only caller over its request's answers (readPullRequestHead), so both judge one
// row alike.
func (s *headStandIn) judge(ctx context.Context, q store.Queryer, answers HeadAnswers, number int, baseRef, headSHA string) error {
	stored, err := storedHistoryKeys(ctx, q, s.facts.Repo, []int32{int32(number)}, answers)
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

// headRow is the row one pull request GitHub answered makes, with the attribution the read
// reached: the one builder both GitHub readers below write through, so the two cannot drift.
// The rule that judged it is the write's own (UpsertPullRequestHead binds
// AttributionRuleVersion). The list form of a pull request carries merged_at but not merged, so
// a merge is read from whichever of the two GitHub sent; merged_at is also the time the row
// stores for the merge, so the reconcile's refresh of a merged row fills it (upsertHeadRow). An
// incomplete attribution's row carries the stamp of the read by that read at at
// (headAttributionResult.incompleteRead).
func headRow(repoFull string, payload pullRequestPayload, attributed headAttributionResult, checkedAt *time.Time, by string, at time.Time) PullRequestHead {
	head := PullRequestHead{
		Repo: repoFull, Number: payload.Number, HeadSHA: payload.Head.SHA, HeadRef: payload.Head.Ref,
		BaseRef: payload.Base.Ref, State: PullRequestHeadState(payload.State, payload.Merged || payload.MergedAt != nil),
		IssueKey: attributed.issueKey, AttributionSource: attributed.source, AttributionReason: attributed.reason,
		AttributionComplete: attributed.complete, Title: payload.Title, URL: payload.HTMLURL,
		EventAt: payload.UpdatedAt, CheckedAt: checkedAt, MergeCommitSHA: mergeCommitOf(payload),
		MergedAt: payload.MergedAt, incomplete: attributed.incompleteRead(by, at),
	}
	head.historyKeys, head.historyDecided = attributed.history()
	return head
}

// headRepositoryOf is the repository a pull request's head branch lives in, as the attribution
// reads it (headInOwnRepository): "" where GitHub names none (a deleted fork); repoFull, the name
// Dispatch stores the pull request under, where GitHub names the same repository for the head and
// for the base of this one answer, however GitHub spells it now; else the head's own name, a
// fork's. GitHub answers the names a repository has now, and follows a rename or a transfer from
// the old name with a redirect, so a pull request Dispatch stores under the old name reads its own
// head as another repository unless the two are compared within one answer.
func headRepositoryOf(payload pullRequestPayload, repoFull string) string {
	if payload.Head.Repo == nil {
		return ""
	}
	if base := payload.Base.Repo.FullName; base != "" && strings.EqualFold(payload.Head.Repo.FullName, base) {
		return repoFull
	}
	return payload.Head.Repo.FullName
}

// mergeCommitOf is the commit GitHub made when a pull request merged, as its answer names it,
// and "" where it names none. GitHub answers this field for an open pull request too, with the
// test merge it keeps for the mergeability check, so only a merged pull request's value says
// anything about a branch (UpsertPullRequestHead tests the state before it believes it).
func mergeCommitOf(payload pullRequestPayload) string {
	if payload.MergeCommitSHA == nil {
		return ""
	}
	return *payload.MergeCommitSHA
}

// attributePayload attributes one pull request GitHub answered: its payload's facts, the head
// repository it names (headRepositoryOf) and, where no source above commit trailers names an
// issue, its whole history at the payload's head, through messages, the results read's memo or
// nil (attributeHead), asking the App for a token before each page, as readGitHubPage's rule asks
// of a read of more than two requests. A payload of the pull request's own read (`GET pulls/{n}`)
// gives the history read its count, base and head; the list form of a commit's pull requests
// carries no count, and the history read reads the pull request where it needs them. Either form
// gives the process's memo of whole histories its base and head, which answer it before any page.
// readPullRequestHead builds its attribution here; readCommitPulls builds each of its own from the
// same parts (payloadRead, attributeHead or startHistories, payloadAttribution.finished). Its
// reads wait between their tries on waits, and its lines go to logger.
//
// stored is the keys of the pull request's stored whole read that stand in for its history
// (storedHistory.keysFor), nil where none does. writer is whether a whole read with no request's
// memo fills the process's memo; a read through messages fills it where messages is a writer's
// (CommitMessageReads.Writer). A read with no request's memo is a Delivery read or the
// record-time read-through's, and writes its line of calls to logger (historyReadMessage).
//
// An answer naming no head repository is a deleted fork's, and its attribution is complete: a
// head outside the pull request's own repository reads no commit messages, so its title, body and
// branch are every source it will ever have, and no later read can attribute it otherwise. Left
// incomplete, as an envelope naming none is (headAttribution), no read would ever complete its
// row, and the results read would take it on every read for a pull request whose attribution may
// yet name the result's issue (HeadStoredAt).
func (a *Attributor) attributePayload(ctx context.Context, waits pageClock, logger *slog.Logger, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads, writer bool, repoFull string, payload pullRequestPayload, stored *commitKeys) (headAttributionResult, error) {
	read := payloadRead(repoFull, payload, stored, messages == nil, writer, logger)
	attributed, err := a.attributeHead(ctx, waits, logger, pool, client, tokenFor(ctx, client, repoFull), messages, read.facts, read.headRepo, payload.Number, read.history)
	return read.finished(attributed, err)
}

// payloadAttribution is what attributePayload attributes one pull request GitHub answered from:
// its facts, the stored keys among them where they stand in, the repository its head lives in, and
// what its history read holds of it.
type payloadAttribution struct {
	facts    attributionFacts
	headRepo string
	history  historyOptions
}

// payloadRead is payload's attribution's inputs (payloadAttribution): delivery, a read with no
// request's memo, writes its line of calls to logger, and writer fills the process's memo.
func payloadRead(repoFull string, payload pullRequestPayload, stored *commitKeys, delivery, writer bool, logger *slog.Logger) payloadAttribution {
	read := payloadAttribution{facts: payloadFacts(repoFull, payload), headRepo: headRepositoryOf(payload, repoFull)}
	read.facts.historyKeys = stored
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

// finished is attributed and err as attributePayload answers them: complete where the answer names
// no head repository (a deleted fork's).
func (p payloadAttribution) finished(attributed headAttributionResult, err error) (headAttributionResult, error) {
	if err == nil && p.headRepo == "" {
		attributed.complete = true
	}
	return attributed, err
}

// tokenFor asks client for repoFull's installation token on ctx (mintToken), as each page of a
// history read does (readGitHubPage).
func tokenFor(ctx context.Context, client *githubapp.Client, repoFull string) func() (string, error) {
	return func() (string, error) {
		owner, repo, err := refs.SplitGitHubRepo(repoFull)
		if err != nil {
			return "", err
		}
		return mintToken(ctx, client, owner, repo)
	}
}

// payloadFacts is the four facts of a pull request GitHub answered that the attribution reads.
func payloadFacts(repoFull string, payload pullRequestPayload) attributionFacts {
	return attributionFacts{
		Repo: repoFull, URL: payload.HTMLURL, Title: payload.Title, Body: payload.Body,
		HeadRef: payload.Head.Ref,
	}
}

// RefreshPullRequestHead reads one pull request through the App and writes its head row, as the
// reconcile's per-row step does (refreshPullRequestHead): a results read's refresh of a merged row
// it orders or of an unproven row it reads again (api's refreshMerge, resolveUnproven). A pull
// request GitHub cannot find, and a repository the App cannot read (no installation, or a
// repository or resource its token is refused), leave the row as it is, stamped so the batch moves
// on and does not warn about the same row every pass, and come back as GitHub's refusal
// (PullRequestRefused), so a results read names the read GitHub refused; the reconcile's own
// refresh, which reads and stamps alike, answers no error for it (refreshPullRequestHead). A name
// GitHub does not allow (refs.SplitGitHubRepo's refs.ErrNotGitHubRepo) is stamped the same way,
// before any GitHub call, and comes back as that error, so the reconcile warns of the row on the
// pass that stamps it and not on every pass; a rate limit remains available through
// githubapp.AsRateLimit and stops the batch. A commit list GitHub fails to return, or refuses for
// good, is judged from the commit keys of the pull request's stored whole read where they stand in
// (headStandIn), which stores the row complete and read. Where none do, a commit list
// GitHub fails to return now, any failure but those it refuses for good (commitReadRefusedForGood),
// such as an outage status, a timeout or a broken connection, leaves the row incomplete and unread,
// keeping its issue and its rule, so the next pass reads it again (ListStalePullRequestHeads), as
// the intake leaves an envelope's row it could not complete; the refresh returns nil, since
// attributeHead noted the failure on the pass's attempt, and the merge window gets only its
// delayed link read for such an open row (freshPullRequestHead). A commit list GitHub refuses for
// good (a status that is no outage, a page past commitPageLimit, a page that does not decode, a
// repository the App cannot read) stamps the row under the current rule, and that write, being
// incomplete, leaves the issue the row holds standing, so the row is not read again at every
// pass; a later write that leaves it unread (UpsertPullRequestHead), an event or a link change,
// has it read again.
//
// repoFull is the key ListStalePullRequestHeads read off the row: the token is minted for it, the
// attribution holds the pull request's issue to it, and the row is written under it as it is
// given, on the row stored under another spelling of it where one is, which drops the row under
// repoFull (rekeyAndDropHead). The stamp stays on that key too, since that is the row the
// batch must stop offering.
//
// broker is the caller's, the results read's event broker, so a row this refresh re-judges under
// a newer attribution rule records the move on both issues (UpsertPullRequestHead).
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
// messages is the results read's memo of its history reads, so a refresh and a discovery of the
// same read read one pull request's history at one head once, but for a read whose caller went away
// under it, which a caller waiting on it reads again (CommitMessageReads.read), and nil for every
// other caller.
func (a *Attributor) RefreshPullRequestHead(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, broker *events.Broker, messages *CommitMessageReads,
	repoFull string, number int, now time.Time,
) error {
	read, err := a.freshPullRequestHead(ctx, a.waits, messages.logger(), pool, client, broker, messages, repoFull, number, now, false)
	if read.refusal != nil {
		return errors.Join(read.refusal, err)
	}
	return err
}

// FreshHead is one pull request as a read of GitHub answered it a moment ago, after its row was stored.
type FreshHead struct {
	PullRequestHead
	// HeadRepository is the repository GitHub names for the head branch, "" where it names none (a deleted fork).
	HeadRepository string
	// Locked reports whether the pull request conversation is locked.
	Locked bool
	// BaseArchived reports whether the base repository is archived.
	BaseArchived bool
	// CommitReadUnanswered reports that the attribution is incomplete because GitHub failed to
	// return the pull request's commit list now (an outage status, a timeout, a broken
	// connection), so a later read can complete it. It is false for a commit list GitHub refuses
	// for good (commitReadRefusedForGood), which the same read meets again.
	CommitReadUnanswered bool
}

// FromFork reports whether the head is outside the pull request's own repository, including a deleted fork.
func (h FreshHead) FromFork() bool { return !headInOwnRepository(h.Repo, h.HeadRepository) }

// FreshPullRequestHead reads and stores a pull request with the App's read token.
// If it only stamps an existing row, it returns no head and false.
// Callers can recognize rate limits with githubapp.AsRateLimit. Its reads wait between their
// tries on the Attributor's page clock, as RefreshPullRequestHead's do.
func (a *Attributor) FreshPullRequestHead(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, broker *events.Broker,
	repoFull string, number int, now time.Time,
) (FreshHead, bool, error) {
	read, err := a.freshPullRequestHead(ctx, a.waits, slog.Default(), pool, client, broker, nil, repoFull, number, now, false)
	return read.head, read.answered, err
}

func (a *Attributor) servesWindow(repo string) bool {
	return slices.ContainsFunc(a.mergeWindow, func(configured string) bool { return strings.EqualFold(configured, repo) })
}

// refreshPullRequestHead also reports whether the read completed attribution.
// A stamp-only answer or a payload missing a required attribution input does not
// settle the merge window's pending link read.
// An owed read keeps the generation it already holds so its refusal can delay it.
// Its reads wait between their tries on waits, the caller's clock: the reconcile's
// (Reconcile.clock) or the merge window reconcile's (WindowReconcile.clock), and its lines go to
// logger, the caller's. Neither shares a commit-message memo; RefreshPullRequestHead, the results
// route's, reads through freshPullRequestHead on the Attributor's page clock with the read's own.
func (a *Attributor) refreshPullRequestHead(
	ctx context.Context, waits pageClock, logger *slog.Logger, pool *store.Pool, client *githubapp.Client, broker *events.Broker,
	repoFull string, number int, now time.Time, owedRead bool,
) (attributed bool, err error) {
	read, err := a.freshPullRequestHead(ctx, waits, logger, pool, client, broker, nil, repoFull, number, now, owedRead)
	return read.answered && read.head.AttributionComplete, err
}

type headRefresh struct {
	head     FreshHead
	answered bool
	refusal  error
}

// freshPullRequestHead shares the write and attribution recheck between fresh
// close-step reads and the window's owed reads, which keep their selected generation.
// Its reads wait between their tries on waits, its lines go to logger, and its commit-message read
// goes through messages, the results read's memo or nil (readPullRequestHead).
func (a *Attributor) freshPullRequestHead(
	ctx context.Context, waits pageClock, logger *slog.Logger, pool *store.Pool, client *githubapp.Client, broker *events.Broker,
	messages *CommitMessageReads, repoFull string, number int, now time.Time, owedRead bool,
) (headRefresh, error) {
	read, stamp, err := a.readPullRequestHead(ctx, waits, logger, pool, client, messages, HeadAnswers{}, repoFull, number, now)
	if stamp {
		refused := errors.Join(read.refusal, err)
		if !owedRead && a.servesWindow(repoFull) {
			return headRefresh{refusal: read.refusal}, errors.Join(err, stampRefusedWindowHead(ctx, logger, pool, repoFull, number, now, refused))
		}
		return headRefresh{refusal: read.refusal}, errors.Join(err, MarkPullRequestHeadChecked(ctx, logger, pool, repoFull, number, now, refused))
	}
	if err != nil {
		return headRefresh{}, err
	}
	head := &read.head
	head.windowAttributionPending = !owedRead && head.State == "open" && !head.AttributionComplete &&
		a.servesWindow(head.Repo)
	if err := UpsertPullRequestHead(ctx, pool, broker, *head); err != nil {
		return headRefresh{}, err
	}
	if err := a.leaveUnreadIfOvertaken(ctx, pool, &read); err != nil {
		return headRefresh{}, err
	}
	return headRefresh{
		head: FreshHead{
			PullRequestHead:      *head,
			HeadRepository:       read.headRepo,
			Locked:               read.locked,
			BaseArchived:         read.baseArchived,
			CommitReadUnanswered: read.commitReadUnanswered,
		},
		answered: true,
	}, nil
}

// headRead holds the row from one GitHub read and the inputs for the writer's
// attribution recheck (leaveUnreadIfOvertaken).
type headRead struct {
	head              PullRequestHead
	refusal           error
	facts             attributionFacts
	headRepo          string
	commitReadRefused bool
	// commitReadUnanswered is attributeHead's: GitHub failed to return the commit list now.
	commitReadUnanswered bool
	// locked is the conversation lock from the fresh GitHub answer.
	locked bool
	// baseArchived is the base repository's archive flag from the fresh GitHub answer.
	baseArchived bool
}

// readPullRequestHead is the shared GitHub read of a refresh, whose reads wait between their
// tries on waits, whose lines go to logger and whose read of the pull request and of its history go
// through messages, the results read's memo or nil (CommitMessageReads.pullRequest,
// attributePayload): a merge-time refresh takes the pull request a history read of its request
// already read. A refresh with no memo is a Delivery read, whose whole history, where a comparison
// validated it (a pull request past the 250 commits GitHub lists), fills the process's memo of
// whole histories (CommitHistories). answers is the caller's request's (HeadAnswers), over which a
// failed history read's stand-in reads the stored rows (headStandIn.judge). stamp means that the
// caller must mark the existing row checked, without replacing it or recording its merge again.
func (a *Attributor) readPullRequestHead(
	ctx context.Context, waits pageClock, logger *slog.Logger, pool *store.Pool, client *githubapp.Client,
	messages *CommitMessageReads, answers HeadAnswers, repoFull string, number int, now time.Time,
) (headRead, bool, error) {
	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return headRead{}, true, err
	}
	if _, err := mintToken(ctx, client, owner, repo); err != nil {
		if RepositoryUnreadable(err) {
			return headRead{refusal: err}, true, nil
		}
		return headRead{}, false, fmt.Errorf("mint installation token for %s PR #%d: %w", repoFull, number, err)
	}
	token := func() (string, error) { return mintToken(ctx, client, owner, repo) }
	payload, _, err := messages.pullRequest(ctx, waits, client, token, owner, repo, number)
	if err != nil {
		if PullRequestRefused(err) {
			return headRead{refusal: err}, true, nil
		}
		return headRead{}, false, err
	}
	attributed, err := a.attributePayload(ctx, waits, logger, pool, client, messages, messages == nil, repoFull, payload, nil)
	if err != nil {
		return headRead{}, false, err
	}
	facts, headRepo := payloadFacts(repoFull, payload), headRepositoryOf(payload, repoFull)
	if attributed.commitReadRefused {
		stand := &headStandIn{attributor: a, facts: facts, headRepo: headRepo}
		if err := stand.judge(ctx, pool, answers, payload.Number, payload.Base.Ref, payload.Head.SHA); err != nil {
			return headRead{}, false, err
		}
		if stand.keys != nil {
			attributed, facts.historyKeys = stand.judged, stand.keys
		}
	}
	// A history read that failed is judged from the stored keys where they stand in (headStandIn),
	// which leaves the commit read neither refused nor unanswered, and the recheck
	// (leaveUnreadIfOvertaken) judges with those keys, which facts carry. Where none do, a commit
	// list GitHub failed to return now (commitReadUnanswered: any failure but those it refuses for
	// good) leaves the read with no read time, as the intake leaves an envelope's row it could not
	// complete, so freshPullRequestHead writes the row incomplete and unread: the upsert keeps the
	// stored issue and, with no read time, the stored attribution_rule, a new row is inserted unread
	// with no issue, and the next pass reads it again (UpsertPullRequestHead,
	// ListStalePullRequestHeads). An open row of a merge window's repository owes the window only its
	// delayed link read (windowAttributionPending), and the recheck applies the same refusal
	// (leaveUnreadIfOvertaken), so it agrees with the write unless a source above the commit trailers
	// overtook the read. attributeHead noted the failure on the pass's attempt (githubreads), so the
	// read returns no error. A commit list GitHub refused for good (commitReadRefusedForGood) is
	// stamped at now. The read hands the same classification to the close step
	// (FreshHead.CommitReadUnanswered), which waits on an unanswered read and defers a lasting
	// refusal.
	checkedAt := &now
	if attributed.commitReadUnanswered {
		checkedAt = nil
	}
	facts.CommitMessages = attributed.messages
	head := headRow(repoFull, payload, attributed, checkedAt, ReadIDOf(ctx), now)
	if head.State == "open" && a.readsMergeBotClaims(repoFull) {
		head.windowClaimKey, head.windowClaimRead = dispatchClaimKey(payload.Body), true
		head.windowClaimInRepo = headInOwnRepository(repoFull, headRepo)
	}
	return headRead{
		head:                 head,
		facts:                facts,
		headRepo:             headRepo,
		locked:               payload.Locked,
		baseArchived:         payload.Base.Repo.Archived,
		commitReadRefused:    attributed.commitReadRefused,
		commitReadUnanswered: attributed.commitReadUnanswered,
	}, false, nil
}

// ReadPullRequestHead reads exactly what RefreshPullRequestHead reads, but writes nothing.
// Its caller adds the answer to its request's HeadAnswers instead of the shared store, and a failed
// history read's stand-in reads the stored rows as those answers lay them (headStandIn.judge), as
// the request's other reads of them do. Where GitHub refuses the pull request or its repository,
// it answers the row as the request reads it, stamped with this read, writes the read's line
// through the memo's logger where the stamp names the read, as the writer's stamp does
// (logHeadStamp), and answers GitHub's refusal as its error, as RefreshPullRequestHead does. Its
// reads wait between their tries on the Attributor's page clock, as RefreshPullRequestHead's do,
// and its commit-message read goes through messages, the results read's memo, as
// RefreshPullRequestHead's.
func (a *Attributor) ReadPullRequestHead(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads,
	repoFull string, number int, now time.Time, answers HeadAnswers,
) (CommitPulls, error) {
	read, stamp, err := a.readPullRequestHead(ctx, a.waits, messages.logger(), pool, client, messages, answers, repoFull, number, now)
	if !stamp {
		if err != nil {
			return CommitPulls{}, err
		}
		return CommitPulls{Heads: []PullRequestHead{read.head}}, nil
	}
	refused := errors.Join(read.refusal, err)
	// Stamp the row the writer would now see, including this request's earlier answers.
	// No attribution, completeness, merge metadata or branch fact is replaced by a stale
	// physical row: the stamp carries the row's own, as MarkPullRequestHeadChecked keeps them,
	// and on an incomplete row the stamp of this read where GitHub's refusal names a cause.
	head, found, readErr := headForRefresh(ctx, pool, repoFull, number, answers)
	if readErr != nil || !found {
		return CommitPulls{}, errors.Join(refused, readErr)
	}
	head.CheckedAt = &now
	named := false
	if cause := causeText(refused); cause != "" && !head.AttributionComplete {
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
// (ErrPullRequestNotFound), or a repository the App cannot read (RepositoryUnreadable). The refresh
// stamps its row read for it, as the read GitHub refused.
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
// atHead is the difference between the two answers GitHub gives about a commit no pull request
// of Dispatch's heads. GitHub naming nothing leaves the question wide open — the pull request
// may open at that commit a moment later, which is the whole of what this read repairs — while
// GitHub naming a pull request whose head is another commit has answered it for now: the commit
// is behind that pull request, and only a pull request opened later can put a head back on it.
// So the read-time caller holds the pair off on either answer rather than asking again every
// CommitPullReadStaleAfter: until a head is written at the commit or a backstop of at most
// CommitPullHeldMost ends (CommitPullHeldUntil), where Dispatch hears the events that write such
// a head, and else for CommitPullSettledFor on the second answer (delivery.CommitPullReads.Settle).
// The rows written say nothing of it on their own: the row of a pull request whose head has
// moved on is written at the head it has now, not at the commit that was asked about.
//
// An attribution that fails part-way leaves the rows attributed before it written, as it always
// has, and answers its error. A write that fails stops the store and answers its error; by then
// every pull request GitHub named has been attributed, since the read comes first, so that
// failure can cost the commit-message reads of the pull requests after the failed row, which
// change nothing stored.
//
// It reads its histories in turn, with no request's memo (ReadCommitPulls), each under the history
// deadline ctx carries (WithHistoryDeadline), and every GitHub call it makes itself, the token
// mint's request included, under the GitHub deadline ctx carries (WithGitHubDeadline), both set by
// api's readThroughPullRequests. An installation lookup or grant read the client shares among its
// callers runs on a context of its own under a bound of its own (githubapp's ttlCache.get): at the
// deadline the read stops waiting for it while it goes on. A stored whole read stands in for a
// history as on the results path (storedHistoryKeys). A whole history it validates fills the
// process's memo, as a writer's read does (CommitHistories).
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

// CommitPulls is what one read of GitHub found for one commit (Attributor.ReadCommitPulls): the
// head row each pull request GitHub named would be written as, in the order GitHub named them,
// whether any of them has the commit as its head (AtHead), and whether any is of another
// repository than the one read (OtherBase). A writer's read stores it (StoreCommitPulls). A
// read-only caller's read passes it to the rest of its own request instead (HeadAnswers.Add),
// whose reads of the results path lay it on the stored rows (Branches.ApplyCommitOnBranch among
// them), so both reads answer alike.
type CommitPulls struct {
	Heads     []PullRequestHead
	AtHead    bool
	OtherBase bool
	// stamped carries only the checked marker of an unreadable existing row, not a new merge.
	stamped bool
}

// ReadCommitPulls is the read half of ReadThroughCommitPulls, and writes nothing: it asks GitHub
// for the pull requests of one commit (`GET /repos/{o}/{r}/commits/{sha}/pulls`) and answers the
// head row each one would be written as. An attribution that fails answers the rows attributed
// before it with its error, so a writer's read still stores those.
//
// Each row is attributed through all five sources, the pull request's whole history included
// (attributeHead), exactly as the envelope writer attributes one, where the commit keys of a stored
// row a whole history read proved at the pull request's head and base branch stand in for that
// history (below). Attributing from fewer and calling it complete
// would delete an attribution this read-through cannot make: the write carries the pull
// request's own updated_at, so it lands on a row a `pull_request` event or the reconcile
// attributed by its commit messages and would overwrite that issue with none.
// A row whose whole history could not be read is answered incomplete and with no read time
// instead: it keeps the attribution the row holds and leaves the row unread
// (UpsertPullRequestHead), so the reconcile reads it again, a merged row included, rather than
// this read-through standing as the last word. A complete row is stamped read at now.
//
// repoFull comes from outside — the repository the check's issue resolves to — and every row is
// keyed under it as it is given. Its reads wait between their tries on the Attributor's page
// clock (readGitHubPage, Attributor.WithPageWaits): the results routes, its callers, pass none.
//
// messages is the results read's memo of the history reads its attributions make, which a read's
// commit-pulls reads share, side by side and in turn, so one read reads one pull request's
// history at one head once, but for a read whose caller went away under it, which a caller waiting
// on it reads again (CommitMessageReads.read); the record-time read-through passes nil. answers
// is the caller's request's (HeadAnswers), which the read of the stored rows takes.
//
// Before it attributes the pull requests, the read reads their stored rows in one statement
// (storedHistoryKeys): a row a whole history read proved at a pull request's head and base, with
// its keys, stands in for that pull request's history read (storedHistory.keysFor), so no later
// commit-pulls read, a results read's or the record-time read-through's, reads that history again
// while the row stays proven at that head and base under AttributionRuleVersion; a refresh and the
// intake still read it, and take the keys only where their own read fails (headStandIn). A failure
// of that read, or of an attribution's read of the issues its candidates name, is the database's,
// and the read answers it as a StoreReadError.
//
// On a context that carries call slots (WithCallSlots), with a request's memo, the read reads the
// histories its pull requests need side by side: it attributes each from what GitHub answered for
// it, up to the first attribution that fails, starts the history of each whose commits can decide
// and whose stored keys do not stand in, in a goroutine of its own on a hold mark of its own
// (poolguard.ForConcurrentRead), through the request's memo, which keeps one read for each key but
// for a read whose caller went away under it, and then attributes them in GitHub's order, waiting
// for each history it needs. It never cancels a history it started, and returns only once every one
// of them has ended, on every path. Every other caller, the record-time read-through among them,
// reads its histories in turn.
func (a *Attributor) ReadCommitPulls(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads, answers HeadAnswers, repoFull, sha string, now time.Time,
) (CommitPulls, error) {
	return a.readCommitPulls(ctx, pool, client, messages, false, answers, repoFull, sha, now)
}

// readCommitPulls is ReadCommitPulls, writer saying whether a whole read with no request's memo
// fills the process's memo of whole histories: the record-time read-through's does. Its fetch of
// the commit's pull requests, whose pages the client mints a token for each, runs under the GitHub
// deadline ctx carries where it carries one (GitHubCall), the mint's own request included. An
// installation lookup or grant read that the client shares among its callers runs on a context of
// its own under a bound of its own (githubapp's ttlCache.get), and at the deadline the fetch stops
// waiting for it.
func (a *Attributor) readCommitPulls(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads, writer bool, answers HeadAnswers, repoFull, sha string, now time.Time,
) (CommitPulls, error) {
	owner, repo, _, err := repositoryRead(ctx, client, repoFull)
	if err != nil {
		return CommitPulls{}, err
	}
	fetch, done := GitHubCall(ctx)
	payloads, err := fetchCommitPullPayloads(fetch, a.waits, client, owner, repo, sha)
	err = done(err)
	if err != nil || len(payloads) == 0 {
		return CommitPulls{}, err
	}
	numbers := make([]int32, len(payloads))
	for index, payload := range payloads {
		numbers[index] = int32(payload.Number)
	}
	stored, err := storedHistoryKeys(ctx, pool, repoFull, numbers, answers)
	if err != nil {
		return CommitPulls{}, err
	}
	reads := make([]payloadAttribution, len(payloads))
	for index, payload := range payloads {
		reads[index] = payloadRead(repoFull, payload, stored[payload.Number].keysFor(payload), messages == nil, writer, messages.logger())
	}
	attribute := func(index int) (headAttributionResult, error) {
		read := reads[index]
		attributed, err := a.attributeHead(ctx, a.waits, messages.logger(), pool, client, tokenFor(ctx, client, repoFull), messages,
			read.facts, read.headRepo, payloads[index].Number, read.history)
		return read.finished(attributed, err)
	}
	if messages != nil && hasCallSlots(ctx) {
		histories := a.startHistories(ctx, pool, client, messages, owner, repo, payloads, reads)
		defer histories.started.Wait()
		attribute = histories.attribute
	}
	var pulls CommitPulls
	for index, payload := range payloads {
		if payload.Head.SHA == sha {
			pulls.AtHead = true
		}
		if base := payload.Base.Repo.FullName; base == "" || !strings.EqualFold(base, repoFull) {
			pulls.OtherBase = true
		}
		attributed, err := attribute(index)
		if err != nil {
			return pulls, err
		}
		head := headRow(repoFull, payload, attributed, nil, ReadIDOf(ctx), now)
		if attributed.complete {
			facts := reads[index].facts
			facts.CommitMessages = attributed.messages
			head.CheckedAt = &now
			head.attributionCheck = &headAttributionCheck{attributor: a, facts: facts, headRepo: reads[index].headRepo}
		}
		pulls.Heads = append(pulls.Heads, head)
	}
	return pulls, nil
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
// keys do not stand in, each in a goroutine of its own, through messages. It stops at the first
// attribution that fails, which ends the read.
func (a *Attributor) startHistories(ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads,
	owner, repo string, payloads []pullRequestPayload, reads []payloadAttribution,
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
			history.messages, history.err = a.readHistory(readCtx, a.waits, client, tokenFor(readCtx, client, owner+"/"+repo), messages,
				owner, repo, payloads[index].Number, read.history)
		}()
	}
	return s
}

// attribute is the attribution of the pull request at index, which startHistories reached: its
// attribution from what GitHub answered for it, with its history once that has ended where it
// started one.
func (s *sideBySideHistories) attribute(index int) (headAttributionResult, error) {
	read := s.reads[index]
	attributed, err := s.first[index], s.errs[index]
	if err == nil {
		if history := s.histories[index]; history != nil {
			<-history.done
			attributed, err = s.attributor.attributeWithHistory(s.ctx, s.logger, s.pool, read.facts, read.headRepo, s.payloads[index].Number,
				attributed, history.messages, history.err)
		}
	}
	return read.finished(attributed, err)
}

// StoreCommitPulls is the store half of ReadThroughCommitPulls: it writes each head row pulls
// holds, in order, under the repository its read was asked under, as it is given, on the row
// stored under another spelling of it where one is, which drops the row under that repository
// (rekeyAndDropHead). Each write records its attribution move through broker and a merge's
// branch answer with it (UpsertPullRequestHead). It answers how many rows it wrote, and stops at
// the first write that fails.
//
// written is the results read's memo of the rows it wrote (ReadScope), nil for every other caller.
// A row whose facts, all but its read time, are the ones the read last wrote for its pull request
// is not written again: the commits a read stores name the same pull requests over and over, with
// the same facts. It still counts as written, since the caller's settle and what it learned rest
// on that count (api's comparisonReader.storeClaimed).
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

// mergeLearnedOnBranch is whether StoreCommitPulls, storing the answers of the caller's request,
// would record sha as on branch of repoFull: the yes UpsertPullRequestHead writes for a merged pull
// request's merge commit on its base branch (seedsBranch), whether or not its event-time guard
// applies the head row, compared as branch_commits keys it, the repository without case and the
// branch and the commit exactly (readBranchCommit).
func mergeLearnedOnBranch(answers HeadAnswers, repoFull, branch, sha string) bool {
	for _, head := range answers.merges {
		if strings.EqualFold(head.Repo, repoFull) && head.BaseRef == branch && head.MergeCommitSHA == sha {
			return true
		}
	}
	return false
}

// recordPullRequestHead writes the head row one `pull_request` envelope reports, whatever its
// action, author or repository, and answers the commit messages it read, nil when it read none.
// It runs before the merge-only guard in handlePullRequestEnvelope, so an `opened`,
// `synchronize`, `reopened` or `edited` event — which the delivery timeline ignores — still
// moves the head a check result is measured against.
//
// The envelope carries the title, body, branch and head commit. The pull request's whole history
// at that head is read when no rank above commit trailers names an issue, even when the title or
// body already mentions one (attributeHead): commit trailers rank above those mentions. The read
// costs a call per try of each page of its commit list and, where that list reaches the 250
// commits GitHub lists, of its read of the pull request and, past them, of its comparison's pages,
// two at a time after page 1 (intakeHistoryWidth), which the process's memo of whole histories may
// answer instead, all under a deadline of its own inside the handler's
// (intakeTuning.historyTimeout), so the head write keeps its time. The installation token each
// page asks for is minted on the handler's context, outside that deadline. A merge that follows
// reuses the history rather than reading it again (completePullRequest). A history read that
// fails, a rate limit among them, or that does not add up to the whole history, is judged from the
// commit keys of the pull request's stored whole read where they stand in at the envelope's head
// and base (headStandIn). Where none do, it makes the write incomplete, which adds no issue,
// deletes no attribution the row already carries, records its incompleteness for a later full read
// (attribution_complete, which the results read reads through HeadStoredAt) and leaves the row
// unread (UpsertPullRequestHead), but for an event's copy of the row's own second that agrees with
// its head and state, which keeps the row's read time (headLaidRules); so the reconcile's own read
// decides an unread row, a merged row included (ListStalePullRequestHeads). The reconcile's refresh
// stops its batch on a rate limit; here the envelope is acknowledged rather than handed back,
// since every redelivery would spend the limit over again, and its write is not dropped, since a
// merged row would then keep the issue and the read time of the read before it, and no pass would
// offer it again.
//
// The envelope also carries the head's own repository (`head_repo`), which the attribution
// holds the head to. An envelope that does not name it — one a publisher older than this field
// made — attributes nobody, since a head that cannot be shown to be this repository's is a
// fork's as far as Dispatch knows. That write is incomplete too: it leaves any attribution an
// earlier, fuller read stored intact, rather than clearing it based on a missing field.
// A later read of GitHub names the head's repository, a deleted fork's none, so the full
// attribution can decide the row (attributePayload).
//
// The envelope's own `repo` comes from outside — the topic a publisher built — and the row is
// written under it as it is given. It is also what the head is held to (headInOwnRepository).
//
// A delivery that wrote the head before (effectClaimed, effectPullRequestHead) writes nothing
// again and reads nothing for it: its write would claim nothing and so write nothing
// (upsertPullRequestHead), and the attribution before it can page the pull request's commits
// from GitHub, a read a redelivery would spend for nothing. A merge whose CI runs could not be
// kept is handed back for redelivery after its head write landed (errMergedHeadCINotKept).
//
// The split, the claim's read, the attribution and the write can fail here, and each failure is
// marked, or left bare, by what a redelivery of the envelope would do with it
// (markHeadNotStored, ErrHeadNotStored). The claim's read and the attribution's read of Postgres
// come before the head row is written, so their failure loses the head row exactly as a refused
// insert does and is marked. The split this function makes for itself is the one failure it
// returns bare: a name that is not `owner/repo` is malformed in the envelope, so the next delivery
// of the same envelope carries the same name and would fail on it again.
func (in *Intake) recordPullRequestHead(ctx context.Context, payload map[string]string, number int) ([]string, error) {
	repoFull := payload["repo"]
	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return nil, err
	}
	if written, err := effectClaimed(ctx, in.pool, effectPullRequestHead); err != nil {
		return nil, markHeadNotStored(fmt.Errorf("read whether the delivery wrote the head of %s#%d: %w", repoFull, number, err))
	} else if written {
		return nil, nil
	}
	// An envelope carries at most 2048 runes of the body and says so in body_truncated: a trailer
	// past the cut may override an issue mentioned before it. A truncated body therefore cannot
	// decide attribution for a head in this repository: its write is incomplete, and where it
	// leaves the row unread, the reconcile's read of the whole pull request decides at its next pass
	// (ListStalePullRequestHeads), one read however many cut envelopes reached it, plus commit
	// pages where no higher rank decides (attributeHead). Reading the whole pull request here would
	// spend a GitHub call on every such envelope; a refused or rate-limited read would still leave
	// the attribution incomplete.
	//
	// A head outside this repository is the exception (headInOwnRepository). It attributes nobody
	// whatever its title, body or branch say (headAttribution), so the cut hides no source from it,
	// and its write is the complete one its whole body would make, credited to nobody.
	// Left incomplete, the row would hold every issue whose result is at its head not known
	// (HeadStoredAt), and any account can open such a pull request at any commit. A cut envelope of
	// a head of this repository, or of one naming no head repository, stays incomplete.
	facts := attributionFacts{
		Repo: repoFull, URL: payload["url"], Title: payload["title"], Body: payload["body"],
		HeadRef: payload["head_ref"],
	}
	headRepo := payload["head_repo"]
	attributed := headAttributionResult{source: string(sourceNone)}
	if payload["body_truncated"] == "true" {
		attributed.complete = headRepo != "" && !headInOwnRepository(repoFull, headRepo)
		attributed.incompleteErr = errEnvelopeBodyCut
	} else {
		// An `edited` envelope at the head and base of this intake's last read of the pull
		// request's history takes that read's messages, since an edit changes no commit
		// (headCommitMessages); each read whose messages fit headCommitMemoReadBytes is kept for
		// the next edit while the memo's bound (headCommitMemoBytes) and the process hold it.
		attributed, err = in.attributor.attributeHead(ctx, in.clock, in.tuning.log, in.pool, in.github,
			func() (string, error) { return in.github.RepositoryToken(ctx, owner, repo) },
			in.headCommits.commitReads(repoFull, number, payload), facts, headRepo, number,
			historyOptions{head: payload["head_sha"], fills: true, logger: in.tuning.log, bound: func(ctx context.Context) (context.Context, context.CancelFunc) {
				return in.clock.WithTimeout(ctx, in.tuning.historyTimeout())
			}})
		if limited, ok := githubapp.AsRateLimit(err); ok {
			in.tuning.log.Warn("dispatch delivery: a pull request head is written without its commit messages: rate limit",
				"repo", repoFull, "number", number, "error", limited)
			attributed, err = headAttributionResult{source: string(sourceNone), commitReadRefused: true, incompleteErr: err}, nil
		}
		if err != nil {
			return nil, markHeadNotStored(err)
		}
		if attributed.commitReadRefused {
			stand := &headStandIn{attributor: in.attributor, facts: facts, headRepo: headRepo}
			if err := stand.judge(ctx, in.pool, HeadAnswers{}, number, payload["base_ref"], payload["head_sha"]); err != nil {
				return nil, markHeadNotStored(err)
			}
			if stand.keys != nil {
				attributed, facts.historyKeys = stand.judged, stand.keys
			}
		}
		if attributed.messages != nil && payload["head_sha"] != "" {
			in.headCommits.keep(repoFull, number, payload["head_sha"], payload["base_ref"], attributed.messages)
		}
	}
	// The envelope is itself a fresh read of the head, so the row is stamped read and the
	// reconcile need not read the pull request and any required commit pages again — unless the
	// read was incomplete, because the commit messages were wanted and could not be had and no
	// stored keys stood in for them (headStandIn), the envelope named no head repository or its body
	// was cut from a head of this repository, which leaves the row unread for the next pass to
	// settle, or the envelope does not say the state (envelopeHeadState), which leaves the row unread
	// for the next pass too. headLaidRules decides whether this event's stamp can replace the one
	// the row holds.
	state, stated := envelopeHeadState(payload)
	var checkedAt *time.Time
	if attributed.complete && stated {
		now := time.Now()
		checkedAt = &now
	}
	var check *headAttributionCheck
	if attributed.complete {
		facts.CommitMessages = attributed.messages
		check = &headAttributionCheck{attributor: in.attributor, facts: facts, headRepo: headRepo}
	}
	before, reopened := envelopeHeadMove(payload)
	// An envelope that names no head repository cannot say whether the claim is a fork's, so it
	// leaves the claim unread for the window's read of the pull request.
	var claim string
	claimRead := state == "open" && payload["body_truncated"] != "true" && headRepo != "" && in.attributor.readsMergeBotClaims(repoFull)
	if claimRead {
		claim = dispatchClaimKey(facts.Body)
	}
	head := PullRequestHead{
		Repo: repoFull, Number: number, HeadSHA: payload["head_sha"], HeadRef: payload["head_ref"],
		BaseRef: payload["base_ref"], State: state,
		IssueKey: attributed.issueKey, AttributionSource: attributed.source, AttributionReason: attributed.reason,
		AttributionComplete: attributed.complete, Title: payload["title"], URL: payload["url"],
		EventAt: envelopeTime(payload["updated_at"]), CheckedAt: checkedAt,
		MergeCommitSHA: payload["merge_commit_sha"], MergedAt: envelopeTime(payload["merged_at"]),
		FromEvent: true, Before: before, Reopened: reopened, attributionCheck: check,
		windowClaimKey: claim, windowClaimRead: claimRead, windowClaimInRepo: headInOwnRepository(repoFull, headRepo),
		incomplete: attributed.incompleteRead(ReadIDOf(ctx), time.Now()),
	}
	head.historyKeys, head.historyDecided = attributed.history()
	written, err := upsertPullRequestHead(ctx, in.pool, in.events, head)
	if err != nil {
		return attributed.messages, err
	}
	// A cut body and a missing head repository leave the attribution incomplete with no read of
	// GitHub's that writes a line of its own, as a failed history read does (attributeWithHistory).
	// The stamp names the read only where the write applied and ctx named the delivery.
	cutOrHeadless := errors.Is(attributed.incompleteErr, errEnvelopeBodyCut) || errors.Is(attributed.incompleteErr, errNoHeadRepository)
	if written.applied && head.incomplete.By != "" && cutOrHeadless {
		logHeadStamp(ctx, in.tuning.log, repoFull, number, attributed.incompleteErr)
	}
	return attributed.messages, nil
}

// envelopeTime reads an envelope's RFC3339 timestamp; an absent or malformed one is no time,
// which the upsert treats as "apply this write".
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
