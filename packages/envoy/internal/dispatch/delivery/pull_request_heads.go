package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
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
type PullRequestHead struct {
	Repo                     string
	Number                   int
	HeadSHA                  string
	HeadRef                  string
	BaseRef                  string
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
	commitKeys               *headCommitKeys
	readInputs               *string
	keep                     *keptRead
}

// Record returns the persisted head facts without attribution or window service context.
func (head PullRequestHead) Record() deliverydata.HeadRecord {
	return deliverydata.HeadRecord{
		Repo: head.Repo, Number: head.Number, HeadSHA: head.HeadSHA, HeadRef: head.HeadRef,
		BaseRef: head.BaseRef, State: head.State, IssueKey: head.IssueKey,
		AttributionSource: head.AttributionSource, AttributionReason: head.AttributionReason,
		AttributionComplete: head.AttributionComplete, Title: head.Title, URL: head.URL,
		EventAt: head.EventAt, CheckedAt: head.CheckedAt, MergeCommitSHA: head.MergeCommitSHA,
		MergedAt: head.MergedAt, ReadVia: head.ReadVia, FromEvent: head.FromEvent,
		Before: head.Before, Reopened: head.Reopened,
	}
}

// PullRequestHeadFromRecord returns a head without service-only attribution or window context.
func PullRequestHeadFromRecord(head deliverydata.HeadRecord) PullRequestHead {
	return PullRequestHead{
		Repo: head.Repo, Number: head.Number, HeadSHA: head.HeadSHA, HeadRef: head.HeadRef,
		BaseRef: head.BaseRef, State: head.State, IssueKey: head.IssueKey,
		AttributionSource: head.AttributionSource, AttributionReason: head.AttributionReason,
		AttributionComplete: head.AttributionComplete, Title: head.Title, URL: head.URL,
		EventAt: head.EventAt, CheckedAt: head.CheckedAt, MergeCommitSHA: head.MergeCommitSHA,
		MergedAt: head.MergedAt, ReadVia: head.ReadVia, FromEvent: head.FromEvent,
		Before: head.Before, Reopened: head.Reopened,
	}
}

type headAttributionCheck struct {
	attributor *Attributor
	facts      attributionFacts
	headRepo   string
}

type keptRead struct {
	digest string
	named  bool
}

var standsForNoInputs = ""

// PullRequestHeadState maps GitHub's state and merge flag to a persisted head state.
// Merge wins over closed because GitHub also calls merged pull requests closed.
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

// ErrHeadNotStored marks a database failure that left a head write and its coupled effects unwritten.
// Intake redelivers such an envelope; a GitHub read refusal instead permits an incomplete head write.
var ErrHeadNotStored = errors.New("the pull request's head row was not stored")

func markHeadNotStored(err error) error {
	return fmt.Errorf("%w: %w", ErrHeadNotStored, err)
}

// UpsertPullRequestHead writes one head and its coupled effects in one transaction.
// Older events cannot replace newer facts, and no write unmerges a merged row.
// An incomplete attribution retains the stored issue and source, but remains distinguishable from a complete read.
// Equal-second conflicting events leave the head unread because GitHub timestamps cannot order them.
// A complete read rechecks attribution after acquiring the head lock, so an overtaken link answer cannot replace it.
// Kept reads take that same lock because a link change must invalidate the row after, not during, the write.
//
// Commit keys are valid only at the head, base and parser version of their read.
// A complete read's digest permits an event with the same non-commit inputs to keep its attribution.
// An event's base cannot identify a later commit-list read's base, so that read caches neither keys nor a reusable digest.
//
// The transaction ends commit-discovery holds before acquiring event-owner locks.
// Owner events, linked-read changes, lifetime bounds, former heads, and a merge's permanent branch evidence commit together.
// Attribution owners are locked before queue rows or delivery rows; delivery rows are followed only after the event write phase.
// Events publish only after commit, and a delivery's effect claim makes redelivery idempotent.
//
// Repository case variants converge on the existing spelling.
// Dropping a duplicate first transfers its lifetime and former heads and records any attribution move.
// A reopened row removes only delivery facts older than its reopen event.
// Every failure returned by this function wraps ErrHeadNotStored.
func UpsertPullRequestHead(ctx context.Context, pool *store.Pool, broker *events.Broker, head PullRequestHead) error {
	_, err := upsertPullRequestHead(ctx, pool, broker, head)
	return err
}

func upsertPullRequestHead(ctx context.Context, pool *store.Pool, broker *events.Broker, head PullRequestHead) (string, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return "", fmt.Errorf("%w: open the write of the head of %s#%d: %w", ErrHeadNotStored, head.Repo, head.Number, err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if claimed, err := claimEffect(ctx, tx, effectPullRequestHead); err != nil || !claimed {
		if err != nil {
			return "", fmt.Errorf("%w: record the delivery of the head of %s#%d: %w", ErrHeadNotStored, head.Repo, head.Number, err)
		}
		return "", nil
	}
	written, err := upsertPullRequestHeadInTx(ctx, tx, broker, head)
	if err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("%w: store the head of %s#%d: %w", ErrHeadNotStored, written.repo, head.Number, err)
	}
	for _, event := range written.moved {
		broker.Publish(event)
	}
	return written.repo, nil
}

type headWritten struct {
	repo  string
	moved []model.Event
}

