package mergebot

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

var errLandingWaits = errors.New("the landing waits for the next step")

// landStaging lands s only while it heads the repository's chain: only the first unmerged group
// stands in GitHub's queue.
func (b *Bot) landStaging(ctx context.Context, s Staging) (bool, error) {
	store, reads, writes, err := b.queueSurfaces()
	if err != nil {
		return false, err
	}
	_, err = b.QueueLease(ctx, func(ctx context.Context) error {
		chain, _, err := b.Stagings.InFlightStagings(ctx, s.Repo)
		if err != nil {
			return err
		}
		head, found := chainHead(chain)
		if !found || head.ID != s.ID {
			return nil
		}
		return b.landUnderLease(ctx, store, reads, writes, head)
	})
	return false, err
}

// chainHead is the first staging of chain that is not a discarded follower waiting out its run: a
// discarded landing still removes its own entries, so it heads the chain until it ends.
func chainHead(chain []Staging) (Staging, bool) {
	for _, s := range chain {
		if s.DiscardedAt.IsZero() || s.Verdict != "" {
			return s, true
		}
	}
	return Staging{}, false
}

// aheadMergedAsTested is whether follower s may go on once its group ahead ended: that group ended
// landed, and main, as the window read it after that end, has the group ahead's tested tree. A group
// ahead that merged another tree discards s (discarded), which the next selection rebuilds on the
// actual main; a group ahead that ended any other way leaves s to the next DiscardFollowers.
func (b *Bot) aheadMergedAsTested(ctx context.Context, s Staging) (merged, discarded bool, err error) {
	ahead, found, err := b.Stagings.Staging(ctx, s.Repo, s.Ahead)
	if err != nil || !found || ahead.EndedAt.IsZero() || !ahead.DiscardedAt.IsZero() ||
		(ahead.Verdict != StagingPassed && ahead.Verdict != StagingLands) {
		return false, false, err
	}
	seen, found := b.latest[s.Repo]
	if !found || seen.snapshot.BaseSHA == "" || seen.snapshot.BaseSHA == ahead.BaseSHA || !seen.evaluation.PassAt.After(ahead.EndedAt) {
		return false, false, nil
	}
	if b.TreeGitHub == nil {
		return false, false, errors.New("the merge bot has no tree read to compare main with the group ahead")
	}
	tree, err := b.TreeGitHub.CommitTree(ctx, s.Repo, seen.snapshot.BaseSHA)
	if err != nil || tree == ahead.Tree {
		return err == nil, false, err
	}
	discarded, err = b.Stagings.DiscardFollower(ctx, s.Repo, s.ID, fmt.Sprintf("the group ahead, staging %s, merged tree %s at %s, not its tested tree %s", ahead.ID, tree, seen.snapshot.BaseSHA, ahead.Tree))
	return false, discarded, err
}

