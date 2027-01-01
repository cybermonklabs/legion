package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// HistoricalMailGateRow is one custody row that the historical mail gate lists. AuthorizationKind,
// AuthorizationRef and Destination are the bound parameters that a rerun of deliver-historical-mail
// repeats; they are empty for a row with no permit. Permit is the bound broker permit whose commit
// writes the receipt. BrokerSequence is the recovered replacement of a committed bound row, or the
// cancellation of a disposed one. Evidence is what the source lane showed for a passed row.
// Consumer, Created and Start describe the consumer of a recreated row.
type HistoricalMailGateRow struct {
	StreamID          string
	Sequence          uint64
	Subject           string
	SessionID         string
	Role              string
	MsgID             string
	AuthorizationKind string
	AuthorizationRef  string
	Destination       string
	Permit            string
	BrokerSequence    uint64
	Consumer          string
	Created           time.Time
	Start             uint64
	Evidence          string
}

// ErrHistoricalMailListenerServes says that a listener of this release answered the floor probe
// while the gate read after the last stop, so a quarantine mark could still be written.
var ErrHistoricalMailListenerServes = errors.New("a listener of this release answers the floor probe, so a quarantine mark can still be written")

// HistoricalMailGateReport is one read of the custody rows that the historical mail drain gate judges.
// HeldOpen holds the rows with quarantined_at set and no receipt. BoundHeld holds the bound rows with
// no receipt whose permit the broker shows still pending and whose original a listener of this
// release held: the stream copy of a held original proves no take, so only a committed replacement or
// a disposition closes such a row. BoundPassed holds the other bound rows with no receipt and a
// pending permit whose session consumer's ACK floor or kept cursor has passed the original, read while
// the listeners of this release serve. Neither is bound to a take: an ACK can follow a drop, and a
// keep expiry settles the cursor with no take. BoundPresent and BoundGone hold the rest, split by the
// original in its stream generation. BoundDisposed holds the bound rows whose permit the broker shows
// canceled, by DisposeHistoricalDispatchMail or by a canceled attempt: no replacement of them can
// commit. BoundCommitted holds the bound rows whose replacement the broker committed and whose receipt
// the gate wrote. Pending, KeptPending and Recreated are the L5 reads; Recreated lists only rows whose
// consumer covers the row's subject, so it is a lower bound. Unknown holds one
// "<stream_id>/<seq>: <reason>" entry for each read that failed or was uncertain. A bound row whose
// permit, original or source lane could not be read is in Unknown alone, so it is never counted as 0.
type HistoricalMailGateReport struct {
	HeldOpen, BoundHeld, BoundPassed, BoundPresent, BoundGone, Pending, KeptPending, Recreated []HistoricalMailGateRow
	BoundCommitted, BoundDisposed                                                              []HistoricalMailGateRow
	Unknown                                                                                    []string
}

type historicalMailGateCustody struct {
	row       HistoricalMailGateRow
	epoch     int64
	original  bus.StoredMessage
	stream    bus.HistoricalMailStream
	permit    bus.DeliveryPermit
	delivered uint64
	held      bool
}

type historicalMailGateFloor struct {
	floor bus.HistoricalMailboxFloor
	err   error
}

type historicalMailGateRead struct {
	client   *bus.Client
	since    time.Time
	boundary *bus.HistoricalMailBoundary
	floors   map[string]historicalMailGateFloor
	report   HistoricalMailGateReport
}

// HistoricalMailGate reads the drain gate while the listeners of this release serve: it resolves each
// bound row, lists the held rows, and reads the session floor or kept cursor of each delivered row
// whose original can still reach a session. When recreatedSince is not zero, it also lists each held
// or delivered direct row whose session consumer was created after recreatedSince at or below the row.
func (g *ControllerDeliveryGate) HistoricalMailGate(ctx context.Context, client *bus.Client, recreatedSince time.Time) (HistoricalMailGateReport, error) {
	return g.historicalMailGate(ctx, g.pool, client, recreatedSince, true)
}

