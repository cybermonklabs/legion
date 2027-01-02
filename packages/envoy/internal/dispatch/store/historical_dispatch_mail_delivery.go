package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
)

var (
	// ErrHistoricalDispatchMailAbsent means the named copy is missing from durable custody.
	ErrHistoricalDispatchMailAbsent = errors.New("the historical Dispatch copy is absent from custody")
	// ErrHistoricalDispatchMailDenied means the request lacks a valid authorization or destination.
	ErrHistoricalDispatchMailDenied = errors.New("historical mail delivery authorization refused")
	// ErrHistoricalDispatchMailUnknown means a bound delivery has no readable terminal proof.
	ErrHistoricalDispatchMailUnknown = errors.New("UNKNOWN: the bound historical mail delivery has no confirmed outcome")
)

// HistoricalDispatchMailDelivery is the privileged operator's attestation for one saved copy.
type HistoricalDispatchMailDelivery struct {
	StreamID             string
	Sequence             uint64
	DestinationSessionID string
	AuthorizationKind    string
	AuthorizationRef     string
	Operator             string
}

// HistoricalDispatchMailDeliveryResult reports the replacement's permanent terminal state.
type HistoricalDispatchMailDeliveryResult struct {
	Sequence         uint64
	AlreadyDelivered bool
}

// Validate checks that an attestation identifies a copy, its operator and the recorded decision.
func (in HistoricalDispatchMailDelivery) Validate() error {
	clean := func(s string, limit int) bool {
		return s != "" && len(s) <= limit && utf8.ValidString(s) && strings.IndexFunc(s, func(r rune) bool {
			return unicode.IsControl(r) || unicode.IsSpace(r)
		}) == -1
	}
	if !clean(in.StreamID, 128) || in.Sequence == 0 || in.Sequence > math.MaxInt64 || !clean(in.Operator, 320) ||
		!clean(in.AuthorizationRef, 2048) || (in.AuthorizationKind != "verified-deliberate" && in.AuthorizationKind != "owner-disposition") {
		return ErrHistoricalDispatchMailDenied
	}
	ref, err := url.Parse(in.AuthorizationRef)
	if err != nil || (ref.Scheme != "https" && ref.Scheme != "dispatch") || ref.Host == "" || ref.Path == "" || ref.User != nil || ref.RawQuery != "" {
		return ErrHistoricalDispatchMailDenied
	}
	if in.DestinationSessionID != "" {
		session, direct := bus.HistoricalDirectMailboxSession(contracts.LegacyAgentSubject(in.DestinationSessionID))
		if !direct || session != in.DestinationSessionID {
			return ErrHistoricalDispatchMailDenied
		}
	}
	return nil
}

type historicalMailAttempt struct {
	original         bus.StoredMessage
	sourceEpoch      int64
	effect           nats.Msg
	stream           bus.HistoricalMailStream
	permit           bus.DeliveryPermit
	handoverRole     string
	handoverSequence uint64
	delivered        uint64
	created          bool
}

