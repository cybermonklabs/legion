package store

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

// ErrControllerDeliveryUninitialized means the store has no verified snapshot of controller claims.
var ErrControllerDeliveryUninitialized = errors.New("controller delivery projection is not initialized")

// ErrControllerDeliveryPending means a fixed claim operation already touches the recipient.
var ErrControllerDeliveryPending = errors.New("controller claim change is pending for the recipient")

// ErrControllerDeliveryMember means the recipient currently holds a controller role.
var ErrControllerDeliveryMember = errors.New("recipient holds a controller role")

// ErrControllerDeliveryStale means the recipient's eligibility epoch has changed.
var ErrControllerDeliveryStale = errors.New("controller delivery epoch changed")

// ErrControllerDeliveryPermit means no reservation can be made or settled with the supplied permit.
var ErrControllerDeliveryPermit = errors.New("controller delivery permit is invalid or does not match the reservation")

// ErrControllerClaimConflict means the claim operation disagrees with the projected or recorded claim.
var ErrControllerClaimConflict = errors.New("controller claim change conflicts with the stored state")

// ErrControllerClaimCompleted means the operation already has a recorded outcome and must not be issued again.
var ErrControllerClaimCompleted = errors.New("controller claim change is already complete")

// ErrControllerClaimReservations means the claim still owes terminal broker evidence for at least one permit.
var ErrControllerClaimReservations = errors.New("controller claim change has unresolved delivery reservations")

// ControllerDeliveryGate orders routine deliveries and role changes. Its write transactions lock
// one row until commit. The broker calls run after commit, while durable rows record their obligations.
type ControllerDeliveryGate struct {
	pool *Pool
}

// NewControllerDeliveryGate opens the gate over the Dispatch database pool.
func NewControllerDeliveryGate(pool *Pool) *ControllerDeliveryGate {
	return &ControllerDeliveryGate{pool: pool}
}

const controllerDeliveryInitialized = `select initialized from public.controller_delivery_projection where singleton`

func controllerProjectionReady(row pgx.Row) (bool, error) {
	var ready bool
	err := row.Scan(&ready)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrControllerDeliveryUninitialized
	}
	return ready, err
}

func (g *ControllerDeliveryGate) write(ctx context.Context, write func(pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, g.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		ready, err := controllerProjectionReady(tx.QueryRow(ctx, controllerDeliveryInitialized+` for update`))
		if err != nil {
			return err
		}
		if !ready {
			return ErrControllerDeliveryUninitialized
		}
		return write(tx)
	})
}

// Initialize installs a snapshot once. The caller must hold off authoritative claim writers
// while taking and installing the snapshot. A later call preserves the installed projection.
func (g *ControllerDeliveryGate) Initialize(ctx context.Context, holders map[string]string) error {
	return pgx.BeginTxFunc(ctx, g.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		ready, err := controllerProjectionReady(tx.QueryRow(ctx, controllerDeliveryInitialized+` for update`))
		if err != nil || ready {
			return err
		}
		roles := make([]string, 0, len(holders))
		sessions := make([]string, 0, len(holders))
		for role, holder := range holders {
			if role == "" {
				return ErrControllerClaimConflict
			}
			if holder != "" {
				roles = append(roles, role)
				sessions = append(sessions, holder)
			}
		}
		if _, err := tx.Exec(ctx, `
			insert into public.controller_delivery_memberships (role, session_id)
			select * from unnest($1::text[], $2::text[])
		`, roles, sessions); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `update public.controller_delivery_projection set initialized = true where singleton`)
		return err
	})
}

const controllerDeliveryStateFields = `
	coalesce((select epoch from public.controller_delivery_epochs where session_id = $1), 1::bigint),
	exists (select from public.controller_delivery_memberships where session_id = $1),
	exists (select from public.controller_delivery_claim_changes where observed_holder is null and (old_holder = $1 or new_holder = $1))`

// State reads the recipient's epoch, membership and pending changes in one database snapshot.
func (g *ControllerDeliveryGate) State(ctx context.Context, sessionID string) (listenerwire.ControllerDeliveryState, error) {
	return scanControllerDeliveryState(g.pool.QueryRow(ctx, controllerDeliveryStateSQL, sessionID))
}

const controllerDeliveryStateSQL = `select initialized, ` + controllerDeliveryStateFields + `
		from public.controller_delivery_projection where singleton`