// HistoricalMailGateAfterStop reads the drain gate again after the last listener of this release
// stopped. In one transaction it takes HistoricalMailMarkFence alone, so each quarantine mark that
// proved a listener served has committed and no other can take the fence; it proves that no listener
// of this release answers the floor probe, reads the rows, and proves it again before the fence ends.
// Only a NATS no-responders answer proves that none answers: ErrHistoricalMailListenerServes says that
// one answered, and any other failed probe is an error. It resolves each bound row and lists the held
// rows, and reads no floor and no kept cursor.
func (g *ControllerDeliveryGate) HistoricalMailGateAfterStop(ctx context.Context, client *bus.Client) (HistoricalMailGateReport, error) {
	var report HistoricalMailGateReport
	err := pgx.BeginFunc(ctx, g.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, HistoricalMailMarkFence); err != nil {
			return fmt.Errorf("wait for the quarantine marks in flight: %w", err)
		}
		if err := proveNoHistoricalMailFloor(ctx, client); err != nil {
			return err
		}
		var err error
		if report, err = g.historicalMailGate(ctx, tx, client, time.Time{}, false); err != nil {
			return err
		}
		return proveNoHistoricalMailFloor(ctx, client)
	})
	if err != nil {
		return HistoricalMailGateReport{}, err
	}
	return report, nil
}

func proveNoHistoricalMailFloor(ctx context.Context, client *bus.Client) error {
	broker, cancel := context.WithTimeout(ctx, bus.PublishBound)
	defer cancel()
	stream, err := client.HistoricalMailStreamFromLeader(broker)
	if err != nil {
		return fmt.Errorf("read the notification stream: %w", err)
	}
	switch err := client.ProbeHistoricalMailFloor(broker, stream.ID); {
	case err == nil:
		return ErrHistoricalMailListenerServes
	case !errors.Is(err, nats.ErrNoResponders):
		return fmt.Errorf("probe the listeners' floor queue: only no responders proves that no listener serves: %w", err)
	}
	return nil
}

type historicalMailGateQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func (g *ControllerDeliveryGate) historicalMailGate(ctx context.Context, q historicalMailGateQuerier, client *bus.Client, recreatedSince time.Time, serving bool) (HistoricalMailGateReport, error) {
	custody, err := readHistoricalMailGateCustody(ctx, q)
	if err != nil {
		return HistoricalMailGateReport{}, err
	}
	read := historicalMailGateRead{client: client, since: recreatedSince, floors: map[string]historicalMailGateFloor{}}
	for _, row := range custody {
		if row.delivered == 0 && row.permit.ID != "" {
			var open bool
			if row.delivered, open = g.settleHistoricalMailGateBound(ctx, &read, row, serving); !open {
				continue
			}
		}
		if row.held && row.delivered == 0 {
			read.report.HeldOpen = append(read.report.HeldOpen, row.row)
		}
		if serving {
			read.pending(ctx, row)
		}
	}
	return read.report, nil
}

const historicalMailGateColumns = `
		select stream_id, stream_sequence, stream_epoch, subject, data, header_block, stored_at, stored_at_nanos,
			message_id, coalesce(authorization_kind, ''), coalesce(authorization_ref, ''),
			coalesce(destination_subject, ''), coalesce(delivery_stream_id, ''), coalesce(delivery_stream_epoch, 0),
			coalesce(permit_id, ''), coalesce(permit_sequence, 0), coalesce(delivered_sequence, 0),
			quarantined_at is not null
		from public.historical_dispatch_mail`

func readHistoricalMailGateCustody(ctx context.Context, q historicalMailGateQuerier) ([]historicalMailGateCustody, error) {
	return queryHistoricalMailGateCustody(ctx, q, historicalMailGateColumns+`
		where quarantined_at is not null or permit_id is not null
		order by stream_id, stream_sequence`)
}

func queryHistoricalMailGateCustody(ctx context.Context, q historicalMailGateQuerier, sql string, args ...any) ([]historicalMailGateCustody, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (historicalMailGateCustody, error) {
		var custody historicalMailGateCustody
		var nanos int
		err := row.Scan(&custody.row.StreamID, &custody.row.Sequence, &custody.epoch, &custody.original.Subject,
			&custody.original.Data, &custody.original.HeaderBlock, &custody.original.Time, &nanos,
			&custody.row.MsgID, &custody.row.AuthorizationKind, &custody.row.AuthorizationRef,
			&custody.row.Destination, &custody.stream.ID, &custody.stream.Epoch,
			&custody.permit.ID, &custody.permit.Sequence, &custody.delivered, &custody.held)
		custody.row.Subject, custody.row.Permit = custody.original.Subject, custody.permit.ID
		custody.original.Sequence = custody.row.Sequence
		custody.original.Time = custody.original.Time.Add(time.Duration(nanos))
		return custody, err
	})
}

// ErrHistoricalMailDispositionPermit says that the named permit is not the permit bound to the row.
var ErrHistoricalMailDispositionPermit = errors.New("the named permit is not the permit bound to this custody row")

