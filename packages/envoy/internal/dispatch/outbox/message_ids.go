//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package outbox

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// idForm is the form of the Nats-Msg-Id an event's topic sends go under, recorded on its row
// (events.message_id_form) at the event's first topic send and kept from then on, so every resend
// of the event by any replica or build that reads the row goes under the id its first send did,
// and the stream drops it as a repeat.
type idForm int8

// The forms' values are the ones events.message_id_form stores (its check admits 1 and 2), and the
// outbox's statements write them from these constants.
const (
	// idFormUnset: no topic send of the event has been made under a recorded form yet; the column
	// holds null, which a read coalesces to this value.
	idFormUnset idForm = 0
	// idFormToday: the id the bus derives for the envelope (bus.StoredMsgID), which a build
	// without the row's form also sends under.
	idFormToday idForm = 1
	// idFormNew: messageID of the row's stored value and the send's subject.
	idFormNew idForm = 2
)

// sql is the form's value as a statement writes it.
func (f idForm) sql() string { return strconv.Itoa(int(f)) }

// formedRow is an event's recorded form and its stored value, uuid.Nil where the row holds none.
type formedRow struct {
	form  idForm
	value uuid.UUID
}

const messageIDPrefix = "dispatch-m1-"

// messageID is the Nats-Msg-Id of a topic send whose recorded form is new: SHA-256 of the row's
// stored value and the send's subject, each length-prefixed, so nothing without the row can
// compute it, and every replica and build that reads the row computes the same id. The value is
// in no envelope, no header, no field of model.Event's JSON and no API read of events rows.
func messageID(value uuid.UUID, subject string) string {
	input := make([]byte, 0, 8+len(value)+8+len(subject))
	input = binary.BigEndian.AppendUint64(input, uint64(len(value)))
	input = append(input, value[:]...)
	input = binary.BigEndian.AppendUint64(input, uint64(len(subject)))
	input = append(input, subject...)
	sum := sha256.Sum256(input)
	var id [len(messageIDPrefix) + 2*sha256.Size]byte
	copy(id[:], messageIDPrefix)
	hex.Encode(id[len(messageIDPrefix):], sum[:])
	return string(id[:])
}

// newFormID is the id a topic send carries explicitly, "" where its form is today's, which the
// bus's own call derives as it does for a build without the row's form.
func newFormID(row formedRow, item contracts.Envelope) string {
	if row.form != idFormNew {
		return ""
	}
	return messageID(row.value, item.Topic)
}

// runItem is a lane run's item for send, under its row's form.
func runItem(send *chainSend) bus.BatchItem {
	item := routedEnvelope(send)
	return bus.BatchItem{Item: item, MsgID: newFormID(send.event.formed, item)}
}

// ownerTopicSend reports whether dest is one of the owner's topic family that the event's own
// envelope goes to: the sends whose id the row's form decides. Every other send keeps the id its
// bus call derives.
func ownerTopicSend(dest destination) bool {
	return dest.key() == ownerTopicKey
}

// recordChainForms records the forms of the rows chains make a topic send of, before the window's
// first send, under ctx bounded by recordTimeout and not cancelled with it, so the batches' end
// never abandons a commit already sent. It answers the chains left to send and whether the fence
// held. An owner a row of which the write left unset sends nothing in this batch: each of its
// events is marked formsUnrecorded and its chains are dropped. A batch whose rows all hold a form
// writes nothing.
func recordChainForms(ctx context.Context, deps Deps, holder uuid.UUID, events []*batchEvent, chains []*chain) ([]*chain, bool, error) {
	rows := map[int64]formedRow{}
	unset := false
	for _, c := range chains {
		for _, send := range c.sends {
			if ownerTopicSend(send.dest) {
				rows[send.event.event.ID] = send.event.formed
				unset = unset || send.event.formed.form == idFormUnset
			}
		}
	}
	if !unset {
		return chains, true, nil
	}
	recording, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	mine, err := recordForms(recording, deps, holder, rows)
	if err != nil || !mine {
		return nil, mine, err
	}
	unrecorded := map[string]struct{}{}
	for _, event := range events {
		if row, ok := rows[event.event.ID]; ok {
			event.formed = row
			if row.form == idFormUnset {
				unrecorded[event.owner] = struct{}{}
			}
		}
	}
	if len(unrecorded) == 0 {
		return chains, true, nil
	}
	for _, event := range events {
		_, event.formsUnrecorded = unrecorded[event.owner]
	}
	return slices.DeleteFunc(chains, func(c *chain) bool {
		_, ok := unrecorded[c.owner]
		return ok
	}), true, nil
}