func upsertPullRequestHeadInTx(ctx context.Context, tx pgx.Tx, broker *events.Broker, head PullRequestHead) (headWritten, error) {
	seedsBranch := head.seedsBranch()
	records := broker != nil && head.AttributionComplete && head.keep == nil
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
		kept, err := deliverystore.ReadKeptHead(ctx, tx, head.Repo, head.Number, head.HeadSHA, head.BaseRef, AttributionRuleVersion, head.keep.digest, head.keep.named)
		if err != nil {
			return headWritten{}, markHeadNotStored(err)
		}
		if kept != nil {
			head.IssueKey, head.AttributionSource, head.AttributionComplete, head.CheckedAt = kept.IssueKey, kept.Source, kept.Complete, kept.CheckedAt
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
			if err := deliverystore.InsertHeadForAttribution(ctx, tx, head.Record(), AttributionRuleVersion, left, before.source); err != nil {
				return headWritten{}, markHeadNotStored(err)
			}
			if left, _, err = headIssueBefore(ctx, tx, head.Repo, head.Number); err != nil {
				return headWritten{}, err
			}
		}
	}
	overtaken := false
	if check := head.attributionCheck; check != nil {
		again, err := check.attributor.headAttribution(ctx, silentLog, tx, check.facts, check.headRepo)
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
	written := headWritten{repo: head.Repo}
	if applied {
		if head.windowClaimRead {
			if err := deliverystore.StoreWindowClaim(ctx, tx, head.Record(), head.windowClaimKey, head.windowClaimInRepo, mergewindow.MergeWindowChannel); err != nil {
				return headWritten{}, markHeadNotStored(err)
			}
		}
		if keys := head.commitKeys; keys != nil {
			if err := deliverystore.StoreCommitKeys(ctx, tx, head.Repo, head.Number, keys.head, keys.base, keys.keys, keys.trailerKeys, attributiontext.Version); err != nil {
				return headWritten{}, markHeadNotStored(err)
			}
		}
		if head.keep == nil {
			inputs := head.readInputs
			if overtaken {
				inputs = nil
			}
			if err := deliverystore.StoreReadInputs(ctx, tx, head.Repo, head.Number, inputs); err != nil {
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
		if err := deliverystore.IncompleteWindowAttribution(ctx, tx, head.Repo, head.Number, windowLinkRetryAfter, mergewindow.MergeWindowChannel); err != nil {
			return headWritten{}, markHeadNotStored(err)
		}
	}
	if overtaken && applied {
		if err := head.attributionCheck.attributor.oweWindowReads(ctx, tx, head.Repo, head.Number); err != nil {
			return headWritten{}, markHeadNotStored(err)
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
		if err := deliverystore.DeleteReopenedDelivery(ctx, tx, head.Record()); err != nil {
			return headWritten{}, markHeadNotStored(err)
		}
	} else if applied && head.AttributionComplete {
		if err := deliverystore.FollowHeadIssue(ctx, tx, head.Record()); err != nil {
			return headWritten{}, markHeadNotStored(err)
		}
	}
	written.moved = append(moved, written.moved...)
	return written, nil
}

func storedHeadSpelling(ctx context.Context, tx pgx.Tx, repo string, number int) (string, error) {
	stored, err := deliverystore.StoredHeadSpelling(ctx, tx, repo, number)
	if err != nil {
		return "", fmt.Errorf("%w: read the spelling %s#%d is stored under: %w", ErrHeadNotStored, repo, number, err)
	}
	return stored, nil
}

func pullRequestReadVia(ctx context.Context, db store.Queryer, repoFull string, number int) (readVia, own string, err error) {
	return deliverystore.PullRequestReadVia(ctx, db, repoFull, number)
}

func writeHeadLifetime(ctx context.Context, tx pgx.Tx, head PullRequestHead) error {
	if err := deliverystore.WriteHeadLifetime(ctx, tx, head.Record()); err != nil {
		return markHeadNotStored(err)
	}
	return nil
}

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
// (deliverydata.AttributionSource, "none" where the pull request is now credited to nobody), and the actual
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
		deliverystore.QueueUnparkLinkedRead(batch, head.Repo, head.Number, MergeWindowRefreshChannel)
		return nil
	}); err != nil {
		return nil, err
	}
	return changes, nil
}

func headIssueBefore(ctx context.Context, tx pgx.Tx, repoFull string, number int) (*string, bool, error) {
	issue, found, err := deliverystore.HeadIssueBefore(ctx, tx, repoFull, number)
	if err != nil {
		return nil, false, fmt.Errorf("%w: read the issue of %s#%d: %w", ErrHeadNotStored, repoFull, number, err)
	}
	return issue, found, nil
}

type creditBefore struct {
	issue  *string
	source string
}

func attributionBefore(ctx context.Context, tx pgx.Tx, repoFull string, number int) (creditBefore, error) {
	before, err := deliverystore.AttributionBefore(ctx, tx, repoFull, number, AttributionEventType)
	return creditBefore{issue: before.Issue, source: before.Source}, err
}

const ownContextRollbackBound = 2 * time.Second

func rollbackOnItsOwnContext(ctx context.Context, tx pgx.Tx) {
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), ownContextRollbackBound)
	defer cancel()
	_ = tx.Rollback(rollback)
}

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
	return deliverystore.LockHeadLinkRead(ctx, tx, repo, number)
}

func upsertHeadRow(ctx context.Context, db store.Queryer, head PullRequestHead) (bool, error) {
	applied, err := deliverystore.UpsertHeadRow(ctx, db, head.Record(), AttributionRuleVersion)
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
	if err := deliverystore.RekeyAndDropHead(ctx, tx, dropped, survivingRepo, number); err != nil {
		return nil, err
	}
	return moved, nil
}

