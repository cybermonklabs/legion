package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Raw is one message of dispatch-ci as the stream holds it: its subject, its data (the envelope, as
// the publisher encoded it), the stream's epoch at the fetch and the message's stream sequence, and
// its publish time. ParkLockConflict is the intake's for a message the stream has held so long that
// a lock conflict ending its apply is taken to recur: ApplyAlone parks it lock_conflict for the
// replayer instead of returning the conflict.
type Raw struct {
	Subject          string
	Data             []byte
	Stream           string
	StreamEpoch      int64
	StreamSeq        uint64
	PublishedAt      time.Time
	ParkLockConflict bool
}

// The reasons a message is parked in ci_event_parked (D6): undecodable, no handler in this build
// for its kind (a repair's by its payload's kind), poison (a handler's ErrPoison, or a write
// Postgres refused with a data or integrity error, with the error text kept), and lock_conflict (a
// lock conflict ended its apply alone with its Raw's ParkLockConflict set). The replayer applies
// no_handler and lock_conflict rows again.
const (
	ParkedUndecodable  = "undecodable"
	ParkedNoHandler    = "no_handler"
	ParkedPoison       = "poison"
	ParkedLockConflict = "lock_conflict"
	// ParkedBodyOmitted is a record, not a park: a workflow_run or workflow_job copy on the CI copy
	// stream whose body the listener left out. Its handler applies it (bodyOmitted), and the
	// row counts as a hole in the hosted CI facts' coverage of the repository its marker names.
	ParkedBodyOmitted = "body_omitted"
)

// Outcome is what the intake does with a live message once its batch commits.
type Outcome int

const (
	// Acknowledge: the message is applied, claimed before, or parked.
	Acknowledge Outcome = iota
	// HandBackLater: a handler answered RetryLater; the intake hands the message back with a delay,
	// and nothing it would have written is kept.
	HandBackLater
)

// The reasons a message is refused (D6): acknowledged, counted, never applied and never parked. A
// message under none of dispatch-ci's filters (RefusedSubject); and a copy of a message whose
// dedupe key is applied already (RefusedDuplicate), as a GitHub redelivery past the stream's
// duplicate window, or a message delivered again after its acknowledgement was lost, leaves one.
const (
	RefusedSubject   = "subject"
	RefusedDuplicate = "duplicate"
	RefusedReceipt   = "receipt"
)

// Refusal is the error of a message that is refused, with the reason (Refused*).
type Refusal struct {
	Reason string
	Err    error
}

func (r *Refusal) Error() string { return "cievents: refused (" + r.Reason + "): " + r.Err.Error() }

func (r *Refusal) Unwrap() error { return r.Err }

// errNotRecorded is Decode's answer for a copy of an event the CI record does not apply. The intake acknowledges it.
var errNotRecorded = errors.New("cievents: the CI record does not apply this event")

func subjectKind(raw Raw) string {
	if raw.Stream == cievidence.ReceiptsStream {
		if strings.HasPrefix(raw.Subject, cievidence.ReceiptsSubjectPrefix) && contracts.IsGitHubCIReceiptSubject(raw.Subject) {
			return contracts.GitHubCIReceiptKind
		}
		return ""
	}
	if raw.Stream == cievidence.CopiesStream {
		if rest, ok := strings.CutPrefix(raw.Subject, cievidence.CopiesSubjectPrefix); ok {
			tokens := strings.Split(rest, ".")
			if len(tokens) == 4 && tokens[0] != "" && tokens[1] != "" {
				if _, copied := contracts.GitHubCICopyRecorded(tokens[2], tokens[3]); copied {
					return tokens[2]
				}
			}
		}
		return ""
	}
	if raw.Stream != "" && raw.Stream != bus.Stream {
		return ""
	}
	tokens := strings.Split(raw.Subject, ".")
	if (len(tokens) == 6 || len(tokens) == 7) && tokens[0] == "notifications" && tokens[1] == "github" &&
		tokens[2] != "" && tokens[3] != "" && tokens[4] == "ci" {
		if len(tokens) == 6 && (tokens[5] == contracts.GithubCIRepair ||
			raw.Stream == bus.Stream && tokens[5] == contracts.GitHubCIReceiptKind) {
			return tokens[5]
		}
		if len(tokens) == 7 {
			if recorded, _ := contracts.GitHubCICopyRecorded(tokens[5], tokens[6]); recorded {
				return tokens[5]
			}
		}
	}
	return ""
}

func parkedStream(subject string) string {
	switch {
	case strings.HasPrefix(subject, cievidence.CopiesSubjectPrefix):
		return cievidence.CopiesStream
	case strings.HasPrefix(subject, cievidence.ReceiptsSubjectPrefix):
		return cievidence.ReceiptsStream
	default:
		return bus.Stream
	}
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

// Result is what applying one message did: the kind it was applied or parked under, what the
// intake does with it after the commit, the reason it was parked or refused ("" where it was not)
// with the error that parked, refused or handed it back, whether it was a replay message
// (contracts.RepairReplay), the repair or backfill answer it carried (nil for a delivery), and what
// each handler that applied it changed.
type Result struct {
	Kind    string
	Outcome Outcome
	Parked  string
	Refused string
	Err     error
	Replay  bool
	Repair  *contracts.CIRepair
	Applied []Applied
}

// Decode reads raw as the message its handlers apply (Message). A message under a subject outside
// dispatch-ci's filters is refused (a *Refusal); applyOne also refuses one whose dedupe key is
// applied already. The kind is the subject's token after ci (notifications.github.<owner>.<repo>.
// ci.<event>.<action>), or a repair's payload kind. A replay message (contracts.RepairReplay) is
// decoded as the delivery it stands for: its original delivery's id as its claim, its parked
// message's pair and publish time, its original body as the envelope's payload, its GitHub copy
// subject as the envelope's topic, and Replayed true. A message whose envelope or repair payload
// does not decode, or that names no message id, is an error, which parks it as undecodable.
func Decode(raw Raw) (Message, error) {
	msg := Message{
		Subject: raw.Subject, Kind: subjectKind(raw), StreamEpoch: raw.StreamEpoch, StreamSeq: raw.StreamSeq,
		PublishedAt: raw.PublishedAt,
	}
	if msg.Kind == "" {
		return msg, &Refusal{Reason: RefusedSubject, Err: fmt.Errorf("the subject %q on %q is not a CI copy, receipt or repair subject", raw.Subject, raw.Stream)}
	}
	if raw.Stream == cievidence.CopiesStream && !contracts.CILaneKind(msg.Kind) {
		return msg, errNotRecorded
	}
	if err := json.Unmarshal(raw.Data, &msg.Envelope); err != nil {
		return msg, fmt.Errorf("cievents: decode the envelope: %w", err)
	}
	if msg.Kind == contracts.GitHubCIReceiptKind {
		r, err := contracts.DecodeGitHubCIReceipt(raw.Subject, msg.Envelope)
		if err != nil {
			return msg, &Refusal{Reason: RefusedReceipt, Err: err}
		}
		if msg.StreamEpoch <= 0 || msg.StreamSeq == 0 {
			return msg, &Refusal{Reason: RefusedReceipt, Err: errors.New("receipt has no transport position")}
		}
		switch raw.Stream {
		case cievidence.ReceiptsStream:
			if r.RawStream != cievidence.CopiesStream || r.RawEpoch <= 0 {
				return msg, &Refusal{Reason: RefusedReceipt, Err: errors.New("receipt has no CI copy stream incarnation")}
			}
		case bus.Stream:
			if r.RawStream != "" || r.RawEpoch != 0 || r.RawSequence >= msg.StreamSeq {
				return msg, &Refusal{Reason: RefusedReceipt, Err: errors.New("legacy receipt does not follow its raw copy")}
			}
			r.RawEpoch = msg.StreamEpoch
		}
		msg.Receipt = &r
		return msg, nil
	}
	msg.ID = msg.Envelope.SourceEventID
	if msg.Kind == contracts.GithubCIRepair {
		if kind := payloadKind(msg.Envelope.Payload); kind != "" {
			msg.Kind = kind
		}
		if msg.Kind == contracts.GithubLaneControlKind {
			return decodeLaneControl(msg)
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

func decodeLaneControl(msg Message) (Message, error) {
	if msg.Subject != contracts.CILaneControlSubject() || msg.Envelope.Source != contracts.CILaneControlSource {
		return msg, fmt.Errorf("cievents: a lane control on %s from %q, not on %s from %s",
			msg.Subject, msg.Envelope.Source, contracts.CILaneControlSubject(), contracts.CILaneControlSource)
	}
	control, err := contracts.DecodeCILaneControl([]byte(msg.Envelope.Payload))
	if err != nil {
		return msg, err
	}
	if msg.ID != control.MessageID() {
		return msg, fmt.Errorf("cievents: a lane control's message id %q is not %q", msg.ID, control.MessageID())
	}
	msg.LaneControl = &control
	return msg, nil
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

// ApplyBatch applies batch in stream order in tx, a transaction of pool. The messages whose kind has
// one handler with a Plan go out in groups of statements, each group in one round trip: in rounds,
// where a message is in a later round than each earlier message of the same delivery or object. The
// receipts that follow each other are one insert (applyReceipts). Every other message stands alone
// between two groups (applyOne), under a savepoint of its own: its claim
// of (its id, each handler's effect) in applied_deliveries, then each handler's Apply. An undecodable
// message is parked undecodable; a kind with no handler parks its message no_handler with its whole
// envelope; a handler's ErrPoison, or a write Postgres refused with a data or integrity error
// (SQLSTATE class 22 or 23), rolls back to the message's savepoint and parks it poison with the error
// text, unless the error holds a lock conflict (ApplyAlone); RetryLater rolls back to the savepoint
// and hands the message back later. A parked repair answer that names its object records its read
// (RecordParkedRead).
//
// Where Postgres refuses a statement of a group, or another transaction stored a row or a claim of
// it first, the batch goes back to the savepoint before its first group. From there a batch of more
// than batchPiece messages is applied in pieces of that many, each as a batch of its own, and a
// smaller one message by message, so one refused message sends at most its own piece the slow way.
// back is then the reason (BackRefused, BackOvertaken) of the first return, and otherwise "". Any
// other error, a lock conflict among them, is the whole batch's, which the caller hands back: its
// transaction has to be rolled back.
func ApplyBatch(ctx context.Context, pool *store.Pool, tx pgx.Tx, registry *Registry, batch []Raw) (results []Result, back string, err error) {
	messages := make([]decoded, len(batch))
	for i, raw := range batch {
		messages[i] = decodeRaw(raw)
	}
	if err := lockBatch(ctx, tx, registry, messages); err != nil {
		return nil, "", err
	}
	results = make([]Result, len(messages))
	if back, err = applyMessages(ctx, pool, tx, registry, messages, results); err != nil {
		return nil, back, err
	}
	return results, back, nil
}

const batchPiece = 100

func applyMessages(ctx context.Context, pool *store.Pool, tx pgx.Tx, registry *Registry, messages []decoded, results []Result) (back string, err error) {
	apply := &batchApply{pool: pool, tx: tx, registry: registry, messages: messages, results: results, after: map[string]int{}}
	err = apply.inGroups(ctx)
	if err == nil {
		return "", nil
	}
	gone, ok := errors.AsType[*goneBack](err)
	if !ok || ctx.Err() != nil || lockConflict(ctx, err) {
		return "", err
	}
	if restoreErr := apply.savepoint.Rollback(ctx); restoreErr != nil {
		return "", errors.Join(err, restoreErr)
	}
	for at := apply.saved; at < len(messages); {
		if len(messages) <= batchPiece {
			if results[at], err = applyOne(ctx, tx, registry, messages[at], false); err != nil {
				return gone.reason, err
			}
			at++
			continue
		}
		end := min(at+batchPiece, len(messages))
		if _, err := applyMessages(ctx, pool, tx, registry, messages[at:end], results[at:end]); err != nil {
			return gone.reason, err
		}
		at = end
	}
	return gone.reason, nil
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

// ApplyAlone applies raw as ApplyBatch would, in tx of its own, except that an error of its
// handlers' apply that ApplyBatch would return parks the message poison with the error text, unless
// it is a lock conflict: it is a message the server has delivered so often that its apply is taken
// to fail every time (D6, a message delivered 5 times). A lock conflict says nothing of the message:
// a deadlock (40P01), a serialization failure (40001), a lock not available (55P03), or a statement
// Postgres ended while ctx lives (57014, which it answers both where the statement_timeout in force
// ended the statement and where a cancel request did), also inside a handler's ErrPoison, and
// behind the 25P02 a statement the handler ran after the conflict answers. ApplyAlone rolls it back
// to the message's savepoint and returns it, as ApplyBatch does, so the caller hands the message
// back, unless raw's ParkLockConflict is set: then it parks the message lock_conflict with the
// error text, and the replayer applies it later.
func ApplyAlone(ctx context.Context, tx pgx.Tx, registry *Registry, raw Raw) (Result, error) {
	return applyOne(ctx, tx, registry, decodeRaw(raw), true)
}

func applyOne(ctx context.Context, tx pgx.Tx, registry *Registry, d decoded, parkAny bool) (Result, error) {
	raw, msg, err := d.raw, d.msg, d.err
	var refusal *Refusal
	if errors.As(err, &refusal) {
		return Result{Kind: msg.Kind, Refused: refusal.Reason, Err: refusal}, nil
	}
	if errors.Is(err, errNotRecorded) {
		return Result{Kind: msg.Kind}, nil
	}
	if err != nil {
		result := Result{Kind: msg.Kind, Parked: ParkedUndecodable, Err: err}
		return parkOn(ctx, tx, msg, raw.Data, result)
	}
	result := Result{Kind: msg.Kind, Replay: msg.Replayed, Repair: msg.Repair}
	if msg.Receipt != nil {
		applied, err := applyReceipts(ctx, tx, []Message{msg})
		if applied[0].Changed {
			result.Applied = applied
		}
		return result, err
	}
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
		return parkOn(ctx, tx, msg, raw.Data, result)
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return result, err
	}
	applied, applyErr := applyHandlers(ctx, savepoint, handlers, msg)
	switch {
	case applyErr == nil:
		if err := finishReceipt(ctx, savepoint, msg, applied); err != nil {
			return result, err
		}
		if err := savepoint.Commit(ctx); err != nil {
			return result, err
		}
		result.Applied = applied
		return result, nil
	case errors.Is(applyErr, RetryLater):
		if err := savepoint.Rollback(ctx); err != nil {
			return result, err
		}
		result.Outcome, result.Err = HandBackLater, applyErr
		return result, nil
	case parkAny && raw.ParkLockConflict && lockConflict(ctx, applyErr):
		if err := savepoint.Rollback(ctx); err != nil {
			return result, err
		}
		result.Parked, result.Err = ParkedLockConflict, applyErr
		return parkOn(ctx, tx, msg, raw.Data, result)
	case !lockConflict(ctx, applyErr) && (parkAny || poisonous(applyErr)):
		if err := savepoint.Rollback(ctx); err != nil {
			return result, err
		}
		result.Parked, result.Err = ParkedPoison, applyErr
		return parkOn(ctx, tx, msg, raw.Data, result)
	default:
		_ = savepoint.Rollback(ctx)
		return result, applyErr
	}
}

func applyHandlers(ctx context.Context, tx pgx.Tx, handlers []Handler, msg Message) ([]Applied, error) {
	var applied []Applied
	for _, handler := range handlers {
		claimed, err := ClaimEffect(ctx, tx, msg.ID, handler.Effect)
		if err != nil {
			return nil, err
		}
		if !claimed {
			continue
		}
		changed, err := handler.Apply(ctx, tx, msg)
		if err != nil {
			return nil, err
		}
		if readsDebt(msg, handler.Effect, changed) {
			if err := changed.coversDebt(tx.QueryRow(ctx, readDebt, msg.ID, msg.Kind)); err != nil {
				return nil, err
			}
		}
		applied = append(applied, changed)
	}
	return applied, nil
}

const readDebt = `select repo, head_sha from ci_receipt_debts where delivery_guid = $1
	and kind = $2 and raw_seq > answered_through limit 1`

func readsDebt(msg Message, effect string, changed Applied) bool {
	return msg.Repair == nil && effect == "ci_"+msg.Kind && !changed.EvidenceChanged()
}

func (a *Applied) coversDebt(row pgx.Row) error {
	var repo, sha string
	err := row.Scan(&repo, &sha)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if a.SHA == "" {
		a.Repo, a.SHA = repo, sha
	}
	a.Changed = true
	return nil
}

const claimEffectQuery = `insert into applied_deliveries (delivery_id, effect) values ($1, $2)
		on conflict (delivery_id, effect) do nothing`

// QueueEffect queues on batch the record that the message id applied effect.
func QueueEffect(batch *store.WriteBatch, id, effect string) {
	batch.Queue("", claimEffectQuery, id, effect)
}

// ClaimEffect records in tx that the message id applied effect, and answers whether tx is to apply
// it: false where it was applied before.
func ClaimEffect(ctx context.Context, tx pgx.Tx, id, effect string) (bool, error) {
	tag, err := tx.Exec(ctx, claimEffectQuery, id, effect)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func poisonous(err error) bool {
	if errors.Is(err, ErrPoison) {
		return true
	}
	state := store.ReadSQLState(endingPgError(err))
	return state.DataException() || state.IntegrityConstraintViolation()
}

func lockConflict(ctx context.Context, err error) bool {
	ending := endingPgError(err)
	if ending == nil {
		return false
	}
	return store.ReadSQLState(ending).Is(pgerrcode.DeadlockDetected, pgerrcode.SerializationFailure, pgerrcode.LockNotAvailable) ||
		store.ReadCancellation(ctx, ending) == store.TimedOut
}

func endingPgError(err error) error {
	for _, pgErr := range pgErrorsOf(err) {
		if store.ReadSQLState(pgErr).Is(pgerrcode.InFailedSQLTransaction) {
			continue
		}
		return pgErr
	}
	return nil
}

func pgErrorsOf(err error) []error {
	var found []error
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr != nil {
		found = append(found, pgErr)
	}
	switch wrapped := err.(type) {
	case interface{ Unwrap() error }:
		found = append(found, pgErrorsOf(wrapped.Unwrap())...)
	case interface{ Unwrap() []error }:
		for _, each := range wrapped.Unwrap() {
			found = append(found, pgErrorsOf(each)...)
		}
	}
	return found
}

func parkOn(ctx context.Context, tx pgx.Tx, msg Message, data []byte, result Result) (Result, error) {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer func() { _ = savepoint.Rollback(ctx) }()
	text := ""
	if result.Err != nil {
		text = result.Err.Error()
	}
	if _, err := savepoint.Exec(ctx, `insert into ci_event_parked
			(stream_epoch, stream_seq, kind, subject, delivery, reason, error, payload, published_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		on conflict (stream_epoch, stream_seq) do nothing`,
		msg.StreamEpoch, int64(msg.StreamSeq), storable(msg.Kind), storable(msg.Subject), storable(msg.ID), result.Parked,
		storable(text), storable(string(data)), msg.PublishedAt); err != nil {
		return result, fmt.Errorf("cievents: park the message at %d:%d as %s: %w", msg.StreamEpoch, msg.StreamSeq, result.Parked, err)
	}
	if msg.Repair != nil && msg.Repair.IsRead() {
		if err := RecordParkedRead(ctx, savepoint, msg); err != nil {
			return result, fmt.Errorf("cievents: record the parked repair answer's read: %w", err)
		}
		result.Applied = append(result.Applied, Applied{Repo: clean(msg.Repair.Repo), SHA: clean(msg.Repair.HeadSHA), evidenceChanged: true})
	}
	return result, savepoint.Commit(ctx)
}

func storable(s string) string {
	return strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "\uFFFD")
}

// RecordApplied moves durable's position (ci_event_positions, worker 0) to the newest message of a
// batch committed in tx, at stream sequence seq published at published, by greatest, so a
// redelivered older message never moves it back; and clears its open fetch's time. A batch of
// another epoch than the stored one moves no sequence: the gap watch resets the position when the
// stream is created again.
//
// acknowledged holds the publish times of the batch's messages that are not handed back. open is a
// time that no message still to be applied is older than. It is the time of the oldest message that
// the intake still holds, and no later than NATS's time at the check before the batch, or than the
// newest message of the batch while NATS has messages that it has not delivered: once a newer message
// is applied, the loss of one that the intake never read shows in behind_since alone.
//
// Where behind_since is the time of an acknowledged message it moves on to open, since the gap watch
// takes a behind_since past MaxAge for a loss. A message that NATS delivered and the intake never read
// has no known time, so while there is one the caller passes no acknowledged time, and behind_since
// stays.
//
// For the CI copy lane (bus.DispatchCICopiesPosition) it also keeps the hosted CI facts' coverage:
// coverage_since is the time from which this release applied every message, and coverage_commit_at
// is the last_commit_at that this release wrote with it. Every release sets last_commit_at when it
// applies a batch, and the gap watch sets it when it moves the position to a new stream; so where the
// two differ, a release before this one (which may skip a left-out body or a conflict) wrote since,
// and the coverage begins again, now. It begins too where none is held (as on the first batch after
// the columns came). A batch of another epoch than the stored one leaves the two different: the gap
// watch then begins the coverage at the new stream.
func RecordApplied(ctx context.Context, tx pgx.Tx, durable string, epoch int64, seq uint64, published time.Time, acknowledged []time.Time, open time.Time) error {
	_, err := tx.Exec(ctx, `update ci_event_positions set
			last_applied_seq = case when stream_epoch = $2 then greatest(last_applied_seq, $3) else last_applied_seq end,
			last_applied_published_at = case when stream_epoch = $2 then greatest(last_applied_published_at, $4)
				else last_applied_published_at end,
			last_commit_at = now(),
			oldest_open_published_at = null,
			behind_since = case when stream_epoch = $2 and behind_since = any($5) then $6 else behind_since end,
			coverage_since = case when $7 and stream_epoch = $2 and
				(coverage_since is null or coverage_commit_at is distinct from last_commit_at) then now()
				else coverage_since end,
			coverage_commit_at = case when $7 and stream_epoch = $2 then now() else coverage_commit_at end
		where durable = $1 and worker = 0`, durable, epoch, int64(seq), published, acknowledged, open, durable == bus.DispatchCICopiesPosition)
	return err
}
