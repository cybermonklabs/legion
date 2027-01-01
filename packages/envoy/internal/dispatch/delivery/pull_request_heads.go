package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PullRequestHead is one pull request's current head, as pull_request_heads stores it, and the
// one shape every writer of that row fills in (UpsertPullRequestHead).
//
// HeldRepositoryID is GitHub's id of the head repository a pull request held to its head
// repository is attributed by (pullIdentity.storedHeldID: a parent's pull request read through the
// fork its head is in), and 0 for every other pull request and where the read named no id of the
// head. The write stores it as held_repository_id, null for 0, and the pass over stored rows holds
// the pull request by it in place of PullRepositoryID (attributionRowColumns).
type PullRequestHead struct {
	Repo                     string
	Number                   int
	HeadSHA                  string
	PullRepositoryID         int64
	PullRequestID            int64
	HeldRepositoryID         int64
	HeadRef                  string
	VerifiedHeadRepository   string
	PullRequestAuthor        string
	BaseRef                  string
	BaseSHA                  string
	State                    string
	IssueKey                 *string
	AttributionSource        string
	AttributionReason        string
	AttributionComplete      bool
	Title                    string
	URL                      string
	EventAt                  *time.Time
	CheckedAt                *time.Time
	MergeCommitSHA           string
	MergedAt                 *time.Time
	ReadVia                  string
	HeadRepo                 string
	HeadRepoID               int64
	FromEvent                bool
	Before                   string
	Reopened                 bool
	headRepositoryDeleted    bool
	attributionCheck         *headAttributionCheck
	identity                 *headIdentityCheck
	refusedRepositoryID      *int64
	preserveProviderIDs      bool
	windowClaimKey           string
	windowClaimRead          bool
	windowClaimInRepo        bool
	eventOnly                bool
	windowAttributionPending bool
	ciForkRepair             string
	commitKeys               *headCommitKeys
	readInputs               *string
	keep                     *keptRead
	keptRule                 *int
	unreadMarks              int64
	keptForID                bool
	creditableByID           bool
	owesRead                 bool
	commitRead               bool
	taskBaseDue              bool
	taskBase                 *taskPullBaseRead
}

func (h PullRequestHead) attributionRules() (credited, uncredited int) {
	if h.keptRule != nil {
		return *h.keptRule, *h.keptRule
	}
	credited, uncredited = AttributionRuleVersion, AttributionRuleVersion
	if h.keptForID || h.owesRead {
		credited = attributionRuleUnidentified
	}
	switch {
	case h.owesRead:
		uncredited = attributionRuleUnidentified
	case h.creditableByID:
		uncredited = attributionRuleUncredited
	}
	return credited, uncredited
}

type headIdentityCheck struct {
	in    identityIn
	first identityOut
}

type headAttributionCheck struct {
	attributor        *Attributor
	facts             attributionFacts
	headRepo          string
	readVia           string
	commitReadRefused bool
	// holdsNone: the write's verdict is holdNone's, so commits that could decide decide nothing.
	holdsNone bool
}

func (c *headAttributionCheck) judge(ctx context.Context, db store.Queryer, row PullRequestKey, lockedReadVia string, issue *string, source string) (again headAttributionResult, overtaken bool, err error) {
	facts := c.facts
	facts.row = row
	if again, err = c.attributor.headAttribution(ctx, silentLog, db, facts, c.headRepo); err != nil {
		return again, false, err
	}
	if c.commitReadRefused && again.commitMessagesCanDecide() {
		again.refuseCommitRead()
	}
	if c.holdsNone && again.commitMessagesCanDecide() {
		again.holdNone(row.Repo, c.headRepo)
	}
	overtaken = !sameText(again.issueKey, issue) || again.source != source || c.readVia != "" && c.readVia != lockedReadVia
	return again, overtaken, nil
}

type keptRead struct {
	digest         string
	named          bool
	heldID, pullID int64
	// stands keeps the row's attribution as it stands, whatever read made it (readStandingHead):
	// the verdict of a read of the pull request main kept under its fork, where main's own read was
	// refused and left that row as it was (headAttributionResult.keepStored).
	stands bool
	// ownRepository marks a write whose source names the pull request's own repository as its
	// head (headIdentity: identitySame, no fork). The head repository rule (headRepositoryRule)
	// changes no verdict of such a pull request, so a row that rule 22 (AttributionGitHubReadRule)
	// judged at the same head and inputs keeps its read, as main keeps it, and the write stamps it
	// under AttributionRuleVersion with no GitHub request. That holds also for a row the settle
	// does not stamp (sameRepositoryRuleRaiseProof): the write's own source is the proof.
	ownRepository bool
}

var keptHeadRead = `
	select issue_key, attribution_source, attribution_complete, checked_at from pull_request_heads
	where lower(repo) = lower($1) and number = $2 and head_sha = $3 and base_ref = $4
		and checked_at is not null and attribution_complete
		and (attribution_rule = $5 or ($9::boolean and attribution_rule = $10::integer))
		and not ` + anotherPullRequest("pull_request_id", "$8::bigint") + `
		and (read_inputs_digest = $6
			or (read_inputs_digest is null and attribution_source = 'commit_message' and not $7::boolean))
	for no key update`

type keptAttribution struct {
	issueKey  *string
	source    string
	complete  bool
	checkedAt *time.Time
	// rule is the row's attribution rule, which a standing keep writes back (keptRead.stands).
	rule   int
	stands bool
}

var standingHeadRead = `
	select issue_key, attribution_source, attribution_complete, checked_at, attribution_rule from pull_request_heads
	where lower(repo) = lower($1) and number = $2
		and not ` + anotherPullRequest("pull_request_id", "$3::bigint") + `
	for no key update`

// readStandingHead reads, under the row's lock, the attribution repo#number stands at, for a
// standing keep (keptRead.stands): its issue, source, completeness and rule, which the write keeps.
func readStandingHead(ctx context.Context, tx pgx.Tx, repo string, number int, pullID int64) (*keptAttribution, error) {
	stored := keptAttribution{stands: true}
	var found bool
	if err := store.ReadLockedRows(ctx, tx, func(row pgx.CollectableRow) error {
		found = true
		return row.Scan(&stored.issueKey, &stored.source, &stored.complete, &stored.checkedAt, &stored.rule)
	}, standingHeadRead, repo, number, pullID); err != nil {
		return nil, fmt.Errorf("read the attribution the row of %s#%d stands at: %w", repo, number, err)
	}
	if !found {
		return nil, nil
	}
	return &stored, nil
}

var standsForNoInputs = ""

func readKeptHead(ctx context.Context, tx pgx.Tx, repo string, number int, head, base string, kept keptRead) (*keptAttribution, error) {
	if kept.stands {
		return readStandingHead(ctx, tx, repo, number, kept.pullID)
	}
	var stored keptAttribution
	var found bool
	if err := store.ReadLockedRows(ctx, tx, func(row pgx.CollectableRow) error {
		found = true
		return row.Scan(&stored.issueKey, &stored.source, &stored.complete, &stored.checkedAt)
	}, keptHeadRead, repo, number, head, base, AttributionRuleVersion, kept.digest, kept.named, kept.pullID,
		kept.ownRepository, AttributionGitHubReadRule); err != nil {
		return nil, fmt.Errorf("read whether the row of %s#%d keeps its read at %s: %w", repo, number, head, err)
	}
	if !found {
		return nil, nil
	}
	if stored.issueKey != nil {
		if held, _, err := RepositoryIDHeld(ctx, tx, *stored.issueKey, kept.heldID); err != nil || !held {
			return nil, err
		}
	}
	return &stored, nil
}