// WithLockedState keeps membership changes ordered with a decision based on one session's state.
func (g *ControllerDeliveryGate) WithLockedState(ctx context.Context, sessionID string, apply func(listenerwire.ControllerDeliveryState) error) error {
	return g.write(ctx, func(tx pgx.Tx) error {
		state, err := scanControllerDeliveryState(tx.QueryRow(ctx, controllerDeliveryStateSQL, sessionID))
		if err != nil {
			return err
		}
		return apply(state)
	})
}

func scanControllerDeliveryState(row pgx.Row) (listenerwire.ControllerDeliveryState, error) {
	var state listenerwire.ControllerDeliveryState
	var ready bool
	err := row.Scan(&ready, &state.Epoch, &state.Controller, &state.Pending)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !ready) {
		return listenerwire.ControllerDeliveryState{}, ErrControllerDeliveryUninitialized
	}
	if err != nil {
		return listenerwire.ControllerDeliveryState{}, err
	}
	return state, nil
}

func controllerPermitValid(permit bus.DeliveryPermit) bool {
	return permit.Sequence != 0 && bus.ConcreteSubject(permit.ID) && !strings.ContainsRune(permit.ID, '.')
}

// Reserve admits a routine delivery only at the recipient's current ordinary epoch. Only the
// original, still-unresolved binding can be retried with the same permit ID.
func (g *ControllerDeliveryGate) Reserve(ctx context.Context, sessionID string, epoch uint64, permit bus.DeliveryPermit) error {
	if sessionID == "" || !controllerPermitValid(permit) {
		return ErrControllerDeliveryPermit
	}
	return g.write(ctx, func(tx pgx.Tx) error {
		var state listenerwire.ControllerDeliveryState
		if err := tx.QueryRow(ctx, `select `+controllerDeliveryStateFields, sessionID).
			Scan(&state.Epoch, &state.Controller, &state.Pending); err != nil {
			return err
		}
		switch {
		case state.Pending:
			return ErrControllerDeliveryPending
		case state.Epoch != epoch:
			return ErrControllerDeliveryStale
		case state.Controller:
			return ErrControllerDeliveryMember
		}
		inserted, err := tx.Exec(ctx, `
			insert into public.controller_delivery_reservations (permit_id, permit_sequence, session_id, epoch)
			values ($1, $2, $3, $4) on conflict (permit_id) do nothing
		`, permit.ID, permit.Sequence, sessionID, epoch)
		if err != nil || inserted.RowsAffected() == 1 {
			return err
		}
		var matches bool
		if err := tx.QueryRow(ctx, `
			select exists (select from public.controller_delivery_reservations
				where permit_id = $1 and permit_sequence = $2 and session_id = $3 and epoch = $4 and result is null)
		`, permit.ID, permit.Sequence, sessionID, epoch).Scan(&matches); err != nil {
			return err
		}
		if !matches {
			return ErrControllerDeliveryPermit
		}
		return nil
	})
}

// FinishReservation records the original permit's verified terminal broker result. Keeping the
// binding after settlement prevents the ID from authorizing a different recipient or sequence.
func (g *ControllerDeliveryGate) FinishReservation(ctx context.Context, permit bus.DeliveryPermit, result bus.DeliveryPermitResult) error {
	if !controllerPermitValid(permit) || (result != bus.DeliveryPermitCommitted && result != bus.DeliveryPermitCanceled) {
		return ErrControllerDeliveryPermit
	}
	return g.write(ctx, func(tx pgx.Tx) error {
		var prior *string
		err := tx.QueryRow(ctx, `
			select result from public.controller_delivery_reservations where permit_id = $1 and permit_sequence = $2
		`, permit.ID, permit.Sequence).Scan(&prior)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrControllerDeliveryPermit
		}
		if err != nil {
			return err
		}
		if prior != nil {
			if *prior != string(result) {
				return ErrControllerDeliveryPermit
			}
			return nil
		}
		_, err = tx.Exec(ctx, `update public.controller_delivery_reservations set result = $2 where permit_id = $1`, permit.ID, string(result))
		return err
	})
}

const readControllerClaimChange = `
	select operation_id, role, kv_key, expected_revision, old_holder, new_holder, value, headers, delete_marker, observed_holder
	from public.controller_delivery_claim_changes`

