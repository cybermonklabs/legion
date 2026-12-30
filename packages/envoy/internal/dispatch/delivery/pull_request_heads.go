package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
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
	FromEvent                bool
	Before                   string
	Reopened                 bool
	attributionCheck         *headAttributionCheck
	windowClaimKey           string
	windowClaimRead          bool
	windowClaimInRepo        bool
	windowAttributionPending bool
	historyKeys              *commitKeys
	historyDecided           bool
	stamp                    *stampedProof
	incomplete               EarlierRead
	historyReadUnanswered    bool
	historyRepo              string
	historyBase              string
	historyOutcome           HistoryReadOutcome
	commitKeys               *headCommitKeys
	readInputs               *string
	keep                     *keptRead
	unreadMarks              int64
	keptForID                bool
	creditableByID           bool
	owesRead                 bool
}

func (h PullRequestHead) attributionRules() (credited, uncredited int) {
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

// HistoryRepository is the repository whose pull request history supplied this request's answer.
// It does not change the repository under which the pull request's head row is stored.
func (h PullRequestHead) HistoryRepository() string {
	if h.historyRepo != "" {
		return h.historyRepo
	}
	return h.Repo
}

// HistoryRead is the exact history read carried by this head's attribution answer.
func (h PullRequestHead) HistoryRead() HistoryReadOutcome { return h.historyOutcome }

type commitKeys struct {
	trailers, mentions []string
	repo, base         string
	stoodIn            bool
}

type stampedProof struct {
	wholeRead, historyDecided, judged bool
}

const (
	wholeReadJudgement  = "judged before the whole commit-history read"
	wholeReadJudgedRule = 20
)

type headAttributionCheck struct {
	attributor        *Attributor
	facts             attributionFacts
	headRepo          string
	readVia           string
	commitReadRefused bool
}

func (c *headAttributionCheck) judge(ctx context.Context, db store.Queryer, repo string, number int, issue *string, source string) (again headAttributionResult, overtaken bool, err error) {
	facts := c.facts
	facts.row = PullRequestKey{Repo: repo, Number: number}
	if again, err = c.attributor.headAttribution(ctx, silentLog, db, facts, c.headRepo); err != nil {
		return again, false, err
	}
	if c.commitReadRefused && again.commitMessagesCanDecide() {
		again.refuseCommitRead()
	}
	if !sameText(again.issueKey, issue) || again.source != source {
		return again, true, nil
	}
	if c.readVia == "" {
		return again, false, nil
	}
	readVia, _, err := pullRequestReadVia(ctx, db, repo, number)
	return again, readVia != c.readVia, err
}

type keptRead struct {
	digest string
	named  bool
	heldID int64
}

const keptHeadRead = `
	select issue_key, attribution_source, attribution_complete, checked_at, coalesce(attribution_history_decided, false) from pull_request_heads
	where lower(repo) = lower($1) and number = $2 and head_sha = $3 and base_ref = $4
		and checked_at is not null and attribution_rule = $5 and attribution_complete
		and attribution_whole_read_at is not null
		and (read_inputs_digest = $6
			or (read_inputs_digest is null and attribution_source = 'commit_message' and not $7::boolean))
	order by repo limit 1 for no key update`

type keptAttribution struct {
	issueKey       *string
	source         string
	complete       bool
	checkedAt      *time.Time
	historyDecided bool
}

var standsForNoInputs = ""

func readKeptHead(ctx context.Context, db store.Queryer, repo string, number int, head, base string, kept keptRead) (*keptAttribution, error) {
	var stored keptAttribution
	err := db.QueryRow(ctx, keptHeadRead, repo, number, head, base, AttributionRuleVersion, kept.digest, kept.named).
		Scan(&stored.issueKey, &stored.source, &stored.complete, &stored.checkedAt, &stored.historyDecided)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("read whether the row of %s#%d keeps its read at %s: %w", repo, number, head, err)
	}
	if stored.issueKey != nil {
		if held, _, err := RepositoryIDHeld(ctx, db, *stored.issueKey, kept.heldID); err != nil || !held {
			return nil, err
		}
	}
	return &stored, nil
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
// making the same attempt again may get past, as against a failure to attribute one:
// the reconcile's head pass reads stored rows alone (ListStalePullRequestHeads), so it never makes a
// missing row, and a row the write did not reach keeps the head of the write before it until a
// later event or read of the pull request writes it. The `pull_request` envelope's handler tests
// for it and hands the envelope back for redelivery rather than acking it
// (Intake.handlePullRequestEnvelope, Intake.deliver), up to headWriteMaxDeliveries deliveries of it
// (twice that where it cannot save the envelope for replay), since the write claims the envelope's
// delivery in its own transaction before it writes anything (claimEffect, effectPullRequestHead): a
// redelivery writes the head whole where the failed attempt wrote nothing, and nothing where that
// attempt had in fact landed.
//
// It marks every database failure on the way to that write and not the write alone, because
// they all end the same way and a connection-level outage reaches the earlier ones first.
// recordPullRequestHead's path to the write is the read of the claim, a few more reads and the write:
// where the commits can decide the issue, the read of the commit keys a write stored at the
// envelope's head and base (storedCommitKeys) and the read of whether the row's read stands for the
// envelope (keptHeadRead); and the attribution's own read of the issues its candidates name
// (headAttribution, through resolveAttributionCandidates). A head row lost because Postgres
// refused any of them is as lost as one lost at the insert, so recordPullRequestHead marks it
// (markHeadNotStored). Before it, for an `edited` envelope of a
// merged pull request, handlePullRequestEnvelope writes the forget of the delivery row's inputs
// (ForgetAttributionInputs), and marks its failure the same way, so the envelope is handed back
// before any head write and the redelivery makes both.
//
// A read of GitHub the App refused, a rate limit included, is no failure of that path at all, and
// neither is a commit read that ran past its part of the message's deadline (headWriteReserve):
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
// and base. The messages are that head's: a merged pull request's own list, a list of one page
// whose last commit is the head, or else GitHub's comparison of the base and the head
// (commitHead.proves, fetchCommitMessagesWithToken). A later envelope of that head and base is
// attributed from them and reads no commit list (storedCommitKeys). The keys name the head they
// were read at, so a write that moves the head leaves them standing, and they answer no other head.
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
// left standing (HeadStoredAt). A write the guard refuses leaves it as it is.
//
// A complete write stores a fresh whole-read marker (attribution_whole_read_at) unless a task
// binding settles the credit without history. attribution_history_decided records whether history
// decided the credit, and upsertHeadKeys says which keys the row keeps.
//
// read_via is the repository a parent's pull request was learned through (PullRequestHead.ReadVia,
// ReadThroughCommitPulls): a write that names one stores it, a write that names none keeps the row's, and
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
// link. Where a write drops a second row of the pull request, the mark goes to the row that stays
// (rekeyAndDropHead).
//
// An event's copy no newer than the row that agrees with its state and its head keeps the row's
// read time, complete or not. Its judgement still lands: the row takes the rule of a copy that
// changes its issue, and else the lower of the two rules, so that a pull request which the copy
// left waiting for an id is read again. Keeping an earlier read's time over a write that carried
// none instead kept that read's issue, or a state an envelope only guessed, on the row for good,
// since nothing offered it again. No write un-merges a merged row (headWriteKeepsMerge).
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
// A merged pull request's merge commit is recorded as on its base branch, for
// good, as soon as this row is written (RecordCommitOnBranch, in branch_commit_reads).
// The merge proves that the branch held that commit, even if the branch is later rewritten or
// the App loses access. An open pull request's test-merge commit proves nothing about membership.
//
// The row is written whether or not the `where` guard above applied this write's facts. The
// guard is about which event's facts the row keeps, not about whether the merge happened, and
// GitHub's merge proves the fact whatever order the events arrive in. The time recorded is
// time.Now() rather than a clock threaded through every caller of this function, which would
// buy nothing: a yes never goes stale, so read_at only records when the fact was learned and no
// reader measures a yes against it.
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
// An event, a refresh or a results read-through also supplies the attribution inputs it read. After
// taking the row lock, the write checks those inputs against Dispatch again, with no GitHub call. A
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
// A merge ends settlement at those heads but keeps them as sources for carried passes.
//
// A write that lands with a read time later than the row's, or at another head, starts the row's
// reads anew, so it clears the row's failed read (read_failed_at, ListStalePullRequestHeads); a
// write at the same head that lays no read time, or keeps the row's, keeps it, and a reconcile pass whose read left
// the row unread because GitHub did not answer its history writes the failure after it
// (noteReadFailed).
//
// Every error this function answers is ErrHeadNotStored: nothing of the row, the seed and the
// events was written, and the caller may write all three again. One that is duty.ErrFenced too
// ended ctx, whose lease's generation has moved past its holder's, and only a later pass can write.
func UpsertPullRequestHead(ctx context.Context, pool *store.Pool, broker *events.Broker, head PullRequestHead) error {
	_, err := upsertPullRequestHead(ctx, pool, broker, head)
	return err
}

func upsertPullRequestHead(ctx context.Context, pool *store.Pool, broker *events.Broker, head PullRequestHead) (headWritten, error) {
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return headWritten{}, fmt.Errorf("%w: open the write of the head of %s#%d: %w", ErrHeadNotStored, head.Repo, head.Number, err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := store.LockDeliveryEvidence(ctx, tx); err != nil {
		return headWritten{}, markHeadNotStored(err)
	}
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
	if written.applied {
		projectionCommitted(ctx, projectionHead, time.Now())
	}
	for _, event := range written.moved {
		broker.Publish(event)
	}
	return written, nil
}

type headWritten struct {
	repo      string
	applied   bool
	moved     []model.Event
	overtaken bool
}

func upsertPullRequestHeadInTx(ctx context.Context, tx pgx.Tx, broker *events.Broker, head PullRequestHead) (headWritten, error) {
	seedsBranch := head.seedsBranch()
	records := broker != nil && head.AttributionComplete && head.keep == nil
	readIssue, readSource := head.IssueKey, head.AttributionSource
	if err := store.ExecLockWait(ctx, tx, pullRequestHeadWriteLocks, head.Repo, head.Number); err != nil {
		return headWritten{}, markHeadNotStored(err)
	}
	if err := endCommitPullReads(ctx, tx, head.Repo, head.HeadSHA); err != nil {
		return headWritten{}, markHeadNotStored(err)
	}
	repo, err := storedHeadSpelling(ctx, tx, head.Repo, head.Number)
	if err != nil {
		return headWritten{}, err
	}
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
	if head.keep != nil {
		kept, err := readKeptHead(ctx, tx, head.Repo, head.Number, head.HeadSHA, head.BaseRef, *head.keep)
		if err != nil {
			return headWritten{}, markHeadNotStored(err)
		}
		if kept != nil {
			head.IssueKey, head.AttributionSource, head.AttributionComplete, head.CheckedAt = kept.issueKey, kept.source, kept.complete, kept.checkedAt
			head.historyDecided = kept.historyDecided
		} else {
			head.AttributionComplete, head.CheckedAt = false, nil
		}
	}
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
			credited, uncredited := head.attributionRules()
			if _, err := tx.Exec(ctx, insertHeadForAttribution,
				head.Repo, head.Number, head.HeadSHA, head.HeadRef, head.BaseRef, head.State,
				head.EventAt, head.CheckedAt, credited, left, before.source, uncredited); err != nil {
				return headWritten{}, markHeadNotStored(err)
			}
			if left, _, err = headIssueBefore(ctx, tx, head.Repo, head.Number); err != nil {
				return headWritten{}, err
			}
		}
	}
	overtaken := false
	if check := head.attributionCheck; check != nil {
		var again headAttributionResult
		if again, overtaken, err = check.judge(ctx, tx, head.Repo, head.Number, readIssue, readSource); err != nil {
			return headWritten{}, markHeadNotStored(err)
		}
		if overtaken {
			head.AttributionComplete, head.IssueKey, head.readInputs = false, left, nil
		} else {
			if head.keep == nil {
				head.AttributionReason = again.reason
			}
			head.keptForID = again.keptForID
			head.creditableByID = head.creditableByID || again.creditableByID
		}
	}
	applied, marked, issue, err := upsertHeadRow(ctx, tx, head)
	if err != nil {
		return headWritten{}, err
	}
	if applied && stored && !head.AttributionComplete && left != nil && issue == nil {
		records, head.IssueKey, head.AttributionSource = broker != nil, nil, string(sourceNone)
		head.AttributionReason = "GitHub's id shows another pull request than the one credited to " + *left
	}
	written := headWritten{repo: head.Repo, applied: applied, overtaken: overtaken}
	if applied {
		if head.windowClaimRead {
			if _, err := tx.Exec(ctx, storeWindowClaim, head.Repo, head.Number, head.windowClaimKey,
				head.windowClaimInRepo, head.HeadSHA, head.EventAt, mergewindow.MergeWindowChannel); err != nil {
				return headWritten{}, markHeadNotStored(err)
			}
		}
		if keys := head.commitKeys; keys != nil {
			if _, err := tx.Exec(ctx, storeCommitKeys, head.Repo, head.Number, keys.head, keys.base, keys.mentions, keys.trailers, attributiontext.Version); err != nil {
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
	if check := head.attributionCheck; check != nil && applied && (overtaken || marked) {
		if overtaken {
			if _, err := tx.Exec(ctx, leaveHeadUnread, head.Repo, head.Number); err != nil {
				return headWritten{}, markHeadNotStored(err)
			}
		}
		if err := check.attributor.oweWindowReads(ctx, tx, head.Repo, head.Number); err != nil {
			return headWritten{}, markHeadNotStored(err)
		}
	}
	if err := writeHeadLifetime(ctx, tx, head); err != nil {
		return headWritten{}, err
	}
	if seedsBranch {
		when := time.Now()
		if err := errors.Join(
			writeBranchCommit(ctx, tx, head.Repo, head.BaseRef, head.MergeCommitSHA, true, when),
			RecordCommitOnBranch(ctx, tx, head.Repo, head.BaseRef, head.MergeCommitSHA, true, "", when),
		); err != nil {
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

func unreadMarksMade(ctx context.Context, db store.Queryer) (int64, error) {
	var made int64
	if err := db.QueryRow(ctx, `select case when is_called then last_value else 0 end from pull_request_unread_marks`).Scan(&made); err != nil {
		return 0, fmt.Errorf("read the number of the newest unread mark: %w", err)
	}
	return made, nil
}

func pullRequestReadVia(ctx context.Context, db store.Queryer, repoFull string, number int) (readVia, own string, err error) {
	err = db.QueryRow(ctx, `
		select coalesce(read_via, ''), coalesce(pull_request_heads_moves_to(repo, number, url, read_via), '')
		from pull_request_heads where lower(repo) = lower($1) and number = $2 order by repo limit 1
	`, repoFull, number).Scan(&readVia, &own)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("read the repository %s#%d was learned through: %w", repoFull, number, err)
	}
	return readVia, own, nil
}

func writeHeadLifetime(ctx context.Context, tx pgx.Tx, head PullRequestHead) error {
	if head.State != "open" || head.Reopened {
		if _, err := tx.Exec(ctx, endHeadLifetime, head.Repo, head.Number, head.State, head.Reopened, head.EventAt); err != nil {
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
	if len(changes) > 0 {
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
		`+recordRowJoin("pr"), repoFull, number, AttributionEventType).Scan(&headed, &headIssue, &headSource, &pullID, &recordIssue, &movedBy)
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

const ownContextRollbackBound = 2 * time.Second

func rollbackOnItsOwnContext(ctx context.Context, tx pgx.Tx) {
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), ownContextRollbackBound)
	defer cancel()
	_ = tx.Rollback(rollback)
}

const headLaidColumns = `head_sha, base_ref, state, issue_key, event_at, checked_at, head_ref, merge_commit_sha, merged_at, attribution_rule, attribution_complete, attribution_source, attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at, read_via, read_failed_at`

const headProofColumns = `attribution_whole_read, attribution_history_decided`

const storedProof = `attribution_complete and attribution_whole_read_at is not null,
	coalesce(attribution_history_decided, false) and attribution_complete and attribution_whole_read_at is not null`

const safeSources = `('branch', 'external_link', 'github_issue_link', 'task_binding')`

func headProven(alias string) string {
	return "(" + alias + ".attribution_whole_read or (" + alias + ".attribution_complete and " + alias + ".attribution_source in " + safeSources + "))"
}

func headRefused(alias string) string {
	return "coalesce(" + alias + ".attribution_incomplete_at = " + alias + ".checked_at, false) and not coalesce(" +
		alias + ".read_failed_at >= " + alias + ".checked_at, false)"
}

type headComparisons struct {
	headColumn, baseColumn, stateColumn, merged, otherPull string
	creditedRule, uncreditedRule                           string
	noSource                                               string
	hasIssue                                               func(issue string) string
}

func (c headComparisons) rule(issue string) string {
	return "case when " + c.hasIssue(issue) + " then " + c.creditedRule + " else " + c.uncreditedRule + " end"
}

type headLaying struct {
	rules                 []string
	guard, unmoved, facts string
}

func headLaidRules(complete, hasMerge, hasReadVia, fromEvent, replacedHead, laterMark, identityDue string, compare headComparisons) headLaying {
	rowState, writeState := "stored."+compare.stateColumn, "excluded."+compare.stateColumn
	headDiffers := "excluded." + compare.headColumn + " <> stored." + compare.headColumn
	resetHead := headDiffers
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
	headSHA, baseRef, headRef := "excluded.head_sha", "excluded.base_ref", "excluded.head_ref"
	readVia := "case when " + hasReadVia + " then excluded.read_via else stored.read_via end"
	issue := "case when " + complete + " then excluded.issue_key when " + compare.otherPull + " then null else stored.issue_key end"
	judged := compare.rule(issue)
	rule := "case when excluded.checked_at is null then stored.attribution_rule else " + judged + " end"
	if fromEvent != "" {
		readVia = "case when " + fromEvent + " then null when " + hasReadVia + " then excluded.read_via else stored.read_via end"
		noNewer := headEventNotNewer(fromEvent)
		unordered := "(" + noNewer + " and " + stateDiffers + " and " + writeState + " <> " + compare.merged + ")"
		state = "case when " + unordered + " then 'open' else excluded.state end"
		moved := "(" + noNewer + " and " + headDiffers + ")"
		baseConflict := headEventBaseConflict(fromEvent)
		marked := "(" + laterMark + " and (" + isRead + " or stored.checked_at is null and " + writeState + " = 'open'))"
		unread := unordered + " or " + moved + " or " + baseConflict + " or " + readConflict + " or " + marked
		checked = "case when " + unread + " then null when " + noNewer + " then stored.checked_at else excluded.checked_at end"
		laying.facts = "case when " + unread + " or " + noNewer + " then stored.facts_at else excluded.checked_at end"
		rule = "case when excluded.checked_at is null then stored.attribution_rule when " + noNewer + " and (" + issue +
			") is not distinct from stored.issue_key then least(stored.attribution_rule, " + judged + ") else " + judged + " end"
		if replacedHead != "" {
			replaced := headCopyOfReplaced(fromEvent, replacedHead, compare.headColumn)
			resetHead = "(not " + replaced + " and " + headDiffers + ")"
			headSHA = "case when " + replaced + " then stored.head_sha else excluded.head_sha end"
			baseRef = "case when " + replaced + " or " + baseConflict + " then stored.base_ref else excluded.base_ref end"
			headRef = "case when " + replaced + " then stored.head_ref else excluded.head_ref end"
			laying.unmoved = "(" + replaced + " or " + sameHeadAndBase + ")"
		}
	}
	if identityDue != "" {
		rule = "case when " + identityDue + " then 0 else " + rule + " end"
	}
	laying.rules = []string{
		headSHA, baseRef, state,
		issue,
		"coalesce(excluded.event_at, stored.event_at)",
		checked,
		headRef,
		"case when " + hasMerge + " then excluded.merge_commit_sha else stored.merge_commit_sha end",
		"coalesce(excluded.merged_at, stored.merged_at)",
		rule,
		complete,
		"case when " + complete + " then excluded.attribution_source when " + compare.otherPull + " then " + compare.noSource + " else stored.attribution_source end",
		"case when " + complete + " then null else excluded.attribution_incomplete_by end",
		"case when " + complete + " then null else excluded.attribution_incomplete_cause end",
		"case when " + complete + " then null else excluded.attribution_incomplete_at end",
		readVia,
		"case when excluded.read_failed_at is not null then excluded.read_failed_at when " + checked + " > coalesce(stored.checked_at, '-infinity')" +
			" or " + resetHead +
			" or excluded.attribution_incomplete_at = excluded.checked_at then null else stored.read_failed_at end",
	}
	if replacedHead != "" {
		replaced := headCopyOfReplaced(fromEvent, replacedHead, compare.headColumn)
		columns := strings.Split(headLaidColumns, ", ")
		for _, column := range []string{"issue_key", "attribution_complete", "attribution_source", "attribution_incomplete_by", "attribution_incomplete_cause", "attribution_incomplete_at", "read_via"} {
			index := slices.Index(columns, column)
			laying.rules[index] = "case when " + replaced + " then stored." + column + " else " + laying.rules[index] + " end"
		}
	}
	return laying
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

const upsertHeadLaterMark = `stored.unread_marks > $26::bigint`

var upsertHeadLaying = headLaidRules("$13::boolean", "excluded.merge_commit_sha <> ''", "excluded.read_via is not null",
	"$17::boolean", "stored.head_before_sha", upsertHeadLaterMark, upsertHeadEnvelopeIdentityDue, headComparisons{
		headColumn: "head_sha", baseColumn: "base_ref", stateColumn: "state", merged: "'merged'", otherPull: upsertHeadOtherPull,
		creditedRule: "$14::integer", uncreditedRule: "$27::integer",
		noSource: "'none'",
		hasIssue: func(issue string) string { return "(" + issue + ") is not null" },
	})

var upsertHeadReplaced = headCopyOfReplaced("$17::boolean", "stored.head_before_sha", "head_sha")

var upsertHeadOtherPull = `(not ` + upsertHeadReplaced + ` and ` + anotherPullRequest("stored.pull_request_id", "$21::bigint") + `)`

var upsertHeadKeepsBase = `(` + upsertHeadReplaced + ` or ` + headEventBaseConflict("$17::boolean") + `
	or excluded.base_sha_head is null
	and excluded.head_sha = stored.head_sha and excluded.base_ref = stored.base_ref
	and excluded.event_at is not distinct from stored.event_at)`

const upsertHeadPush = `($17::boolean and excluded.head_before_sha is not null)`

func upsertHeadKeys(column string) string {
	return "case when $30::boolean and not " + upsertHeadReplaced + " then excluded." + column +
		" when not " + upsertHeadOtherPull + " and " + upsertHeadLaying.unmoved + " then stored." + column + " end"
}

const insertHeadForAttribution = `
	insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state,
		event_at, checked_at, facts_at, attribution_rule, issue_key, attribution_source, attribution_complete)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $8, case when $10::text is null then $12::integer else $9::integer end, $10, $11, false)
	on conflict (repo, number) do nothing`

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

var pullRequestHeadWriteLocks = `
	with repository_locked as materialized (
		select pg_advisory_xact_lock_shared(` + repositoryBranchLockKey + `)
		from (values ($1::text)) named(repo)
	)
	select pg_advisory_xact_lock(` + refs.PullRequestHeadLockKey + `)
	from repository_locked cross join (values ($2::bigint)) pr(number)`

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

const upsertHeadNewIdentity = `($20::bigint > 0 and $21::bigint > 0 and ($6 <> 'merged' or $15 <> ''))`

const upsertHeadSameIdentity = `(stored.pull_repository_id > 0 and stored.pull_request_id > 0
	and $21::bigint = stored.pull_request_id
	and ($20::bigint <= 0 or $20::bigint = stored.pull_repository_id))`

var upsertHeadPullID = `coalesce(
	case when not ` + upsertHeadReplaced + ` then excluded.pull_request_id end,
	case when ` + upsertHeadSameIdentity + ` then stored.pull_request_id end)`

// A merged, complete envelope without GitHub's ids leaves its identity refresh due whether or not
// it was credited: without the ids attributionHeld credits nobody, and the refresh reads them.
var upsertHeadEnvelopeIdentityDue = `($17::boolean and excluded.state = 'merged' and excluded.attribution_complete
	and ` + upsertHeadPullID + ` is null)`

const insertHeadEnvelopeIdentityDue = `($17::boolean and $6 = 'merged' and $13::boolean and not ` + upsertHeadNewIdentity + `)`

var upsertHeadQuery = `
	with written as (insert into pull_request_heads as stored (
		repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
		title, url, event_at, checked_at, attribution_rule, merge_commit_sha, merged_at, head_before_sha,
		attribution_complete, read_via, facts_at, pull_repository_id, pull_request_id,
		verified_head_repository, verified_repository_head_sha, verified_repository_event_at, pull_request_author,
		base_sha, base_sha_head, base_sha_ref, base_sha_event_at, held_repository_id,
		attribution_whole_read_at, attribution_commit_trailer_keys, attribution_commit_keys, attribution_commit_keys_head,
		attribution_history_decided, attribution_history_repo, attribution_history_base,
		attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at, read_failed_at, read_inputs_digest
	)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12,
		case when ` + insertHeadEnvelopeIdentityDue + ` then 0 when $7::text is null then $27::integer else $14::integer end,
		$15, $16, nullif($18::text, ''), $13, nullif($19::text, ''), $12,
		case when ` + upsertHeadNewIdentity + ` then $20::bigint end,
		case when ` + upsertHeadNewIdentity + ` then $21::bigint end,
		nullif($22::text, ''), $3, $11, nullif($23::text, ''), nullif($24::text, ''),
		case when not $17::boolean or $24::text <> '' then $3 end, $5, $11,
		case when $25::bigint > 0 then $25::bigint end,
		case when $40::boolean then clock_timestamp() end,
		case when $30::boolean then $28::text[] end, case when $30::boolean then $29::text[] end,
		case when $30::boolean then $3 end, $13::boolean and $30::boolean and $31::boolean,
		case when $30::boolean then $38::text end, case when $30::boolean then $39::text end,
		case when not $13::boolean then nullif($32::text, '') end, case when not $13::boolean then nullif($33::text, '') end,
		case when not $13::boolean then $34::timestamptz end, $35::timestamptz, $36::text)
	on conflict (repo, number) do update set
		(` + headLaidColumns + `) = (` + strings.Join(upsertHeadLaying.rules, ", ") + `),
		facts_at = ` + upsertHeadLaying.facts + `,
		read_inputs_digest = case when $37::boolean or ` + upsertHeadReplaced + ` then stored.read_inputs_digest else excluded.read_inputs_digest end,
		pull_repository_id = coalesce(
			case when not ` + upsertHeadReplaced + ` then excluded.pull_repository_id end,
			case when ` + upsertHeadSameIdentity + ` then stored.pull_repository_id end),
		pull_request_id = ` + upsertHeadPullID + `,
		held_repository_id = excluded.held_repository_id,
		ci_head_version = case when ` + upsertHeadPush + `
			then coalesce(stored.ci_head_version, 0) + 1 else stored.ci_head_version end,
		ci_read_sha = case when ` + upsertHeadPush + ` then null else stored.ci_read_sha end,
		ci_read_version = case when ` + upsertHeadPush + ` then null else stored.ci_read_version end,
		title = case when ` + upsertHeadReplaced + ` then stored.title else excluded.title end,
		url = case when ` + upsertHeadReplaced + ` then stored.url else excluded.url end,
		verified_head_repository = coalesce(excluded.verified_head_repository, stored.verified_head_repository),
		verified_repository_head_sha = case when excluded.verified_head_repository is not null
			then excluded.verified_repository_head_sha else stored.verified_repository_head_sha end,
		verified_repository_event_at = case when excluded.verified_head_repository is not null
			then excluded.verified_repository_event_at else stored.verified_repository_event_at end,
		pull_request_author = coalesce(stored.pull_request_author, excluded.pull_request_author),
		base_sha = case when ` + upsertHeadKeepsBase + ` then stored.base_sha else excluded.base_sha end,
		base_sha_head = case when ` + upsertHeadKeepsBase + ` then stored.base_sha_head else excluded.base_sha_head end,
		base_sha_ref = case when ` + upsertHeadKeepsBase + ` then stored.base_sha_ref else excluded.base_sha_ref end,
		base_sha_event_at = case when ` + upsertHeadKeepsBase + ` then stored.base_sha_event_at else excluded.base_sha_event_at end,
		base_sha_unordered = case when ` + upsertHeadReplaced + ` then stored.base_sha_unordered
			else ` + headEventBaseConflict("$17::boolean") + ` end,
		head_before_sha = case when ` + upsertHeadReplaced + ` then stored.head_before_sha
			when excluded.head_before_sha is not null or excluded.head_sha <> stored.head_sha then excluded.head_before_sha
			else stored.head_before_sha end,
		attribution_whole_read_at = case when ` + upsertHeadReplaced + ` then
			case when stored.attribution_complete and stored.attribution_whole_read_at is not null
				then greatest(clock_timestamp(), stored.attribution_whole_read_at + interval '1 microsecond') end
			when $40::boolean then greatest(clock_timestamp(), stored.attribution_whole_read_at + interval '1 microsecond') end,
		attribution_commit_trailer_keys = ` + upsertHeadKeys("attribution_commit_trailer_keys") + `,
		attribution_commit_keys = ` + upsertHeadKeys("attribution_commit_keys") + `,
		attribution_commit_keys_head = ` + upsertHeadKeys("attribution_commit_keys_head") + `,
		attribution_history_repo = ` + upsertHeadKeys("attribution_history_repo") + `,
		attribution_history_base = ` + upsertHeadKeys("attribution_history_base") + `,
		attribution_history_decided = $13::boolean and $31::boolean and not ` + upsertHeadReplaced + `
			and (` + upsertHeadKeys("attribution_commit_keys_head") + `) is not null
	where ` + upsertHeadLaying.guard + `
	returning issue_key, $12::timestamptz is not null and stored.checked_at is null and ` + upsertHeadLaterMark + ` as marked)
	select exists (select from written), coalesce((select marked from written), false), (select issue_key from written)`

func upsertHeadRow(ctx context.Context, db store.Queryer, head PullRequestHead) (applied, marked bool, issue *string, err error) {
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
	var trailers, mentions []string
	historyRepo, historyBase := head.HistoryRepository(), head.historyBase
	if keys := head.historyKeys; keys != nil {
		trailers, mentions = nonNil(keys.trailers), nonNil(keys.mentions)
		if keys.repo != "" {
			historyRepo, historyBase = keys.repo, keys.base
		}
	}
	wholeRead, _, _ := head.laidProof()
	err = db.QueryRow(ctx, upsertHeadQuery,
		head.Repo, head.Number, head.HeadSHA, head.HeadRef, head.BaseRef, head.State,
		head.IssueKey, head.AttributionSource, head.Title, head.URL, head.EventAt, head.CheckedAt,
		head.AttributionComplete, credited, mergeCommit, mergedAt, head.FromEvent, head.Before, head.ReadVia,
		head.PullRepositoryID, head.PullRequestID, head.VerifiedHeadRepository, head.PullRequestAuthor, baseSHA,
		head.HeldRepositoryID, head.unreadMarks, uncredited,
		trailers, mentions, head.historyKeys != nil, head.historyDecided,
		head.incomplete.By, head.incomplete.Cause, head.incomplete.moment(),
		head.unansweredHistoryAt(), head.readInputs, head.keep != nil, historyRepo, historyBase, wholeRead,
	).Scan(&applied, &marked, &issue)
	if err != nil {
		return false, false, nil, fmt.Errorf("%w: store the head of %s#%d: %w", ErrHeadNotStored, head.Repo, head.Number, err)
	}
	return applied, marked, issue, nil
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
	if _, err := tx.Exec(ctx, `
		with dropped as (
			delete from pull_request_heads where repo = $1 and number = $3 returning unread_marks
		)
		update pull_request_heads kept set checked_at = null, unread_marks = dropped.unread_marks
		from dropped where kept.repo = $2 and kept.number = $3 and dropped.unread_marks > kept.unread_marks`,
		dropped, survivingRepo, number); err != nil {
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
// Dispatch may have learned that head by. Repo is the repository of the head's commit, the one to
// read the head's check runs from and the one a result's commit is placed in: the row's own, as
// NewestHead.Repo is, which for a pull request an issue links may be another than the issue's, and
// for a parent's pull request the fork it was learned through (read_via), whose commit its head
// is. PullRepo is the row's own repository where it is not Repo, a parent's pull request's, and ""
// otherwise: the repository the pull request is in, which a reader names beside the number, and
// the key a read of the row takes (MergeTime). CheckedAt is when Dispatch last read the pull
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
// two (MergeTime): the newest is the one that merged last. CIReadWholeSHA is the commit the row's
// whole-read request names (pull_request_heads.ci_read_whole_sha, RequestCIWholeReads), "" where it
// names none: a request names the head only where it equals HeadSHA. CIReadWholeAsks is how many
// such requests the row has had, which a clear of the request names (ClearCIWholeRead).
type AttributedHead struct {
	Repo            string
	Number          int
	HeadSHA         string
	HeadRef         string
	BaseRef         string
	MergeCommitSHA  string
	InRepo          bool
	Open            bool
	CheckedAt       *time.Time
	EventAt         *time.Time
	LinkedRepo      string
	PullRepo        string
	MergedAt        *time.Time
	AttributionRule int
	Proven          bool
	Refused         bool
	Incomplete      EarlierRead
	MergeRank       int
	CIReadWholeSHA  string
	CIReadWholeAsks int64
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

// RowRepo is the repository head's row is keyed under: PullRepo where it is set, a parent's pull
// request's, and else Repo.
func (head AttributedHead) RowRepo() string {
	return cmp.Or(head.PullRepo, head.Repo)
}

// MergeTime is head's row as a read orders merged pull requests by when each merged, keyed by the
// row's own repository (RowRepo), since a refresh of the merge time reads the row by its key.
func (head AttributedHead) MergeTime() MergeTime {
	return MergeTime{Repo: head.RowRepo(), Number: head.Number, MergedAt: head.MergedAt, AttributionRule: head.AttributionRule}
}

const headCIReadWholeColumns = `ci_read_whole_sha, ci_read_whole_asks`

const storedHeadsRelation = `pull_request_heads (repo, number, ` + headLaidColumns + `, ` + headProofColumns + `, ` + headCIReadWholeColumns + `) as not materialized (
		select repo, number, ` + headLaidColumns + `, ` + storedProof + `, ` + headCIReadWholeColumns + ` from public.pull_request_heads)`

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
		headColumn: "head_code", baseColumn: "base_code", stateColumn: "state_code", merged: strconv.Itoa(int(headStateCode("merged"))),
		otherPull:    anotherPullRequest("stored.pull_request_id", "excluded.pull_request_id"),
		creditedRule: "excluded.attribution_rule", uncreditedRule: "excluded.uncredited_rule",
		noSource: "-1::bigint",
		hasIssue: func(place string) string {
			return "(select case step.issue when 0 then stored.stored_issue_key else " + arrayOf["issue_key"].at("step.issue") +
				" end from (select " + place + " as issue) step) is not null"
		},
	}
	read := headLaidRules("excluded.attribution_complete", "excluded.has_merge_commit", "excluded.has_read_via", "", "", "", "", compare)
	rules := read.rules
	recoveryRule := slices.Index(columns, "attribution_rule")
	storedStampText := func(column string) string {
		return "case stored." + column + " when 0 then stored.stored_" + column +
			" else " + arrayOf[column].at("stored."+column) + " end"
	}
	sameStamp := "(" + arrayOf["attribution_incomplete_by"].at("stored.next_place") + ", " +
		arrayOf["attribution_incomplete_cause"].at("stored.next_place") + ", excluded.attribution_incomplete_at)" +
		" is not distinct from (" + storedStampText("attribution_incomplete_by") + ", " +
		storedStampText("attribution_incomplete_cause") + ", stored.attribution_incomplete_at)"
	rules[recoveryRule] = "case when stored.whole_read and not excluded.whole_read and not excluded.attribution_complete and " +
		sameStamp + " then least((" + rules[recoveryRule] + "), " + strconv.Itoa(wholeReadJudgedRule) +
		") else " + rules[recoveryRule] + " end"
	applies := "(" + read.guard + ")"
	layAs := func(column, inserted, rule string) string {
		return fmt.Sprintf("case when not stored.found then %s when %s then %s else stored.%s end",
			inserted, applies, rule, column)
	}
	lay := func(column, rule string) string {
		inserted := "excluded." + column
		if column == "attribution_rule" {
			inserted = compare.rule("excluded.issue_key")
		}
		return layAs(column, inserted, rule)
	}
	started := make([]string, len(columns))
	excluded := make([]string, len(columns), len(columns)+10)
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
			if column == "attribution_source" {
				laid[index] = "case laid.attribution_source when -1 then 'none' else " + laid[index] + " end"
			}
			storedNames = append(storedNames, "stored_"+column)
			stored = append(stored, "stored."+column)
			carried = append(carried, "stored.stored_"+column)
			continue
		}
		started[index] = "stored." + column
		excluded[index] = arrayOf[column].at("stored.next_place") + " as " + column
		laid[index] = "laid." + column
	}
	for _, column := range []string{"has_merge_commit", "head_code", "base_code", "state_code", "whole_read", "history_read", "history_decided", "has_read_via", "pull_request_id", "uncredited_rule"} {
		excluded = append(excluded, arrayOf[column].at("stored.next_place")+" as "+column)
	}
	codeOf := func(textColumn, codeColumn string) string {
		return "coalesce((select code." + codeColumn + " from unnest(" + arrayOf[textColumn].sql() + ", " +
			arrayOf[codeColumn].sql() + ") as code (" + textColumn + ", " + codeColumn + ") where code." + textColumn +
			" = stored." + textColumn + " limit 1), 0)"
	}
	startedCodes := codeOf("head_sha", "head_code") + ", " + codeOf("base_ref", "base_code") + ", " + storedStateCode("stored.state")
	startedProof := "stored.attribution_complete and stored.attribution_whole_read_at is not null, " +
		"coalesce(stored.attribution_commit_keys_head = stored.head_sha, false), " +
		"coalesce(stored.attribution_history_decided, false) and stored.attribution_complete and stored.attribution_whole_read_at is not null"
	if rules[slices.Index(columns, "head_sha")] != "excluded.head_sha" || rules[slices.Index(columns, "base_ref")] != "excluded.base_ref" ||
		rules[slices.Index(columns, "state")] != "excluded.state" {
		panic("answeredHeadsRelation: a read's head, base or state rule is no longer the write's own value, so head_code, base_code and state_code no longer follow it")
	}
	layingCodes := lay("head_code", "excluded.head_code") + ", " + lay("base_code", "excluded.base_code") + ", " +
		lay("state_code", "excluded.state_code")
	historyRead := "(excluded.history_read or (" + read.unmoved + " and not " + compare.otherPull + " and stored.history_read))"
	layingProof := lay("whole_read", "excluded.whole_read") + ", " +
		lay("history_read", historyRead) + ", " +
		layAs("history_decided", "(excluded.whole_read and excluded.history_read and excluded.history_decided)",
			"excluded.whole_read and excluded.history_decided and "+historyRead)
	layingKeys := layAs("keys_kept", "false", "(stored.keys_kept and not excluded.history_read and not "+compare.otherPull+" and "+read.unmoved+")")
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
		select distinct lower(answer.repo) as repo, answer.number from ` + unnest("repo", "number", "head_sha", "read_via", "has_read_via") + `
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
	laid_heads (repo, number, next_place, found, head_code, base_code, state_code, whole_read, history_read, history_decided, keys_kept, pull_request_id, ` + headLaidColumns + `, ` + strings.Join(storedNames, ", ") + `, ` + headCIReadWholeColumns + `) as (
		select coalesce(stored.repo, answer.repo),
			answer.number, answer.place, stored.repo is not null, ` + startedCodes + `, ` + startedProof + `, stored.repo is not null, stored.pull_request_id,
			` + strings.Join(started, ", ") + `,
			` + strings.Join(stored, ", ") + `, stored.ci_read_whole_sha, coalesce(stored.ci_read_whole_asks, 0)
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
			` + lay("pull_request_id", "coalesce(nullif(excluded.pull_request_id, 0), stored.pull_request_id)") + `,
			` + strings.Join(laying, ",\n\t\t\t") + `,
			` + strings.Join(carried, ", ") + `, stored.ci_read_whole_sha, stored.ci_read_whole_asks
		from laid_heads stored
		cross join lateral (select ` + strings.Join(excluded, ", ") + `) excluded
		where stored.next_place <> 0
	),
	pull_request_heads (repo, number, ` + headLaidColumns + `, ` + headProofColumns + `, ` + headCIReadWholeColumns + `) as not materialized (
		select repo, number, ` + headLaidColumns + `, ` + headProofColumns + `, ` + headCIReadWholeColumns + ` from (
			select repo, number, ` + headLaidColumns + `, ` + storedProof + `, ` + headCIReadWholeColumns + `, false as laid from public.pull_request_heads
			union all
			select laid.repo, laid.number, ` + strings.Join(laid, ", ") + `, laid.whole_read, laid.history_decided, laid.ci_read_whole_sha, laid.ci_read_whole_asks, true from laid_heads laid
			where laid.next_place = 0
		) heads (repo, number, ` + headLaidColumns + `, ` + headProofColumns + `, ` + headCIReadWholeColumns + `, laid)
		where heads.laid or (heads.repo, heads.number) not in (
			select laid.repo, laid.number from laid_heads laid where laid.next_place = 0
			union all
			select answer.repo, answer.number from answered_heads answer where ` + kept + `)
	)`
}

// HeadAnswers holds pull request heads to lay over the stored rows. The columns are the
// parameters of answeredHeadsRelation in the order Add received them. The zero value
// holds no answers, so readers use the stored rows unchanged.
type HeadAnswers struct {
	columns              answerColumns
	runs                 map[pullRequestKey]heldRun
	histories            map[pullRequestKey]storedHistory
	headCodes, baseCodes map[string]int32
}

type pullRequestKey struct {
	repo   string
	number int
}

type heldRun struct {
	place, held int
}

type answerColumns struct {
	repo, headSHA, baseRef, state, headRef, mergeCommit, source, readVia   []string
	number, attributionRule, headCode, baseCode, stateCode                 []int32
	uncreditedRule                                                         []int32
	pullRequestID                                                          []int64
	issueKey, incompleteBy, incompleteCause                                []*string
	complete, hasMerge, wholeRead, historyRead, historyDecided, hasReadVia []bool
	eventAt, checkedAt, mergedAt, incompleteAt, failedAt                   moments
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
	{"read_failed_at", "timestamptz", "has_read_failed_at"}, {"has_read_failed_at", "boolean", ""},
	{"uncredited_rule", "integer", ""}, {"pull_request_id", "bigint", ""},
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

// Add appends the given head rows in order for readers to lay over the stored rows.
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
// request's answers grows with its distinct answers alone. Each answer carries the code of its
// head, one code for each head the request's answers name, of its base branch alike,
// and of its state (headStateCode), which answeredHeadsRelation compares where a step carries the
// head, the base and the state by place, its proof (laidProof) and its stamp (laidStamp).
func (a *HeadAnswers) Add(pulls CommitPulls) {
	c := &a.columns
	for _, head := range pulls.Heads {
		if head.historyKeys != nil {
			if a.histories == nil {
				a.histories = map[pullRequestKey]storedHistory{}
			}
			keys := *head.historyKeys
			if keys.repo == "" {
				keys.repo, keys.base = head.HistoryRepository(), head.historyBase
			}
			keys.stoodIn = true
			a.histories[pullRequestKey{repo: strings.ToLower(head.Repo), number: head.Number}] = storedHistory{
				baseRef: head.BaseRef, rule: AttributionRuleVersion, proven: head.AttributionComplete, keys: &keys, keysHead: head.HeadSHA,
			}
		}
		if head.State != "merged" {
			head.MergeCommitSHA, head.MergedAt = "", nil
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
				c.failedAt.set(run.place, head.unansweredHistoryAt())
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
		credited, uncredited := head.laidRules()
		c.attributionRule = append(c.attributionRule, credited)
		c.uncreditedRule = append(c.uncreditedRule, uncredited)
		c.pullRequestID = append(c.pullRequestID, head.PullRequestID)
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
		c.failedAt.add(head.unansweredHistoryAt())
	}
}

func (c *answerColumns) equalsButCheckedAt(place int, head PullRequestHead) bool {
	wholeRead, historyRead, historyDecided := head.laidProof()
	stampedBy, stampedCause, _ := head.laidStamp()
	credited, uncredited := head.laidRules()
	return c.repo[place] == head.Repo && c.headSHA[place] == head.HeadSHA && c.baseRef[place] == head.BaseRef &&
		c.state[place] == head.State && c.headRef[place] == head.HeadRef && c.mergeCommit[place] == head.MergeCommitSHA &&
		sameText(c.issueKey[place], head.IssueKey) && c.source[place] == head.AttributionSource &&
		c.complete[place] == head.AttributionComplete &&
		sameMoment(c.mergedAt.at(place), head.MergedAt) &&
		sameMoment(c.eventAt.at(place), head.EventAt) && c.attributionRule[place] == credited &&
		c.uncreditedRule[place] == uncredited && c.pullRequestID[place] == head.PullRequestID &&
		c.wholeRead[place] == wholeRead && c.historyRead[place] == historyRead && c.historyDecided[place] == historyDecided &&
		sameText(c.incompleteBy[place], stampedBy) && sameText(c.incompleteCause[place], stampedCause) &&
		c.readVia[place] == head.ReadVia && c.failedAt.present[place] == (head.unansweredHistoryAt() != nil)
}

func (head PullRequestHead) unansweredHistoryAt() *time.Time {
	if head.historyReadUnanswered && !head.AttributionComplete {
		return head.CheckedAt
	}
	return nil
}

func (head PullRequestHead) laidRules() (int32, int32) {
	credited, uncredited := head.attributionRules()
	if head.stamp != nil && head.stamp.judged {
		credited, uncredited = min(credited, wholeReadJudgedRule), min(uncredited, wholeReadJudgedRule)
	}
	return int32(credited), int32(uncredited)
}

func (head PullRequestHead) laidProof() (wholeRead, historyRead, historyDecided bool) {
	if head.stamp != nil {
		return head.stamp.wholeRead, false, head.stamp.historyDecided
	}
	wholeRead = head.AttributionComplete && (head.AttributionSource != string(sourceTaskBinding) || head.historyKeys != nil)
	return wholeRead, head.historyKeys != nil && !head.historyKeys.stoodIn, head.historyDecided
}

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
		c.failedAt.times, c.failedAt.present,
		c.uncreditedRule, c.pullRequestID,
	}
}

var headsAttributedQuery = `
	select repo, number, head_sha, head_ref, base_ref, merge_commit_sha, is_open, checked_at, event_at, linked_repo, pull_repo, merged_at,
		attribution_rule, proven, refused, attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at,
		row_number() over (partition by is_open order by ` + NewestMergeFirst + `, pull_repo) as merge_rank,
		pull_request_head_in_repo(coalesce(nullif(pull_repo, ''), repo), number) as in_repo, coalesce(ci_read_whole_sha, ''), ci_read_whole_asks from (
		select distinct on (lower(repo), number, head_sha, checked_at, event_at, pull_repo)
			repo, number, head_sha, head_ref, base_ref, merge_commit_sha, is_open, checked_at, event_at, linked_repo, pull_repo, merged_at,
			attribution_rule, proven, refused, attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at, ci_read_whole_sha, ci_read_whole_asks
		from (
			select coalesce(h.read_via, h.repo) as repo, h.number, h.head_sha, h.head_ref, h.base_ref, h.merge_commit_sha,
				h.state = 'open' as is_open,
				h.checked_at, h.event_at, '' as linked_repo,
				case when h.read_via is null then '' else h.repo end as pull_repo, h.merged_at, h.attribution_rule,
				` + headProven("h") + ` as proven, ` + headRefused("h") + ` as refused,
				h.attribution_incomplete_by, h.attribution_incomplete_cause, h.attribution_incomplete_at, h.ci_read_whole_sha, h.ci_read_whole_asks
			from pull_request_heads h
			where h.issue_key = $1 and h.state in ('open', 'merged') and ` + HeadWinsItsSpellings + `
			union all
			select h.repo, h.number, h.head_sha, h.head_ref, h.base_ref, h.merge_commit_sha, h.state = 'open', h.checked_at,
				h.event_at, l.repo, '',
				h.merged_at, h.attribution_rule, true, ` + headRefused("h") + `,
				h.attribution_incomplete_by, h.attribution_incomplete_cause, h.attribution_incomplete_at, h.ci_read_whole_sha, h.ci_read_whole_asks
			from linked_pulls l
			` + linkedHeadJoin + `
			where h.state in ('open', 'merged') and ` + HeadWinsItsSpellings + `
				and h.read_via is null
		) arms
		order by lower(repo), number, head_sha, checked_at, event_at, pull_repo, linked_repo desc
	) heads
	order by greatest(checked_at, event_at) desc nulls last, number desc, repo, pull_repo`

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
		where lower(f.repo) = lower(coalesce(nullif(h.pull_repo, ''), h.repo))
		  and f.number = h.number and f.head_sha = $2
	)) and (h.head_sha = $3 or exists (
		select from pull_request_former_heads f
		where lower(f.repo) = lower(coalesce(nullif(h.pull_repo, ''), h.repo))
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
		var by, cause *string
		var at *time.Time
		if err := rows.Scan(&head.Repo, &head.Number, &head.HeadSHA, &head.HeadRef, &head.BaseRef, &head.MergeCommitSHA, &head.Open, &head.CheckedAt, &head.EventAt,
			&head.LinkedRepo, &head.PullRepo, &head.MergedAt, &head.AttributionRule, &head.Proven, &head.Refused, &by, &cause, &at,
			&head.MergeRank, &head.InRepo, &head.CIReadWholeSHA, &head.CIReadWholeAsks); err != nil {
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
// repository of its head commit (the row's own, or for a parent's pull request the fork it was
// learned through, read_via), the pull request's number and its head commit.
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
// repository is the one to read the head's check runs from (api/results_ci.go): the row's own, or
// a parent's pull request's read_via, as HeadsAttributedTo's Repo is.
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
	err := row.Scan(&head.Repo, &head.Number, &head.HeadSHA)
	if errors.Is(err, pgx.ErrNoRows) {
		return NewestHead{}, false, nil
	}
	if err != nil {
		return NewestHead{}, false, fmt.Errorf("read the newest pull request head of %s: %w", issueKey, err)
	}
	return head, true, nil
}

const newestPullRequestHeadQuery = `
	select coalesce(read_via, repo), number, head_sha from pull_request_heads
	where issue_key = $1 and state in ('open', 'merged')
	order by state = 'open' desc, ` + NewestMergeFirst + `
	limit 1`

const newestPullRequestHeadWriterRead = storedHeadsWith + newestPullRequestHeadQuery

var newestPullRequestHeadAnsweredRead = "with recursive " + answeredHeadsRelation(2, "") + "\n" + newestPullRequestHeadQuery

// StoredHead is one open or merged pull request row stored at a commit (StoredHeadsAt): its own
// repository (Repo, the parent for a parent's pull request read through the asked repository) and
// number, whether it is unattributed for the asking issue (Unattributed), and the stamp of the read
// that left its attribution incomplete (Incomplete, attribution_incomplete_by, _cause and _at),
// zero where the row names none.
type StoredHead struct {
	Repo         string
	Number       int
	Unattributed bool
	Incomplete   EarlierRead
}

// StoredHeadsAt is each open or merged pull request row stored for repoFull, or read through it (a
// parent's pull request whose read_via is repoFull, keyed under the parent, ReadThroughCommitPulls), whose
// head is sha, whatever issue it is attributed to, by its number: none where Dispatch holds no pull
// request at that commit.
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
// `(lower(repo), head_sha)` for that reason, and one on pull_request_heads_read_via_head (migration
// 20261223055221), built on head_sha over the rows that carry a read_via.
//
// answers is the caller's request's (HeadAnswers). Of them it lays only the answers of the pull
// requests that can change its answer (storedAtAnswers): those at sha of repoFull or read through
// it, those of a pull request stored at sha, and those of a pull request stored as read through
// repoFull, at any head. So a caller that reads many commits lays each commit's few pull requests
// and not every head learned before it. Each call still unnests, sorts and aggregates every answer
// of the request to pick those (answered_heads and answer_places in answeredHeadsRelation), so N
// calls cost N times the request's answers.
func StoredHeadsAt(ctx context.Context, q store.Queryer, repoFull, sha, issueKey string, answers HeadAnswers) ([]StoredHead, error) {
	var rows pgx.Rows
	var err error
	if answers.empty() {
		rows, err = q.Query(ctx, headStoredAtWriterRead, repoFull, sha, issueKey)
	} else {
		rows, err = q.Query(ctx, headStoredAtAnsweredRead, append([]any{repoFull, sha, issueKey}, answers.args()...)...)
	}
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

// HeadStoredAt reports whether the repository has an active pull request at sha.
func HeadStoredAt(ctx context.Context, q store.Queryer, repoFull, sha, issueKey string, answers HeadAnswers) (stored, unattributed bool, err error) {
	var row pgx.Row
	if answers.empty() {
		row = q.QueryRow(ctx, storedHeadsWith+headStoredSummaryQuery, repoFull, sha, issueKey)
	} else {
		row = q.QueryRow(ctx, headStoredSummaryAnsweredRead, append([]any{repoFull, sha, issueKey}, answers.args()...)...)
	}
	if err = row.Scan(&stored, &unattributed); err != nil {
		return false, false, fmt.Errorf("read the stored pull request heads of %s at %s: %w", repoFull, sha, err)
	}
	return stored, unattributed, nil
}

const headStoredSummaryQuery = `
	select count(*) > 0,
		coalesce(bool_or(not attribution_complete and issue_key is distinct from $3::text), false)
	from pull_request_heads
	where lower(repo) = lower($1) and head_sha = $2 and state in ('open', 'merged')`

var headStoredSummaryAnsweredRead = "with recursive " + answeredHeadsRelation(4, storedAtAnswers("= $2")) + "\n" + headStoredSummaryQuery

// HeadsStoredAt is StoredHeadsAt of each of shas in one statement, by commit: each commit's rows
// are the ones StoredHeadsAt answers for it, by the same rule (storedHeadColumns), over the rows the
// read sees with the request's answers laid on, and a commit no row heads is absent.
// Its predicate is StoredHeadsAt's, over the columns pull_request_heads_repo_head and
// pull_request_heads_read_via_head are built on, with one head_sha for each commit.
//
// answers is laid as StoredHeadsAt lays it for each commit: the answers of the pull requests that
// can change any commit's answer (storedAtAnswers). Laying one commit's pull request changes no
// other commit's answer, since a pull request none of whose rows or answers heads a commit lays no
// row that heads it.
func HeadsStoredAt(ctx context.Context, q store.Queryer, repoFull string, shas []string, issueKey string, answers HeadAnswers) (map[string][]StoredHead, error) {
	var rows pgx.Rows
	var err error
	if answers.empty() {
		rows, err = q.Query(ctx, headsStoredAtWriterRead, repoFull, shas, issueKey)
	} else {
		rows, err = q.Query(ctx, headsStoredAtAnsweredRead, append([]any{repoFull, shas, issueKey}, answers.args()...)...)
	}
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

const storedAtRepo = `(lower(repo) = lower($1) or read_via is not null and lower(read_via) = lower($1))`

const headStoredAtQuery = `
	select ` + storedHeadColumns + `
	from pull_request_heads
	where ` + storedAtRepo + ` and head_sha = $2 and state in ('open', 'merged')
	order by number, repo`

const headStoredAtWriterRead = storedHeadsWith + headStoredAtQuery

var headStoredAtAnsweredRead = "with recursive " + answeredHeadsRelation(4, storedAtAnswers("= $2")) + "\n" + headStoredAtQuery

const headsStoredAtQuery = `
	select head_sha, ` + storedHeadColumns + `
	from pull_request_heads
	where ` + storedAtRepo + ` and head_sha = any($2::text[]) and state in ('open', 'merged')
	order by head_sha, number, repo`

const headsStoredAtWriterRead = storedHeadsWith + headsStoredAtQuery

var headsStoredAtAnsweredRead = "with recursive " + answeredHeadsRelation(4, storedAtAnswers("= any($2::text[])")) + "\n" + headsStoredAtQuery

func storedAtAnswers(commits string) string {
	return `(lower(answer.repo) = lower($1) or answer.has_read_via and lower(answer.read_via) = lower($1)) and answer.head_sha ` + commits + `
	or (lower(answer.repo), answer.number) in (select lower(repo), number from public.pull_request_heads
		where lower(repo) = lower($1) and head_sha ` + commits + ` or read_via is not null and lower(read_via) = lower($1))`
}

type storedHistory struct {
	baseRef  string
	rule     int
	proven   bool
	keys     *commitKeys
	keysHead string
}

func (r storedHistory) keysFor(repo string, payload pullRequestPayload) *commitKeys {
	if !r.proven || r.keys == nil || !strings.EqualFold(r.keys.repo, repo) ||
		(payload.Base.SHA != "" && r.keys.base != payload.Base.SHA) ||
		r.baseRef != payload.Base.Ref || r.rule != AttributionRuleVersion || r.keysHead != payload.Head.SHA {
		return nil
	}
	return r.keys
}

const (
	storedHistoryKeysRelation = `history_keys (repo, number, trailer_keys, mention_keys, keys_head, history_repo, history_base) as not materialized (
		select repo, number, attribution_commit_trailer_keys, attribution_commit_keys, attribution_commit_keys_head,
			attribution_history_repo, attribution_history_base
		from public.pull_request_heads)`
	answeredHistoryKeysRelation = `history_keys (repo, number, trailer_keys, mention_keys, keys_head, history_repo, history_base) as not materialized (
		select stored.repo, stored.number, stored.attribution_commit_trailer_keys, stored.attribution_commit_keys,
			stored.attribution_commit_keys_head, stored.attribution_history_repo, stored.attribution_history_base
		from public.pull_request_heads stored
		where not exists (
			select from laid_heads laid
			where laid.repo = stored.repo and laid.number = stored.number and laid.next_place = 0 and not laid.keys_kept))`
)

var storedHistoryKeysQuery = `
	select h.number, h.base_ref, h.attribution_rule, h.attribution_whole_read, k.trailer_keys, k.mention_keys, k.keys_head,
		coalesce(k.history_repo, ''), coalesce(k.history_base, '')
	from pull_request_heads h
	left join history_keys k on k.repo = h.repo and k.number = h.number
	where lower(h.repo) = lower($1) and h.number = any($2::integer[]) and ` + HeadWinsItsSpellings

var (
	storedHistoryKeysWriterRead   = "with recursive " + storedHeadsRelation + ",\n\t" + storedHistoryKeysRelation + "\n" + storedHistoryKeysQuery
	storedHistoryKeysAnsweredRead = "with recursive " + answeredHeadsRelation(3, `lower(answer.repo) = lower($1) and answer.number = any($2::integer[])`) +
		",\n\t" + answeredHistoryKeysRelation + "\n" + storedHistoryKeysQuery
)

func storedHistoryKeys(ctx context.Context, q store.Queryer, repoFull string, numbers []int32, answers HeadAnswers) (map[int]storedHistory, error) {
	failed := func(err error) error {
		return &StoreReadError{Err: fmt.Errorf("read the stored histories of the pull requests of %s: %w", repoFull, err)}
	}
	var rows pgx.Rows
	var err error
	if answers.empty() {
		rows, err = q.Query(ctx, storedHistoryKeysWriterRead, repoFull, numbers)
	} else {
		rows, err = q.Query(ctx, storedHistoryKeysAnsweredRead, append([]any{repoFull, numbers}, answers.args()...)...)
	}
	if err != nil {
		return nil, failed(err)
	}
	defer rows.Close()
	stored := map[int]storedHistory{}
	for rows.Next() {
		var number int
		var row storedHistory
		var trailers, mentions []string
		var historyRepo, historyBase string
		var keysHead *string
		if err := rows.Scan(&number, &row.baseRef, &row.rule, &row.proven, &trailers, &mentions, &keysHead, &historyRepo, &historyBase); err != nil {
			return nil, failed(err)
		}
		if keysHead != nil {
			row.keys, row.keysHead = &commitKeys{trailers: nonNil(trailers), mentions: nonNil(mentions), repo: historyRepo, base: historyBase, stoodIn: true}, *keysHead
		}
		if answer, held := answers.histories[pullRequestKey{repo: strings.ToLower(repoFull), number: number}]; held &&
			answer.baseRef == row.baseRef && answer.rule == row.rule && row.proven {
			row.keys, row.keysHead = answer.keys, answer.keysHead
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
// name (headAttribution).
type StoreReadError struct {
	Err error
}

func (e *StoreReadError) Error() string { return e.Err.Error() }

func (e *StoreReadError) Unwrap() error { return e.Err }

// PullRequestHeadBatch is how many rows the reconcile reads in one pass.
const PullRequestHeadBatch = 200

// ListStalePullRequestHeads offers at most limit rows: unread open or merged rows, rows judged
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
//   - a delivery GitHub stopped keeping (72 hours), an envelope that aged out of the stream (72
//     hours) before Dispatch consumed it, and a head write Postgres refused on every one of its
//     headWriteMaxDeliveries deliveries (an outage of Postgres longer than about five minutes);
//   - an issue's move to another repository, a link to a GitHub issue the pull request's body
//     cites, and an issue created after the pull request named its key;
//   - the same three Dispatch changes on a row an event keeps without attributing it, which reads
//     nothing of Dispatch: while the row stores no commit keys at its head, an event that cannot
//     change its inputs keeps the issue its last read decided (keptHeadRead), so each of the three
//     reaches the row only at the next write that attributes it;
//   - a refresh whose history read was refused for good or whose stored keys stand in: it stamps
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
// once where it reopened a closed row. The pass reads at most limit rows, the unread rows whose
// last read did not fail first, in the order of their repository and number (below), so a burst
// of unread rows larger than that, as the migration that left every open row unread makes, is
// read over several passes.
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
// Each unread write, attribution rule version, or missing base observation owes one offer. The
// read ends the offer whatever it concluded, but for a read that itself leaves the row unread
// (headReadConflict, a refresh whose history read failed, though not for good, with no stored
// keys standing in for it, readPullRequestHead, and a refresh whose attribution a change in
// Dispatch overtook, headAttributionCheck.judge), and for a refresh that fails before it writes or
// stamps the row, which leaves the row offered as it was. A refresh that writes the row
// (freshPullRequestHead) stamps it at AttributionRuleVersion whether or not GitHub's answer
// attributed it, or let it read every source (but for that unanswered history), and so does
// MarkPullRequestHeadChecked for a row a refresh could not read. The whole-read trigger leaves
// a complete but unproven write at most at wholeReadJudgedRule. The previous release's rule arm
// stops offering its successful write at that rule, and this build's rule arm can still repair
// the unproven credit. A completed offer comes back only after a new unread mark, a higher rule,
// or a separately owed base observation.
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
// Each term of each of the statement's two selects is a partial index: pull_request_heads_open_stale
// (checked_at) where `state = 'open'`, pull_request_heads_merged_unread, which 20261128191029
// rebuilds on `state = 'merged' and checked_at is null`, and pull_request_heads_merged_rule,
// 20261111060005. So each select is a bitmap of the indexes its own terms name and never a read of
// every row of the table: the open rows are only the pull requests not yet merged or closed.
//
// The pass offers at most limit rows of the two terms, the rule term at most RejudgedHeadsPerPass,
// which bounds rows, not GitHub calls: first every row whose last read did not fail, the unread
// term's before the rule term's, then every row of either term whose read failed, the oldest
// failure first. The pass writes its moment as the row's failed read on a row whose refresh failed
// before it wrote the row, as a 5xx does, while the row is still at the head, read_via and read
// time the pass listed, and on a row its refresh left unread because GitHub did not answer its
// history, while the row is still unread at the head that refresh wrote (noteReadFailed). A later
// write of this build that starts the row's reads anew clears it: the row's upsert where it lays a
// later read time or another head (UpsertPullRequestHead), a stamp (stampPullRequestHeadChecked)
// and the marks that leave the row unread (leaveHeadUnread, LeaveClosedHeadsUnread); and a
// failure counts only while it is later than the row's read time (failedReadOrder), so a stamp of
// the release before, which names no failure, ends it too. So rows of either term that fail at
// every pass leave the batch to the rest of both whichever process takes the lease, and are still
// read where it has room. Among the rows whose last read did not fail, the rule term offers
// incomplete rows first, then open rows before merged ones: an incomplete row is one whose credit
// no whole read proved, and an open row's head decides a live result and was stamped recently by
// its own events, so read-time order alone would leave it behind the merged backlog.
//
// The rule term also offers an open complete row under this build's rule that holds no read
// inputs. Its refresh fills them once; a refusal stores inputs that equal no event's.
//
// The parent pull requests step reads open parents, unchecked merged parents and checked merged
// parents with older complete credit. Checked merged parents whose credit is incomplete enter the
// rule term below and share its failure ordering with pull requests read through their own repository.
func ListStalePullRequestHeads(ctx context.Context, pool *store.Pool, limit int) ([]PullRequestHead, error) {
	return listStaleHeads(ctx, pool, staleHeadsQuery, limit, AttributionRuleVersion, RejudgedHeadsPerPass)
}

var staleHeadsQuery = `
	with recursive ` + issuesAwaitingRepositoryID + `, unread as (
		select repo, number, head_sha, coalesce(read_via, '') as read_via, read_failed_at, checked_at,
			0 as term, false as complete, false as merged
		from pull_request_heads
		where read_via is null
		  and ((state = 'open' and checked_at is null)
		    or (state = 'merged' and checked_at is null))
		order by ` + failedReadOrder + `, repo, number
		limit $1
	), rejudged as (
		select repo, number, head_sha, coalesce(read_via, '') as read_via, read_failed_at, checked_at,
			1 as term, attribution_complete as complete, state <> 'open' as merged
		from pull_request_heads
		where (read_via is null or (state = 'merged' and not attribution_complete))
		  and checked_at is not null
		  and ((state in ('open', 'merged') and attribution_rule < $2 and not ` + headAwaitsRepositoryID + `
		        and not (` + headRefused("pull_request_heads") + `))
		    or (state = 'open' and attribution_complete and
		        ((attribution_rule = $2 and read_inputs_digest is null)
		         or (issue_key is not null and (base_sha_head is null or base_sha_unordered)))))
		order by ` + failedReadOrder + `, attribution_complete, state <> 'open', checked_at, repo, number
		limit $3
	)
	select repo, number, head_sha, read_via, checked_at from (select * from unread union all select * from rejudged) stale
	order by ` + failedReadOrder + `, term, complete, merged, checked_at, repo, number
	limit $1`

// RejudgedHeadsPerPass bounds reads for older attribution, missing inputs and missing or ambiguous base observations.
// The rest of the batch is available for unread rows.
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
		if err := rows.Scan(&head.Repo, &head.Number, &head.HeadSHA, &head.ReadVia, &head.CheckedAt); err != nil {
			return nil, fmt.Errorf("list the stale pull request heads: %w", err)
		}
		heads = append(heads, head)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the stale pull request heads: %w", err)
	}
	return heads, nil
}

const failedReadOrder = `case when read_failed_at > coalesce(checked_at, '-infinity') then read_failed_at end nulls first`

const noteReadFailedQuery = `
	update pull_request_heads set read_failed_at = $3
	where repo = $1 and number = $2 and head_sha = $4 and read_via is not distinct from nullif($5::text, '')
		and checked_at is not distinct from $6::timestamptz`

func noteReadFailed(ctx context.Context, pool *store.Pool, head PullRequestHead, at time.Time) error {
	if err := execDiscoveryWrite(ctx, pool, noteReadFailedQuery, head.Repo, head.Number, at, head.HeadSHA, head.ReadVia, head.CheckedAt); err != nil {
		return fmt.Errorf("note the failed read of %s#%d: %w", head.Repo, head.Number, err)
	}
	return nil
}

const headStampMessage = "dispatch delivery: a read stamps a pull request head it could not complete"

func logHeadStamp(ctx context.Context, logger *slog.Logger, repoFull string, number int, cause error) {
	logger.Info(headStampMessage, append([]any{"repo", repoFull, "number", number, "cause", cause}, readIDAttrs(ctx)...)...)
}

var stampPullRequestHeadChecked = headCheckedStampStart + `null` + headCheckedStampEnd

var stampPullRequestHeadFailed = headCheckedStampStart + `$3` + headCheckedStampEnd

var headCheckedStampStart = `
	update pull_request_heads set checked_at = $3, read_inputs_digest = '',
		attribution_rule = coalesce($4::integer, case when checked_at is null then ` + strconv.Itoa(attributionRuleUnidentified) + ` else attribution_rule end),
		base_sha = case when base_sha_unordered then null else base_sha end,
		base_sha_unordered = false,
		base_sha_head = coalesce(base_sha_head, head_sha),
		base_sha_ref = case when base_sha_head is null then base_ref else base_sha_ref end,
		base_sha_event_at = case when base_sha_head is null then event_at else base_sha_event_at end,
		read_failed_at = `

const headCheckedStampEnd = `,
		attribution_incomplete_by = case when attribution_complete or $6::text = '' then attribution_incomplete_by else nullif($5::text, '') end,
		attribution_incomplete_cause = case when attribution_complete or $6::text = '' then attribution_incomplete_cause else $6::text end,
		attribution_incomplete_at = case when attribution_complete or $6::text = '' then attribution_incomplete_at else $3 end
	where repo = $1 and number = $2 and unread_marks <= $7::bigint`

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
// wholeReadJudgedRule, stamped with that trigger's judgement (pull_request_heads_whole_read).
// If cause names a failed read of an incomplete row, the row takes that read's id
// (ReadIDOf), now, and cause. The writer logs that stamp (logHeadStamp). The stamp ends the
// row's read, so it clears the row's failed read (ListStalePullRequestHeads).
func MarkPullRequestHeadChecked(ctx context.Context, pool *store.Pool, repoFull string, number int, unreadMarks int64, now time.Time) error {
	return markHeadChecked(ctx, slog.Default(), pool, stampPullRequestHeadChecked, repoFull, number, now, unreadMarks, new(AttributionRuleVersion), nil)
}

func markHeadChecked(ctx context.Context, logger *slog.Logger, pool *store.Pool, stamp, repoFull string, number int, now time.Time, unreadMarks int64, rule *int, cause error, conditions ...any) error {
	args := append([]any{repoFull, number, now, rule, ReadIDOf(ctx), causeText(cause), unreadMarks}, conditions...)
	var named bool
	err := queryDiscoveryWrite(ctx, pool, stamp+"\n\treturning "+stampNamesRead, args, &named)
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

func stampRefusedWindowHead(ctx context.Context, logger *slog.Logger, pool *store.Pool, repoFull string, number int, now time.Time, unreadMarks int64, cause error) error {
	var named bool
	var notified int64
	err := queryDiscoveryWrite(ctx, pool, `
		with stamped as (`+stampPullRequestHeadChecked+`
			returning number, state, issue_key, `+stampNamesRead+` as named
		), owed as (
			insert into pull_request_link_reads (repo, number, generation, due_at)
			select lower($1), number, nextval('pull_request_link_read_generations'), clock_timestamp() + $8::interval
			from stamped where state = 'open' and issue_key is null
			on conflict (repo, number) do update set generation = excluded.generation
			returning repo
		)
		select stamped.named, (select count(pg_notify($9, '')) from owed) from stamped`,
		[]any{repoFull, number, now, AttributionRuleVersion, ReadIDOf(ctx), causeText(cause), unreadMarks, windowLinkRetryAfter,
			mergewindow.MergeWindowChannel}, &named, &notified)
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
// own URL names no row. A closed row is left as it is, since no pass reads one. A row already unread
// is marked too: a read that began before the link must not end it (UpsertPullRequestHead).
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
//
// It takes the lock of each head write first (refs.PullRequestHeadLock), each pull request in a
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
	ctx = store.WithoutBeforeCommit(ctx)
	return duty.WriteFenced(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := lockHeadLinkReadOf(ctx, tx, repo, number); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, leaveHeadUnread, repo, number)
		return err
	})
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
		update pull_request_heads h set checked_at = null, read_failed_at = null, unread_marks = nextval('pull_request_unread_marks')
		where lower(h.repo) = lower($1) and h.number = $2 and h.state in ('open', 'merged')
	`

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

func (a *Attributor) oweWindowReads(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	if len(a.mergeWindow) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, linkedReadsOwed, []string{repo}, []int64{int64(number)}, a.mergeWindow, MergeWindowRefreshChannel, mergewindow.MergeWindowChannel)
	return err
}

func queryDiscoveryWrite(ctx context.Context, pool *store.Pool, sql string, args []any, dest ...any) error {
	tx, err := duty.BeginFenced(store.WithoutBeforeCommit(ctx), pool, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := tx.QueryRow(ctx, sql, args...).Scan(dest...); err != nil {
		return err
	}
	return tx.Commit(ctx)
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
// The repository is matched as every row is keyed, without case. A closed or merged row is left as
// it is. A row already unread is marked and counted too: a read that began before the push must not
// end it (UpsertPullRequestHead).
func (a *Attributor) LeaveClosedHeadsUnread(ctx context.Context, pool *store.Pool, repository, branch, after, subject string) (int64, error) {
	merged := pushMergedNumber(subject)
	deleted := commitid.Zero(after)
	if merged == 0 && !deleted {
		return 0, nil
	}
	tag, err := duty.ExecFenced(ctx, pool, `
		update pull_request_heads set checked_at = null, read_failed_at = null, unread_marks = nextval('pull_request_unread_marks')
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
	incompleteErr        error
	inputsDigest         string
	kept                 *keptRead
	keptForID            bool
	creditableByID       bool
	historyOutcome       HistoryReadOutcome
}

var readIssueUnidentified = `with recursive subjects as (select $1::text as key), ` + refs.IssueRepoTerms + `
	select exists (select from issues i ` + refs.IssueRepoJoin + ` where i.key = $1 and not ` + anotherPullRequest("$3::bigint", "$4::bigint") + `
		and ` + issueUnidentified("$2::bigint") + `)`

func unidentifiedCredit(ctx context.Context, db store.Queryer, facts attributionFacts) (*creditBefore, error) {
	before, err := attributionBefore(ctx, db, facts.row.Repo, facts.row.Number)
	if err != nil {
		return nil, err
	}
	if before.issue == nil {
		return nil, nil
	}
	var unidentified bool
	if err := db.QueryRow(ctx, readIssueUnidentified, before.issue, facts.ids.heldID(), before.pullID, facts.ids.pullID).Scan(&unidentified); err != nil {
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

func (r headAttributionResult) history() (*commitKeys, bool) {
	keys := r.commits
	if r.messages != nil {
		keys = &commitKeys{trailers: commitTrailerKeys(r.messages), mentions: attributiontext.Keys(r.messages...)}
	}
	return keys, r.complete && (!r.named || r.rank >= rankCommitTrailer)
}

func (r headAttributionResult) incompleteRead(by string, at time.Time) EarlierRead {
	if r.complete {
		return EarlierRead{}
	}
	return EarlierRead{By: by, At: at, Cause: causeText(r.incompleteErr)}
}

var errNoHeadRepository = errors.New("the envelope names no head repository, so a fork's head cannot be told from a branch of the repository")

var errEnvelopeBodyCut = errors.New("the envelope's body was cut, so a trailer past the cut may name another issue")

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

func (a *Attributor) headAttribution(ctx context.Context, logger *slog.Logger, db store.Queryer, facts attributionFacts, headRepo string) (headAttributionResult, error) {
	attributed := headAttributionResult{
		ownHead:  headInOwnRepository(facts.Repo, headRepo),
		complete: headRepo != "",
		commits:  facts.commits,
	}
	if headRepo == "" {
		attributed.incompleteErr = errNoHeadRepository
	}
	inputs := attributionInputsFrom(facts)
	attributed.inputsDigest = readInputsDigest(inputs)
	var kept *creditBefore
	if attributed.ownHead {
		var err error
		if kept, err = unidentifiedCredit(ctx, db, facts); err != nil {
			return attributed, &StoreReadError{Err: err}
		}
	}
	candidates, err := a.resolveAttributionCandidates(ctx, db, facts.Repo, facts.URL, inputs)
	if err != nil {
		candidates = nil
		err = &StoreReadError{Err: err}
	}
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
			texts = nil
		}
		return candidate.decidingInput(facts.URL, facts.HeadRef, inputs.CitedIssues, texts)
	})
	if err == nil {
		attributed.keepUnidentified(kept)
	}
	if err == nil && attributed.ownHead && attributed.issueKey == nil {
		if attributed.creditableByID = len(candidates) > 0 || inputs.nameAnIssue(); !attributed.creditableByID {
			attributed.creditableByID, err = repositoryIDUnrecorded(ctx, db, facts.ids.heldID())
			if err != nil {
				return attributed, &StoreReadError{Err: err}
			}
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
	stored func() (*commitKeys, error)
	kept   func(keptRead) (bool, error)
}

func (a *Attributor) attributeHead(ctx context.Context, waits pageClock, logger *slog.Logger, pool *store.Pool, client *githubapp.Client, token func(context.Context) (string, error), messages *CommitMessageReads, facts attributionFacts, headRepo, pullRepo string, number int, history historyOptions) (headAttributionResult, error) {
	attributed, err := a.headAttribution(ctx, logger, pool, facts, headRepo)
	if err != nil || !attributed.commitMessagesCanDecide() || facts.commits != nil {
		return attributed, err
	}
	unrecorded, err := repositoryIDUnrecorded(ctx, pool, facts.ids.heldID())
	if err != nil {
		return headAttributionResult{source: string(sourceNone)}, &StoreReadError{Err: err}
	}
	if unrecorded {
		return attributed, nil
	}
	if history.event != nil && history.event.stored != nil {
		keys, err := history.event.stored()
		if err != nil {
			return headAttributionResult{source: string(sourceNone)}, err
		}
		if keys != nil {
			facts.commits = keys
			attributed, err = a.headAttribution(ctx, logger, pool, facts, headRepo)
			return attributed, err
		}
	}
	if history.event != nil && history.event.kept != nil {
		kept := keptRead{digest: attributed.inputsDigest, named: attributed.named, heldID: facts.ids.heldID()}
		holds, err := history.event.kept(kept)
		if err != nil {
			return headAttributionResult{source: string(sourceNone)}, err
		}
		if holds {
			attributed.kept, attributed.keptForID, attributed.creditableByID = &kept, false, false
			return attributed, nil
		}
	}
	owner, repo, err := refs.SplitGitHubRepo(pullRepo)
	if err != nil {
		return headAttributionResult{source: string(sourceNone)}, err
	}
	read, readErr := a.readHistory(ctx, waits, client, token, messages, owner, repo, number, history)
	judged, err := a.attributeWithHistory(ctx, logger, pool, facts, headRepo, pullRepo, number, attributed, read, readErr)
	judged.historyOutcome = historyOutcome(pullRepo, number, history, readErr)
	return judged, err
}

func (a *Attributor) readHistory(ctx context.Context, waits pageClock, client *githubapp.Client, token func(context.Context) (string, error), messages *CommitMessageReads, owner, repo string, number int, history historyOptions) ([]string, error) {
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
	attributed, err := a.headAttribution(ctx, logger, pool, facts, headRepo)
	attributed.messages = read
	return attributed, err
}

type headStandIn struct {
	attributor  *Attributor
	facts       attributionFacts
	headRepo    string
	repo        string
	historyRepo string
	keys        *commitKeys
	judged      headAttributionResult
}

func (s *headStandIn) judge(ctx context.Context, q store.Queryer, answers HeadAnswers, number int, baseRef, baseSHA, headSHA string) error {
	stored, err := storedHistoryKeys(ctx, q, s.repo, []int32{int32(number)}, answers)
	if err != nil {
		return err
	}
	var at pullRequestPayload
	at.Base.Ref, at.Base.SHA, at.Head.SHA = baseRef, baseSHA, headSHA
	keys := stored[number].keysFor(s.historyRepo, at)
	if keys == nil {
		return nil
	}
	facts := s.facts
	facts.commits = keys
	judged, err := s.attributor.headAttribution(ctx, silentLog, q, facts, s.headRepo)
	if err != nil {
		return err
	}
	s.keys, s.judged = keys, judged
	return nil
}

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

func headRow(repoFull, readVia string, payload pullRequestPayload, attributed headAttributionResult, checkedAt *time.Time, by string, at time.Time) PullRequestHead {
	var verifiedRepository string
	var author string
	if strings.EqualFold(payload.Base.Repo.FullName, repoFull) {
		verifiedRepository = headRepositoryOf(payload, repoFull)
		author = payload.User.Login
	}
	head := PullRequestHead{
		Repo: repoFull, Number: payload.Number, HeadSHA: payload.Head.SHA, HeadRef: payload.Head.Ref,
		VerifiedHeadRepository: verifiedRepository,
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
		incomplete:     attributed.incompleteRead(by, at),
		historyBase:    payload.Base.SHA,
		historyOutcome: attributed.historyOutcome,
	}
	head.historyKeys, head.historyDecided = attributed.history()
	return head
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
	return &headCommitKeys{head: at.sha, base: at.base, commitKeys: commitKeys{mentions: attributiontext.Keys(messages...), trailers: commitTrailerKeys(messages)}}
}

const storeCommitKeys = `
	update pull_request_heads set commit_keys_head = $3, commit_keys_base = $4, commit_keys = $5, commit_trailer_keys = $6,
		commit_keys_version = $7
	where repo = $1 and number = $2 and head_sha = $3 and base_ref = $4`

func storedCommitKeys(ctx context.Context, db store.Queryer, repoFull string, number int, head, base string) (*commitKeys, error) {
	var keys commitKeys
	err := db.QueryRow(ctx, `
		select commit_keys, commit_trailer_keys from pull_request_heads
		where lower(repo) = lower($1) and number = $2 and commit_keys_head = $3 and commit_keys_base = $4 and commit_keys_version = $5
			and head_sha = $3 and base_ref = $4 and attribution_rule = $6
			and attribution_complete and attribution_whole_read_at is not null
			and lower(attribution_history_repo) = lower($1)
			and attribution_commit_keys_head = $3
			and commit_keys = attribution_commit_keys and commit_trailer_keys = attribution_commit_trailer_keys
		order by repo limit 1`, repoFull, number, head, base, attributiontext.Version, AttributionRuleVersion).Scan(&keys.mentions, &keys.trailers)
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

func readThroughRowKey(ctx context.Context, client *githubapp.Client, payload pullRequestPayload, repoFull string, forkParent func(context.Context) (string, error)) (key, readVia, ownRepo, ownToken string, skip bool, err error) {
	base := crossRepositoryBase(payload, repoFull)
	if base == "" {
		return repoFull, "", "", "", false, nil
	}
	ctx, keyed := GitHubCall(ctx)
	defer func() { err = keyed(err) }()
	parentOfFork, err := forkParent(ctx)
	if err != nil {
		if errors.Is(err, githubapp.ErrRepositoryUnreadable) {
			return "", "", "", "", true, nil
		}
		_, limited := githubapp.AsRateLimit(err)
		return "", "", "", "", !limited, fmt.Errorf("read the parent of %s, which %s#%d may be a pull request of: %w", repoFull, base, payload.Number, err)
	}
	parent := parentRepositoryOf(payload, repoFull, parentOfFork)
	if parent == "" {
		slog.Info("dispatch delivery: a commit's pull request is of a repository neither its own nor its parent",
			"repo", repoFull, "number", payload.Number, "base_repo", base, "parent", parentOfFork)
		return "", "", "", "", true, nil
	}
	parentOwner, parentName, splitErr := refs.SplitGitHubRepo(parent)
	if splitErr != nil {
		return repoFull, "", "", "", false, nil
	}
	installed, err := installedForEvents(ctx, client, parentOwner, parentName)
	if err != nil {
		if errors.Is(err, githubapp.ErrRepositoryUnreadable) {
			return "", "", "", "", true, nil
		}
		_, limited := githubapp.AsRateLimit(err)
		return "", "", "", "", !limited, fmt.Errorf("read whether the App is installed on %s, the repository of %s#%d: %w", parent, parent, payload.Number, err)
	}
	if !installed {
		return parent, repoFull, "", "", false, nil
	}
	token, err := client.RepositoryToken(ctx, parentOwner, parentName)
	if err != nil {
		_, limited := githubapp.AsRateLimit(err)
		return "", "", "", "", !limited, fmt.Errorf("mint the installation token of %s, the repository of %s#%d: %w", parent, parent, payload.Number, err)
	}
	return repoFull, "", parent, token, false, nil
}

func mergeCommitOf(payload pullRequestPayload) string {
	if payload.MergeCommitSHA == nil {
		return ""
	}
	return *payload.MergeCommitSHA
}

func (a *Attributor) attributePayload(ctx context.Context, waits pageClock, logger *slog.Logger, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads, token func(context.Context) (string, error), writer bool, heldTo, pullRepo, historyRepo string, payload pullRequestPayload, stored *commitKeys) (headAttributionResult, error) {
	read := payloadRead(heldTo, pullRepo, historyRepo, token, payload, stored, messages == nil, writer, logger)
	attributed, err := a.attributeHead(ctx, waits, logger, pool, client, read.token, messages, read.facts, read.headRepo, read.historyRepo, payload.Number, read.history)
	return read.finished(attributed, err)
}

type payloadAttribution struct {
	facts       attributionFacts
	headRepo    string
	historyRepo string
	token       func(context.Context) (string, error)
	history     historyOptions
}

func payloadRead(heldTo, pullRepo, historyRepo string, token func(context.Context) (string, error), payload pullRequestPayload, stored *commitKeys, delivery, writer bool, logger *slog.Logger) payloadAttribution {
	read := payloadAttribution{
		facts: heldFacts(heldTo, pullRepo, payload), headRepo: heldHeadRepository(payload, heldTo, pullRepo),
		historyRepo: historyRepo, token: token,
	}
	read.facts.commits = stored
	read.history = historyOptions{head: payload.Head.SHA, base: payload.Base.SHA, fills: writer, at: payloadCommitHead(payload)}
	if strings.EqualFold(historyRepo, pullRepo) {
		read.history.via = historyReadVia(historyRepo, heldTo)
	}
	if payload.Commits != nil {
		pull := historyOf(payload)
		read.history.pull = &pull
	}
	if delivery {
		read.history.logger = logger
	}
	return read
}

func (p payloadAttribution) finished(attributed headAttributionResult, err error) (headAttributionResult, error) {
	if err == nil && p.headRepo == "" {
		attributed.complete = true
	}
	return attributed, err
}

func tokenFor(client *githubapp.Client, repoFull string) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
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
		pull:    PullRequestKey{Repo: payload.Base.Repo.FullName, Number: payload.Number},
		row:     PullRequestKey{Repo: repoFull, Number: payload.Number},
		ids:     pullIdentity{repositoryID: payload.Base.Repo.ID, pullID: payload.ID},
	}
}

func heldFacts(heldTo, pullRepo string, payload pullRequestPayload) attributionFacts {
	facts := payloadFacts(heldTo, payload)
	if !strings.EqualFold(heldTo, pullRepo) {
		facts.Title, facts.Body = "", ""
	}
	facts.ids, facts.row.Repo = heldIdentity(heldTo, pullRepo, payload), pullRepo
	return facts
}

// heldIdentity is GitHub's ids of payload's pull request as attribution holds it to heldTo. A pull
// request held to its head repository rather than its own is held by that head repository's id
// (pullIdentity.heldID), since its own is the parent's, which the fork's project does not record:
// a row of the parent's pull request read through the fork (heldTo is the row's read_via, not
// pullRepo, its key), and an answer keyed under the fork whose head is in the fork and whose base
// is another repository (crossRepositoryBase), the parent's pull request where the App is
// installed on the parent (readThroughRowKey, readOwnRepository). A head GitHub named no id of,
// or no repository at all, holds nothing. repositoryID stays the pull request's own, which a task
// binding names it by.
func heldIdentity(heldTo, pullRepo string, payload pullRequestPayload) pullIdentity {
	ids := pullIdentity{repositoryID: payload.Base.Repo.ID, pullID: payload.ID}
	if strings.EqualFold(heldTo, pullRepo) && crossRepositoryBase(payload, heldTo) == "" {
		return ids
	}
	ids.heldToHead = true
	if payload.Head.Repo != nil {
		ids.headRepositoryID = payload.Head.Repo.ID
	}
	return ids
}

func heldHeadRepository(payload pullRequestPayload, heldTo, pullRepo string) string {
	if payload.Head.Repo != nil && !strings.EqualFold(heldTo, pullRepo) {
		return heldTo
	}
	return headRepositoryOf(payload, heldTo)
}

// RefreshPullRequestHead reads one pull request through the App and writes its head row.
// A refusal to read the pull request stamps its existing row and returns any error writing the stamp.
// A writer that already holds commit messages can pass its read's memo.
func (a *Attributor) RefreshPullRequestHead(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, broker *events.Broker, messages *CommitMessageReads,
	repoFull string, number int, now time.Time,
) error {
	_, err := a.freshPullRequestHead(ctx, a.waits, messages.logger(), pool, client, broker, messages, repoFull, number, now, headReadMode{})
	return err
}

// RefreshPullRequestHeadFact refreshes the stored head and returns the observation or refusal.
func (a *Attributor) RefreshPullRequestHeadFact(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, broker *events.Broker, messages *CommitMessageReads,
	repoFull string, number int, now time.Time,
) (PullRequestHead, error) {
	read, err := a.freshPullRequestHead(ctx, a.waits, messages.logger(), pool, client, broker, messages, repoFull, number, now, headReadMode{})
	if read.refusal != nil {
		return read.head.PullRequestHead, errors.Join(read.refusal, err)
	}
	return read.head.PullRequestHead, err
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
	applied  bool
	refusal  error
}

type headReadMode struct {
	owedRead       bool
	forClose       bool
	ownPullRequest bool
}

func refusalStands(read headRead) bool {
	return read.commitReadRefused && !read.commitReadUnanswered
}

func (a *Attributor) freshPullRequestHead(
	ctx context.Context, waits pageClock, logger *slog.Logger, pool *store.Pool, client *githubapp.Client, broker *events.Broker,
	messages *CommitMessageReads, repoFull string, number int, now time.Time, mode headReadMode,
) (headRefresh, error) {
	read, stamp, err := a.readPullRequestHead(ctx, waits, logger, pool, client, messages, HeadAnswers{}, repoFull, number, now, mode.forClose, mode.forClose || mode.ownPullRequest)
	if stamp {
		refused := errors.Join(read.refusal, err)
		if !mode.owedRead && a.servesWindow(repoFull) {
			return headRefresh{refusal: read.refusal}, errors.Join(err, stampRefusedWindowHead(ctx, logger, pool, repoFull, number, now, read.head.unreadMarks, refused))
		}
		return headRefresh{refusal: read.refusal}, errors.Join(err,
			markHeadChecked(ctx, logger, pool, stampPullRequestHeadChecked, repoFull, number, now, read.head.unreadMarks, new(AttributionRuleVersion), refused))
	}
	if err != nil {
		return headRefresh{}, err
	}
	head := &read.head
	head.windowAttributionPending = !mode.owedRead && head.State == "open" && !head.AttributionComplete &&
		!refusalStands(read) && a.servesWindow(head.Repo)
	written, err := upsertPullRequestHead(store.WithoutBeforeCommit(ctx), pool, broker, *head)
	if err != nil {
		return headRefresh{}, err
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
	}, nil
}

type headRead struct {
	head                 PullRequestHead
	refusal              error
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
	marks, err := unreadMarksMade(ctx, pool)
	if err != nil {
		return headRead{}, false, err
	}
	refused := headRead{head: PullRequestHead{unreadMarks: marks}}
	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return refused, true, err
	}
	readVia, ownRepo, err := pullRequestReadVia(ctx, pool, repoFull, number)
	if err != nil {
		return headRead{}, false, err
	}
	heldTo, tokenOwner, tokenRepo := repoFull, owner, repo
	if readVia != "" {
		heldTo = readVia
		if tokenOwner, tokenRepo, err = refs.SplitGitHubRepo(readVia); err != nil {
			return refused, true, err
		}
	}
	if _, err := mintToken(ctx, client, tokenOwner, tokenRepo); err != nil {
		if RepositoryUnreadable(err) {
			refused.refusal = err
			return refused, true, nil
		}
		return headRead{}, false, fmt.Errorf("mint installation token for %s PR #%d: %w", repoFull, number, err)
	}
	token := func(ctx context.Context) (string, error) { return mintToken(ctx, client, tokenOwner, tokenRepo) }
	commitsRepo, commitsToken := repoFull, token
	var payload pullRequestPayload
	if ownRepo != "" && readVia == "" && !ownPullRequest {
		own, ownPayload, ownToken, err := a.readOwnRepository(ctx, waits, client, messages, repoFull, ownRepo, number)
		if err != nil {
			return headRead{}, false, err
		}
		if own != "" {
			payload, commitsRepo = ownPayload, own
			commitsToken = func(context.Context) (string, error) { return ownToken, nil }
		}
	}
	if commitsRepo == repoFull {
		payload, _, err = messages.pullRequest(ctx, waits, client, token, owner, repo, number, heldTo)
		if err != nil {
			if PullRequestRefused(err) {
				refused.refusal = err
				return refused, true, nil
			}
			return headRead{}, false, err
		}
	}
	attributed, err := a.attributePayload(ctx, waits, logger, pool, client, messages, commitsToken, messages == nil, heldTo, repoFull, commitsRepo, payload, nil)
	if err != nil {
		return headRead{}, false, err
	}
	var closeCommitReadErr error
	if forClose && attributed.ownHead && attributed.named && attributed.rank == rankSingleTitle {
		history := payloadRead(heldTo, repoFull, repoFull, token, payload, nil, messages == nil, messages == nil, logger).history
		var read []string
		read, closeCommitReadErr = a.readHistory(ctx, waits, client, token, messages, owner, repo, number, history)
		if limited, ok := githubapp.AsRateLimit(closeCommitReadErr); ok {
			return headRead{}, false, limited
		}
		if closeCommitReadErr == nil {
			attributed.messages = read
		}
		if closeCommitReadErr != nil {
			stored, err := storedHistoryKeys(ctx, pool, repoFull, []int32{int32(number)}, answers)
			if err != nil {
				return headRead{}, false, err
			}
			if stored[number].keysFor(commitsRepo, payload) != nil {
				closeCommitReadErr = nil
			} else {
				githubreads.NoteFailuref(ctx, "read commits before closing %s PR #%d: %w", repoFull, number, closeCommitReadErr)
			}
		}
	}
	facts, headRepo := heldFacts(heldTo, repoFull, payload), heldHeadRepository(payload, heldTo, repoFull)
	if attributed.commitReadRefused {
		stand := &headStandIn{attributor: a, facts: facts, headRepo: headRepo, repo: repoFull, historyRepo: commitsRepo}
		if err := stand.judge(ctx, pool, answers, payload.Number, payload.Base.Ref, payload.Base.SHA, payload.Head.SHA); err != nil {
			return headRead{}, false, err
		}
		if stand.keys != nil {
			stand.judged.historyOutcome = attributed.historyOutcome
			attributed, facts.commits = stand.judged, stand.keys
		}
	}
	facts.CommitMessages = attributed.messages
	head := headRow(repoFull, "", payload, attributed, &now, ReadIDOf(ctx), now)
	head.historyRepo = commitsRepo
	if head.historyKeys != nil && attributed.messages != nil {
		head.historyKeys.repo, head.historyKeys.base = commitsRepo, payload.Base.SHA
	}
	if attributed.commitReadUnanswered && (readVia == "" || head.State == "merged") {
		head.CheckedAt, head.readInputs = nil, nil
	}
	head.historyReadUnanswered = attributed.commitReadUnanswered
	head.owesRead = attributed.commitReadUnanswered && readVia != ""
	head.HeldRepositoryID = facts.ids.storedHeldID()
	head.unreadMarks = marks
	head.attributionCheck = &headAttributionCheck{
		attributor: a, facts: facts, headRepo: headRepo, readVia: readVia, commitReadRefused: attributed.commitReadRefused,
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
		headRepo:             headRepo,
		locked:               payload.Locked,
		baseArchived:         payload.Base.Repo.Archived,
		commitReadRefused:    attributed.commitReadRefused,
		commitReadUnanswered: attributed.commitReadUnanswered,
		closeCommitReadErr:   closeCommitReadErr,
	}, false, nil
}

func (a *Attributor) readOwnRepository(ctx context.Context, waits pageClock, client *githubapp.Client, messages *CommitMessageReads, repoFull, own string, number int) (string, pullRequestPayload, string, error) {
	owner, repo, err := refs.SplitGitHubRepo(own)
	if err != nil {
		return "", pullRequestPayload{}, "", nil
	}
	token, err := mintToken(ctx, client, owner, repo)
	if err != nil {
		if RepositoryUnreadable(err) || errors.Is(err, githubapp.ErrInstallationSuspended) {
			return "", pullRequestPayload{}, "", nil
		}
		return "", pullRequestPayload{}, "", fmt.Errorf("mint installation token for %s PR #%d, the pull request %s#%d is: %w", own, number, repoFull, number, err)
	}
	payload, _, err := messages.pullRequest(ctx, waits, client, func(context.Context) (string, error) { return token, nil }, owner, repo, number, own)
	if err != nil {
		if PullRequestRefused(err) {
			return "", pullRequestPayload{}, "", nil
		}
		return "", pullRequestPayload{}, "", err
	}
	if crossRepositoryBase(payload, repoFull) == "" {
		return "", pullRequestPayload{}, "", nil
	}
	return own, payload, token, nil
}

// ReadPullRequestHead reads one pull request without writing its head row. Its caller can lay the
// answer over the stored rows with HeadAnswers.Add. Refusals answer the stored row as a writer's
// stamp would leave it, and a failed history read uses the stored keys with their repository basis.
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
	return CommitPulls{Heads: []PullRequestHead{head}}, refused
}

func headForRefresh(ctx context.Context, q store.Queryer, repo string, number int, answers HeadAnswers) (PullRequestHead, bool, error) {
	var row pgx.Row
	if answers.empty() {
		row = q.QueryRow(ctx, headForRefreshWriterRead, repo, number)
	} else {
		row = q.QueryRow(ctx, headForRefreshAnsweredRead, append([]any{repo, number}, answers.args()...)...)
	}
	var head PullRequestHead
	var proof stampedProof
	var by, cause *string
	var at *time.Time
	err := row.Scan(&head.Repo, &head.Number, &head.HeadSHA, &head.HeadRef,
		&head.BaseRef, &head.State, &head.IssueKey, &head.AttributionSource, &head.EventAt, &head.MergeCommitSHA,
		&head.MergedAt, &head.AttributionComplete, &by, &cause, &at, &proof.wholeRead, &proof.historyDecided, &proof.judged)
	if errors.Is(err, pgx.ErrNoRows) {
		return PullRequestHead{}, false, nil
	}
	if err != nil {
		return PullRequestHead{}, false, fmt.Errorf("read the current pull request head a refresh would stamp: %w", err)
	}
	head.stamp, head.incomplete = &proof, earlierReadOf(by, cause, at)
	return head, true, nil
}

var headForRefreshQuery = `
	select repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, event_at,
		merge_commit_sha, merged_at, attribution_complete, attribution_incomplete_by, attribution_incomplete_cause,
		attribution_incomplete_at, ` + headProofColumns + `, attribution_complete and not ` + headProven("pull_request_heads") + `
	from pull_request_heads where repo = $1 and number = $2`

var headForRefreshWriterRead = storedHeadsWith + headForRefreshQuery

var headForRefreshAnsweredRead = "with recursive " + answeredHeadsRelation(3, "") + "\n" + headForRefreshQuery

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
// readCommitPulls asks GitHub for the rows, and StoreCommitPulls writes them.
// It answers how many rows it wrote and whether any pull request
// it saw has sha as its head (atHead). A repository the App cannot read writes nothing and comes
// back as the App's own error, which each caller logs at Info and carries on from (api/results.go's
// readThroughPullRequests): the answer about that result stands as its stored rows leave it.
//
// An attribution that fails part-way leaves the rows attributed before it written, as it always
// has, and answers its error. A write that fails stops the store and answers its error; by then
// every pull request GitHub named has been attributed, since the read comes first, so that
// failure can cost the history reads of the pull requests after the failed row, which change
// nothing stored.
//
// It reads histories in turn, under the history and GitHub deadlines on ctx
// (WithHistoryDeadline, WithGitHubDeadline).
//
// broker is the caller's own event broker, which a row this read re-attributes records its move
// through (UpsertPullRequestHead); a caller that holds none hands over nil and the move is
// written with no event.
func (a *Attributor) ReadThroughCommitPulls(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, broker *events.Broker,
	repoFull, sha string, now time.Time,
) (written int, atHead bool, err error) {
	pulls, readErr := a.readCommitPulls(ctx, pool, client, nil, true, HeadAnswers{}, repoFull, sha, now)
	written, err = StoreCommitPulls(ctx, pool, broker, pulls)
	if err == nil {
		err = readErr
	}
	return written, pulls.AtHead, err
}

// CommitPulls holds the head rows a read kept, in the order GitHub named them.
// AtHead reports whether any retained pull request has the requested commit as its head.
// OtherBase reports a listed pull request whose base differs from the repository read or is missing.
type CommitPulls struct {
	Heads     []PullRequestHead
	AtHead    bool
	OtherBase bool
}

// ReadCommitPulls reads and attributes one commit's pull requests without writing their head
// rows. messages and answers hold the caller's earlier reads, or are nil and empty respectively.
func (a *Attributor) ReadCommitPulls(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads, repoFull, sha string, now time.Time,
) (CommitPulls, error) {
	return a.ReadCommitPullsWithAnswers(ctx, pool, client, messages, HeadAnswers{}, repoFull, sha, now)
}

// ReadCommitPullsWithAnswers reuses the caller's earlier pull request head answers.
func (a *Attributor) ReadCommitPullsWithAnswers(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads, answers HeadAnswers, repoFull, sha string, now time.Time,
) (CommitPulls, error) {
	return a.readCommitPulls(ctx, pool, client, messages, false, answers, repoFull, sha, now)
}

// readCommitPulls reads and attributes the pull requests of one commit.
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
// `parent`), made only where an answer has that shape. No event of that repository reaches
// Dispatch, so the row is keyed under it, as GitHub spells it, with ReadVia naming repoFull, the
// fork whose installation reads it and the repository its attribution is held to, as a fork's own
// pull request's is, by its branch and commits alone (heldFacts); its history is read from its own
// repository (attributePayload), and its stored keys from its own row. Where the App is installed
// on the parent, the parent's own `pull_request` events keep its row, under the parent and
// attributed against it, and the read keys the answer under repoFull, but pages the history from
// the parent with the parent's installation token: the fork's pull request of the same number is
// another one. Each such answer costs one installation lookup (installedForEvents), which nothing
// caches. A rate limit on that lookup, on the parent's token, or on the read of repoFull's parent,
// answers the rows of the pull requests before it with the limit, as a failed attribution does.
// Other lookup errors leave that pull request unstored and make the
// discovery incomplete, while the read goes on. A pull request of that shape whose base is any
// other repository is another fork's: it is stored nowhere (readThroughRowKey). The read keys every
// pull request before it attributes any. Its reads wait between their tries on the Attributor's page
// clock (readGitHubPage, Attributor.WithPageWaits).
//
// Before it attributes the pull requests, the read reads their stored rows, in one statement for
// each repository they are keyed under (storedHistoryKeys). A row's keys stand in for its pull
// request's history read where storedHistory.keysFor says they do. A failure of that read, or of
// an attribution's read of the issues its candidates name, comes back as a StoreReadError.
func (a *Attributor) readCommitPulls(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads, writer bool, answers HeadAnswers, repoFull, sha string, now time.Time,
) (CommitPulls, error) {
	marks, err := unreadMarksMade(ctx, pool)
	if err != nil {
		return CommitPulls{}, err
	}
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
	var kept []pullRequestPayload
	var keys []readThroughKey
	var lookupErr, stopErr error
	for _, payload := range payloads {
		if base := payload.Base.Repo.FullName; base == "" || !strings.EqualFold(base, repoFull) {
			pulls.OtherBase = true
		}
		key, readVia, ownRepo, ownToken, skip, err := readThroughRowKey(ctx, client, payload, repoFull, forkParent)
		if err != nil && !skip {
			stopErr = err
			break
		}
		if err != nil && lookupErr == nil {
			lookupErr = err
		}
		if !skip {
			kept, keys = append(kept, payload), append(keys, readThroughKey{repo: key, readVia: readVia, ownRepo: ownRepo, ownToken: ownToken})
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
	logger := messages.logger()
	readAt := func(index int, payload pullRequestPayload) payloadAttribution {
		key := keys[index]
		historyRepo, historyToken := key.repo, tokenFor(client, repoFull)
		if key.ownRepo != "" {
			historyRepo = key.ownRepo
			historyToken = func(context.Context) (string, error) { return key.ownToken, nil }
		}
		return payloadRead(repoFull, key.repo, historyRepo, historyToken, payload, stored[key.repo][payload.Number].keysFor(historyRepo, payload),
			messages == nil, writer, logger)
	}
	var histories *sideBySideHistories
	if messages != nil {
		if _, carries := ctx.Value(callSlotsKey{}).(callSlots); carries {
			reads := make([]payloadAttribution, len(kept))
			for index, payload := range kept {
				reads[index] = readAt(index, payload)
			}
			histories = a.startHistories(ctx, pool, client, messages, kept, reads)
			defer histories.started.Wait()
		}
	}
	for index, payload := range kept {
		if payload.Head.SHA == sha {
			pulls.AtHead = true
		}
		var read payloadAttribution
		var attributed headAttributionResult
		if histories != nil {
			read = histories.reads[index]
			attributed, err = histories.attribute(index)
		} else {
			read = readAt(index, payload)
			attributed, err = a.attributeHead(ctx, a.waits, logger, pool, client, read.token, messages,
				read.facts, read.headRepo, read.historyRepo, payload.Number, read.history)
			attributed, err = read.finished(attributed, err)
		}
		if err != nil {
			return pulls, err
		}
		head := headRow(keys[index].repo, keys[index].readVia, payload, attributed, nil, ReadIDOf(ctx), now)
		head.historyRepo = read.historyRepo
		head.HeldRepositoryID, head.unreadMarks = read.facts.ids.storedHeldID(), marks
		if head.historyKeys != nil && attributed.messages != nil {
			head.historyKeys.repo, head.historyKeys.base = read.historyRepo, payload.Base.SHA
		}
		if attributed.complete {
			facts := read.facts
			facts.CommitMessages, facts.commits = attributed.messages, attributed.commits
			head.CheckedAt = &now
			head.readInputs = readInputsOf(attributed, &now, true)
			head.attributionCheck = &headAttributionCheck{attributor: a, facts: facts, headRepo: read.headRepo}
		}
		pulls.Heads = append(pulls.Heads, head)
	}
	if stopErr != nil {
		return pulls, stopErr
	}
	return pulls, lookupErr
}

type readThroughKey struct {
	repo, readVia, ownRepo, ownToken string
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

type startedHistory struct {
	done     chan struct{}
	messages []string
	err      error
}

func (a *Attributor) startHistories(ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads,
	payloads []pullRequestPayload, reads []payloadAttribution,
) *sideBySideHistories {
	s := &sideBySideHistories{
		ctx: ctx, logger: messages.logger(), attributor: a, pool: pool, payloads: payloads, reads: reads,
		first: make([]headAttributionResult, len(payloads)), errs: make([]error, len(payloads)), histories: make([]*startedHistory, len(payloads)),
	}
	for index, read := range reads {
		s.first[index], s.errs[index] = a.headAttribution(ctx, s.logger, pool, read.facts, read.headRepo)
		if s.errs[index] != nil {
			break
		}
		if !s.first[index].commitMessagesCanDecide() || read.facts.commits != nil {
			continue
		}
		unrecorded, err := repositoryIDUnrecorded(ctx, pool, read.facts.ids.heldID())
		if err != nil {
			s.errs[index] = err
			break
		}
		if unrecorded {
			continue
		}
		owner, repo, err := refs.SplitGitHubRepo(read.historyRepo)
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
			attributed, err = s.attributor.attributeWithHistory(s.ctx, s.logger, s.pool, read.facts, read.headRepo, read.historyRepo,
				s.payloads[index].Number, attributed, history.messages, history.err)
			attributed.historyOutcome = historyOutcome(read.historyRepo, s.payloads[index].Number, read.history, history.err)
		}
	}
	return read.finished(attributed, err)
}

// StoreCommitPulls is the store half of ReadThroughCommitPulls: it writes each head row pulls
// holds, in order, under the key readCommitPulls assigned (the repository it read, or the
// parent pull request's repository), on the row
// stored under another spelling of it where one is, which drops the row under that repository
// (rekeyAndDropHead). Each write records its attribution move through broker and a merge's
// branch answer with it (UpsertPullRequestHead). It stops at the first write that fails, and
// counts the rows sent before it, including any refused by their write guards.
func StoreCommitPulls(ctx context.Context, pool *store.Pool, broker *events.Broker, pulls CommitPulls) (int, error) {
	ctx = store.WithoutBeforeCommit(ctx)
	count := 0
	for _, head := range pulls.Heads {
		if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}

func mergeLearnedOnBranch(answers HeadAnswers, repoFull, branch, sha string) bool {
	c := answers.columns
	for index, merge := range c.mergeCommit {
		if merge == sha && c.baseRef[index] == branch && strings.EqualFold(c.repo[index], repoFull) {
			return true
		}
	}
	return false
}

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
	facts := attributionFacts{
		Repo: repoFull, URL: payload["url"], Title: payload["title"], Body: payload["body"],
		HeadRef: payload["head_ref"],
		pull:    PullRequestKey{Repo: repoFull, Number: number},
		row:     PullRequestKey{Repo: repoFull, Number: number},
		ids:     envelopePullIdentity(payload),
	}
	headRepo := payload["head_repo"]
	deleted := headRepo == "" && payload["head_repo_deleted"] == "true"
	read := payload["body_truncated"] != "true"
	if inputs, carried := attributiontext.ParseBodyInputs(payload["body_inputs"]); !read && carried {
		facts.body, read = &inputs, true
	}
	state, stated := envelopeHeadState(payload)
	attributed := headAttributionResult{source: string(sourceNone)}
	head, base := payload["head_sha"], payload["base_ref"]
	at := commitHead{sha: head, base: base, merged: payload["merged"] == "true", baseEvent: true}
	switch {
	case deleted:
		if attributed, err = w.attributor.headAttribution(ctx, w.log, w.pool, facts, ""); err != nil {
			return nil, markHeadNotStored(err)
		}
		attributed.complete = true
	case !read:
		if headRepo != "" && !headInOwnRepository(repoFull, headRepo) {
			attributed, err = w.attributor.headAttribution(ctx, w.log, w.pool, facts, headRepo)
			if err != nil {
				return nil, markHeadNotStored(err)
			}
		}
		attributed.incompleteErr = errEnvelopeBodyCut
	case state == "merged" && facts.ids.heldID() <= 0:
		if attributed, err = w.attributor.headAttribution(ctx, w.log, w.pool, facts, headRepo); err != nil {
			return nil, markHeadNotStored(err)
		}
	default:
		commits := headCommitRead{
			stored: func() (*commitKeys, error) { return storedCommitKeys(ctx, w.pool, repoFull, number, head, base) },
		}
		if stated {
			commits.kept = func(kept keptRead) (bool, error) {
				stored, err := readKeptHead(ctx, w.pool, repoFull, number, head, base, kept)
				return stored != nil, err
			}
		}
		history := historyOptions{head: head, fills: true, logger: w.log, bound: w.boundCommitRead, at: at, event: &commits}
		attributed, err = w.attributor.attributeHead(ctx, w.clock, w.log, w.pool, w.github,
			func(ctx context.Context) (string, error) { return mintToken(ctx, w.github, owner, repo) },
			nil, facts, headRepo, facts.Repo, number, history)
		if limited, ok := githubapp.AsRateLimit(err); ok {
			w.log.Warn("dispatch delivery: a pull request head is written without its commit messages: rate limit",
				"repo", repoFull, "number", number, "error", limited)
			attributed, err = headAttributionResult{source: string(sourceNone), commitReadRefused: true, incompleteErr: err}, nil
		}
		if err != nil {
			return nil, markHeadNotStored(err)
		}
		if attributed.commitReadRefused {
			stand := &headStandIn{attributor: w.attributor, facts: facts, headRepo: headRepo, repo: repoFull, historyRepo: repoFull}
			if err := stand.judge(ctx, w.pool, HeadAnswers{}, number, payload["base_ref"], "", payload["head_sha"]); err != nil {
				return nil, markHeadNotStored(err)
			}
			if stand.keys != nil {
				attributed, facts.commits = stand.judged, stand.keys
			}
		}
	}
	var checkedAt *time.Time
	if attributed.complete && stated && attributed.kept == nil {
		now := time.Now()
		checkedAt = &now
	}
	var check *headAttributionCheck
	if attributed.complete {
		facts.CommitMessages, facts.commits = attributed.messages, attributed.commits
		check = &headAttributionCheck{attributor: w.attributor, facts: facts, headRepo: headRepo}
	}
	before, reopened := envelopeHeadMove(payload)
	var claim string
	claimRead := state == "open" && w.attributor.readsMergeBotClaims(repoFull) && (deleted || read && headRepo != "")
	if claimRead && !deleted {
		claim = dispatchClaimKeyOf(slices.Values(facts.bodyTrailerLines()))
	}
	ids := facts.ids
	row := PullRequestHead{
		Repo: repoFull, Number: number, HeadSHA: payload["head_sha"], HeadRef: payload["head_ref"],
		VerifiedHeadRepository: headRepo,
		PullRequestAuthor:      payload["author"],
		PullRepositoryID:       ids.repositoryID, PullRequestID: ids.pullID,
		BaseRef: payload["base_ref"], State: state,
		BaseSHA:  payload["base_sha"],
		IssueKey: attributed.issueKey, AttributionSource: attributed.source, AttributionReason: attributed.reason,
		AttributionComplete: attributed.complete, Title: payload["title"], URL: payload["url"],
		EventAt: envelopeEventTime(payload["updated_at"], receivedAt(ctx)), CheckedAt: checkedAt,
		MergeCommitSHA: payload["merge_commit_sha"], MergedAt: envelopeTime(payload["merged_at"]),
		FromEvent: true, Before: before, Reopened: reopened, attributionCheck: check, keptForID: attributed.keptForID, creditableByID: attributed.creditableByID,
		windowClaimKey: claim, windowClaimRead: claimRead, windowClaimInRepo: headInOwnRepository(repoFull, headRepo),
		incomplete: attributed.incompleteRead(ReadIDOf(ctx), time.Now()),
		commitKeys: readCommitKeys(at, attributed.messages),
		readInputs: readInputsOf(attributed, checkedAt, at.baseRead), keep: attributed.kept,
	}
	row.historyKeys, row.historyDecided = attributed.history()
	if !at.baseRead {
		row.historyKeys, row.historyDecided = nil, false
	}
	written, err := upsertPullRequestHead(ctx, w.pool, w.events, row)
	if err != nil {
		return attributed.messages, err
	}
	cutOrHeadless := errors.Is(attributed.incompleteErr, errEnvelopeBodyCut) || errors.Is(attributed.incompleteErr, errNoHeadRepository)
	if written.applied && row.incomplete.By != "" && cutOrHeadless {
		logHeadStamp(ctx, w.log, repoFull, number, attributed.incompleteErr)
	}
	return attributed.messages, nil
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
	read := ctx
	release := func() {}
	if w.historyBound != nil {
		read, release = w.historyBound(ctx)
	}
	deadline, ok := ctx.Deadline()
	if !ok || w.deadlines == nil {
		return read, release
	}
	bounded, cancel := w.deadlines.WithTimeout(read, deadline.Sub(w.deadlines.Now())-headWriteReserve)
	return bounded, func() {
		cancel()
		release()
	}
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
