package legion

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

type discoverySubscription struct {
	checkedThrough     time.Time
	attributedDelivery bool
	epochRead          *discoveryEpochRead
	retries            map[string]*discoveryRetry
	checkInGaps        map[string]discoveryCheckInGap
}

type discoveryEpochRead struct {
	done chan struct{}
	err  error
}

type discoveryRetry struct {
	timer        clock.Timer
	stopOnCancel func() bool
}

func projectStateSubject(project string) (string, error) {
	token, err := listenerwire.LegionProjectToken(project)
	if err != nil {
		return "", err
	}
	return contracts.LegionStateSubject(token), nil
}

func (in *Intake) queueCheckedInProjects(ctx context.Context) {
	in.untilDone(ctx, nil, settingsKey, func(ctx context.Context) (outcome, error) {
		rows, err := in.pool.Query(ctx, `
			select project from legion_daemon_check_ins where lease_until > clock_timestamp() order by project
		`)
		if err != nil {
			return outcomeDone, fmt.Errorf("list Legion projects with a daemon check-in: %w", err)
		}
		projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return outcomeDone, fmt.Errorf("read Legion projects with a daemon check-in: %w", err)
		}
		for _, project := range projects {
			if err := ctx.Err(); err != nil {
				return outcomeDone, err
			}
			in.durable.Queue(project, func(ctx context.Context) { in.startingPoint(ctx, project, true) })
		}
		return outcomeDone, nil
	})
}

type discoveryCheckInGap struct {
	cursor    replayState
	recheckAt time.Time
}

func (in *Intake) checkInReadReason(ctx context.Context, project string, current cursor) (string, error) {
	var checkedIn replayState
	err := in.pool.QueryRow(ctx, `select state_id, state_run, state_seq from legion_daemon_check_ins
		where project = $1 and lease_until > clock_timestamp()`, project).Scan(&checkedIn.storeID, &checkedIn.run, &checkedIn.seq)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		in.clearCheckInGap(project)
		return "", nil
	case err != nil:
		return "", err
	case current.discoveredAt == nil || current.lastSeq == nil:
		return ReadReasonStart, nil
	case !current.holdsStore(checkedIn.storeID):
		return ReadReasonStore, nil
	case current.run == nil || *current.run != checkedIn.run:
		return ReadReasonBoot, nil
	case checkedIn.seq <= *current.lastSeq || current.readOwed():
		in.clearCheckInGap(project)
		return "", nil
	}
	baseline := replayState{storeID: checkedIn.storeID, run: checkedIn.run, seq: *current.lastSeq}
	publication, err := in.stateAhead(ctx, project, current, baseline)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		in.logger().Warn("legion intake: check whether the durable acknowledged newer daemon state", "project", project, "error", err)
		return "", nil
	}
	switch publication {
	case discoveryStateAcknowledged:
		in.clearCheckInGap(project)
		return ReadReasonGap, nil
	case discoveryStatePending, discoveryStateUnknown:
		in.clearCheckInGap(project)
	case discoveryStateMissing:
		if delay := in.checkInGapDelay(project, baseline); delay > 0 {
			in.startLater(ctx, project, delay)
			return "", nil
		}
		return ReadReasonGap, nil
	}
	return "", nil
}

func (in *Intake) clearCheckInGap(project string) {
	in.mu.Lock()
	defer in.mu.Unlock()
	delete(in.discovery.checkInGaps, project)
}

func (in *Intake) checkInGapDelay(project string, baseline replayState) time.Duration {
	now := in.clock.Now()
	in.mu.Lock()
	defer in.mu.Unlock()
	subscription := in.discovery
	gap := subscription.checkInGaps[project]
	if gap.cursor != baseline {
		gap = discoveryCheckInGap{cursor: baseline, recheckAt: now.Add(ReadRetryAfter)}
		if subscription.checkInGaps == nil {
			subscription.checkInGaps = make(map[string]discoveryCheckInGap)
		}
		subscription.checkInGaps[project] = gap
	}
	return gap.recheckAt.Sub(now)
}

type discoveryStateEvidence uint8

const (
	discoveryStateUnknown discoveryStateEvidence = iota
	discoveryStateMissing
	discoveryStatePending
	discoveryStateAcknowledged
)

var errStateAheadFound = errors.New("found a newer state publication")

func (in *Intake) stateAhead(ctx context.Context, project string, current cursor, baseline replayState) (discoveryStateEvidence, error) {
	call, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	status, err := in.discoveryBus.CIConsumerInfo(call, bus.DispatchLegionStateDurable)
	if err != nil || !status.Exists {
		return discoveryStateUnknown, err
	}
	through := durablePassedThrough(status)
	stream, err := in.stateStream(call)
	if err != nil {
		return discoveryStateUnknown, err
	}
	var after uint64
	if checkpoint := current.replayPosition; checkpoint.of(stream.Epoch, current) {
		after = checkpoint.Sequence
	}
	if after >= stream.LastSeq {
		return discoveryStateMissing, nil
	}
	scan, err := scanProjectReplay(call, in.discoveryBus, project, stream)
	if err != nil {
		return discoveryStateUnknown, err
	}
	evidence := discoveryStateMissing
	err = scanReplay(scan, after, func(item replayMessage) error {
		message := item.message
		if message.More || !baseline.matches(message) || message.Seq <= baseline.seq {
			return nil
		}
		evidence = discoveryStateAcknowledged
		if item.streamSeq > through {
			evidence = discoveryStatePending
		}
		return errStateAheadFound
	})
	if errors.Is(err, errStateAheadFound) {
		return evidence, nil
	}
	return evidence, err
}