// HistoricalMailDisposition is what DisposeHistoricalDispatchMail found. Canceled is the broker
// sequence of the permit's cancellation. Committed is the replacement's broker sequence when the
// permit committed first; its receipt is then written and nothing is disposed.
type HistoricalMailDisposition struct {
	Canceled, Committed uint64
}

// DisposeHistoricalDispatchMail records an operator's disposition of one bound row. It cancels the
// row's pending broker permit, so no replacement of the row can commit and deliver-historical-mail
// refuses every rerun of it. The cancellation is the record, bound to the permit, that the gate reads
// while the listeners serve and after they stop. A permit that committed first gets its receipt.
func (g *ControllerDeliveryGate) DisposeHistoricalDispatchMail(ctx context.Context, client *bus.Client, streamID string, sequence uint64, permitID string) (HistoricalMailDisposition, error) {
	rows, err := queryHistoricalMailGateCustody(ctx, g.pool, historicalMailGateColumns+`
		where stream_id = $1 and stream_sequence = $2`, streamID, sequence)
	if err != nil {
		return HistoricalMailDisposition{}, err
	}
	if len(rows) == 0 {
		return HistoricalMailDisposition{}, ErrHistoricalDispatchMailAbsent
	}
	custody := rows[0]
	if custody.permit.ID == "" || custody.permit.ID != permitID {
		return HistoricalMailDisposition{}, fmt.Errorf("%w: it holds %q", ErrHistoricalMailDispositionPermit, custody.permit.ID)
	}
	if custody.delivered != 0 {
		return HistoricalMailDisposition{Committed: custody.delivered}, nil
	}
	broker, cancel := context.WithTimeout(ctx, 2*bus.PublishBound)
	defer cancel()
	committed, canceled, err := readHistoricalMailPermit(broker, client, custody)
	if err == nil && committed == 0 && canceled == 0 {
		if _, err = client.ResolveDeliveryPermit(broker, custody.permit); err == nil {
			committed, canceled, err = readHistoricalMailPermit(broker, client, custody)
		}
	}
	switch {
	case err != nil:
		return HistoricalMailDisposition{}, err
	case canceled != 0:
		return HistoricalMailDisposition{Canceled: canceled}, nil
	case committed == 0:
		return HistoricalMailDisposition{}, errors.New("the broker permit is neither canceled nor committed")
	}
	in := HistoricalDispatchMailDelivery{StreamID: streamID, Sequence: sequence}
	if _, err := g.finishHistoricalMailAttempt(ctx, in, historicalMailAttempt{permit: custody.permit}, committed); err != nil {
		return HistoricalMailDisposition{}, err
	}
	return HistoricalMailDisposition{Committed: committed}, nil
}

func (r *HistoricalMailGateReport) unknown(row HistoricalMailGateRow, reason string, err error) {
	r.Unknown = append(r.Unknown, fmt.Sprintf("%s/%d: %s: %v", row.StreamID, row.Sequence, reason, err))
}

func (g *ControllerDeliveryGate) settleHistoricalMailGateBound(ctx context.Context, read *historicalMailGateRead, custody historicalMailGateCustody, serving bool) (uint64, bool) {
	broker, cancel := context.WithTimeout(ctx, bus.PublishBound)
	defer cancel()
	committed, canceled, err := readHistoricalMailPermit(broker, read.client, custody)
	if err != nil {
		read.report.unknown(custody.row, "read the bound permit", err)
		return 0, false
	}
	if canceled != 0 {
		row := custody.row
		row.BrokerSequence = canceled
		read.report.BoundDisposed = append(read.report.BoundDisposed, row)
		return 0, false
	}
	if committed != 0 {
		in := HistoricalDispatchMailDelivery{StreamID: custody.row.StreamID, Sequence: custody.row.Sequence}
		if _, err := g.finishHistoricalMailAttempt(ctx, in, historicalMailAttempt{permit: custody.permit}, committed); err != nil {
			read.report.unknown(custody.row, fmt.Sprintf("write the receipt for broker sequence %d", committed), err)
			return 0, false
		}
		row := custody.row
		row.BrokerSequence = committed
		read.report.BoundCommitted = append(read.report.BoundCommitted, row)
		return committed, true
	}
	if custody.held {
		read.report.BoundHeld = append(read.report.BoundHeld, custody.row)
		return 0, true
	}
	present, err := historicalMailGateOriginal(broker, read.client, custody)
	if err != nil {
		read.report.unknown(custody.row, "read the original of the pending permit", err)
		return 0, false
	}
	if serving {
		evidence, ok := read.passed(ctx, custody)
		if !ok {
			return 0, false
		}
		if evidence != "" {
			row := custody.row
			row.Evidence = evidence
			read.report.BoundPassed = append(read.report.BoundPassed, row)
			return 0, true
		}
	}
	if present {
		read.report.BoundPresent = append(read.report.BoundPresent, custody.row)
	} else {
		read.report.BoundGone = append(read.report.BoundGone, custody.row)
	}
	return 0, true
}