func (b *Bot) landUnderLease(ctx context.Context, store QueueStore, reads QueueReads, writes QueueWrites, s Staging) error {
	mode := b.Modes.Of(s.Repo)
	if !finishesLanding(mode) && mode != ModeStage {
		return nil
	}
	failure, err := store.LandingFailure(ctx, s.Repo, s.ID)
	if err != nil {
		return err
	}
	if failure != "" {
		return b.rollbackLanding(ctx, store, reads, writes, s, failure)
	}
	if mode == ModeStage {
		return b.failLanding(ctx, store, reads, writes, s, "land mode changed to stage")
	}
	actions, err := store.QueueActions(ctx, s.Repo, s.ID)
	if err != nil {
		return err
	}
	queue, err := reads.QueueSnapshot(ctx, s.Repo)
	if err != nil {
		return err
	}
	if queue, err = b.removeForeignEntries(ctx, store, reads, writes, s.Repo, queue); err != nil {
		return err
	}
	if mode == ModeDrain {
		return b.drainLanding(ctx, store, reads, writes, s, actions, queue)
	}
	if s.Ahead != uuid.Nil && len(actions) == 0 {
		if merged, _, err := b.aheadMergedAsTested(ctx, s); err != nil || !merged {
			return err
		}
	}
	confirmed := 0
	for _, member := range s.Members {
		if a, ok := queueAction(actions, member, "enqueue"); ok && !a.ConfirmedAt.IsZero() {
			confirmed++
		}
	}
	if confirmed == len(s.Members) {
		allMerged := true
		for _, member := range s.Members {
			_, head, _, closed, merged, err := reads.QueuePull(ctx, s.Repo, member.Number)
			if err != nil {
				return err
			}
			if head != member.Head {
				return b.failLandingFor(ctx, store, reads, writes, s, member, "a queued head changed")
			}
			if merged {
				// The merge is the entry's removal; the timeline names it once (settleGoneEntry).
				action, _ := queueAction(actions, member, "enqueue")
				action, identified, err := identifyEntry(ctx, store, queue, member, action)
				if err != nil {
					return err
				}
				if _, present := ownedEntry(queue, action); identified && !present {
					dequeue, attempted := queueAction(actions, member, "dequeue")
					if err := b.settleGoneEntry(ctx, store, reads, s, member, actions, action, dequeue, attempted); err != nil {
						return err
					}
				}
				continue
			}
			allMerged = false
			if closed {
				return b.failLandingFor(ctx, store, reads, writes, s, member, "a queued pull request closed")
			}
			action, _ := queueAction(actions, member, "enqueue")
			action, identified, err := identifyEntry(ctx, store, queue, member, action)
			if err != nil {
				return err
			}
			if identified {
				if _, present := ownedEntry(queue, action); present {
					continue
				}
				removal, err := reads.EntryRemoval(ctx, s.Repo, member.Number, action.EnqueuedAt)
				if err != nil {
					return b.failLanding(ctx, store, reads, writes, s, "queue timeline cannot be read in full")
				}
				if removal.State == "none" {
					// GitHub has the entry between the queue and the merge; read again next pass.
					return nil
				}
				if removal.State == "removed" && strings.EqualFold(removal.Event.Reason, "merged") {
					continue
				}
			}
			// GitHub can report the removal before the pull request reads as merged.
			_, _, _, _, mergedNow, err := reads.QueuePull(ctx, s.Repo, member.Number)
			if err != nil {
				return err
			}
			if mergedNow {
				continue
			}
			return b.failLanding(ctx, store, reads, writes, s, "a confirmed queue entry left the queue without merging")
		}
		if allMerged {
			_, err := store.FinishLanding(ctx, s.Repo, s.ID)
			return err
		}
		return nil
	}
	if len(queue) > len(s.Members) {
		return b.failLanding(ctx, store, reads, writes, s, "queue has an unexpected entry")
	}
	for i, entry := range queue {
		if entry.Position != i+1 || entry.Number != s.Members[i].Number || entry.Head != s.Members[i].Head {
			return b.failLanding(ctx, store, reads, writes, s, "queue order or head changed")
		}
	}
	// An inactive member's head check may be retired without being posted. Check the member
	// first, or waiting for all head checks would leave this landing in flight forever.
	for _, member := range s.Members {
		_, head, _, closed, merged, err := reads.QueuePull(ctx, s.Repo, member.Number)
		if err != nil {
			return err
		}
		if closed || merged || head != member.Head {
			return b.failLandingFor(ctx, store, reads, writes, s, member, "member head or state changed")
		}
	}
	ready, retired, err := store.HeadChecksState(ctx, s.Repo, s.ID)
	if err != nil {
		return err
	}
	if retired {
		return b.failLanding(ctx, store, reads, writes, s, "a member's head check retired before posting")
	}
	if !ready {
		return nil
	}
	seen, found := b.latest[s.Repo]
	if !found || seen.evaluation.InputFingerprint == "" {
		return nil
	}
	input, err := b.Stagings.StagingWindowInput(ctx, s.Repo)
	if err != nil || input != seen.evaluation.InputFingerprint {
		return err
	}
	// Read every member before the first new entry, even on a resumed landing.
	for i, member := range s.Members {
		_, head, base, closed, merged, err := reads.QueuePull(ctx, s.Repo, member.Number)
		if err != nil {
			return err
		}
		if closed || merged || head != member.Head || base != seen.snapshot.DefaultBranch {
			return b.failLandingFor(ctx, store, reads, writes, s, member, "member head, state or base changed")
		}
		if err := b.landingMemberReady(ctx, s, seen, member, i < len(queue)); err != nil {
			if errors.Is(err, errLandingWaits) {
				return err
			}
			return b.failLandingFor(ctx, store, reads, writes, s, member, err.Error())
		}
	}
	for i, member := range s.Members {
		action, exists := queueAction(actions, member, "enqueue")
		if exists && action.Failure != "" {
			return b.failLanding(ctx, store, reads, writes, s, action.Failure)
		}
		if exists {
			action, identified, err := identifyEntry(ctx, store, queue, member, action)
			if err != nil {
				return err
			}
			if !identified {
				// An enqueue whose answer was lost and whose entry no read can adopt is never sent again.
				return b.failLanding(ctx, store, reads, writes, s, "an unanswered queue entry is not the merge bot's")
			}
			if i >= len(queue) || !sameEntry(queue[i], action) {
				return b.failLanding(ctx, store, reads, writes, s, "a confirmed queue entry disappeared")
			}
			continue
		}
		if i < len(queue) {
			return b.failLanding(ctx, store, reads, writes, s, "queue entry has no journal intent")
		}
		action.ID, err = store.IntendQueueAction(ctx, s.Repo, s.ID, member.Number, member.Head, "enqueue")
		if err != nil {
			return err
		}
		// Facts can change while GitHub handles the preceding member.
		input, err = b.Stagings.StagingWindowInput(ctx, s.Repo)
		if err != nil || input != seen.evaluation.InputFingerprint {
			return err
		}
		if err := b.landingMemberReady(ctx, s, seen, member, false); err != nil {
			if errors.Is(err, errLandingWaits) {
				return err
			}
			return b.failLandingFor(ctx, store, reads, writes, s, member, err.Error())
		}
		node, head, base, closed, merged, err := reads.QueuePull(ctx, s.Repo, member.Number)
		if err != nil {
			return err
		}
		if head != member.Head || base != seen.snapshot.DefaultBranch || closed || merged {
			return b.failLandingFor(ctx, store, reads, writes, s, member, "member changed before queue entry")
		}
		entry, err := writes.Enqueue(githubrate.WithCaller(ctx, GitHubCaller), s.Repo, node, member.Head, strconv.FormatInt(action.ID, 10))
		if err != nil {
			var refusal *QueueRefusal
			if !errors.As(err, &refusal) {
				return err
			}
			if err := store.RefuseQueueAction(ctx, action.ID, refusal.Error()); err != nil {
				return err
			}
			return b.failLanding(ctx, store, reads, writes, s, refusal.Error())
		}
		entry.Number = member.Number
		if err := store.ConfirmQueueAction(ctx, action.ID, queueReceipt(entry)); err != nil {
			return err
		}
		if entry.Position != i+1 {
			return b.failLanding(ctx, store, reads, writes, s, "GitHub accepted an unexpected queue position")
		}
		entry.ByApp = true
		queue = append(queue, entry)
	}
	return nil
}