func scanControllerClaimChange(row pgx.Row) (listenerwire.ControllerClaimChange, *string, error) {
	var change listenerwire.ControllerClaimChange
	var observed *string
	err := row.Scan(&change.ID, &change.Role, &change.Key, &change.Revision, &change.OldHolder, &change.NewHolder,
		&change.Value, &change.Headers, &change.Delete, &observed)
	return change, observed, err
}

func sameControllerClaimChange(a, b listenerwire.ControllerClaimChange) bool {
	return a.ID == b.ID && a.Role == b.Role && a.Key == b.Key && a.Revision == b.Revision &&
		a.OldHolder == b.OldHolder && a.NewHolder == b.NewHolder && a.Delete == b.Delete &&
		bytes.Equal(a.Value, b.Value) && maps.EqualFunc(a.Headers, b.Headers, slices.Equal[[]string])
}

func controllerClaimHolders(change listenerwire.ControllerClaimChange) []string {
	var holders []string
	if change.OldHolder != "" {
		holders = append(holders, change.OldHolder)
	}
	if change.NewHolder != "" && change.NewHolder != change.OldHolder {
		holders = append(holders, change.NewHolder)
	}
	return holders
}

const unresolvedControllerReservations = `from public.controller_delivery_reservations where result is null and session_id = any($1::text[])`

func readControllerReservations(ctx context.Context, tx pgx.Tx, holders []string) ([]listenerwire.ControllerDeliveryReservation, error) {
	rows, err := tx.Query(ctx, `select permit_id, permit_sequence, session_id, epoch `+unresolvedControllerReservations+` order by permit_id`, holders)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (listenerwire.ControllerDeliveryReservation, error) {
		var reservation listenerwire.ControllerDeliveryReservation
		err := row.Scan(&reservation.Permit.ID, &reservation.Permit.Sequence, &reservation.SessionID, &reservation.Epoch)
		return reservation, err
	})
}

// BeginClaimChange records the exact role mutation before it may be sent to the broker. Its
// caller must settle every returned permit before issuing that mutation.
func (g *ControllerDeliveryGate) BeginClaimChange(ctx context.Context, change listenerwire.ControllerClaimChange) ([]listenerwire.ControllerDeliveryReservation, error) {
	if change.ID == "" || change.Role == "" || change.Key == "" ||
		(change.Delete && (change.Revision == 0 || change.NewHolder != "" || len(change.Value) != 0)) ||
		(!change.Delete && len(change.Value) == 0) {
		return nil, ErrControllerClaimConflict
	}
	var reservations []listenerwire.ControllerDeliveryReservation
	err := g.write(ctx, func(tx pgx.Tx) error {
		stored, observed, err := scanControllerClaimChange(tx.QueryRow(ctx, readControllerClaimChange+` where operation_id = $1`, change.ID))
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			if err := insertControllerClaimChange(ctx, tx, change); err != nil {
				return err
			}
		case err != nil:
			return err
		case !sameControllerClaimChange(stored, change):
			return ErrControllerClaimConflict
		case observed != nil:
			return ErrControllerClaimCompleted
		}
		reservations, err = readControllerReservations(ctx, tx, controllerClaimHolders(change))
		return err
	})
	if err != nil {
		return nil, err
	}
	return reservations, nil
}

func insertControllerClaimChange(ctx context.Context, tx pgx.Tx, change listenerwire.ControllerClaimChange) error {
	inserted, err := tx.Exec(ctx, `
		insert into public.controller_delivery_claim_changes
			(operation_id, role, kv_key, expected_revision, old_holder, new_holder, value, headers, delete_marker)
		select $1, $2, $3, $4, $5, $6, $7, $8, $9
		where $5 = coalesce((select session_id from public.controller_delivery_memberships where role = $2), '')
		on conflict do nothing
	`, change.ID, change.Role, change.Key, change.Revision, change.OldHolder, change.NewHolder, change.Value, change.Headers, change.Delete)
	if err != nil {
		return err
	}
	if inserted.RowsAffected() != 1 {
		return ErrControllerClaimConflict
	}
	return nil
}

// PendingClaimChange reads the exact operation and unresolved permits for one role. A nil
// result means no change is pending for the role in an initialized projection.
func (g *ControllerDeliveryGate) PendingClaimChange(ctx context.Context, role string) (*listenerwire.ControllerPendingClaimChange, error) {
	if role == "" {
		return nil, ErrControllerClaimConflict
	}
	changes, err := g.pendingClaimChanges(ctx, role)
	if err != nil || len(changes) == 0 {
		return nil, err
	}
	return &changes[0], nil
}