func readKeptHeadAlone(ctx context.Context, pool *store.Pool, repo string, number int, head, base string, kept keptRead) (stored *keptAttribution, err error) {
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		stored, err = readKeptHead(ctx, tx, repo, number, head, base, kept)
		return err
	})
	return stored, err
}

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
// a branch of this repository from a fork's and so attributes nobody; one whose commit-message
// read failed or ran past its deadline, which includes a rate limit for an envelope
// (recordPullRequestHead), while a rate limit stops the reconcile's batch and writes nothing
// (attributeHead); and an envelope of a head of this repository whose body the listener cut and
// that carries no inputs of the whole body of this build's parser (`body_inputs`, which an older
// listener sends none of), which attributes nothing (recordPullRequestHead). Each saw less of the
// pull request than the read that stored the row's issue may have, so it never replaces that
// issue, and the issue's results at its head keep their basis until a full read decides. An
// incomplete write never carries an issue of its own, so keeping the stored pair costs it nothing.
// A write that did read every source and found nobody is complete, and clears: GitHub's answer is
// the whole truth about the row. A cut envelope of a fork's head can be complete because the
// fork's body is not a source of issue credit. So is a write of a head of another repository, a
// fork's, whose commits could decide its issue, whose head and base hold no stored keys and no
// kept read, and whose commit list the write may not page (an envelope's, or a read that holds
// the pull request to the row's own repository: commitListReadable): it holds no issue
// (holdNone), as the attribution before the head repository rule did. A deleted fork names no
// merge-bot claim in either a GitHub read or an envelope. An envelope that carries the inputs of
// its whole body is attributed as one that carries the body, from those inputs
// (attributionFacts.body).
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
// read_via is the fork a parent's pull request was learned through where the App is not installed
// on the parent (PullRequestHead.ReadVia, ReadCommitPulls): a write that names one stores it, a
// write that names none keeps the row's, and an event's copy of the pull request clears it, since an
// event of the row's own repository reaches Dispatch only once the App is installed on it, by
// headLaidRules' rule, which a read-only caller's laying shares. Every refresh of such a row reads
// it first (storedHeadOf) and mints its token for that repository. It holds no credit: head_repo and
// head_repo_id (PullRequestHead.HeadRepo, HeadRepoID) are the head's repository and its GitHub id,
// which every writer takes from headIdentity, so a fork's pull request's credit is held to its head
// repository whatever the key. A write that names no head repository keeps the row's. The write
// calls headIdentity again on the locked row (recheckHeadWrite): a complete write whose identity
// changed under it stands only where the second judgement agrees.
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
// Every write, applied or refused by the event-time guard, ends the holds of its head commit.
// It locks the head row, then deletes the commit_pull_reads rows for the pull request and its
// verified head repository in repository order, before locking any attribution owner rows.
// A refused write can cost another GitHub read. A failed transaction rolls the deletes back.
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
// An applied upsert batches its commit-key/read-input metadata, any attribution-effect claim,
// sorted primary owner locks, event appends and the unpark of the owed link read. A complete one
// then writes the head row's issue to the pull request's delivery row (followHeadIssue) in a
// statement of its own, after that batch and every other write, as the last statement before the
// commit. An issue PATCH locks its owner before writing that same owed row, and
// RecordDeployedEvents locks its owner before it writes the delivery row, so the head write
// takes its sorted primary owner locks before the appends and unpark execute.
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
// first (storedHeadSpelling), since some of its statements find the row by its exact key, as those of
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
	err := pool.InBackground(ctx, store.BackgroundStep{
		Name: "pull-request-heads", Subject: store.PullRequestHeadLockArg(head.Repo, head.Number),
		Options: pgx.TxOptions{IsoLevel: pgx.ReadCommitted},
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) (err error) {
			if err := duty.CheckFence(ctx, tx); err != nil {
				return err
			}
			if claimed, err = claimEffect(ctx, tx, head.deliveryEffect()); err != nil || !claimed {
				return err
			}
			written, err = upsertPullRequestHeadInTx(ctx, tx, broker, head)
			return err
		},
		Work: func(ctx context.Context, tx pgx.Tx) error {
			if !claimed {
				return tx.Rollback(ctx)
			}
			return nil
		},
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

func upsertPullRequestHeadInTx(ctx context.Context, tx pgx.Tx, broker *events.Broker, head PullRequestHead) (headWritten, error) {
	if err := LockRepositoryHeadWrites(ctx, tx, []string{head.Repo}); err != nil {
		return headWritten{}, err
	}
	if err := lockHeadLinkReadOf(ctx, tx, head.Repo, head.Number); err != nil {
		return headWritten{}, err
	}
	if head.eventOnly {
		if claimed, err := effectClaimed(ctx, tx, effectPullRequestHead); err != nil || claimed {
			if err != nil {
				return headWritten{}, err
			}
			return headWritten{}, nil
		}
	}
	if head.taskBase != nil {
		current, err := head.taskBase.lock(ctx, tx, head.Repo, head.Number)
		if err != nil {
			return headWritten{}, err
		}
		if !current {
			return headWritten{repo: head.Repo, overtaken: true}, nil
		}
	}
	staleRoute, err := olderSettledTaskMergeObservation(ctx, tx, head)
	if err != nil {
		return headWritten{}, err
	}
	if staleRoute {
		return headWritten{repo: head.Repo}, nil
	}
	seedsBranch := head.seedsBranch()
	records := broker != nil && head.AttributionComplete && head.keep == nil
	readIssue, readSource := head.IssueKey, head.AttributionSource
	identity := head.identity
	if head.taskBase == nil {
		var commitToReserve *string
		if identity == nil {
			commitToReserve = &head.HeadSHA
		}
		if err := reserveHeadCommit(ctx, tx, head.Repo, commitToReserve); err != nil {
			return headWritten{}, err
		}
	}
	repo, err := storedHeadSpelling(ctx, tx, head.Repo, head.Number)
	if err != nil {
		return headWritten{}, err
	}
	repo = cmp.Or(repo, head.Repo)
	left, locked, stored, err := headIssueBefore(ctx, tx, repo, head.Number)
	if err != nil {
		return headWritten{}, err
	}
	if head.keep != nil {
		kept, err := readKeptHead(ctx, tx, repo, head.Number, head.HeadSHA, head.BaseRef, *head.keep)
		if err != nil {
			return headWritten{}, err
		}
		switch {
		case kept != nil && kept.stands:
			// The read stamps the row, as main's refused read stamped it, and keeps its rule. What
			// it keeps is the attribution that stands under the lock, so a write that changed the
			// issue since the read began did not overtake it.
			head.IssueKey, head.AttributionSource, head.AttributionComplete = kept.issueKey, kept.source, kept.complete
			head.keptRule = &kept.rule
			readIssue, readSource = kept.issueKey, kept.source
		case kept != nil:
			head.IssueKey, head.AttributionSource, head.AttributionComplete, head.CheckedAt = kept.issueKey, kept.source, kept.complete, kept.checkedAt
		default:
			head.AttributionComplete, head.CheckedAt = false, nil
		}
	}
	overtaken := stored && identity != nil && identity.in.source == identityGitHubRead && identity.first.fork &&
		identity.in.stored.issueKey != locked.issueKey && !sameText(left, readIssue)
	var observed identityOut
	if identity != nil && !overtaken {
		again := identity.in
		again.stored = locked
		observed = headIdentity(again)
	}
	switch {
	case head.taskBase != nil:
		// A task pull base write ends its commit pull reads once its attribution check passes (below).
	case identity != nil:
		if err := endHeadCommitPullReads(ctx, tx, repo, observed.writeName, head.HeadSHA); err != nil {
			return headWritten{}, err
		}
	case repo != head.Repo:
		if err := endCommitPullReads(ctx, tx, repo, head.HeadSHA); err != nil {
			return headWritten{}, err
		}
	}
	inspectHold := identity == nil && repo == head.Repo && head.taskBase == nil
	head.Repo = repo
	if !stored {
		before, err := attributionBefore(ctx, tx, head.Repo, head.Number)
		if err != nil {
			return headWritten{}, err
		}
		left = before.issue
		if !head.AttributionComplete {
			head.IssueKey, head.AttributionSource = before.issue, before.source
		}
		if head.attributionCheck != nil {
			credited, uncredited := head.attributionRules()
			if _, err := tx.Exec(ctx, insertHeadForAttribution,
				head.Repo, head.Number, head.HeadSHA, head.HeadRef, head.BaseRef, head.State,
				head.CheckedAt, credited, left, before.source, uncredited, head.EventAt != nil); err != nil {
				return headWritten{}, err
			}
			if left, locked, _, err = headIssueBefore(ctx, tx, head.Repo, head.Number); err != nil {
				return headWritten{}, err
			}
		}
	}
	var windowRetryAfter time.Duration
	if overtaken {
		windowRetryAfter = windowLinkRetryAfter
	} else if overtaken, err = recheckHeadWrite(ctx, tx, &head, locked, observed, readIssue, readSource); err != nil {
		return headWritten{}, err
	}
	if overtaken {
		head.AttributionComplete, head.IssueKey, head.CheckedAt = false, left, nil
		head.preserveProviderIDs = true
		if identity != nil {
			head.HeadRepo, head.HeadRepoID, head.refusedRepositoryID = locked.name, locked.id, nil
			if stored {
				head.ReadVia = ""
			}
			head.VerifiedHeadRepository, head.headRepositoryDeleted = "", false
		}
	}
	if head.taskBase != nil {
		if overtaken || !head.AttributionComplete || head.keptForID || head.owesRead ||
			head.IssueKey == nil || *head.IssueKey != head.taskBase.issue || head.AttributionSource != string(sourceTaskBinding) {
			return headWritten{repo: head.Repo, overtaken: true}, nil
		}
		if err := endCommitPullReads(ctx, tx, head.Repo, head.HeadSHA); err != nil {
			return headWritten{}, err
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
			if err := oweChangedHeadReads(ctx, tx, head, true, windowRetryAfter); err != nil {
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
	row, err := upsertHeadRow(ctx, tx, head, inspectHold)
	if err != nil {
		return headWritten{}, err
	}
	if row.held {
		if err := deleteCommitPullRead(ctx, tx, head.Repo, head.HeadSHA); err != nil {
			return headWritten{}, err
		}
	}
	applied, marked, issue := row.applied, row.marked, row.issue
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
		if head.ciForkRepair != "" && head.PullRequestID > 0 && !overtaken {
			onlyFork := !stored || differentPullRequestIDs(locked.pullID, head.PullRequestID)
			if _, err := tx.Exec(ctx, storedCIForkRepair, head.Repo, head.Number, head.ciForkRepair, head.HeadSHA, head.PullRequestID, onlyFork); err != nil {
				return headWritten{}, err
			}
		} else if head.FromEvent && head.PullRequestID > 0 {
			if _, err := tx.Exec(ctx, `
				update pull_request_heads set ci_fork_repair = ci_fork_repair || '{"only_fork":false}'
				where repo = $1 and number = $2 and ci_fork_repair->>'pull_id' = $3::bigint::text
					and ci_fork_repair->>'only_fork' = 'true'
			`, head.Repo, head.Number, head.PullRequestID); err != nil {
				return headWritten{}, err
			}
		}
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
		if written.moved, err = writeHeadAttributionAndLinkRead(ctx, tx, broker, head, left, true, recordMove, nil); err != nil {
			return headWritten{}, err
		}
	}
	if head.windowAttributionPending && applied {
		if _, err := tx.Exec(ctx, incompleteWindowAttribution, head.Repo, head.Number, windowLinkRetryAfter, mergewindow.MergeWindowChannel); err != nil {
			return headWritten{}, err
		}
	}
	if applied && (overtaken || (head.attributionCheck != nil && marked)) {
		if err := oweChangedHeadReads(ctx, tx, head, overtaken, windowRetryAfter); err != nil {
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
	return written, nil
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

// oweChangedHeadReads leaves an overtaken head unread and, for a write that judged the head
// (attributionCheck), owes the merge window's reads of it, due after windowRetryAfter.
func oweChangedHeadReads(ctx context.Context, tx pgx.Tx, head PullRequestHead, overtaken bool, windowRetryAfter time.Duration) error {
	if overtaken {
		if _, err := tx.Exec(ctx, leaveHeadUnread, head.Repo, head.Number); err != nil {
			return err
		}
	}
	if head.attributionCheck == nil {
		return nil
	}
	return head.attributionCheck.attributor.oweWindowReads(ctx, tx, head.Repo, head.Number, windowRetryAfter)
}

// storedHeadSpelling answers "" where the pull request has no row.
func storedHeadSpelling(ctx context.Context, tx pgx.Tx, repo string, number int) (string, error) {
	var stored string
	err := tx.QueryRow(ctx, `
		select repo from pull_request_heads where lower(repo) = lower($1) and number = $2
	`, repo, number).Scan(&stored)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("read the spelling %s#%d is stored under: %w", repo, number, err)
	}
	return stored, nil
}

func unreadMarksMade(ctx context.Context, db store.Queryer) (int64, error) {
	var made int64
	if err := db.QueryRow(ctx, `select case when is_called then last_value else 0 end from pull_request_unread_marks`).Scan(&made); err != nil {
		return 0, fmt.Errorf("read the number of the newest unread mark: %w", err)
	}
	return made, nil
}

// storedHeadOf is the row of repoFull#number as headIdentity weighs a read of it: the repository
// its head is held to (head_repo, else read_via), its read_via, the GitHub id of its head
// repository, its issue, and the repository its url names where that is another than its key
// (pull_request_heads_moves_to). A pull request with no row answers the zero storedHead.
func storedHeadOf(ctx context.Context, db store.Queryer, repoFull string, number int) (storedHead, error) {
	var stored storedHead
	err := db.QueryRow(ctx, storedHeadOfQuery, repoFull, number).
		Scan(&stored.name, &stored.readVia, &stored.id, &stored.issueKey, &stored.own, &stored.refusedID, &stored.pullID)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedHead{}, nil
	}
	if err != nil {
		return storedHead{}, fmt.Errorf("read the stored head of %s#%d: %w", repoFull, number, err)
	}
	return stored, nil
}

func storedHeadIdentityID(row string) string {
	return `coalesce(` + row + `.head_repo_id, nullif(` + row + `.held_repository_id, ` + row + `.pull_repository_id), 0)`
}

var storedHeadOfQuery = `
	select coalesce(nullif(h.head_repo, ''), nullif(h.read_via, ''), ''), coalesce(h.read_via, ''), ` + storedHeadIdentityID("h") + `,
		coalesce(h.issue_key, ''), coalesce(pull_request_heads_moves_to(h.repo, h.number, h.url, h.read_via), ''),
		coalesce(h.head_repository_refused_id, 0), coalesce(h.pull_request_id, 0)
	from pull_request_heads h where lower(h.repo) = lower($1) and h.number = $2`

func writeHeadLifetime(ctx context.Context, tx pgx.Tx, head PullRequestHead) error {
	if head.State != "open" || head.Reopened {
		if _, err := tx.Exec(ctx, endHeadLifetime, head.Repo, head.Number, head.State, head.Reopened, head.EventAt); err != nil {
			return fmt.Errorf("bound the open lifetime of %s#%d: %w", head.Repo, head.Number, err)
		}
	}
	if head.Before != "" {
		if _, err := tx.Exec(ctx, recordFormerHead, head.Repo, head.Number, head.Before, head.EventAt); err != nil {
			return fmt.Errorf("record the head %s#%d left: %w", head.Repo, head.Number, err)
		}
	}
	return nil
}

const endHeadLifetime = `
	with bounds as (
		update pull_request_heads h set
			closed_at = case when $3::text <> 'open'
				then greatest(coalesce(h.closed_at, '-infinity'::timestamptz), coalesce($5::timestamptz, now()))
				else h.closed_at end,
			opened_at = case when $4::boolean
				then greatest(coalesce(h.opened_at, '-infinity'::timestamptz), coalesce($5::timestamptz, now()))
				else h.opened_at end,
			reopen_event_at = case when $4::boolean
				then greatest(h.reopen_event_at, $5::timestamptz)
				else h.reopen_event_at end
		where h.repo = $1 and h.number = $2
			and (h.state <> 'merged' or $3::text = 'merged')
		returning greatest(h.closed_at, h.opened_at) as cutoff
	)
	delete from pull_request_former_heads f using bounds
	where lower(f.repo) = any(check_states_repo_spellings($1)) and f.number = $2
		and $3::text <> 'merged'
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

// AttributionEventActor writes every issue.pull_request_attribution_changed: a system actor,
// since no person or session asked for the move — a link someone added, a branch GitHub
// reported, or this build's own ranking of the sources decided it. Broker.Notify is false for a
// system actor, which keeps the event out of inboxes and routed delivery; the outbox publishes
// it on the issue's subject as it does every unpublished event, and the event feed and the
// event log carry it.
var AttributionEventActor = model.Actor{Kind: "system", ID: "delivery-attribution"}

// attributionMoveEvents are the events a head write appends when a pull request's issue changes:
// one on the issue the pull request left and one on the issue it reached, each carrying the
// same payload, so either issue's timeline shows the whole move. A pull request that reaches an
// issue from nobody appends one event, on the issue it reached, and one that is uncredited
// appends one on the issue it left.
func attributionMoveEvents(repo string, number int, url string, from, to *string, source, reason string) []model.Event {
	payload := model.IssuePullRequestAttributionEventPayload{
		Repo: repo, Number: number, URL: url, From: from, To: to, Source: source, Reason: reason,
	}
	moves := make([]model.Event, 0, 2)
	for _, issue := range []*string{from, to} {
		if issue != nil {
			moves = append(moves, model.IssuePullRequestAttributionChanged.New(model.Event{IssueKey: issue}, AttributionEventActor, payload))
		}
	}
	return moves
}

func writeHeadAttributionAndLinkRead(
	ctx context.Context, tx pgx.Tx, broker *events.Broker, head PullRequestHead, left *string, upsert, recordMove bool, locked []string,
) ([]model.Event, error) {
	var changes []model.Event
	var joined []string
	if recordMove {
		changes = attributionMoveEvents(head.Repo, head.Number, head.URL, left, head.IssueKey, head.AttributionSource, head.AttributionReason)
	}
	if broker != nil && head.State != "open" {
		finalized, err := finalizedEvents(ctx, tx, []string{head.Repo}, []int{head.Number})
		if err != nil {
			return nil, err
		}
		finalized, joined, err = finalizedWithEligibilityNotices(ctx, tx, finalized)
		if err != nil {
			return nil, err
		}
		changes = append(changes, finalized...)
	}
	if locked != nil && slices.ContainsFunc(changes, func(change model.Event) bool { return !slices.Contains(locked, *change.IssueKey) }) {
		return nil, ErrIssueNotLocked
	}
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		if keys := head.commitKeys; keys != nil {
			batch.Queue("", storeCommitKeys, head.Repo, head.Number, keys.head, keys.base, keys.keys, keys.trailerKeys, attributiontext.Version)
		}
		if upsert && head.keep == nil {
			batch.Queue("", storeReadInputs, head.Repo, head.Number, head.readInputs)
		}
		if recordMove {
			queueAttributionEffect(ctx, batch)
		}
		if len(changes) > 0 {
			if err := broker.QueueLockOwners(batch, fmt.Sprintf("record the attribution of %s#%d", head.Repo, head.Number), changes...); err != nil {
				return fmt.Errorf("record the attribution of %s#%d: %w", head.Repo, head.Number, err)
			}
		}
		for i, event := range changes {
			if err := broker.QueueAppend(batch, event, func(written model.Event) {
				changes[i] = written
			}); err != nil {
				return fmt.Errorf("record the attribution of %s#%d: %w", head.Repo, head.Number, err)
			}
		}
		queueJoinedDeliveryRankWakes(batch, joined)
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

func headIssueBefore(ctx context.Context, tx pgx.Tx, repoFull string, number int) (issue *string, locked storedHead, stored bool, err error) {
	if err := store.ReadLockedRows(ctx, tx, func(row pgx.CollectableRow) error {
		stored = true
		return row.Scan(&issue, &locked.name, &locked.readVia, &locked.id, &locked.refusedID, &locked.pullID, &locked.source)
	}, `
		select h.issue_key, coalesce(nullif(h.head_repo, ''), nullif(h.read_via, ''), ''), coalesce(h.read_via, ''),
			`+storedHeadIdentityID("h")+`, coalesce(h.head_repository_refused_id, 0), coalesce(h.pull_request_id, 0), h.attribution_source
		from pull_request_heads h where h.repo = $1 and h.number = $2 for no key update`, repoFull, number); err != nil {
		return nil, storedHead{}, false, fmt.Errorf("read the issue of %s#%d: %w", repoFull, number, err)
	}
	if issue != nil {
		locked.issueKey = *issue
	}
	return issue, locked, stored, nil
}

// recheckHeadWrite judges head again in tx on the row it locked (The recheck): a write whose
// attribution or head identity a write that committed since its read changed stands only where
// the second judgement agrees, and is otherwise overtaken (true): it keeps the row's issue and
// head repository and leaves the row unread. A write with no identity (a stamp, a mark) keeps
// main's recheck of its attribution alone. Each judgement is held to the issue and source the write
// read (readIssue, readSource), and a commit read the write's read refused stays refused while
// commits could still decide.
func recheckHeadWrite(ctx context.Context, tx pgx.Tx, head *PullRequestHead, locked storedHead, observed identityOut, readIssue *string, readSource string) (bool, error) {
	check := head.attributionCheck
	identity := head.identity
	row := PullRequestKey{Repo: head.Repo, Number: head.Number}
	judgeWith := func(c headAttributionCheck, heldName string) (bool, error) {
		if heldName != "" {
			// The lock verifies which repository the read can credit, while the read supplies
			// the IDs it actually knew. A later ID cannot turn the old read into new credit.
			c.facts.Repo, c.headRepo = heldName, heldName
		}
		again, overtaken, err := c.judge(ctx, tx, row, locked.readVia, readIssue, readSource)
		if err != nil {
			return false, err
		}
		if !overtaken {
			head.AttributionReason, head.keptForID = again.reason, again.keptForID
			head.creditableByID = head.creditableByID || again.creditableByID
		}
		return !overtaken, nil
	}
	if identity == nil {
		if check == nil {
			return false, nil
		}
		held, err := judgeWith(*check, "")
		return !held, err
	}
	head.HeadRepo, head.HeadRepoID = observed.writeName, observed.writeID
	head.refusedRepositoryID = &observed.refusedID
	if observed.fork && observed.answer == identitySame {
		head.HeldRepositoryID = observed.writeID
	} else {
		head.HeldRepositoryID = 0
	}
	if check == nil && !head.AttributionComplete {
		return false, nil
	}
	var judgeErr error
	judged := func(heldName, _ string) bool {
		if check == nil {
			return true
		}
		held, err := judgeWith(*check, heldName)
		judgeErr = errors.Join(judgeErr, err)
		return held
	}
	outcome := identityRecheck(identity.first, observed, identity.in.stored, locked, judged)
	if judgeErr != nil {
		return false, judgeErr
	}
	return outcome == recheckOvertaken, nil
}

type creditBefore struct {
	issue  *string
	source string
	pullID int64
}

func attributionBefore(ctx context.Context, db store.Queryer, repoFull string, number int) (creditBefore, error) {
	var headed bool
	var headIssue, headSource, recordIssue, movedBy *string
	var pullID int64
	err := db.QueryRow(ctx, `
		select h.repo is not null, h.issue_key, h.attribution_source, coalesce(h.pull_request_id, 0), r.issue_key,
			(select e.payload->>'source' from events e
			where e.issue_key = r.issue_key and e.type = $3 and e.payload->>'to' = r.issue_key
				and lower(e.payload->>'repo') = lower(pr.repo) and e.payload->>'number' = pr.number::text
			order by e.seq desc limit 1)
		from (select $1::text as repo, $2::int as number) pr
		`+followedHeadJoin("pr")+`
		`+recordRowJoin("pr"), repoFull, number, model.IssuePullRequestAttributionChanged.Type()).Scan(&headed, &headIssue, &headSource, &pullID, &recordIssue, &movedBy)
	if err != nil {
		return creditBefore{}, fmt.Errorf("read what %s#%d is credited to: %w", repoFull, number, err)
	}
	switch {
	case headed:
		return creditBefore{issue: headIssue, source: *headSource, pullID: pullID}, nil
	case recordIssue != nil && movedBy != nil:
		return creditBefore{issue: recordIssue, source: *movedBy}, nil
	}
	return creditBefore{issue: recordIssue, source: string(sourceNone)}, nil
}

func rollbackOnItsOwnContext(ctx context.Context, tx pgx.Tx) { _ = store.RollbackDetached(ctx, tx) }

const headLaidColumns = `head_sha, base_ref, state, issue_key, event_at, checked_at, head_ref, merge_commit_sha, merged_at, attribution_rule, attribution_complete, read_via, head_repo, head_repo_id`

type headComparisons struct {
	recreated                                  string
	headColumn, stateColumn, merged, otherPull string
	headRules
}

type headRules struct {
	credited, uncredited string
	hasIssue             func(issue string) string
}

func (r headRules) rule(issue string) string {
	return "case when " + r.hasIssue(issue) + " then " + r.credited + " else " + r.uncredited + " end"
}

func issueNamed(issue string) string { return "(" + issue + ") is not null" }

func headLaidRules(complete, hasMerge, hasReadVia, hasHeadRepo, fromEvent, replacedHead, laterMark, identityDue string, compare headComparisons) (rules []string, guard, facts string) {
	rowState, writeState := "stored."+compare.stateColumn, "excluded."+compare.stateColumn
	headDiffers := "excluded." + compare.headColumn + " <> stored." + compare.headColumn
	stateDiffers := writeState + " <> " + rowState
	writeMerged := writeState + " = " + compare.merged
	isRead := "true"
	if fromEvent != "" {
		isRead = "not " + fromEvent
	}
	readConflict := headReadConflict(isRead, writeMerged, headDiffers, stateDiffers)
	guard = headWriteApplies + " and " + headWriteKeepsMerge(rowState+" = "+compare.merged, writeMerged)
	mergeSHA := "case when " + hasMerge + " then excluded.merge_commit_sha else stored.merge_commit_sha end"
	mergedAt := "coalesce(excluded.merged_at, stored.merged_at)"
	if compare.recreated != "" {
		guard = headWriteApplies + " and (" + compare.recreated + " or " + headWriteKeepsMerge(rowState+" = "+compare.merged, writeMerged) + ")"
		mergeSHA = "case when " + compare.recreated + " or " + hasMerge + " then excluded.merge_commit_sha else stored.merge_commit_sha end"
		mergedAt = "case when " + compare.recreated + " then excluded.merged_at else " + mergedAt + " end"
	}
	state := "excluded.state"
	checked := "case when " + readConflict + " then null else excluded.checked_at end"
	facts = "case when " + readConflict + " then stored.facts_at else excluded.checked_at end"
	headSHA, baseRef, headRef := "excluded.head_sha", "excluded.base_ref", "excluded.head_ref"
	replaceHeadRepo := "(" + hasHeadRepo + " or " + compare.otherPull + ")"
	replaceReadVia := "(" + hasReadVia + " or (" + compare.otherPull + " and not (" + hasHeadRepo + ")))"
	readVia := "case when " + replaceReadVia + " then excluded.read_via else stored.read_via end"
	issue := "case when " + complete + " then excluded.issue_key when " + compare.otherPull + " then null else stored.issue_key end"
	judged := compare.rule(issue)
	rule := "case when excluded.checked_at is null then stored.attribution_rule else " + judged + " end"
	if fromEvent != "" {
		readVia = "case when " + fromEvent + " then null when " + replaceReadVia + " then excluded.read_via else stored.read_via end"
		noNewer := headEventNotNewer(fromEvent)
		unordered := "(" + noNewer + " and " + stateDiffers + " and " + writeState + " <> " + compare.merged + ")"
		state = "case when " + unordered + " then 'open' else excluded.state end"
		moved := "(" + noNewer + " and " + headDiffers + ")"
		baseConflict := headEventBaseConflict(fromEvent)
		marked := "(" + laterMark + " and (" + isRead + " or stored.checked_at is null and " + writeState + " = 'open'))"
		reassigned := "(" + noNewer + " and stored.attribution_complete and (" + issue + ") is distinct from stored.issue_key)"
		unread := unordered + " or " + moved + " or " + baseConflict + " or " + reassigned + " or " + readConflict + " or " + marked
		checked = "case when " + unread + " then null when " + noNewer + " then stored.checked_at else excluded.checked_at end"
		facts = "case when " + unread + " or " + noNewer + " then stored.facts_at else excluded.checked_at end"
		rule = "case when excluded.checked_at is null then stored.attribution_rule when " + noNewer +
			" then least(stored.attribution_rule, " + judged + ") else " + judged + " end"
		if replacedHead != "" {
			replaced := headCopyOfReplaced(fromEvent, replacedHead, compare.headColumn)
			headSHA = "case when " + replaced + " then stored.head_sha else excluded.head_sha end"
			baseRef = "case when " + replaced + " or " + baseConflict + " then stored.base_ref else excluded.base_ref end"
			headRef = "case when " + replaced + " then stored.head_ref else excluded.head_ref end"
		}
	}
	if identityDue != "" {
		rule = "case when " + identityDue + " then 0 else " + rule + " end"
	}
	return []string{
		headSHA, baseRef, state,
		issue,
		"coalesce(excluded.event_at, stored.event_at)",
		checked,
		headRef,
		mergeSHA,
		mergedAt,
		rule,
		complete,
		readVia,
		"case when " + replaceHeadRepo + " then excluded.head_repo else stored.head_repo end",
		"case when " + replaceHeadRepo + " then excluded.head_repo_id else stored.head_repo_id end",
	}, guard, facts
}

func headEventNotNewer(fromEvent string) string {
	return "(" + fromEvent + " and not coalesce(excluded.event_at > stored.event_at, false))"
}

func headEventBaseConflict(fromEvent string) string {
	return "(" + headEventNotNewer(fromEvent) + ` and excluded.head_sha = stored.head_sha
		and (stored.base_sha_unordered or excluded.base_ref <> stored.base_ref or (
			excluded.base_sha is not null and stored.base_sha is not null and excluded.base_sha <> stored.base_sha
			and stored.base_sha_head is not distinct from stored.head_sha
			and stored.base_sha_ref is not distinct from stored.base_ref
			and stored.base_sha_event_at is not distinct from stored.event_at)))`
}

func headCopyOfReplaced(fromEvent, replacedHead, headColumn string) string {
	return "(" + headEventNotNewer(fromEvent) + " and coalesce(excluded." +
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

const upsertHeadLaterMark = `stored.unread_marks > $31::bigint`

var upsertHeadRules, upsertHeadGuard, upsertHeadFacts = headLaidRules("$13::boolean", "excluded.merge_commit_sha <> ''", "excluded.read_via is not null",
	"excluded.head_repo is not null", "$17::boolean", "stored.head_before_sha", upsertHeadLaterMark, upsertHeadEnvelopeIdentityDue,
	headComparisons{
		headColumn: "head_sha", stateColumn: "state", merged: "'merged'", otherPull: upsertHeadOtherPull,
		recreated: upsertHeadRecreatedRepo, headRules: upsertHeadRule,
	})

var upsertHeadRule = headRules{credited: "$14::integer", uncredited: "$29::integer", hasIssue: issueNamed}

var upsertHeadReplaced = headCopyOfReplaced("$17::boolean", "stored.head_before_sha", "head_sha")

var upsertHeadOtherPull = `(not $30::boolean and not ` + upsertHeadReplaced + ` and ` + anotherPullRequest("stored.pull_request_id", "$21::bigint") + `)`

var upsertHeadNewMerge = `((stored.pull_repository_id, stored.pull_request_id)
	is distinct from (` + upsertHeadRepositoryID + `, ` + upsertHeadPullID + `)
	or (not ` + upsertHeadReplaced + ` and (excluded.head_sha <> stored.head_sha
		or (excluded.merge_commit_sha <> '' and excluded.merge_commit_sha <> stored.merge_commit_sha))))`

const upsertHeadRecreatedRepo = `(not $30::boolean and $17::boolean and $20::bigint > 0 and $21::bigint > 0
	and stored.pull_repository_id > 0 and stored.pull_repository_id <> $20::bigint
	and stored.pull_request_id > 0 and stored.pull_request_id <> $21::bigint)`

var upsertHeadKeepsBase = `(` + upsertHeadReplaced + ` or ` + headEventBaseConflict("$17::boolean") + `
	or excluded.base_sha_head is null
	and excluded.head_sha = stored.head_sha and excluded.base_ref = stored.base_ref
	and excluded.event_at is not distinct from stored.event_at)`

const upsertHeadPush = `($17::boolean and excluded.head_before_sha is not null)`

var insertHeadForAttribution = `
	insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state,
		event_at, checked_at, facts_at, attribution_rule, issue_key, attribution_source)
	values ($1, $2, $3, $4, $5, $6, case when $12::boolean then '-infinity'::timestamptz end, $7, $7, ` +
	headRules{credited: "$8::integer", uncredited: "$11::integer", hasIssue: issueNamed}.rule("$9::text") + `, $9, $10)
	on conflict (lower(repo), number) do nothing`

// LockPullRequestHead takes, in tx, the lock every write of repo#number's head row takes
// (store.PullRequestHeadLockOf), held to tx's end: a writer outside this package that must not write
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
	return store.LockAdvisory(ctx, tx, store.PullRequestHeadLockOf(repo, number))
}

// reserveHeadCommit takes, for a write of a head row that carries no head identity
// (commitToReserve), the commit pull read of repo at that commit (LockCommitPullReads), after the
// repository's head writes and the pull request's link read (upsertPullRequestHeadInTx), so a
// read-through of the commit and the write take their turns.
func reserveHeadCommit(ctx context.Context, tx pgx.Tx, repo string, commitToReserve *string) error {
	if commitToReserve == nil {
		return nil
	}
	return LockCommitPullReads(ctx, tx, []CommitPullReadKey{{Repo: repo, SHA: *commitToReserve}})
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
	select pg_notify('` + MergeWindowRefreshChannel + `', '') from made_due`

const upsertHeadNewIdentity = `(not $30::boolean and $20::bigint > 0 and $21::bigint > 0 and ($33::boolean or $6 <> 'merged' or $15 <> ''))`

const upsertHeadSameIdentity = `(stored.pull_repository_id > 0 and stored.pull_request_id > 0
	and $21::bigint = stored.pull_request_id
	and ($20::bigint <= 0 or $20::bigint = stored.pull_repository_id))`

var upsertHeadRepositoryID = `case when $30::boolean then stored.pull_repository_id else coalesce(
	case when not ` + upsertHeadReplaced + ` then excluded.pull_repository_id end,
	case when ` + upsertHeadSameIdentity + ` then stored.pull_repository_id end) end`

var upsertHeadPullID = `case when $30::boolean then stored.pull_request_id else coalesce(
	case when not ` + upsertHeadReplaced + ` then excluded.pull_request_id end,
	case when ` + upsertHeadSameIdentity + ` then stored.pull_request_id end) end`

// A merged, complete envelope without GitHub's ids leaves its identity refresh due whether or not
// it was credited: without the ids attributionHeld credits nobody, and the refresh reads them.
var upsertHeadEnvelopeIdentityDue = `($17::boolean and excluded.state = 'merged' and excluded.attribution_complete
	and coalesce($28::bigint, stored.head_repository_refused_id, 0) = 0
	and ` + upsertHeadPullID + ` is null)`

const insertHeadEnvelopeIdentityDue = `($17::boolean and $6 = 'merged' and $13::boolean
	and coalesce($28::bigint, 0) = 0 and not ` + upsertHeadNewIdentity + `)`

const insertTaskMergeOrder = `($6 = 'merged' and $5 <> '' and $15 <> '' and $11::timestamptz is not null
	and $20::bigint > 0 and $21::bigint > 0 and $8 = 'task_binding' and $13::boolean
	and ($17::boolean or $12::timestamptz is not null))`

var upsertHeadObservesSettledTaskMerge = `(not ` + upsertHeadReplaced + `
	and excluded.state = 'merged' and excluded.base_ref <> '' and excluded.event_at is not null
	and ($17::boolean or (excluded.attribution_complete and excluded.checked_at is not null and stored.unread_marks <= $31::bigint))
	and (excluded.task_base_route_event_at is not null
	     or (stored.state = 'merged' and stored.attribution_source = 'task_binding'
	         and excluded.head_sha = stored.head_sha and excluded.merge_commit_sha = stored.merge_commit_sha
	         and excluded.pull_repository_id = stored.pull_repository_id and excluded.pull_request_id = stored.pull_request_id)))`

const upsertHeadVerifiedRepositoryIdentity = `($22::text is not null and $20::bigint > 0 and $21::bigint > 0)`

const upsertHeadAppliesRepositoryObservation = `(excluded.verified_head_repository is not null and (
	stored.verified_head_repository is distinct from '' or
	(excluded.verified_repository_head_sha, excluded.verified_repository_event_at,
	 excluded.verified_repository_pull_repository_id, excluded.verified_repository_pull_request_id)
	is distinct from
	(stored.verified_repository_head_sha, stored.verified_repository_event_at,
	 stored.verified_repository_pull_repository_id, stored.verified_repository_pull_request_id)))`

var upsertHeadQuery = `
	with written as (insert into pull_request_heads as stored (
		repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
		title, url, event_at, checked_at, attribution_rule, merge_commit_sha, merged_at, head_before_sha,
		attribution_complete, read_via, facts_at, pull_repository_id, pull_request_id,
		verified_head_repository, verified_repository_head_sha, verified_repository_event_at, pull_request_author,
		verified_repository_pull_repository_id, verified_repository_pull_request_id,
		base_sha, base_sha_head, base_sha_ref, base_sha_event_at, held_repository_id,
		task_base_route_event_at, task_base_route_read_at, head_repo, head_repo_id,
		head_repository_refused_id
	)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12,
		case when ` + insertHeadEnvelopeIdentityDue + ` then 0 else ` + upsertHeadRule.rule("$7::text") + ` end,
		$15, $16, nullif($18::text, ''), $13, nullif($19::text, ''), $12,
		case when ` + upsertHeadNewIdentity + ` then $20::bigint end,
		case when ` + upsertHeadNewIdentity + ` then $21::bigint end,
		$22::text, $3, $11, nullif($23::text, ''),
		case when ` + upsertHeadVerifiedRepositoryIdentity + ` then $20::bigint end,
		case when ` + upsertHeadVerifiedRepositoryIdentity + ` then $21::bigint end,
		nullif($24::text, ''),
		case when not $17::boolean or $24::text <> '' then $3 end, $5, $11,
		case when not $30::boolean then nullif($25::bigint, 0) end,
		case when ` + insertTaskMergeOrder + ` then $11 end,
		case when ` + insertTaskMergeOrder + ` then coalesce($34::timestamptz, clock_timestamp()) end,
		nullif($26::text, ''), case when $26::text <> '' then nullif($27::bigint, 0) end, nullif($28::bigint, 0))
	on conflict (lower(repo), number) do update set
		(` + headLaidColumns + `) = (` + strings.Join(upsertHeadRules, ", ") + `),
		facts_at = ` + upsertHeadFacts + `,
		pull_repository_id = ` + upsertHeadRepositoryID + `,
		pull_request_id = ` + upsertHeadPullID + `,
		held_repository_id = case when $30::boolean then stored.held_repository_id else excluded.held_repository_id end,
		head_repository_refused_id = case
			when ` + upsertHeadOtherPull + ` then excluded.head_repository_refused_id
			when $28::bigint is null or ` + upsertHeadReplaced + ` then stored.head_repository_refused_id
			else excluded.head_repository_refused_id end,
		task_base_refresh_after = case when ` + upsertHeadNewMerge + `
			or ($17::boolean and stored.read_via is not null)
			or (excluded.read_via is not null and excluded.read_via is distinct from stored.read_via)
			or (not $30::boolean and excluded.held_repository_id is distinct from stored.held_repository_id)
			then null else stored.task_base_refresh_after end,
		task_base_route_event_at = case when ` + upsertHeadObservesSettledTaskMerge + ` then excluded.event_at
			when ` + upsertHeadNewMerge + ` then null else stored.task_base_route_event_at end,
		task_base_route_read_at = case when ` + upsertHeadObservesSettledTaskMerge + ` then coalesce($34::timestamptz, clock_timestamp())
			when ` + upsertHeadNewMerge + ` then null else stored.task_base_route_read_at end,
		ci_head_version = case when ` + upsertHeadPush + `
			then coalesce(stored.ci_head_version, 0) + 1 else stored.ci_head_version end,
		ci_read_sha = case when ` + upsertHeadPush + ` then null else stored.ci_read_sha end,
		ci_read_version = case when ` + upsertHeadPush + ` then null else stored.ci_read_version end,
		attribution_source = case when $13::boolean
			then excluded.attribution_source when ` + upsertHeadOtherPull + ` then 'none' else stored.attribution_source end,
		title = excluded.title,
		url = excluded.url,
		verified_head_repository = case when ` + upsertHeadOtherPull + ` then excluded.verified_head_repository
			when ` + upsertHeadAppliesRepositoryObservation + ` then excluded.verified_head_repository else stored.verified_head_repository end,
		verified_repository_head_sha = case when ` + upsertHeadAppliesRepositoryObservation + ` or (` + upsertHeadOtherPull + ` and excluded.verified_head_repository is not null)
			then excluded.verified_repository_head_sha when not ` + upsertHeadOtherPull + ` then stored.verified_repository_head_sha end,
		verified_repository_event_at = case when ` + upsertHeadAppliesRepositoryObservation + ` or (` + upsertHeadOtherPull + ` and excluded.verified_head_repository is not null)
			then excluded.verified_repository_event_at when not ` + upsertHeadOtherPull + ` then stored.verified_repository_event_at end,
		verified_repository_pull_repository_id = case when ` + upsertHeadAppliesRepositoryObservation + ` or (` + upsertHeadOtherPull + ` and excluded.verified_head_repository is not null)
			then excluded.verified_repository_pull_repository_id when not ` + upsertHeadOtherPull + ` then stored.verified_repository_pull_repository_id end,
		verified_repository_pull_request_id = case when ` + upsertHeadAppliesRepositoryObservation + ` or (` + upsertHeadOtherPull + ` and excluded.verified_head_repository is not null)
			then excluded.verified_repository_pull_request_id when not ` + upsertHeadOtherPull + ` then stored.verified_repository_pull_request_id end,
		pull_request_author = case when ` + upsertHeadRecreatedRepo + ` then excluded.pull_request_author
			else coalesce(stored.pull_request_author, excluded.pull_request_author) end,
		commit_keys_head = case when ` + upsertHeadRecreatedRepo + ` then null else stored.commit_keys_head end,
		commit_keys_base = case when ` + upsertHeadRecreatedRepo + ` then null else stored.commit_keys_base end,
		commit_keys = case when ` + upsertHeadRecreatedRepo + ` then null else stored.commit_keys end,
		commit_trailer_keys = case when ` + upsertHeadRecreatedRepo + ` then null else stored.commit_trailer_keys end,
		commit_keys_version = case when ` + upsertHeadRecreatedRepo + ` then null else stored.commit_keys_version end,
		base_sha = case when ` + upsertHeadKeepsBase + ` then stored.base_sha else excluded.base_sha end,
		base_sha_head = case when ` + upsertHeadKeepsBase + ` then stored.base_sha_head else excluded.base_sha_head end,
		base_sha_ref = case when ` + upsertHeadKeepsBase + ` then stored.base_sha_ref else excluded.base_sha_ref end,
		base_sha_event_at = case when ` + upsertHeadKeepsBase + ` then stored.base_sha_event_at else excluded.base_sha_event_at end,
		base_sha_unordered = case when ` + upsertHeadReplaced + ` then stored.base_sha_unordered
			else ` + headEventBaseConflict("$17::boolean") + ` end,
		head_before_sha = case when ` + upsertHeadReplaced + ` then stored.head_before_sha
			when excluded.head_before_sha is not null or excluded.head_sha <> stored.head_sha then excluded.head_before_sha
			else stored.head_before_sha end
	where ` + upsertHeadGuard + `
	returning issue_key, $12::timestamptz is not null and stored.checked_at is null and ` + upsertHeadLaterMark + ` as marked)
	select exists (select from written), coalesce((select marked from written), false), (select issue_key from written),
		case when $32::boolean then exists (
			select from commit_pull_reads where sha = $3 and lower(repo) = lower($1)
		) else false end`

type headRowWrite struct {
	applied, marked, held bool
	issue                 *string
}

func upsertHeadRow(ctx context.Context, db store.Queryer, head PullRequestHead, inspectHold bool) (headRowWrite, error) {
	mergeCommit, mergedAt := "", (*time.Time)(nil)
	if head.State == "merged" {
		mergeCommit, mergedAt = head.MergeCommitSHA, head.MergedAt
	}
	baseSHA := head.BaseSHA
	if len(baseSHA) != len(head.HeadSHA) || !commitid.Valid(baseSHA) || commitid.Zero(baseSHA) ||
		!commitid.Valid(head.HeadSHA) || commitid.Zero(head.HeadSHA) || head.BaseRef == "" {
		baseSHA = ""
	}
	credited, uncredited := head.attributionRules()
	var repositoryObservation *string
	if head.VerifiedHeadRepository != "" ||
		(head.headRepositoryDeleted && head.PullRepositoryID > 0 && head.PullRequestID > 0 && head.EventAt != nil && head.HeadSHA != "") {
		repositoryObservation = &head.VerifiedHeadRepository
	}
	var row headRowWrite
	err := db.QueryRow(ctx, upsertHeadQuery,
		head.Repo, head.Number, head.HeadSHA, head.HeadRef, head.BaseRef, head.State,
		head.IssueKey, head.AttributionSource, head.Title, head.URL, head.EventAt, head.CheckedAt,
		head.AttributionComplete, credited, mergeCommit, mergedAt, head.FromEvent, head.Before, head.ReadVia,
		head.PullRepositoryID, head.PullRequestID, repositoryObservation, head.PullRequestAuthor, baseSHA,
		head.HeldRepositoryID, head.HeadRepo, head.HeadRepoID, head.refusedRepositoryID, uncredited, head.preserveProviderIDs, head.unreadMarks,
		inspectHold, head.eventOnly, taskMergeObservedAt(ctx, head),
	).Scan(&row.applied, &row.marked, &row.issue, &row.held)
	if err != nil {
		return headRowWrite{}, fmt.Errorf("store the head of %s#%d: %w", head.Repo, head.Number, err)
	}
	return row, nil
}

// AttributedHead is one pull request Dispatch holds for an issue, as the results read names it
// among the heads a `before_merge` check compares its results with: its two repositories, the pull
// request's number, whether it is open, the commit its head is, and the two times Dispatch may have
// learned that head by. Repo is the pull request's repository, the row's key, which a read of the
// row takes (MergeTime); HeadRepo is the repository of its head commit
// (pull_request_head_repository: head_repo, else read_via, else the key), Repo where the head is
// the pull request's own and a fork's for a parent's pull request (CommitRepo). Names and
// NewestHead.CIRecordRepo are the one rule every reader asks of the two. CheckedAt is when Dispatch
// last read the pull request from GitHub and EventAt is the pull request's own update time as its
// newest webhook event carried it; each is nil where no writer has carried it. The reader shows the
// later of the two and names which it is (model.BasisLearnedReadAt, model.BasisLearnedUpdatedAt).
// LinkedRepo is the repository of a pull request the issue links in a repository it does not
// resolve to (linkedPullRequestTerms), as those terms read it, and "" for a pull request attributed
// to it: the reader names that repository beside the number, which alone would read as a pull
// request of the issue's own repository.
//
// MergedAt is when a merged pull request merged, as GitHub gave it (pull_request_heads.merged_at),
// and nil where Dispatch holds no time of its merge; AttributionRule is the rule that last judged
// the row (AttributionRuleVersion). The results read orders an issue's merged pull requests by the
// two (MergeTime): the newest is the one that merged last. CIReadWholeSHA is the commit the row's
// whole-read request names (pull_request_heads.ci_read_whole_sha, RequestCIWholeReads), "" where it
// names none: a request names the head only where it equals HeadSHA. CIReadWholeAsks is how many
// such requests the row has had, which a clear of the request names (ClearCIWholeRead).
type AttributedHead struct {
	Repo             string
	Number           int
	HeadSHA          string
	HeadRef          string
	BaseRef          string
	MergeCommitSHA   string
	InRepo           bool
	Open             bool
	CheckedAt        *time.Time
	EventAt          *time.Time
	LinkedRepo       string
	HeadRepo         string
	MergedAt         *time.Time
	AttributionRule  int
	MergeRank        int
	CIOrdinaryRepo   string
	CIReadWholeSHA   string
	CIReadWholeAsks  int64
	CIReadWholeScope ScopedCIReads
	// OutsideMain is whether main's read of the issue's heads did not return the row: one the issue
	// only links (LinkedRepo) that is read through the fork (read_via) or known only from a fork's
	// commit read-through (onlyCIForkRepair). Main's linked arm asked read_via is null and kept the
	// fork-only row under the fork, which the link to the parent does not name. A reader holds the
	// row from what Dispatch stored, and asks GitHub nothing for it that main did not ask.
	OutsideMain bool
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
// no time of its merge), and the rule that last judged the row, which says whether a read of
// GitHub may still give it a time (below AttributionGitHubReadRule). An AttributedHead gives one
// (MergeTime).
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

// CommitRepo is the repository of head's commit: HeadRepo, and Repo where no HeadRepo is held.
func (head AttributedHead) CommitRepo() string { return cmp.Or(head.HeadRepo, head.Repo) }

// Names reports whether repo is either of head's repositories (refs.NamesEither): the one test of
// "a repository names this head", for a result's commit_repo, a ci_repo and a scope.
func (head AttributedHead) Names(repo string) bool {
	return refs.NamesEither(head.Repo, head.CommitRepo(), repo)
}

// Newest is head as a CI read takes it.
func (head AttributedHead) Newest() NewestHead {
	return NewestHead{Repo: head.Repo, HeadRepo: head.HeadRepo, Number: head.Number, HeadSHA: head.HeadSHA}
}

// Names reports whether repo is either of h's repositories (refs.NamesEither).
func (h NewestHead) Names(repo string) bool { return refs.NamesEither(h.Repo, h.CommitRepo(), repo) }

// CommitRepo is the repository of h's commit: HeadRepo, and Repo where no HeadRepo is held.
func (h NewestHead) CommitRepo() string { return cmp.Or(h.HeadRepo, h.Repo) }

// CIRecordRepo is the repository whose CI record a check with no ci_repo reads at h: Repo where the
// head is the pull request's own; else Repo where hasFact(Repo) answers true or an error (a failed
// read answers Repo, so the check reads unread rather than from the head's repository); else
// the head's repository. The two records are never merged.
func (h NewestHead) CIRecordRepo(hasFact func(repo string) (bool, error)) string {
	if strings.EqualFold(h.CommitRepo(), h.Repo) {
		return h.Repo
	}
	if fact, err := hasFact(h.Repo); fact || err != nil {
		return h.Repo
	}
	return h.CommitRepo()
}

// ScopedRepo is h's own spelling of scope where h.Names(scope), and scope otherwise.
func (h NewestHead) ScopedRepo(scope string) string {
	switch {
	case strings.EqualFold(scope, h.Repo):
		return h.Repo
	case strings.EqualFold(scope, h.CommitRepo()):
		return h.CommitRepo()
	}
	return scope
}

const headCIReadWholeColumns = `ci_read_whole_sha, ci_read_whole_asks, ci_read_whole_scoped`
const headCIEvidenceColumns = headCIReadWholeColumns + `, ci_fork_repair, pull_request_id`
const ciOrdinaryHeadRepository = `coalesce(nullif(h.read_via, ''), ` + CIOrdinaryRecordRepo + `)`

// storedHeadsRelation and answeredHeadsRelation end with pull_request_id and pull_repository_id,
// GitHub's ids of the pull request and of its repository as a write of the row leaves them
// (MergedPullRequest.RepositoryID, and headForRefresh, whose stamp carries both).
const storedHeadsRelation = `pull_request_heads (repo, number, ` + headLaidColumns + `, ` + headCIEvidenceColumns + `, pull_repository_id) as not materialized (
		select repo, number, ` + headLaidColumns + `, ` + headCIEvidenceColumns + `, pull_repository_id from public.pull_request_heads)`

const storedHeadsWith = "with recursive " + storedHeadsRelation + "\n"

func answeredHeadsRelation(first int, keeps string) string {
	parameters := make([]string, len(answerArrays))
	arrayOf := make(map[string]answerArray, len(answerArrays))
	for index, array := range answerArrays {
		parameters[index] = fmt.Sprintf("$%d::%s[] as %s", first+index, array.kind, array.name)
		arrayOf[array.name] = array
	}
	columns := strings.Split(headLaidColumns, ", ")
	compare := headComparisons{
		headColumn: "head_code", stateColumn: "state_code", merged: strconv.Itoa(int(headStateCode("merged"))),
		otherPull: anotherPullRequest("stored.pull_request_id", "excluded.pull_request_id"),
		headRules: headRules{credited: "excluded.attribution_rule", uncredited: "excluded.uncredited_rule", hasIssue: func(place string) string {
			return "(select case step.issue when 0 then stored.stored_issue_key else " + arrayOf["issue_key"].at("step.issue") +
				" end from (select " + place + " as issue) step) is not null"
		}},
	}
	rules, guard, _ := headLaidRules("excluded.attribution_complete", "excluded.has_merge_commit", "excluded.has_read_via", "excluded.has_head_repo", "", "", "", "", compare)
	applies := "(" + guard + ")"
	lay := func(column, rule string) string {
		unstored := "excluded." + column
		if column == "attribution_rule" {
			unstored = compare.rule("excluded.issue_key")
		}
		return fmt.Sprintf("case when not stored.found then %s when %s then %s else stored.%s end",
			unstored, applies, rule, column)
	}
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
	excluded = append(excluded,
		arrayOf["has_merge_commit"].at("stored.next_place")+" as has_merge_commit",
		arrayOf["head_code"].at("stored.next_place")+" as head_code",
		arrayOf["state_code"].at("stored.next_place")+" as state_code",
		arrayOf["has_read_via"].at("stored.next_place")+" as has_read_via",
		arrayOf["has_head_repo"].at("stored.next_place")+" as has_head_repo",
		arrayOf["uncredited_rule"].at("stored.next_place")+" as uncredited_rule",
		arrayOf["pull_request_id"].at("stored.next_place")+" as pull_request_id",
		arrayOf["pull_repository_id"].at("stored.next_place")+" as pull_repository_id")
	excluded = append(excluded, arrayOf["ci_fork_repo"].at("stored.next_place")+" as ci_fork_repo")
	startedCodes := "coalesce((select code.head_code from unnest(" + arrayOf["head_sha"].sql() + ", " +
		arrayOf["head_code"].sql() + ") as code (head_sha, head_code) where code.head_sha = stored.head_sha limit 1), 0), " +
		storedStateCode("stored.state")
	if rules[slices.Index(columns, "head_sha")] != "excluded.head_sha" || rules[slices.Index(columns, "state")] != "excluded.state" {
		panic("answeredHeadsRelation: a read's head or state rule is no longer the write's own value, so head_code and state_code no longer follow it")
	}
	// An answer lays pull_repository_id and pull_request_id as the write's upsert lays them
	// (upsertHeadNewIdentity, upsertHeadSameIdentity, upsertHeadPullID): an answer is no event, so it
	// replaces no head (upsertHeadReplaced). An answer without both ids clears both, unless the stored
	// row carries both and the answer's pull request id is the stored one.
	newIdentity := "excluded.pull_repository_id > 0 and excluded.pull_request_id > 0 and (excluded.state_code <> " +
		compare.merged + " or excluded.has_merge_commit)"
	sameIdentity := "stored.pull_repository_id > 0 and stored.pull_request_id > 0 and excluded.pull_request_id = stored.pull_request_id" +
		" and (excluded.pull_repository_id <= 0 or excluded.pull_repository_id = stored.pull_repository_id)"
	layIdentity := func(column string) string {
		newID := "case when " + newIdentity + " then excluded." + column + " end"
		return fmt.Sprintf("case when not stored.found then %[1]s when %[2]s then coalesce(%[1]s, case when %[3]s then stored.%[4]s end) "+
			"else stored.%[4]s end", newID, applies, sameIdentity, column)
	}
	layingCodes := lay("head_code", "excluded.head_code") + ", " + lay("state_code", "excluded.state_code") + ", " +
		layIdentity("pull_request_id") + ", " + layIdentity("pull_repository_id")
	layingCI := `case when (` + applies + ` or not stored.found)
		and excluded.ci_fork_repo <> '' and excluded.pull_request_id > 0
		then jsonb_build_object('repo', lower(excluded.ci_fork_repo), 'spelling', excluded.ci_fork_repo, 'sha', ` + arrayOf["head_sha"].at("stored.next_place") + `,
			'pull_id', excluded.pull_request_id, 'only_fork',
			not stored.found or ` + compare.otherPull + ` or coalesce(
				stored.ci_fork_repair->>'pull_id' = excluded.pull_request_id::text
				and stored.ci_fork_repair->>'only_fork' = 'true', false))
		else stored.ci_fork_repair end`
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
	laid_heads (repo, number, next_place, found, head_code, state_code, pull_request_id, pull_repository_id, ` + headLaidColumns + `, ` + strings.Join(storedNames, ", ") + `, ` + headCIReadWholeColumns + `, ci_fork_repair) as (
		select coalesce(stored.repo, answer.repo),
			answer.number, answer.place, stored.repo is not null, ` + startedCodes + `, stored.pull_request_id, stored.pull_repository_id,
			` + strings.Join(started, ", ") + `,
			` + strings.Join(stored, ", ") + `, stored.ci_read_whole_sha, coalesce(stored.ci_read_whole_asks, 0), stored.ci_read_whole_scoped, stored.ci_fork_repair
		from answered_heads answer
		left join public.pull_request_heads stored
			on lower(stored.repo) = lower(answer.repo) and stored.number = answer.number
		where answer.step = 1 and ` + kept + `
		union all
		select stored.repo, stored.number, (select places.next_places from answer_places places)[stored.next_place],
			true, ` + layingCodes + `,
			` + strings.Join(laying, ",\n\t\t\t") + `,
			` + strings.Join(carried, ", ") + `, stored.ci_read_whole_sha, stored.ci_read_whole_asks, stored.ci_read_whole_scoped, ` + layingCI + `
		from laid_heads stored
		cross join lateral (select ` + strings.Join(excluded, ", ") + `) excluded
		where stored.next_place <> 0
	),
	pull_request_heads (repo, number, ` + headLaidColumns + `, ` + headCIEvidenceColumns + `, pull_repository_id) as not materialized (
		select repo, number, ` + headLaidColumns + `, ` + headCIEvidenceColumns + `, pull_repository_id from (
			select repo, number, ` + headLaidColumns + `, ` + headCIEvidenceColumns + `, pull_repository_id, false as laid from public.pull_request_heads
			union all
			select laid.repo, laid.number, ` + strings.Join(laid, ", ") + `, laid.ci_read_whole_sha, laid.ci_read_whole_asks, laid.ci_read_whole_scoped, laid.ci_fork_repair, laid.pull_request_id, laid.pull_repository_id, true from laid_heads laid
			where laid.next_place = 0
		) heads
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
	columns   answerColumns
	merges    []PullRequestHead
	runs      map[pullRequestKey]heldRun
	headCodes map[string]int32
}

type pullRequestKey struct {
	repo   string
	number int
}

type heldRun struct {
	place, held int
}

type answerColumns struct {
	repo, headSHA, baseRef, state, headRef, mergeCommit, readVia, headRepo []string
	ciForkRepo                                                             []string
	number, creditedRule, uncreditedRule, headCode, stateCode              []int32
	pullRequestID, pullRepositoryID, headRepoID                            []int64
	issueKey                                                               []*string
	complete, hasMerge, hasReadVia, hasHeadRepo                            []bool
	eventAt, checkedAt, mergedAt                                           moments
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
	{"read_via", "text", "has_read_via"}, {"has_read_via", "boolean", ""},
	{"head_repo", "text", "has_head_repo"}, {"head_repo_id", "bigint", "has_head_repo"}, {"has_head_repo", "boolean", ""},
	{"uncredited_rule", "integer", ""}, {"pull_request_id", "bigint", ""}, {"pull_repository_id", "bigint", ""},
	{"ci_fork_repo", "text", ""},
}

var headStates = [...]string{"open", "closed", "merged"}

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

// Add lays pulls, the answer of one read-through of the request, after the answers the request
// read before it: each head GitHub named, in the order it named them, as the row StoreCommitPulls
// would write. A read that failed part-way is passed the part it attributed, which a writer's read
// stores all the same (ReadThroughCommitPulls).
//
// A head equal in every column but checked_at to the last answer held for its pull request
// (answerColumns.equalsButCheckedAt) repeats it. A writer's read stores the first answer of such a
// run alone (StoredCommitPulls). Upserts of all of it would leave the row's
// read time as the run's last answer leaves it, and its rule as the run's own
// (PullRequestHead.attributionRules) where any answer of the run carried a read time
// (headLaidRules). The event-time guard and the refusal of
// an un-merge let each answer through, or refuse each, as they let the first; the first may meet a
// row of its own second that it disagrees with, which leaves the row unread (headReadConflict);
// every answer after it meets the first's own facts, so it disagrees with nothing, and its read
// time is its own. So the run is held as at most three answers: the first; then one answer whose
// read time each later repeat replaces, so it carries the last repeat's; and a third only where
// that second answer carries a read time and a repeat carries none, so the read time that raised
// the rule is not lost, after which each repeat replaces the third's. A run of equal answers,
// which every result commit behind one pull request's head makes, is so laid on as at most three,
// and the cost of laying a request's answers grows with its distinct answers alone (plan D33). The
// merge of each head is kept all the same, as a writer's store of it writes its branch answer.
// Each answer carries the code of its head, one code for each head the request's answers name, and
// of its state (headStateCode), which answeredHeadsRelation compares where a step carries the head
// and the state by place.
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
				c.checkedAt.set(run.place, head.CheckedAt)
				continue
			}
			held = run.held + 1
		}
		if a.runs == nil {
			a.runs, a.headCodes = map[pullRequestKey]heldRun{}, map[string]int32{}
		}
		a.runs[pull] = heldRun{place: len(c.repo), held: held}
		headCode, coded := a.headCodes[head.HeadSHA]
		if !coded {
			headCode = int32(len(a.headCodes) + 1)
			a.headCodes[head.HeadSHA] = headCode
		}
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
		credited, uncredited := head.attributionRules()
		c.creditedRule, c.uncreditedRule = append(c.creditedRule, int32(credited)), append(c.uncreditedRule, int32(uncredited))
		c.pullRequestID, c.pullRepositoryID = append(c.pullRequestID, head.PullRequestID), append(c.pullRepositoryID, head.PullRepositoryID)
		c.hasMerge = append(c.hasMerge, head.MergeCommitSHA != "")
		c.headCode = append(c.headCode, headCode)
		c.stateCode = append(c.stateCode, headStateCode(head.State))
		c.readVia = append(c.readVia, head.ReadVia)
		c.hasReadVia = append(c.hasReadVia, head.ReadVia != "")
		c.headRepo = append(c.headRepo, head.HeadRepo)
		c.headRepoID = append(c.headRepoID, head.HeadRepoID)
		c.hasHeadRepo = append(c.hasHeadRepo, head.HeadRepo != "")
		c.ciForkRepo = append(c.ciForkRepo, head.ciForkRepair)
	}
}