// DeliverHistoricalDispatchMail binds one permit across all attempts and records its exact effect.
// A retry may commit the same permit while the broker proves it is still pending.
func (g *ControllerDeliveryGate) DeliverHistoricalDispatchMail(ctx context.Context, client *bus.Client, in HistoricalDispatchMailDelivery) (HistoricalDispatchMailDeliveryResult, error) {
	if err := in.Validate(); err != nil {
		return HistoricalDispatchMailDeliveryResult{}, err
	}
	attempt, err := g.bindHistoricalMailAttempt(ctx, client, in)
	if err != nil {
		if attempt.created {
			return HistoricalDispatchMailDeliveryResult{}, ErrHistoricalDispatchMailUnknown
		}
		return HistoricalDispatchMailDeliveryResult{}, err
	}
	if attempt.delivered != 0 {
		return HistoricalDispatchMailDeliveryResult{Sequence: attempt.delivered, AlreadyDelivered: true}, nil
	}
	var sequence uint64
	if !attempt.created {
		sequence, _ = client.ReadCommittedHistoricalMail(ctx, attempt.stream, attempt.permit, attempt.effect)
	}
	if !attempt.created && sequence == 0 {
		// A permit that the broker shows canceled stores no effect, and can store none: the command
		// binds a new permit, so that the mail is delivered once.
		released, err := g.releaseCanceledHistoricalPermit(ctx, client, in, attempt.permit)
		if err != nil {
			return HistoricalDispatchMailDeliveryResult{}, ErrHistoricalDispatchMailUnknown
		}
		if released {
			if attempt, err = g.bindHistoricalMailAttempt(ctx, client, in); err != nil {
				if attempt.created {
					return HistoricalDispatchMailDeliveryResult{}, ErrHistoricalDispatchMailUnknown
				}
				return HistoricalDispatchMailDeliveryResult{}, err
			}
			if attempt.delivered != 0 {
				return HistoricalDispatchMailDeliveryResult{Sequence: attempt.delivered, AlreadyDelivered: true}, nil
			}
			if !attempt.created {
				sequence, _ = client.ReadCommittedHistoricalMail(ctx, attempt.stream, attempt.permit, attempt.effect)
			}
		}
	}
	if sequence == 0 {
		recorded, sendErr := g.sendBoundHistoricalMail(ctx, client, in, attempt)
		if recorded != 0 && sendErr == nil {
			return HistoricalDispatchMailDeliveryResult{Sequence: recorded, AlreadyDelivered: true}, nil
		}
		sequence, err = client.ReadCommittedHistoricalMail(ctx, attempt.stream, attempt.permit, attempt.effect)
		if err != nil {
			if errors.Is(sendErr, ErrHistoricalDispatchMailDenied) {
				return HistoricalDispatchMailDeliveryResult{}, sendErr
			}
			return HistoricalDispatchMailDeliveryResult{}, ErrHistoricalDispatchMailUnknown
		}
	}
	newlyDelivered, err := g.finishHistoricalMailAttempt(ctx, in, attempt, sequence)
	if err != nil {
		return HistoricalDispatchMailDeliveryResult{}, ErrHistoricalDispatchMailUnknown
	}
	return HistoricalDispatchMailDeliveryResult{Sequence: sequence, AlreadyDelivered: !newlyDelivered}, nil
}

// releaseCanceledHistoricalPermit clears the row's binding where the broker shows its permit
// canceled, under the row's lock and only while the row holds that permit and no delivery. It
// settles a permit that an earlier command left sealed with no verdict.
func (g *ControllerDeliveryGate) releaseCanceledHistoricalPermit(ctx context.Context, client *bus.Client, in HistoricalDispatchMailDelivery, permit bus.DeliveryPermit) (bool, error) {
	var released bool
	err := pgx.BeginTxFunc(ctx, g.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var delivered uint64
		err := tx.QueryRow(ctx, `
			select coalesce(delivered_sequence, 0) from public.historical_dispatch_mail
			where stream_id = $1 and stream_sequence = $2 and permit_id = $3 and permit_sequence = $4 for update`,
			in.StreamID, in.Sequence, permit.ID, permit.Sequence).Scan(&delivered)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && delivered != 0) {
			return nil
		}
		if err != nil {
			return err
		}
		broker, cancel := context.WithTimeout(ctx, 2*bus.PublishBound)
		defer cancel()
		canceled, err := client.SettledHistoricalPermitCanceled(broker, permit)
		if err != nil || !canceled {
			return err
		}
		tag, err := tx.Exec(ctx, `
			update public.historical_dispatch_mail set authorization_kind = null, authorization_ref = null,
				authorized_by = null, authorized_at = null, destination_subject = null,
				delivery_stream_id = null, delivery_stream_epoch = null, permit_id = null, permit_sequence = null,
				handover_role = null, handover_sequence = null
			where stream_id = $1 and stream_sequence = $2 and permit_id = $3 and permit_sequence = $4`,
			in.StreamID, in.Sequence, permit.ID, permit.Sequence)
		released = err == nil && tag.RowsAffected() == 1
		return err
	})
	return released, err
}

