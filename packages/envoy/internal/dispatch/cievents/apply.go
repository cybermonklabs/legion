package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
)

// Raw is one CI-lane message as the stream holds it: its subject, its headers, its data (the
// envelope, as the publisher encoded it), the stream's epoch at the fetch and the message's stream
// sequence, and its publish time. CanHold and Hold are the intake's for a live message: a handler
// that holds it calls its Message's AfterCommit, which registers the work through Hold with the
// message's id and the handler's effect, so the work's NakWithDelay can drop that claim. A message
// with neither, one the intake read from a parked row, cannot be held.
type Raw struct {
	Subject     string
	Header      map[string][]string
	Data        []byte
	StreamEpoch int64
	StreamSeq   uint64
	PublishedAt time.Time
	CanHold     func() bool
	Hold        func(id, effect string, work func(HeldMessage))
}

// The reasons a message is parked in ci_event_parked (D6): undecodable, no handler in this build
// for its kind (a repair's by its payload's kind), and poison (a handler's ErrPoison, or a write
// Postgres refused with a data or integrity error, with the error text kept).
const (
	ParkedUndecodable = "undecodable"
	ParkedNoHandler   = "no_handler"
	ParkedPoison      = "poison"
)

// ParkedReasons are every reason a message is parked with: ci_event_parked's reason check holds
// exactly these.
var ParkedReasons = []string{ParkedUndecodable, ParkedNoHandler, ParkedPoison}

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

// The reasons a message on the lane is refused (D6, plans v11.4, v11.6 and v11.10): acknowledged,
// never applied and never parked. Any NATS user with a JetStream API request can name a lane subject
// as its reply and so put the server's answer on the lane: under a subject dispatch-ci's filters do
// not name (RefusedSubject); a direct get's answer, which carries the server's headers whatever body
// it holds (RefusedDirectGet); another API answer, such as a STREAM.MSG.GET wrapper, whose top-level
// type names the API, or a status-only answer, stored with no body (RefusedAPIResponse); an envelope
// whose Nats-Msg-Id is absent or is not its source_event_id, as a direct get with no_hdr stores one
// (RefusedMsgID); and a stored lane message a pull request copied back onto the lane under a newer
// stream sequence, whose dedupe key is applied already (RefusedDuplicate).
const (
	RefusedSubject     = "subject"
	RefusedDirectGet   = "direct_get"
	RefusedAPIResponse = "api_response"
	RefusedMsgID       = "msg_id"
	RefusedDuplicate   = "duplicate"
)

// laneKinds are the kinds of dispatch-ci's six filters, notifications.ci.*.*.<kind> (D19).
var laneKinds = []string{
	contracts.GithubCheckRun, "check_suite", contracts.GithubStatusKind, contracts.GithubWorkflowRun,
	contracts.GithubWorkflowJob, contracts.GithubCIRepair,
}

// directGetHeaders are the headers the server sets on a direct get's answer, none of which a lane
// publisher sets.
var directGetHeaders = []string{"Nats-Stream", "Nats-Sequence", "Nats-Subject", "Nats-Time-Stamp"}

// apiResponseType begins the top-level type of every JetStream API answer.
const apiResponseType = "io.nats.jetstream.api.v1."

// Refusal is the error of a message on the lane that is refused, with the reason (Refused*).
type Refusal struct {
	Reason string
	Err    error
}

func (r *Refusal) Error() string { return "cievents: refused (" + r.Reason + "): " + r.Err.Error() }

func (r *Refusal) Unwrap() error { return r.Err }

// refusal is raw's Refusal, nil for a message under a lane subject that is no JetStream API answer:
// checked before the envelope decodes and before any claim. A status-only JetStream answer sent to a
// lane subject (a pull's "100 Idle Heartbeat", "404 No Messages" or "408 Request Timeout", a direct
// get's "404 Message Not Found") is stored with no body, and the stream strips its status line on
// ingest (nats-server v2.15.4 stream.go processInboundJetStreamMsg, removeHeaderStatusIfPresent), so
// it arrives as a message with no body and perhaps a few Nats-* headers; a lane envelope always has a
// body. A Status header is refused too, for a server that keeps it.
func refusal(raw Raw) *Refusal {
	tokens := strings.Split(raw.Subject, ".")
	if len(tokens) != 5 || tokens[0] != "notifications" || tokens[1] != "ci" || tokens[2] == "" || tokens[3] == "" ||
		!slices.Contains(laneKinds, tokens[4]) {
		return &Refusal{Reason: RefusedSubject, Err: fmt.Errorf("the subject %q is under none of dispatch-ci's filters", raw.Subject)}
	}
	for name, values := range raw.Header {
		for _, direct := range directGetHeaders {
			if strings.EqualFold(name, direct) {
				return &Refusal{Reason: RefusedDirectGet, Err: fmt.Errorf("the message carries %s", name)}
			}
		}
		if strings.EqualFold(name, "Status") {
			return &Refusal{Reason: RefusedAPIResponse, Err: fmt.Errorf("the message is a JetStream status answer, %v", values)}
		}
	}
	if len(raw.Data) == 0 {
		return &Refusal{Reason: RefusedAPIResponse, Err: fmt.Errorf("the message has no body, as a stored status answer, headers %v", raw.Header)}
	}
	var typed struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw.Data, &typed) == nil && strings.HasPrefix(typed.Type, apiResponseType) {
		return &Refusal{Reason: RefusedAPIResponse, Err: fmt.Errorf("the body is a JetStream API answer, %s", typed.Type)}
	}
	return nil
}