func (r *historicalMailGateRead) passed(ctx context.Context, custody historicalMailGateCustody) (string, bool) {
	if role, kept := bus.HistoricalKeptDispatchRole(custody.original.Subject); kept {
		broker, cancel := context.WithTimeout(ctx, bus.PublishBound)
		defer cancel()
		source := bus.HistoricalMailStream{ID: custody.row.StreamID, Epoch: custody.epoch}
		cursor, err := r.client.ReadHistoricalKeptMailCursor(broker, source, custody.original)
		if err == nil && !cursor.Pending && !cursor.Settled {
			err = errors.New("a forward or an expiry claim of this copy is open, so the cursor is uncertain")
		}
		if err != nil {
			r.report.unknown(custody.row, "read the kept cursor of role "+role, err)
			return "", false
		}
		if !cursor.Settled {
			return "", true
		}
		return fmt.Sprintf("the kept cursor of role %s settled it at %d; a keep expiry settles it with no take", role, cursor.Sequence), true
	}
	session, direct := bus.HistoricalDirectMailboxSession(custody.original.Subject)
	if !direct {
		r.report.unknown(custody.row, "read the source lane", errors.New("the original names no session mailbox and no kept role"))
		return "", false
	}
	floor, err := r.floor(ctx, session)
	if err == nil && !floor.Covers(custody.original.Subject, custody.row.Sequence) {
		err = fmt.Errorf("the consumer of session %s does not cover %s", session, custody.original.Subject)
	}
	if err != nil {
		r.report.unknown(custody.row, "read the floor of session "+session, err)
		return "", false
	}
	if floor.AckFloor < custody.row.Sequence {
		return "", true
	}
	return fmt.Sprintf("the ACK floor %d of session %s consumer %s passed it; an ACK can follow a drop", floor.AckFloor, session, floor.Name), true
}

func readHistoricalMailPermit(ctx context.Context, client *bus.Client, custody historicalMailGateCustody) (committed, canceled uint64, err error) {
	var effect nats.Msg
	if _, kept := bus.HistoricalKeptDispatchRole(custody.original.Subject); kept {
		effect, err = bus.HistoricalKeptMailReplacement(custody.original)
	} else {
		effect, err = bus.HistoricalMailReplacement(custody.row.Destination, custody.original.Data, custody.original.HeaderBlock)
	}
	if err != nil {
		return 0, 0, err
	}
	sequence, err := client.ReadCommittedHistoricalMail(ctx, custody.stream, custody.permit, effect)
	if err == nil || !errors.Is(err, bus.ErrDeliveryPermitLost) {
		return sequence, 0, err
	}
	if err := client.CheckHistoricalMailStream(ctx, custody.stream); err != nil {
		return 0, 0, err
	}
	canceled, err = historicalMailPermitCanceled(ctx, client, custody.permit)
	if err != nil {
		return 0, 0, err
	}
	if err := client.CheckHistoricalMailStream(ctx, custody.stream); err != nil {
		return 0, 0, err
	}
	return 0, canceled, nil
}

func historicalMailPermitCanceled(ctx context.Context, client *bus.Client, permit bus.DeliveryPermit) (uint64, error) {
	witness, err := client.LastStoredMessage(ctx, bus.ControllerDeliveryPermits+permit.ID)
	if err != nil {
		return 0, err
	}
	switch {
	case witness.Sequence > permit.Sequence && string(witness.Data) == string(bus.DeliveryPermitCanceled):
		return witness.Sequence, nil
	case witness.Sequence != permit.Sequence || string(witness.Data) != string(bus.DeliveryPermitPending):
		return 0, errors.New("the broker permit neither committed this replacement nor stays pending")
	}
	return 0, nil
}

