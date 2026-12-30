//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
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
// its publish time. CanHold and Hold are the intake's for a live message: a handler that holds it
// calls its Message's AfterCommit, which registers the work through Hold with the message's id and
// the handler's effect, so the work's NakWithDelay can drop that claim. A message with neither, one
// the intake read from a parked row, cannot be held. ParkLockConflict is the intake's for a message
// the stream has held so long that a lock conflict ending its apply is taken to recur: ApplyAlone
// parks it lock_conflict for the replayer instead of returning the conflict.
type Raw struct {
	Subject          string
	Data             []byte
	Stream           string
	StreamEpoch      int64
	StreamSeq        uint64
	PublishedAt      time.Time
	CanHold          func() bool
	Hold             func(id, effect string, work func(HeldMessage))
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
)

// ParkedReasons are every reason a message is parked with: ci_event_parked's reason check holds
// exactly these.
var ParkedReasons = []string{ParkedUndecodable, ParkedNoHandler, ParkedPoison, ParkedLockConflict}

// Outcome is what the intake does with a live message once its batch commits.
type Outcome int

const (
	// Acknowledge: the message is applied, claimed before, or parked.
	Acknowledge Outcome = iota
	// Hold: a handler holds the message (Held); the work it registered with AfterCommit acknowledges
	// it, and the intake neither acknowledges nor hands it back.
	Hold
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

func ciCopyKind(kind string) bool {
	switch kind {
	case contracts.GithubCheckRun, contracts.GithubCheckSuite, contracts.GithubWorkflowRun,
		contracts.GithubWorkflowJob, contracts.GithubStatusKind:
		return true
	default:
		return false
	}
}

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
			if len(tokens) == 4 && tokens[0] != "" && tokens[1] != "" && ciCopyKind(tokens[2]) && tokens[3] != "" {
				return tokens[2]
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
		if len(tokens) == 7 && tokens[6] != "" && ciCopyKind(tokens[5]) {
			return tokens[5]
		}
	}
	return ""
}