func (b *Bot) landingMemberReady(ctx context.Context, s Staging, seen evaluated, member Member, alreadyQueued bool) error {
	idx := slices.IndexFunc(seen.snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == member.Number })
	if idx < 0 {
		return fmt.Errorf("member #%d is absent from the latest window read", member.Number)
	}
	pr := seen.snapshot.PullRequests[idx]
	if pr.Head != member.Head || pr.ChecksHead != member.Head {
		return fmt.Errorf("member #%d head or checks changed", member.Number)
	}
	admission, found := memberAdmission(seen.evaluation, member.Number, member.Head)
	if !found {
		return fmt.Errorf("member #%d has no current window admission", member.Number)
	}
	if alreadyQueued && admission.Kind == mergewindow.Queued {
		admission.Kind = mergewindow.Free
		pr.Queued = false
	}
	// An order lifts only the window's hold, so a member the window does not hold reads none. An
	// unread order is no fact against the member: the landing waits for the next step.
	if admission.Kind == mergewindow.Held {
		var err error
		if admission, err = b.personOrderAdmission(ctx, s.Repo, seen, admission); err != nil {
			return fmt.Errorf("member #%d person order is unreadable: %w: %w", member.Number, errLandingWaits, err)
		}
	}
	if !Ready(pr, admission, IssueResults{Read: true}, seen.snapshot.RequiredChecks, seen.snapshot.DefaultBranch, seen.snapshot.ApprovalCheck).Ready {
		return fmt.Errorf("member #%d is not ready", member.Number)
	}
	results, err := b.readIssue(ctx, s.Repo, pr, member.Head, mergewindow.BaseHeads(seen.snapshot)[pr.BaseRef], seen.snapshot.RequiredChecks)
	if err != nil {
		return fmt.Errorf("member #%d issue facts are unreadable: %w", member.Number, err)
	}
	if r := Ready(pr, admission, results, seen.snapshot.RequiredChecks, seen.snapshot.DefaultBranch, seen.snapshot.ApprovalCheck); !r.Ready {
		return fmt.Errorf("member #%d is not ready: %s", member.Number, r.Reason)
	}
	return nil
}