func (c *answerColumns) equalsButCheckedAt(place int, head PullRequestHead) bool {
	credited, uncredited := head.attributionRules()
	return c.repo[place] == head.Repo && c.headSHA[place] == head.HeadSHA && c.baseRef[place] == head.BaseRef &&
		c.state[place] == head.State && c.headRef[place] == head.HeadRef && c.mergeCommit[place] == head.MergeCommitSHA &&
		sameText(c.issueKey[place], head.IssueKey) && c.complete[place] == head.AttributionComplete &&
		c.creditedRule[place] == int32(credited) && c.uncreditedRule[place] == int32(uncredited) &&
		c.pullRequestID[place] == head.PullRequestID && c.pullRepositoryID[place] == head.PullRepositoryID &&
		sameMoment(c.mergedAt.at(place), head.MergedAt) &&
		sameMoment(c.eventAt.at(place), head.EventAt) && c.readVia[place] == head.ReadVia &&
		c.headRepo[place] == head.HeadRepo && c.headRepoID[place] == head.HeadRepoID && c.ciForkRepo[place] == head.ciForkRepair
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

func (a HeadAnswers) args() []any {
	c := a.columns
	return []any{
		c.repo, c.number, c.headSHA, c.baseRef, c.state, c.issueKey, c.complete, c.eventAt.times, c.checkedAt.times,
		c.eventAt.present, c.checkedAt.present,
		c.headRef, c.mergeCommit, c.mergedAt.times, c.mergedAt.present, c.creditedRule, c.hasMerge,
		c.headCode, c.stateCode, c.readVia, c.hasReadVia,
		c.headRepo, c.headRepoID, c.hasHeadRepo, c.uncreditedRule, c.pullRequestID, c.pullRepositoryID,
		c.ciForkRepo,
	}
}

// CIRecordRepo is, for a pull_request_heads row h, the repository Dispatch read the pull request
// through (read_via), else its own.
const CIRecordRepo = `coalesce(h.read_via, h.repo)`

// CIRecordRepos is, for a pull_request_heads row h, every repository, lowercased, whose CI record
// and CI checks map the results read may read at its head: CIRecordRepo, the row's own repository
// and its head's (NewestHead.CIRecordRepo), and its ordinary CI record repository
// (AttributedHead.CIOrdinaryRepo, the fork of a row known only from a fork's commit read-through).
// The merge bot's landing guard reads each (mergebotstore.Store.CIRecordRevisions).
const CIRecordRepos = `array[lower(` + CIRecordRepo + `), lower(h.repo),
	lower(pull_request_head_repository(h.repo, h.head_repo, h.read_via)), lower(` + ciOrdinaryHeadRepository + `)]`

var headsAttributedQuery = `
	select repo, number, head_sha, head_ref, base_ref, merge_commit_sha, is_open, checked_at, event_at, linked_repo, head_repo, merged_at, attribution_rule,
		row_number() over (partition by is_open order by ` + NewestMergeFirst + `, repo) as merge_rank,
		lower(head_repo) = lower(repo) and pull_request_head_in_repo(repo, number) as in_repo,
		ci_ordinary_repo, coalesce(ci_read_whole_sha, ''), ci_read_whole_asks,
		` + CurrentScopedCIReads + `, outside_main from (
		select distinct on (lower(repo), number, head_sha, checked_at, event_at)
			repo, number, head_sha, head_ref, base_ref, merge_commit_sha, is_open, checked_at, event_at, linked_repo, head_repo, merged_at, attribution_rule,
			ci_ordinary_repo, ` + headCIReadWholeColumns + `, outside_main
		from (
			select h.repo, h.number, h.head_sha, h.head_ref, h.base_ref, h.merge_commit_sha, h.state = 'open' as is_open,
				h.checked_at, h.event_at, '' as linked_repo,
				pull_request_head_repository(h.repo, h.head_repo, h.read_via) as head_repo, h.merged_at, h.attribution_rule,
				` + ciOrdinaryHeadRepository + ` as ci_ordinary_repo, h.ci_read_whole_sha, h.ci_read_whole_asks, h.ci_read_whole_scoped,
				false as outside_main
			from pull_request_heads h
			where h.issue_key = $1 and h.state in ('open', 'merged')
			union all
			select h.repo, h.number, h.head_sha, h.head_ref, h.base_ref, h.merge_commit_sha, h.state = 'open', h.checked_at, h.event_at, l.repo,
				pull_request_head_repository(h.repo, h.head_repo, h.read_via), h.merged_at, h.attribution_rule,
				` + ciOrdinaryHeadRepository + `, h.ci_read_whole_sha, h.ci_read_whole_asks, h.ci_read_whole_scoped,
				` + linkedOutsideMain + `
			from linked_pulls l
			` + linkedHeadJoin + `
			where h.state in ('open', 'merged')
		) arms
		order by lower(repo), number, head_sha, checked_at, event_at, linked_repo desc
	) h
	order by greatest(checked_at, event_at) desc nulls last, number desc, repo`

// linkedOutsideMain is whether main's read of the issue's heads (HeadsAttributedTo) did not
// return the linked row h: main's linked arm asked read_via is null, and kept the row known only from
// a fork's commit read-through under the fork, which the issue's link to the parent does not name.
// A row the issue's key also holds was main's by its attributed arm (AttributedHead.OutsideMain).
const linkedOutsideMain = `(h.issue_key is distinct from $1 and (h.read_via is not null or ` + onlyCIForkRepair + ` is true))`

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
// attributed to that issue. The linked rows are read through pull_request_heads_one_row, one row for
// each linked pull request.
//
// answers is what the caller's own request learned from GitHub and stored nowhere (HeadAnswers): a
// writer's read passes none and reads the stored rows, and a read-only caller's read passes its
// own and reads the stored rows with them laid on.
// A proposed basis instead previews the edit against stored heads only.
//
// sharedCommits restricts the read to the first pull request, by repository and number, that held
// both commits as heads. Current and former heads share one statement because a push can move a
// commit between them. This stored-only evidence takes no request answers or proposed basis.
func (a *Attributor) HeadsAttributedTo(ctx context.Context, q store.Queryer, issueKey string, answers HeadAnswers, proposed *ProposedHeadBasis, sharedCommits *[2]string) ([]AttributedHead, error) {
	var rows pgx.Rows
	var err error
	switch {
	case sharedCommits != nil && (proposed != nil || !answers.empty()):
		return nil, fmt.Errorf("read the pull request heads of %s: shared commits are read from stored rows alone, with no answers and no proposed basis", issueKey)
	case sharedCommits != nil:
		rows, err = q.Query(ctx, sharedPullRequestHeadRepoQuery, issueKey, sharedCommits[0], sharedCommits[1])
	case proposed != nil:
		var urls []string
		if proposed.Links != nil {
			urls = *proposed.Links
		}
		rows, err = q.Query(ctx, headsAttributedAfterRead, issueKey, proposed.Repo, proposed.Links != nil, urls)
	case answers.empty():
		rows, err = q.Query(ctx, headsAttributedWriterRead, issueKey)
	default:
		rows, err = q.Query(ctx, headsAttributedAnsweredRead, append([]any{issueKey}, answers.args()...)...)
	}
	return scanAttributedHeads(rows, err, issueKey)
}

var sharedPullRequestHeadRepoQuery = "with attributed as (" + headsAttributedWriterRead + `)
	select h.* from attributed h
	where (h.head_sha = $2 or exists (
		select from pull_request_former_heads f
		where lower(f.repo) = lower(h.repo)
		  and f.number = h.number and f.head_sha = $2
	)) and (h.head_sha = $3 or exists (
		select from pull_request_former_heads f
		where lower(f.repo) = lower(h.repo)
		  and f.number = h.number and f.head_sha = $3
	))
	order by repo, number
	limit 1`

var headsAttributedAfterRead = "with recursive " + linkedPullsTerm("\n\t"+storedIssueLinkURLs+` and not $3::boolean
	union all
	select unnest($4::text[]) where $3::boolean`, "", "link.repo is distinct from lower($2::text)") +
	",\n\t" + storedHeadsRelation + "\n" + headsAttributedQuery

// ProposedHeadBasis previews a repository or link edit against stored pull request heads.
// A nil Links field keeps the issue's stored links.
type ProposedHeadBasis struct {
	Repo  *string
	Links *[]string
}

func scanAttributedHeads(rows pgx.Rows, err error, issueKey string) ([]AttributedHead, error) {
	if err != nil {
		return nil, fmt.Errorf("read the pull request heads of %s: %w", issueKey, err)
	}
	defer rows.Close()
	var heads []AttributedHead
	for rows.Next() {
		var head AttributedHead
		var scope *ScopedCIReads
		if err := rows.Scan(&head.Repo, &head.Number, &head.HeadSHA, &head.HeadRef, &head.BaseRef, &head.MergeCommitSHA, &head.Open, &head.CheckedAt, &head.EventAt,
			&head.LinkedRepo, &head.HeadRepo, &head.MergedAt, &head.AttributionRule, &head.MergeRank, &head.InRepo,
			&head.CIOrdinaryRepo, &head.CIReadWholeSHA, &head.CIReadWholeAsks, &scope, &head.OutsideMain); err != nil {
			return nil, fmt.Errorf("read the pull request heads of %s: %w", issueKey, err)
		}
		if scope != nil {
			head.CIReadWholeScope = *scope
		}
		heads = append(heads, head)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the pull request heads of %s: %w", issueKey, err)
	}
	return heads, nil
}

// NewestHead is the one pull request head the results read derives a check CI proves at: the pull
// request's repository (the row's key), the repository of its head commit (HeadRepo, as
// AttributedHead holds it), the pull request's number and its head commit.
type NewestHead struct {
	Repo     string
	HeadRepo string
	Number   int
	HeadSHA  string
}

// NewestPullRequestHead is the head of the open pull request of the highest number attributed
// to issueKey, or, where none is open, the final head of its merged pull request that merged
// last, and false where Dispatch holds neither. GitHub's numbers rise, so the highest is the
// newest open one; merged pull requests are ordered by NewestMergeFirst. A read that must not
// take the newest of rows it cannot order asks first whether each holds a time (checkkit's
// Server.fillMergeTimes). Both are heads HeadsAttributedTo lists, so a result at the commit answered
// here stands at one of the heads a `before_merge` check compares its results with. A closed-unmerged
// pull request is no head. Repo is the row's key and HeadRepo the repository of its head commit,
// as HeadsAttributedTo's are: the head's check runs are read from its commit repository
// (NewestHead.CommitRepo), or from a parent's record where NewestHead.CIRecordRepo names it.
//
// The read uses pull_request_heads_issue_head's leading column, as HeadsAttributedTo's does, and
// takes the caller's request's answers as HeadsAttributedTo takes them.
func NewestPullRequestHead(ctx context.Context, q store.Queryer, issueKey string, answers HeadAnswers) (NewestHead, bool, error) {
	var row pgx.Row
	if answers.empty() {
		row = q.QueryRow(ctx, newestPullRequestHeadWriterRead, issueKey)
	} else {
		row = q.QueryRow(ctx, newestPullRequestHeadAnsweredRead, append([]any{issueKey}, answers.args()...)...)
	}
	var head NewestHead
	err := row.Scan(&head.Repo, &head.HeadRepo, &head.Number, &head.HeadSHA)
	if errors.Is(err, pgx.ErrNoRows) {
		return NewestHead{}, false, nil
	}
	if err != nil {
		return NewestHead{}, false, fmt.Errorf("read the newest pull request head of %s: %w", issueKey, err)
	}
	return head, true, nil
}

const newestPullRequestHeadQuery = `
	select repo, pull_request_head_repository(repo, head_repo, read_via), number, head_sha from pull_request_heads
	where issue_key = $1 and state in ('open', 'merged')
	order by state = 'open' desc, ` + NewestMergeFirst + `
	limit 1`

const newestPullRequestHeadWriterRead = storedHeadsWith + newestPullRequestHeadQuery

var newestPullRequestHeadAnsweredRead = "with recursive " + answeredHeadsRelation(2, "") + "\n" + newestPullRequestHeadQuery

// HeadStoredAt reports whether sha is the head of an open or merged pull request stored for
// repoFull, whatever issue it is attributed to (stored): whether Dispatch holds a pull request at
// that commit, a row the pull request's own events keep current and the reconcile reads whenever
// a write leaves it unread. It is a weaker question than HeadAttributedTo's and it is asked for
// another purpose — the results read asks it before it reads GitHub for a commit, since a read
// from there repairs nothing about a commit such a row already heads
// (checkkit's ComparisonReader.readThroughHead).
//
// Beside it, it reports whether such a row is unattributed for issueKey (unattributed): a row
// whose attribution an incomplete write left (attribution_complete false, UpsertPullRequestHead),
// crediting another issue or none. Such a row may be issueKey's pull request, since the
// source its write could not read may name issueKey, so the results read reads the commit through
// past it, and where it still stands after that read, answers the discovery failed. A row
// attributed to issueKey is a basis of issueKey's checks whatever its completeness, so it is no
// such row.
//
// A parent's pull request whose head is repoFull's commit (namesStoredAt) never counts for stored,
// not even for the issue it credits: it says nothing of repoFull's own pull requests at that
// commit. One whose events never reached Dispatch is found only by the read of repoFull's commit,
// which GitHub answers with it beside the parent's, and no read of that commit need have written
// the parent's row, which the parent's own events, the parent pull requests step and a read through
// another commit write too. Where the parent's row is a basis of a check, the results read stands a
// result at its commit on that basis and asks nothing here (comparisonReader.resultBasisAt before
// each read through); where it is none, credited to another issue or to none or on a branch the
// check does not name, the read reads that commit as it reads one no row heads, and a read of it
// already answered holds the next off on its own (commit_pull_reads and CommitPullReads,
// api/results_comparison.go's answeredElsewhereHolds and discover). Such a row still counts for
// unattributed: one whose attribution is incomplete may be issueKey's.
//
// Both answers are one statement over the rows the read sees, the request's answers laid on, so
// a read-only caller reads the completeness its own answers lay as a writer's read reads the
// completeness its store wrote.
//
// A closed-unmerged row is counted for nothing, as HeadAttributedTo counts it for nothing: it
// is no basis a result stands at, the reconcile keeps no such row in its passes
// (StalePullRequestHeads takes the open and the merged), and a pull request closed at a
// commit does not stop another being opened from the same head. Counting one would leave every
// result at that commit standing at no basis for good.
//
// repoFull is the repository, compared without case, as every other comparison of a repository
// here is: a row written from a `pull_request` envelope carries GitHub's own spelling of the
// repository (`Acme/Widgets`), while the results read is passed the lowercased spelling an issue's
// own repository and a project's default repository are stored under (refs.ExternalRepo), so an
// exact comparison would answer "no row" for a repository whose owner writes their name with
// capitals. repoFull's own rows are one index lookup on pull_request_heads_repo_head (migration
// 20261105112616), which is built on `(lower(repo), head_sha)` for that reason:
// pull_request_heads_issue_head is partial on `issue_key is not null` and keyed on the issue, so it
// serves no lookup by repository and head commit. A parent's rows whose head is repoFull's commit
// are a second lookup, on pull_request_heads_cross_head (migration 20270101233010).
//
// answers is the caller's request's, as HeadsAttributedTo takes them: a head an earlier
// read-through of a read-only caller's request learned holds that read off GitHub, as the row a
// writer's read-through stored holds the writer's off. Of them it lays only the answers of the
// pull requests that can change its answer (headStoredAtAnswers), so a learn that reads many
// commits through lays each commit's few pull requests and not every head learned before it. Each
// call still unnests, sorts and aggregates every answer of the request to pick those
// (answered_heads and answer_places in answeredHeadsRelation), so one learn of N commits costs N
// times the request's answers.
func HeadStoredAt(ctx context.Context, q store.Queryer, repoFull, sha, issueKey string, answers HeadAnswers) (stored, unattributed bool, err error) {
	var row pgx.Row
	if answers.empty() {
		row = q.QueryRow(ctx, headStoredAtWriterRead, repoFull, sha, issueKey)
	} else {
		row = q.QueryRow(ctx, headStoredAtAnsweredRead, append([]any{repoFull, sha, issueKey}, answers.args()...)...)
	}
	if err = row.Scan(&stored, &unattributed); err != nil {
		return false, false, fmt.Errorf("read the stored pull request heads of %s at %s: %w", repoFull, sha, err)
	}
	return stored, unattributed, nil
}

const headStoredAtQuery = `
	select count(*) filter (where lower(repo) = lower($1)) > 0,
		coalesce(bool_or(not attribution_complete and issue_key is distinct from $3::text), false)
	from pull_request_heads
	where ` + namesStoredAt + ` and head_sha = $2 and state in ('open', 'merged')`

// namesStoredAt is true of a row whose head commit $1 holds: its own repository's, or a pull
// request's whose head is another repository's (head_repo), which pull_request_heads_cross_head
// serves.
const namesStoredAt = `(lower(repo) = lower($1)
		or (head_repo is not null and lower(head_repo) <> lower(repo) and lower(head_repo) = lower($1)))`

const headStoredAtWriterRead = storedHeadsWith + headStoredAtQuery

var headStoredAtAnsweredRead = "with recursive " + answeredHeadsRelation(4, headStoredAtAnswers) + "\n" + headStoredAtQuery

const headStoredAtAnswers = `lower(answer.repo) = lower($1) and answer.head_sha = $2
	or lower(answer.head_repo) = lower($1) and answer.head_sha = $2
	or (lower(answer.repo), answer.number) in (` + headsStoredAtCommit + `)`

const headsStoredAtCommit = `select lower(repo), number from public.pull_request_heads where ` + namesStoredAt + ` and head_sha = $2`

// PullRequestHeadBatch is how many rows the reconcile reads in one pass.
const PullRequestHeadBatch = 200

// StalePullRequestHeads offers at most limit rows: unread open or merged rows, rows judged
// under an older rule, open rows missing current attribution inputs, and attributed open rows
// missing a base observation or holding conflicting base observations. The unread rows have
// their own selection. The other rows share the rejudge budget.
//
// A stamped row is eligible again when a writer leaves it unread, a newer rule can judge it,
// or its attribution inputs or base observation need a read. The reconcile reads a parent's
// pull request each ParentPullRequestReadEvery, since no event of it reaches Dispatch.
// GitHub's `pull_request` events carry each change GitHub makes to an open pull request — a push
// is `synchronize`, a close or a merge `closed`, a reopen `reopened`, a new base branch `edited`,
// and a rename of its head branch closes it. The intake writes the row from each
// (recordPullRequestHead). A delivery the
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
//   - a delivery GitHub stopped keeping (72 hours) and an envelope that aged out of the stream (72
//     hours) before Dispatch consumed it;
//   - an issue's move to another repository, a link to a GitHub issue the pull request's body
//     cites, and an issue created after the pull request named its key;
//   - the same three Dispatch changes on a row an event keeps without attributing it, which reads
//     nothing of Dispatch: while the row stores no commit keys at its head, an event that cannot
//     change its inputs keeps the issue its last read decided (keptHeadRead), so each of the three
//     reaches the row only at the next write that attributes it;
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
// A rule-based read can move a credited row, so this term includes both credited and uncredited
// open and merged rows older than AttributionGitHubReadRule.
// The rule term excludes rows offered by the unread term, which already offers them whenever
// there is room under the limit, so a row is not read twice in one pass.
//
// An unread write, an older rule that qualifies for a read, or a missing base observation owes
// one offer. The read ends the offer unless it leaves the row unread (headReadConflict or a
// refresh whose commit list GitHub failed to return, readPullRequestHead).
// Readers stamp attribution_rule and checked_at:
// reconcile's own refresh (RefreshPullRequestHead), MarkPullRequestHeadChecked for a row it could
// not read at all, the read-through, and a complete envelope that says the state. A merge
// envelope that leaves an attributed pull without both GitHub IDs keeps it due for a refresh.
// Refreshes stamp the current rule whether or not GitHub's answer attributed the row, except
// when GitHub failed to return the commit list. The row comes back when a later write leaves it
// unread or it still owes a base observation or an identity read.
// A row that keeps its issue because a GitHub repository id is unknown (AttributionRuleVersion) is
// left out until the issue's project has recorded one, since a read before that changes nothing
// and would take the place of a row it could settle. A row credited to nobody that an id could
// credit is left out until a project has recorded the id of the pull request's repository after the
// row's read, so one whose repository has another id than the project's is not read for it.
// Keep the upsertHeadEnvelopeIdentityDue reset on the event path for read/write parity because
// answeredHeadsRelation passes an empty fromEvent to headLaidRules and therefore omits event writes.
// A REST answer that carries no base SHA still records that the row was read, as does a terminal
// refusal (MarkPullRequestHeadChecked), so a missing SHA alone never keeps a row in the batch.
//
// The unread and older-rule selections have partial indexes on open rows, unread merged rows,
// and merged rows with older attribution.
// PostgreSQL still reads the whole table for the rule half where it expects that to cost less.
//
// The rule half also offers a complete open row stamped under the read rule or the current rule
// that stores no read inputs (read_inputs_digest). Its refresh stores the inputs and, where the
// commits can decide its issue, the commit keys, so an event the row's read stands for keeps it
// without a read (keptHeadRead) and the keys are filled off the
// event path. A read that got no answer stores an empty digest to end that offer. An open row with
// complete attribution and missing provider IDs is then retried once its last read is no later than
// retryBefore, behind the existing offers; one that refused GitHub's answer is not (refusedAnswerDigest).
//
// The rule half is read in a pass of its own, bounded by RejudgedHeadsPerPass, and the rest of
// limit goes to the rows a reader meets now, the rows a write left unread, whose read decides a
// live result or ends an offer. A production-shaped table was measured at 12,000 merged rows,
// against an installation's 5,000 reads an hour.
// That population is not a current API-call count: each refreshed row costs one pull-request read
// plus commit pages when no rank above commit trailers names an issue, even when title or body
// mentions already do (attributeHead), at most 100 commits per page. RejudgedHeadsPerPass bounds
// rows per pass, and the reconcile reads the rule half under a budget of RuleRaiseCallsPerPass
// calls (reconcilePullRequestHeads). The reconcile also stamps same-repository rows from stored
// inputs without a call (settleSameRepositoryHeads). At most one pass runs in each 4.5-minute
// period of the reconcile's lease. RejudgedHeadsPerPass applies to the sum of the two selects, so a pass
// never offers more than limit rows. The rule half
// offers open rows before merged ones within that same bound: an open row's head decides a live
// result and was stamped recently by its own events, so read-time order alone would leave it
// behind the merged backlog.
// If repository proof is due, the rejudge budget makes room for one proof and one ordinary
// checked row within the same batch limit. Any room the checked offers leave goes to unread rows.
//
// A row can refuse GitHub's answer: no write ends a merge, and none lays an older copy over a row.
// For lateCopyLimit after the row's own event such an answer can be a late copy of the pull request,
// so the row stays due. After that the answer is of another pull request, one of a repository that
// has taken the name, and each later answer would be refused too. The pass then settles the row
// under the current rule, as after a 404 (settleRefusedAnswer).
//
// Neither select offers a row with a read_via, a pull request of a fork's parent: the parent pull
// requests step reads it, with the fork's installation token (readPullRequestHead mints
// read_via's, whoever reads the row) and under its own caller kind (Reconcile.ReadParentPullRequests):
// an open one once its last read is ParentPullRequestReadEvery old, and a merged one if no read
// has stamped it. A merged one whose last read is that old is also read if it stands below
// AttributionGitHubReadRule and does not wait for a repository id. An offer here would read the row twice.
func StalePullRequestHeads(ctx context.Context, pool *store.Pool, limit int, now, retryBefore time.Time) ([]PullRequestHead, error) {
	heads, _, err := listStaleOffers(ctx, pool, limit, now, retryBefore)
	return heads, err
}

// refusedOpenPullWithoutIdentity is a row the rule half offers again once retryBefore passes its
// last read: open and complete, under the read rule or the current rule ($1, $6, as the offer of a
// row with no read inputs), stamped by a read that got no answer, and holding no provider IDs.
const refusedOpenPullWithoutIdentity = `(state = 'open' and issue_key is not null and attribution_complete
	and attribution_rule in ($1, $6) and event_at is not null and facts_at is not null
	and read_inputs_digest = '' and base_sha_head is not null and not base_sha_unordered
	and (coalesce(pull_repository_id, 0) <= 0 or coalesce(pull_request_id, 0) <= 0))`

var stalePullRequestOffersQuery = `with recursive ` + issuesAwaitingRepositoryID + `,
	unread as materialized (
		select repo, number from pull_request_heads
		where read_via is null
		  and ((state = 'open' and checked_at is null)
		    or (state = 'merged' and checked_at is null))
		order by repo, number
		limit $2
	), proof_due as (
		select h.repo, h.number, false as task_base_due, true as merged,
		       coalesce(h.task_repository_refresh_after, h.checked_at) as due_at,
		       false as retry_identity,
		       h.pull_repository_id as proof_repository_id, h.pull_request_id as proof_pull_id
		` + legacyTaskPullsNeedingRepositoryProof + ` and h.attribution_rule >= $1
		  and not (h.state = 'open' and ((h.attribution_rule in ($1, $6) and h.read_inputs_digest is null)
		        or (h.base_sha_head is null or h.base_sha_unordered)))
		  and (h.task_repository_refresh_after is null or h.task_repository_refresh_after <= $3)
	), reserved as (
		select * from proof_due order by due_at, repo, number
		limit (least($2::bigint, $4::bigint) > 1)::int
	), budget as (
		select least($2::bigint, $4::bigint, greatest(
			$2::bigint - (select count(*) from unread),
			2 * (select count(*) from reserved))) as capacity
	), ordinary_due as not materialized (
		select repo, number, false as task_base_due, state <> 'open' as merged, checked_at as due_at,
		       (` + refusedOpenPullWithoutIdentity + `) is true as retry_identity,
		       0::bigint as proof_repository_id, 0::bigint as proof_pull_id
		from pull_request_heads where read_via is null and checked_at is not null
		  and ((state in ('open', 'merged') and attribution_rule < $1 and not ` + headAwaitsRepositoryID + `)
		    or (state = 'open' and attribution_complete and
		        ((attribution_rule in ($1, $6) and read_inputs_digest is null)
		         or (issue_key is not null and (base_sha_head is null or base_sha_unordered))))
		    or (` + refusedOpenPullWithoutIdentity + ` and checked_at <= $5))
		union all
		select repo, number, true, true, coalesce(task_base_refresh_after, checked_at), false, 0::bigint, 0::bigint
		from pull_request_heads where read_via is null and attribution_rule >= $1
		  and (task_base_refresh_after is null or task_base_refresh_after <= $3)
		  and ` + taskPullBaseOwed + `
	), checked_companion as (
		select repo, number from ordinary_due
		order by retry_identity, task_base_due, merged, due_at, repo, number
		limit (select count(*) from reserved)
	), due as (
		select * from ordinary_due
		union all
		select proof.* from proof_due proof
		where not exists (select from reserved where repo = proof.repo and number = proof.number)
	), rejudged as (
		(select * from due
		 order by ((repo, number) in (select repo, number from checked_companion)) desc,
		          retry_identity, proof_repository_id > 0, task_base_due, merged, due_at, repo, number
		 limit (select capacity - (select count(*) from reserved) from budget))
		union all
		select * from reserved
	), offers as (
		(select repo, number, false as rejudged, false as task_base_due, false as merged,
		        null::timestamptz as due_at, false as retry_identity, 0::bigint as proof_repository_id, 0::bigint as proof_pull_id
		 from unread order by repo, number limit ($2 - (select count(*) from rejudged)))
		union all
		select repo, number, true, task_base_due, merged, due_at, retry_identity, proof_repository_id, proof_pull_id
		from rejudged
	)
	select repo, number, task_base_due, proof_repository_id, proof_pull_id,
	       rejudged and not task_base_due and proof_repository_id = 0 as rule_half from offers
	order by rejudged, retry_identity, proof_repository_id > 0, task_base_due, merged, due_at, repo, number`

// listStaleHeadHalves is StalePullRequestHeads' offers apart, each half in its order: direct
// holds the rows a write left unread and the task pull base and repository proof offers, which
// their own due times and RejudgedHeadsPerPass bound, and rejudged holds the rule half, which the
// reconcile reads under its call budget (reconcilePullRequestHeads).
func listStaleHeadHalves(ctx context.Context, pool *store.Pool, limit int, now, retryBefore time.Time) (direct, rejudged []PullRequestHead, err error) {
	heads, ruleHalf, err := listStaleOffers(ctx, pool, limit, now, retryBefore)
	if err != nil {
		return nil, nil, err
	}
	for index, head := range heads {
		if ruleHalf[index] {
			rejudged = append(rejudged, head)
		} else {
			direct = append(direct, head)
		}
	}
	return direct, rejudged, nil
}

// RejudgedHeadsPerPass bounds reads for older attribution, missing inputs, missing or ambiguous bases, and missing repository proof.
// RuleRaiseCallsPerPass limits the GitHub calls the rule half's reads may make. The rest of the
// batch is available for unread rows.
const RejudgedHeadsPerPass = 50

// headRepositoryRule is the rule that holds a pull request whose head is another repository's to
// that repository (AttributionRuleVersion 23). It changes no verdict of a pull request whose head
// is its own repository's and whose stable ID was already judged by rule 22 (AttributionGitHubReadRule).
// The settle stamps such rows without a read once the stored inputs confirm the head repository.
const headRepositoryRule = 23

// SettledHeadsPerPass is the most rows one reconcile pass stamps from their stored inputs
// (settleSameRepositoryHeads). Each stamp fills the row's head repository, which owes its check
// states (check_states_owe_head_update), so the pass spreads the backfill rather than owing every
// stored row's at once.
const SettledHeadsPerPass = 500

const sameRepositoryRuleRaiseProof = `
	s.attribution_rule = $1::int - 1 and s.attribution_complete and s.url is not null
	and (s.state = 'merged' or s.read_inputs_digest is not null)
	and s.pull_repository_id > 0 and s.pull_request_id > 0 and s.held_repository_id is null
	and s.head_repository_refused_id is null
	and (s.head_repo is null or lower(s.head_repo) = lower(s.repo))
	and (s.head_repo_id is null or s.head_repo_id = s.pull_repository_id)
	and pull_request_heads_moves_to(s.repo, s.number, s.url, s.read_via) is null
	and ((s.head_repo is not null and s.head_repo_id is not null)
		or (lower(s.verified_head_repository) = lower(s.repo)
			and s.verified_repository_head_sha = s.head_sha
			and s.verified_repository_event_at = s.event_at)
		or exists (select from delivery_pull_requests pr
			where lower(pr.repo) = lower(s.repo) and pr.number = s.number
				and lower(pr.attribution_head_repo) = lower(s.repo)
				and not ` + attributionInputsUnread + `))`

const settleSameRepositoryHeadsQuery = `
	with settled as (
		update pull_request_heads h
		set attribution_rule = $1, head_repo = h.repo, head_repo_id = h.pull_repository_id
		where (h.repo, h.number) in (
			select s.repo, s.number from pull_request_heads s
			where s.read_via is null and s.state in ('open', 'merged') and s.checked_at is not null
				and ` + sameRepositoryRuleRaiseProof + `
			order by s.state <> 'open', s.checked_at, s.repo, s.number
			limit $2
			for no key update of s skip locked)
		returning 1
	)
	select count(*) from settled`

// settleSameRepositoryHeads stamps under headRepositoryRule, with no GitHub call, at most
// SettledHeadsPerPass open or merged rows of the rule before it that are complete, read, keyed
// under the repository their URL names (pull_request_heads_moves_to), with no read_via. The
// head repository needs a stored name and matching ID, an own-repository observation at this
// exact head and event, or whole delivery inputs naming the row's own repository. An open row
// without a read-input digest still needs a read to fill it.
func settleSameRepositoryHeads(ctx context.Context, pool *store.Pool) (int64, error) {
	var settled int64
	if err := pool.QueryRow(ctx, settleSameRepositoryHeadsQuery, headRepositoryRule, SettledHeadsPerPass).Scan(&settled); err != nil {
		return 0, fmt.Errorf("settle the same-repository heads from their stored inputs: %w", err)
	}
	return settled, nil
}

// listStaleOffers is stalePullRequestOffersQuery's offers in its order, and for each whether it is
// of the rule half (listStaleHeadHalves).
func listStaleOffers(ctx context.Context, pool *store.Pool, limit int, now, retryBefore time.Time) ([]PullRequestHead, []bool, error) {
	rows, err := pool.Query(ctx, stalePullRequestOffersQuery,
		AttributionGitHubReadRule, limit, now, RejudgedHeadsPerPass, retryBefore, AttributionRuleVersion)
	if err != nil {
		return nil, nil, fmt.Errorf("list the stale pull request heads: %w", err)
	}
	defer rows.Close()
	var heads []PullRequestHead
	var ruleHalf []bool
	for rows.Next() {
		var head PullRequestHead
		var rule bool
		if err := rows.Scan(&head.Repo, &head.Number, &head.taskBaseDue, &head.PullRepositoryID, &head.PullRequestID, &rule); err != nil {
			return nil, nil, fmt.Errorf("list the stale pull request heads: %w", err)
		}
		heads, ruleHalf = append(heads, head), append(ruleHalf, rule)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("list the stale pull request heads: %w", err)
	}
	return heads, ruleHalf, nil
}

var stampPullRequestHeadChecked = stampPullRequestHeadCheckedAs("")

// refusedAnswerDigest marks a row that refused GitHub's answer, apart from one GitHub did not answer
// for, whose digest is empty: only the second is read again for its provider IDs.
const refusedAnswerDigest = "refused-answer"

func stampPullRequestHeadCheckedAs(digest string) string {
	return `
	update pull_request_heads set checked_at = $3, read_inputs_digest = '` + digest + `',
		attribution_rule = coalesce($4::integer, case when checked_at is null then ` + strconv.Itoa(attributionRuleUnidentified) + ` else attribution_rule end),
		base_sha = case when base_sha_unordered then null else base_sha end,
		base_sha_unordered = false,
		base_sha_head = coalesce(base_sha_head, head_sha),
		base_sha_ref = case when base_sha_head is null then base_ref else base_sha_ref end,
		base_sha_event_at = case when base_sha_head is null then event_at else base_sha_event_at end
	where repo = $1 and number = $2 and unread_marks <= $5`
}

// MarkPullRequestHeadChecked stamps checked_at on a row the reconcile read but could not
// complete — the repository unreadable, the pull request gone — so one unreadable pull request
// does not hold the batch every pass. It stamps attribution_rule with it, from the constant and
// not from a parameter, since the row the caller could not read is one the current rule has now
// been offered: that is the same bound the refresh carries, and without it a merged row credited
// to nobody whose pull request is gone would come back to the merged arm every pass for ever. It
// reads no attribution, so it leaves the row's issue and its attribution_complete as the last
// write left them (UpsertPullRequestHead). A read of a parent's pull request that GitHub failed to
// answer now keeps the row's rule instead, and gives a row with no read time, whatever left it
// unread, the rule of one that owes a read (ReadParentPullRequests).
//
// unreadMarks is the number of the newest mark when the read began, 0 where none had been made. A
// row with a later mark is left unread (UpsertPullRequestHead).
func MarkPullRequestHeadChecked(ctx context.Context, pool *store.Pool, repoFull string, number int, unreadMarks int64, now time.Time) error {
	if err := execDiscoveryWrite(ctx, pool, stampPullRequestHeadChecked, repoFull, number, now, AttributionRuleVersion, unreadMarks); err != nil {
		return fmt.Errorf("stamp the head of %s#%d: %w", repoFull, number, err)
	}
	return nil
}

const lateCopyLimit = time.Hour

func settleRefusedAnswer(ctx context.Context, pool *store.Pool, answer PullRequestHead, now time.Time) error {
	if err := execDiscoveryWrite(ctx, pool, stampPullRequestHeadCheckedAs(refusedAnswerDigest)+`
		and coalesce(event_at < $3::timestamptz - $6::interval, true)`,
		answer.Repo, answer.Number, now, AttributionRuleVersion, answer.unreadMarks, lateCopyLimit); err != nil {
		return fmt.Errorf("settle the head of %s#%d, which refuses GitHub's answer: %w", answer.Repo, answer.Number, err)
	}
	return nil
}

// markOwnReadRefused stamps a row whose read refused repoFull's own pull request of the number in
// place of the one the row's url names (headRead.refusesOwnRead). Main read that pull request
// there: where GitHub answered it, main applied or refused the answer and offered the row no retry
// (refusedAnswerDigest); where GitHub did not, main's retry of an open row without provider ids
// (refusedOpenPullWithoutIdentity) read it again. This read never reads that pull request, which is
// another one than the row's, so a retry could only ask again for the installation of the url's
// repository in every pass: the stamp ends the offer as a refused answer does.
func markOwnReadRefused(ctx context.Context, pool *store.Pool, repoFull string, number int, unreadMarks int64, now time.Time) error {
	if err := execDiscoveryWrite(ctx, pool, stampPullRequestHeadCheckedAs(refusedAnswerDigest),
		repoFull, number, now, AttributionRuleVersion, unreadMarks); err != nil {
		return fmt.Errorf("stamp the head of %s#%d, which refuses its own repository's pull request: %w", repoFull, number, err)
	}
	return nil
}

func stampRefusedWindowHead(ctx context.Context, pool *store.Pool, repoFull string, number int, unreadMarks int64, now time.Time) error {
	err := execDiscoveryWrite(ctx, pool, `
		with stamped as (`+stampPullRequestHeadChecked+`
			returning number, state, issue_key
		), owed as (
			insert into pull_request_link_reads (repo, number, generation, due_at)
			select lower($1), number, nextval('pull_request_link_read_generations'), clock_timestamp() + $6::interval
			from stamped where state = 'open' and issue_key is null
			on conflict (repo, number) do update set generation = excluded.generation
			returning repo
		)
		select pg_notify($7, '') from owed`,
		repoFull, number, now, AttributionRuleVersion, unreadMarks, windowLinkRetryAfter, mergewindow.MergeWindowChannel)
	if err != nil {
		return fmt.Errorf("stamp the unread head of %s#%d: %w", repoFull, number, err)
	}
	return nil
}

var pullRequestLink = regexp.MustCompile(pullRequestURLPattern)

// LeaveLinkedHeadsUnread leaves unread the open or merged head row of each pull request whose own
// URL is one of urls, the links an issue write added or removed (issuekit's Server.WriteIssue). A link is the
// first source of a pull request's attribution
// (attributionCandidates), and no GitHub event reports one, while no pass reads a row a read has
// stamped (StalePullRequestHeads): without this a link would reach the row only at the pull
// request's next event. The delivery reconcile's next pass reads each such row once and judges it
// with the links as they now stand; until then the row keeps the issue its last read gave it. The
// merge window's read of such a pull request is owed by the write itself, in its transaction
// (QueueLinkedReads), not by this.
//
// A URL is matched as the attribution matches it, without case. A URL that is no pull request's
// own URL names no row. A closed row is left as it is, since no pass reads one. A row already unread
// is marked too: a read that began before the link must not end it (UpsertPullRequestHead).
//
// The caller writes this after the issue write commits, not inside its transaction. That
// transaction holds the issue's owner lock, and a head write that moves an attribution locks the
// row first and the owners after it (UpsertPullRequestHead), so a row locked under the owner lock
// could make each wait for the other. A process that stops between the commit and this write
// loses the mark, and the link then reaches the row at the pull request's next event, as the
// attribution inputs no write reaches do; the window's read, owed in the transaction, is not lost.
// The mark commits in a transaction of the shared pool of its own, which takes no request-write
// step and no commit mark a keyed request's context carries (store.AsideFromRequest): it is the
// reconcile's bookkeeping of a write that has committed and marked its request's Idempotency-Key,
// and no part of that write. It does take the Legion fence's step (store.WithFenceStep), so a
// raise of the fence between a daemon's write and this one can lose the mark too.
//
// It takes the lock of each head write first (store.PullRequestHeadLockOf), each pull request in a
// transaction of its own so that it never holds two. A head write judges the links and stamps the
// row in one transaction, which hides a row it inserts and shows an unread one as unread: a mark
// that did not wait for it would pass over either, and the row would stand read without the link.
func (a *Attributor) LeaveLinkedHeadsUnread(ctx context.Context, pool *store.Pool, urls []string) error {
	repos, numbers := linkedPulls(urls)
	var failed error
	for i, repo := range repos {
		if err := leaveLinkedHeadUnread(ctx, pool, repo, int(numbers[i])); err != nil {
			failed = errors.Join(failed, fmt.Errorf("leave the head of the linked pull request %s#%d unread: %w", repo, numbers[i], err))
		}
	}
	return failed
}

func leaveLinkedHeadUnread(ctx context.Context, pool *store.Pool, repo string, number int) error {
	tx, err := pool.BeginInTurn(store.AsideFromRequest(ctx), func(ctx context.Context, tx pgx.Tx) error {
		if err := duty.CheckFence(ctx, tx); err != nil {
			return err
		}
		return lockHeadLinkReadOf(ctx, tx, repo, number)
	})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := tx.Exec(ctx, leaveHeadUnread, repo, number); err != nil {
		return err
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

const leaveHeadUnread = `
		update pull_request_heads h set checked_at = null, unread_marks = nextval('pull_request_unread_marks')
		where lower(h.repo) = lower($1) and h.number = $2 and h.state in ('open', 'merged')
	`

// QueueLinkedReads queues on b, the batch of an issue write's transaction (issuekit's Server.WriteIssue), the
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
		repos, numbers, a.mergeWindow, MergeWindowRefreshChannel, mergewindow.MergeWindowChannel, time.Duration(0))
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
		select repo, number, nextval('pull_request_link_read_generations'), clock_timestamp() + $6::interval
		from owed order by repo, number
		on conflict (repo, number) do update set generation = excluded.generation, due_at = excluded.due_at
		returning repo
	)
	select pg_notify($4, ''), pg_notify($5, '') where exists (select from written)`

const incompleteWindowAttribution = `
	with owed as (
		insert into pull_request_link_reads (repo, number, generation, due_at)
		values (lower($1), $2, nextval('pull_request_link_read_generations'), clock_timestamp() + $3::interval)
		on conflict (repo, number) do update set generation = excluded.generation
		returning repo
	)
	select pg_notify($4, '') from owed`

func (a *Attributor) oweWindowReads(ctx context.Context, tx pgx.Tx, repo string, number int, retryAfter time.Duration) error {
	if len(a.mergeWindow) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, linkedReadsOwed, []string{repo}, []int64{int64(number)}, a.mergeWindow, MergeWindowRefreshChannel, mergewindow.MergeWindowChannel, retryAfter)
	return err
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
// pass only where that event never came (StalePullRequestHeads), and a push whose pull request
// closed normally costs no GitHub call at all. A row that names the deleted branch but stays open
// -- a fork's branch of the same name, a branch pushed again -- costs one read of it, which stamps
// it open again.
//
// The repository is matched as every row is keyed, without case. A closed or merged row is left as
// it is. A row already unread is marked and counted too: a read that began before the push must not
// end it (UpsertPullRequestHead).
func (a *Attributor) LeaveClosedHeadsUnread(ctx context.Context, db dbWriter, repository, branch, after, subject string) (int64, error) {
	merged := pushMergedNumber(subject)
	deleted := commitid.Zero(after)
	if merged == 0 && !deleted {
		return 0, nil
	}
	tag, err := db.Exec(ctx, `
		update pull_request_heads set checked_at = null, unread_marks = nextval('pull_request_unread_marks')
		where lower(repo) = lower($1) and state = 'open'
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

// storedHead is a row as headIdentity weighs a read of it (storedHeadOf, headIssueBefore): name,
// the repository its head is held to (head_repo, else read_via); readVia; own, the repository its
// url names where that is another than its key (pull_request_heads_moves_to); id, the GitHub id of
// its head repository; and issueKey, its issue.
type storedHead struct {
	name, readVia, own string
	id, refusedID      int64
	pullID             int64
	issueKey, source   string
}

func (s storedHead) sameRow(other storedHead) bool {
	return s.name == other.name && s.id == other.id && s.refusedID == other.refusedID && s.issueKey == other.issueKey
}

// identitySource is the kind of write headIdentity answers: an event, which may name no head
// repository (an older listener); a read of GitHub; or the stored pass over delivery_pull_requests.
type identitySource int

const (
	identityEvent identitySource = iota
	identityGitHubRead
	identityStoredPass
)

// identityAnswer is headIdentity's answer: the head is the stored row's (same), another
// repository's that is no row's head (other), or not known (unknown: a name the row does not hold
// and no id to prove it is the same repository, or an event that names no head).
type identityAnswer int

const (
	identitySame identityAnswer = iota
	identityOther
	identityUnknown
)

// identityIn is one write's view of a pull request's head: the row's key, the pull request's own
// repository (pullRepo, the key where it is ""), the head repository's name and GitHub id as the
// write saw them, and the stored row (stored).
type identityIn struct {
	rowKey, pullRepo, headName string
	headID, pullID             int64
	stored                     storedHead
	source                     identitySource
}

// identityOut is headIdentity's answer for a write: fork says the head is another repository than
// the pull request's; heldName is the repository its credit is held to and keptIssue the issue a
// stored row of the same head repository keeps; writeName and writeID are the head repository and
// id the write stores (pull_request_heads.head_repo, head_repo_id).
type identityOut struct {
	answer              identityAnswer
	fork                bool
	heldName, keptIssue string
	writeName           string
	writeID, refusedID  int64
}

func (out identityOut) needsForkIdentity(heldID, observedID int64) bool {
	return out.fork && out.refusedID == 0 && heldID <= 0 && (out.answer != identityOther || observedID <= 0)
}

// headIdentity is the one rule every writer of a head row asks of its head: a pull
// request whose head is its own repository's is held to the row's key; one whose head is another
// repository's is held to that repository, known by its GitHub id where the row holds one, so a
// renamed fork is the same fork and a new fork of the old name is another.
func headIdentity(in identityIn) identityOut {
	stored := in.stored
	if differentPullRequestIDs(in.pullID, stored.pullID) {
		stored = storedHead{}
	}
	if stored.refusedID > 0 && (in.headName == "" || in.headID <= 0 || in.headID != stored.id) {
		return identityOut{answer: identityOther, fork: true, writeName: stored.name, writeID: stored.id,
			refusedID: cmp.Or(in.headID, stored.refusedID)}
	}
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
		out.answer, out.refusedID = identityOther, in.headID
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

func differentPullRequestIDs(a, b int64) bool {
	return a > 0 && b > 0 && a != b
}

// storedPassIdentity is the stored pass's view of a pull request's head (AttributePullRequests):
// the head repository its stored inputs were read with (delivery_pull_requests.attribution_head_repo)
// against the row of its head. It answers false where the inputs name none.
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

type recheckOutcome int

const (
	recheckSameRow recheckOutcome = iota
	recheckAgrees
	recheckOvertaken
)

// identityRecheck accepts a changed row only when its head identity and attribution still agree.
// An unchanged row still needs its attribution checked.
func identityRecheck(first, second identityOut, read, locked storedHead, judged func(heldName, keptIssue string) bool) recheckOutcome {
	if read.pullID == locked.pullID && read.sameRow(locked) {
		if judged(first.heldName, first.keptIssue) {
			return recheckSameRow
		}
		return recheckOvertaken
	}
	if second.answer == first.answer && judged(second.heldName, second.keptIssue) {
		return recheckAgrees
	}
	return recheckOvertaken
}

var errOwnPullRequestUnread = errors.New("the pull request the row's url names could not be read")

type headAttributionResult struct {
	issueKey             *string
	source               string
	reason               string
	rank                 int
	named                bool
	messages             []string
	commits              *commitKeys
	ownHead              bool
	complete             bool
	commitReadRefused    bool
	commitReadUnanswered bool
	inputsDigest         string
	kept                 *keptRead
	keptForID            bool
	creditableByID       bool
	// unheld says holdNone gave the verdict: the recheck judges the same (headAttributionCheck).
	unheld bool
}

// readIssueUnidentified reads whether the issue $1 the head row of $5#$8 is credited to is kept
// (storedIssueUnidentified), read with $2, the read's held repository id, $3 and $4, the stored and
// the read pull request ids, and the read's narrow keys $6 and citations $7. $5 is the head row's
// repository, whose merge window check shows the pull request, and the row's stored held id is the
// one the stored credit was judged with.
var readIssueUnidentified = `with recursive subjects as (select $1::text as key), ` + refs.IssueRepoTerms + `
	select exists (select from issues i ` + refs.IssueRepoJoin + ` where i.key = $1 and not ` + anotherPullRequest("$3::bigint", "$4::bigint") + `
		and ` + storedIssueUnidentified("$5::text", "$2::bigint", storedHeadHeldID, "$6::text[]", "$7::text[]") + `)`

const storedHeadHeldID = `coalesce((select max(coalesce(h.held_repository_id, h.pull_repository_id)) from pull_request_heads h
	where lower(h.repo) = lower($5::text) and h.number = $8::integer), 0)`

// unidentifiedCredit is the issue the pull request of facts is credited to where the pull request
// keeps it for a GitHub id still unknown (storedIssueUnidentified), judged with inputs, the read's.
func unidentifiedCredit(ctx context.Context, db store.Queryer, facts attributionFacts, inputs AttributionInputs) (*creditBefore, error) {
	before, err := attributionBefore(ctx, db, facts.row.Repo, facts.row.Number)
	if err != nil {
		return nil, err
	}
	if before.issue == nil {
		return nil, nil
	}
	var unidentified bool
	narrow := slices.Concat(inputs.TitleKeys, inputs.BodyTrailerKeys, inputs.CommitTrailerKeys, inputs.CommitKeys)
	if err := db.QueryRow(ctx, readIssueUnidentified, before.issue, facts.ids.heldID(), before.pullID, facts.ids.pullID,
		facts.checkRepo(), narrow, inputs.CitedIssues, facts.row.Number).Scan(&unidentified); err != nil {
		return nil, fmt.Errorf("read whether the stored issue of %s#%d has its GitHub repository ids: %w", facts.row.Repo, facts.row.Number, err)
	}
	if !unidentified {
		return nil, nil
	}
	return &before, nil
}

func (r *headAttributionResult) keepUnidentified(credit *creditBefore) {
	if credit == nil || sameText(r.issueKey, credit.issue) {
		return
	}
	r.issueKey, r.source, r.keptForID = credit.issue, credit.source, true
	r.reason = "it keeps " + *credit.issue + " until GitHub's repository ids of the pull request and of the issue's project are known"
}

func (r *headAttributionResult) commitMessagesCanDecide() bool {
	return r.ownHead && !(r.named && r.rank < rankCommitTrailer)
}

func (r *headAttributionResult) refuseCommitRead() {
	r.issueKey, r.source, r.complete = nil, string(sourceNone), false
	r.commitReadRefused = true
}

// keepStored is the verdict of the merge window's read of the pull request main kept under its fork
// (headCommitRead.keepsStored) where no stored commit key, title, branch or link answers. Main read
// the fork's own number there, GitHub refused it, and main stamped the row and left its issue, its
// completeness and its rule as they stood. The write keeps all three (keptRead.stands) and stamps
// the row: it owes no wait for a repository id (keptForID, creditableByID) and no later read.
func (r *headAttributionResult) keepStored(pullID int64) {
	r.issueKey, r.source, r.complete, r.unheld = nil, string(sourceNone), true, false
	r.kept, r.keptForID, r.creditableByID = &keptRead{stands: true, pullID: pullID}, false, false
	r.commitReadRefused, r.commitReadUnanswered = false, false
	r.reason = "it keeps the attribution its row stands at: Dispatch kept this pull request under its fork, " +
		"whose own pull request of the number GitHub does not serve"
}

// holdNone is the verdict for a pull request whose head is another repository's than rowRepo, the
// row's key, where only the head's commit messages could name its issue and the write pages no
// commit list of it (commitListReadable): no issue, as the attribution before the head repository
// rule (headRepositoryRule) gave it, complete where the write names the head repository
// (headRepo) and incomplete where it names none (an envelope with no head repository, which
// cannot tell a fork's head from this repository's). That rule holds such a pull request to its
// head repository by the sources the write already holds (its branch, a link, stored commit keys,
// a kept read), and adds no GitHub request for it: a pull request whose head is another
// repository's and whose issue key is only in its commit messages is not held. The verdict waits
// for no GitHub repository id (keepUnidentified, creditableByID), as main's attribution of such a
// row waited for none, so no read of the row follows once an id is recorded.
func (r *headAttributionResult) holdNone(rowRepo, headRepo string) {
	r.issueKey, r.source, r.complete, r.unheld = nil, string(sourceNone), headRepo != "", true
	r.kept, r.keptForID, r.creditableByID = nil, false, false
	r.reason = attributionReasonOf(rowRepo, headRepo, nil, nil, nil)
}

func commitReadRefusedForGood(err error) bool {
	var refused *githubapp.StatusError
	var tooLarge *githubapp.ResponseTooLargeError
	switch {
	case RepositoryUnreadable(err), errors.Is(err, githubapp.ErrCommitPageUndecodable), errors.As(err, &tooLarge):
		return true
	case errors.As(err, &refused):
		return !httpoutage.Is(refused.Status)
	}
	return false
}

func canKeepUnidentifiedCredit(matches, fork bool, heldID int64) bool {
	return matches && (!fork || heldID > 0)
}

func (a *Attributor) headAttribution(ctx context.Context, logger *slog.Logger, db store.Queryer, facts attributionFacts, headRepo string) (headAttributionResult, error) {
	attributed := headAttributionResult{
		ownHead:  headInOwnRepository(facts.Repo, headRepo),
		complete: headRepo != "",
	}
	inputs := attributionInputsFrom(facts)
	attributed.inputsDigest = readInputsDigest(inputs)
	canWaitForRepositoryID := canKeepUnidentifiedCredit(attributed.ownHead, facts.ids.heldToHead, facts.ids.heldID())
	var kept *creditBefore
	if canWaitForRepositoryID {
		var err error
		if kept, err = unidentifiedCredit(ctx, db, facts, inputs); err != nil {
			return attributed, err
		}
	}
	candidates, err := a.resolveAttributionCandidates(ctx, db, facts.Repo, facts.checkRepo(), facts.URL, inputs)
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
		return candidate.decidingInput(facts.URL, facts.HeadRef, inputs.CitedIssues, &facts)
	})
	if err == nil && !declaresIssue(picked) {
		attributed.keepUnidentified(kept)
	}
	if err == nil && canWaitForRepositoryID && attributed.issueKey == nil {
		if attributed.creditableByID = len(candidates) > 0 || inputs.nameAnIssue(); !attributed.creditableByID {
			attributed.creditableByID, err = repositoryIDUnrecorded(ctx, db, facts.ids.heldID())
		}
	}
	if err != nil || len(candidates) == 0 {
		return attributed, err
	}
	attributed.named = true
	attributed.rank = candidates[0].rank
	if source == sourceTaskBinding {
		attributed.complete = true
		return attributed, nil
	}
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

type headCommitRead struct {
	at     commitHead
	stored func() (*commitKeys, error)
	kept   func(keptRead) (bool, error)
	bound  func(context.Context) (context.Context, context.CancelFunc)
	// storedOnly reads no commit from GitHub, for a head the write holds as another repository's
	// (commitListReadable; an envelope of a fork's head): where neither stored nor kept answers,
	// the head is held to none (holdNone), incomplete where headUnnamed says the write's source
	// named no head repository.
	storedOnly, headUnnamed bool
	// keepsStored marks a stored-only read of the pull request main kept under its fork by the
	// merge window, which reads the parent's number (forkKeptRow): main's read of that row's own
	// number was refused and left the row as it stood, so where neither stored keys nor the title,
	// branch or a link answer, the write keeps the row's attribution as it stands and stamps it
	// (keepStored), not holdNone.
	keepsStored bool
	// ownRepository: the write's source names the pull request's own repository as its head, so
	// a kept read may be one rule 22 judged (keptRead.ownRepository).
	ownRepository bool
}

// heldNamed is the head repository a stored-only write names (holdNone): headRepo, or "" where the
// write's source named none (headUnnamed).
func (r headCommitRead) heldNamed(headRepo string) string {
	if r.headUnnamed {
		return ""
	}
	return headRepo
}

func (a *Attributor) attributeHead(ctx context.Context, waits pageClock, logger *slog.Logger, pool *store.Pool, client *githubapp.Client, token func(context.Context) (string, error), messages *CommitMessageReads, read headCommitRead, facts attributionFacts, headRepo, pullRepo string, number int) (headAttributionResult, error) {
	attributed, err := a.headAttribution(ctx, logger, pool, facts, headRepo)
	if err != nil || !attributed.commitMessagesCanDecide() {
		return attributed, err
	}
	if facts.ids.heldToHead && facts.ids.heldID() <= 0 {
		return attributed, nil
	}
	unrecorded, err := repositoryIDUnrecorded(ctx, pool, facts.ids.heldID())
	if err != nil {
		return headAttributionResult{source: string(sourceNone)}, err
	}
	if unrecorded {
		// No commit message can credit an issue here; a stored-only write still gives holdNone's
		// verdict, which waits for no repository id, or keeps the row as it stands (keepsStored).
		if read.storedOnly && read.keepsStored {
			attributed.keepStored(facts.ids.pullID)
		} else if read.storedOnly {
			attributed.holdNone(facts.row.Repo, read.heldNamed(headRepo))
		}
		return attributed, nil
	}
	if read.stored != nil {
		keys, err := read.stored()
		if err != nil {
			return headAttributionResult{source: string(sourceNone)}, err
		}
		if keys != nil {
			facts.commits = keys
			attributed, err = a.headAttribution(ctx, logger, pool, facts, headRepo)
			attributed.commits = keys
			return attributed, err
		}
	}
	if read.kept != nil {
		kept := keptRead{digest: attributed.inputsDigest, named: attributed.named, heldID: facts.ids.heldID(), pullID: facts.ids.pullID,
			ownRepository: read.ownRepository}
		holds, err := read.kept(kept)
		if err != nil {
			return headAttributionResult{source: string(sourceNone)}, err
		}
		if holds {
			attributed.kept, attributed.keptForID, attributed.creditableByID = &kept, false, false
			return attributed, nil
		}
	}
	if read.storedOnly && read.keepsStored {
		attributed.keepStored(facts.ids.pullID)
		return attributed, nil
	}
	if read.storedOnly {
		attributed.holdNone(facts.row.Repo, read.heldNamed(headRepo))
		return attributed, nil
	}
	if client == nil {
		attributed.refuseCommitRead()
		attributed.commitReadUnanswered = true
		return attributed, nil
	}
	owner, repo, err := refs.SplitGitHubRepo(pullRepo)
	if err != nil {
		return headAttributionResult{source: string(sourceNone)}, err
	}
	readCtx := ctx
	if read.bound != nil {
		var cancel context.CancelFunc
		readCtx, cancel = read.bound(ctx)
		defer cancel()
	}
	messagesRead, readErr := messages.readAt(readCtx, waits, client, func() (string, error) { return token(readCtx) }, owner, repo, number, read.at)
	if readErr != nil {
		if limited, ok := githubapp.AsRateLimit(readErr); ok {
			return headAttributionResult{source: string(sourceNone)}, limited
		}
		if errors.Is(readErr, errCallBudgetSpent) {
			return headAttributionResult{source: string(sourceNone)}, readErr
		}
		logger.Debug("dispatch delivery: a pull request head is attributed without its commit messages",
			"repo", pullRepo, "number", number, "error", readErr)
		githubreads.NoteFailuref(ctx, "attribute the head of %s PR #%d without its commit messages: %w", pullRepo, number, readErr)
		attributed.refuseCommitRead()
		attributed.commitReadUnanswered = !commitReadRefusedForGood(readErr)
		return attributed, nil
	}
	facts.CommitMessages = messagesRead
	attributed, err = a.headAttribution(ctx, logger, pool, facts, headRepo)
	attributed.messages = messagesRead
	return attributed, err
}

// repositoryIDUnrecorded answers whether repositoryID is a GitHub repository id that no project
// recorded as its repository's (project_repository_ids, recordProjectRepositoryIDs); 0 or less is
// no id, and answers false.
func repositoryIDUnrecorded(ctx context.Context, db store.Queryer, repositoryID int64) (bool, error) {
	if repositoryID <= 0 {
		return false, nil
	}
	var recorded bool
	if err := db.QueryRow(ctx, `select exists (select from project_repository_ids where repository_id = $1)`,
		repositoryID).Scan(&recorded); err != nil {
		return false, fmt.Errorf("read whether a project recorded GitHub repository id %d: %w", repositoryID, err)
	}
	return !recorded, nil
}

func readInputsOf(attributed headAttributionResult, checkedAt *time.Time, named bool) *string {
	if checkedAt == nil || !attributed.complete {
		return nil
	}
	if attributed.messages != nil && !named {
		return &standsForNoInputs
	}
	return &attributed.inputsDigest
}

func headRow(repoFull, readVia string, payload pullRequestPayload, attributed headAttributionResult, checkedAt *time.Time) PullRequestHead {
	var verifiedRepository string
	var author string
	ownPull := strings.EqualFold(payload.Base.Repo.FullName, repoFull)
	if ownPull {
		verifiedRepository = headRepositoryOf(payload, repoFull)
		author = payload.User.Login
	}
	return PullRequestHead{
		Repo: repoFull, Number: payload.Number, HeadSHA: payload.Head.SHA, HeadRef: payload.Head.Ref,
		VerifiedHeadRepository: verifiedRepository,
		headRepositoryDeleted:  payload.headRepositoryDeleted,
		PullRequestAuthor:      author,
		BaseRef:                payload.Base.Ref, State: PullRequestHeadState(payload.State, payload.Merged || payload.MergedAt != nil),
		BaseSHA:  payload.Base.SHA,
		IssueKey: attributed.issueKey, AttributionSource: attributed.source, AttributionReason: attributed.reason,
		AttributionComplete: attributed.complete, Title: payload.Title, URL: payload.HTMLURL,
		ReadVia:          readVia,
		PullRepositoryID: payload.Base.Repo.ID, PullRequestID: payload.ID,
		EventAt: payload.UpdatedAt, CheckedAt: checkedAt, MergeCommitSHA: mergeCommitOf(payload),
		MergedAt: payload.MergedAt, commitKeys: readCommitKeys(payloadCommitHead(payload), attributed.messages),
		readInputs: readInputsOf(attributed, checkedAt, true),
		keptForID:  attributed.keptForID, creditableByID: attributed.creditableByID,
	}
}

func payloadCommitHead(payload pullRequestPayload) commitHead {
	return commitHead{
		sha: payload.Head.SHA, base: payload.Base.Ref,
		merged: payload.Merged || payload.MergedAt != nil, baseRead: true,
	}
}

type headCommitKeys struct {
	head, base string
	commitKeys
}

func readCommitKeys(at commitHead, messages []string) *headCommitKeys {
	if messages == nil || at.sha == "" || !at.baseRead {
		return nil
	}
	return &headCommitKeys{head: at.sha, base: at.base, commitKeys: commitKeys{keys: attributiontext.Keys(messages...), trailerKeys: commitTrailerKeys(messages)}}
}

const storeCommitKeys = `
	update pull_request_heads set commit_keys_head = $3, commit_keys_base = $4, commit_keys = $5, commit_trailer_keys = $6,
		commit_keys_version = $7
	where repo = $1 and number = $2 and head_sha = $3 and base_ref = $4`

const storeReadInputs = `update pull_request_heads set read_inputs_digest = $3 where repo = $1 and number = $2`

func storedCommitKeys(ctx context.Context, db store.Queryer, repoFull string, number int, head, base string, pullID int64) (*commitKeys, error) {
	var keys commitKeys
	err := db.QueryRow(ctx, `
		select commit_keys, commit_trailer_keys from pull_request_heads
		where lower(repo) = lower($1) and number = $2 and commit_keys_head = $3 and commit_keys_base = $4 and commit_keys_version = $5
			and not `+anotherPullRequest("pull_request_id", "$6::bigint")+``,
		repoFull, number, head, base, attributiontext.Version, pullID).Scan(&keys.keys, &keys.trailerKeys)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("read the stored commit keys of %s#%d at %s: %w", repoFull, number, head, err)
	}
	return &keys, nil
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
// keyed under the parent, installed or not. Where the App is installed on the parent, it is read
// with the parent's token and read via nothing; where it is not, it is read via repoFull, the fork,
// with the fork's token ("" for the caller's own); a pull request of repoFull's own is keyed under
// repoFull.
func readThroughRowKey(ctx context.Context, client *githubapp.Client, payload pullRequestPayload, repoFull string, forkParent func(context.Context) (string, error)) (key, readVia, token string, skip bool, err error) {
	base := crossRepositoryBase(payload, repoFull)
	if base == "" {
		return repoFull, "", "", false, nil
	}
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

// attributePayload attributes one GitHub read of a pull request (payloadRead): its commits are
// paged from commitsRepo with token, and an unknown head identity answers no issue, incomplete
// (payloadAttribution.finished). heldTo is the repository the read holds the pull request's
// attribution to: the row's read_via, the repository a read-through read, the fork main kept the
// row under (forkKeptRow), or else the key. A commit list heldTo cannot page
// (commitListReadable) is not read: the keys a read of it stored at the same head and base
// decide, as they do for an envelope, and else the head is held to none.
func (a *Attributor) attributePayload(ctx context.Context, waits pageClock, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads, token, commitsRepo, heldTo string, read payloadAttribution, payload pullRequestPayload) (headAttributionResult, error) {
	commits := headCommitRead{at: payloadCommitHead(payload)}
	if !commitListReadable(payload, heldTo, read.in.rowKey) {
		commits.storedOnly, commits.keepsStored = true, read.keepsStored
		commits.stored = func() (*commitKeys, error) {
			return storedCommitKeys(ctx, pool, read.in.rowKey, payload.Number, payload.Head.SHA, payload.Base.Ref, read.facts.ids.pullID)
		}
	}
	attributed, err := a.attributeHead(ctx, waits, slog.Default(), pool, client, func(context.Context) (string, error) { return token, nil },
		messages, commits, read.facts, read.headRepo, commitsRepo, payload.Number)
	return read.finished(attributed, err)
}

// commitListReadable says whether a read of payload, held to heldTo for the row keyed key, may
// page the pull request's commit list: only where the head is heldTo's own, by name, or because
// heldTo is another repository than the key, the head repository a read through it holds. These
// are the commit lists the attribution read before the head repository rule (headRepositoryRule),
// so that rule adds no GitHub request (holdNone).
func commitListReadable(payload pullRequestPayload, heldTo, key string) bool {
	if payload.Head.Repo != nil && !strings.EqualFold(heldTo, key) {
		return true
	}
	return headInOwnRepository(heldTo, headRepositoryOf(payload, heldTo))
}

// forkKeptRow answers the fork main kept repoFull#number under, and whether the row holds commit
// keys of payload's head and base at the parser's version (storedCommitKeys). Main kept a parent's pull request that a read of
// a fork's commit found under the fork (readThroughRowKey's repoFull) where no event of the parent's
// pull request made a row under the parent. This row is that pull request where its CI repair
// (ci_fork_repair) names payload's head repository, head and pull request, and only the fork's read
// made it (only_fork); else it answers "".
//
// Its caller reads such a row as main read the row it kept under the fork (readPullRequestHead):
// held to the fork, with its title and body as sources (forkKeptFacts), so the commit list is paged
// only where main paged it, where no title, branch or link names the issue and no stored keys of the
// head answer. The close step and the merge window act on repoFull's own pull request number;
// main's read of that number under the fork was refused and left the row as it stood, so their
// reads here page no commit list: the close step's is refused, and the merge window's keeps the
// row's attribution where nothing it holds answers (headCommitRead.keepsStored).
func forkKeptRow(ctx context.Context, db store.Queryer, repoFull string, number int, payload pullRequestPayload) (fork string, keysStored bool, err error) {
	if payload.Head.Repo == nil || payload.Head.SHA == "" || payload.ID <= 0 ||
		headInOwnRepository(repoFull, headRepositoryOf(payload, repoFull)) {
		return "", false, nil
	}
	err = db.QueryRow(ctx, `
		select `+ciForkSpelling+`,
			h.commit_keys_head is not distinct from $4 and h.commit_keys_base is not distinct from $7
				and h.commit_keys_version is not distinct from $6
		from pull_request_heads h
		where lower(h.repo) = lower($1) and h.number = $2 and h.read_via is null
			and lower(h.ci_fork_repair->>'repo') = lower($3) and h.ci_fork_repair->>'sha' = $4
			and h.ci_fork_repair->>'pull_id' = $5::bigint::text and h.ci_fork_repair->>'only_fork' = 'true'`,
		repoFull, number, payload.Head.Repo.FullName, payload.Head.SHA, payload.ID, attributiontext.Version, payload.Base.Ref).Scan(&fork, &keysStored)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("read whether %s#%d is the pull request main kept under the fork %s: %w", repoFull, number, payload.Head.Repo.FullName, err)
	}
	return fork, keysStored, nil
}

// forkKeptFacts are the facts main attributed the pull request it kept under its fork by. Main held
// that row to the fork, the head's own repository, so the title and the body were sources, as for
// any pull request of its own head; heldFacts drops them for a fork's head held from the parent.
func forkKeptFacts(facts attributionFacts, payload pullRequestPayload) attributionFacts {
	facts.Title, facts.Body, facts.body = payload.Title, payload.Body, nil
	return facts
}

// payloadAttribution is one GitHub read of a pull request as its row's key holds it: in and out are
// headIdentity's input and answer for the read, facts and headRepo the attribution they hold it to.
type payloadAttribution struct {
	facts    attributionFacts
	headRepo string
	in       identityIn
	out      identityOut
	// keepsStored: the read is the merge window's of the pull request main kept under its fork,
	// whose commit list it does not page (headCommitRead.keepsStored).
	keepsStored bool
}

func payloadIdentity(key string, stored storedHead, payload pullRequestPayload) identityIn {
	in := identityIn{rowKey: key, pullRepo: payload.Base.Repo.FullName, pullID: payload.ID, stored: stored, source: identityGitHubRead}
	if payload.Head.Repo != nil {
		in.headName, in.headID = payload.Head.Repo.FullName, payload.Head.Repo.ID
	}
	return in
}

func payloadRead(key string, stored storedHead, payload pullRequestPayload) payloadAttribution {
	in := payloadIdentity(key, stored, payload)
	out := headIdentity(in)
	return payloadAttribution{
		facts: heldFacts(payloadFacts(key, payload), out), headRepo: out.heldRepository(in.headName),
		in: in, out: out,
	}
}

func (p payloadAttribution) needsForkIdentity(hasHeadRepo bool) bool {
	return hasHeadRepo && p.out.needsForkIdentity(p.facts.ids.heldID(), p.in.headID)
}

func (p payloadAttribution) finished(attributed headAttributionResult, err error) (headAttributionResult, error) {
	switch {
	case err != nil:
	case p.out.fork && p.facts.ids.heldID() <= 0:
		attributed.issueKey, attributed.source, attributed.complete = nil, string(sourceNone), true
		attributed.reason = "the pull request's head has no verified GitHub repository ID"
	case p.headRepo == "":
		attributed.complete = true
	}
	return attributed, err
}

func (p payloadAttribution) identified(head PullRequestHead) PullRequestHead {
	return head.identifiedBy(p.in, p.out)
}

// identifiedBy records the head repository and ID and saves the identity for recheckHeadWrite.
func (head PullRequestHead) identifiedBy(in identityIn, out identityOut) PullRequestHead {
	head.HeadRepo, head.HeadRepoID = out.writeName, out.writeID
	head.identity = &headIdentityCheck{in: in, first: out}
	return head
}

func payloadFacts(repoFull string, payload pullRequestPayload) attributionFacts {
	return attributionFacts{
		Repo: repoFull, URL: payload.HTMLURL, Title: payload.Title, Body: payload.Body,
		HeadRef: payload.Head.Ref,
		pull:    PullRequestKey{Repo: payload.Base.Repo.FullName, Number: payload.Number},
		row:     PullRequestKey{Repo: repoFull, Number: payload.Number},
		ids:     pullIdentity{repositoryID: payload.Base.Repo.ID, pullID: payload.ID},
	}
}

// heldFacts holds fork attribution to the head repository's ID and drops title and body inputs.
func heldFacts(facts attributionFacts, out identityOut) attributionFacts {
	if out.answer == identitySame {
		facts.Repo = out.heldName
	}
	if out.fork {
		facts.ids.heldToHead = true
		if out.answer == identitySame {
			facts.ids.headRepositoryID = out.writeID
		} else {
			facts.ids.headRepositoryID = 0
		}
		facts.Title, facts.Body, facts.body = "", "", nil
	}
	return facts
}

// heldRepository is the head repository an attribution of out is held to: the held repository of
// the same head, the head's own name for another repository's, and "" where it is not known.
func (out identityOut) heldRepository(headName string) string {
	switch out.answer {
	case identitySame:
		return out.heldName
	case identityOther:
		return headName
	}
	return ""
}

// RefreshPullRequestHead reads one pull request through the App and writes its head row: the
// reconcile's per-row step. A pull request GitHub cannot find, and a repository the App cannot
// read (no installation, or a repository or resource its token is refused), leave the row as it
// is, stamped so the batch moves on and does not warn about the same row every pass. A name
// GitHub does not allow (refs.SplitGitHubRepo's refs.ErrNotGitHubRepo) is stamped the same
// way, before any GitHub call, and comes back as that error, so the reconcile warns of the row on
// the pass that stamps it and not on every pass; a rate limit remains available through
// githubapp.AsRateLimit and stops the batch. A commit list GitHub fails to return now, any
// failure but those it refuses for good (commitReadRefusedForGood), such as an outage status, a
// timeout or a broken connection, leaves the row incomplete and unread, keeping its issue and its
// rule, so the next pass reads it again (StalePullRequestHeads), as the intake leaves an
// envelope's row it could not complete. A parent's pull request is stamped instead, and read again
// an hour later (ReadParentPullRequests). The refresh returns nil, since attributeHead noted the
// failure on the pass's attempt, and the merge window gets only its delayed link read for such an
// open row (freshPullRequestHead). A commit list GitHub refuses for good (a status that is no
// outage, a page past commitPageLimit, a page that does not decode, a repository the App cannot
// read) stamps the row, and that write, being incomplete, leaves the issue the row holds standing,
// so the row is not read again at every pass; a later write that leaves it unread
// (UpsertPullRequestHead), an event or a link change, has it read again.
//
// repoFull is the key StalePullRequestHeads read off the row: the token is minted for it, the
// attribution holds the pull request's issue to it, and the row is written and stamped under it.
//
// broker is the reconcile's own, so a row this pass re-judges under a newer attribution rule
// records the move on both issues (UpsertPullRequestHead).
//
// The write judges the read's attribution again (UpsertPullRequestHead). A refused commit read
// stays refused in that check while commits could still decide, so a provisional title or body
// mention does not force another read. The refresh's reads wait between their tries on the
// Attributor's page clock (readGitHubPage: the real clock NewAttributor gives it), as the results
// route that calls it needs; the reconcile's own reads and the merge window reconcile's owed ones
// (refreshPullRequestHead) wait on that reconcile's clock.
//
// messages is the results read's memo of its commit-message reads, so a merge-time refresh and a
// discovery of the same read page one pull request's commits once (CommitMessageReads), and nil
// for every other caller.
func (a *Attributor) RefreshPullRequestHead(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, broker *events.Broker, messages *CommitMessageReads,
	repoFull string, number int, now time.Time,
) error {
	_, err := a.freshPullRequestHead(ctx, a.waits, pool, client, broker, messages, repoFull, number, now, headReadMode{})
	return err
}

// FreshHead is one pull request as a read of GitHub answered it a moment ago, after its row was
// stored. Overtaken says that a change in Dispatch, such as a link, overtook the read's
// attribution, so IssueKey is the issue of before that change, and only the pull request's next
// read answers its issue.
type FreshHead struct {
	PullRequestHead
	Overtaken             bool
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
	read, err := a.freshPullRequestHead(ctx, a.waits, pool, client, broker, nil, repoFull, number, now, headReadMode{forClose: true})
	return read.head, read.answered, err
}

func (a *Attributor) servesWindow(repo string) bool {
	return slices.ContainsFunc(a.mergeWindow, func(configured string) bool { return strings.EqualFold(configured, repo) })
}

// refreshPullRequestHead is the reconcile's and the merge window's read of one pull request.
// The merge window's owed read names repoFull's own pull request, even if a legacy row's URL
// names another repository. The delivery reconcile follows that URL (readOwnRepository).
func (a *Attributor) refreshPullRequestHead(
	ctx context.Context, waits pageClock, pool *store.Pool, client *githubapp.Client, broker *events.Broker,
	repoFull string, number int, now time.Time,
) (attributed bool, err error) {
	read, err := a.freshPullRequestHead(ctx, waits, pool, client, broker, nil, repoFull, number, now, headReadMode{owedRead: true, ownPullRequest: true})
	return read.answered && read.head.AttributionComplete, err
}

type headRefresh struct {
	head     FreshHead
	answered bool
	applied  bool
	refused  bool
	refusal  error
}

type headReadMode struct {
	owedRead       bool
	forClose       bool
	ownPullRequest bool
	taskBase       *taskPullBaseRead
}

func refusalStands(read headRead) bool {
	return read.commitReadRefused && !read.commitReadUnanswered
}

func (a *Attributor) freshPullRequestHead(
	ctx context.Context, waits pageClock, pool *store.Pool, client *githubapp.Client, broker *events.Broker,
	messages *CommitMessageReads, repoFull string, number int, now time.Time, mode headReadMode,
) (headRefresh, error) {
	read, stamp, err := a.readPullRequestHead(ctx, waits, pool, client, messages, repoFull, number, now, mode.forClose, mode.forClose || mode.ownPullRequest, mode.taskBase)
	if stamp {
		if mode.taskBase != nil {
			return headRefresh{refusal: read.refusal}, errors.Join(err, read.refusal)
		}
		// A refused read of the pull request a legacy row's url names owes the merge window no read
		// of repoFull's own pull request: main read that pull request in the same pass and owed the
		// window nothing where its commit refusal stood, while an owed read here would retry GitHub
		// every windowLinkRetryAfter for as long as that refusal stands.
		if !read.urlTargetUnread && !mode.owedRead && a.servesWindow(repoFull) {
			return headRefresh{refusal: read.refusal}, errors.Join(err, stampRefusedWindowHead(ctx, pool, repoFull, number, read.head.unreadMarks, now))
		}
		if read.refusesOwnRead {
			return headRefresh{refusal: read.refusal}, errors.Join(err, markOwnReadRefused(ctx, pool, repoFull, number, read.head.unreadMarks, now))
		}
		return headRefresh{refusal: read.refusal}, errors.Join(err, MarkPullRequestHeadChecked(ctx, pool, repoFull, number, read.head.unreadMarks, now))
	}
	if err != nil {
		return headRefresh{}, err
	}
	head := &read.head
	if mode.taskBase != nil {
		if !mode.taskBase.matches(*head) {
			return headRefresh{}, fmt.Errorf("base read of %s#%d no longer names the bound merged pull", repoFull, number)
		}
		if head.BaseRef == "" {
			return headRefresh{}, nil
		}
		head.taskBase = mode.taskBase
	}
	head.windowAttributionPending = !mode.owedRead && head.State == "open" && !head.AttributionComplete &&
		!refusalStands(read) && a.servesWindow(head.Repo)
	written, err := upsertPullRequestHead(store.AsideFromRequest(ctx), pool, broker, *head)
	if err != nil {
		return headRefresh{}, err
	}
	if read.refusal != nil && !written.applied {
		return headRefresh{refusal: read.refusal}, nil
	}
	return headRefresh{
		head: FreshHead{
			PullRequestHead:       *head,
			Overtaken:             written.overtaken,
			HeadRepository:        read.headRepo,
			Locked:                read.locked,
			BaseArchived:          read.baseArchived,
			CloseCommitReadFailed: read.closeCommitReadErr != nil,
			CommitReadUnanswered: read.commitReadUnanswered ||
				(read.closeCommitReadErr != nil && !commitReadRefusedForGood(read.closeCommitReadErr)),
		},
		answered: true,
		applied:  written.applied,
		refused:  written.refused,
	}, nil
}

type headRead struct {
	head                 PullRequestHead
	refusal              error
	urlTargetUnread      bool
	refusesOwnRead       bool
	headRepo             string
	commitReadRefused    bool
	commitReadUnanswered bool
	closeCommitReadErr   error
	locked               bool
	baseArchived         bool
}

func (a *Attributor) readPullRequestHead(
	ctx context.Context, waits pageClock, pool *store.Pool, client *githubapp.Client,
	messages *CommitMessageReads, repoFull string, number int, now time.Time, forClose, ownPullRequest bool, taskBase *taskPullBaseRead,
) (headRead, bool, error) {
	marks, err := unreadMarksMade(ctx, pool)
	if err != nil {
		return headRead{}, false, err
	}
	refused := headRead{head: PullRequestHead{unreadMarks: marks}}
	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return refused, true, err
	}
	stored, err := storedHeadOf(ctx, pool, repoFull, number)
	if err != nil {
		return headRead{}, false, err
	}
	if taskBase != nil && stored.readVia != taskBase.readVia {
		return headRead{}, false, fmt.Errorf("base read of %s#%d changed installation route", repoFull, number)
	}
	foreignURL := stored.own != "" && stored.readVia == "" && !ownPullRequest
	tokenOwner, tokenRepo := owner, repo
	if stored.readVia != "" {
		if tokenOwner, tokenRepo, err = refs.SplitGitHubRepo(stored.readVia); err != nil {
			return refused, true, err
		}
	}
	token, err := client.RepositoryToken(ctx, tokenOwner, tokenRepo)
	if err != nil {
		if RepositoryUnreadable(err) {
			refused.refusal = err
			return refused, true, nil
		}
		return headRead{}, false, fmt.Errorf("mint installation token for %s PR #%d: %w", repoFull, number, err)
	}
	commitsRepo, commitsToken := repoFull, token
	var payload pullRequestPayload
	// A caller that acts on repoFull's own pull request of the number (the close step closes it,
	// the merge window repairs it: headReadMode.ownPullRequest) must read that pull request, never
	// the parent's the row's url may name.
	if foreignURL {
		own, ownPayload, ownToken, err := a.readOwnRepository(ctx, waits, client, repoFull, stored.own, number)
		if err != nil {
			return headRead{}, false, err
		}
		if own == "" {
			refused.refusal = fmt.Errorf("%w: %s#%d is %s#%d's own pull request, not the one the row's url names",
				errOwnPullRequestUnread, repoFull, number, repoFull, number)
			refused.urlTargetUnread, refused.refusesOwnRead = true, true
			return refused, true, nil
		}
		payload, commitsRepo, commitsToken = ownPayload, own, ownToken
	}
	if commitsRepo == repoFull {
		if payload, err = fetchPullRequestPayload(ctx, waits, client, token, owner, repo, number); err != nil {
			if errors.Is(err, ErrPullRequestNotFound) || RepositoryUnreadable(err) {
				refused.refusal = err
				return refused, true, nil
			}
			return headRead{}, false, err
		}
	}
	if headRepositoryOf(payload, repoFull) == "" && !payload.headRepositoryDeleted {
		refusal := fmt.Errorf("GitHub did not name the head repository of %s#%d", repoFull, number)
		if forClose || taskBase != nil || stored.readVia != "" || payload.State != "open" || payload.Merged || payload.MergedAt != nil {
			return headRead{}, false, refusal
		}
		if payload.Number != number || payload.ID <= 0 || payload.UpdatedAt == nil ||
			payload.Head.SHA == "" || payload.Head.Ref == "" || payload.Base.Ref == "" ||
			payload.HTMLURL == "" || payload.Title == "" {
			return headRead{}, false, fmt.Errorf("GitHub returned incomplete head facts for %s#%d", repoFull, number)
		}
		head := headRow(repoFull, "", payload, headAttributionResult{source: string(sourceNone)}, nil)
		head.unreadMarks = marks
		return headRead{head: head, refusal: refusal}, false, nil
	}
	read := payloadRead(repoFull, stored, payload)
	heldTo := cmp.Or(stored.readVia, repoFull)
	if stored.readVia == "" && commitsRepo == repoFull {
		fork, keysStored, err := forkKeptRow(ctx, pool, repoFull, number, payload)
		if err != nil {
			return headRead{}, false, err
		}
		if fork != "" && forClose {
			// Main's close step read the fork's own number and GitHub refused it: it closed nothing.
			refused.refusal = fmt.Errorf("%w: %s#%d is the pull request kept under the fork %s, whose own pull request of the number GitHub does not serve",
				errOwnPullRequestUnread, repoFull, number, fork)
			refused.urlTargetUnread = true
			return refused, true, nil
		}
		switch {
		case fork == "":
		case ownPullRequest:
			// Main's merge window read the fork's own number, which GitHub refused, and left the row
			// as it stood: no title or body of this read judges it (heldFacts drops them).
			read.keepsStored = true
		default:
			read.facts = forkKeptFacts(read.facts, payload)
			if !keysStored {
				heldTo = fork
			}
		}
	}
	attributed, err := a.attributePayload(ctx, waits, pool, client, messages, commitsToken, commitsRepo, heldTo, read, payload)
	if err != nil {
		return headRead{}, false, err
	}
	var closeCommitReadErr error
	if forClose && attributed.ownHead && attributed.named && attributed.rank == rankSingleTitle {
		_, closeCommitReadErr = messages.read(ctx, waits, client, func() (string, error) { return token, nil }, owner, repo, number)
		if limited, ok := githubapp.AsRateLimit(closeCommitReadErr); ok {
			return headRead{}, false, limited
		}
		if closeCommitReadErr != nil {
			githubreads.NoteFailuref(ctx, "read commits before closing %s PR #%d: %w", repoFull, number, closeCommitReadErr)
		}
	}
	checkedAt := &now
	forkIdentityUnread := read.needsForkIdentity(payload.Head.Repo != nil)
	if attributed.commitReadUnanswered && stored.readVia == "" || forkIdentityUnread {
		checkedAt = nil
	}
	facts := read.facts
	facts.CommitMessages, facts.commits = attributed.messages, attributed.commits
	head := read.identified(headRow(repoFull, "", payload, attributed, checkedAt))
	head.owesRead = attributed.commitReadUnanswered && stored.readVia != ""
	head.HeldRepositoryID = facts.ids.storedHeldID()
	head.unreadMarks = marks
	head.attributionCheck = &headAttributionCheck{
		attributor: a, facts: facts, headRepo: read.headRepo, readVia: stored.readVia, commitReadRefused: attributed.commitReadRefused,
		holdsNone: attributed.unheld,
	}
	if attributed.kept != nil {
		// The write keeps the row's attribution as it stands (keptRead.stands): nothing to judge
		// again, and no read inputs of its own.
		head.keep, head.attributionCheck, head.readInputs = attributed.kept, nil, nil
	}
	if head.State == "open" && a.readsMergeBotClaims(repoFull) {
		head.windowClaimRead = true
		if payload.Head.Repo != nil {
			head.windowClaimKey = dispatchClaimKey(payload.Body)
		}
		head.windowClaimInRepo = headInOwnRepository(repoFull, headRepositoryOf(payload, repoFull))
	}
	return headRead{
		head:                 head,
		headRepo:             read.headRepo,
		locked:               payload.Locked,
		baseArchived:         payload.Base.Repo.Archived,
		commitReadRefused:    attributed.commitReadRefused,
		commitReadUnanswered: attributed.commitReadUnanswered,
		closeCommitReadErr:   closeCommitReadErr,
	}, false, nil
}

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

