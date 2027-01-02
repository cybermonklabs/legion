package legion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/sjawhar/envoy/clock"
	legionwire "github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	ErrStateReadExpired    = errors.New("the Legion state request has expired or no longer accepts this reply")
	ErrInvalidSnapshot     = errors.New("the reply has no valid observed Legion state")
	errStateReadNoGrant    = errors.New("no upload grant and no live Legion daemon check-in")
	errStateReadNotStarted = errors.New("the Legion state request did not start")
)

// DecodeSnapshot reads a whole reply from the authenticated state-read upload.
func DecodeSnapshot(body []byte) (State, error) {
	var state State
	if len(body) > legionwire.StateReadMaxBytes {
		return state, ErrResponseTooLarge
	}
	if err := json.Unmarshal(body, &state); err != nil {
		return State{}, ErrInvalidSnapshot
	}
	if daemon := state.Daemon; daemon == nil || daemon.StateID == "" || daemon.StateRun == "" ||
		daemon.StateSeq == nil || *daemon.StateSeq <= 0 || JSONString(state.Settings["dispatch_url"]) == "" ||
		state.Issues == nil || state.Admission == nil {
		return State{}, ErrInvalidSnapshot
	}
	return state, nil
}

func holdStateReadEpoch(ctx context.Context, tx pgx.Tx, project string, epoch int64) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock_shared($1, hashtext($2::text))`, FenceGateNamespace, project); err != nil {
		return err
	}
	fence, err := ReadFence(ctx, tx, project)
	if err != nil {
		return err
	}
	if epoch < fence.Epoch {
		return &StaleEpochError{Project: project, Epoch: epoch, Fence: fence.Epoch}
	}
	if epoch != fence.Epoch {
		return ErrStateReadExpired
	}
	return nil
}

// Each transfer step holds the intake generation and daemon epoch through its write. A request
// that still has time left cannot be used after either leader changes.
func updateStateRequest(ctx context.Context, pool *store.Pool, project, requestID string, epoch int64, update func(pgx.Tx) error) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var generation int64
	err = tx.QueryRow(ctx, `
		select g.generation from duty_lease_generations g
		join legion_state_read_requests r on r.lease = g.name and r.generation = g.generation
		where r.project = $1 and r.request_id = $2 for share of g
	`, project, requestID).Scan(&generation)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrStateReadExpired
	}
	if err != nil {
		return err
	}
	if err := holdStateReadEpoch(ctx, tx, project, epoch); err != nil {
		return err
	}
	if err := update(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

const (
	stateReadGrantWindow       = 45 * time.Second
	stateReadWaitWindow        = stateReadGrantWindow + legionwire.StateReadTransferWindow + time.Second
	stateReadPollInterval      = 250 * time.Millisecond
	daemonCheckInLease         = 90 * time.Second
	stateReadDecisionNamespace = 0x4c535244
)

func lockStateReadDecision(ctx context.Context, tx pgx.Tx, project string) error {
	_, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1, hashtext($2::text))`, stateReadDecisionNamespace, project)
	return err
}