func dropMoveEvents(ctx context.Context, tx pgx.Tx, broker *events.Broker, dropped, survivingRepo string, number int, writes *string) ([]model.Event, error) {
	found, err := deliverystore.DroppedHeadCredits(ctx, tx, dropped, survivingRepo, number)
	if err != nil {
		return nil, err
	}
	left, leftFound := found[dropped]
	kept, keptFound := found[survivingRepo]
	if !leftFound || !keptFound || sameText(left.Issue, kept.Issue) {
		return nil, nil
	}
	moved := attributionMoveEvents(survivingRepo, number, kept.URL, left.Issue, kept.Issue, kept.Source,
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

// HeadAnswers holds only one read-only request's discoveries, in read order.
// Its compacted columns feed the store's single effective-head fold.
// Learned merges also supply the permanent branch evidence a writer would store.
// Its zero value has no overlay; callers discard it when the request ends.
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
	repo, headSHA, baseRef, state, headRef, mergeCommit, readVia []string
	number, attributionRule, headCode, stateCode                 []int32
	issueKey                                                     []*string
	complete, hasMerge, hasReadVia                               []bool
	eventAt, checkedAt, mergedAt                                 moments
}

// PullRequestHeadStates returns the states a head row may store.
func PullRequestHeadStates() []string { return []string{"open", "closed", "merged"} }

// Add appends a read-through's answer, including the completed part of a failed read.
// A run equal except for checked_at retains at most three answers: the first,
// the last checked answer, and a later unchecked answer when needed to preserve the rule stamp.
// This bounds the fold by distinct answers without losing equal-second conflict behavior.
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
		c.attributionRule = append(c.attributionRule, int32(AttributionRuleVersion))
		c.hasMerge = append(c.hasMerge, head.MergeCommitSHA != "")
		c.headCode = append(c.headCode, headCode)
		c.stateCode = append(c.stateCode, deliverydata.HeadStateCode(head.State))
		c.readVia = append(c.readVia, head.ReadVia)
		c.hasReadVia = append(c.hasReadVia, head.ReadVia != "")
	}
}

func (c *answerColumns) equalsButCheckedAt(place int, head PullRequestHead) bool {
	return c.repo[place] == head.Repo && c.headSHA[place] == head.HeadSHA && c.baseRef[place] == head.BaseRef &&
		c.state[place] == head.State && c.headRef[place] == head.HeadRef && c.mergeCommit[place] == head.MergeCommitSHA &&
		sameText(c.issueKey[place], head.IssueKey) && c.complete[place] == head.AttributionComplete &&
		sameMoment(c.mergedAt.at(place), head.MergedAt) &&
		sameMoment(c.eventAt.at(place), head.EventAt) && c.readVia[place] == head.ReadVia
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
	if a.empty() {
		return nil
	}
	c := a.columns
	return []any{
		c.repo, c.number, c.headSHA, c.baseRef, c.state, c.issueKey, c.complete, c.eventAt.times, c.checkedAt.times,
		c.eventAt.present, c.checkedAt.present,
		c.headRef, c.mergeCommit, c.mergedAt.times, c.mergedAt.present, c.attributionRule, c.hasMerge,
		c.headCode, c.stateCode, c.readVia, c.hasReadVia,
	}
}

// HeadsAttributedTo lists open and merged attributed or explicitly linked heads, newest learned first.
// A request's answers are laid over stored rows; a proposed basis previews repository or link edits.
// A shared-commit selector instead reads stored evidence alone in one snapshot, ordered by repository and number.
func (a *Attributor) HeadsAttributedTo(ctx context.Context, q store.Queryer, issueKey string, answers HeadAnswers, proposed *ProposedHeadBasis, sharedCommits *[2]string) ([]deliverydata.AttributedHead, error) {
	if sharedCommits != nil && (proposed != nil || !answers.empty()) {
		return nil, fmt.Errorf("read the pull request heads of %s: shared commits are read from stored rows alone, with no answers and no proposed basis", issueKey)
	}
	if proposed != nil {
		return deliverystore.HeadsAttributedTo(ctx, q, issueKey, nil, true, proposed.Repo, proposed.Links, nil)
	}
	return deliverystore.HeadsAttributedTo(ctx, q, issueKey, answers.args(), false, nil, nil, sharedCommits)
}

// ProposedHeadBasis previews a repository or link edit against stored pull request heads.
// A nil Links field keeps the issue's stored links.
type ProposedHeadBasis struct {
	Repo  *string
	Links *[]string
}

// NewestPullRequestHead selects the highest-numbered open head, otherwise the latest merged head.
// Its repository names the head commit's repository, including a parent's read-through fork.
// The caller's request-local discoveries are applied without storing them.
func NewestPullRequestHead(ctx context.Context, q store.Queryer, issueKey string, answers HeadAnswers) (deliverydata.NewestHead, bool, error) {
	return deliverystore.NewestPullRequestHead(ctx, q, issueKey, answers.args())
}

// HeadStoredAt reports whether a commit heads an open or merged pull request and whether an incomplete
// attribution leaves it credited to someone other than issueKey.
// Both answers use one effective row set, with repository names compared without case.
// Only request-local answers capable of changing this commit's answer are folded.
// A closed-unmerged head does not suppress discovery of another pull request at the same commit.
func HeadStoredAt(ctx context.Context, q store.Queryer, repoFull, sha, issueKey string, answers HeadAnswers) (stored, unattributed bool, err error) {
	return deliverystore.HeadStoredAt(ctx, q, repoFull, sha, issueKey, answers.args())
}

// PullRequestHeadBatch is how many rows the reconcile reads in one pass.
const PullRequestHeadBatch = 200