// messageIDRefusal is raw's Refusal where its Nats-Msg-Id header is absent, or is neither its
// envelope's source_event_id nor that id's republish form (republishOf): every CI-lane producer
// publishes through bus.Client.PublishCI, which sets the header to that id, and W1-A5 republishes a
// delivery whose first copy a planted duplicate took under <id>.republish.<seq>, while a JetStream
// answer that copies an envelope onto the lane carries none (a direct get with no_hdr) or another.
// It is checked once the envelope decodes, before any claim; a replay message's id is its own,
// replay:<kind>:<stream_epoch>:<stream_seq>. The dedupe key stays the envelope's, so a delivery and
// its republish apply once together.
func messageIDRefusal(raw Raw) *Refusal {
	var stored struct {
		SourceEventID string `json:"source_event_id"`
	}
	_ = json.Unmarshal(raw.Data, &stored)
	id := ""
	for name, values := range raw.Header {
		if strings.EqualFold(name, "Nats-Msg-Id") && len(values) > 0 {
			id = values[0]
		}
	}
	if id != "" && id == stored.SourceEventID {
		return nil
	}
	if of, ok := republishOf(id); ok && of == stored.SourceEventID {
		return nil
	}
	return &Refusal{Reason: RefusedMsgID, Err: fmt.Errorf("its Nats-Msg-Id %q is not its source_event_id %q", id, stored.SourceEventID)}
}

// republishSuffix joins a delivery's id to the sequence of its republish: <id>.republish.<seq>.
const republishSuffix = ".republish."

// republishOf is the id a republish message id names: msgID is <id>.republish.<seq>, id non-empty
// and seq a positive decimal integer written as strconv writes it, with nothing after it. It is the
// inverse of W1-A5's contracts.CIRepublishMsgID, which this build does not have yet; that function
// replaces this one once it lands.
func republishOf(msgID string) (string, bool) {
	at := strings.LastIndex(msgID, republishSuffix)
	if at <= 0 {
		return "", false
	}
	seq := msgID[at+len(republishSuffix):]
	n, err := strconv.ParseUint(seq, 10, 64)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != seq {
		return "", false
	}
	return msgID[:at], true
}

// errApplied is the error of a RefusedDuplicate refusal.
var errApplied = errors.New("its dedupe key is applied already")

// alreadyApplied reports whether the message id has been applied: it holds a claim in
// applied_deliveries for every effect handlers name, none of them pending in ci_event_held (a hold
// whose work has not acknowledged the message is live work), or, for a kind with no handler in this
// build, a ci_event_parked row holds it. The id is the GitHub delivery, or the repair message's id,
// or for a replay message the delivery it stands for. applied_deliveries keeps a claim for
// delivery.AppliedDeliveriesKept (7 days), over the 72 hours the stream keeps a message.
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

// missingMessageID is raw's Refusal where its Nats-Msg-Id header is absent or empty (check 3 of D6's
// six, plan v11.10): checked before the body decodes, so a header-less copy of a lane message, as a
// direct get with no_hdr stores one, never reaches the decoder whatever its body.
func missingMessageID(raw Raw) *Refusal {
	for name, values := range raw.Header {
		if strings.EqualFold(name, "Nats-Msg-Id") && len(values) > 0 && values[0] != "" {
			return nil
		}
	}
	return &Refusal{Reason: RefusedMsgID, Err: errors.New("it carries no Nats-Msg-Id")}
}

// Result is what applying one message did: the kind it was applied or parked under, what the
// intake does with it after the commit, the reason it was parked or refused ("" where it was not)
// with the error that parked, refused or handed it back, whether it was a replay message
// (contracts.RepairReplay), and what each handler that applied it changed.
type Result struct {
	Kind    string
	Outcome Outcome
	Parked  string
	Refused string
	Err     error
	Replay  bool
	Applied []Applied
}

// Decode reads raw as the message its handlers apply (Message). A message under a subject outside
// dispatch-ci's filters, or that is a JetStream API answer (a direct get's headers, a status-only
// answer, or a top-level type that names the API), is refused (a *Refusal); for a live message
// applyOne also refuses one with no Nats-Msg-Id before its body decodes, and after it decodes one
// whose Nats-Msg-Id is not its source_event_id or a republish of it, and one whose dedupe key is
// applied already. The kind is the subject's last token, or a repair's payload kind. A
// replay message (contracts.RepairReplay) is decoded as the delivery it stands for: its original
// delivery's id as its claim, its parked message's pair and publish time, its original body as the
// envelope's payload, and Replayed true. A message whose envelope or repair payload does not decode,
// or that names no message id, is an error, which parks it as undecodable.
func Decode(raw Raw) (Message, error) { return decodeLane(raw, false) }