func (g *ControllerDeliveryGate) bindHistoricalMailAttempt(ctx context.Context, client *bus.Client, in HistoricalDispatchMailDelivery) (historicalMailAttempt, error) {
	var attempt historicalMailAttempt
	err := pgx.BeginTxFunc(ctx, g.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var storedNanos int
		var kind, ref, destination string
		var quarantined bool
		err := tx.QueryRow(ctx, `
			select subject, stream_epoch, data, header_block, stored_at, stored_at_nanos, coalesce(authorization_kind, ''),
				coalesce(authorization_ref, ''), coalesce(destination_subject, ''),
				coalesce(delivery_stream_id, ''), coalesce(delivery_stream_epoch, 0),
				coalesce(permit_id, ''), coalesce(permit_sequence, 0), coalesce(delivered_sequence, 0),
				coalesce(handover_role, ''), coalesce(handover_sequence, 0), quarantined_at is not null
			from public.historical_dispatch_mail where stream_id = $1 and stream_sequence = $2 for update`, in.StreamID, in.Sequence).
			Scan(&attempt.original.Subject, &attempt.sourceEpoch, &attempt.original.Data, &attempt.original.HeaderBlock,
				&attempt.original.Time, &storedNanos, &kind, &ref, &destination,
				&attempt.stream.ID, &attempt.stream.Epoch, &attempt.permit.ID, &attempt.permit.Sequence, &attempt.delivered,
				&attempt.handoverRole, &attempt.handoverSequence, &quarantined)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrHistoricalDispatchMailAbsent
		}
		if err != nil {
			return err
		}
		attempt.original.Sequence = in.Sequence
		attempt.original.Time = attempt.original.Time.Add(time.Duration(storedNanos))
		previous, direct := bus.HistoricalDirectMailboxSession(attempt.original.Subject)
		role, kept := bus.HistoricalKeptDispatchRole(attempt.original.Subject)
		if (!direct && !kept) || (kept && in.DestinationSessionID != "") {
			return ErrHistoricalDispatchMailDenied
		}
		target := attempt.original.Subject
		if kept {
			target = bus.KeptRoleSubject(role)
		} else if in.DestinationSessionID != "" && in.DestinationSessionID != previous {
			target = contracts.LegacyAgentSubject(in.DestinationSessionID)
		}
		if attempt.permit.ID != "" && (kind != in.AuthorizationKind || ref != in.AuthorizationRef || destination != target) {
			return ErrHistoricalDispatchMailDenied
		}
		if attempt.delivered != 0 {
			return nil
		}
		if kept {
			attempt.effect, err = bus.HistoricalKeptMailReplacement(attempt.original)
		} else {
			attempt.effect, err = bus.HistoricalMailReplacement(target, attempt.original.Data, attempt.original.HeaderBlock)
		}
		if err != nil {
			return fmt.Errorf("%w: %v", ErrHistoricalDispatchMailDenied, err)
		}
		if attempt.permit.ID != "" {
			return nil
		}
		broker, cancel := context.WithTimeout(ctx, bus.PublishBound)
		defer cancel()
		source := bus.HistoricalMailStream{ID: in.StreamID, Epoch: attempt.sourceEpoch}
		switch {
		case kept:
			if _, err := verifyHistoricalKeptOriginal(broker, client, source, attempt.original, quarantined); err != nil {
				return err
			}
			attempt.stream = source
		case quarantined:
			attempt.stream, err = client.HistoricalMailStreamFromLeader(broker)
			if err != nil {
				return err
			}
		default:
			if err := verifyHistoricalOperatorOriginal(broker, client, in, attempt); err != nil {
				return err
			}
			attempt.stream = source
		}
		if direct && target != attempt.original.Subject {
			if attempt.stream != source {
				return ErrHistoricalDispatchMailDenied
			}
			attempt.handoverRole, attempt.handoverSequence, err = historicalMailSuccessor(broker, tx, client, previous, in.DestinationSessionID)
			if err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `set local synchronous_commit = on`); err != nil {
			return err
		}
		attempt.permit, err = client.PrepareDeliveryPermit(broker, "historical-mail-"+uuid.NewString())
		if err != nil {
			return err
		}
		if err := client.CheckHistoricalMailStream(broker, attempt.stream); err != nil {
			return err
		}
		attempt.created = true
		_, err = tx.Exec(ctx, `
			update public.historical_dispatch_mail set authorization_kind = $3, authorization_ref = $4,
				authorized_by = $5, authorized_at = now(), destination_subject = $6,
				delivery_stream_id = $7, delivery_stream_epoch = $8, permit_id = $9, permit_sequence = $10,
				handover_role = nullif($11::text, ''), handover_sequence = nullif($12::bigint, 0),
				operator_quarantined_at = case when $13::boolean then now() end
			where stream_id = $1 and stream_sequence = $2`, in.StreamID, in.Sequence,
			in.AuthorizationKind, in.AuthorizationRef, in.Operator, target, attempt.stream.ID, attempt.stream.Epoch,
			attempt.permit.ID, attempt.permit.Sequence, attempt.handoverRole, attempt.handoverSequence, !quarantined)
		return err
	})
	return attempt, err
}