// The parked record has no transport column. Only the dedicated lanes use
// these subject prefixes; the remaining parked messages came from notifications.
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
		PublishedAt: raw.PublishedAt, CanHold: raw.CanHold,
	}
	if msg.CanHold == nil {
		msg.CanHold = func() bool { return false }
	}
	if msg.Kind == "" {
		return msg, &Refusal{Reason: RefusedSubject, Err: fmt.Errorf("the subject %q on %q is not a CI copy, receipt or repair subject", raw.Subject, raw.Stream)}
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
			// A legacy fixture stores both messages in the notification stream.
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

// ApplyBatch applies batch in stream order in tx, each message under its own savepoint (D6): its
// claim of (its id, each handler's effect) in applied_deliveries, then each handler's Apply. An
// undecodable message is parked undecodable; a kind with no handler parks its message no_handler
// with its whole envelope; a handler's ErrPoison, or a write Postgres refused with a data or
// integrity error (SQLSTATE class 22 or 23), rolls back to the message's savepoint and parks it
// poison with the error text, unless the error holds a lock conflict (ApplyAlone); RetryLater rolls
// back to the savepoint and hands the message back later; Held keeps the message's writes and leaves
// its acknowledgement to the holder. A parked repair answer that names its object records its read
// (RecordParkedRead). A backfill's answer (contracts.RepairColdStart) that names the CI lane
// activation it was read under is acknowledged and applies nothing where that activation is no
// longer the lane's latest control (CheckLane), since a suspension or a later activation followed
// it. Any other error, a lock conflict among them, is the whole batch's, which the caller hands
// back: its transaction has to be rolled back.
//
// Before any row it takes two sets of transaction advisory locks (lockHeads), each in one statement
// that takes its distinct keys in the order of the keys themselves, so two items that share a key
// take it once and in its place. First the lock of every object its messages write, keyed by the
// object's kind and GitHub's id (Target.Object, and a repair answer's object id), taken whether or
// not the record holds a row of it, so every writer of an object waits for the others whatever
// name the repository has and before either inserts the row. Then the hold locks of every head its
// messages or their objects can come to name. For each object, every repository name, every GitHub
// repository id and every commit that its stored row or any message of the batch gives it, the
// stored row read after the object locks so no writer can move it before the apply: each name at
// each commit, and each id at each commit, since an apply keeps the row's name, commit and id where
// it holds them and fills those it lacks from the message, and an earlier message of the batch can
// store the row that a later one fills. Besides those, the head its kind's handler parses
// (Handler.Head), the commit a repair answer's envelope names, whose parked read is recorded though
// its body does not parse (RecordParkedRead), and a receipt's head. A name's lock is keyed by a hash
// of the name and the commit, an id's by a hash of the id and the commit; a name with no id at a
// commit also takes the lock of the id the record holds for the name (ci_evidence_repository_id),
// so a repository's rename does not split them. Only then come each kind's Lock and each message's
// apply. Every transaction that writes the record's objects or a head's CI rows or holds, a batch,
// a retry (ApplyAlone), a replay (Replayer.Batch) and HoldHead (heads alone), takes its object
// locks before its head locks and both before any row lock, so no transaction that holds a head
// lock waits for an object lock, and no two wait for each other's advisory locks.
func ApplyBatch(ctx context.Context, tx pgx.Tx, registry *Registry, batch []Raw) ([]Result, error) {
	messages := make([]decoded, len(batch))
	msgs := make([]Message, len(batch))
	for i, raw := range batch {
		messages[i] = decodeRaw(raw)
		msgs[i] = messages[i].msg
	}
	if err := lockHeads(ctx, tx, registry, msgs); err != nil {
		return nil, err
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

// ApplyAlone applies raw as ApplyBatch would, in tx of its own, except that an error of its
// handlers' apply that ApplyBatch would return parks the message poison with the error text, unless
// it is a lock conflict: it is a message the server has delivered so often that its apply is taken
// to fail every time (D6, a message delivered 5 times). A lock conflict says nothing of the message:
// a deadlock (40P01), a serialization failure (40001), a lock not available (55P03), or a statement
// Postgres ended while ctx lives (57014, which it answers both where the statement_timeout in force
// ended the statement and where a cancel request did), also inside a handler's ErrPoison or its
// Held, and behind the 25P02 a statement the handler ran after the conflict answers. ApplyAlone
// rolls it back to the message's savepoint and returns it, as ApplyBatch does, so the caller hands
// the message back, unless raw's ParkLockConflict is set: then it parks the message lock_conflict
// with the error text, and the replayer applies it later. Before any row it takes the locks of the
// objects and heads the message names (lockHeads), so it waits for a batch that holds them rather
// than lock a row the batch waits for. A lock conflict of that wait is returned whatever
// ParkLockConflict says.
func ApplyAlone(ctx context.Context, tx pgx.Tx, registry *Registry, raw Raw) (Result, error) {
	d := decodeRaw(raw)
	if err := lockHeads(ctx, tx, registry, []Message{d.msg}); err != nil {
		return Result{Kind: d.msg.Kind}, err
	}
	return applyOne(ctx, tx, registry, d, true)
}

func applyOne(ctx context.Context, tx pgx.Tx, registry *Registry, d decoded, parkAny bool) (Result, error) {
	raw, msg, err := d.raw, d.msg, d.err
	var refusal *Refusal
	if errors.As(err, &refusal) {
		return Result{Kind: msg.Kind, Refused: refusal.Reason, Err: refusal}, nil
	}
	if err != nil {
		result := Result{Kind: msg.Kind, Parked: ParkedUndecodable, Err: err}
		return parkOn(ctx, tx, msg, raw.Data, result)
	}
	result := Result{Kind: msg.Kind, Replay: msg.Replayed, Repair: msg.Repair}
	if msg.Receipt != nil {
		applied, err := applyReceipt(ctx, tx, msg)
		if applied.Changed {
			result.Applied = append(result.Applied, applied)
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
	if r := msg.Repair; r != nil && r.Reason == contracts.RepairColdStart && r.Activation > 0 {
		switch err := CheckLane(ctx, tx, r.Activation); {
		case errors.Is(err, ErrLaneChanged):
			return result, nil
		case err != nil:
			return result, err
		}
	}
	if len(handlers) == 0 {
		result.Parked, result.Err = ParkedNoHandler, ErrNoHandler
		return parkOn(ctx, tx, msg, raw.Data, result)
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
		if err := finishReceipt(ctx, savepoint, msg, applied); err != nil {
			return result, err
		}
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
		case lockConflict(ctx, err):
			return nil, outcome, err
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
		if err == nil && msg.Repair == nil && handler.Effect == "ci_"+msg.Kind && !changed.EvidenceChanged() && changed.SHA != "" {
			if err := tx.QueryRow(ctx, `select exists (select from ci_receipt_debts where delivery_guid = $1
				and kind = $2 and raw_seq > answered_through)`, msg.ID, msg.Kind).Scan(&changed.Changed); err != nil {
				return nil, outcome, err
			}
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

// ClaimEffect records in tx that the message id applied effect, and answers whether tx is to apply
// it: false where it was applied before. It is delivery.claimEffect's statement, the key
// (delivery_id, effect) of applied_deliveries.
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