// ListStalePullRequestHeads returns unread open or merged heads, followed by a bounded rejudged population.
// Unread rows take precedence; rejudged open rows precede the merged backlog.
// Complete open rows without read digests are offered once under the current rule.
// Parent rows are excluded because their installation repository requires a separate periodic read.
// A stamped ordinary row is not offered again until an event or attribution change invalidates it,
// a later attribution rule offers it, or a complete open row lacks its read digest.
// Lost events that no branch evidence or result discovery repairs remain undetected.
// The limit bounds rows, not the GitHub requests needed to attribute each row.
func ListStalePullRequestHeads(ctx context.Context, pool *store.Pool, limit int) ([]PullRequestHead, error) {
	rows, err := deliverystore.UnreadHeads(ctx, pool, limit)
	if err != nil {
		return nil, fmt.Errorf("list the stale pull request heads: %w", err)
	}
	heads := make([]PullRequestHead, len(rows))
	for i, row := range rows {
		heads[i] = PullRequestHeadFromRecord(row)
	}
	rejudge := min(RejudgedHeadsPerPass, limit-len(heads))
	if rejudge <= 0 {
		return heads, nil
	}
	rows, err = deliverystore.RejudgedHeads(ctx, pool, AttributionRuleVersion, rejudge)
	if err != nil {
		return nil, fmt.Errorf("list the stale pull request heads: %w", err)
	}
	for _, row := range rows {
		heads = append(heads, PullRequestHeadFromRecord(row))
	}
	return heads, nil
}

// RejudgedHeadsPerPass is how many rows one reconcile pass offers under the rule-version clause
// alone (ListStalePullRequestHeads). It bounds the one-off backfill a raised
// AttributionRuleVersion starts, which nothing live waits on, so the pass's own batch stays with
// the rows a reader meets now.
const RejudgedHeadsPerPass = 50

// MarkPullRequestHeadChecked stamps checked_at on a row the reconcile read but could not
// complete — the repository unreadable, the pull request gone — so one unreadable pull request
// does not hold the batch every pass. It stamps attribution_rule with it, from the constant and
// not from a parameter, since the row the caller could not read is one the current rule has now
// been offered: that is the same bound the refresh carries, and without it a merged row credited
// to nobody whose pull request is gone would come back to the merged arm every pass for ever. It
// reads no attribution, so it leaves the row's issue and its attribution_complete as the last
// write left them (UpsertPullRequestHead).
func MarkPullRequestHeadChecked(ctx context.Context, pool *store.Pool, repoFull string, number int, now time.Time) error {
	err := deliverystore.StampHeadChecked(ctx, pool, repoFull, number, now, AttributionRuleVersion)
	if err != nil {
		return fmt.Errorf("stamp the head of %s#%d: %w", repoFull, number, err)
	}
	return nil
}

func stampRefusedWindowHead(ctx context.Context, pool *store.Pool, repoFull string, number int, now time.Time) error {
	err := deliverystore.StampRefusedWindowHead(ctx, pool, repoFull, number, now, AttributionRuleVersion, windowLinkRetryAfter, mergewindow.MergeWindowChannel)
	if err != nil {
		return fmt.Errorf("stamp the unread head of %s#%d: %w", repoFull, number, err)
	}
	return nil
}

var pullRequestLink = regexp.MustCompile(pullRequestURLPattern)

