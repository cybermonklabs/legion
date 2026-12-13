package legion

// crowded.go holds the crowded key of a project's messages (dispatch://INFRA-3931): how many of a
// project's messages wait on its runner and the count's two ends (waitingCounts, Intake.finished),
// the message past stateMaxWaiting that runs on a key of its own beside the runner (crowdedKey,
// judgeCrowded), what that message asks of the whole read in flight on the runner (readsNow,
// inFlight), and the cut of a read that keeps the cursor before its messages reach the cap
// (stateKeepWaiting, Intake.cutCrowded).

import (
	"context"
	"fmt"

	natsgo "github.com/nats-io/nats.go"
)

// stateMaxWaiting is how many messages one project keeps waiting on its runner, the one running
// included (Intake.waiting). A message that arrives while that many wait does not wait: it runs on
// its project's crowded key (crowdedKey), where judgeCrowded finishes it or has it owe a read. A
// whole read holds the runner while it waits for its snapshot or its address (fetchWhole), and
// every message that waits holds one message of the durable's window (stateMaxAckPending) until it
// is acknowledged, a message handed back with a delay included. So a project in a read holds
// stateMaxWaiting messages that wait and one that holds the owed read, 17 of the 256, and at most
// stateMaxReads projects are in a read at once, which stateMaxReads says leaves the window room for
// the parts those reads wait for. A retained message past the cap is taken in order by the fill
// a message past the cap queues, or the one its redelivery makes (Intake.fill). A failed stream
// request is retried rather than treating unread messages as absent.
// A whole read made where no sequence gap stands is cut short once stateKeepWaiting of its
// project's messages are keyed to its runner and unfinished, the message that made the read among
// them (Intake.cutCrowded), so the messages behind such a read are applied as they arrive rather
// than waiting behind it.
const stateMaxWaiting = 16

// stateKeepWaiting is how many of a project's messages cut short a whole read made where no
// sequence gap stands (owedRead.noGap) that holds the project's runner, once that many are keyed to
// its runner and unfinished, the message that made the read among them: as the read registers,
// where they are there already, and as each message is keyed (Intake.cutCrowded,
// readInFlight.cut). Such a read keeps the cursor where it stands so that each move the stream
// holds past it is recorded as its own change, and the cut lets the messages behind it run in
// their order while it would wait for its daemon; a message that passes stateMaxWaiting all the
// same is acknowledged unapplied beside the runner and taken in order by the fill a message
// past the cap queues, or the one its redelivery makes (judgeCrowded, Intake.fill).
// The read cut short is owed again; its answer is still
// taken and recorded once it comes (Intake.awaitLate), and the messages behind it run in their
// order. The message the read was cut for is keyed to the runner as any, and the crowded key still
// takes a message only at stateMaxWaiting, so a project still holds at most 17 messages of the
// window and the arithmetic of stateMaxWaiting and stateMaxReads is unchanged.
const stateKeepWaiting = stateMaxWaiting / 2

// crowdedKeyPrefix begins each project's crowded key (crowdedKey). Its first byte is not UTF-8, so
// no project and no subject is a key that begins with it: messageKey decodes a project from JSON,
// which gives UTF-8 alone, and every subject of the durable begins with "notifications.".
const crowdedKeyPrefix = "\xffcrowded:"

// crowdedKey is the runner key of each message of project that arrives while stateMaxWaiting of its
// messages wait on its runner: a key of its own beside the runner, so the message waits for no read
// of the project. Its handler makes no read (judgeCrowded).
func crowdedKey(project string) string {
	return crowdedKeyPrefix + project
}