// CheckInDaemon renews a proved daemon's lease and can grant one outstanding request.
func CheckInDaemon(ctx context.Context, pool *store.Pool, project string, epoch int64, checkIn legionwire.CheckIn) (*legionwire.StateReadGrant, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var requestID string
	err = tx.QueryRow(ctx, `
		select r.request_id from duty_lease_generations g
		join legion_state_read_requests r on r.lease = g.name and r.generation = g.generation
		where r.project = $1 and r.epoch is null and r.grant_by > clock_timestamp() for share of g
	`, project).Scan(&requestID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if err := lockStateReadDecision(ctx, tx, project); err != nil {
		return nil, err
	}
	if err := holdStateReadEpoch(ctx, tx, project, epoch); err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, `
		insert into legion_daemon_check_ins
			(project, epoch, build, pod_uid, state_contract, state_id, state_run, state_seq, last_check_in_at, lease_until)
		select $1, $2, $3, $4, $5, $6, $7, $8, now.at, now.at + $9::interval
		from (select clock_timestamp() as at) now
		on conflict (project) do update set epoch = excluded.epoch, build = excluded.build,
			pod_uid = excluded.pod_uid, state_contract = excluded.state_contract,
			state_id = excluded.state_id, state_run = excluded.state_run, state_seq = excluded.state_seq,
			last_check_in_at = excluded.last_check_in_at, lease_until = excluded.lease_until
	`, project, epoch, checkIn.Build, checkIn.PodUID, checkIn.StateContract, checkIn.StateID, checkIn.StateRun,
		checkIn.StateSeq, pgxInterval(daemonCheckInLease))
	if err != nil {
		return nil, err
	}
	var grant *legionwire.StateReadGrant
	if requestID != "" {
		var deadline time.Time
		err := tx.QueryRow(ctx, `
			update legion_state_read_requests set epoch = $3, upload_by = clock_timestamp() + $4::interval
			where project = $1 and request_id = $2 and epoch is null and grant_by > clock_timestamp()
			returning upload_by
		`, project, requestID, epoch, pgxInterval(legionwire.StateReadTransferWindow)).Scan(&deadline)
		switch {
		case err == nil:
			grant = &legionwire.StateReadGrant{RequestID: requestID, UploadBy: deadline}
		case !errors.Is(err, pgx.ErrNoRows):
			return nil, err
		}
	}
	if _, err := tx.Exec(ctx, `
		select pg_notify($1, '') where not exists (
			select 1 from legion_event_cursors c
			left join legion_settings s on s.project = c.project
			where c.project = $2 and c.discovered_at is not null
				and c.state_id = $3 and c.run = $4 and c.last_seq >= $5
				and c.state_url = coalesce(s.state_url, '')
				and not c.read_owed and c.read_holder is null
		)
	`, SettingsChannel, project, checkIn.StateID, checkIn.StateRun, checkIn.StateSeq); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return grant, nil
}

func legacyFallbackWithoutRequest(ctx context.Context, pool *store.Pool, project string) (bool, error) {
	var allowed bool
	err := duty.WriteFenced(ctx, pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := lockStateReadDecision(ctx, tx, project); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select not exists (select 1 from legion_state_read_requests where project = $1)
			and not exists (select 1 from legion_daemon_check_ins where project = $1 and lease_until > clock_timestamp())`, project).
			Scan(&allowed)
	})
	return allowed && err == nil, err
}

// BeginStateUpload reserves the body read without keeping a connection or transaction open.
func BeginStateUpload(ctx context.Context, pool *store.Pool, project, requestID string, epoch int64) (time.Time, error) {
	var deadline time.Time
	err := updateStateRequest(ctx, pool, project, requestID, epoch, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			update legion_state_read_requests set uploading = true
			where project = $1 and request_id = $2 and epoch = $3 and upload_by > clock_timestamp() and not uploading
			returning upload_by
		`, project, requestID, epoch).Scan(&deadline)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrStateReadExpired
		}
		return err
	})
	return deadline, err
}

