package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
)

type Raw struct {
	Subject     string
	Data        []byte
	StreamEpoch int64
	StreamSeq   uint64
	PublishedAt time.Time
	CanHold     func() bool
	Hold        func(id, effect string, work func(HeldMessage))
}

const (
	ParkedUndecodable = "undecodable"
	ParkedNoHandler   = "no_handler"
	ParkedPoison      = "poison"
)

var ParkedReasons = []string{ParkedUndecodable, ParkedNoHandler, ParkedPoison}

type Outcome int

const (
	Acknowledge Outcome = iota
	Hold
	HandBackLater
)

const (
	RefusedSubject   = "subject"
	RefusedDuplicate = "duplicate"
)

type Refusal struct {
	Reason string
	Err    error
}

func (r *Refusal) Error() string { return "cievents: refused (" + r.Reason + "): " + r.Err.Error() }

func (r *Refusal) Unwrap() error { return r.Err }

func subjectRefusal(raw Raw) *Refusal {
	tokens := strings.Split(raw.Subject, ".")
	if (len(tokens) == 6 || len(tokens) == 7) && tokens[0] == "notifications" && tokens[1] == "github" &&
		tokens[2] != "" && tokens[3] != "" && tokens[4] == "ci" {
		if len(tokens) == 6 && tokens[5] == contracts.GithubCIRepair {
			return nil
		}
		if len(tokens) == 7 && tokens[6] != "" {
			switch tokens[5] {
			case contracts.GithubCheckRun, contracts.GithubCheckSuite, contracts.GithubWorkflowRun,
				contracts.GithubWorkflowJob, contracts.GithubStatusKind:
				return nil
			}
		}
	}
	return &Refusal{Reason: RefusedSubject, Err: fmt.Errorf("the subject %q is not a CI copy or repair subject", raw.Subject)}
}

var errApplied = errors.New("its dedupe key is applied already")

func alreadyApplied(ctx context.Context, tx pgx.Tx, id string, handlers []Handler) (bool, error) {
	if len(handlers) == 0 {
		var parked bool
		err := tx.QueryRow(ctx, `select exists (select 1 from ci_event_parked where delivery = $1)`, id).Scan(&parked)
		return parked, err
	}
	effects := make([]string, len(handlers))
	for i, handler := range handlers {
		effects[i] = handler.Effect
	}
	var claimed int
	err := tx.QueryRow(ctx, `select count(*) from applied_deliveries a where a.delivery_id = $1 and a.effect = any($2)
		and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect)`, id, effects).
		Scan(&claimed)
	return claimed == len(effects), err
}

type Result struct {
	Kind    string
	Outcome Outcome
	Parked  string
	Refused string
	Err     error
	Replay  bool
	Applied []Applied
}

func Decode(raw Raw) (Message, error) {
	msg := Message{
		Subject: raw.Subject, Kind: subjectKind(raw.Subject), StreamEpoch: raw.StreamEpoch, StreamSeq: raw.StreamSeq,
		PublishedAt: raw.PublishedAt, CanHold: raw.CanHold,
	}
	if msg.CanHold == nil {
		msg.CanHold = func() bool { return false }
	}
	if refused := subjectRefusal(raw); refused != nil {
		return msg, refused
	}
	if err := json.Unmarshal(raw.Data, &msg.Envelope); err != nil {
		return msg, fmt.Errorf("cievents: decode the envelope: %w", err)
	}
	msg.ID = msg.Envelope.SourceEventID
	if msg.Kind == contracts.GithubCIRepair {
		if kind := payloadKind(msg.Envelope.Payload); kind != "" {
			msg.Kind = kind
		}
		repair, err := contracts.DecodeCIRepair([]byte(msg.Envelope.Payload))
		if err != nil {
			return msg, err
		}
		msg.Kind = repair.Kind
		if repair.Reason == contracts.RepairReplay {
			owner, repo, _ := strings.Cut(repair.Repo, "/")
			msg.ID, msg.Replayed = repair.Delivery, true
			msg.StreamEpoch, msg.StreamSeq = repair.ReplayOf.StreamEpoch, repair.ReplayOf.StreamSeq
			msg.PublishedAt = repair.ReplayOf.PublishedAt
			msg.Envelope = contracts.Envelope{
				EventID: msg.Envelope.EventID, Source: "github", SourceEventID: repair.Delivery,
				Topic: contracts.GithubCICopySubject(owner, repo, repair.Kind, copyToken(repair.Kind, repair.Body)), DedupeKey: contracts.GithubCICopyDedupeKey(repair.Delivery),
				IssuedAt: msg.Envelope.IssuedAt, PayloadSummary: msg.Envelope.PayloadSummary,
				Payload: string(repair.Body), TraceID: msg.Envelope.TraceID,
			}
		} else {
			msg.Repair = &repair
		}
	}
	if msg.ID == "" {
		return msg, errors.New("cievents: the message names no message id to claim its apply by")
	}
	return msg, nil
}