// waitingCounts is, for one subscription of the durable, how many messages of each project are
// keyed to the project's runner and not yet finished (projects), the project of each such message
// (keyed), each project for which a message of a store its cursor drops has queued a call for the
// owed read on the project's runner, until that call has run (calling), so a burst of such messages
// queues one call (Intake.callRead), and each project for which a message past stateMaxWaiting has
// queued a fill of its cursor from the stream on the project's runner, until that fill starts
// (filling), so a burst past the cap queues one fill and a message skipped while it runs queues
// another (Intake.queueFill). messageKey counts a message up as it keys it to its project's runner,
// and deliver counts it down as it returns for it (finished). A message the stop of a subscription
// hands back never reaches deliver, and a call that still waited at the stop is dropped and never
// runs (delivery.HeldDurable.Queue), so each subscription starts new counts at 0, with no call and
// no fill, in one assignment, before the server can deliver it a message (subscribing). A message
// keyed under the counts before is counted down in none, and a call or a fill queued under them
// takes its mark out of their calling or filling alone (callRead, queueFill). A connection the bus
// client replaces binds the same subscription again with no new subscribe, so the counts, the calls
// and the fills go on: every message, call and fill of it still waits on its runner.
type waitingCounts struct {
	projects map[string]int
	keyed    map[*natsgo.Msg]string
	calling  map[string]bool
	filling  map[string]int
}

// newWaitingCounts is a subscription's counts before any of its messages is keyed or any call or
// fill is queued.
func newWaitingCounts() waitingCounts {
	return waitingCounts{projects: map[string]int{}, keyed: map[*natsgo.Msg]string{}, calling: map[string]bool{},
		filling: map[string]int{}}
}

// finished counts msg down among the messages that wait on its project's runner, where messageKey
// counted it under the counts of the subscription the durable delivers on now (waiting); a message
// keyed under the counts of an earlier subscription is counted down in none. deliver calls it as
// it returns for msg.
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