// deciding is the one expression that decides a form, from the row's value, the state row's
// cutoff and the registry as they stand when the statement runs: new only for a row holding a
// value, above a recorded cutoff, while the registry holds no row of an earlier build, live or
// lapsed. A null cutoff compares to nothing, so the row records today.
var deciding = `case when e.message_id_value is not null
		and e.id > (select event_cutoff from outbox_message_id_state where id)
		and not ` + processes.EarlierMessageIDBuildRegisteredSQL + `
		then ` + idFormNew.sql() + ` else ` + idFormToday.sql() + ` end`

// recordFormsStatement records the forms of the unset rows of $3, fenced on the hold of $1 naming
// $2 as recordBatch's fence is, but on clock_timestamp(), and answers whether the fence held with
// each row it recorded.
var recordFormsStatement = `
	with hold as materialized (
		select exists (
			select from duty_holds where name = $1 and holder = $2 and expires_at > clock_timestamp()
		) as mine
	), recorded as (
		update events e set message_id_form = ` + deciding + `
		where e.id = any($3::bigint[]) and e.message_id_form is null and (select mine from hold)
		returning e.id, e.message_id_form, e.message_id_value
	)
	select hold.mine, recorded.id, recorded.message_id_form, recorded.message_id_value
	from hold left join recorded on true`