func durablePassedThrough(status bus.CIConsumerState) uint64 {
	if !status.Exists {
		return 0
	}
	if status.Config.DeliverPolicy == natsgo.DeliverByStartSequencePolicy && status.Config.OptStartSeq > 0 {
		return max(status.AckFloorStreamSeq, status.Config.OptStartSeq-1)
	}
	return status.AckFloorStreamSeq
}

func (in *Intake) releaseSettledDiscoveryHolder(ctx context.Context, project string, holder int64) (bool, error) {
	call, cancel := context.WithTimeout(ctx, 5*time.Second)
	status, err := in.discoveryBus.CIConsumerInfo(call, bus.DispatchLegionStateDurable)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			in.logger().Warn("legion intake: check whether the durable still holds a discovery read", "project", project, "error", err)
		}
		return false, nil
	}
	if durablePassedThrough(status) < uint64(holder) {
		return false, nil
	}
	released := false
	err = duty.WriteFenced(ctx, in.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		url, current, found, err := lockCursor(ctx, tx, project, true)
		if err != nil || !found || url != "" || !current.heldBy(holder) {
			return err
		}
		current.readHolder, current.readHolds = nil, 0
		if err := writeCursor(ctx, tx, project, current); err != nil {
			return err
		}
		released = true
		return nil
	})
	return released, err
}

func (in *Intake) retryDiscoveryLater(ctx context.Context, project string, delay time.Duration) {
	in.mu.Lock()
	defer in.mu.Unlock()
	subscription := in.discovery
	if ctx.Err() != nil || subscription.retries[project] != nil {
		return
	}
	if delay <= 0 {
		delay = holdAtLeast
	}
	retry := &discoveryRetry{}
	subscription.retries[project] = retry
	retry.timer = in.clock.AfterFunc(delay, func() {
		in.mu.Lock()
		defer in.mu.Unlock()
		retry.stopOnCancel()
		if in.discovery != subscription || ctx.Err() != nil {
			delete(subscription.retries, project)
			return
		}
		queued := in.durable.Queue(project, func(ctx context.Context) {
			in.mu.Lock()
			delete(subscription.retries, project)
			in.mu.Unlock()
			in.readStartingPoint(ctx, project, false, true)
		})
		if !queued {
			delete(subscription.retries, project)
		}
	})
	retry.stopOnCancel = context.AfterFunc(ctx, func() {
		in.mu.Lock()
		defer in.mu.Unlock()
		retry.timer.Stop()
		delete(subscription.retries, project)
	})
}