// ReadPullRequestHead reads exactly what RefreshPullRequestHead reads, but writes nothing.
// Its caller adds the answer to its request's HeadAnswers instead of the shared store. Its reads
// wait between their tries on the Attributor's page clock, as RefreshPullRequestHead's do, and its
// commit-message read goes through messages, the results read's memo, as RefreshPullRequestHead's.
func (a *Attributor) ReadPullRequestHead(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads,
	repoFull string, number int, now time.Time, answers HeadAnswers,
) (CommitPulls, error) {
	read, stamp, err := a.readPullRequestHead(ctx, a.waits, pool, client, messages, repoFull, number, now, false, false, nil)
	if !stamp {
		if err != nil {
			return CommitPulls{}, err
		}
		return CommitPulls{Heads: []PullRequestHead{read.head}}, nil
	}
	pulls, found, readErr := refreshStamp(ctx, pool, repoFull, number, now, answers)
	if readErr != nil || !found {
		return CommitPulls{}, errors.Join(err, readErr)
	}
	return pulls, err
}

// refreshStamp is the answer a read-only refresh gives its request where the writer's refresh would
// stamp the row it could not read (MarkPullRequestHeadChecked): the row as the request reads it
// (headForRefresh), read at now, and false where no row is stored.
func refreshStamp(ctx context.Context, q store.Queryer, repoFull string, number int, now time.Time, answers HeadAnswers) (CommitPulls, bool, error) {
	head, found, err := headForRefresh(ctx, q, repoFull, number, answers)
	if err != nil || !found {
		return CommitPulls{}, false, err
	}
	head.CheckedAt = &now
	return CommitPulls{Heads: []PullRequestHead{head}, stamped: true}, true, nil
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
// answers 404 for (issues' Server.linkedRepositoryHolds).
func RepositoryUnreadable(err error) bool {
	return errors.Is(err, githubapp.ErrNoInstallation) || errors.Is(err, githubapp.ErrRepositoryUnreadable)
}

// ReadThroughCommitPulls teaches Dispatch the pull requests GitHub names for one commit
// (`GET /repos/{o}/{r}/commits/{sha}/pulls`) and writes each one's head row, so a result
// recorded at the head of a pull request no event has reached Dispatch for stands at it at once.
// It is its two halves in turn: ReadCommitPullsForWrite asks GitHub, records repoFull's GitHub id
// and answers the rows, and StoreCommitPulls writes them. It answers how many rows it wrote and
// whether any pull request it saw has sha as its head (atHead). A repository the App cannot read
// writes nothing and comes back as the App's own error, which each caller logs at Info and carries
// on from (issues' Server.readThroughPullRequests): the answer about that result stands as its
// stored rows leave it.
//
// Record-time repair calls this. A results read calls ReadCommitPullsForWrite and StoreCommitPulls
// in turn for a writer (checkkit's ComparisonReader.readThroughHead), or ReadCommitPulls alone for
// a read-only caller, passing the answer to the rest of its own request (HeadAnswers.Add).
//
// atHead reports whether a retained pull request heads the commit. If no retained
// row heads the commit, the results reader may hold the read until a head is stored
// where it hears the events that write that head, bounded by CommitPullHeldMost, or by
// CommitPullMergedHeldMost where every row is merged and has an issue.
// Otherwise it settles for CommitPullSettledFor only if it stored a row; an empty
// answer holds only for the claim's span.
// The rows written say nothing of it on their own: the row of a pull request whose head has
// moved on is written at the head it has now, not at the commit that was asked about.
//
// An attribution that fails part-way leaves the rows attributed before it written, as it always
// has, and answers its error. A write that fails stops the store and answers its error; by then
// every pull request GitHub named has been attributed, since the read comes first, so that
// failure can cost the commit-message reads of the pull requests after the failed row, which
// change nothing stored.
//
// broker is the caller's own event broker, which a row this read re-attributes records its move
// through (UpsertPullRequestHead); a caller that holds none hands over nil and the move is
// written with no event.
func (a *Attributor) ReadThroughCommitPulls(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, broker *events.Broker,
	repoFull, sha string, now time.Time,
) (written int, atHead bool, err error) {
	pulls, readErr := a.ReadCommitPullsForWrite(ctx, pool, client, nil, repoFull, sha, now)
	written, err = StoreCommitPulls(ctx, pool, broker, pulls, StoredCommitPulls{})
	if err == nil {
		err = readErr
	}
	return written, pulls.AtHead, err
}

// CommitPulls is what one read of GitHub found for one commit (Attributor.ReadCommitPulls or
// Attributor.ReadCommitPullsForWrite): the head row each pull request GitHub named would be
// written as, in the order GitHub named them, whether any pull request it keeps has the commit as
// its head (AtHead; see readThroughRowKey), and whether GitHub named any pull request whose base
// repository is missing or differs from the repository read (OtherBase), even if it keeps no row
// for that pull request. A writer reads them with ReadCommitPullsForWrite to store them
// (StoreCommitPulls). A read-only caller's read (ReadCommitPulls) passes them to the rest of its
// own request (HeadAnswers.Add), whose reads of the results path lay them on the stored rows
// (Branches.ObserveCommitOnBranch among them). The two reads answer alike, except where the issue's
// project has not recorded the repository's GitHub id yet: the writer's read records it from the
// answer before it attributes, so it can credit the rows, and the read-only read records nothing,
// so it does not.
type CommitPulls struct {
	Heads     []PullRequestHead
	AtHead    bool
	OtherBase bool
	stamped   bool
}

// ReadCommitPulls is the read-only form of ReadCommitPullsForWrite, and writes nothing: it asks
// GitHub for the pull requests of one commit (`GET /repos/{o}/{r}/commits/{sha}/pulls`) and
// answers the head row each one would be written as. An attribution that fails answers the rows
// attributed before it with its error, so a writer's read (ReadCommitPullsForWrite) still stores
// those.
//
// Each row is attributed through all five sources, the commit messages included (attributeHead),
// exactly as the envelope writer attributes one. Attributing from fewer and calling it complete
// would delete an attribution this read-through cannot make: the write carries the pull
// request's own updated_at, so it lands on a row a `pull_request` event or the reconcile
// attributed by its commit messages and would overwrite that issue with none.
// A row whose commit messages could not be read is answered incomplete and with no read time
// instead: it keeps the attribution the row holds and leaves the row unread
// (UpsertPullRequestHead), so the reconcile reads it again, a merged row included, rather than
// this read-through standing as the last word. A complete row is stamped read at now.
//
// repoFull comes from outside — the repository the check's issue resolves to — and every row is
// keyed under it as it is given, but a parent's pull request. GitHub lists, for a fork's commit,
// the parent's pull request whose head is that commit: its head lives in repoFull and its base is
// the repository GitHub names as repoFull's parent (parentRepositoryOf), which one read of repoFull
// answers (GET /repos/{o}/{r}, its `parent`), made only where an answer has that shape. The row is
// keyed under the parent, as GitHub spells it, whether or not the App is installed on it. Where it
// is not, no event of the parent reaches Dispatch, and ReadVia names repoFull, the fork whose
// installation reads it; where it is, the parent's own `pull_request` events write the row too, and
// the read pages the pull request's commits from the parent with the parent's installation token
// (readThroughRowKey). Either way the row's head is the fork's (head_repo, head_repo_id), and its
// credit is held to the fork by headIdentity, by its branch and commits alone (heldFacts); its
// commits are read from the parent (attributePayload), and its stored identity from its own row
// (storedHeadOf). Each such answer costs one installation lookup
// (installedForEvents), which nothing caches. A rate limit on that lookup, on the parent's token, or
// on the read of repoFull's parent, answers the rows attributed before it with the limit, as a
// failed attribution does. Other lookup errors leave that pull request unstored and make the
// discovery incomplete, while the read goes on. A pull request of that shape whose base is any
// other repository is another fork's: it is stored nowhere
// (readThroughRowKey). Its reads wait between their tries on the Attributor's page clock
// (readGitHubPage), the real clock NewAttributor gives it.
//
// messages is the results read's memo of the commit-message reads its attributions make, which a
// read's commit-pulls reads share, side by side and in turn, so one read pages one pull request's
// commits once (CommitMessageReads); the record-time read-through passes nil.
//
// Each request the read sends with an installation token takes one permit of that installation's
// commit-pulls budget: each page, each retry, the read of a fork's parent and the reads of a
// parent's pull request on the parent's token. Where the client holds repoFull's installation in
// memory (githubapp.Client.KnownInstallation), the read asks that installation's budget before it
// sends anything, its token mint included (startCommitPulls), which takes the permit of its first
// request. A budget that is spent or cannot be read refuses the read: it sends nothing, and answers
// no pull request and an error that wraps ErrCommitPullPaced. Each request of a read the budget did
// not refuse takes its permit before it goes, a send the transport makes again included, whatever
// the budget holds (countCommitPullRead), so a read that started answers all it read;
// CommitPullReadsPerHour bounds what the budget can hold then. Where the client holds none, the
// read is not asked and sends what exact main sends: before a request of the client resolves
// repoFull's installation, again once the client's entry for it ends, 10 minutes after the request
// that fetched it, and again once the client forgets it, at a failed mint of repoFull's
// installation token or a mint of a token scoped to repoFull that GitHub refuses; and at every read
// by a repository reader. Each send begins under a minute after the take that counts it read the
// database's clock (CommitPullReadsPerHour), and one whose permit cannot be counted goes uncounted.
// A request a held rate limit stops, or one answered from a cache, takes no permit. A read gives
// its first permit back at its end where its first request went nowhere before it was charged,
// also where its caller left, and before that request is counted where it went on another
// installation, so the read holds two only where that give-back fails; a first request asked past
// commitPullPrepaidSpan moves the read's permit to the minute of its own count. The App's own
// requests (an installation lookup, a token mint) are on the App's budget and take none.
func (a *Attributor) ReadCommitPulls(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads, repoFull, sha string, now time.Time,
) (CommitPulls, error) {
	return a.pacedCommitPulls(ctx, pool, client, messages, repoFull, sha, now, false)
}

// ReadCommitPullsForWrite is ReadCommitPulls for a caller that stores the rows: before it
// attributes them, it records GitHub's id of repoFull from the answer (recordAnsweredRepositoryID),
// so a project that has not recorded it yet credits the rows at this first read. It asks the
// commit-pulls budget as ReadCommitPulls does.
func (a *Attributor) ReadCommitPullsForWrite(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads, repoFull, sha string, now time.Time,
) (CommitPulls, error) {
	return a.pacedCommitPulls(ctx, pool, client, messages, repoFull, sha, now, true)
}

// pacedCommitPulls is ReadCommitPulls and ReadCommitPullsForWrite: it asks the budget of the
// installation the client holds for repoFull before readCommitPulls sends anything, and counts
// each request of a read the budget let start (ReadCommitPulls).
func (a *Attributor) pacedCommitPulls(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads, repoFull, sha string, now time.Time,
	recordRepositoryID bool,
) (CommitPulls, error) {
	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return CommitPulls{}, err
	}
	installation, _ := client.KnownInstallation(owner, repo)
	pacing, err := startCommitPulls(ctx, pool, installation)
	if err != nil {
		return CommitPulls{}, fmt.Errorf("%w for %s at %s", err, repoFull, sha)
	}
	defer pacing.settle(ctx)
	return a.readCommitPulls(githubapp.WithRESTInstallationPermit(ctx, pacing.permit), pool, client, messages, repoFull, sha, now, recordRepositoryID)
}

