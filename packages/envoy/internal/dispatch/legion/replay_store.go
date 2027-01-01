package legion

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// Old Dispatch binaries can still write the cursor. A stream reference is valid only for the
// physical stream and the store, run and daemon sequence that the writer actually observed.
type stateStreamPosition struct {
	Epoch          int64         `json:"epoch"`
	Sequence       uint64        `json:"sequence"`
	StoreID        string        `json:"storeId"`
	Run            string        `json:"run"`
	StateSeq       int64         `json:"stateSeq"`
	Resume         *replayResume `json:"resume,omitempty"`
	StreamReplaced bool          `json:"streamReplaced,omitempty"`
}

func stateValue[T any](p *T) (value T) {
	if p != nil {
		return *p
	}
	return value
}

func (c cursor) streamPosition(epoch int64, sequence uint64) *stateStreamPosition {
	return &stateStreamPosition{Epoch: epoch, Sequence: sequence,
		StoreID: stateValue(c.stateID), Run: stateValue(c.run), StateSeq: stateValue(c.lastSeq)}
}

func (c cursor) streamFloor(epoch int64, sequence uint64) *stateStreamPosition {
	floor := c.streamPosition(epoch, sequence)
	if prior := c.replayFloor; prior != nil {
		floor.StreamReplaced = prior.StreamReplaced || prior.Epoch != epoch
	}
	return floor
}

func (p *stateStreamPosition) of(epoch int64, c cursor) bool {
	return p != nil && p.Epoch == epoch && p.StoreID == stateValue(c.stateID) &&
		p.Run == stateValue(c.run) && p.StateSeq == stateValue(c.lastSeq)
}

func (c cursor) hasStreamMessage(epoch int64, sequence int64) bool {
	return epoch > 0 && sequence > 0 && c.replayPosition.of(epoch, c) && uint64(sequence) <= c.replayPosition.Sequence
}

func (in *Intake) keepReadingMessage(ctx context.Context, message *natsgo.Msg) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(stateAckWait / 3)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				in.inProgress(message)
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func (in *Intake) replayBeforeWhole(ctx context.Context, project string, read *wholeRead) (replayResult, error) {
	ceiling, err := in.stateStream(ctx)
	if err != nil {
		return replayResult{}, err
	}
	setting, current, found, err := in.position(ctx, project)
	if err != nil {
		return replayResult{}, err
	}
	if !found || setting.StateURL != read.stateURL {
		return replayResult{}, errors.New("the Legion setting changed during a whole read")
	}
	if ceiling.Epoch != read.streamEpoch || !current.replayFloor.of(ceiling.Epoch, current) {
		return replayResult{}, errors.New("the Legion replay boundary changed during the whole read")
	}
	floor := current.replayFloor.Sequence
	baseline := replayCursor{replayState: replayState{
		storeID: stateValue(current.stateID), run: stateValue(current.run), seq: stateValue(current.lastSeq)}}
	if checkpoint := current.replayPosition; checkpoint.of(ceiling.Epoch, current) {
		baseline.streamSeq, baseline.positioned = checkpoint.Sequence, true
		if checkpoint.Resume != nil {
			baseline.replayState = checkpoint.Resume.Baseline.state()
			baseline.counters = checkpoint.Resume.Counters
		}
	} else if baseline.storeID != "" && !current.replayFloor.StreamReplaced &&
		(checkpoint == nil || checkpoint.Epoch == ceiling.Epoch) {
		baseline.legacyPrefix = func() (uint64, error) {
			return in.legacyReplayPrefix(ctx, project, ceiling)
		}
	}
	if max(floor, baseline.streamSeq) > ceiling.LastSeq {
		return replayResult{}, errors.New("the notifications stream ends before the saved Legion replay position")
	}
	scan, err := scanProjectReplay(ctx, in.discoveryBus, project, ceiling)
	if err != nil {
		return replayResult{}, err
	}
	snapshot := replayState{storeID: *read.stateID, run: stateValue(read.stateRun), seq: *read.stateSeq}
	result, err := orderReplay(baseline, &floor, snapshot, scan, replaySink{
		apply: func(batch replayTransaction) error {
			return in.recordReplay(ctx, project, read, baseline.replayState, batch)
		},
		warn: func(r replayRange) error {
			in.logger().Warn("legion intake: retained state cannot be placed against the cursor", "project", project,
				"firstStreamSequence", r.from, "lastStreamSequence", r.through, "reason", "no ordered baseline")
			return nil
		},
	})
	if err != nil {
		return replayResult{}, err
	}
	after, err := in.stateStream(ctx)
	if err != nil {
		return replayResult{}, err
	}
	if after.Epoch != ceiling.Epoch || after.LastSeq < ceiling.LastSeq {
		return replayResult{}, errors.New("the notifications stream changed during Legion replay")
	}
	in.logger().Info("legion intake: scanned retained state for a whole read", "project", project,
		"floor", floor, "through", result.streamSeq, "positionBy", result.by, "leftFrom", result.leftFrom)
	return result, nil
}

