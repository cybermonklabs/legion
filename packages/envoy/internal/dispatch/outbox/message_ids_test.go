package outbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// readMessageIDRows is each row's recorded form and stored value, as the outbox's batch read takes
// them.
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
		select id, coalesce(message_id_form, `+strconv.Itoa(int(idFormUnset))+`), message_id_value from events where id = any($1::bigint[])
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

// baseProcessCommit stands for the commit of the base's build on a baseProcess's registry row. The
// head reads no commit: a row with no message ID forms row is an earlier build to it.
var baseProcessCommit = strings.Repeat("ba5e", 10)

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

// baseProcess stands in for a Dispatch process of a build without this change. It registers in the
// registry of processes as that build does from its start, with no message ID forms row, so the
// head's agreement, revert and forms write read an earlier build while its row stands, live or
// lapsed, until it deregisters or is pruned. Its outbox takes the publisher hold with that build's
// statement, a take that carries no build.
type baseProcess struct {
	database *store.Store
	instance uuid.UUID
	holder   uuid.UUID
}

const baseTakeHold = `insert into duty_holds (name, holder, token, expires_at, token_write)
	values ($1, $2, $3, now() + make_interval(secs => $4), $6)
	on conflict (name) do update
		set holder = excluded.holder, token = excluded.token, expires_at = excluded.expires_at, token_write = excluded.token_write
		where (duty_holds.expires_at <= now() or duty_holds.holder = excluded.holder)
			and (not $5::boolean or duty_holds.token = excluded.token)`

const baseReleaseHold = `with released as (
		delete from duty_holds where name = $1 and holder = $2 returning name)
	select pg_notify('` + duty.HoldReleasedChannel + `', name) from released`