func verifyHistoricalOperatorOriginal(ctx context.Context, client *bus.Client, in HistoricalDispatchMailDelivery, attempt historicalMailAttempt) error {
	session, direct := bus.HistoricalDirectMailboxSession(attempt.original.Subject)
	if !direct {
		return ErrHistoricalDispatchMailDenied
	}
	req := bus.ControllerHistoricalMailRequest{SessionID: session, StreamID: in.StreamID, Sequence: in.Sequence}
	copy, err := client.ReadHistoricalMailCopy(ctx, req)
	if err != nil || copy.Stream.Epoch != attempt.sourceEpoch || copy.Stored.Subject != attempt.original.Subject ||
		!copy.Stored.Time.Equal(attempt.original.Time) || !bytes.Equal(copy.Stored.Data, attempt.original.Data) ||
		!bytes.Equal(copy.Stored.HeaderBlock, attempt.original.HeaderBlock) {
		return ErrHistoricalDispatchMailUnknown
	}
	pending, settled := client.HistoricalMailOperatorQuarantine(ctx, req, copy)
	switch {
	case settled:
		return ErrHistoricalDispatchMailDenied
	case !pending:
		return ErrHistoricalDispatchMailUnknown
	default:
		return nil
	}
}

func verifyHistoricalKeptOriginal(ctx context.Context, client *bus.Client, source bus.HistoricalMailStream, original bus.StoredMessage, candidateQuarantine bool) (bus.HistoricalKeptMailCursor, error) {
	cursor, err := client.VerifyHistoricalKeptMailOriginal(ctx, source, original, candidateQuarantine)
	switch {
	case err != nil:
		return bus.HistoricalKeptMailCursor{}, ErrHistoricalDispatchMailUnknown
	case cursor.Settled && !candidateQuarantine:
		return bus.HistoricalKeptMailCursor{}, ErrHistoricalDispatchMailDenied
	case !cursor.Pending && !cursor.Settled:
		return bus.HistoricalKeptMailCursor{}, ErrHistoricalDispatchMailUnknown
	default:
		return cursor, nil
	}
}

func historicalMailSuccessor(ctx context.Context, tx pgx.Tx, client *bus.Client, previous, successor string) (string, uint64, error) {
	state, err := scanControllerDeliveryState(tx.QueryRow(ctx, controllerDeliveryStateSQL, successor))
	if err != nil || !state.Controller || state.Pending {
		return "", 0, ErrHistoricalDispatchMailDenied
	}
	rows, err := tx.Query(ctx, `select role from public.controller_delivery_memberships where session_id = $1 order by role`, successor)
	if err != nil {
		return "", 0, err
	}
	roles, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", 0, err
	}
	for _, role := range roles {
		sequence, err := client.ReadHistoricalMailHandover(ctx, role, previous, successor)
		switch {
		case err == nil:
			if err := verifyHistoricalHandoverPrincipal(ctx, client, previous, successor); err != nil {
				return "", 0, err
			}
			return role, sequence, nil
		case !errors.Is(err, bus.ErrHistoricalMailCoordinates):
			return "", 0, err
		}
	}
	return "", 0, ErrHistoricalDispatchMailDenied
}

func verifyHistoricalHandoverPrincipal(ctx context.Context, client *bus.Client, previous, successor string) error {
	known, err := bus.OpenKeyValue(ctx, client.Connection(), client.JS(), bus.KnownSessionBucket)
	if err != nil {
		return fmt.Errorf("%w: open the known-session store: %v", ErrHistoricalDispatchMailUnknown, err)
	}
	cutoff := time.Now().Add(-session.KnownSessionRetention).UnixMilli()
	var principal string
	for _, id := range []string{previous, successor} {
		entry, err := known.ReadFromLeader(ctx, id)
		if err != nil {
			return fmt.Errorf("%w: read the session's principal: %v", ErrHistoricalDispatchMailUnknown, err)
		}
		if entry.Kind != bus.LeaderPut {
			return ErrHistoricalDispatchMailDenied
		}
		var record session.KnownSession
		if err := json.Unmarshal(entry.Value, &record); err != nil {
			return fmt.Errorf("%w: decode the known-session record: %v", ErrHistoricalDispatchMailUnknown, err)
		}
		if !record.PrincipalRecorded || record.Principal == "" || record.LastSeen < cutoff ||
			(principal != "" && record.Principal != principal) {
			return ErrHistoricalDispatchMailDenied
		}
		principal = record.Principal
	}
	return nil
}