func (a *Attributor) readCommitPulls(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads, repoFull, sha string, now time.Time,
	recordRepositoryID bool,
) (CommitPulls, error) {
	owner, repo, token, err := repositoryRead(ctx, client, repoFull)
	if err != nil {
		return CommitPulls{}, err
	}
	marks, err := unreadMarksMade(ctx, pool)
	if err != nil {
		return CommitPulls{}, err
	}
	payloads, err := fetchCommitPullPayloads(ctx, a.waits, client, owner, repo, sha)
	if err != nil {
		return CommitPulls{}, err
	}
	if recordRepositoryID {
		recordAnsweredRepositoryID(ctx, pool, payloads, repoFull)
	}
	var pulls CommitPulls
	var parentLookupErr error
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
	for _, payload := range payloads {
		if base := payload.Base.Repo.FullName; base == "" || !strings.EqualFold(base, repoFull) {
			pulls.OtherBase = true
		}
		key, readVia, keyToken, skip, err := readThroughRowKey(ctx, client, payload, repoFull, forkParent)
		if err != nil {
			if !skip {
				return pulls, err
			}
			if parentLookupErr == nil {
				parentLookupErr = err
			}
		}
		if skip {
			continue
		}
		if payload.Head.SHA == sha {
			pulls.AtHead = true
		}
		commitsToken := token
		if keyToken != "" {
			commitsToken = keyToken
		}
		stored, err := storedHeadOf(ctx, pool, key, payload.Number)
		if err != nil {
			return pulls, err
		}
		read := payloadRead(key, stored, payload)
		attributed, err := a.attributePayload(ctx, a.waits, pool, client, messages, commitsToken, key, repoFull, read, payload)
		if err != nil {
			return pulls, err
		}
		var checkedAt *time.Time
		if attributed.complete && !read.needsForkIdentity(payload.Head.Repo != nil) {
			checkedAt = &now
		}
		head := read.identified(headRow(key, readVia, payload, attributed, checkedAt))
		head.commitRead = true
		if keyToken != "" && payload.Head.SHA == sha && strings.EqualFold(head.HeadRepo, repoFull) {
			head.ciForkRepair = repoFull
		}
		head.HeldRepositoryID = read.facts.ids.storedHeldID()
		head.unreadMarks = marks
		if attributed.complete {
			facts := read.facts
			facts.CommitMessages, facts.commits = attributed.messages, attributed.commits
			head.attributionCheck = &headAttributionCheck{attributor: a, facts: facts, headRepo: read.headRepo, holdsNone: attributed.unheld}
		}
		pulls.Heads = append(pulls.Heads, head)
	}
	return pulls, parentLookupErr
}