func registerBaseProcess(t *testing.T, database *store.Store) *baseProcess {
	t.Helper()
	base := &baseProcess{database: database, instance: uuid.New(), holder: uuid.New()}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into server_processes (instance, commit, owner_lock_protocol, heartbeat_at) values ($1, $2, $3, now() + interval '1 hour')
	`, base.instance, baseProcessCommit, store.OwnerLockProtocol); err != nil {
		t.Fatalf("register a process of the base's build: %v", err)
	}
	t.Cleanup(func() {
		_, _ = database.Pool.Exec(context.Background(), baseReleaseHold, publisherHold, base.holder)
		_, _ = database.Pool.Exec(context.Background(), `delete from server_processes where instance = $1`, base.instance)
	})
	return base
}

// startBaseProcess registers a process of the base's build and has its outbox take the hold.
func startBaseProcess(t *testing.T, database *store.Store) *baseProcess {
	t.Helper()
	base := registerBaseProcess(t, database)
	base.takeHold(t)
	return base
}

// takeHold takes the publisher hold under the outbox's own holder with the base's statement, as
// the base's outbox does: the process's registry instance and its outbox's holder are two ids.
func (b *baseProcess) takeHold(t *testing.T) {
	t.Helper()
	tag, err := b.database.Pool.Exec(t.Context(), baseTakeHold, publisherHold, b.holder, "", time.Hour.Seconds(), false, uuid.New())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("take the publisher hold as the base's build: %d rows, error %v", tag.RowsAffected(), err)
	}
}

// releaseHold deletes the hold's row and wakes the standbys, as the base's outbox does when it
// stops.
func (b *baseProcess) releaseHold(t *testing.T) {
	t.Helper()
	if _, err := b.database.Pool.Exec(t.Context(), baseReleaseHold, publisherHold, b.holder); err != nil {
		t.Fatal(err)
	}
}

func (b *baseProcess) deregister(t *testing.T) {
	t.Helper()
	if _, err := b.database.Pool.Exec(t.Context(), `delete from server_processes where instance = $1`, b.instance); err != nil {
		t.Fatal(err)
	}
}

// stop ends the process as the base's shutdown does: its outbox releases the hold, then the
// process deregisters.
func (b *baseProcess) stop(t *testing.T) {
	t.Helper()
	b.releaseHold(t)
	b.deregister(t)
}

// die ends the process with no shutdown: the hold lapses at its TTL and the registry row stops
// heartbeating until it is older than processes.PruneAge, where the registry's prune deletes it
// (prune).
func (b *baseProcess) die(t *testing.T) {
	t.Helper()
	lapseMessageIDHold(t, b.database, b.holder)
	if _, err := b.database.Pool.Exec(t.Context(), `update server_processes set heartbeat_at = now() - interval '1 hour' where instance = $1`, b.instance); err != nil {
		t.Fatal(err)
	}
}

// stall stops the process's heartbeat and its outbox's renewal while it still serves: the hold
// lapses, and the registry row's heartbeat falls past processes.LiveWindow and short of
// processes.PruneAge, so the row stands.
func (b *baseProcess) stall(t *testing.T) {
	t.Helper()
	lapseMessageIDHold(t, b.database, b.holder)
	if _, err := b.database.Pool.Exec(t.Context(), `
		update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance = $1
	`, b.instance, 2*processes.LiveWindow.Seconds()); err != nil {
		t.Fatal(err)
	}
}

// prune deletes the process's row as the registry's prune does, once its heartbeat is older than
// processes.PruneAge: the process has left.
func (b *baseProcess) prune(t *testing.T) {
	t.Helper()
	pruned, err := b.database.Pool.Exec(t.Context(), `
		delete from server_processes where instance = $1 and heartbeat_at < now() - make_interval(secs => $2)
	`, b.instance, processes.PruneAge.Seconds())
	if err != nil {
		t.Fatal(err)
	}
	if pruned.RowsAffected() != 1 {
		t.Fatal("the base's process is not past the registry's prune age")
	}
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

// publishMessageIDToday stores written's topic sends as an earlier build's outbox sends them,
// through the bus's own derivation, with no mark.
func publishMessageIDToday(t *testing.T, scene *laneScene, written []model.Event) {
	t.Helper()
	window := scene.client.WindowUntil(nil)
	for _, event := range written {
		item, subjects, err := Envelope(event, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, subject := range subjects {
			item.Topic = subject
			if err := testwait.Receive(t, "the earlier build's stored, unmarked send", window.PublishAsync(item)); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// publishRecordedMessageIDLane stores written's topic sends under their recorded forms, as a head
// that dies between the stream's answer and its mark leaves them.
func publishRecordedMessageIDLane(t *testing.T, scene *laneScene, written []model.Event) {
	t.Helper()
	rows := readMessageIDRows(t, scene.database, eventMessageIDs(written))
	window := scene.client.WindowUntil(nil)
	for _, event := range written {
		item, subjects, err := Envelope(event, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, subject := range subjects {
			item.Topic = subject
			if err := testwait.Receive(t, "the head's stored, unmarked topic send", window.PublishStoredAsync(subject, item, topicSendID(rows[event.ID], item))); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func recordNewMessageIDLane(t *testing.T, scene *laneScene) []model.Event {
	t.Helper()
	commitMessageIDCutoff(t, scene.database)
	written := scene.append(t, 20, 0, 0, 0)
	recordFormsAs(t, scene.outbox.deps, scene.outbox.instance, scene.database, written...)
	assertMessageIDForms(t, scene.database, eventMessageIDs(written), idFormNew)
	return written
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
		if row.form != want {
			t.Fatalf("event %d has form %d, want %d", id, row.form, want)
		}
		got := message.Header.Get(natsgo.MsgIdHdr)
		if want == idFormNew && (!strings.HasPrefix(got, "dispatch-m1-") || len(got) != len("dispatch-m1-")+64) {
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

func TestTheMessageIDOfASendIsOneWayAndStable(t *testing.T) {
	t.Parallel()
	value := uuid.MustParse("12345678-1234-4234-8234-123456789abc")
	first := "notifications.dispatch.issue.T-1.message.created"
	second := "notifications.dispatch.issue.TT.T-1.message.created"
	id := messageID(value, first)
	if want := "dispatch-m1-73ff6412775c2b7556e59b8acd7ed6d2c1e7db24f911cea1ecad695f605d73b5"; id != want {
		t.Fatalf("messageID = %q, want %q: SHA-256 of the 64-bit big-endian length of the value's 16 bytes, those bytes, the subject's length and the subject", id, want)
	}
	if id != messageID(value, first) || id == messageID(value, second) || id == messageID(uuid.MustParse("87654321-1234-4234-8234-123456789abc"), first) {
		t.Fatal("the message ID is not the same on every call, or ignores its stored value or its subject")
	}
	item := contracts.Envelope{EventID: "dispatch-77", DedupeKey: "dispatch-77", SourceEventID: "77", Topic: first}
	if strings.Contains(id, value.String()) || strings.Contains(id, bus.StoredMsgID(item)) {
		t.Fatalf("message ID %q holds the value's text or today's form", id)
	}
	if got := topicSendID(formedRow{form: idFormToday, value: value}, item); got != bus.StoredMsgID(item) {
		t.Fatalf("today's form of a topic send is %q, want the bus's own %q", got, bus.StoredMsgID(item))
	}
	if got := topicSendID(formedRow{form: idFormNew, value: value}, item); got != id {
		t.Fatalf("the new form of a topic send is %q, want %q", got, id)
	}
}

func TestTheFormIsRecordedAtTheFirstTopicSend(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		value    bool
		cutoff   string
		earlier  string
		existing idForm
		want     idForm
	}{
		{"no value", false, "below", "", idFormUnset, idFormToday},
		{"no cutoff", true, "unset", "", idFormUnset, idFormToday},
		{"at the cutoff", true, "equal", "", idFormUnset, idFormToday},
		{"below the cutoff", true, "above", "", idFormUnset, idFormToday},
		{"an earlier build live", true, "below", "1 hour", idFormUnset, idFormToday},
		{"an earlier build whose heartbeat lapsed and whose row stands", true, "below", "-1 hour", idFormUnset, idFormToday},
		{"above the cutoff with a value and no earlier build", true, "below", "", idFormUnset, idFormNew},
		{"recorded today", true, "below", "", idFormToday, idFormToday},
		{"recorded new", true, "above", "1 hour", idFormNew, idFormNew},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			box := holding(t, Deps{Store: database, Publisher: &recordingPublisher{}})
			event := appendIssueMessage(t, database, events.NewBroker())
			var cutoff *int64
			switch c.cutoff {
			case "below":
				cutoff = new(event.ID - 1)
			case "equal":
				cutoff = new(event.ID)
			case "above":
				cutoff = new(event.ID + 1)
			}
			var form *int16
			if c.existing != idFormUnset {
				form = new(int16(c.existing))
			}
			if _, err := database.Pool.Exec(t.Context(), `
				update events set message_id_value = case when $2 then message_id_value end, message_id_form = $3 where id = $1
			`, event.ID, c.value, form); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(t.Context(), `
				update outbox_message_id_state set event_cutoff = $1, cutoff_at = case when $1::bigint is not null then now() end where id
			`, cutoff); err != nil {
				t.Fatal(err)
			}
			if c.earlier != "" {
				if _, err := database.Pool.Exec(t.Context(), `
					insert into server_processes (instance, owner_lock_protocol, heartbeat_at) values (gen_random_uuid(), $1, now() + $2::text::interval)
				`, store.OwnerLockProtocol, c.earlier); err != nil {
					t.Fatal(err)
				}
			}
			ids := []int64{event.ID}
			predicted, err := predictForms(t.Context(), database.Pool, ids)
			if err != nil {
				t.Fatal(err)
			}
			if predicted[event.ID].form != c.want {
				t.Fatalf("predictForms answered form %d, want %d", predicted[event.ID].form, c.want)
			}
			rows := readMessageIDRows(t, database, ids)
			if rows[event.ID].form != c.existing {
				t.Fatalf("predictForms left form %d on the row, want the %d it held", rows[event.ID].form, c.existing)
			}
			if mine, err := recordForms(t.Context(), box.deps, box.instance, rows); err != nil || !mine {
				t.Fatalf("record the forms: mine=%t error=%v", mine, err)
			}
			if rows[event.ID].form != c.want {
				t.Fatalf("recordForms answered form %d, want %d", rows[event.ID].form, c.want)
			}
			assertMessageIDForms(t, database, ids, c.want)
		})
	}
}

func TestEachTopicSendTakesTheNewForm(t *testing.T) {
	t.Parallel()
	for _, window := range []int{1, 200} {
		t.Run(fmt.Sprintf("a window of %d", window), func(t *testing.T) {
			t.Parallel()
			scene := newLaneScene(t, bus.WithMaxPayloadCap(4096))
			scene.outbox.deps.LaneWindow = window
			commitMessageIDCutoff(t, scene.database)
			if _, err := scene.database.Pool.Exec(t.Context(), `update issues set route = 'session:ordinary-copy' where key = 'T-1'`); err != nil {
				t.Fatal(err)
			}
			written := scene.append(t, 20, 0, 5, 10)
			scene.scan(t).await(t)
			scene.assertPublishedWithoutAttempts(t, written)
			assertMessageIDHeaders(t, scene, written, idFormNew)
			standIns, copies := 0, 0
			for _, message := range streamMessages(t, scene.conn) {
				var item contracts.Envelope
				if err := json.Unmarshal(message.Data, &item); err != nil {
					t.Fatal(err)
				}
				if destinationKey(message.Subject) != ownerTopicKey {
					copies++
					if got := message.Header.Get(natsgo.MsgIdHdr); got != bus.StoredMsgID(item) {
						t.Fatalf("the session copy on %s goes under %q, want the bus's own %q", message.Subject, got, bus.StoredMsgID(item))
					}
				}
				if sourceEventID(t, item) == written[4].ID && strings.Contains(item.Payload, `"payload_omitted":true`) {
					standIns++
				}
			}
			if standIns != 2 || copies != 1 {
				t.Fatalf("the stream holds %d stand-ins and %d session copies, want one stand-in on each issue subject and one copy", standIns, copies)
			}
			scene.publisher.mu.Lock()
			defer scene.publisher.mu.Unlock()
			for _, preflight := range scene.publisher.preflights {
				for _, item := range preflight.items {
					if !strings.HasPrefix(item.MsgID, "dispatch-m1-") {
						t.Fatalf("a batch's refusals were asked of %+v, want its new-form id", item)
					}
				}
			}
			for _, call := range scene.publisher.calls {
				for _, item := range call.items {
					if !strings.HasPrefix(item.MsgID, "dispatch-m1-") {
						t.Fatalf("a batch carried %+v, want its new-form id", item)
					}
				}
			}
		})
	}
	t.Run("a role forward and a kept copy", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t)
		roles := newRoleRigOn(t, scene.url, scene.client, scene.conn)
		roles.claim(t, "message-id-forward", "message-id-holder", session.SessionEntry{SelfSubscribed: true})
		roleDeps := roles.deps()
		scene.outbox.deps.RoleClaims, scene.outbox.deps.Sessions = roleDeps.RoleClaims, roleDeps.Sessions
		commitMessageIDCutoff(t, scene.database)
		if _, err := scene.database.Pool.Exec(t.Context(), `update issues set route = 'role:message-id-forward' where key = 'T-1'`); err != nil {
			t.Fatal(err)
		}
		written := scene.append(t, 20, 0, 0, 10)
		scene.scan(t).await(t)
		if _, err := scene.database.Pool.Exec(t.Context(), `update issues set route = 'role:message-id-kept' where key = 'T-1'`); err != nil {
			t.Fatal(err)
		}
		written = append(written, scene.append(t, 20, 20, 0, 30)...)
		scene.scan(t).await(t)
		assertMessageIDHeaders(t, scene, written, idFormNew)
		forwarded, kept := 0, 0
		for _, message := range streamMessages(t, scene.conn) {
			var item contracts.Envelope
			if err := json.Unmarshal(message.Data, &item); err != nil {
				t.Fatal(err)
			}
			var want string
			switch message.Subject {
			case contracts.LegacyAgentSubject("message-id-holder"):
				forwarded++
				want = bus.ForwardMsgID(item.DedupeKey, message.Subject)
			case bus.KeptRoleSubject("message-id-kept"):
				kept++
				want = bus.KeptMsgID(item.DedupeKey, "message-id-kept")
			default:
				continue
			}
			if got := message.Header.Get(natsgo.MsgIdHdr); got != want {
				t.Fatalf("the copy on %s goes under %q, want the bus's own %q", message.Subject, got, want)
			}
		}
		if forwarded != 1 || kept != 1 {
			t.Fatalf("the stream holds %d forwards and %d kept copies, want one of each", forwarded, kept)
		}
	})
	t.Run("a mention's copy and an intent's copy", func(t *testing.T) {
		t.Parallel()
		for _, intent := range []bool{false, true} {
			t.Run(fmt.Sprintf("intent %t", intent), func(t *testing.T) {
				t.Parallel()
				scene := newLaneScene(t)
				commitMessageIDCutoff(t, scene.database)
				const comment = "00000000-0000-4000-8000-000000000047"
				const mentioned = "message-id-mentioned"
				seedMentionDelivery(t, scene.database, comment, mentioned, "failed")
				if _, err := scene.database.Pool.Exec(t.Context(), `update issues set route = $1 where key = 'T-1'`, "session:"+mentioned); err != nil {
					t.Fatal(err)
				}
				lane := make([]model.Event, 20)
				for index := range lane {
					lane[index] = model.Event{
						IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "session", ID: "lane-writer"},
						Payload: model.Message{ID: fmt.Sprintf("message-id-scope-%02d", index), IssueKey: new("T-1"), Body: "lane"},
					}
				}
				lane[9] = model.Event{
					IssueKey: new("T-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
					Payload: map[string]any{"id": comment, "body": "Read this.", "mentions": mentionsOf(mentioned)},
				}
				written := appendEvents(t, scene.database, scene.broker, lane...)
				if intent {
					if _, err := scene.database.Pool.Exec(t.Context(), `
						insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq,
							addressee, reason, delivery, dedupe_id, state, settled_at)
						values ('comment', $1, $2, 1, $3, 'issue:T-1', $4, $5, 'mention', 'steer', $6, 'failed', now())
					`, comment, "session:"+mentioned, written[9].ID, written[9].Seq, mentioned,
						model.CommentMentionIdempotencyKey(comment, "session:"+mentioned, "steer")); err != nil {
						t.Fatal(err)
					}
				}
				scene.scan(t).await(t)
				assertMessageIDHeaders(t, scene, written, idFormNew)
				wantKey := contracts.AgentSendDedupeKey(mentioned, model.CommentMentionIdempotencyKey(comment, "session:"+mentioned, "steer"))
				copies := 0
				for _, message := range streamMessages(t, scene.conn) {
					if message.Subject != contracts.LegacyAgentSubject(mentioned) {
						continue
					}
					copies++
					var item contracts.Envelope
					if err := json.Unmarshal(message.Data, &item); err != nil {
						t.Fatal(err)
					}
					if got := message.Header.Get(natsgo.MsgIdHdr); item.DedupeKey != wantKey || got != bus.StoredMsgID(item) {
						t.Fatalf("the copy under the failed mention's key is keyed %q and goes under %q, want %q and the bus's own %q",
							item.DedupeKey, got, wantKey, bus.StoredMsgID(item))
					}
				}
				if copies != 1 {
					t.Fatalf("the mentioned session's subject holds %d copies of the comment, want one", copies)
				}
			})
		}
	})
	t.Run("the record, document and project families", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t)
		commitMessageIDCutoff(t, scene.database)
		writer := model.Actor{Kind: "session", ID: "lane-writer"}
		document := seedDocument(t, scene.database, nil, "private-ids", writer)
		var families []model.Event
		for index := range 20 {
			families = append(families,
				model.Event{Type: model.StepRecordedEventType, Actor: writer, Payload: model.StepRecordedEventPayload{
					StepRecord: model.StepRecord{ID: uuid.NewString(), Issue: "T-1", Task: "default", Step: index + 1, Kind: "step", Role: "tester"},
					Changed:    []string{"issue"},
				}},
				model.Event{ArtifactID: &document, Type: "artifact.human_edited", Actor: writer,
					Payload: map[string]any{"artifact_id": document, "name": "private-ids.md", "from_version": index + 1, "to_version": index + 2}},
				model.Event{ProjectKey: new("TT"), Type: "project.updated", Actor: writer, Payload: map[string]any{"name": fmt.Sprintf("private ids %d", index)}},
			)
		}
		written := appendEvents(t, scene.database, scene.broker, families...)
		waitFor(t, "every family's events published", func() bool {
			scene.scan(t).await(t)
			for _, event := range written {
				if publishedAt(t, scene.database, event.ID) == nil {
					return false
				}
			}
			return true
		})
		assertMessageIDHeaders(t, scene, written, idFormNew)
		type send struct {
			event   int64
			subject string
		}
		stored := map[send]int{}
		for _, message := range streamMessages(t, scene.conn) {
			stored[send{envelopeEventID(t, message.Data), message.Subject}]++
		}
		for _, event := range written {
			sent := 0
			for key, count := range stored {
				if key.event != event.ID {
					continue
				}
				sent++
				if count != 1 || destinationKey(key.subject) != ownerTopicKey {
					t.Fatalf("%s holds %s event %d %d times, want once on its owner's topic family", key.subject, event.Type, event.ID, count)
				}
			}
			if sent == 0 {
				t.Fatalf("the stream holds no topic send of %s event %d", event.Type, event.ID)
			}
		}
	})
}

func TestAPrePublishedTodayFormIDDoesNotTakeDispatchsEvent(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	commitMessageIDCutoff(t, scene.database)
	written := scene.append(t, 20, 0, 0, 0)
	item, _, err := Envelope(written[4], "")
	if err != nil {
		t.Fatal(err)
	}
	item.Topic = laneSubjects()[0]
	js, err := scene.conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	foreign := item
	foreign.Topic = contracts.LegacyAgentSubject("another-publisher")
	data, err := json.Marshal(foreign)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.PublishMsg(&natsgo.Msg{Subject: foreign.Topic, Data: data,
		Header: natsgo.Header{natsgo.MsgIdHdr: []string{bus.StoredMsgID(item)}}}); err != nil {
		t.Fatalf("publish first under the 5th event's today-form id: %v", err)
	}
	scene.scan(t).await(t)
	bySubject, _ := streamOrder(t, scene.conn)
	want := eventMessageIDs(written)
	for _, subject := range laneSubjects() {
		if !slices.Equal(bySubject[subject], want) {
			t.Fatalf("%s holds %v, want all 20 once and in order, the 5th (%d) among them", subject, bySubject[subject], written[4].ID)
		}
	}
	assertMessageIDForms(t, scene.database, want, idFormNew)
}

func TestAFormReadBeforeTheCutoffIsKeptByTheNextPass(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t, bus.WithPublishAcknowledgementClock(laneAckWait(300*time.Millisecond)))
	cutoff, err := scene.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer cutoff.Rollback(context.Background())
	if err := RecordMessageIDCutoff(t.Context(), cutoff); err != nil {
		t.Fatal(err)
	}
	written := scene.append(t, 20, 0, 0, 0)
	ids := eventMessageIDs(written)
	recorded := make(chan error, 1)
	scene.outbox.deps.afterFormsWrite = sync.OnceFunc(func() {
		forms, err := readMessageIDForms(context.Background(), scene.database, ids)
		for id, row := range forms {
			if err == nil && row.form != idFormToday {
				err = fmt.Errorf("event %d recorded form %d before the cutoff committed, want today's", id, row.form)
			}
		}
		if err == nil {
			err = cutoff.Commit(context.Background())
		}
		recorded <- err
	})
	held := scene.proxy.WithholdPublishAck(bus.Stream, 40)
	defer held.Release()
	run := scene.scan(t)
	testwait.Receive(t, "the stream storing the lane with its answer withheld", held.Held())
	run.await(t)
	if err := testwait.Receive(t, "the forms' write and the cutoff's commit", recorded); err != nil {
		t.Fatal(err)
	}
	held.Release()
	scene.makeDue(t)
	scene.scan(t).await(t)
	scene.assertStored(t, written, "")
	assertMessageIDHeaders(t, scene, written, idFormToday)
}

func TestATakeOverFromAnEarlierBuildRevertsTheUnsentNewForm(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"the earlier build's hold lapses", "the earlier build releases its hold", "a head takes and dies before its revert", "the earlier build takes a head's lapsed hold"} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			scene := newLaneScene(t)
			written := recordNewMessageIDLane(t, scene)
			if end == "the earlier build takes a head's lapsed hold" {
				if err := takeMessageIDHold(t, scene.outbox).Lapse(t.Context()); err != nil {
					t.Fatal(err)
				}
			} else {
				lapseMessageIDHold(t, scene.database, scene.outbox.instance)
			}
			base := startBaseProcess(t, scene.database)
			publishMessageIDToday(t, scene, written)
			if end == "the earlier build's hold lapses" || end == "the earlier build takes a head's lapsed hold" {
				base.die(t)
				base.prune(t)
			} else {
				base.stop(t)
			}
			next := New(scene.outbox.deps)
			if end == "a head takes and dies before its revert" {
				if err := takeMessageIDHold(t, next).Lapse(t.Context()); err != nil {
					t.Fatal(err)
				}
				next = New(scene.outbox.deps)
			}
			runMessageIDSuccessor(t, next, scene, written)
			scene.assertStored(t, written, "")
			last := written[len(written)-1].ID
			if cutoff := readMessageIDCutoff(t, scene.database); cutoff == nil || *cutoff != last {
				t.Fatalf("the head's revert once the base's process had left recorded the cutoff %s, want %d", cutoffText(cutoff), last)
			}
			assertMessageIDHeaders(t, scene, written, idFormToday)
		})
	}
	t.Run("an earlier build still registered clears the cutoff", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t)
		commitMessageIDCutoff(t, scene.database)
		base := registerBaseProcess(t, scene.database)
		first := scene.append(t, 1, 0, 0, 0)
		lapseMessageIDHold(t, scene.database, scene.outbox.instance)
		base.takeHold(t)
		publishMessageIDToday(t, scene, first)
		if _, err := scene.database.Pool.Exec(t.Context(), `update events set next_attempt_at = now() + interval '1 hour' where id = $1`, first[0].ID); err != nil {
			t.Fatal(err)
		}
		base.releaseHold(t)
		next := New(scene.outbox.deps)
		stop := runOn(t, next)
		defer stop()
		waitFor(t, "the head's revert naming its build", func() bool { return holdNamesItsHolder(t, scene.database, next.instance) })
		if cutoff := readMessageIDCutoff(t, scene.database); cutoff != nil {
			t.Fatalf("the revert left the cutoff at %d while an earlier build is registered, want it cleared", *cutoff)
		}
		assertMessageIDForms(t, scene.database, eventMessageIDs(first), idFormToday)
		second := scene.append(t, 1, 1, 0, 0)
		base.deregister(t)
		waitFor(t, "the head holding the second row back behind the first", func() bool {
			var held bool
			if err := scene.database.Pool.QueryRow(t.Context(), `select next_attempt_at is not null from events where id = $1`, second[0].ID).Scan(&held); err != nil {
				t.Fatal(err)
			}
			return held
		})
		if row := readMessageIDRows(t, scene.database, eventMessageIDs(second))[second[0].ID]; row.form != idFormUnset {
			t.Fatalf("the head recorded form %d for the row held behind the backed-off one, want it unset until that one is due", row.form)
		}
		if _, err := scene.database.Pool.Exec(t.Context(), `update events set next_attempt_at = now() where id = any($1)`, []int64{first[0].ID, second[0].ID}); err != nil {
			t.Fatal(err)
		}
		next.signal()
		written := append(first, second...)
		waitFor(t, "both rows published", func() bool {
			return publishedAt(t, scene.database, first[0].ID) != nil && publishedAt(t, scene.database, second[0].ID) != nil
		})
		scene.assertStored(t, written, "")
		assertMessageIDHeaders(t, scene, written, idFormToday)
	})
}

func TestARowSentWhileAnEarlierBuildsLapsedRowStandsIsStoredOnce(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t, bus.WithPublishAcknowledgementClock(laneAckWait(300*time.Millisecond)))
	lapseMessageIDHold(t, scene.database, scene.outbox.instance)
	base := startBaseProcess(t, scene.database)
	base.stall(t)
	head := New(scene.outbox.deps)
	stop := runOn(t, head)
	waitFor(t, "the head's revert naming its build", func() bool { return holdNamesItsHolder(t, scene.database, head.instance) })
	held := scene.proxy.WithholdPublishAck(bus.Stream, 40)
	written := scene.append(t, 20, 0, 0, 0)
	testwait.Receive(t, "the head's lane stored with its answer withheld", held.Held())
	stop()
	held.Release()
	base.takeHold(t)
	publishMessageIDToday(t, scene, written)
	base.releaseHold(t)
	runMessageIDSuccessor(t, New(scene.outbox.deps), scene, written)
	scene.assertStored(t, written, "")
	assertMessageIDHeaders(t, scene, written, idFormToday)
}

func TestAnAgreementLeavesAStandingCutoffWhereItIs(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	commitMessageIDCutoff(t, scene.database)
	lapseMessageIDHold(t, scene.database, scene.outbox.instance)
	written := scene.append(t, 20, 0, 0, 0)
	before := readMessageIDCutoff(t, scene.database)
	if before == nil || *before >= written[0].ID {
		t.Fatalf("the cutoff before the agreement is %s, want one below the lane's first event %d", cutoffText(before), written[0].ID)
	}
	if !holdNamesItsHolder(t, scene.database, scene.outbox.instance) {
		t.Fatal("the lapsed hold's row names no build of this tree")
	}
	commitMessageIDCutoff(t, scene.database)
	if after := readMessageIDCutoff(t, scene.database); after == nil || *after != *before {
		t.Fatalf("an agreement while the hold's row names this build moved the cutoff from %d to %s", *before, cutoffText(after))
	}
	runMessageIDSuccessor(t, New(scene.outbox.deps), scene, written)
	scene.assertStored(t, written, "")
	assertMessageIDHeaders(t, scene, written, idFormNew)
}

func TestARowAnEarlierBuildSentGoesAloneAfterTheTakeOver(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	lapseMessageIDHold(t, scene.database, scene.outbox.instance)
	base := startBaseProcess(t, scene.database)
	written := scene.append(t, 20, 0, 0, 0)
	publishMessageIDToday(t, scene, written)
	assertMessageIDForms(t, scene.database, eventMessageIDs(written), idFormUnset)
	base.stop(t)
	runMessageIDSuccessor(t, New(scene.outbox.deps), scene, written)
	scene.assertStored(t, written, "")
	assertMessageIDHeaders(t, scene, written, idFormToday)
	calls, singles := scene.publisher.snapshot()
	for _, call := range calls {
		for _, item := range call.items {
			t.Errorf("event %s, which the earlier build sent, went in a fast batch on %s after the take-over's revert", item.Item.SourceEventID, item.Item.Topic)
		}
	}
	sent := map[string]int{}
	for _, item := range singles {
		sent[item.SourceEventID]++
	}
	for _, event := range written {
		if got := sent[fmt.Sprint(event.ID)]; got < len(laneSubjects()) {
			t.Errorf("the head sent event %d alone %d times, want it on each of its %d subjects", event.ID, got, len(laneSubjects()))
		}
	}
}

func TestATakeOverBetweenTwoProcessesOfThisBuildRevertsNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		end   string
		setup func(t *testing.T, scene *laneScene) []model.Event
	}{
		{"the first dies between its answer and its mark", firstDiesBetweenItsAnswerAndItsMark},
		{"the first stops cleanly", firstStopsCleanly},
		{"the second takes and dies", secondTakesAndDies},
		{"a head that took from the base dies with its first send stored and unmarked", headThatTookFromTheBaseDiesUnmarked},
	} {
		t.Run(row.end, func(t *testing.T) {
			t.Parallel()
			scene := newLaneScene(t, bus.WithPublishAcknowledgementClock(laneAckWait(300*time.Millisecond)))
			written := row.setup(t, scene)
			runMessageIDSuccessor(t, New(scene.outbox.deps), scene, written)
			scene.assertStored(t, written, "")
			assertMessageIDHeaders(t, scene, written, idFormNew)
		})
	}
}

func firstDiesBetweenItsAnswerAndItsMark(t *testing.T, scene *laneScene) []model.Event {
	t.Helper()
	written := recordNewMessageIDLane(t, scene)
	publishRecordedMessageIDLane(t, scene, written)
	lapseMessageIDHold(t, scene.database, scene.outbox.instance)
	return written
}

func firstStopsCleanly(t *testing.T, scene *laneScene) []model.Event {
	t.Helper()
	written := recordNewMessageIDLane(t, scene)
	publishRecordedMessageIDLane(t, scene, written)
	hold := takeMessageIDHold(t, scene.outbox)
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if got := scene.outbox.publish(ctx, hold); got != stopping {
		t.Fatalf("the stopped holder ended %q, want %q", got, stopping)
	}
	return written
}

func secondTakesAndDies(t *testing.T, scene *laneScene) []model.Event {
	t.Helper()
	written := firstDiesBetweenItsAnswerAndItsMark(t, scene)
	second := New(scene.outbox.deps)
	takeMessageIDHold(t, second)
	lapseMessageIDHold(t, scene.database, second.instance)
	return written
}

func headThatTookFromTheBaseDiesUnmarked(t *testing.T, scene *laneScene) []model.Event {
	t.Helper()
	lapseMessageIDHold(t, scene.database, scene.outbox.instance)
	startBaseProcess(t, scene.database).stop(t)
	scene.publisher.firstGate = make(chan struct{})
	head := New(scene.outbox.deps)
	stop := runOn(t, head)
	waitFor(t, "the head's revert recording the cutoff", func() bool { return readMessageIDCutoff(t, scene.database) != nil })
	held := scene.proxy.WithholdPublishAck(bus.Stream, 40)
	written := scene.append(t, 20, 0, 0, 0)
	testwait.Receive(t, "the head's first send after its take stored with its answer withheld", held.Held())
	stop()
	held.Release()
	assertMessageIDForms(t, scene.database, eventMessageIDs(written), idFormNew)
	return written
}

func TestAFreshDatabasesFirstTakeOpensTheNewForm(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	if _, err := scene.database.Pool.Exec(t.Context(), `delete from duty_holds where name = $1`, publisherHold); err != nil {
		t.Fatal(err)
	}
	box := New(scene.outbox.deps)
	stop := runOn(t, box)
	defer stop()
	waitFor(t, "the first take's revert naming its build", func() bool { return holdNamesItsHolder(t, scene.database, box.instance) })
	if cutoff := readMessageIDCutoff(t, scene.database); cutoff == nil {
		t.Fatal("the first take's revert recorded no cutoff on a database no earlier build serves")
	}
	written := scene.append(t, 20, 0, 0, 0)
	waitFor(t, "the events published", func() bool { return publishedAt(t, scene.database, written[19].ID) != nil })
	scene.assertStored(t, written, "")
	assertMessageIDHeaders(t, scene, written, idFormNew)
}

func TestARevertPastTheHoldsExpiryChangesNothing(t *testing.T) {
	t.Parallel()
	t.Run("a later holder has named the build", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t)
		if _, err := scene.database.Pool.Exec(t.Context(), `delete from duty_holds where name = $1`, publisherHold); err != nil {
			t.Fatal(err)
		}
		stale := New(scene.outbox.deps)
		reached, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		stale.beforeRevert = func() {
			close(reached)
			<-release
		}
		staleHold := takeMessageIDHold(t, stale)
		ended := make(chan holdEnd, 1)
		go func() { ended <- stale.publish(t.Context(), staleHold) }()
		testwait.Receive(t, "the stale holder stopped before its revert", reached)
		lapseMessageIDHold(t, scene.database, stale.instance)
		current := New(scene.outbox.deps)
		currentHold := takeMessageIDHold(t, current)
		if err := revertAfterTake(t.Context(), current.deps, current.instance); err != nil {
			t.Fatal(err)
		}
		written := scene.append(t, 20, 0, 0, 0)
		recordFormsAs(t, current.deps, current.instance, scene.database, written...)
		unblock()
		if got := testwait.Receive(t, "the stale holder's revert", ended); got != revertFailed {
			t.Fatalf("the stale holder ended %q, want %q", got, revertFailed)
		}
		assertMessageIDForms(t, scene.database, eventMessageIDs(written), idFormNew)
		if messages := streamMessages(t, scene.conn); len(messages) != 0 {
			t.Fatalf("the stale holder sent %d messages", len(messages))
		}
		if got := current.scan(t.Context(), currentHold); got.failed || got.fenced || got.natsLost {
			t.Fatalf("the current holder's scan ended %+v", got)
		}
		scene.assertStored(t, written, "")
		assertMessageIDHeaders(t, scene, written, idFormNew)
	})
	t.Run("the hold lapses while the revert waits for the state row", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		seedIssue(t, database, "T-1", nil)
		box := holding(t, Deps{Store: database, Publisher: &recordingPublisher{}})
		commitMessageIDCutoff(t, database)
		written := appendIssueMessage(t, database, events.NewBroker())
		recordFormsAs(t, box.deps, box.instance, database, written)
		state, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer state.Rollback(context.Background())
		var statePID uint32
		if err := state.QueryRow(t.Context(), `select pg_backend_pid() from outbox_message_id_state where id for update`).Scan(&statePID); err != nil {
			t.Fatal(err)
		}
		revert := backendMatching("from outbox_message_id_state where id for update")
		deps := box.deps
		deps.Store = tracedStore(t, database, backendPIDTrace{revert})
		done := make(chan error, 1)
		go func() { done <- revertAfterTake(context.Background(), deps, box.instance) }()
		waitFor(t, "the revert waiting for the state row", func() bool { return backendWaitsOn(t, database, revert.pid.Load(), statePID) })
		lapseMessageIDHold(t, database, box.instance)
		if err := state.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the revert past its hold's expiry", done); !errors.Is(err, errNotTheHolder) {
			t.Fatalf("the revert answered %v, want %v", err, errNotTheHolder)
		}
		assertMessageIDForms(t, database, []int64{written.ID}, idFormNew)
	})
	t.Run("a revert that fails waits holdRetry", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		trace := &statementTracer{}
		box := New(Deps{Store: tracedStore(t, database, trace), Publisher: &recordingPublisher{}, Broker: events.NewBroker(), Listen: database.Pool.Listener})
		fake := clocktest.New(time.Time{})
		box.clock = fake
		lapsed := make(chan error, 1)
		box.beforeRevert = sync.OnceFunc(func() { lapsed <- lapseMessageIDHolder(context.Background(), database, box.instance) })
		listening := make(chan struct{})
		box.afterListening = sync.OnceFunc(func() { close(listening) })
		var waits atomic.Int64
		box.afterStandbyWait = func() { waits.Add(1) }
		base := startBaseProcess(t, database)
		takes := func() int { return len(trace.matching("insert into duty_holds")) }
		stop := runOn(t, box)
		defer stop()
		testwait.Receive(t, "the outbox's LISTEN connection", listening)
		since := waits.Load()
		waitFor(t, "the standby waiting with its LISTEN catch-up wake taken", func() bool {
			return waits.Load() > since && len(box.standbyWake) == 0
		})
		base.stop(t)
		if err := testwait.Receive(t, "the take's revert meeting its lapsed hold", lapsed); err != nil {
			t.Fatal(err)
		}
		retryAt := fake.Now().Add(holdRetry)
		fake.AwaitArmedAt(t, "the wait after the failed revert", retryAt)
		failed := takes()
		waitFor(t, "the failed revert's own Lapse waking the standby channel", func() bool {
			if got := takes(); got != failed {
				t.Fatalf("the outbox took the hold again (%d takes after %d) on its own Lapse's wake", got, failed)
			}
			return len(box.standbyWake) == 1
		})
		crossDeadline(fake, retryAt, func() {
			if got := takes(); got != failed {
				t.Fatalf("the outbox took the hold again (%d takes after %d) before holdRetry", got, failed)
			}
		})
		waitFor(t, "the take after holdRetry", box.Publishing)
		if got := takes(); got != failed+1 {
			t.Fatalf("the outbox made %d takes after the failed one, want one", got-failed)
		}
	})
}

func TestAFormsWriteOpenAcrossATakeOverEndsToday(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	commitMessageIDCutoff(t, scene.database)
	written := scene.append(t, 20, 0, 0, 0)
	ids := eventMessageIDs(written)
	forms := readMessageIDRows(t, scene.database, ids)
	formsPID := backendMatching("update events e set message_id_form")
	first := scene.outbox.deps
	first.Store = tracedStore(t, scene.database, backendPIDTrace{formsPID})
	updated, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	first.beforeFormsCommit = func() {
		close(updated)
		<-release
	}
	type answer struct {
		mine bool
		err  error
	}
	firstDone := make(chan answer, 1)
	go func() {
		mine, err := recordForms(context.Background(), first, scene.outbox.instance, forms)
		firstDone <- answer{mine, err}
	}()
	testwait.Receive(t, "the first holder's forms written and not committed", updated)
	lapseMessageIDHold(t, scene.database, scene.outbox.instance)
	base := startBaseProcess(t, scene.database)
	publishMessageIDToday(t, scene, written)
	base.stop(t)
	revertPID := backendMatching("update events set message_id_form")
	nextDeps := scene.outbox.deps
	nextDeps.Store = tracedStore(t, scene.database, backendPIDTrace{revertPID})
	next := New(nextDeps)
	hold := takeMessageIDHold(t, next)
	if hold.BuildNamed() {
		t.Fatal("the take after an earlier build named this build")
	}
	reverted := make(chan error, 1)
	go func() { reverted <- revertAfterTake(context.Background(), next.deps, next.instance) }()
	waitFor(t, "the revert waiting for the open forms' write", func() bool {
		select {
		case err := <-reverted:
			t.Fatalf("the revert committed (%v) while the first holder's forms' write was open", err)
		default:
		}
		return backendWaitsOn(t, scene.database, revertPID.pid.Load(), formsPID.pid.Load())
	})
	unblock()
	if got := testwait.Receive(t, "the first holder's forms' commit", firstDone); got.err != nil || !got.mine {
		t.Fatalf("the first holder's forms' write answered %+v, want it committed under its hold", got)
	}
	for id, row := range forms {
		if row.form != idFormNew {
			t.Fatalf("the first holder recorded event %d as form %d, want new", id, row.form)
		}
	}
	if err := testwait.Receive(t, "the revert's commit", reverted); err != nil {
		t.Fatal(err)
	}
	assertMessageIDForms(t, scene.database, ids, idFormToday)
	if got := next.scan(t.Context(), hold); got.failed || got.fenced || got.natsLost {
		t.Fatalf("the next holder's scan ended %+v", got)
	}
	scene.assertStored(t, written, "")
	assertMessageIDHeaders(t, scene, written, idFormToday)
}

func TestTheFormsWriteIsOneTransactionInsideTheGate(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	commitMessageIDCutoff(t, scene.database)
	written := scene.append(t, 20, 0, 0, 0)
	trace := &statementTracer{}
	deps := scene.outbox.deps
	deps.Store = tracedStore(t, scene.database, trace)
	deps.lanes = newLanes(func() {})
	if _, stopped, _, err := readBatch(t.Context(), deps); err != nil || stopped {
		t.Fatalf("read the batch: stopped=%t error=%v", stopped, err)
	}
	ids := eventMessageIDs(written)
	forms := readMessageIDRows(t, scene.database, ids)
	waiting := make(chan struct{})
	deps.lanes.afterGateWait = sync.OnceFunc(func() { close(waiting) })
	gateHeld := make(chan bool, 1)
	unseen := make(chan error, 1)
	deps.beforeFormsCommit = func() {
		free := deps.lanes.statements.TryLock()
		if free {
			deps.lanes.statements.Unlock()
		}
		gateHeld <- !free
		seen, err := readMessageIDForms(context.Background(), scene.database, ids)
		for id, row := range seen {
			if err == nil && row.form != idFormUnset {
				err = fmt.Errorf("another connection reads event %d's form %d before the forms' write commits", id, row.form)
			}
		}
		unseen <- err
	}
	deps.lanes.lock()
	unlock := sync.OnceFunc(deps.lanes.unlock)
	defer unlock()
	before := len(trace.matching())
	done := make(chan error, 1)
	go func() {
		_, err := recordForms(context.Background(), deps, scene.outbox.instance, forms)
		done <- err
	}()
	select {
	case <-waiting:
	case err := <-done:
		t.Fatalf("recordForms returned (%v) without waiting for the statement gate the test holds", err)
	case <-testwait.Context(t).Done():
		t.Fatal("recordForms neither waited for the statement gate nor returned")
	}
	if got := trace.matching()[before:]; len(got) != 0 {
		t.Fatalf("the forms' write sent %+v while the test held the statement gate", got)
	}
	unlock()
	if !testwait.Receive(t, "the forms' write reaching its commit", gateHeld) {
		t.Fatal("the forms' write let the statement gate go before its commit")
	}
	if err := testwait.Receive(t, "the forms' write", done); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "another connection's read of the forms before their commit", unseen); err != nil {
		t.Fatal(err)
	}
	assertMessageIDForms(t, scene.database, ids, idFormNew)
}

func TestAFormsWriteThatSkipsOrIsRefusedSendsNothingOfItsRows(t *testing.T) {
	t.Parallel()
	t.Run("another holder's open write records the rows first", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t, bus.WithPublishAcknowledgementClock(laneAckWait(300*time.Millisecond)))
		commitMessageIDCutoff(t, scene.database)
		written := scene.append(t, 20, 0, 0, 0)
		ids := eventMessageIDs(written)
		forms := readMessageIDRows(t, scene.database, ids)
		first := scene.outbox
		firstWrite := backendMatching("update events e set message_id_form")
		firstDeps := first.deps
		firstDeps.Store = tracedStore(t, scene.database, backendPIDTrace{firstWrite})
		updated, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		firstDeps.beforeFormsCommit = func() {
			close(updated)
			<-release
		}
		firstDone := make(chan error, 1)
		go func() {
			_, err := recordForms(context.Background(), firstDeps, first.instance, forms)
			firstDone <- err
		}()
		testwait.Receive(t, "the first holder's forms written and not committed", updated)
		lapseMessageIDHold(t, scene.database, first.instance)
		nextWrite := backendMatching("update events e set message_id_form")
		nextDeps := first.deps
		nextDeps.Store = tracedStore(t, scene.database, backendPIDTrace{nextWrite})
		next := New(nextDeps)
		hold := takeMessageIDHold(t, next)
		if !hold.BuildNamed() {
			t.Fatal("a take from a holder of this build named no build")
		}
		type pass struct {
			batch batchResult
			err   error
		}
		passed := make(chan pass, 1)
		go func() {
			batch, err := scanBatch(context.Background(), next.deps, hold, next.instance)
			passed <- pass{batch, err}
		}()
		waitFor(t, "the next holder's forms' write waiting for the first's", func() bool {
			select {
			case got := <-passed:
				t.Fatalf("the next holder's pass ended (%+v) before its forms' write waited", got)
			default:
			}
			return backendWaitsOn(t, scene.database, nextWrite.pid.Load(), firstWrite.pid.Load())
		})
		unblock()
		if err := testwait.Receive(t, "the first holder's forms' commit", firstDone); err != nil {
			t.Fatal(err)
		}
		got := testwait.Receive(t, "the next holder's pass", passed)
		if got.err != nil || !got.batch.blocked || got.batch.fenced || got.batch.sent != 0 {
			t.Fatalf("the pass whose forms' write skipped every row answered %+v, want it blocked with nothing sent", got)
		}
		if messages := streamMessages(t, scene.conn); len(messages) != 0 {
			t.Fatalf("the pass whose forms' write skipped its rows sent %d messages", len(messages))
		}
		assertMessageIDForms(t, scene.database, ids, idFormNew)
		scene.outbox = next
		held := scene.proxy.WithholdPublishAck(bus.Stream, 40)
		defer held.Release()
		run := scene.scan(t)
		testwait.Receive(t, "the next pass's lane stored with its answer withheld", held.Held())
		run.await(t)
		held.Release()
		scene.makeDue(t)
		scene.scan(t).await(t)
		scene.assertStored(t, written, "")
		assertMessageIDHeaders(t, scene, written, idFormNew)
	})
	t.Run("the hold is another's", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t)
		commitMessageIDCutoff(t, scene.database)
		written := scene.append(t, 20, 0, 0, 0)
		pending, stopped, _, err := readBatch(t.Context(), scene.outbox.deps)
		if err != nil || stopped {
			t.Fatalf("read the batch: stopped=%t error=%v", stopped, err)
		}
		holdRow(t, scene.database, uuid.New())
		got, err := publishBatch(t.Context(), scene.outbox.deps, unfenced{}, scene.outbox.instance, pending, false)
		if err != nil || !got.fenced || got.sent != 0 {
			t.Fatalf("the pass whose forms' write the hold refused answered %+v (%v), want it fenced with nothing sent", got, err)
		}
		if messages := streamMessages(t, scene.conn); len(messages) != 0 {
			t.Fatalf("the refused pass sent %d messages", len(messages))
		}
		assertMessageIDForms(t, scene.database, eventMessageIDs(written), idFormUnset)
	})
	t.Run("the holder's next pass sends the form the other recorded", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t)
		commitMessageIDCutoff(t, scene.database)
		written := scene.append(t, 20, 0, 0, 0)
		forms := readMessageIDRows(t, scene.database, eventMessageIDs(written))
		first := scene.outbox
		firstWrite := backendMatching("update events e set message_id_form")
		firstDeps := first.deps
		firstDeps.Store = tracedStore(t, scene.database, backendPIDTrace{firstWrite})
		updated, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		firstDeps.beforeFormsCommit = func() {
			close(updated)
			<-release
		}
		firstDone := make(chan error, 1)
		go func() {
			_, err := recordForms(context.Background(), firstDeps, first.instance, forms)
			firstDone <- err
		}()
		testwait.Receive(t, "the first holder's forms written and not committed", updated)
		lapseMessageIDHold(t, scene.database, first.instance)
		nextWrite := backendMatching("update events e set message_id_form")
		statements := &statementTracer{}
		nextDeps := first.deps
		nextDeps.Store = tracedStore(t, scene.database, messageIDTraces{statements: statements, backends: backendPIDTrace{nextWrite}})
		next := New(nextDeps)
		stop := runOn(t, next)
		defer stop()
		waitFor(t, "the next holder's forms' write waiting for the first's", func() bool {
			return backendWaitsOn(t, scene.database, nextWrite.pid.Load(), firstWrite.pid.Load())
		})
		unblock()
		if err := testwait.Receive(t, "the first holder's forms' commit", firstDone); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the next holder publishing every event with no other wake", func() bool {
			for _, event := range written {
				if publishedAt(t, scene.database, event.ID) == nil {
					return false
				}
			}
			return true
		})
		scene.assertStored(t, written, "")
		scene.assertPublishedWithoutAttempts(t, written)
		assertMessageIDHeaders(t, scene, written, idFormNew)
		if got := len(statements.matching("update events e set message_id_form")); got != 1 {
			t.Fatalf("the next holder ran %d forms' writes, want only the one that found the rows recorded: its next pass reads the recorded forms", got)
		}
	})
}

// messageIDTraces records every statement its pool's connections run (statementTracer) and the
// backend of each one the backends match (backendPIDTrace).
type messageIDTraces struct {
	statements *statementTracer
	backends   backendPIDTrace
}

func (m messageIDTraces) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	m.backends.record(conn, data.SQL)
	return m.statements.TraceQueryStart(ctx, conn, data)
}

func (messageIDTraces) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestTwoDatabasesGiveOneEventTwoIDs(t *testing.T) {
	t.Parallel()
	var ids []string
	var events []int64
	for range 2 {
		scene := newLaneScene(t)
		commitMessageIDCutoff(t, scene.database)
		written := scene.append(t, 20, 0, 0, 0)
		scene.scan(t).await(t)
		scene.assertStored(t, written, "")
		assertMessageIDHeaders(t, scene, written, idFormNew)
		ids = append(ids, storedMsgIDs(t, scene.conn, laneSubjects()[0])[0])
		events = append(events, written[0].ID)
	}
	if events[0] != events[1] {
		t.Fatalf("the two databases' first events are %v, want one id", events)
	}
	if ids[0] == ids[1] {
		t.Fatalf("event %d goes under %q on both databases, want two ids", events[0], ids[0])
	}
}

func TestACutoffWriterReadsTheFleetOnlyAfterItLocksTheState(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ writer, heartbeat string }{
		{"the agreement", "1 hour"}, {"the agreement", "-1 hour"}, {"the revert", "1 hour"}, {"the revert", "-1 hour"},
	} {
		writer := row.writer
		t.Run(writer+" beside a heartbeat at now() + "+row.heartbeat, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			box := holding(t, Deps{Store: database, Publisher: &recordingPublisher{}})
			state, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer state.Rollback(context.Background())
			var statePID uint32
			if err := state.QueryRow(t.Context(), `select pg_backend_pid() from outbox_message_id_state where id for update`).Scan(&statePID); err != nil {
				t.Fatal(err)
			}
			waiting := backendMatching("from outbox_message_id_state where id for update")
			traced := tracedStore(t, database, backendPIDTrace{waiting})
			done := make(chan error, 1)
			go func() {
				if writer == "the revert" {
					deps := box.deps
					deps.Store = traced
					done <- revertAfterTake(context.Background(), deps, box.instance)
					return
				}
				tx, err := traced.Pool.Begin(context.Background())
				if err != nil {
					done <- err
					return
				}
				defer tx.Rollback(context.Background())
				if err := RecordMessageIDCutoff(context.Background(), tx); err != nil {
					done <- err
					return
				}
				done <- tx.Commit(context.Background())
			}()
			waitFor(t, "the cutoff's write waiting for the state row", func() bool {
				select {
				case err := <-done:
					t.Fatalf("the cutoff's write ended (%v) before it waited for the state row", err)
				default:
				}
				return backendWaitsOn(t, database, waiting.pid.Load(), statePID)
			})
			if _, err := state.Exec(t.Context(), `
				insert into server_processes (instance, owner_lock_protocol, heartbeat_at) values (gen_random_uuid(), $1, now() + $2::text::interval)
			`, store.OwnerLockProtocol, row.heartbeat); err != nil {
				t.Fatal(err)
			}
			if err := state.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the cutoff's write", done); err != nil {
				t.Fatal(err)
			}
			var cutoff *int64
			var at *time.Time
			if err := database.Pool.QueryRow(t.Context(), `select event_cutoff, cutoff_at from outbox_message_id_state where id`).Scan(&cutoff, &at); err != nil {
				t.Fatal(err)
			}
			if cutoff != nil || at != nil {
				t.Fatalf("%s recorded the cutoff %d at %v though an earlier build registered before its lock was granted", writer, *cutoff, at)
			}
		})
	}
}

func TestAnAgreementRecordsTheCutoffOnlyWhileTheHoldNamesThisBuild(t *testing.T) {
	t.Parallel()
	for _, shape := range []string{"no hold", "a hold another build took", "a hold naming this build"} {
		t.Run(shape, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			written := appendIssueMessage(t, database, events.NewBroker())
			holding(t, Deps{Store: database, Publisher: &recordingPublisher{}})
			switch shape {
			case "no hold":
				if _, err := database.Pool.Exec(t.Context(), `delete from duty_holds where name = $1`, publisherHold); err != nil {
					t.Fatal(err)
				}
			case "a hold another build took":
				if _, err := database.Pool.Exec(t.Context(), `update duty_holds set holder = $2 where name = $1`, publisherHold, uuid.New()); err != nil {
					t.Fatal(err)
				}
			}
			commitMessageIDCutoff(t, database)
			if shape != "a hold naming this build" {
				if cutoff := readMessageIDCutoff(t, database); cutoff != nil {
					t.Fatalf("the agreement recorded the cutoff %d under %s", *cutoff, shape)
				}
				return
			}
			if cutoff := readMessageIDCutoff(t, database); cutoff == nil || *cutoff != written.ID {
				t.Fatalf("the agreement recorded the cutoff %s, want %d", cutoffText(cutoff), written.ID)
			}
			appendIssueMessage(t, database, events.NewBroker())
			commitMessageIDCutoff(t, database)
			if cutoff := readMessageIDCutoff(t, database); cutoff == nil || *cutoff != written.ID {
				t.Fatalf("a later agreement moved the cutoff to %s, want it kept at %d", cutoffText(cutoff), written.ID)
			}
		})
	}
}

func TestAnAgreementLeftOpenFreesTheStateRowWithinTheOutboxsIdleBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	box := holding(t, Deps{Store: database, Publisher: &recordingPublisher{}})
	agreement, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer agreement.Rollback(context.Background())
	if err := RecordMessageIDCutoff(t.Context(), agreement); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*store.OutboxIdleTransactionTimeout)
	defer cancel()
	if err := revertAfterTake(ctx, box.deps, box.instance); err != nil {
		t.Fatalf("the revert after a take answered %v while an agreement sat idle on the state row, want it committed once the outbox's idle bound ended the agreement", err)
	}
	if err := agreement.Commit(context.Background()); err == nil {
		t.Fatal("the agreement left idle past the outbox's idle bound committed, want its session ended")
	}
}

func TestTheRevertRewritesEveryRowTheOutboxCanSendAndNoOther(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	broker := events.NewBroker()
	pending := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "subscription.remove_requested", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: map[string]any{"session_id": "session-removed", "topics": []string{"notifications.dispatch.issue.T-1"}, "pending": true},
	})
	box := holding(t, Deps{Store: database, Publisher: &recordingPublisher{}})
	commitMessageIDCutoff(t, database)
	backlog := make([]model.Event, revertChunk+1)
	for i := range backlog {
		backlog[i] = model.Event{
			IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "Next"}},
		}
	}
	sendable := appendEvents(t, database, broker, backlog...)
	recordFormsAs(t, box.deps, box.instance, database, sendable...)
	assertMessageIDForms(t, database, eventMessageIDs(sendable), idFormNew)
	if err := revertAfterTake(t.Context(), box.deps, box.instance); err != nil {
		t.Fatal(err)
	}
	if row := readMessageIDRows(t, database, []int64{pending.ID})[pending.ID]; row.form != idFormUnset {
		t.Errorf("the revert recorded form %d on a pending command, which the outbox never sends", row.form)
	}
	assertMessageIDForms(t, database, eventMessageIDs(sendable), idFormToday)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(t.Context(), `set local enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err := tx.QueryRow(t.Context(), `explain (format json) `+revertRows).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if plan := explaintest.OnePlan(t, raw); explaintest.SeqScansRelation(t, plan, "events") {
		t.Fatalf("the revert scans events sequentially:\n%s", plan)
	}
}