func queueAction(actions []QueueAction, member Member, operation string) (QueueAction, bool) {
	for _, action := range actions {
		if action.Number == member.Number && action.Head == member.Head && action.Action == operation {
			return action, true
		}
	}
	return QueueAction{}, false
}

// queueReceipt is the journal's receipt of a queue write or adoption: the entry's place and GitHub's
// identity of it (QueueAction.Entry and EnqueuedAt read it back).
func queueReceipt(entry QueueEntry) string {
	receipt, _ := json.Marshal(struct {
		Position   int    `json:"position"`
		Entry      string `json:"entry"`
		EnqueuedAt string `json:"enqueued_at"`
	}{entry.Position, entry.ID, entry.EnqueuedAt.UTC().Format(time.RFC3339Nano)})
	return string(receipt)
}

func (b *Bot) failLanding(ctx context.Context, store QueueStore, reads QueueReads, writes QueueWrites, s Staging, reason string) error {
	if err := store.FailLanding(ctx, s.Repo, s.ID, reason); err != nil {
		return err
	}
	b.log().Warn("dispatch: merge bot: landing failed; removing its queue entries", "repo", s.Repo, "staging", s.ID, "reason", reason)
	return b.rollbackLanding(ctx, store, reads, writes, s, reason)
}

func (b *Bot) failLandingFor(ctx context.Context, store QueueStore, reads QueueReads, writes QueueWrites, s Staging, member Member, reason string) error {
	_, run := stagingPushPosition(s.Pushes)
	left := stagingLeft(s, member, LeftNotReady, run, reason)
	if left.IssueKey == "" {
		left.IssueKey = b.issueKeyOf(s.Repo, member.Number)
	}
	if err := store.RecordLandingDeparture(ctx, left); err != nil {
		return err
	}
	return b.failLanding(ctx, store, reads, writes, s, reason)
}

const drainReason = "drain: the merge bot enters nothing new, and its entries leave the queue from the tail"