// PendingClaimChanges finds every unfinished operation and its unresolved permits after a restart.
func (g *ControllerDeliveryGate) PendingClaimChanges(ctx context.Context) ([]listenerwire.ControllerPendingClaimChange, error) {
	return g.pendingClaimChanges(ctx, "")
}

func (g *ControllerDeliveryGate) pendingClaimChanges(ctx context.Context, role string) ([]listenerwire.ControllerPendingClaimChange, error) {
	var pending []listenerwire.ControllerPendingClaimChange
	err := pgx.BeginTxFunc(ctx, g.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		ready, err := controllerProjectionReady(tx.QueryRow(ctx, controllerDeliveryInitialized))
		if err != nil {
			return err
		}
		if !ready {
			return ErrControllerDeliveryUninitialized
		}
		rows, err := tx.Query(ctx, readControllerClaimChange+`
			where observed_holder is null and ($1 = '' or role = $1) order by role`, role)
		if err != nil {
			return err
		}
		changes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (listenerwire.ControllerClaimChange, error) {
			change, _, err := scanControllerClaimChange(row)
			return change, err
		})
		if err != nil || len(changes) == 0 {
			return err
		}
		var holders []string
		for _, change := range changes {
			holders = append(holders, controllerClaimHolders(change)...)
		}
		reservations, err := readControllerReservations(ctx, tx, holders)
		if err != nil {
			return err
		}
		byHolder := make(map[string][]listenerwire.ControllerDeliveryReservation)
		for _, reservation := range reservations {
			byHolder[reservation.SessionID] = append(byHolder[reservation.SessionID], reservation)
		}
		for _, change := range changes {
			item := listenerwire.ControllerPendingClaimChange{Change: change}
			for _, holder := range controllerClaimHolders(change) {
				item.Reservations = append(item.Reservations, byHolder[holder]...)
			}
			pending = append(pending, item)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return pending, nil
}

// CompleteClaimChange applies the holder observed after the fixed broker mutation commits or
// its expected revision is proven no longer usable. An observation of a different holder leaves
// the operation pending because that holder's reservations were never barred by this change.
func (g *ControllerDeliveryGate) CompleteClaimChange(ctx context.Context, role, operationID, observedHolder string) error {
	return g.write(ctx, func(tx pgx.Tx) error {
		change, observed, err := scanControllerClaimChange(tx.QueryRow(ctx, readControllerClaimChange+` where operation_id = $1 and role = $2`, operationID, role))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrControllerClaimConflict
		}
		if err != nil {
			return err
		}
		if observed != nil {
			if *observed != observedHolder {
				return ErrControllerClaimConflict
			}
			return nil
		}
		holders := controllerClaimHolders(change)
		if observedHolder != change.OldHolder && observedHolder != change.NewHolder {
			return ErrControllerClaimConflict
		}
		var unresolved bool
		if err := tx.QueryRow(ctx, `select exists (select `+unresolvedControllerReservations+`)`, holders).Scan(&unresolved); err != nil {
			return err
		}
		if unresolved {
			return ErrControllerClaimReservations
		}
		if observedHolder != change.OldHolder {
			if err := projectControllerClaimChange(ctx, tx, role, observedHolder, holders); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `
			update public.controller_delivery_claim_changes set observed_holder = $2 where operation_id = $1
		`, operationID, observedHolder)
		return err
	})
}

func projectControllerClaimChange(ctx context.Context, tx pgx.Tx, role, holder string, affected []string) error {
	if holder == "" {
		if _, err := tx.Exec(ctx, `delete from public.controller_delivery_memberships where role = $1`, role); err != nil {
			return err
		}
	} else {
		if _, err := tx.Exec(ctx, `
			insert into public.controller_delivery_memberships (role, session_id) values ($1, $2)
			on conflict (role) do update set session_id = excluded.session_id
		`, role, holder); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `
		insert into public.controller_delivery_epochs as epochs (session_id, epoch)
		select session_id, 2 from unnest($1::text[]) as affected(session_id)
		on conflict (session_id) do update set epoch = epochs.epoch + 1
	`, affected)
	return err
}
