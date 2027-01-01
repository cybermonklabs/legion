package legion

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

const stateMaxWaiting = 16

const crowdedKeyPrefix = "\xffcrowded:"

func crowdedKey(project string) string {
	return crowdedKeyPrefix + project
}

type waitingCounts struct {
	projects map[string]int
	keyed    map[*natsgo.Msg]string
	calling  map[string]bool
}

func newWaitingCounts() waitingCounts {
	return waitingCounts{projects: map[string]int{}, keyed: map[*natsgo.Msg]string{}, calling: map[string]bool{}}
}

func (in *Intake) finished(msg *natsgo.Msg) {
	in.mu.Lock()
	defer in.mu.Unlock()
	project, keyed := in.waiting.keyed[msg]
	if !keyed {
		return
	}
	delete(in.waiting.keyed, msg)
	if in.waiting.projects[project]--; in.waiting.projects[project] <= 0 {
		delete(in.waiting.projects, project)
	}
}

func (in *Intake) judgeCrowded(ctx context.Context, attempt *messageAttempt) (outcome, error) {
	message := attempt.message
	project := message.Project
	tx, err := duty.BeginFenced(ctx, in.pool, pgx.TxOptions{})
	if err != nil {
		return outcomeDone, fmt.Errorf("open the transaction of the Legion state events of %s: %w", project, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	stateURL, current, found, err := lockCursor(ctx, tx, project, in.discoveryBus != nil)
	attempt.cursor = current
	finishes, dropped := current.finishesUnapplied(message, stateURL, attempt.seq)
	switch {
	case err != nil:
		return outcomeDone, err
	case !found:
		return outcomeDropped, nil
	case current.releases(attempt.seq):
		return endHold(ctx, tx, project, current, attempt.seq, message.StateID)
	case current.hasStreamMessage(in.streamEpoch.Load(), attempt.seq) && !current.heldBy(attempt.seq):
		return outcomeReplayCovered, nil
	case finishes && !in.readsNow(project):
		return outcomeForgotten, nil
	}
	reason := ReadReasonGap
	switch unfollowed := message.unfollowed(current, nil); {
	case current.follows(stateURL) && current.stateID != nil && !current.holdsStore(message.StateID) &&
		!dropped:
		reason = ReadReasonStore
	case unfollowed != "":
		reason = unfollowed
	}
	attempt.reason = reason
	flight := in.inFlight(project, attempt.seq)
	answer := current.readFor(reason, in.clock.Now(), attempt.seq, true, flight)
	if err := owe(ctx, tx, project, answer, attempt.seq); err != nil {
		return outcomeDone, err
	}
	if answer.back == 0 {
		stateIDs, seqs := current.skips(message.StateID, message.Seq)
		if err := writeSkipped(ctx, tx, project, stateIDs, seqs); err != nil {
			return outcomeDone, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return outcomeDone, fmt.Errorf("commit the Legion state events of %s: %w", project, err)
	}
	attempt.answered(answer)
	return outcomeCrowded, nil
}

func (in *Intake) readsNow(project string) bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	_, reading := in.reading[project]
	return reading
}

func (in *Intake) inFlight(project string, seq int64) *readInFlight {
	in.mu.Lock()
	defer in.mu.Unlock()
	flight, reading := in.reading[project]
	if !reading {
		return nil
	}
	if flight.pastCap == 0 {
		flight.pastCap = seq
		in.reading[project] = flight
	}
	return &flight
}