// drainLanding is drain's handling of s, a landing in flight (spec "The handover"): the bot enters
// nothing new and fails nothing, so s's checks stay posted and GitHub may still merge its head, and
// it removes s's entries from the tail, one per queue read. queue is the read after the foreign
// sweep, and an entry is s's only by the identity its enqueue holds (ownedEntry). Once no entry of
// s is queued, s ends: as landed when every member merged, else discarded.
func (b *Bot) drainLanding(ctx context.Context, store QueueStore, reads QueueReads, writes QueueWrites, s Staging, actions []QueueAction, queue []QueueEntry) error {
	for i := len(s.Members) - 1; i >= 0; i-- {
		member := s.Members[i]
		enqueue, entered := queueAction(actions, member, "enqueue")
		if !entered || enqueue.Failure != "" {
			continue
		}
		enqueue, identified, err := identifyEntry(ctx, store, queue, member, enqueue)
		if err != nil {
			return err
		}
		if !identified {
			continue
		}
		dequeue, attempted := queueAction(actions, member, "dequeue")
		if _, present := ownedEntry(queue, enqueue); !present {
			if err := b.settleGoneEntry(ctx, store, reads, s, member, actions, enqueue, dequeue, attempted); err != nil {
				return err
			}
			continue
		}
		if attempted {
			if dequeue.Failure != "" {
				return fmt.Errorf("drain: GitHub refused the removal of #%d: %s", member.Number, dequeue.Failure)
			}
			if !dequeue.ConfirmedAt.IsZero() {
				// GitHub answered that it removed this entry; wait for a read that shows it.
				return nil
			}
		} else {
			id, err := store.IntendDrainDequeue(ctx, s.Repo, s.ID, member.Number, member.Head)
			if err != nil {
				return err
			}
			dequeue.ID = id
		}
		return b.removeOwnEntry(ctx, store, reads, writes, s, member, enqueue, dequeue)
	}
	for _, member := range s.Members {
		_, _, _, _, merged, err := reads.QueuePull(ctx, s.Repo, member.Number)
		if err != nil {
			return err
		}
		if !merged {
			_, err := store.DiscardStaging(ctx, s.Repo, s.ID, drainReason)
			return err
		}
	}
	if finished, err := store.FinishLanding(ctx, s.Repo, s.ID); err != nil || finished {
		return err
	}
	_, err := store.DiscardStaging(ctx, s.Repo, s.ID, drainReason)
	return err
}

// rollbackLanding removes s's own entries from the tail, each by the identity its enqueue holds,
// and ends s once none is queued. Any other entry of a member's pull request is not s's: in land
// and drain the foreign sweep removes it, and in stage, where the roles still enter the queue, it
// stays.
func (b *Bot) rollbackLanding(ctx context.Context, store QueueStore, reads QueueReads, writes QueueWrites, s Staging, reason string) error {
	actions, err := store.QueueActions(ctx, s.Repo, s.ID)
	if err != nil {
		return err
	}
	queue, err := reads.QueueSnapshot(ctx, s.Repo)
	if err != nil {
		return err
	}
	for i := len(s.Members) - 1; i >= 0; i-- {
		member := s.Members[i]
		enqueue, entered := queueAction(actions, member, "enqueue")
		if !entered || enqueue.Failure != "" {
			continue
		}
		enqueue, identified, err := identifyEntry(ctx, store, queue, member, enqueue)
		if err != nil {
			return err
		}
		if !identified {
			continue
		}
		dequeue, attempted := queueAction(actions, member, "dequeue")
		if _, present := ownedEntry(queue, enqueue); !present {
			if err := b.settleGoneEntry(ctx, store, reads, s, member, actions, enqueue, dequeue, attempted); err != nil {
				return err
			}
			continue
		}
		if attempted && dequeue.Failure != "" {
			return fmt.Errorf("dequeue was refused: %s", dequeue.Failure)
		}
		if attempted && !dequeue.ConfirmedAt.IsZero() {
			// GitHub answered that it removed this entry; wait for a read that shows it.
			return nil
		}
		if !attempted {
			if dequeue.ID, err = store.IntendQueueAction(ctx, s.Repo, s.ID, member.Number, member.Head, "dequeue"); err != nil {
				return err
			}
		}
		if err := b.removeOwnEntry(ctx, store, reads, writes, s, member, enqueue, dequeue); err != nil {
			return err
		}
		if queue, err = reads.QueueSnapshot(ctx, s.Repo); err != nil {
			return err
		}
	}
	_, err = store.DiscardStaging(ctx, s.Repo, s.ID, reason)
	return err
}

