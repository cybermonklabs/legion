package outbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/lockwaittest"
)

func readMessageIDRows(t *testing.T, database *store.Store, ids []int64) map[int64]formedRow {
	t.Helper()
	rows, err := readMessageIDForms(context.Background(), database, ids)
	if err != nil {
		t.Fatalf("read the events' message ID forms: %v", err)
	}
	return rows
}

func readMessageIDForms(ctx context.Context, database *store.Store, ids []int64) (map[int64]formedRow, error) {
	rows, err := database.Pool.Query(ctx, `
		select e.id, case when m.event_id is null then `+idFormToday.sql()+`
			else coalesce(m.message_id_form, `+idFormUnset.sql()+`) end, m.message_id_value
		from events e left join event_message_ids m on m.event_id = e.id
		where e.id = any($1::bigint[])
	`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := make(map[int64]formedRow, len(ids))
	for rows.Next() {
		var id int64
		var form int16
		var value uuid.NullUUID
		if err := rows.Scan(&id, &form, &value); err != nil {
			return nil, err
		}
		found[id] = formedRow{form: idForm(form), value: value.UUID}
	}
	return found, rows.Err()
}

func eventMessageIDs(written []model.Event) []int64 {
	ids := make([]int64, len(written))
	for i := range written {
		ids[i] = written[i].ID
	}
	return ids
}

// commitMessageIDCutoff commits the cutoff the agreement pass records, at the events the database
// holds now, so every event appended after it is above it.
func commitMessageIDCutoff(t *testing.T, database *store.Store) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if err := RecordMessageIDCutoff(t.Context(), tx); err != nil {
		t.Fatalf("record the message ID cutoff: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// recordFormsAs records the forms of written under holder's hold, as the outbox's first topic
// send of each records them, for a test whose scan must find them recorded.
func recordFormsAs(t *testing.T, deps Deps, holder uuid.UUID, database *store.Store, written ...model.Event) {
	t.Helper()
	if mine, err := recordForms(t.Context(), deps, holder, readMessageIDRows(t, database, eventMessageIDs(written))); err != nil || !mine {
		t.Fatalf("record the events' message ID forms under the outbox's own hold: mine=%t error=%v", mine, err)
	}
}

func lapseMessageIDHolder(ctx context.Context, database *store.Store, holder uuid.UUID) error {
	tag, err := database.Pool.Exec(ctx, `
		update duty_holds set expires_at = clock_timestamp() - interval '1 second' where name = $1 and holder = $2
	`, publisherHold, holder)
	if err == nil && tag.RowsAffected() != 1 {
		err = fmt.Errorf("lapsed %d rows of holder %s, want one", tag.RowsAffected(), holder)
	}
	return err
}

func lapseMessageIDHold(t *testing.T, database *store.Store, holder uuid.UUID) {
	t.Helper()
	if err := lapseMessageIDHolder(t.Context(), database, holder); err != nil {
		t.Fatal(err)
	}
}

func readMessageIDCutoff(t *testing.T, database *store.Store) *int64 {
	t.Helper()
	var cutoff *int64
	if err := database.Pool.QueryRow(t.Context(), `select event_cutoff from outbox_message_id_state where id`).Scan(&cutoff); err != nil {
		t.Fatal(err)
	}
	return cutoff
}

// cutoffText is a cutoff as a failure names it: its event id, or none.
func cutoffText(cutoff *int64) string {
	if cutoff == nil {
		return "none"
	}
	return strconv.FormatInt(*cutoff, 10)
}

func takeMessageIDHold(t *testing.T, box *Outbox) *duty.Hold {
	t.Helper()
	hold, _ := box.tryHold(t.Context())
	if hold == nil {
		t.Fatal("the outbox did not take the publisher hold")
	}
	t.Cleanup(func() { _ = hold.Lapse(context.Background()) })
	return hold
}

func holdNamesItsHolder(t *testing.T, database *store.Store, holder uuid.UUID) bool {
	t.Helper()
	var named bool
	if err := database.Pool.QueryRow(t.Context(), `
		select exists (select from duty_holds where name = $1 and holder = $2 and build_holder = holder)
	`, publisherHold, holder).Scan(&named); err != nil {
		t.Fatal(err)
	}
	return named
}

// runMessageIDSuccessor runs box until every one of written is marked published.
func runMessageIDSuccessor(t *testing.T, box *Outbox, scene *laneScene, written []model.Event) {
	t.Helper()
	stop := runOn(t, box)
	defer stop()
	waitFor(t, "the next holder marking every event published", func() bool {
		for _, event := range written {
			if publishedAt(t, scene.database, event.ID) == nil {
				return false
			}
		}
		return true
	})
}

func assertMessageIDForms(t *testing.T, database *store.Store, ids []int64, want idForm) {
	t.Helper()
	rows := readMessageIDRows(t, database, ids)
	if len(rows) != len(ids) {
		t.Fatalf("read %d forms, want %d", len(rows), len(ids))
	}
	for id, row := range rows {
		if row.form != want {
			t.Fatalf("event %d has form %d, want %d", id, row.form, want)
		}
	}
}

// assertMessageIDHeaders fails t unless every topic send the stream holds of written goes under
// its row's recorded form, want, and no stored envelope or header holds a row's stored value;
// the envelope's own identity is the event's whatever the form.
func assertMessageIDHeaders(t *testing.T, scene *laneScene, written []model.Event, want idForm) {
	t.Helper()
	assertMessageIDForms(t, scene.database, eventMessageIDs(written), want)
	assertRecordedMessageIDHeaders(t, scene, written)
}

func assertRecordedMessageIDHeaders(t *testing.T, scene *laneScene, written []model.Event) {
	t.Helper()
	rows := readMessageIDRows(t, scene.database, eventMessageIDs(written))
	for _, message := range streamMessages(t, scene.conn) {
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatal(err)
		}
		id := sourceEventID(t, item)
		row, ok := rows[id]
		if !ok {
			t.Fatalf("the stream holds event %d, which the test did not write", id)
		}
		header, err := json.Marshal(message.Header)
		if err != nil {
			t.Fatal(err)
		}
		if row.value != uuid.Nil {
			for _, private := range [][]byte{[]byte(row.value.String()), row.value[:]} {
				if bytes.Contains(message.Data, private) || bytes.Contains(header, private) {
					t.Fatalf("event %d's stored envelope or header on %s holds its stored value", id, message.Subject)
				}
			}
		}
		if item.EventID != fmt.Sprintf("dispatch-%d", id) || item.SourceEventID != fmt.Sprint(id) {
			t.Fatalf("event %d's envelope on %s names itself %q (source %q), want dispatch-%d", id, message.Subject, item.EventID, item.SourceEventID, id)
		}
		if destinationKey(message.Subject) != ownerTopicKey {
			continue
		}
		if item.DedupeKey != item.EventID {
			t.Fatalf("event %d's topic send on %s carries dedupe key %q, want its event id", id, message.Subject, item.DedupeKey)
		}
		got := message.Header.Get(natsgo.MsgIdHdr)
		if row.form == idFormNew && (!strings.HasPrefix(got, "dispatch-m1-") || len(got) != len("dispatch-m1-")+64) {
			t.Fatalf("event %d's topic send on %s goes under %q, want the new form", id, message.Subject, got)
		}
		if expected := topicSendID(row, item); got != expected {
			t.Fatalf("event %d's topic send on %s goes under %q, want its recorded form's %q", id, message.Subject, got, expected)
		}
	}
}

// backendWaitsOn reports whether the backend waiter has recorded waits for a lock blocker holds.
func backendWaitsOn(t *testing.T, database *store.Store, waiter, blocker uint32) bool {
	t.Helper()
	var waiting bool
	if err := database.Pool.QueryRow(t.Context(), `
		select exists (select from pg_stat_activity where pid = $1 and `+lockwaittest.Waiting+`
			and $2 = any(pg_blocking_pids(pid)))
	`, waiter, blocker).Scan(&waiting); err != nil {
		t.Fatal(err)
	}
	return waiting
}

// topicSendID is the Nats-Msg-Id of a topic send, or of the stand-in sent in its place, under its
// row's form. A stand-in carries its send's topic, so it goes under the id of the send it replaces.
func topicSendID(row formedRow, item contracts.Envelope) string {
	if id := newFormID(row, item); id != "" {
		return id
	}
	return bus.StoredMsgID(item)
}

// predictForms answers the form recordForms would record for each row now, writing nothing.
func predictForms(ctx context.Context, db store.Queryer, ids []int64) (map[int64]formedRow, error) {
	read, err := db.Query(ctx, `
		select e.id, case when m.event_id is null then `+idFormToday.sql()+`
			else coalesce(m.message_id_form, `+deciding+`) end, m.message_id_value
		from events e left join event_message_ids m on m.event_id = e.id
		where e.id = any($1::bigint[])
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