func (in *Intake) legacyReplayPrefix(ctx context.Context, project string, ceiling bus.NotificationStreamState) (uint64, error) {
	var delivered bool
	if err := in.pool.QueryRow(ctx, `
		select coalesce((
			select kind = $2 and recorded_at >= now() - $4::interval
			from legion_reads
			where project = $1 and (kind = $2 or (kind = $3 and ok))
			order by id desc
			limit 1
		), false)
	`, project, readKindEvents, readKindRead, ReadRetention).Scan(&delivered); err != nil {
		return 0, fmt.Errorf("read the legacy Legion baseline of %s: %w", project, err)
	}
	if !delivered {
		return 0, nil
	}

	conn := in.discoveryBus.ConnectedConn()
	if conn == nil {
		return 0, errors.New("the notifications stream disconnected during legacy Legion replay")
	}
	read, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	info, err := bus.ReadStreamInfo(read, bus.JetStreamAPI{Requests: conn}, bus.Stream)
	if err != nil && !errors.Is(err, bus.ErrNoStreamID) {
		return 0, fmt.Errorf("read the retained notifications range for %s: %w", project, err)
	}
	state := info.State
	if bus.StreamEpoch(info.Created) != ceiling.Epoch || state.LastSeq < ceiling.LastSeq {
		return 0, errors.New("the notifications stream changed during legacy Legion replay")
	}
	if state.FirstSeq <= 1 || state.FirstSeq > ceiling.LastSeq ||
		state.NumDeleted != 0 || state.Msgs != state.LastSeq-state.FirstSeq+1 {
		return 0, nil
	}
	return state.FirstSeq, nil
}

func (in *Intake) recordReplay(ctx context.Context, project string, read *wholeRead, baseline replayState, batch replayTransaction) error {
	return duty.WriteFenced(ctx, in.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		url, current, found, err := lockCursor(ctx, tx, project, true)
		if err != nil {
			return err
		}
		if !found || url != read.stateURL || !current.replayFloor.of(read.streamEpoch, current) {
			return errors.New("the Legion replay boundary changed during a transaction")
		}
		if read.daemonEpoch != nil {
			if err := holdStateReadEpoch(ctx, tx, project, *read.daemonEpoch); err != nil {
				return err
			}
		}
		last := batch.messages[len(batch.messages)-1]
		resume := &replayResume{Baseline: baseline.counter()}
		if checkpoint := current.replayPosition; checkpoint.of(read.streamEpoch, current) {
			if checkpoint.Sequence >= last.streamSeq {
				return nil
			}
			if checkpoint.Resume != nil {
				resume = checkpoint.Resume
			}
		}
		events, bytes, err := replayEvents(ctx, tx, project, batch)
		if err != nil {
			return err
		}
		message := last.message
		schema := bootSchemaVersion(events)
		if schema != nil && (current.run == nil || *current.run != message.Run) {
			if _, err := clearBootGenerations(ctx, tx, project, message.At); err != nil {
				return err
			}
		}
		if len(events) > 0 {
			if err := recordStateTransaction(ctx, tx, project, message.At, events, bytes); err != nil {
				return err
			}
		}
		if !current.holdsStore(message.StateID) {
			current.schemaVersion = nil
		}
		current.stateURL = url
		current.stateID, current.run, current.lastSeq = &message.StateID, &message.Run, &message.Seq
		if schema != nil {
			current.schemaVersion = schema
		}
		current.replayPosition = current.streamPosition(read.streamEpoch, last.streamSeq)
		counter := replayStateOf(message).counter()
		if index := slices.IndexFunc(resume.Counters, func(previous replayCounter) bool {
			return previous.StoreID == counter.StoreID && previous.Run == counter.Run
		}); index < 0 {
			resume.Counters = append(resume.Counters, counter)
		} else {
			resume.Counters[index] = counter
		}
		current.replayPosition.Resume = resume
		current.replayFloor = current.streamFloor(read.streamEpoch, current.replayFloor.Sequence)
		if err := writeCursor(ctx, tx, project, current); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `delete from legion_event_parts where project = $1 and state_id = $2 and run = $3 and last_seq <= $4`,
			project, message.StateID, message.Run, message.Seq)
		return err
	})
}

func replayEvents(ctx context.Context, tx pgx.Tx, project string, batch replayTransaction) ([]stateEvent, int64, error) {
	first := batch.messages[0].message
	held, err := heldParts(ctx, tx, project)
	if err != nil {
		return nil, 0, fmt.Errorf("read held parts of the retained Legion transaction: %w", err)
	}
	var events []stateEvent
	var bytes int64
	for _, part := range held {
		if part.stateID == first.StateID && part.run == first.Run && part.lastSeq < first.FirstSeq {
			events = append(events, part.events...)
			bytes += int64(part.bytes)
		}
	}
	for _, item := range batch.messages {
		events = append(events, item.message.Events...)
		bytes += int64(item.bytes)
	}
	return eventsAfter(events, &batch.afterSeq), bytes, nil
}