// judgeCrowded is one attempt at a message on its project's crowded key (crowdedKey), which runs
// beside the project's runner while stateMaxWaiting of the project's messages wait there, behind a
// read in flight for example. It makes no read and waits for none. In one transaction that holds
// the project's position (lockCursor), it answers outcomeDropped for a key that is no Dispatch
// project, finishes a message whose hold a write of the setting ended (cursor.releases, endHold),
// and answers outcomeForgotten, writing nothing, for a message the cursor finishes unapplied
// (cursor.finishesUnapplied, a message of a store the cursor drops) while no whole read of the
// project is in flight (readsNow). A read in flight can find that store behind the source (the
// same store behind a new URL, a marked store a redeploy started there), and the cursor it leaves
// then applies that store's later events, so a message of it past the cap is judged as any other:
// its events may be past that read's snapshot. A message of the cursor's store at or below the
// cursor that follows it, which holds no read, while no whole read of the project is in flight,
// is no gap: it is finished with nothing owed and nothing written (outcomeDone), the batch that
// moved the cursor past it having taken its events. So is a message of another run of the
// cursor's store at or below the cursor's stream position that holds no read, whatever read is in
// flight, as applyBatch finishes it: the fill that set that position passed it, and a later fill
// reads the stream, not the deliveries.
//
// Every other message owes a read: ReadReasonStore for a message of another store than the one a
// read verified behind the source, as judge answers it, unless the cursor drops it (cursor.drops);
// ReadReasonBoot for a boot at or below the position under another run, a daemon whose counter
// went back (stateMessage.unfollowed); and ReadReasonGap for every other one, a boot above the
// position that is not the next sequence among them, since the stream still holds what lies
// between and the fill takes it in its order, and since its events may be past the snapshot of the
// read in flight. The read rule decides the rest as for a delivery that has made its read already,
// with the read in flight that inFlight answers (cursor.readFor), so it never makes the read now:
// which message holds the read and goes back to the stream, and which is acknowledged unapplied
// (outcomeCrowded). A message that goes back is keyed to the runner at its redelivery once fewer
// messages wait there, and makes the read there once it is due, the fill made first (fillFirst). A
// message the rule does not send back leaves its sequence as the highest the cursor skipped in its
// store (cursor.skips, writeSkipped), for the read in flight to judge (cursor.afterRead), and once
// that transaction has committed, so the record of what it owes outlives a stop of the process, it
// queues a fill of the cursor from the stream on the project's runner (queueFill): the fill takes
// it in its order with every message the stream holds past the cursor, and takes the gap read out
// of what is owed, so no whole read records its snapshot over it while the stream holds it. A
// project with no cursor yet, whose starting read is queued and has not begun, is given one that
// follows no daemon (lockCursor), so the read it owes is recorded; a read gives its project a
// cursor before it calls the daemon (Intake.readWhole).
func (in *Intake) judgeCrowded(ctx context.Context, attempt *messageAttempt) (outcome, error) {
	message := attempt.message
	project := message.Project
	tx, err := in.pool.Begin(ctx)
	if err != nil {
		return outcomeDone, fmt.Errorf("open the transaction of the Legion state events of %s: %w", project, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	source, current, found, err := lockCursor(ctx, tx, project)
	attempt.cursor = current
	identity := source.Identity()
	finishes, dropped := current.finishesUnapplied(message, identity, attempt.seq)
	switch {
	case err != nil:
		return outcomeDone, err
	case !found:
		return outcomeDropped, nil
	case current.releases(attempt.seq):
		return endHold(ctx, tx, project, current, attempt.seq, message.StateID, source)
	case finishes && !in.readsNow(project):
		return outcomeForgotten, nil
	}
	unfollowed := message.unfollowed(current, nil)
	ours := current.follows(identity) && current.holdsStore(message.StateID) && !dropped
	if ours && unfollowed == "" && current.lastSeq != nil && message.Seq <= *current.lastSeq &&
		!current.heldBy(attempt.seq) && !in.readsNow(project) {
		return outcomeDone, nil
	}
	if ours && current.run != nil && message.Run != *current.run && current.streamSeq != nil && attempt.seq > 0 &&
		attempt.seq <= *current.streamSeq && !current.heldBy(attempt.seq) {
		return outcomeDone, nil
	}
	reason := ReadReasonGap
	switch {
	case current.follows(identity) && current.stateID != nil && !current.holdsStore(message.StateID) &&
		!dropped:
		reason = ReadReasonStore
	case unfollowed != "" && !message.bootsAbove(current, nil):
		reason = unfollowed
	}
	attempt.reason = reason
	// made: a message on the crowded key never makes a read, as a delivery that made one already.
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
	if answer.back == 0 {
		in.queueFill(project, attempt.msg.Subject)
	}
	return outcomeCrowded, nil
}

// readsNow reports whether a whole read of project is in flight on its runner (reads).
func (in *Intake) readsNow(project string) bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	_, reading := in.reading[project]
	return reading
}

// inFlight is the whole read in flight on project's runner as judgeCrowded judges the message at
// stream sequence seq beside it, and nil where no whole read of project is in flight (reading).
// Where the read has no first message past stateMaxWaiting yet (readInFlight.pastCap), inFlight
// records seq as that message. The read rule decides the rest from what inFlight answers
// (cursor.readFor): the read after the read in flight waits ReadRetryAfter after that read's
// start, and the read's first message past the cap takes the hold of the read after it. Every
// later message past the cap joins that hold, so the project holds one message of the durable's
// window beside those that wait on its runner (R3-h).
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

// cutCrowded cuts the whole read in flight on project's runner short where it is made where no
// sequence gap stands (readInFlight.cut) and stateKeepWaiting or more of project's messages are
// keyed to its runner and unfinished, the message that made the read among them (waiting), with a
// cause that names how many (readCut). The read calls it as it registers (reads), so a read that
// starts behind such a backlog, at a take-over whose replay filled the runner or at a boot or a
// holder's redelivery behind others, is cut before its fetch publishes any request; and messageKey
// calls it as it keys each message to the runner. A cut that finds the read cut already changes
// nothing, its cause the first cut's. It runs under in.mu.
func (in *Intake) cutCrowded(project string) {
	flight, reading := in.reading[project]
	if waiting := in.waiting.projects[project]; reading && flight.cut != nil && waiting >= stateKeepWaiting {
		flight.cut(readCut{waiting: waiting})
	}
}