func subjectKind(subject string) string {
	tokens := strings.Split(subject, ".")
	if len(tokens) < 6 || tokens[4] != "ci" {
		return ""
	}
	return tokens[5]
}

func payloadKind(payload string) string {
	var named struct {
		Kind string `json:"kind"`
	}
	if json.Unmarshal([]byte(payload), &named) != nil {
		return ""
	}
	return named.Kind
}

func ApplyBatch(ctx context.Context, tx pgx.Tx, registry *Registry, batch []Raw) ([]Result, error) {
	messages := make([]decoded, len(batch))
	for i, raw := range batch {
		messages[i] = decodeRaw(raw)
	}
	if err := lockBatch(ctx, tx, registry, messages); err != nil {
		return nil, err
	}
	results := make([]Result, 0, len(batch))
	for _, d := range messages {
		result, err := applyOne(ctx, tx, registry, d, false)
		if err != nil {
			return nil, err
		}
		results = append(results, result)
	}
	return results, nil
}

type decoded struct {
	raw Raw
	msg Message
	err error
}

func decodeRaw(raw Raw) decoded {
	msg, err := Decode(raw)
	return decoded{raw: raw, msg: msg, err: err}
}

func ApplyAlone(ctx context.Context, tx pgx.Tx, registry *Registry, raw Raw) (Result, error) {
	return applyOne(ctx, tx, registry, decodeRaw(raw), true)
}

func applyOne(ctx context.Context, tx pgx.Tx, registry *Registry, d decoded, parkAny bool) (Result, error) {
	raw, msg, err := d.raw, d.msg, d.err
	var refusal *Refusal
	if errors.As(err, &refusal) {
		return Result{Kind: msg.Kind, Refused: refusal.Reason, Err: refusal}, nil
	}
	if err != nil {
		result := Result{Kind: msg.Kind, Parked: ParkedUndecodable, Err: err}
		return result, parkOn(ctx, tx, msg, raw.Data, ParkedUndecodable, err)
	}
	result := Result{Kind: msg.Kind, Replay: msg.Replayed}
	handlers := registry.Handlers(msg.Kind)
	duplicate, err := alreadyApplied(ctx, tx, msg.ID, handlers)
	if err != nil {
		return result, err
	}
	if duplicate {
		result.Refused, result.Err = RefusedDuplicate, &Refusal{Reason: RefusedDuplicate, Err: errApplied}
		return result, nil
	}
	if len(handlers) == 0 {
		result.Parked, result.Err = ParkedNoHandler, ErrNoHandler
		return result, parkOn(ctx, tx, msg, raw.Data, ParkedNoHandler, nil)
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return result, err
	}
	applied, outcome, applyErr := applyHandlers(ctx, savepoint, handlers, msg, raw.Hold)
	if errors.Is(applyErr, NeedsMessage) {
		applyErr = fmt.Errorf("%w: %w", ErrPoison, applyErr)
	}
	switch {
	case applyErr == nil:
		if err := savepoint.Commit(ctx); err != nil {
			return result, err
		}
		result.Applied, result.Outcome = applied, outcome
		return result, nil
	case errors.Is(applyErr, RetryLater):
		if err := savepoint.Rollback(ctx); err != nil {
			return result, err
		}
		result.Outcome, result.Err = HandBackLater, applyErr
		return result, nil
	case parkAny || poisonous(applyErr):
		if err := savepoint.Rollback(ctx); err != nil {
			return result, err
		}
		result.Parked, result.Err = ParkedPoison, applyErr
		return result, parkOn(ctx, tx, msg, raw.Data, ParkedPoison, applyErr)
	default:
		_ = savepoint.Rollback(ctx)
		return result, applyErr
	}
}