// LeaveLinkedHeadsUnread invalidates the open or merged heads named by changed issue links.
// It runs after the issue commit: taking a head-row lock under an issue-owner lock could deadlock a head writer.
// The window's durable read is instead queued inside the issue transaction by QueueLinkedReads.
func (a *Attributor) LeaveLinkedHeadsUnread(ctx context.Context, pool *store.Pool, urls []string) error {
	repos, numbers := linkedPulls(urls)
	if len(repos) == 0 {
		return nil
	}
	if err := deliverystore.LeaveHeadsUnread(store.WithoutAttempt(ctx), pool, repos, numbers); err != nil {
		return fmt.Errorf("leave the heads of %d linked pull requests unread: %w", len(repos), err)
	}
	return nil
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

// QueueLinkedReads queues configured repositories' link reads in the issue's write transaction.
// It is queued last, reads heads without locking them, and locks only the owed rows it writes.
// A configured repository owes the read even before its first head is visible.
func (a *Attributor) QueueLinkedReads(b *store.WriteBatch, urls []string) {
	if len(a.mergeWindow) == 0 {
		return
	}
	repos, numbers := linkedPulls(urls)
	if len(repos) == 0 {
		return
	}
	deliverystore.QueueLinkedReads(b, repos, numbers, a.mergeWindow, MergeWindowRefreshChannel, mergewindow.MergeWindowChannel)
}

func (a *Attributor) oweWindowReads(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	repos, numbers := []string{repo}, []int64{int64(number)}
	if err := deliverystore.LeaveHeadsUnread(ctx, tx, repos, numbers); err != nil {
		return err
	}
	if len(a.mergeWindow) == 0 {
		return nil
	}
	return deliverystore.OweLinkedReads(ctx, tx, repos, numbers, a.mergeWindow, MergeWindowRefreshChannel, mergewindow.MergeWindowChannel)
}

func (a *Attributor) leaveUnreadIfOvertaken(ctx context.Context, pool *store.Pool, read *headRead) error {
	again, err := a.headAttribution(ctx, silentLog, pool, read.facts, read.headRepo)
	if read.commitReadRefused && again.commitMessagesCanDecide() {
		again.refuseCommitRead()
	}
	held := err == nil && sameText(again.issueKey, read.head.IssueKey) && again.source == read.head.AttributionSource
	if held && read.readVia != "" {
		var readVia string
		readVia, _, err = pullRequestReadVia(ctx, pool, read.head.Repo, read.head.Number)
		held = err == nil && readVia == read.readVia
	}
	if held {
		return nil
	}
	repos, numbers := []string{read.head.Repo}, []int64{int64(read.head.Number)}
	unread := deliverystore.LeaveHeadsUnread(store.WithoutAttempt(ctx), pool, repos, numbers)
	var owed error
	if len(a.mergeWindow) != 0 {
		owed = deliverystore.OweLinkedReads(store.WithoutAttempt(ctx), pool, repos, numbers, a.mergeWindow, MergeWindowRefreshChannel, mergewindow.MergeWindowChannel)
	}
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
	changed, err := deliverystore.LeaveClosedHeadsUnread(ctx, pool, repository, merged, branch, deleted)
	if err != nil {
		return 0, fmt.Errorf("leave the open heads a push to %s of %s names unread: %w", branch, repository, err)
	}
	return changed, nil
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
	inputsDigest         string
	kept                 *keptRead
}

func (r *headAttributionResult) commitMessagesCanDecide() bool {
	return r.ownHead && !(r.named && r.rank < deliverydata.AttributionRankCommitTrailer)
}

func (r *headAttributionResult) refuseCommitRead() {
	r.issueKey, r.source, r.complete = nil, string(deliverydata.AttributionSourceNone), false
	r.commitReadRefused = true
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

func (a *Attributor) headAttribution(ctx context.Context, logger *slog.Logger, db store.Queryer, facts attributionFacts, headRepo string) (headAttributionResult, error) {
	attributed := headAttributionResult{
		ownHead:  headInOwnRepository(facts.Repo, headRepo),
		complete: headRepo != "",
	}
	inputs := attributionInputsFrom(facts)
	attributed.inputsDigest = readInputsDigest(inputs)
	candidates, err := a.resolveAttributionCandidates(ctx, db, facts.Repo, facts.URL, inputs)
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

type headCommitRead struct {
	at     commitHead
	stored func() (*commitKeys, error)
	kept   func(keptRead) (bool, error)
	bound  func(context.Context) (context.Context, context.CancelFunc)
}

func (a *Attributor) attributeHead(ctx context.Context, waits pageClock, logger *slog.Logger, pool *store.Pool, client *githubapp.Client, token func(context.Context) (string, error), messages *CommitMessageReads, read headCommitRead, facts attributionFacts, headRepo, pullRepo string, number int) (headAttributionResult, error) {
	attributed, err := a.headAttribution(ctx, logger, pool, facts, headRepo)
	if err != nil || !attributed.commitMessagesCanDecide() {
		return attributed, err
	}
	if read.stored != nil {
		keys, err := read.stored()
		if err != nil {
			return headAttributionResult{source: string(deliverydata.AttributionSourceNone)}, err
		}
		if keys != nil {
			facts.commits = keys
			attributed, err = a.headAttribution(ctx, logger, pool, facts, headRepo)
			attributed.commits = keys
			return attributed, err
		}
	}
	if read.kept != nil {
		kept := keptRead{digest: attributed.inputsDigest, named: attributed.named}
		holds, err := read.kept(kept)
		if err != nil {
			return headAttributionResult{source: string(deliverydata.AttributionSourceNone)}, err
		}
		if holds {
			attributed.kept = &kept
			return attributed, nil
		}
	}
	owner, repo, err := refs.SplitGitHubRepo(pullRepo)
	if err != nil {
		return headAttributionResult{source: string(deliverydata.AttributionSourceNone)}, err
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
			return headAttributionResult{source: string(deliverydata.AttributionSourceNone)}, limited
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
	return PullRequestHead{
		Repo: repoFull, Number: payload.Number, HeadSHA: payload.Head.SHA, HeadRef: payload.Head.Ref,
		BaseRef: payload.Base.Ref, State: PullRequestHeadState(payload.State, payload.Merged || payload.MergedAt != nil),
		IssueKey: attributed.issueKey, AttributionSource: attributed.source, AttributionReason: attributed.reason,
		AttributionComplete: attributed.complete, Title: payload.Title, URL: payload.HTMLURL,
		ReadVia: readVia,
		EventAt: payload.UpdatedAt, CheckedAt: checkedAt, MergeCommitSHA: mergeCommitOf(payload),
		MergedAt: payload.MergedAt, commitKeys: readCommitKeys(payloadCommitHead(payload), attributed.messages),
		readInputs: readInputsOf(attributed, checkedAt, true),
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

func storedCommitKeys(ctx context.Context, db store.Queryer, repoFull string, number int, head, base string) (*commitKeys, error) {
	keys, err := deliverystore.StoredCommitKeys(ctx, db, repoFull, number, head, base, attributiontext.Version)
	if err != nil || keys == nil {
		return nil, err
	}
	return &commitKeys{keys: keys.Keys, trailerKeys: keys.TrailerKeys}, nil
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

func (a *Attributor) attributePayload(ctx context.Context, waits pageClock, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads, token, heldTo, pullRepo, commitsRepo string, payload pullRequestPayload) (headAttributionResult, error) {
	headRepo := heldHeadRepository(payload, heldTo, pullRepo)
	attributed, err := a.attributeHead(ctx, waits, slog.Default(), pool, client, func(context.Context) (string, error) { return token, nil },
		messages, headCommitRead{at: payloadCommitHead(payload)}, heldFacts(heldTo, pullRepo, payload), headRepo, commitsRepo, payload.Number)
	if err == nil && headRepo == "" {
		attributed.complete = true
	}
	return attributed, err
}

func payloadFacts(repoFull string, payload pullRequestPayload) attributionFacts {
	return attributionFacts{
		Repo: repoFull, URL: payload.HTMLURL, Title: payload.Title, Body: payload.Body,
		HeadRef: payload.Head.Ref,
	}
}

func heldFacts(heldTo, pullRepo string, payload pullRequestPayload) attributionFacts {
	facts := payloadFacts(heldTo, payload)
	if !strings.EqualFold(heldTo, pullRepo) {
		facts.Title, facts.Body = "", ""
	}
	return facts
}

func heldHeadRepository(payload pullRequestPayload, heldTo, pullRepo string) string {
	if payload.Head.Repo != nil && !strings.EqualFold(heldTo, pullRepo) {
		return heldTo
	}
	return headRepositoryOf(payload, heldTo)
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
// rule, so the next pass reads it again (ListStalePullRequestHeads), as the intake leaves an
// envelope's row it could not complete; the refresh returns nil, since attributeHead noted the
// failure on the pass's attempt, and the merge window gets only its delayed link read for such an
// open row (freshPullRequestHead). A commit list GitHub refuses for good (a status that is no
// outage, a page past commitPageLimit, a page that does not decode, a repository the App cannot
// read) stamps the row under the current rule, and that write, being incomplete, leaves the issue
// the row holds standing, so the row is not read again at every pass; a later write that leaves
// it unread (UpsertPullRequestHead), an event or a link change, has it read again.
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
	read, err := a.freshPullRequestHead(ctx, a.waits, pool, client, broker, nil, repoFull, number, now, headReadMode{forClose: true})
	return read.head, read.answered, err
}

func (a *Attributor) servesWindow(repo string) bool {
	return slices.ContainsFunc(a.mergeWindow, func(configured string) bool { return strings.EqualFold(configured, repo) })
}

func (a *Attributor) refreshPullRequestHead(
	ctx context.Context, waits pageClock, pool *store.Pool, client *githubapp.Client, broker *events.Broker,
	repoFull string, number int, now time.Time, owedRead bool,
) (attributed bool, err error) {
	read, err := a.freshPullRequestHead(ctx, waits, pool, client, broker, nil, repoFull, number, now, headReadMode{owedRead: owedRead, ownPullRequest: owedRead})
	return read.answered && read.head.AttributionComplete, err
}

type headRefresh struct {
	head     FreshHead
	answered bool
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
	ctx context.Context, waits pageClock, pool *store.Pool, client *githubapp.Client, broker *events.Broker,
	messages *CommitMessageReads, repoFull string, number int, now time.Time, mode headReadMode,
) (headRefresh, error) {
	read, stamp, err := a.readPullRequestHead(ctx, waits, pool, client, messages, repoFull, number, now, mode.forClose, mode.forClose || mode.ownPullRequest)
	if stamp {
		if !mode.owedRead && a.servesWindow(repoFull) {
			return headRefresh{refusal: read.refusal}, errors.Join(err, stampRefusedWindowHead(ctx, pool, repoFull, number, now))
		}
		return headRefresh{refusal: read.refusal}, errors.Join(err, MarkPullRequestHeadChecked(ctx, pool, repoFull, number, now))
	}
	if err != nil {
		return headRefresh{}, err
	}
	head := &read.head
	head.windowAttributionPending = !mode.owedRead && head.State == "open" && !head.AttributionComplete &&
		!refusalStands(read) && a.servesWindow(head.Repo)
	if err := UpsertPullRequestHead(store.WithoutAttempt(ctx), pool, broker, *head); err != nil {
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
	readVia              string
	commitReadRefused    bool
	commitReadUnanswered bool
	closeCommitReadErr   error
	locked               bool
	baseArchived         bool
}

func (a *Attributor) readPullRequestHead(
	ctx context.Context, waits pageClock, pool *store.Pool, client *githubapp.Client,
	messages *CommitMessageReads, repoFull string, number int, now time.Time, forClose, ownPullRequest bool,
) (headRead, bool, error) {
	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return headRead{}, true, err
	}
	readVia, ownRepo, err := pullRequestReadVia(ctx, pool, repoFull, number)
	if err != nil {
		return headRead{}, false, err
	}
	heldTo, tokenOwner, tokenRepo := repoFull, owner, repo
	if readVia != "" {
		heldTo = readVia
		if tokenOwner, tokenRepo, err = refs.SplitGitHubRepo(readVia); err != nil {
			return headRead{}, true, err
		}
	}
	token, err := client.RepositoryToken(ctx, tokenOwner, tokenRepo)
	if err != nil {
		if RepositoryUnreadable(err) {
			return headRead{refusal: err}, true, nil
		}
		return headRead{}, false, fmt.Errorf("mint installation token for %s PR #%d: %w", repoFull, number, err)
	}
	commitsRepo, commitsToken := repoFull, token
	var payload pullRequestPayload
	if ownRepo != "" && readVia == "" && !ownPullRequest {
		own, ownPayload, ownToken, err := a.readOwnRepository(ctx, waits, client, repoFull, ownRepo, number)
		if err != nil {
			return headRead{}, false, err
		}
		if own != "" {
			payload, commitsRepo, commitsToken = ownPayload, own, ownToken
		}
	}
	if commitsRepo == repoFull {
		if payload, err = fetchPullRequestPayload(ctx, waits, client, token, owner, repo, number); err != nil {
			if errors.Is(err, ErrPullRequestNotFound) || RepositoryUnreadable(err) {
				return headRead{refusal: err}, true, nil
			}
			return headRead{}, false, err
		}
	}
	attributed, err := a.attributePayload(ctx, waits, pool, client, messages, commitsToken, heldTo, repoFull, commitsRepo, payload)
	if err != nil {
		return headRead{}, false, err
	}
	var closeCommitReadErr error
	if forClose && attributed.ownHead && attributed.named && attributed.rank == deliverydata.AttributionRankSingleTitle {
		_, closeCommitReadErr = messages.read(ctx, waits, client, func() (string, error) { return token, nil }, owner, repo, number)
		if limited, ok := githubapp.AsRateLimit(closeCommitReadErr); ok {
			return headRead{}, false, limited
		}
		if closeCommitReadErr != nil {
			githubreads.NoteFailuref(ctx, "read commits before closing %s PR #%d: %w", repoFull, number, closeCommitReadErr)
		}
	}
	checkedAt := &now
	if attributed.commitReadUnanswered && readVia == "" {
		checkedAt = nil
	}
	facts := heldFacts(heldTo, repoFull, payload)
	facts.CommitMessages = attributed.messages
	head := headRow(repoFull, "", payload, attributed, checkedAt)
	if head.State == "open" && a.readsMergeBotClaims(repoFull) {
		head.windowClaimRead = true
		if payload.Head.Repo != nil {
			head.windowClaimKey = dispatchClaimKey(payload.Body)
		}
		head.windowClaimInRepo = headInOwnRepository(repoFull, headRepositoryOf(payload, repoFull))
	}
	return headRead{
		head:                 head,
		facts:                facts,
		headRepo:             heldHeadRepository(payload, heldTo, repoFull),
		readVia:              readVia,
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
	read, stamp, err := a.readPullRequestHead(ctx, a.waits, pool, client, messages, repoFull, number, now, false, false)
	if !stamp {
		if err != nil {
			return CommitPulls{}, err
		}
		return CommitPulls{Heads: []PullRequestHead{read.head}}, nil
	}
	head, found, readErr := headForRefresh(ctx, pool, repoFull, number, answers)
	if readErr != nil || !found {
		return CommitPulls{}, errors.Join(err, readErr)
	}
	head.CheckedAt = &now
	return CommitPulls{Heads: []PullRequestHead{head}, stamped: true}, err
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
	pulls, readErr := a.ReadCommitPulls(ctx, pool, client, nil, repoFull, sha, now)
	written, err = StoreCommitPulls(ctx, pool, broker, pulls)
	if err == nil {
		err = readErr
	}
	return written, pulls.AtHead, err
}

// CommitPulls is what one read of GitHub found for one commit (Attributor.ReadCommitPulls): the
// head row each pull request GitHub named would be written as, in the order GitHub named them,
// whether any pull request it keeps has the commit as its head (AtHead; see readThroughRowKey),
// and whether GitHub named any pull request whose base repository is missing or differs from the
// repository read (OtherBase), even if it keeps no row for that pull request. A writer's read
// stores the rows (StoreCommitPulls). A read-only caller's read passes them to the rest of its own
// request (HeadAnswers.Add), whose reads of the results path lay them on the stored rows
// (Branches.ApplyCommitOnBranch among them), so both reads answer alike.
type CommitPulls struct {
	Heads     []PullRequestHead
	AtHead    bool
	OtherBase bool
	stamped   bool
}

// ReadCommitPulls is the read half of ReadThroughCommitPulls, and writes nothing: it asks GitHub
// for the pull requests of one commit (`GET /repos/{o}/{r}/commits/{sha}/pulls`) and answers the
// head row each one would be written as. An attribution that fails answers the rows attributed
// before it with its error, so a writer's read still stores those.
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
// keyed under it as it is given, but a parent's pull request of a repository the App is installed
// on nowhere. GitHub lists, for a fork's commit, the parent's pull request whose head is that
// commit: its head lives in repoFull and its base is the repository GitHub names as repoFull's
// parent (parentRepositoryOf), which one read of repoFull answers (GET /repos/{o}/{r}, its
// `parent`), made only where an answer has that shape. No event of that repository reaches
// Dispatch, so the row is keyed under it, as GitHub spells it, with ReadVia naming repoFull, the
// fork whose installation reads it and the repository its attribution is held to, as a fork's own
// pull request's is, by its branch and commits alone (heldFacts); its commit messages are read
// from its own repository (attributePayload). Where the App is installed on the parent, the
// parent's own `pull_request` events keep its row, under the parent and attributed against it,
// and the read-through keys the answer under repoFull as before, but pages the pull request's
// commits from the parent with the parent's installation token (readThroughRowKey): the fork's pull
// request of the same number is another one. Each such answer costs one installation lookup
// (installedForEvents), which nothing caches. A rate limit on that lookup, on the parent's token, or
// on the read of repoFull's parent, answers the rows attributed before it with the limit, as a
// failed attribution does. Other lookup errors leave that pull request unstored and make the
// discovery incomplete, while the read goes on. A pull request of that shape whose base is any
// other repository is another fork's: it is stored nowhere
// (readThroughRowKey). Its reads wait between their tries on the Attributor's page clock
// (readGitHubPage, Attributor.WithPageWaits): the results routes, its callers, pass none.
//
// messages is the results read's memo of the commit-message reads its attributions make, which a
// read's commit-pulls reads share, side by side and in turn, so one read pages one pull request's
// commits once (CommitMessageReads); the record-time read-through passes nil.
func (a *Attributor) ReadCommitPulls(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads, repoFull, sha string, now time.Time,
) (CommitPulls, error) {
	owner, repo, token, err := repositoryRead(ctx, client, repoFull)
	if err != nil {
		return CommitPulls{}, err
	}
	payloads, err := fetchCommitPullPayloads(ctx, a.waits, client, owner, repo, sha)
	if err != nil {
		return CommitPulls{}, err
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
		key, readVia, ownRepo, ownToken, skip, err := readThroughRowKey(ctx, client, payload, repoFull, forkParent)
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
		commitsRepo, commitsToken := key, token
		if ownRepo != "" {
			commitsRepo, commitsToken = ownRepo, ownToken
		}
		attributed, err := a.attributePayload(ctx, a.waits, pool, client, messages, commitsToken, repoFull, key, commitsRepo, payload)
		if err != nil {
			return pulls, err
		}
		head := headRow(key, readVia, payload, attributed, nil)
		if attributed.complete {
			facts := heldFacts(repoFull, key, payload)
			facts.CommitMessages = attributed.messages
			head.CheckedAt = &now
			head.readInputs = readInputsOf(attributed, &now, true)
			head.attributionCheck = &headAttributionCheck{attributor: a, facts: facts, headRepo: heldHeadRepository(payload, repoFull, key)}
		}
		pulls.Heads = append(pulls.Heads, head)
	}
	return pulls, parentLookupErr
}

// StoreCommitPulls is the store half of ReadThroughCommitPulls: it writes each head row pulls
// holds, in order, under the key its read gave it (ReadCommitPulls: the repository the read was
// asked under, as it is given, or a parent's pull request's own), on the row
// stored under another spelling of it where one is, which drops the row under that repository
// (rekeyAndDropHead). Each write records its attribution move through broker and a merge's
// branch answer with it (UpsertPullRequestHead). It answers how many rows it wrote, and stops at
// the first write that fails.
func StoreCommitPulls(ctx context.Context, pool *store.Pool, broker *events.Broker, pulls CommitPulls) (int, error) {
	ctx = store.WithoutAttempt(ctx)
	written := 0
	for _, head := range pulls.Heads {
		if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
			return written, err
		}
		written++
	}
	return written, nil
}

func mergeLearnedOnBranch(answers HeadAnswers, repoFull, branch, sha string) bool {
	for _, head := range answers.merges {
		if strings.EqualFold(head.Repo, repoFull) && head.BaseRef == branch && head.MergeCommitSHA == sha {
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
	}
	headRepo := payload["head_repo"]
	deleted := headRepo == "" && payload["head_repo_deleted"] == "true"
	read := payload["body_truncated"] != "true"
	if inputs, carried := attributiontext.ParseBodyInputs(payload["body_inputs"]); !read && carried {
		facts.body, read = &inputs, true
	}
	state, stated := envelopeHeadState(payload)
	attributed := headAttributionResult{source: string(deliverydata.AttributionSourceNone)}
	head, base := payload["head_sha"], payload["base_ref"]
	at := commitHead{sha: head, base: base, merged: payload["merged"] == "true", baseEvent: true}
	switch {
	case deleted:
		if attributed, err = w.attributor.headAttribution(ctx, w.log, w.pool, facts, ""); err != nil {
			return nil, markHeadNotStored(err)
		}
		attributed.complete = true
	case !read:
		attributed.complete = headRepo != "" && !headInOwnRepository(repoFull, headRepo)
	default:
		commits := headCommitRead{
			at:     at,
			stored: func() (*commitKeys, error) { return storedCommitKeys(ctx, w.pool, repoFull, number, head, base) },
			bound:  w.boundCommitRead,
		}
		if stated {
			commits.kept = func(kept keptRead) (bool, error) {
				stored, err := deliverystore.ReadKeptHead(ctx, w.pool, repoFull, number, head, base, AttributionRuleVersion, kept.digest, kept.named)
				return stored != nil, err
			}
		}
		attributed, err = w.attributor.attributeHead(ctx, w.clock, w.log, w.pool, w.github,
			func(ctx context.Context) (string, error) { return w.github.RepositoryToken(ctx, owner, repo) }, nil,
			commits, facts, headRepo, facts.Repo, number)
		if limited, ok := githubapp.AsRateLimit(err); ok {
			w.log.Warn("dispatch delivery: a pull request head is written without its commit messages: rate limit",
				"repo", repoFull, "number", number, "error", limited)
			attributed, err = headAttributionResult{source: string(deliverydata.AttributionSourceNone)}, nil
		}
		if err != nil {
			return nil, markHeadNotStored(err)
		}
	}
	var checkedAt *time.Time
	if attributed.complete && stated && attributed.kept == nil {
		now := time.Now()
		checkedAt = &now
	}
	var check *headAttributionCheck
	if attributed.complete && attributed.kept == nil {
		facts.CommitMessages, facts.commits = attributed.messages, attributed.commits
		check = &headAttributionCheck{attributor: w.attributor, facts: facts, headRepo: headRepo}
	}
	before, reopened := envelopeHeadMove(payload)
	var claim string
	claimRead := state == "open" && w.attributor.readsMergeBotClaims(repoFull) && (deleted || read && headRepo != "")
	if claimRead && !deleted {
		claim = dispatchClaimKeyOf(slices.Values(facts.bodyTrailerLines()))
	}
	return attributed.messages, UpsertPullRequestHead(ctx, w.pool, w.events, PullRequestHead{
		Repo: repoFull, Number: number, HeadSHA: payload["head_sha"], HeadRef: payload["head_ref"],
		BaseRef: payload["base_ref"], State: state,
		IssueKey: attributed.issueKey, AttributionSource: attributed.source, AttributionReason: attributed.reason,
		AttributionComplete: attributed.complete, Title: payload["title"], URL: payload["url"],
		EventAt: envelopeEventTime(payload["updated_at"], receivedAt(ctx)), CheckedAt: checkedAt,
		MergeCommitSHA: payload["merge_commit_sha"], MergedAt: envelopeTime(payload["merged_at"]),
		FromEvent: true, Before: before, Reopened: reopened, attributionCheck: check,
		windowClaimKey: claim, windowClaimRead: claimRead, windowClaimInRepo: headInOwnRepository(repoFull, headRepo),
		commitKeys: readCommitKeys(at, attributed.messages),
		readInputs: readInputsOf(attributed, checkedAt, at.baseRead), keep: attributed.kept,
	})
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
