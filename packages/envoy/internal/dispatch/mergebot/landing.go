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

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

var errLandingWaits = errors.New("the landing waits for the next step")

func (b *Bot) landStaging(ctx context.Context, s Staging) (bool, error) {
	store, reads, writes, err := b.queueSurfaces()
	if err != nil {
		return false, err
	}
	_, err = b.QueueLease(ctx, func(ctx context.Context) error {
		current, _, found, err := b.Stagings.InFlightStaging(ctx, s.Repo)
		if err != nil || !found || current.ID != s.ID {
			return err
		}
		return b.landUnderLease(ctx, store, reads, writes, current)
	})
	return false, err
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
				continue
			}
			allMerged = false
			if closed {
				return b.failLandingFor(ctx, store, reads, writes, s, member, "a queued pull request closed")
			}
			index := slices.IndexFunc(queue, func(entry QueueEntry) bool { return entry.Number == member.Number })
			if index >= 0 {
				if queue[index].Head != member.Head {
					return b.failLandingFor(ctx, store, reads, writes, s, member, "a queued head changed")
				}
				continue
			}
			action, _ := queueAction(actions, member, "enqueue")
			state, _, err := reads.QueueHistory(ctx, s.Repo, member.Number, historySince(action.IntendedAt))
			if err != nil {
				return b.failLanding(ctx, store, reads, writes, s, "queue timeline cannot be read in full")
			}
			if state == "added" {
				// GitHub has the entry between the queue and the merge; read again next pass.
				return nil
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
		if exists && !action.ConfirmedAt.IsZero() {
			if i >= len(queue) {
				return b.failLanding(ctx, store, reads, writes, s, "a confirmed queue entry disappeared")
			}
			continue
		}
		if exists {
			state, at, err := reads.QueueHistory(ctx, s.Repo, member.Number, historySince(action.IntendedAt))
			if err != nil {
				return b.failLanding(ctx, store, reads, writes, s, "queue timeline cannot be read in full")
			}
			switch state {
			case "added":
				if i >= len(queue) {
					return b.failLanding(ctx, store, reads, writes, s, "accepted entry is no longer queued")
				}
				if err := store.ConfirmQueueActionAt(ctx, action.ID, queueReceipt(i+1), at); err != nil {
					return err
				}
				continue
			case "removed":
				if i < len(queue) || at.IsZero() {
					return b.failLanding(ctx, store, reads, writes, s, "removed queue entry was re-entered or lacks its event time")
				}
				if err := store.ConfirmQueueActionAt(ctx, action.ID, `{"observed":"timeline"}`, at); err != nil {
					return err
				}
				return b.failLanding(ctx, store, reads, writes, s, "an accepted queue entry was removed")
			case "none":
				if i < len(queue) {
					return b.failLanding(ctx, store, reads, writes, s, "queue entry has no attributable timeline event")
				}
			default:
				return b.failLanding(ctx, store, reads, writes, s, "queue timeline is removed or ambiguous")
			}
		} else {
			if i < len(queue) {
				return b.failLanding(ctx, store, reads, writes, s, "queue entry has no journal intent")
			}
			action.ID, err = store.IntendQueueAction(ctx, s.Repo, s.ID, member.Number, member.Head, "enqueue")
			if err != nil {
				return err
			}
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
		// An entry whose change list cannot be read waits for the next step: no queue write takes
		// an access its read did not decide.
		workflows, err := b.membersChangeWorkflows(ctx, s.Repo, []Member{member})
		if err != nil {
			return err
		}
		position, err := writes.Enqueue(githubrate.WithCaller(ctx, GitHubCaller), s.Repo, node, member.Head, strconv.FormatInt(action.ID, 10), workflows)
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
		if err := store.ConfirmQueueAction(ctx, action.ID, queueReceipt(position)); err != nil {
			return err
		}
		if position != i+1 {
			return b.failLanding(ctx, store, reads, writes, s, "GitHub accepted an unexpected queue position")
		}
		queue = append(queue, QueueEntry{Number: member.Number, Head: member.Head, Position: position})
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

func queueReceipt(position int) string {
	return `{"position":` + strconv.Itoa(position) + `}`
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
// it removes s's entries from the tail, one per queue read. A removal is confirmed only from a read
// that shows the entry gone (settleGoneDequeue), and the next entry waits for that read; until
// then the entry still counts as the bot's, so the foreign sweep keeps it. queue is the read after
// that sweep. Once no entry of s is queued, s ends: as landed when every member merged, else
// discarded.
func (b *Bot) drainLanding(ctx context.Context, store QueueStore, reads QueueReads, writes QueueWrites, s Staging, actions []QueueAction, queue []QueueEntry) error {
	for i := len(s.Members) - 1; i >= 0; i-- {
		member := s.Members[i]
		enqueue, entered := queueAction(actions, member, "enqueue")
		if !entered || enqueue.Failure != "" {
			continue
		}
		index := slices.IndexFunc(queue, func(e QueueEntry) bool { return e.Number == member.Number && e.Head == member.Head })
		dequeue, attempted := queueAction(actions, member, "dequeue")
		if index < 0 {
			if _, journalled := queueAction(actions, member, "removed"); journalled {
				continue
			}
			if attempted && dequeue.ConfirmedAt.IsZero() {
				if err := b.settleGoneDequeue(ctx, store, reads, s, member, dequeue); err != nil {
					return err
				}
			} else if !attempted && !enqueue.ConfirmedAt.IsZero() {
				if _, err := observeQueueRemoval(ctx, store, reads, s, member, enqueue); err != nil {
					return err
				}
			}
			continue
		}
		added := false
		if enqueue.ConfirmedAt.IsZero() {
			// An entry whose enqueue answer was lost: the timeline proves it the bot's.
			state, at, err := reads.QueueHistory(ctx, s.Repo, member.Number, historySince(enqueue.IntendedAt))
			if err != nil || state != "added" {
				return errors.New("drain cannot attribute an unconfirmed queue entry")
			}
			if err := store.ConfirmQueueActionAt(ctx, enqueue.ID, queueReceipt(queue[index].Position), at); err != nil {
				return err
			}
			added = true
		}
		if attempted {
			if dequeue.Failure != "" {
				return fmt.Errorf("drain: GitHub refused the removal of #%d: %s", member.Number, dequeue.Failure)
			}
			// No read shows the last removal done. Send it again only where GitHub's timeline holds
			// no removal since the intent, a request that never arrived; else wait for the read.
			state, _, err := reads.QueueRemovalHistory(ctx, s.Repo, member.Number, historySince(dequeue.IntendedAt))
			if err != nil || state != "none" {
				return err
			}
		} else {
			if !added {
				reentered, err := journalReentry(ctx, store, reads, s, member, enqueue)
				if err != nil || reentered {
					return err
				}
			}
			id, err := store.IntendDrainDequeue(ctx, s.Repo, s.ID, member.Number, member.Head)
			if err != nil {
				return err
			}
			dequeue.ID = id
		}
		node, head, _, _, _, err := reads.QueuePull(ctx, s.Repo, member.Number)
		if err != nil {
			return err
		}
		if head != member.Head {
			return errors.New("drain: a queued head changed")
		}
		if _, err := writes.Dequeue(githubrate.WithCaller(ctx, GitHubCaller), s.Repo, node, member.Head, strconv.FormatInt(dequeue.ID, 10)); err != nil {
			var refusal *QueueRefusal
			if errors.As(err, &refusal) {
				if recordErr := store.RefuseQueueAction(ctx, dequeue.ID, refusal.Error()); recordErr != nil {
					return recordErr
				}
			}
			return err
		}
		return nil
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
		index := slices.IndexFunc(queue, func(e QueueEntry) bool { return e.Number == member.Number })
		enqueue, exists := queueAction(actions, member, "enqueue")
		dequeue, attempted := queueAction(actions, member, "dequeue")
		if index < 0 {
			if _, journalled := queueAction(actions, member, "removed"); journalled {
				continue
			}
			if attempted && dequeue.ConfirmedAt.IsZero() {
				if err := b.settleGoneDequeue(ctx, store, reads, s, member, dequeue); err != nil {
					return err
				}
			} else if exists && !enqueue.ConfirmedAt.IsZero() && !attempted {
				observed, err := observeQueueRemoval(ctx, store, reads, s, member, enqueue)
				if err != nil {
					return err
				}
				if !observed {
					b.log().Warn("dispatch: merge bot: confirmed queue entry left with no readable removal", "repo", s.Repo, "number", member.Number, "head", member.Head)
				}
			}
			continue
		}
		entry := queue[index]
		if entry.Head != member.Head || !exists {
			return errors.New("cannot attribute a queue entry during rollback")
		}
		added := false
		if enqueue.ConfirmedAt.IsZero() {
			state, at, err := reads.QueueHistory(ctx, s.Repo, member.Number, historySince(enqueue.IntendedAt))
			if err != nil || state != "added" {
				return errors.New("cannot attribute an unconfirmed queue entry")
			}
			if err := store.ConfirmQueueActionAt(ctx, enqueue.ID, queueReceipt(entry.Position), at); err != nil {
				return err
			}
			added = true
		}
		if attempted && !dequeue.ConfirmedAt.IsZero() {
			return errors.New("a confirmed removal is queued again")
		}
		if attempted && dequeue.Failure != "" {
			return fmt.Errorf("dequeue was refused: %s", dequeue.Failure)
		}
		if attempted {
			state, _, err := reads.QueueRemovalHistory(ctx, s.Repo, member.Number, historySince(dequeue.IntendedAt))
			if err != nil || state != "none" {
				return errors.New("pending dequeue history is ambiguous")
			}
		} else {
			if !added {
				if _, err := journalReentry(ctx, store, reads, s, member, enqueue); err != nil {
					return err
				}
			}
			dequeue.ID, err = store.IntendQueueAction(ctx, s.Repo, s.ID, member.Number, member.Head, "dequeue")
			if err != nil {
				return err
			}
		}
		node, head, _, _, _, err := reads.QueuePull(ctx, s.Repo, member.Number)
		if err != nil {
			return err
		}
		if head != member.Head {
			return errors.New("head changed during rollback")
		}
		position, err := writes.Dequeue(githubrate.WithCaller(ctx, GitHubCaller), s.Repo, node, member.Head, strconv.FormatInt(dequeue.ID, 10))
		if err != nil {
			var refusal *QueueRefusal
			if errors.As(err, &refusal) {
				if recordErr := store.RefuseQueueAction(ctx, dequeue.ID, refusal.Error()); recordErr != nil {
					return recordErr
				}
			}
			return err
		}
		if err := store.ConfirmQueueAction(ctx, dequeue.ID, queueReceipt(position)); err != nil {
			return err
		}
		if position != entry.Position {
			return errors.New("dequeue returned an unexpected position")
		}
		queue, err = reads.QueueSnapshot(ctx, s.Repo)
		if err != nil {
			return err
		}
	}
	_, err = store.DiscardStaging(ctx, s.Repo, s.ID, reason)
	return err
}

// journalReentry reads member's queue timeline from its confirmed enqueue before the bot removes the
// queued entry. Where that timeline no longer reads added, someone removed the bot's entry and
// entered it again: their removal is journalled (observeQueueRemoval), so the bot's later read of
// its own removal does not meet two removals it cannot tell apart, and the queued entry counts as
// foreign.
func journalReentry(ctx context.Context, store QueueStore, reads QueueReads, s Staging, member Member, enqueue QueueAction) (bool, error) {
	state, _, err := reads.QueueHistory(ctx, s.Repo, member.Number, historySince(enqueue.IntendedAt))
	if err != nil || state == "added" {
		return false, err
	}
	_, err = observeQueueRemoval(ctx, store, reads, s, member, enqueue)
	return true, err
}

// queueClockSkew covers GitHub's event clock lagging Dispatch's database clock,
// so an event for an intent is never filtered out as earlier than the intent.
const queueClockSkew = time.Minute

func historySince(intended time.Time) time.Time {
	return intended.Add(-queueClockSkew)
}

// settleGoneDequeue settles the unconfirmed dequeue of a member the queue no longer holds from
// GitHub's own state, since the rollback wants the entry out of the queue, whoever took it out:
// the App's removal after the intent confirms it; a merge (GitHub can merge the entry while the
// dequeue is refused or its answer is lost) confirms it as observed merged; and one removal by
// anyone else after the intent is journalled as removed, with the actor GitHub's timeline names
// or unknown, and a warning. Such a removal confirms the dequeue as observed only when GitHub made
// it; a manual one leaves the dequeue unconfirmed, so the writer check still sees a removal the
// bot did not make. A timeline that shows no removal, or more than one, settles nothing.
func (b *Bot) settleGoneDequeue(ctx context.Context, store QueueStore, reads QueueReads, s Staging, member Member, dequeue QueueAction) error {
	state, at, err := reads.QueueRemovalHistory(ctx, s.Repo, member.Number, historySince(dequeue.IntendedAt))
	if err != nil {
		return err
	}
	if state == "removed" {
		return store.ConfirmQueueActionAt(ctx, dequeue.ID, queueReceipt(0), at)
	}
	_, _, _, _, merged, err := reads.QueuePull(ctx, s.Repo, member.Number)
	if err != nil {
		return err
	}
	if merged {
		return store.ConfirmQueueAction(ctx, dequeue.ID, `{"observed":"merged"}`)
	}
	event, found, err := reads.QueueRemovalObservation(ctx, s.Repo, member.Number, historySince(dequeue.IntendedAt))
	if err != nil {
		return err
	}
	if !found {
		return errors.New("cannot prove a pending dequeue completed")
	}
	actor := cmp.Or(event.Actor, "unknown")
	recorded, err := store.RecordObservedRemoval(ctx, s.Repo, s.ID, member.Number, member.Head, event.Reason, actor, event.At)
	if err != nil {
		return err
	}
	if !recorded {
		return errors.New("observed removal has no confirmed enqueue")
	}
	b.log().Warn("dispatch: merge bot: another actor removed a queue entry the rollback was dequeuing",
		"repo", s.Repo, "staging", s.ID, "number", member.Number, "head", member.Head, "actor", actor, "reason", event.Reason)
	if strings.EqualFold(event.Reason, "manual") {
		return nil
	}
	receipt, err := json.Marshal(map[string]string{"observed": "removed", "reason": event.Reason})
	if err != nil {
		return err
	}
	return store.ConfirmQueueActionAt(ctx, dequeue.ID, string(receipt), event.At)
}

// observeQueueRemoval journals the removal of member's confirmed entry that GitHub's timeline names
// once the queue no longer holds it. A manual removal is journalled as a removed row with the actor
// the timeline names, so the enqueue it ends no longer counts as the bot's: an entry of the same
// pull request at the same head that anyone enters later is foreign (R7).
func observeQueueRemoval(ctx context.Context, store QueueStore, reads QueueReads, s Staging, member Member, enqueue QueueAction) (bool, error) {
	event, found, err := reads.QueueRemovalObservation(ctx, s.Repo, member.Number, historySince(enqueue.IntendedAt))
	if err != nil || !found {
		return false, err
	}
	if strings.EqualFold(event.Reason, "manual") {
		actor := cmp.Or(event.Actor, "unknown")
		if _, err := store.RecordObservedRemoval(ctx, s.Repo, s.ID, member.Number, member.Head, event.Reason, actor, event.At); err != nil {
			return false, err
		}
		return true, nil
	}
	recorded, err := store.RecordQueueRemoval(ctx, s.Repo, member.Number, member.Head, event.Reason, event.At)
	if err != nil {
		return false, err
	}
	if !recorded {
		return false, errors.New("observed removal has no confirmed enqueue")
	}
	return true, nil
}
