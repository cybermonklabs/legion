//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package outbox

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// idForm is the form of the Nats-Msg-Id an event's topic sends go under, recorded on its row
// (events.message_id_form) at the event's first topic send and kept from then on, so every resend
// of the event by any replica or build that reads the row goes under the id its first send did,
// and the stream drops it as a repeat.
type idForm int8

const (
	// idFormUnset: no topic send of the event has been made under a recorded form yet.
	idFormUnset idForm = iota
	// idFormToday: the id the bus derives for the envelope (bus.StoredMsgID), which a build
	// without the row's form also sends under.
	idFormToday
	// idFormNew: messageID of the row's stored value and the send's subject.
	idFormNew
)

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

// topicSendID is the Nats-Msg-Id of a topic send, or of the stand-in sent in its place, under its
// row's form. A stand-in carries its send's topic, so it goes under the id of the send it replaces.
func topicSendID(row formedRow, item contracts.Envelope) string {
	if id := newFormID(row, item); id != "" {
		return id
	}
	return bus.StoredMsgID(item)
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
	return dest.forward == nil && dest.intent == nil && dest.key() == ownerTopicKey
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
// value, above a recorded cutoff, while no live process of an earlier build is registered. A null
// cutoff compares to nothing, so the row records today.
func deciding() string {
	return `case when e.message_id_value is not null
		and e.id > (select event_cutoff from outbox_message_id_state where id)
		and not ` + processes.EarlierMessageIDBuildLiveSQL() + `
		then 2 else 1 end`
}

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
		recorded, err := tx.Query(ctx, `
			with hold as materialized (
				select exists (
					select from duty_holds where name = $1 and holder = $2 and expires_at > clock_timestamp()
				) as mine
			), recorded as (
				update events e set message_id_form = `+deciding()+`
				where e.id = any($3::bigint[]) and e.message_id_form is null and (select mine from hold)
				returning e.id, e.message_id_form, e.message_id_value
			)
			select hold.mine, recorded.id, recorded.message_id_form, recorded.message_id_value
			from hold left join recorded on true
		`, publisherHold, holder, ids)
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

// predictForms answers the form recordForms would record for each row now, writing nothing.
func predictForms(ctx context.Context, db store.Queryer, ids []int64) (map[int64]formedRow, error) {
	read, err := db.Query(ctx, `
		select e.id, coalesce(e.message_id_form, `+deciding()+`), e.message_id_value
		from events e where e.id = any($1::bigint[])
	`, ids)
	if err != nil {
		return nil, fmt.Errorf("predict the topic sends' message ID forms: %w", err)
	}
	defer read.Close()
	forms := make(map[int64]formedRow, len(ids))
	for read.Next() {
		var id int64
		var form int16
		var value uuid.NullUUID
		if err := read.Scan(&id, &form, &value); err != nil {
			return nil, fmt.Errorf("predict the topic sends' message ID forms: %w", err)
		}
		forms[id] = formedRow{form: idForm(form), value: value.UUID}
	}
	if err := read.Err(); err != nil {
		return nil, fmt.Errorf("predict the topic sends' message ID forms: %w", err)
	}
	return forms, nil
}

// lockMessageIDState locks the state row before a cutoff write reads the registry, the hold and
// the events, so a stalled writer cannot write a cutoff it read before a later clear committed.
const lockMessageIDState = `select id from outbox_message_id_state where id for update`

// RecordMessageIDCutoff is the agreement pass's write of the cutoff, run in the announcing
// transaction (startup.Deps.Agreed). It records the events' last id, the cutoff a row must be
// above to take the new form, only while the publisher hold's row names this build and no live
// process of an earlier build is registered: an absent row, or one an earlier build's take left,
// may stand for a build that sent rows under today's form since.
func RecordMessageIDCutoff(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, lockMessageIDState); err != nil {
		return fmt.Errorf("lock the message ID state: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		update outbox_message_id_state
		set event_cutoff = (select coalesce(max(id), 0) from events), cutoff_at = now()
		where id and not `+processes.EarlierMessageIDBuildLiveSQL()+`
		  and exists (select from duty_holds where name = $1 and build_holder = holder)
	`, publisherHold); err != nil {
		return fmt.Errorf("record the message ID cutoff: %w", err)
	}
	return nil
}

// revertAfterTake is the transaction a take that named no build runs before anything is sent
// under it: such a take is a take-over from an earlier build, which may have sent any unpublished
// row under today's form. It records today on every unpublished row whose form is new or unset,
// waiting on any forms' transaction still open on such a row and reading it again once that ends;
// then, under the state row's lock, clears the cutoff while a live process of an earlier build is
// registered, or records one; and last names this build on the hold, fenced on clock_timestamp(),
// so a holder stalled past its expiry rolls back instead of reverting a later holder's rows. The
// naming takes the hold's row lock only across the commit, so the hold's renewal never waits
// behind the events or the state row.
func revertAfterTake(ctx context.Context, deps Deps, holder uuid.UUID) error {
	tx, err := deps.Store.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("revert the topic sends' message ID forms: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		update events set message_id_form = 1
		where published_at is null and (message_id_form = 2 or message_id_form is null)
	`); err != nil {
		return fmt.Errorf("revert the topic sends' message ID forms: %w", err)
	}
	if _, err := tx.Exec(ctx, lockMessageIDState); err != nil {
		return fmt.Errorf("lock the message ID state: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		with fleet as (select `+processes.EarlierMessageIDBuildLiveSQL()+` as earlier)
		update outbox_message_id_state set
			event_cutoff = case when fleet.earlier then null else (select coalesce(max(id), 0) from events) end,
			cutoff_at = case when fleet.earlier then null else now() end
		from fleet where id
	`); err != nil {
		return fmt.Errorf("record the message ID cutoff after a take: %w", err)
	}
	named, err := tx.Exec(ctx, `
		update duty_holds set build_holder = holder
		where name = $1 and holder = $2 and expires_at > clock_timestamp()
	`, publisherHold, holder)
	if err != nil {
		return fmt.Errorf("name this build on the publisher hold: %w", err)
	}
	if named.RowsAffected() != 1 {
		return errNotTheHolder
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("revert the topic sends' message ID forms: %w", err)
	}
	return nil
}