// recordForms records, for each row of rows whose form is unset, the form the rule decides, in
// one transaction inside the outbox's one-statement gate, fenced on holder's hold as recordBatch
// is but on clock_timestamp(), since the transaction's now() is its begin. It sets each recorded
// form in rows and answers whether the fence held. A row the update skipped although the fence
// held was recorded by another process's write it waited on, and stays unset in rows.
//
// A revert after a take waits on this transaction's row locks and reads each row again once it
// ends, so a form recorded here after the hold went elsewhere is reverted all the same; the outbox
// pool's idle-transaction bound (store.OutboxIdleTransactionTimeout) ends such a wait for a
// transaction whose client vanished.
func recordForms(ctx context.Context, deps Deps, holder uuid.UUID, rows map[int64]formedRow) (bool, error) {
	ids := make([]int64, 0, len(rows))
	for id, row := range rows {
		if row.form == idFormUnset {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return true, nil
	}
	mine := false
	err := deps.lanes.statement(func() error {
		tx, err := deps.Store.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		recorded, err := tx.Query(ctx, recordFormsStatement, publisherHold, holder, ids)
		if err != nil {
			return err
		}
		defer recorded.Close()
		for recorded.Next() {
			var id *int64
			var form *int16
			var value uuid.NullUUID
			if err := recorded.Scan(&mine, &id, &form, &value); err != nil {
				return err
			}
			if id != nil {
				rows[*id] = formedRow{form: idForm(*form), value: value.UUID}
			}
		}
		if err := recorded.Err(); err != nil {
			return err
		}
		if deps.beforeFormsCommit != nil {
			deps.beforeFormsCommit()
		}
		return tx.Commit(ctx)
	})
	if err != nil {
		return false, fmt.Errorf("record the topic sends' message ID forms: %w", err)
	}
	return mine, nil
}

// lockMessageIDState locks the state row before a cutoff write reads the registry, the hold and
// the events, so a stalled writer cannot write a cutoff it read before a later clear committed. Its
// wait lifts the session's default statement_timeout and keeps any bound the transaction set of
// its own (store.ExecLockWait): an agreement or a revert ahead holds the row through its whole
// transaction.
func lockMessageIDState(ctx context.Context, tx pgx.Tx) error {
	if err := store.ExecLockWait(ctx, tx, `select id from outbox_message_id_state where id for update`); err != nil {
		return fmt.Errorf("lock the message ID state: %w", err)
	}
	return nil
}

var agreementIdleBound = "set local idle_in_transaction_session_timeout = " +
	strconv.FormatInt(store.OutboxIdleTransactionTimeout.Milliseconds(), 10)

// RecordMessageIDCutoff is the agreement pass's write of the cutoff, run in the announcing
// transaction (startup.Deps.Agreed). It records the events' last id, the cutoff a row must be
// above to take the new form, only where no cutoff stands, while the publisher hold's row names
// this build and while the registry holds no row of an earlier build, live or lapsed: an absent
// hold row, or one an earlier build's take left, may stand for a build that sent rows under
// today's form since. A standing cutoff stays where it is, so a row committed above it takes the
// new form at its first send however many agreements come first, as a backlog does across an
// outage of the publisher; the revert after a take is the write that records it again or clears
// it.
//
// Before it locks the state row it bounds, for the rest of the announcing transaction, how long
// that transaction may sit idle to the outbox pool's bound (store.OutboxIdleTransactionTimeout),
// set local, so the shared pool's sessions keep their own: an announcer that freezes while it
// holds the lock loses its session within that bound, and the revert after a take
// (revertAfterTake), which waits for the lock, goes on.
func RecordMessageIDCutoff(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, agreementIdleBound); err != nil {
		return fmt.Errorf("bound the agreement's idle time: %w", err)
	}
	if err := lockMessageIDState(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		update outbox_message_id_state
		set event_cutoff = (select coalesce(max(id), 0) from events), cutoff_at = now()
		where id and event_cutoff is null and not `+processes.EarlierMessageIDBuildRegisteredSQL+`
		  and `+duty.HoldNamesBuildSQL("$1"), publisherHold); err != nil {
		return fmt.Errorf("record the message ID cutoff: %w", err)
	}
	return nil
}

// revertForms records today on each row of a chunk of ids that is still unpublished and whose form
// is new or unset. The revert takes its chunks from revertRows, every unpublished row the outbox
// can send, as readBatchSQL reads them: a pending command is never published, and with its
// predicate an index on the unpublished events (events_outbox_owner) serves the read, where the
// whole table would otherwise be read. It walks them through a cursor, revertChunk rows a fetch
// whatever their form, so each statement does one chunk's work, well inside the role's statement
// timeout (store.RoleStatementTimeout), however large the backlog.
var revertForms = `
	update events set message_id_form = ` + idFormToday.sql() + `
	where id = any($1::bigint[]) and published_at is null
		and (message_id_form = ` + idFormNew.sql() + ` or message_id_form is null)`

const revertChunk = 1000

const revertRows = `select id from events where published_at is null and (payload ->> 'pending') is distinct from 'true'`

var (
	revertDeclare = `declare revert_forms cursor for ` + revertRows
	revertFetch   = `fetch forward ` + strconv.Itoa(revertChunk) + ` from revert_forms`
)

// revertTakeOver runs the revert (revertAfterTake) after a take that named no build
// (duty.Hold.BuildNamed), before the intent pass or a scan sends anything under hold: such a take
// is a take-over from an earlier build, or from a holder whose build cannot be read, which may
// have sent any unpublished row under today's form. It answers revertFailed where the revert did
// not commit, and the turn ends with nothing sent: the hold then still names no build, so the
// next take reverts again.
func (o *Outbox) revertTakeOver(ctx context.Context, hold *duty.Hold) holdEnd {
	if hold.BuildNamed() {
		return ""
	}
	if o.beforeRevert != nil {
		o.beforeRevert()
	}
	if err := revertAfterTake(ctx, o.deps, o.instance); err != nil {
		slog.Error("dispatch outbox: revert the topic sends' message ID forms after a take-over", "instance", o.instance, "error", err)
		return revertFailed
	}
	return ""
}

// revertAfterTake is the transaction a take that named no build runs before anything is sent
// under it: such a take is a take-over from an earlier build, which may have sent any unpublished
// row under today's form. It records today on every unpublished row whose form is new or unset, a
// chunk at a time (revertForms), waiting on any forms' transaction still open on such a row and
// reading it again once that ends; then, under the state row's lock, clears the cutoff while the
// registry holds a row of an earlier build, live or lapsed, or records one; and last names this
// build on the hold (duty.NameBuild), fenced on clock_timestamp(), so a holder stalled past its
// expiry rolls back instead of reverting a later holder's rows. The naming takes the hold's row
// lock only across the commit, so the hold's renewal never waits behind the events or the state
// row.
func revertAfterTake(ctx context.Context, deps Deps, holder uuid.UUID) error {
	tx, err := deps.Store.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("revert the topic sends' message ID forms: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := revertEveryChunk(ctx, tx); err != nil {
		return fmt.Errorf("revert the topic sends' message ID forms: %w", err)
	}
	if err := lockMessageIDState(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		with fleet as (select `+processes.EarlierMessageIDBuildRegisteredSQL+` as earlier)
		update outbox_message_id_state set
			event_cutoff = case when fleet.earlier then null else (select coalesce(max(id), 0) from events) end,
			cutoff_at = case when fleet.earlier then null else now() end
		from fleet where id
	`); err != nil {
		return fmt.Errorf("record the message ID cutoff after a take: %w", err)
	}
	if err := duty.NameBuild(ctx, tx, publisherHold, holder); err != nil {
		if errors.Is(err, duty.ErrHoldLost) {
			return errNotTheHolder
		}
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("revert the topic sends' message ID forms: %w", err)
	}
	return nil
}

func revertEveryChunk(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, revertDeclare); err != nil {
		return err
	}
	for {
		rows, err := tx.Query(ctx, revertFetch)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return err
		}
		if len(ids) > 0 {
			if _, err := tx.Exec(ctx, revertForms, ids); err != nil {
				return err
			}
		}
		if len(ids) < revertChunk {
			return nil
		}
	}
}