// decodeLane is Decode; live, for a message fetched from the lane, also refuses one with no
// Nats-Msg-Id before its body decodes (missingMessageID). A parked row, which Decode reads for the
// replay, keeps no headers.
func decodeLane(raw Raw, live bool) (Message, error) {
	msg := Message{
		Subject: raw.Subject, Kind: subjectKind(raw.Subject), StreamEpoch: raw.StreamEpoch, StreamSeq: raw.StreamSeq,
		PublishedAt: raw.PublishedAt, CanHold: raw.CanHold,
	}
	if msg.CanHold == nil {
		msg.CanHold = func() bool { return false }
	}
	if refused := refusal(raw); refused != nil {
		return msg, refused
	}
	if live {
		if refused := missingMessageID(raw); refused != nil {
			return msg, refused
		}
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
				Topic: contracts.GithubCISubject(owner, repo, repair.Kind), DedupeKey: "github." + repair.Delivery,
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

// subjectKind is the last token of a CI-lane subject, notifications.ci.<owner>.<repo>.<kind>.
func subjectKind(subject string) string {
	return subject[strings.LastIndexByte(subject, '.')+1:]
}

// payloadKind is the kind member of a repair payload, "" where none decodes, so a repair parked as
// undecodable is still stored under the kind its payload names when it names one.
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
// poison with the error text; RetryLater rolls back to the savepoint and hands the message back
// later; Held keeps the message's writes and leaves its acknowledgement to the holder. A parked
// repair answer that names its object records its read (RecordParkedRead). Any other error is the
// whole batch's, which the caller hands back: its transaction has to be rolled back.
func ApplyBatch(ctx context.Context, tx pgx.Tx, registry *Registry, batch []Raw) ([]Result, error) {
	if err := lockBatch(ctx, tx, registry, batch); err != nil {
		return nil, err
	}
	results := make([]Result, 0, len(batch))
	for _, raw := range batch {
		result, err := applyOne(ctx, tx, registry, raw, false)
		if err != nil {
			return nil, err
		}
		results = append(results, result)
	}
	return results, nil
}

// ApplyAlone applies raw as ApplyBatch would, in tx of its own, except that any error of its apply
// parks it poison with the error text: it is a message the server has delivered so often that its
// apply is taken to fail every time (D6, a message delivered 5 times). An error is returned only
// where the park itself fails.
func ApplyAlone(ctx context.Context, tx pgx.Tx, registry *Registry, raw Raw) (Result, error) {
	return applyOne(ctx, tx, registry, raw, true)
}

// applyOne applies raw under a savepoint of tx; parkAny parks it poison on any error of its apply.
func applyOne(ctx context.Context, tx pgx.Tx, registry *Registry, raw Raw, parkAny bool) (Result, error) {
	msg, err := decodeLane(raw, true)
	var refusal *Refusal
	if errors.As(err, &refusal) {
		return Result{Kind: msg.Kind, Refused: refusal.Reason, Err: refusal}, nil
	}
	if err != nil {
		result := Result{Kind: msg.Kind, Parked: ParkedUndecodable, Err: err}
		return result, parkOn(ctx, tx, msg, raw.Data, ParkedUndecodable, err)
	}
	if refused := messageIDRefusal(raw); refused != nil {
		return Result{Kind: msg.Kind, Refused: refused.Reason, Err: refused}, nil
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
		// A live message is the hold NeedsMessage asks for: a handler that answers it for one is
		// wrong, and no retry changes that.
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

// applyHandlers claims msg's apply for each handler's effect in tx and applies each handler whose
// claim is new, or pending (ci_event_held: a hold whose work never acknowledged the message, cut off
// by a stop or a crash, so this copy is live work), in the order they registered; a claim held
// already skips its handler. Where hold is set, the message is live: each handler's AfterCommit
// registers its work through hold with the message's id and the handler's effect, and a handler
// that holds it records its claim as pending, in tx, until its work acknowledges the message. It
// answers Hold where a handler held the message.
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
			// The handler finished inline the work a hold left pending.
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

// heldClaim reports whether the claim of id's effect is pending in ci_event_held: its holder's work
// never acknowledged the message, so the copy at hand is live work for the handler again.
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

// poisonous reports whether err is one no retry can apply: a handler's ErrPoison, or Postgres's
// refusal of a write with a data exception (class 22) or an integrity constraint violation
// (class 23). Every other error, a serialization failure, a deadlock, a lost connection or a
// cancelled statement among them, is transient.
func poisonous(err error) bool {
	if errors.Is(err, ErrPoison) {
		return true
	}
	var refused *pgconn.PgError
	return errors.As(err, &refused) && (strings.HasPrefix(refused.Code, "22") || strings.HasPrefix(refused.Code, "23"))
}

// parkOn parks msg, whose envelope is data, with reason and cause's text, under a savepoint of tx,
// and records a parked repair answer's read (RecordParkedRead). A message parked once already keeps
// its first row.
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

// storable is s as Postgres text takes it: no U+0000, which text refuses (SQLSTATE 22021), and
// valid UTF-8, so the bytes of a message that is no envelope are still parked.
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
