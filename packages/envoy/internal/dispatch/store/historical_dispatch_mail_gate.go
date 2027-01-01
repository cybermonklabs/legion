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
// repeats; they are empty for a row with no permit. BrokerSequence is the recovered replacement of a
// committed bound row. Consumer, Created and Start describe the consumer of a recreated row.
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
	BrokerSequence    uint64
	Consumer          string
	Created           time.Time
	Start             uint64
}

// HistoricalMailGateReport is one read of the custody rows that the historical mail drain gate judges.
// HeldOpen holds the rows with quarantined_at set and no receipt. BoundPresent and BoundGone hold the
// bound rows with no receipt whose permit the broker shows still pending, split by the original in its
// stream generation. BoundCommitted holds the bound rows whose replacement the broker committed and
// whose receipt the gate wrote. Pending, KeptPending and Recreated are the L5 reads. Unknown holds one
// "<stream_id>/<seq>: <reason>" entry for each read that failed or was uncertain. A bound row whose
// permit or original could not be read is in Unknown alone, so it is never counted as 0.
type HistoricalMailGateReport struct {
	HeldOpen, BoundPresent, BoundGone, Pending, KeptPending, Recreated []HistoricalMailGateRow
	BoundCommitted                                                     []HistoricalMailGateRow
	Unknown                                                            []string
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
	return g.historicalMailGate(ctx, client, recreatedSince, true)
}

// HistoricalMailGateAfterStop reads the drain gate again after the last listener of this release
// stopped. It resolves each bound row and lists the held rows, and reads no floor and no kept cursor.
func (g *ControllerDeliveryGate) HistoricalMailGateAfterStop(ctx context.Context, client *bus.Client) (HistoricalMailGateReport, error) {
	return g.historicalMailGate(ctx, client, time.Time{}, false)
}

func (g *ControllerDeliveryGate) historicalMailGate(ctx context.Context, client *bus.Client, recreatedSince time.Time, serving bool) (HistoricalMailGateReport, error) {
	custody, err := g.historicalMailGateCustody(ctx)
	if err != nil {
		return HistoricalMailGateReport{}, err
	}
	read := historicalMailGateRead{client: client, since: recreatedSince, floors: map[string]historicalMailGateFloor{}}
	for _, row := range custody {
		if row.delivered == 0 && row.permit.ID != "" {
			var classified bool
			if row.delivered, classified = g.settleHistoricalMailGateBound(ctx, &read, row); !classified {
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

func (g *ControllerDeliveryGate) historicalMailGateCustody(ctx context.Context) ([]historicalMailGateCustody, error) {
	rows, err := g.pool.Query(ctx, `
		select stream_id, stream_sequence, stream_epoch, subject, data, header_block, stored_at, stored_at_nanos,
			message_id, coalesce(authorization_kind, ''), coalesce(authorization_ref, ''),
			coalesce(destination_subject, ''), coalesce(delivery_stream_id, ''), coalesce(delivery_stream_epoch, 0),
			coalesce(permit_id, ''), coalesce(permit_sequence, 0), coalesce(delivered_sequence, 0),
			quarantined_at is not null
		from public.historical_dispatch_mail
		where quarantined_at is not null or permit_id is not null
		order by stream_id, stream_sequence`)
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
		custody.row.Subject = custody.original.Subject
		custody.original.Sequence = custody.row.Sequence
		custody.original.Time = custody.original.Time.Add(time.Duration(nanos))
		return custody, err
	})
}

func (r *HistoricalMailGateReport) unknown(row HistoricalMailGateRow, reason string, err error) {
	r.Unknown = append(r.Unknown, fmt.Sprintf("%s/%d: %s: %v", row.StreamID, row.Sequence, reason, err))
}

func (g *ControllerDeliveryGate) settleHistoricalMailGateBound(ctx context.Context, read *historicalMailGateRead, custody historicalMailGateCustody) (uint64, bool) {
	broker, cancel := context.WithTimeout(ctx, bus.PublishBound)
	defer cancel()
	committed, err := readHistoricalMailPermit(broker, read.client, custody)
	if err != nil {
		read.report.unknown(custody.row, "read the bound permit", err)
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
	present, err := historicalMailGateOriginal(broker, read.client, custody)
	switch {
	case err != nil:
		read.report.unknown(custody.row, "read the original of the pending permit", err)
		return 0, false
	case present:
		read.report.BoundPresent = append(read.report.BoundPresent, custody.row)
	default:
		read.report.BoundGone = append(read.report.BoundGone, custody.row)
	}
	return 0, true
}

func readHistoricalMailPermit(ctx context.Context, client *bus.Client, custody historicalMailGateCustody) (uint64, error) {
	var effect nats.Msg
	var err error
	if _, kept := bus.HistoricalKeptDispatchRole(custody.original.Subject); kept {
		effect, err = bus.HistoricalKeptMailReplacement(custody.original)
	} else {
		effect, err = bus.HistoricalMailReplacement(custody.row.Destination, custody.original.Data, custody.original.HeaderBlock)
	}
	if err != nil {
		return 0, err
	}
	sequence, err := client.ReadCommittedHistoricalMail(ctx, custody.stream, custody.permit, effect)
	if err == nil || !errors.Is(err, bus.ErrDeliveryPermitLost) {
		return sequence, err
	}
	if err := client.CheckHistoricalMailStream(ctx, custody.stream); err != nil {
		return 0, err
	}
	witness, err := client.LastStoredMessage(ctx, bus.ControllerDeliveryPermits+custody.permit.ID)
	if err != nil {
		return 0, err
	}
	if witness.Sequence != custody.permit.Sequence || string(witness.Data) != string(bus.DeliveryPermitPending) {
		return 0, errors.New("the broker permit neither committed this replacement nor stays pending")
	}
	if err := client.CheckHistoricalMailStream(ctx, custody.stream); err != nil {
		return 0, err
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
	if !r.since.IsZero() && floor.Created != nil && floor.Created.After(r.since) && floor.Start <= custody.row.Sequence {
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