func recordAnsweredRepositoryID(ctx context.Context, pool *store.Pool, payloads []pullRequestPayload, repoFull string) {
	for _, payload := range payloads {
		id := int64(0)
		switch {
		case strings.EqualFold(payload.Base.Repo.FullName, repoFull):
			id = payload.Base.Repo.ID
		case payload.Head.Repo != nil && strings.EqualFold(payload.Head.Repo.FullName, repoFull):
			id = payload.Head.Repo.ID
		}
		if id <= 0 {
			continue
		}
		if err := recordProjectRepositoryIDs(store.AsideFromRequest(ctx), pool, repoFull, id); err != nil {
			slog.Warn("dispatch: save a repository's GitHub id", append([]any{"repo", repoFull}, apirefusal.LogFields(err)...)...)
		}
		return
	}
}

// StoredCommitPulls holds the last answer that one results read stored for each pull request
// (StoreCommitPulls). GitHub names a pull request at every commit it carries, so the answers for
// the result commits of an issue repeat the same pull requests.
type StoredCommitPulls map[pullRequestKey]PullRequestHead

// StoreCommitPulls is the store half of ReadThroughCommitPulls: it writes each head row pulls
// holds, in order, under the key its read gave it (ReadCommitPulls: the repository the read was
// asked under, or a parent's pull request's own), on the row stored under another spelling of it
// where one is. Each write records its attribution move through broker and a merge's
// branch answer with it (UpsertPullRequestHead). It writes no row whose answer differs from the
// one in stored only in the time of its read and the marks it began after: the row holds that
// answer, or what another writer has learned since. It answers how many of the answer's rows are
// stored, and stops at the first write that fails.
func StoreCommitPulls(ctx context.Context, pool *store.Pool, broker *events.Broker, pulls CommitPulls, stored StoredCommitPulls) (int, error) {
	ctx = store.WithBackgroundPass(store.AsideFromRequest(ctx))
	held := 0
	for _, head := range pulls.Heads {
		pull, answer := pullRequestKey{repo: strings.ToLower(head.Repo), number: head.Number}, head
		answer.CheckedAt, answer.unreadMarks, answer.attributionCheck = nil, 0, nil
		if !reflect.DeepEqual(stored[pull], answer) {
			if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
				return held, err
			}
			stored[pull] = answer
		}
		held++
	}
	return held, nil
}