func historicalMailGateOriginal(ctx context.Context, client *bus.Client, custody historicalMailGateCustody) (bool, error) {
	source := bus.HistoricalMailStream{ID: custody.row.StreamID, Epoch: custody.epoch}
	if err := client.CheckHistoricalMailStream(ctx, source); err != nil {
		return false, err
	}
	gone, err := client.HistoricalMailOriginalGone(ctx, source, custody.row.Sequence)
	if err != nil || gone {
		return false, err
	}
	stored, err := client.StoredCopyAt(ctx, custody.row.Sequence)
	if err != nil {
		return false, err
	}
	if stored.Subject != custody.original.Subject || !bytes.Equal(stored.Data, custody.original.Data) {
		return false, errors.New("the stored message at this sequence is not the custody copy")
	}
	if err := client.CheckHistoricalMailStream(ctx, source); err != nil {
		return false, err
	}
	return true, nil
}

func (r *historicalMailGateRead) pending(ctx context.Context, custody historicalMailGateCustody) {
	if role, kept := bus.HistoricalKeptDispatchRole(custody.original.Subject); kept {
		if custody.delivered != 0 {
			r.keptPending(ctx, custody, role)
		}
		return
	}
	session, direct := bus.HistoricalDirectMailboxSession(custody.original.Subject)
	if !direct || (custody.delivered == 0 && (r.since.IsZero() || !custody.held)) {
		return
	}
	broker, cancel := context.WithTimeout(ctx, bus.PublishBound)
	defer cancel()
	present, err := historicalMailGateOriginal(broker, r.client, custody)
	if err != nil {
		r.report.unknown(custody.row, "read the original", err)
		return
	}
	if !present {
		return
	}
	floor, err := r.floor(ctx, session)
	if err != nil {
		r.report.unknown(custody.row, "read the floor of session "+session, err)
		return
	}
	row := custody.row
	row.SessionID = session
	if custody.delivered != 0 && floor.Covers(custody.original.Subject, custody.row.Sequence) && floor.AckFloor < custody.row.Sequence {
		r.report.Pending = append(r.report.Pending, row)
	}
	if r.since.IsZero() {
		return
	}
	switch {
	case floor.Created == nil:
		r.report.unknown(custody.row, "read the recreation of session "+session,
			fmt.Errorf("the floor from %q names no live consumer, so a consumer made and deleted after %s cannot be read", floor.Source, r.since.UTC().Format(time.RFC3339Nano)))
	case floor.Created.After(r.since) && floor.Start <= custody.row.Sequence && floor.Covers(custody.original.Subject, custody.row.Sequence):
		row.Consumer, row.Created, row.Start = floor.Name, *floor.Created, floor.Start
		r.report.Recreated = append(r.report.Recreated, row)
	}
}

func (r *historicalMailGateRead) keptPending(ctx context.Context, custody historicalMailGateCustody, role string) {
	broker, cancel := context.WithTimeout(ctx, bus.PublishBound)
	defer cancel()
	source := bus.HistoricalMailStream{ID: custody.row.StreamID, Epoch: custody.epoch}
	cursor, err := r.client.ReadHistoricalKeptMailCursor(broker, source, custody.original)
	switch {
	case err != nil:
		r.report.unknown(custody.row, "read the kept cursor of role "+role, err)
	case cursor.Pending:
		row := custody.row
		row.Role = role
		r.report.KeptPending = append(r.report.KeptPending, row)
	case !cursor.Settled:
		r.report.unknown(custody.row, "read the kept cursor of role "+role,
			errors.New("a forward or an expiry claim of this copy is open, so the cursor is uncertain"))
	}
}

func (r *historicalMailGateRead) floor(ctx context.Context, session string) (bus.HistoricalMailboxFloor, error) {
	if read, ok := r.floors[session]; ok {
		return read.floor, read.err
	}
	if r.boundary == nil {
		broker, cancel := context.WithTimeout(ctx, bus.PublishBound)
		boundary, err := r.client.HistoricalMailInventoryBoundary(broker)
		cancel()
		if err != nil {
			return bus.HistoricalMailboxFloor{}, fmt.Errorf("read the notification stream boundary: %w", err)
		}
		r.boundary = &boundary
	}
	broker, cancel := context.WithTimeout(ctx, bus.PublishBound)
	defer cancel()
	floor, err := r.client.RequestHistoricalMailboxFloor(broker, bus.HistoricalMailFloorRequest{
		StreamID: r.boundary.StreamID, SessionID: session, Last: r.boundary.LastSequence,
	})
	r.floors[session] = historicalMailGateFloor{floor: floor, err: err}
	return floor, err
}