// ownedEntry is the entry of queue that enqueue's answer named (sameEntry).
func ownedEntry(queue []QueueEntry, enqueue QueueAction) (QueueEntry, bool) {
	for _, entry := range queue {
		if sameEntry(entry, enqueue) {
			return entry, true
		}
	}
	return QueueEntry{}, false
}

// sameEntry is whether entry is the one enqueue's answer named: the same GitHub entry id and the
// same enqueuedAt. A re-entry of the same pull request, even at the same head or with a reused id,
// is another entry.
func sameEntry(entry QueueEntry, enqueue QueueAction) bool {
	return enqueue.Entry != "" && entry.ID == enqueue.Entry && entry.EnqueuedAt.Equal(enqueue.EnqueuedAt)
}

// identifyEntry is enqueue with the identity of its entry: the one its answer named, or, for an
// enqueue whose answer was lost or names no entry, an entry of queue the bot adopts for it, recorded
// in the journal. The bot adopts an entry of the member's pull request at its head only where the
// App entered it and GitHub enqueued it no earlier than the intent less queueClockSkew, the one
// clock comparison left; identified is false where queue holds no such entry, which is then no
// entry of the bot's.
func identifyEntry(ctx context.Context, store QueueStore, queue []QueueEntry, member Member, enqueue QueueAction) (QueueAction, bool, error) {
	if enqueue.Entry != "" {
		return enqueue, true, nil
	}
	index := slices.IndexFunc(queue, func(e QueueEntry) bool {
		return e.Number == member.Number && e.Head == member.Head && e.ByApp && !e.EnqueuedAt.Before(enqueue.IntendedAt.Add(-queueClockSkew))
	})
	if index < 0 {
		return enqueue, false, nil
	}
	entry := queue[index]
	if err := store.AdoptQueueEntry(ctx, enqueue.ID, queueReceipt(entry), entry.EnqueuedAt); err != nil {
		return enqueue, false, err
	}
	if enqueue.ConfirmedAt.IsZero() {
		enqueue.ConfirmedAt = entry.EnqueuedAt
	}
	enqueue.Entry, enqueue.EnqueuedAt = entry.ID, entry.EnqueuedAt
	return enqueue, true, nil
}

// removeOwnEntry sends dequeue, journalled before, for the member whose own entry the last read
// holds. GitHub's mutation removes whatever entry the pull request has and names it: the bot's
// entry confirms dequeue; another entry was a re-entry of someone else's, which the removal took out
// instead, so it is journalled as a foreign removal and the bot's own entry is settled as gone.
func (b *Bot) removeOwnEntry(ctx context.Context, store QueueStore, reads QueueReads, writes QueueWrites, s Staging, member Member, enqueue, dequeue QueueAction) error {
	node, head, _, _, _, err := reads.QueuePull(ctx, s.Repo, member.Number)
	if err != nil {
		return err
	}
	if head != member.Head {
		return errors.New("a queued head changed")
	}
	removed, err := writes.Dequeue(githubrate.WithCaller(ctx, GitHubCaller), s.Repo, node, member.Head, strconv.FormatInt(dequeue.ID, 10))
	if err != nil {
		var refusal *QueueRefusal
		if errors.As(err, &refusal) {
			if recordErr := store.RefuseQueueAction(ctx, dequeue.ID, refusal.Error()); recordErr != nil {
				return recordErr
			}
		}
		return err
	}
	if sameEntry(removed, enqueue) {
		return store.ConfirmQueueAction(ctx, dequeue.ID, queueReceipt(removed))
	}
	issue := b.issueKeyOf(s.Repo, member.Number)
	id, err := store.IntendForeignDequeue(ctx, s.Repo, member.Number, member.Head, issue)
	if err != nil {
		return err
	}
	if err := store.ConfirmForeignDequeue(ctx, id, queueReceipt(removed)); err != nil {
		return err
	}
	b.log().Warn("dispatch: merge bot: a removal took out another entry of a member's pull request",
		"repo", s.Repo, "staging", s.ID, "number", member.Number, "head", member.Head, "entry", removed.ID, "issue", issue)
	return b.settleEntryRemoval(ctx, store, reads, s, member, enqueue, dequeue, true)
}