func mergeLearnedOnBranch(answers HeadAnswers, repoFull, branch, sha string) bool {
	for _, head := range answers.merges {
		if strings.EqualFold(head.Repo, repoFull) && head.BaseRef == branch && head.MergeCommitSHA == sha {
			return true
		}
	}
	return false
}

func (h PullRequestHead) deliveryEffect() string {
	if h.eventOnly {
		return effectPullRequestEvent
	}
	return effectPullRequestHead
}

func (w pullRequestWriter) recordPullRequestHead(ctx context.Context, payload map[string]string, number int) ([]string, error) {
	repoFull := payload["repo"]
	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errMalformedPayload, err)
	}
	headEvent := PullRequestHead{eventOnly: w.github == nil}
	if written, err := effectClaimed(ctx, w.pool, headEvent.deliveryEffect()); err != nil {
		return nil, fmt.Errorf("read whether the delivery wrote the head of %s#%d: %w", repoFull, number, err)
	} else if written {
		return nil, nil
	}
	stored, err := storedHeadOf(ctx, w.pool, repoFull, number)
	if err != nil {
		return nil, err
	}
	eventIDs := envelopePullIdentity(payload)
	in := identityIn{rowKey: repoFull, pullRepo: repoFull, headName: payload["head_repo"], pullID: eventIDs.pullID, stored: stored, source: identityEvent}
	in.headID, _ = strconv.ParseInt(payload["head_repo_id"], 10, 64)
	out := headIdentity(in)
	deleted := in.headName == "" && payload["head_repo_deleted"] == "true"
	facts := attributionFacts{
		Repo: repoFull, URL: payload["url"], Title: payload["title"], Body: payload["body"],
		HeadRef: payload["head_ref"],
		pull:    PullRequestKey{Repo: repoFull, Number: number},
		row:     PullRequestKey{Repo: repoFull, Number: number},
		ids:     eventIDs,
	}
	read := payload["body_truncated"] != "true"
	if inputs, carried := attributiontext.ParseBodyInputs(payload["body_inputs"]); !read && carried {
		facts.body, read = &inputs, true
	}
	claimed := facts
	useIdentity := !deleted || out.fork && canKeepUnidentifiedCredit(out.answer == identitySame, out.fork, out.writeID)
	if useIdentity {
		facts = heldFacts(facts, out)
	}
	headRepo := out.heldRepository(in.headName)
	state, stated := envelopeHeadState(payload)
	attributed := headAttributionResult{source: string(sourceNone)}
	head, base := payload["head_sha"], payload["base_ref"]
	at := commitHead{sha: head, base: base, merged: payload["merged"] == "true", baseEvent: true}
	switch {
	case deleted && !useIdentity:
		if attributed, err = w.attributor.headAttribution(ctx, w.log, w.pool, facts, ""); err != nil {
			return nil, err
		}
		attributed.complete = true
	case in.headName == "" && facts.ids.heldID() <= 0 && out.refusedID == 0:
		attributed.reason = "the pull request envelope does not name its head repository"
	case out.fork && facts.ids.heldID() <= 0, out.answer == identityOther:
		attributed.complete = true
		attributed.reason = "the pull request's head has no verified GitHub repository ID"
	case !read && !out.fork:
	case state == "merged" && facts.ids.heldID() <= 0:
		// An own-repository merge envelope without repository ids keeps its existing credit
		// until the identity refresh that can judge it (upsertHeadEnvelopeIdentityDue).
		if attributed, err = w.attributor.headAttribution(ctx, w.log, w.pool, facts, headRepo); err != nil {
			return nil, err
		}
	default:
		commits := headCommitRead{
			at: at,
			stored: func() (*commitKeys, error) {
				return storedCommitKeys(ctx, w.pool, repoFull, number, head, base, facts.ids.pullID)
			},
			bound:      w.boundCommitRead,
			storedOnly: out.fork, headUnnamed: in.headName == "" && !deleted,
			ownRepository: !out.fork && out.answer == identitySame,
		}
		if stated {
			commits.kept = func(kept keptRead) (bool, error) {
				stored, err := readKeptHeadAlone(ctx, w.pool, repoFull, number, head, base, kept)
				return stored != nil, err
			}
		}
		attributed, err = w.attributor.attributeHead(ctx, w.clock, w.log, w.pool, w.github,
			func(ctx context.Context) (string, error) { return w.github.RepositoryToken(ctx, owner, repo) }, nil,
			commits, facts, headRepo, repoFull, number)
		if limited, ok := githubapp.AsRateLimit(err); ok {
			w.log.Warn("dispatch delivery: a pull request head is written without its commit messages: rate limit",
				"repo", repoFull, "number", number, "error", limited)
			attributed, err = headAttributionResult{source: string(sourceNone)}, nil
		}
		if err != nil {
			return nil, err
		}
	}
	var checkedAt *time.Time
	if attributed.complete && stated && attributed.kept == nil && !attributed.commitReadUnanswered && !out.needsForkIdentity(facts.ids.heldID(), in.headID) {
		now := time.Now()
		checkedAt = &now
	}
	var check *headAttributionCheck
	if attributed.complete && attributed.kept == nil && (!out.fork || facts.ids.heldID() > 0) {
		facts.CommitMessages, facts.commits = attributed.messages, attributed.commits
		check = &headAttributionCheck{attributor: w.attributor, facts: facts, headRepo: headRepo, holdsNone: attributed.unheld}
	}
	before, reopened := envelopeHeadMove(payload)
	var claim string
	claimRead := state == "open" && w.attributor.readsMergeBotClaims(repoFull) && (deleted || read && in.headName != "")
	if claimRead && !deleted {
		claim = dispatchClaimKeyOf(slices.Values(claimed.bodyTrailerLines()))
	}
	ids := facts.ids
	written := PullRequestHead{
		Repo: repoFull, Number: number, HeadSHA: payload["head_sha"], HeadRef: payload["head_ref"],
		VerifiedHeadRepository: headRepo,
		headRepositoryDeleted:  deleted,
		PullRequestAuthor:      payload["author"],
		PullRepositoryID:       ids.repositoryID, PullRequestID: ids.pullID,
		HeldRepositoryID: ids.storedHeldID(),
		BaseRef:          payload["base_ref"], State: state,
		BaseSHA:  payload["base_sha"],
		IssueKey: attributed.issueKey, AttributionSource: attributed.source, AttributionReason: attributed.reason,
		AttributionComplete: attributed.complete, Title: payload["title"], URL: payload["url"],
		EventAt: envelopeEventTime(payload["updated_at"], receivedAt(ctx)), CheckedAt: checkedAt,
		MergeCommitSHA: payload["merge_commit_sha"], MergedAt: envelopeTime(payload["merged_at"]),
		FromEvent: true, Before: before, Reopened: reopened, attributionCheck: check,
		keptForID: attributed.keptForID, creditableByID: attributed.creditableByID,
		eventOnly:      headEvent.eventOnly,
		windowClaimKey: claim, windowClaimRead: claimRead, windowClaimInRepo: headInOwnRepository(repoFull, in.headName),
		commitKeys: readCommitKeys(at, attributed.messages),
		readInputs: readInputsOf(attributed, checkedAt, at.baseRead), keep: attributed.kept,
	}
	if useIdentity {
		written = written.identifiedBy(in, out)
	}
	return attributed.messages, UpsertPullRequestHead(ctx, w.pool, w.events, written)
}

// envelopePullIdentity is GitHub's ids an envelope carries for its pull request, 0 for each it
// carries none of or none that parses.
func envelopePullIdentity(payload map[string]string) pullIdentity {
	repositoryID, repositoryErr := strconv.ParseInt(payload["pull_repository_id"], 10, 64)
	pullID, pullErr := strconv.ParseInt(payload["pull_request_id"], 10, 64)
	if repositoryErr != nil {
		repositoryID = 0
	}
	if pullErr != nil {
		pullID = 0
	}
	return pullIdentity{repositoryID: repositoryID, pullID: pullID}
}

const headWriteReserve = 20 * time.Second

func (w pullRequestWriter) boundCommitRead(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok || w.deadlines == nil {
		return ctx, func() {}
	}
	return w.deadlines.WithTimeout(ctx, deadline.Sub(w.deadlines.Now())-headWriteReserve)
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