func applyHandlers(ctx context.Context, tx pgx.Tx, handlers []Handler, msg Message, hold func(id, effect string, work func(HeldMessage))) ([]Applied, Outcome, error) {
	outcome := Acknowledge
	var applied []Applied
	for _, handler := range handlers {
		claimed, err := ClaimEffect(ctx, tx, msg.ID, handler.Effect)
		if err != nil {
			return nil, outcome, err
		}
		pending := false
		if !claimed {
			if pending, err = heldClaim(ctx, tx, msg.ID, handler.Effect); err != nil {
				return nil, outcome, err
			}
		}
		if !claimed && !pending {
			continue
		}
		msg.AfterCommit = nil
		if hold != nil {
			id, effect := msg.ID, handler.Effect
			msg.AfterCommit = func(work func(HeldMessage)) { hold(id, effect, work) }
		}
		changed, err := handler.Apply(ctx, tx, msg)
		switch {
		case err == nil && pending:
			if _, err := tx.Exec(ctx, `delete from ci_event_held where delivery_id = $1 and effect = $2`, msg.ID, handler.Effect); err != nil {
				return nil, outcome, err
			}
		case err == nil:
		case errors.Is(err, Held) && hold != nil:
			if _, err := tx.Exec(ctx, `insert into ci_event_held (delivery_id, effect) values ($1, $2)
				on conflict (delivery_id, effect) do nothing`, msg.ID, handler.Effect); err != nil {
				return nil, outcome, err
			}
			outcome = Hold
		case errors.Is(err, Held):
			return nil, outcome, fmt.Errorf("%w: handler %s held a message that cannot be held", ErrPoison, handler.Effect)
		default:
			return nil, outcome, err
		}
		applied = append(applied, changed)
	}
	return applied, outcome, nil
}

func heldClaim(ctx context.Context, tx pgx.Tx, id, effect string) (bool, error) {
	var pending bool
	err := tx.QueryRow(ctx, `select exists (select 1 from ci_event_held where delivery_id = $1 and effect = $2)`, id, effect).
		Scan(&pending)
	return pending, err
}

func ClaimEffect(ctx context.Context, tx pgx.Tx, id, effect string) (bool, error) {
	tag, err := tx.Exec(ctx, `insert into applied_deliveries (delivery_id, effect) values ($1, $2)
		on conflict (delivery_id, effect) do nothing`, id, effect)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func poisonous(err error) bool {
	if errors.Is(err, ErrPoison) {
		return true
	}
	var refused *pgconn.PgError
	return errors.As(err, &refused) && (strings.HasPrefix(refused.Code, "22") || strings.HasPrefix(refused.Code, "23"))
}

func parkOn(ctx context.Context, tx pgx.Tx, msg Message, data []byte, reason string, cause error) error {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = savepoint.Rollback(ctx) }()
	text := ""
	if cause != nil {
		text = cause.Error()
	}
	if _, err := savepoint.Exec(ctx, `insert into ci_event_parked
			(stream_epoch, stream_seq, kind, subject, delivery, reason, error, payload, published_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		on conflict (stream_epoch, stream_seq) do nothing`,
		msg.StreamEpoch, int64(msg.StreamSeq), storable(msg.Kind), storable(msg.Subject), storable(msg.ID), reason,
		storable(text), storable(string(data)), msg.PublishedAt); err != nil {
		return fmt.Errorf("cievents: park the message at %d:%d as %s: %w", msg.StreamEpoch, msg.StreamSeq, reason, err)
	}
	if msg.Repair != nil && msg.Repair.IsRead() {
		if err := RecordParkedRead(ctx, savepoint, msg.Repair, msg.PublishedAt); err != nil {
			return fmt.Errorf("cievents: record the parked repair answer's read: %w", err)
		}
	}
	return savepoint.Commit(ctx)
}

func storable(s string) string {
	return strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "\uFFFD")
}

func RecordApplied(ctx context.Context, tx pgx.Tx, durable string, epoch int64, seq uint64, published time.Time) error {
	_, err := tx.Exec(ctx, `update ci_event_positions set
			last_applied_seq = case when stream_epoch = $2 then greatest(last_applied_seq, $3) else last_applied_seq end,
			last_applied_published_at = case when stream_epoch = $2 then greatest(last_applied_published_at, $4)
				else last_applied_published_at end,
			last_commit_at = now(),
			oldest_open_published_at = null
		where durable = $1 and worker = 0`, durable, epoch, int64(seq), published)
	return err
}