func (g *ControllerDeliveryGate) sendBoundHistoricalMail(ctx context.Context, client *bus.Client, in HistoricalDispatchMailDelivery, attempt historicalMailAttempt) (uint64, error) {
	var recorded uint64
	send := func(tx pgx.Tx) error {
		var candidateQuarantine, operatorQuarantine bool
		if err := tx.QueryRow(ctx, `
			select coalesce(delivered_sequence, 0), quarantined_at is not null, operator_quarantined_at is not null
			from public.historical_dispatch_mail
			where stream_id = $1 and stream_sequence = $2 and permit_id = $3 and permit_sequence = $4 for update`,
			in.StreamID, in.Sequence, attempt.permit.ID, attempt.permit.Sequence).Scan(&recorded, &candidateQuarantine, &operatorQuarantine); err != nil || recorded != 0 {
			return err
		}
		if !candidateQuarantine && !operatorQuarantine {
			return ErrHistoricalDispatchMailUnknown
		}
		broker, cancel := context.WithTimeout(ctx, bus.PublishBound)
		defer cancel()
		if _, kept := bus.HistoricalKeptDispatchRole(attempt.original.Subject); kept {
			cursor, err := verifyHistoricalKeptOriginal(broker, client, attempt.stream, attempt.original, candidateQuarantine)
			if err != nil {
				return err
			}
			return client.CommitHistoricalKeptMail(broker, attempt.stream, attempt.permit, attempt.effect, cursor)
		}
		if operatorQuarantine {
			if err := verifyHistoricalOperatorOriginal(broker, client, in, attempt); err != nil {
				return err
			}
		}
		if attempt.handoverRole != "" {
			if _, err := controllerProjectionReady(tx.QueryRow(broker, controllerDeliveryInitialized+` for update`)); err != nil {
				return err
			}
			if err := verifyHistoricalMailSuccessor(broker, tx, client, attempt); err != nil {
				return err
			}
		}
		return client.CommitHistoricalMail(broker, attempt.stream, attempt.permit, attempt.effect)
	}
	err := pgx.BeginTxFunc(ctx, g.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, send)
	return recorded, err
}

func verifyHistoricalMailSuccessor(ctx context.Context, tx pgx.Tx, client *bus.Client, attempt historicalMailAttempt) error {
	previous, _ := bus.HistoricalDirectMailboxSession(attempt.original.Subject)
	successor, _ := bus.HistoricalDirectMailboxSession(attempt.effect.Subject)
	state, err := scanControllerDeliveryState(tx.QueryRow(ctx, controllerDeliveryStateSQL, successor))
	if err != nil || !state.Controller || state.Pending {
		return ErrHistoricalDispatchMailDenied
	}
	var current bool
	if err := tx.QueryRow(ctx, `select exists (select from public.controller_delivery_memberships where role = $1 and session_id = $2)`, attempt.handoverRole, successor).Scan(&current); err != nil {
		return err
	}
	if !current {
		return ErrHistoricalDispatchMailDenied
	}
	sequence, err := client.ReadHistoricalMailHandover(ctx, attempt.handoverRole, previous, successor)
	if err != nil || sequence != attempt.handoverSequence {
		return ErrHistoricalDispatchMailDenied
	}
	return verifyHistoricalHandoverPrincipal(ctx, client, previous, successor)
}

func (g *ControllerDeliveryGate) finishHistoricalMailAttempt(ctx context.Context, in HistoricalDispatchMailDelivery, attempt historicalMailAttempt, sequence uint64) (bool, error) {
	var newlyDelivered bool
	err := pgx.BeginTxFunc(ctx, g.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local synchronous_commit = on`); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			update public.historical_dispatch_mail
			set delivered_sequence = $5, delivered_at = now()
			where stream_id = $1 and stream_sequence = $2 and permit_id = $3 and permit_sequence = $4
				and delivered_sequence is null`,
			in.StreamID, in.Sequence, attempt.permit.ID, attempt.permit.Sequence, sequence)
		if err != nil {
			return err
		}
		newlyDelivered = tag.RowsAffected() == 1
		if newlyDelivered {
			return nil
		}
		var recorded uint64
		if err := tx.QueryRow(ctx, `
			select delivered_sequence from public.historical_dispatch_mail
			where stream_id = $1 and stream_sequence = $2 and permit_id = $3 and permit_sequence = $4`,
			in.StreamID, in.Sequence, attempt.permit.ID, attempt.permit.Sequence).Scan(&recorded); err != nil {
			return err
		}
		if recorded != sequence {
			return ErrHistoricalDispatchMailUnknown
		}
		return nil
	})
	return newlyDelivered, err
}