func CompleteStateUpload(ctx context.Context, pool *store.Pool, project, requestID string, epoch int64, body []byte) error {
	state, err := DecodeSnapshot(body)
	if err != nil {
		return err
	}
	if state.Daemon.Project != project {
		return ErrStateOfAnotherProject
	}
	return updateStateRequest(ctx, pool, project, requestID, epoch, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			update legion_state_read_requests set snapshot = $4
			where project = $1 and request_id = $2 and epoch = $3 and upload_by > clock_timestamp()
				and uploading and snapshot is null
		`, project, requestID, epoch, body)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrStateReadExpired
		}
		return err
	})
}

func pgxInterval(duration time.Duration) pgtype.Interval {
	return pgtype.Interval{Microseconds: duration.Microseconds(), Valid: true}
}

type stateReadRequest struct {
	Project     string
	ID          string
	RequestedAt time.Time
	waitUntil   time.Time
}

func startStateRequest(ctx context.Context, pool *store.Pool, project string, grantBy time.Time) (stateReadRequest, error) {
	lease, gen, ok := duty.FenceIdentity(ctx)
	if !ok {
		return stateReadRequest{}, duty.ErrFenced
	}
	request := stateReadRequest{
		Project: project, ID: uuid.NewString(), RequestedAt: grantBy.Add(-stateReadGrantWindow),
		waitUntil: time.Now().Add(stateReadWaitWindow),
	}
	err := duty.WriteFenced(ctx, pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			insert into legion_state_read_requests (project, request_id, lease, generation, grant_by)
			select $1, $2, $3, $4, $5::timestamptz where $5::timestamptz > clock_timestamp()
			on conflict (project) do update set
				request_id = excluded.request_id, lease = excluded.lease, generation = excluded.generation,
				grant_by = excluded.grant_by, epoch = null, upload_by = null, uploading = false, snapshot = null
			where (legion_state_read_requests.lease, legion_state_read_requests.generation) <> (excluded.lease, excluded.generation)
				or coalesce(legion_state_read_requests.upload_by, legion_state_read_requests.grant_by) <= clock_timestamp()
		`, project, request.ID, lease, gen, grantBy)
		if refusedForGood(err) != nil {
			return errors.Join(errStateReadNotStarted, err)
		}
		if err == nil && tag.RowsAffected() != 1 {
			return ErrStateReadExpired
		}
		return err
	})
	return request, err
}

func closeStateRequest(ctx context.Context, pool *store.Pool, request stateReadRequest) error {
	const callLimit = 5 * time.Second
	finishBy := time.Now().Add(callLimit)
	if request.waitUntil.After(finishBy) {
		finishBy = request.waitUntil
	}
	retiring, stop := context.WithDeadline(context.WithoutCancel(ctx), finishBy)
	defer stop()
	for {
		call, cancel := context.WithTimeout(retiring, callLimit)
		err := duty.WriteFenced(call, pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
			if err := lockStateReadDecision(call, tx, request.Project); err != nil {
				return err
			}
			_, err := tx.Exec(call, `
				update legion_state_read_requests
				set grant_by = least(grant_by, clock_timestamp()),
					upload_by = case when upload_by is not null then least(upload_by, clock_timestamp()) end
				where project = $1 and request_id = $2
			`, request.Project, request.ID)
			return err
		})
		cancel()
		if err == nil || errors.Is(err, duty.ErrFenced) {
			return nil
		}
		if clock.Real().Sleep(retiring, stateReadPollInterval) != nil {
			return fmt.Errorf("close the failed Legion state request: %w", err)
		}
	}
}

func waitForSnapshot(ctx context.Context, pool *store.Pool, request stateReadRequest) ([]byte, int64, error) {
	ticker := time.NewTicker(stateReadPollInterval)
	defer ticker.Stop()
	var lastPollErr error
	for {
		var body []byte
		var epoch *int64
		var live bool
		err := duty.WriteFenced(ctx, pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
			if err := lockStateReadDecision(ctx, tx, request.Project); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `
				delete from legion_state_read_requests where project = $1 and request_id = $2
					and (snapshot is not null or coalesce(upload_by, grant_by) <= clock_timestamp())
				returning snapshot, epoch
			`, request.Project, request.ID).Scan(&body, &epoch); err != nil {
				return err
			}
			if epoch != nil {
				return nil
			}
			return tx.QueryRow(ctx, `select exists (select 1 from legion_daemon_check_ins
				where project = $1 and lease_until > clock_timestamp())`, request.Project).Scan(&live)
		})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case errors.Is(err, duty.ErrFenced):
			return nil, 0, err
		case refusedForGood(err) != nil:
			return nil, 0, errors.Join(err, closeStateRequest(ctx, pool, request))
		case err != nil:
			lastPollErr = err
		case epoch == nil && !live:
			return nil, 0, errStateReadNoGrant
		case epoch == nil:
			return nil, 0, ErrStateReadExpired
		case len(body) == 0:
			return nil, *epoch, ErrStateReadExpired
		default:
			return body, *epoch, nil
		}
		select {
		case <-ctx.Done():
			return nil, 0, errors.Join(ctx.Err(), lastPollErr, closeStateRequest(ctx, pool, request))
		case <-ticker.C:
		}
	}
}