func (in *Intake) ensureStreamEpoch(ctx context.Context, m delivery.HeldMessage) (bool, error) {
	for {
		in.mu.Lock()
		subscription := in.discovery
		first := !subscription.attributedDelivery
		if !first && subscription.checkedThrough.After(m.ReceivedAt) {
			in.mu.Unlock()
			return true, ctx.Err()
		}
		if pending := subscription.epochRead; pending != nil {
			in.mu.Unlock()
			select {
			case <-pending.done:
				if pending.err != nil {
					return false, pending.err
				}
				continue
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}
		pending := &discoveryEpochRead{done: make(chan struct{})}
		subscription.epochRead = pending
		in.mu.Unlock()

		var attributed bool
		var err error
		if first {
			attributed, err = in.confirmStoredDelivery(ctx, m.Msg)
		} else {
			_, err = in.stateStream(ctx)
			attributed = err == nil
		}
		in.mu.Lock()
		if attributed {
			subscription.attributedDelivery = true
		}
		subscription.epochRead = nil
		pending.err = err
		close(pending.done)
		in.mu.Unlock()
		return attributed, err
	}
}

func (in *Intake) stateStream(ctx context.Context) (bus.NotificationStreamState, error) {
	in.mu.Lock()
	subscription := in.discovery
	in.mu.Unlock()

	read, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	askedAt := time.Now()
	stream, err := in.discoveryBus.NotificationStreamInfo(read)
	if err != nil {
		return stream, err
	}
	if !stream.FromLeader || stream.Epoch <= 0 {
		return stream, errors.New("the leader did not identify the Legion notifications stream")
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.discovery != subscription {
		return stream, duty.ErrFenced
	}
	if err := ctx.Err(); err != nil {
		return stream, err
	}
	epoch := in.streamEpoch.Load()
	if stream.Epoch != epoch {
		if in.durable.RequestRebind(ctx) {
			in.logger().Warn("legion intake: rebind after the notifications stream was replaced",
				"oldEpoch", epoch, "newEpoch", stream.Epoch)
		}
		return stream, errors.New("the Legion notifications stream changed during the subscription")
	}
	if subscription.checkedThrough.Before(askedAt) {
		subscription.checkedThrough = askedAt
	}
	return stream, nil
}

type readNotDue struct {
	after time.Duration
}

func (*readNotDue) Error() string { return "the Legion whole read is not due yet" }

func stateReadDatabaseTime(ctx context.Context, db store.Queryer) (time.Time, error) {
	var now time.Time
	err := db.QueryRow(ctx, `select clock_timestamp()`).Scan(&now)
	return now.UTC(), err
}

func (in *Intake) readDecisionTime(ctx context.Context, db store.Queryer, current cursor, reason string) (time.Time, error) {
	if in.discoveryBus == nil || current.lastReadStartedAt == nil || reason == "" && !current.readOwed() {
		return in.clock.Now(), nil
	}
	now, err := stateReadDatabaseTime(ctx, db)
	return in.intakeHooks.discoveryTime(now), err
}

func (in *Intake) startDiscoveredRead(ctx context.Context, owed owedRead) (int64, time.Time, time.Time, error) {
	stream, err := in.stateStream(ctx)
	if err != nil {
		if owed.setting.StateURL == "" || ctx.Err() != nil || (stream.FromLeader && stream.Epoch > 0) {
			return 0, time.Time{}, time.Time{}, err
		}
		stream = bus.NotificationStreamState{}
	}
	var started, grantBy time.Time
	err = duty.WriteFenced(ctx, in.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		project := owed.setting.Project
		url, current, exists, err := lockCursor(ctx, tx, project, stream.Epoch != 0)
		if err != nil || !exists || url != owed.setting.StateURL {
			return err
		}
		now, err := stateReadDatabaseTime(ctx, tx)
		if err != nil {
			return err
		}
		started = in.intakeHooks.discoveryTime(now)
		if after := current.readDueIn(started); after > 0 {
			return &readNotDue{after: after}
		}
		grantBy = now.Add(stateReadGrantWindow)
		if stream.Epoch != 0 && !current.replayFloor.of(stream.Epoch, current) {
			current.replayFloor = current.streamFloor(stream.Epoch, stream.LastSeq)
		}
		current.lastReadStartedAt = &started
		current.readReasons = with(current.readReasons, owed.reason)
		current.skippedStateIDs, current.skippedSeqs = []string{}, []int64{}
		if err := writeCursor(ctx, tx, project, current); err != nil {
			return err
		}
		return nil
	})
	return stream.Epoch, started, grantBy, err
}

func (in *Intake) fetchDiscoveredWhole(ctx context.Context, setting Settings, started, grantBy time.Time) *wholeRead {
	call := time.Now()
	if setting.StateURL != "" {
		allowed, err := legacyFallbackWithoutRequest(ctx, in.pool, setting.Project)
		if err != nil {
			return wholeFromState(setting, State{}, 0, err, started, in.clock.Now().UTC(), time.Since(call))
		}
		if allowed {
			return fetchWhole(ctx, setting, in.stateReaders, started, in.clock.Now, in.stateOptions...)
		}
	}
	reply, err := in.requestSnapshot(ctx, setting.Project, grantBy)
	if setting.StateURL != "" && ctx.Err() == nil {
		switch {
		case errors.Is(err, errStateReadNoGrant):
			return fetchWhole(ctx, setting, in.stateReaders, started, in.clock.Now, in.stateOptions...)
		case errors.Is(err, errStateReadNotStarted):
			allowed, proofErr := legacyFallbackWithoutRequest(ctx, in.pool, setting.Project)
			if allowed {
				return fetchWhole(ctx, setting, in.stateReaders, started, in.clock.Now, in.stateOptions...)
			}
			err = errors.Join(err, proofErr)
		}
	}
	read := wholeFromState(setting, reply.state, reply.bytes, err, started, in.clock.Now().UTC(), time.Since(call))
	read.requestID = reply.requestID
	if read.failure == nil {
		read.daemonEpoch = new(reply.epoch)
	}
	return read
}

type snapshotReply struct {
	state     State
	bytes     int64
	epoch     int64
	requestID string
}

func (in *Intake) requestSnapshot(ctx context.Context, project string, grantBy time.Time) (snapshotReply, error) {
	select {
	case in.readSlots <- struct{}{}:
		defer func() { <-in.readSlots }()
	default:
		return snapshotReply{}, fmt.Errorf("%w: all Legion state transfer slots are in use", errStateReadNotStarted)
	}
	request, err := startStateRequest(ctx, in.pool, project, grantBy)
	if err != nil {
		return snapshotReply{}, fmt.Errorf("store the Legion state request: %w", err)
	}
	wait, cancel := context.WithDeadline(ctx, request.waitUntil)
	defer cancel()
	body, epoch, err := waitForSnapshot(wait, in.pool, request)
	if err != nil {
		return snapshotReply{requestID: request.ID}, err
	}
	state, err := DecodeSnapshot(body)
	return snapshotReply{state: state, bytes: int64(len(body)), epoch: epoch, requestID: request.ID}, err
}