// settleGoneEntry settles the member's own entry, which the last read no longer holds. A removal
// GitHub answered, or one already journalled, needs no read; otherwise the timeline names who
// removed it (settleEntryRemoval).
func (b *Bot) settleGoneEntry(ctx context.Context, store QueueStore, reads QueueReads, s Staging, member Member, actions []QueueAction, enqueue, dequeue QueueAction, attempted bool) error {
	if attempted && !dequeue.ConfirmedAt.IsZero() {
		return nil
	}
	if _, journalled := queueAction(actions, member, "removed"); journalled {
		return nil
	}
	return b.settleEntryRemoval(ctx, store, reads, s, member, enqueue, dequeue, attempted)
}

// unattributedRemoval is the reason the journal gives a removal the timeline names no remover for.
const unattributedRemoval = "unattributed"

// settleEntryRemoval journals who removed the member's own entry, as GitHub's timeline names it
// (EntryRemoval): a merge is journalled as removed with reason merged, the row the writer check
// matches GitHub's removal to, and confirms a dequeue pending for it as observed merged; the App's
// removal confirms a dequeue pending for it; and any other removal is journalled as removed with
// its actor and reason. Three
// facts stay apart: the bot asked for a removal, the entry left, and who removed it. A timeline
// that names no removal of this entry, or cannot be read in full, is logged and journalled as
// unattributed, which confirms nothing, tells no issue and matches no event of GitHub's. Neither
// holds the caller.
func (b *Bot) settleEntryRemoval(ctx context.Context, store QueueStore, reads QueueReads, s Staging, member Member, enqueue, dequeue QueueAction, attempted bool) error {
	pending := attempted && dequeue.ConfirmedAt.IsZero()
	removal, err := reads.EntryRemoval(ctx, s.Repo, member.Number, enqueue.EnqueuedAt)
	if err != nil || removal.State != "removed" {
		b.log().Warn("dispatch: merge bot: a queue entry left with no removal its timeline names", "repo", s.Repo, "staging", s.ID, "number", member.Number, "head", member.Head, "timeline", removal.State, "error", err)
		_, err := store.RecordObservedRemoval(ctx, s.Repo, s.ID, member.Number, member.Head, unattributedRemoval, "unknown", time.Now().UTC())
		return err
	}
	event := removal.Event
	switch {
	case strings.EqualFold(event.Reason, "merged"):
		// First: a merge's removal can name the App as its actor.
		if pending {
			if err := store.ConfirmQueueAction(ctx, dequeue.ID, `{"observed":"merged"}`); err != nil {
				return err
			}
		}
		_, err := store.RecordObservedRemoval(ctx, s.Repo, s.ID, member.Number, member.Head, event.Reason, cmp.Or(event.Actor, "unknown"), event.At)
		return err
	case removal.ByApp && pending:
		receipt, err := json.Marshal(map[string]string{"observed": "removed", "entry": enqueue.Entry})
		if err != nil {
			return err
		}
		return store.ConfirmQueueActionAt(ctx, dequeue.ID, string(receipt), event.At)
	}
	actor := cmp.Or(event.Actor, "unknown")
	if _, err := store.RecordObservedRemoval(ctx, s.Repo, s.ID, member.Number, member.Head, cmp.Or(event.Reason, "unknown"), actor, event.At); err != nil {
		return err
	}
	b.log().Warn("dispatch: merge bot: another actor removed a queue entry of a landing",
		"repo", s.Repo, "staging", s.ID, "number", member.Number, "head", member.Head, "actor", actor, "reason", event.Reason)
	return nil
}

// queueClockSkew covers GitHub's event clock lagging Dispatch's database clock: an entry GitHub
// enqueued for an intent is stamped no earlier than the intent less this.
const queueClockSkew = time.Minute
