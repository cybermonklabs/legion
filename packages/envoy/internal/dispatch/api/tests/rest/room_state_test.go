//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
)

type roomStateRow struct {
	exists     bool
	generation int64
	head       int64
	removed    bool
	removedAt  *time.Time
	owner      string
	ownerFence int64
}

func (r roomStateRow) same(other roomStateRow) bool {
	if r.exists != other.exists || r.generation != other.generation || r.head != other.head || r.removed != other.removed {
		return false
	}
	if r.owner != other.owner || r.ownerFence != other.ownerFence {
		return false
	}
	if r.removedAt == nil || other.removedAt == nil {
		return r.removedAt == other.removedAt
	}
	return r.removedAt.Equal(*other.removedAt)
}

type roomStateRig struct {
	handler   http.Handler
	documents *docs.Service
	versioned *docs.PgVersioned
	broken    *apitest.InvalidLoadOnceStore
	signals   *docstest.SignalRecorder
}

func newRoomStateRig(t *testing.T, options testserver.TestServerOptions) (http.Handler, *store.Store, roomStateRig) {
	t.Helper()
	rig := roomStateRig{signals: docstest.NewSignalRecorder()}
	if options.Rooms != nil {
		rig.signals.Transport = options.Rooms
	}
	options.Settle, options.Rooms = time.Hour, rig.signals
	options.Persistence = func(database *store.Store) docs.VersionedStore {
		rig.versioned = docs.NewPgVersioned(database)
		rig.broken = &apitest.InvalidLoadOnceStore{VersionedStore: rig.versioned, Invalid: make(map[string]bool)}
		return rig.broken
	}
	handler, database, deps := testserver.NewTestServer(t, options)
	rig.handler, rig.documents = handler, deps.Docs.(*docs.Service)
	return handler, database, rig
}

type roomSignalListener struct {
	rig      roomStateRig
	issueKey string
}

func (r roomStateRig) listen(t *testing.T, issueKey string) roomSignalListener {
	t.Helper()
	listener := roomSignalListener{rig: r, issueKey: issueKey}
	listener.collect(t)
	return listener
}

func (l roomSignalListener) collect(t *testing.T) []roombus.Signal {
	t.Helper()
	return takeSignals(t, l.rig.signals, l.rig.handler, l.issueKey)
}

func signalsOf(signals []roombus.Signal, artifactID string, change roombus.Change) []roombus.Signal {
	var out []roombus.Signal
	for _, signal := range signals {
		if signal.Room == artifactID && signal.Change == change {
			out = append(out, signal)
		}
	}
	return out
}

func awaitHeadSignal(t *testing.T, recorder *docstest.SignalRecorder, artifactID string, head int64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the process to signal head %d of %s (the signals it sent)", head, artifactID), func() ([]roombus.Signal, bool) {
		sent := recorder.Signals()
		return sent, slices.ContainsFunc(signalsOf(sent, artifactID, roombus.ChangeHead), func(signal roombus.Signal) bool {
			return signal.Head == uint64(head)
		})
	})
}

func readRoomState(t *testing.T, database *store.Store, artifactID string) roomStateRow {
	t.Helper()
	var row roomStateRow
	err := database.Pool.QueryRow(testwait.Context(t), `
		select generation, head, removed, removed_at, coalesce(owner::text, ''), owner_fence
		from doc_room_state
		where artifact_id = $1
	`, artifactID).Scan(&row.generation, &row.head, &row.removed, &row.removedAt, &row.owner, &row.ownerFence)
	if errors.Is(err, pgx.ErrNoRows) {
		return roomStateRow{}
	}
	if err != nil {
		t.Fatalf("read doc_room_state for %s: %v", artifactID, err)
	}
	row.exists = true
	return row
}

func readHeadVersion(t *testing.T, ctx context.Context, database *store.Store, artifactID string) int64 {
	t.Helper()
	var head int64
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(
			(select ceiling from doc_checkpoints where artifact_id = $1),
			(select max(version) from doc_updates where artifact_id = $1),
			0
		)
	`, artifactID).Scan(&head); err != nil {
		t.Fatalf("read headVersion for %s: %v", artifactID, err)
	}
	return head
}

func readCheckpointCeiling(t *testing.T, database *store.Store, artifactID string) (int64, bool) {
	t.Helper()
	var ceiling int64
	err := database.Pool.QueryRow(testwait.Context(t), `
		select ceiling from doc_checkpoints where artifact_id = $1
	`, artifactID).Scan(&ceiling)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatalf("read doc_checkpoints for %s: %v", artifactID, err)
	}
	return ceiling, true
}

func requireRoomState(t *testing.T, what string, got roomStateRow, wantGen, wantHead int64, wantRemoved bool) {
	t.Helper()
	if !got.exists {
		t.Fatalf("%s: no doc_room_state row written, want (generation=%d, head=%d, removed=%t)", what, wantGen, wantHead, wantRemoved)
	}
	if got.generation != wantGen || got.head != wantHead || got.removed != wantRemoved {
		t.Fatalf("%s: doc_room_state = (generation=%d, head=%d, removed=%t, removed_at=%v), want (%d, %d, %t)",
			what, got.generation, got.head, got.removed, got.removedAt, wantGen, wantHead, wantRemoved)
	}
	if wantRemoved != (got.removedAt != nil) {
		t.Fatalf("%s: removed=%t but removed_at=%v", what, got.removed, got.removedAt)
	}
}

func requireHeadSignal(t *testing.T, what string, signals []roombus.Signal, artifactID string, wantGen, wantHead int64) {
	t.Helper()
	heads := signalsOf(signals, artifactID, roombus.ChangeHead)
	if len(heads) == 0 {
		t.Fatalf("%s: the process sent no head signal, want generation %d and head %d", what, wantGen, wantHead)
	}
	if last := heads[len(heads)-1]; last.Generation != wantGen || last.Head != uint64(wantHead) {
		t.Fatalf("%s: the last head signal is %+v, want generation %d and head %d", what, last, wantGen, wantHead)
	}
}

func clearRoomState(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	if _, err := database.Pool.Exec(testwait.Context(t), `delete from doc_room_state where artifact_id = $1`, artifactID); err != nil {
		t.Fatalf("delete doc_room_state for %s: %v", artifactID, err)
	}
}

const standingGeneration = 3

func standRoomState(t *testing.T, ctx context.Context, database *store.Store, artifactID string) roomStateRow {
	t.Helper()
	head := readHeadVersion(t, ctx, database, artifactID)
	if _, err := database.Pool.Exec(ctx, `
		insert into doc_room_state (artifact_id, generation, head) values ($1, $2, $3)
		on conflict (artifact_id) do update set generation = excluded.generation, head = excluded.head, removed = false, removed_at = null
	`, artifactID, standingGeneration, head); err != nil {
		t.Fatalf("stand doc_room_state for %s at (%d, %d): %v", artifactID, standingGeneration, head, err)
	}
	row := readRoomState(t, database, artifactID)
	requireRoomState(t, "the standing row", row, standingGeneration, head, false)
	return row
}

func makeDocUpdate(t *testing.T, client crdt.ClientID, text string) []byte {
	t.Helper()
	doc := crdt.New(crdt.WithClientID(client))
	parsed, err := pmdoc.Parse(text)
	if err != nil {
		t.Fatalf("parse markdown %q: %v", text, err)
	}
	fragment := doc.GetXmlFragment("prosemirror")
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		return pmdoc.Update(txn, fragment, parsed)
	}); err != nil {
		t.Fatalf("encode update for %q: %v", text, err)
	}
	return crdt.EncodeStateAsUpdateV1(doc, nil)
}

var sharedNearCapHistory struct {
	sync.Mutex
	update []byte
}

func nearCapHistory(t *testing.T) []byte {
	t.Helper()
	sharedNearCapHistory.Lock()
	defer sharedNearCapHistory.Unlock()
	if sharedNearCapHistory.update == nil {
		sharedNearCapHistory.update = makeNearCapHistory(t, "Before.\n")
	}
	return sharedNearCapHistory.update
}

func makeNearCapHistory(t *testing.T, markdown string) []byte {
	t.Helper()
	const decodeCap = 1 << 20
	doc := crdt.New(crdt.WithClientID(11))
	parsed, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse near-cap markdown: %v", err)
	}
	fragment := doc.GetXmlFragment("prosemirror")
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		return pmdoc.Update(txn, fragment, parsed)
	}); err != nil {
		t.Fatalf("write near-cap tree: %v", err)
	}
	const padCount = decodeCap - 32
	pad := doc.GetArray("pad")
	doc.Transact(func(txn *crdt.Transaction) {
		for range padCount {
			pad.Insert(txn, 0, []any{true})
		}
	})
	return crdt.EncodeStateAsUpdateV1(doc, nil)
}

func installRollbackTriggers(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := testwait.Context(t)
	for _, stmt := range []string{
		`create sequence if not exists ta1_deferred_rollback_witness`,
		`create table if not exists ta1_abort_room_state (artifact_id uuid primary key)`,
		`create or replace function ta1_abort_room_state_fn() returns trigger as $$
		begin
			if exists (select 1 from ta1_abort_room_state where artifact_id = new.artifact_id) then
				perform nextval('ta1_deferred_rollback_witness');
				raise exception 'ta1 deferred rollback on doc_room_state for %', new.artifact_id;
			end if;
			return null;
		end;
		$$ language plpgsql`,
		`drop trigger if exists ta1_abort_room_state_trig on doc_room_state`,
		`create constraint trigger ta1_abort_room_state_trig
			after insert or update on doc_room_state
			deferrable initially deferred
			for each row execute function ta1_abort_room_state_fn()`,
		`create table if not exists ta1_abort_checkpoint_delete (artifact_id uuid primary key)`,
		`create or replace function ta1_abort_checkpoint_delete_fn() returns trigger as $$
		begin
			if exists (select 1 from ta1_abort_checkpoint_delete where artifact_id = old.artifact_id) then
				perform nextval('ta1_deferred_rollback_witness');
				raise exception 'ta1 deferred rollback on doc_checkpoints delete for %', old.artifact_id;
			end if;
			return null;
		end;
		$$ language plpgsql`,
		`drop trigger if exists ta1_abort_checkpoint_delete_trig on doc_checkpoints`,
		`create constraint trigger ta1_abort_checkpoint_delete_trig
			after delete on doc_checkpoints
			deferrable initially deferred
			for each row execute function ta1_abort_checkpoint_delete_fn()`,
		`create table if not exists ta1_abort_other_writes (artifact_id uuid primary key)`,
		`create or replace function ta1_abort_other_writes_fn() returns trigger as $$
		declare
			target uuid;
		begin
			if tg_table_name = 'artifacts' then
				target := old.id;
			elsif tg_op = 'DELETE' then
				target := old.artifact_id;
			else
				target := new.artifact_id;
			end if;
			if exists (select 1 from ta1_abort_other_writes where artifact_id = target) then
				perform nextval('ta1_deferred_rollback_witness');
				raise exception 'ta1 deferred rollback on % of % for %', tg_op, tg_table_name, target;
			end if;
			return null;
		end;
		$$ language plpgsql`,
		`drop trigger if exists ta1_abort_other_writes_updates_trig on doc_updates`,
		`create constraint trigger ta1_abort_other_writes_updates_trig
			after insert or delete on doc_updates
			deferrable initially deferred
			for each row execute function ta1_abort_other_writes_fn()`,
		`drop trigger if exists ta1_abort_other_writes_checkpoints_trig on doc_checkpoints`,
		`create constraint trigger ta1_abort_other_writes_checkpoints_trig
			after insert on doc_checkpoints
			deferrable initially deferred
			for each row execute function ta1_abort_other_writes_fn()`,
		`drop trigger if exists ta1_abort_other_writes_artifacts_trig on artifacts`,
		`create constraint trigger ta1_abort_other_writes_artifacts_trig
			after delete on artifacts
			deferrable initially deferred
			for each row execute function ta1_abort_other_writes_fn()`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("install rollback trigger (%s): %v", stmt[:min(len(stmt), 60)], err)
		}
	}
}

func requireDeferredRollback(t *testing.T, database *store.Store) {
	t.Helper()
	var fired bool
	if err := database.Pool.QueryRow(testwait.Context(t),
		`select is_called from ta1_deferred_rollback_witness`).Scan(&fired); err != nil {
		t.Fatalf("read the deferred rollback trigger's witness: %v", err)
	}
	if !fired {
		t.Fatal("the write failed without reaching its armed deferred rollback trigger")
	}
}

func setAbortRoomState(t *testing.T, database *store.Store, artifactID string, on bool) {
	t.Helper()
	ctx := testwait.Context(t)
	var stmt string
	if on {
		stmt = `insert into ta1_abort_room_state (artifact_id) values ($1) on conflict do nothing`
	} else {
		stmt = `delete from ta1_abort_room_state where artifact_id = $1`
	}
	if _, err := database.Pool.Exec(ctx, stmt, artifactID); err != nil {
		t.Fatalf("set room state abort=%t for %s: %v", on, artifactID, err)
	}
}

func setAbortCheckpointDelete(t *testing.T, database *store.Store, artifactID string, on bool) {
	t.Helper()
	ctx := testwait.Context(t)
	var stmt string
	if on {
		stmt = `insert into ta1_abort_checkpoint_delete (artifact_id) values ($1) on conflict do nothing`
	} else {
		stmt = `delete from ta1_abort_checkpoint_delete where artifact_id = $1`
	}
	if _, err := database.Pool.Exec(ctx, stmt, artifactID); err != nil {
		t.Fatalf("set checkpoint delete abort=%t for %s: %v", on, artifactID, err)
	}
}

func setAbortOtherWrites(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	if _, err := database.Pool.Exec(testwait.Context(t), `
		insert into ta1_abort_other_writes (artifact_id) values ($1) on conflict do nothing
	`, artifactID); err != nil {
		t.Fatalf("arm the other writes' abort for %s: %v", artifactID, err)
	}
}

func newDocument(t *testing.T, handler http.Handler, issueKey, name, content string) model.Artifact {
	t.Helper()
	resp := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", map[string]string{
		"name": name, "content": content,
	}, "alice")
	if resp.Code != http.StatusCreated {
		t.Fatalf("create document %q: status=%d body=%s", name, resp.Code, resp.Body.String())
	}
	return apitest.DecodeBody[apitest.UploadedArtifact](t, resp).Artifact
}

func assertStoredStateUnchangedAfterRollback(t *testing.T, what string, database *store.Store, artID string, rowBefore roomStateRow, headBefore int64, countBefore int) {
	t.Helper()
	ctx := testwait.Context(t)
	requireDeferredRollback(t, database)
	if rowAfter := readRoomState(t, database, artID); !rowAfter.same(rowBefore) {
		t.Fatalf("%s rollback: doc_room_state changed from %+v to %+v", what, rowBefore, rowAfter)
	}
	if headAfter := readHeadVersion(t, ctx, database, artID); headAfter != headBefore {
		t.Fatalf("%s rollback: headVersion changed from %d to %d", what, headBefore, headAfter)
	}
	if countAfter := apitest.StoredUpdateCount(t, database, artID); countAfter != countBefore {
		t.Fatalf("%s rollback: doc_updates count changed from %d to %d", what, countBefore, countAfter)
	}
	if _, cpAfter := readCheckpointCeiling(t, database, artID); cpAfter {
		t.Fatalf("%s rollback: doc_checkpoints holds a row for the document where none stood before", what)
	}
}

func assertUnchangedAfterRollback(t *testing.T, what string, database *store.Store, listener roomSignalListener, artID string, rowBefore roomStateRow, headBefore int64, countBefore int) {
	t.Helper()
	assertStoredStateUnchangedAfterRollback(t, what, database, artID, rowBefore, headBefore, countBefore)
	notes := listener.collect(t)
	if got := signalsOf(notes, artID, roombus.ChangeHead); len(got) != 0 {
		t.Fatalf("%s rollback: the process sent the head signals %+v, want none", what, got)
	}
	if got := signalsOf(notes, artID, roombus.ChangeRemoved); len(got) != 0 {
		t.Fatalf("%s rollback: the process sent the removal signals %+v, want none", what, got)
	}
}

func eachCause(t *testing.T, row func(t *testing.T, arm func(*testing.T, *store.Store, string))) {
	t.Helper()
	causes := []struct {
		name string
		arm  func(t *testing.T, database *store.Store, artifactID string)
	}{
		{"its room state write fails", func(t *testing.T, database *store.Store, artifactID string) {
			setAbortRoomState(t, database, artifactID, true)
		}},
		{"another of its writes fails", setAbortOtherWrites},
	}
	for _, cause := range causes {
		t.Run(cause.name, func(t *testing.T) { row(t, cause.arm) })
	}
}

// TestEachStoredChangeWritesItsDocumentsRoomStateInItsTransaction:
// every transaction that changes a document's stored history writes doc_room_state in that same
// transaction, and the head signal that follows, where one is sent, names the new generation and
// head; no-write operations leave the row alone; and a removal cleans up removed rows older than one
// day while keeping younger ones.
func TestEachStoredChangeWritesItsDocumentsRoomStateInItsTransaction(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)

	t.Run("browser batch", func(t *testing.T) {
		handler, database, rig := newRoomStateRig(t, testserver.TestServerOptions{DocumentSocket: true})
		issue := apitest.CreateArtifactIssue(t, handler)
		art := newDocument(t, handler, issue.Key, "browser.md", "Initial paragraph.\n")
		clearRoomState(t, database, art.ID)
		listener := rig.listen(t, issue.Key)

		if before := readRoomState(t, database, art.ID); before.exists {
			t.Fatalf("row before browser batch = %+v, want none", before)
		}
		headBefore := readHeadVersion(t, ctx, database, art.ID)
		peer := apitest.ConnectBrowserPeer(t, rig.documents, art.ID)
		peer.AppendParagraph(t, "Typed from browser.\n")
		testwait.Until(t, "browser batch to append to doc_updates", func() (int64, bool) {
			head := readHeadVersion(t, ctx, database, art.ID)
			return head, head > headBefore
		})
		headAfter := readHeadVersion(t, ctx, database, art.ID)
		awaitHeadSignal(t, rig.signals, art.ID, headAfter)
		notes := listener.collect(t)
		requireRoomState(t, "browser batch from no row", readRoomState(t, database, art.ID), 0, headAfter, false)
		requireHeadSignal(t, "browser batch from no row", notes, art.ID, 0, headAfter)

		peer.AppendParagraph(t, "Second browser paragraph.\n")
		testwait.Until(t, "second browser batch to append to doc_updates", func() (int64, bool) {
			head := readHeadVersion(t, ctx, database, art.ID)
			return head, head > headAfter
		})
		headSecond := readHeadVersion(t, ctx, database, art.ID)
		awaitHeadSignal(t, rig.signals, art.ID, headSecond)
		notes = listener.collect(t)
		requireRoomState(t, "browser batch from existing row", readRoomState(t, database, art.ID), 0, headSecond, false)
		requireHeadSignal(t, "browser batch from existing row", notes, art.ID, 0, headSecond)
	})

	t.Run("parked append", func(t *testing.T) {
		handler, database, rig := newRoomStateRig(t, testserver.TestServerOptions{})
		issue := apitest.CreateArtifactIssue(t, handler)
		art := newDocument(t, handler, issue.Key, "parked.md", "Base.\n")
		clearRoomState(t, database, art.ID)
		listener := rig.listen(t, issue.Key)

		other := crdt.New(crdt.WithClientID(88))
		otherText := other.GetText("t")
		other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 0, "base", nil) })
		atBase := other.StateVector()
		other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 4, " parked", nil) })
		parked := crdt.EncodeStateAsUpdateV1(other, atBase)

		if before := readRoomState(t, database, art.ID); before.exists {
			t.Fatalf("row before parked append = %+v, want none", before)
		}
		v, err := rig.versioned.AppendParkedUpdate(ctx, art.ID, parked)
		if err != nil {
			t.Fatalf("AppendParkedUpdate: %v", err)
		}
		headAfter := readHeadVersion(t, ctx, database, art.ID)
		if int64(v) != headAfter {
			t.Fatalf("AppendParkedUpdate version = %d, headVersion = %d", v, headAfter)
		}
		notes := listener.collect(t)
		requireRoomState(t, "parked append", readRoomState(t, database, art.ID), 0, headAfter, false)
		requireHeadSignal(t, "parked append", notes, art.ID, 0, headAfter)
	})

	t.Run("append outside a ledger", func(t *testing.T) {
		handler, database, rig := newRoomStateRig(t, testserver.TestServerOptions{})
		issue := apitest.CreateArtifactIssue(t, handler)
		art := newDocument(t, handler, issue.Key, "no-ledger.md", "Seed.\n")
		clearRoomState(t, database, art.ID)

		if before := readRoomState(t, database, art.ID); before.exists {
			t.Fatalf("row before append outside a ledger = %+v, want none", before)
		}
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		v, err := rig.versioned.AppendUpdateTx(ctx, tx, art.ID, makeDocUpdate(t, 41, "Outside ledger.\n"), true)
		if err != nil {
			t.Fatalf("AppendUpdateTx outside a ledger: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit AppendUpdateTx: %v", err)
		}
		headAfter := readHeadVersion(t, ctx, database, art.ID)
		if int64(v) != headAfter {
			t.Fatalf("AppendUpdateTx version = %d, headVersion = %d", v, headAfter)
		}
		requireRoomState(t, "append outside a ledger", readRoomState(t, database, art.ID), 0, headAfter, false)
	})

	t.Run("api edit", func(t *testing.T) {
		handler, database, rig := newRoomStateRig(t, testserver.TestServerOptions{})
		issue := apitest.CreateArtifactIssue(t, handler)
		art := newDocument(t, handler, issue.Key, "api-edit.md", "Alpha.\n")
		clearRoomState(t, database, art.ID)
		listener := rig.listen(t, issue.Key)

		if before := readRoomState(t, database, art.ID); before.exists {
			t.Fatalf("row before api edit = %+v, want none", before)
		}
		resp := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+art.ID+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "Beta.\n"}},
		}, "alice")
		if resp.Code != http.StatusOK {
			t.Fatalf("api edit: status=%d body=%s", resp.Code, resp.Body.String())
		}
		headAfter := readHeadVersion(t, ctx, database, art.ID)
		notes := listener.collect(t)
		requireRoomState(t, "api edit", readRoomState(t, database, art.ID), 0, headAfter, false)
		requireHeadSignal(t, "api edit", notes, art.ID, 0, headAfter)
	})

	t.Run("rebuild route", func(t *testing.T) {
		_, url := testnats.Start(t)
		rooms, err := envoybus.ConnectRooms(t.Name(), []string{url}, func(string) (string, bool) {
			return "", false
		}, natscred.Credential{}, apitest.TestSigningKey.Derive(roombus.KeysInfo))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = rooms.Close() })
		handler, database, rig := newRoomStateRig(t, testserver.TestServerOptions{Rooms: roombus.Over(rooms)})
		issue := apitest.CreateArtifactIssue(t, handler)
		art := newDocument(t, handler, issue.Key, "rebuild-route.md", "Before rebuild.\n")
		clearRoomState(t, database, art.ID)
		listener := rig.listen(t, issue.Key)

		if before := readRoomState(t, database, art.ID); before.exists {
			t.Fatalf("row before rebuild route = %+v, want none", before)
		}
		rig.broken.FailNextLoad(art.ID)
		rebuilt := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+art.ID+"/rebuild", map[string]any{}, "alice")
		if rebuilt.Code != http.StatusOK {
			t.Fatalf("rebuild route (no row): status=%d body=%s", rebuilt.Code, rebuilt.Body.String())
		}
		head1 := readHeadVersion(t, ctx, database, art.ID)
		notes := listener.collect(t)
		requireRoomState(t, "rebuild route from no row", readRoomState(t, database, art.ID), 1, head1, false)
		requireHeadSignal(t, "rebuild route from no row", notes, art.ID, 1, head1)

		rig.broken.FailNextLoad(art.ID)
		rebuilt2 := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+art.ID+"/rebuild", map[string]any{}, "alice")
		if rebuilt2.Code != http.StatusOK {
			t.Fatalf("rebuild route (second): status=%d body=%s", rebuilt2.Code, rebuilt2.Body.String())
		}
		head2 := readHeadVersion(t, ctx, database, art.ID)
		notes = listener.collect(t)
		requireRoomState(t, "rebuild route from row (1, h)", readRoomState(t, database, art.ID), 2, head2, false)
		requireHeadSignal(t, "rebuild route from row (1, h)", notes, art.ID, 2, head2)
	})

	t.Run("prune", func(t *testing.T) {
		handler, database, rig := newRoomStateRig(t, testserver.TestServerOptions{})
		issue := apitest.CreateArtifactIssue(t, handler)
		art := newDocument(t, handler, issue.Key, "prune.md", "First.\n")
		if _, err := rig.versioned.AppendUpdate(ctx, art.ID, makeDocUpdate(t, 52, "Second.\n")); err != nil {
			t.Fatalf("append second update: %v", err)
		}
		clearRoomState(t, database, art.ID)
		listener := rig.listen(t, issue.Key)

		holderConn, err := database.Pool.Listener(ctx)
		if err != nil {
			t.Fatalf("open holder connection: %v", err)
		}
		defer func() { _ = holderConn.Close(context.Background()) }()
		holderTx, err := holderConn.Begin(ctx)
		if err != nil {
			t.Fatalf("begin holder tx: %v", err)
		}
		defer func() { _ = holderTx.Rollback(context.Background()) }()
		var heldVersion int64
		if err := holderTx.QueryRow(ctx, `
			select version from doc_updates where artifact_id = $1 and version > 1 for update
		`, art.ID).Scan(&heldVersion); err != nil {
			t.Fatalf("lock doc_updates row above target: %v", err)
		}
		holderPID := int32(holderConn.PgConn().PID())

		pruneState := makeDocUpdate(t, 51, "First.\n")
		pruneErr := make(chan error, 1)
		go func() {
			pruneErr <- rig.versioned.PruneAfter(ctx, art.ID, persistence.Version(1), pruneState)
		}()

		testwait.Until(t, "prune tx 2 to wait on holder's row lock on doc_updates", func() (int, bool) {
			var waiters int
			if err := database.Pool.QueryRow(ctx, `
				select count(*) from pg_stat_activity
				where datname = current_database()
				  and `+lockwaittest.WaitingOn("transactionid")+`
				  and array_position(pg_blocking_pids(pid), $1) is not null
				  and query ilike '%delete from doc_updates%'
			`, holderPID).Scan(&waiters); err != nil {
				t.Fatalf("read prune tx 2 waiter: %v", err)
			}
			return waiters, waiters >= 1
		})

		if ceiling, ok := readCheckpointCeiling(t, database, art.ID); !ok || ceiling != 1 {
			t.Fatalf("after prune tx 1: checkpoint = (%d, %t), want (1, true)", ceiling, ok)
		}
		if head := readHeadVersion(t, ctx, database, art.ID); head != 1 {
			t.Fatalf("after prune tx 1: headVersion = %d, want 1", head)
		}
		tx1Notes := listener.collect(t)
		tx1Row := readRoomState(t, database, art.ID)

		if err := holderTx.Rollback(ctx); err != nil {
			t.Fatalf("release holder lock: %v", err)
		}
		if err := testwait.Receive(t, "PruneAfter to finish tx 2", pruneErr); err != nil {
			t.Fatalf("PruneAfter: %v", err)
		}

		requireRoomState(t, "prune transaction 1", tx1Row, 1, 1, false)
		requireHeadSignal(t, "prune transaction 1", tx1Notes, art.ID, 1, 1)

		if _, ok := readCheckpointCeiling(t, database, art.ID); ok {
			t.Fatalf("after prune tx 2: doc_checkpoints row still stands")
		}
		if head := readHeadVersion(t, ctx, database, art.ID); head != 1 {
			t.Fatalf("after prune tx 2: headVersion = %d, want 1", head)
		}
		tx2Notes := listener.collect(t)
		requireRoomState(t, "prune transaction 2", readRoomState(t, database, art.ID), 1, 1, false)
		requireHeadSignal(t, "prune transaction 2", tx2Notes, art.ID, 1, 1)
	})

	t.Run("history delete", func(t *testing.T) {
		handler, database, rig := newRoomStateRig(t, testserver.TestServerOptions{})
		issue := apitest.CreateArtifactIssue(t, handler)
		art := newDocument(t, handler, issue.Key, "delete-history.md", "Delete me.\n")
		clearRoomState(t, database, art.ID)
		listener := rig.listen(t, issue.Key)

		if err := rig.versioned.Delete(ctx, art.ID); err != nil {
			t.Fatalf("Delete (no row): %v", err)
		}
		if head := readHeadVersion(t, ctx, database, art.ID); head != 0 {
			t.Fatalf("headVersion after Delete = %d, want 0", head)
		}
		notes := listener.collect(t)
		requireRoomState(t, "history delete from no row", readRoomState(t, database, art.ID), 1, 0, false)
		requireHeadSignal(t, "history delete from no row", notes, art.ID, 1, 0)

		if _, err := rig.versioned.AppendUpdate(ctx, art.ID, makeDocUpdate(t, 61, "Regrown.\n")); err != nil {
			t.Fatalf("append after delete: %v", err)
		}
		_ = listener.collect(t)
		if err := rig.versioned.Delete(ctx, art.ID); err != nil {
			t.Fatalf("Delete (existing row): %v", err)
		}
		notes = listener.collect(t)
		requireRoomState(t, "history delete from row (1, 1)", readRoomState(t, database, art.ID), 2, 0, false)
		requireHeadSignal(t, "history delete from row (1, 1)", notes, art.ID, 2, 0)
	})

	t.Run("removal", func(t *testing.T) {
		handler, database, rig := newRoomStateRig(t, testserver.TestServerOptions{})
		issue := apitest.CreateArtifactIssue(t, handler)

		docA := apitest.EmptyDocument(t, handler, issue.Key, "untouched-no-row.md")
		clearRoomState(t, database, docA.ID)
		listener := rig.listen(t, issue.Key)
		apitest.RemovedDocument(t, handler, docA.ID)
		notes := listener.collect(t)
		requireRoomState(t, "removal from no row", readRoomState(t, database, docA.ID), 0, 0, true)
		if documentRowStands(t, ctx, database, docA.ID) {
			t.Fatalf("removal from no row: the artifact row of %s stands after the removal answered 204, want it gone", docA.ID)
		}
		if got := signalsOf(notes, docA.ID, roombus.ChangeRemoved); len(got) != 1 {
			t.Fatalf("the removal signals of %s are %+v, want 1", docA.ID, got)
		}

		docB := apitest.EmptyDocument(t, handler, issue.Key, "untouched-with-row.md")
		if _, err := database.Pool.Exec(ctx, `
			insert into doc_room_state (artifact_id, generation, head, removed, removed_at)
			values ($1, 3, 5, false, null)
			on conflict (artifact_id) do update set generation = 3, head = 5, removed = false, removed_at = null
		`, docB.ID); err != nil {
			t.Fatalf("seed doc_room_state before removal: %v", err)
		}
		apitest.RemovedDocument(t, handler, docB.ID)
		notes = listener.collect(t)
		requireRoomState(t, "removal from existing row (3, 5)", readRoomState(t, database, docB.ID), 3, 5, true)
		if documentRowStands(t, ctx, database, docB.ID) {
			t.Fatalf("removal from existing row (3, 5): the artifact row of %s stands after the removal answered 204, want it gone", docB.ID)
		}
		if got := signalsOf(notes, docB.ID, roombus.ChangeRemoved); len(got) != 1 {
			t.Fatalf("the removal signals of %s are %+v, want 1", docB.ID, got)
		}
	})

	t.Run("removal cleanup", func(t *testing.T) {
		handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
		issue := apitest.CreateArtifactIssue(t, handler)
		oldDoc := apitest.EmptyDocument(t, handler, issue.Key, "old-removed.md")
		youngDoc := apitest.EmptyDocument(t, handler, issue.Key, "young-removed.md")
		triggerDoc := apitest.EmptyDocument(t, handler, issue.Key, "trigger-removed.md")

		apitest.RemovedDocument(t, handler, oldDoc.ID)
		apitest.RemovedDocument(t, handler, youngDoc.ID)
		requireRoomState(t, "oldDoc removed row before backdate", readRoomState(t, database, oldDoc.ID), 0, 1, true)
		requireRoomState(t, "youngDoc removed row before backdate", readRoomState(t, database, youngDoc.ID), 0, 1, true)
		if _, err := database.Pool.Exec(ctx, `
			update doc_room_state set removed_at = now() - interval '25 hours' where artifact_id = $1
		`, oldDoc.ID); err != nil {
			t.Fatalf("backdate oldDoc removed_at 25h: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `
			update doc_room_state set removed_at = now() - interval '23 hours' where artifact_id = $1
		`, youngDoc.ID); err != nil {
			t.Fatalf("backdate youngDoc removed_at 23h: %v", err)
		}

		apitest.RemovedDocument(t, handler, triggerDoc.ID)
		if got := readRoomState(t, database, oldDoc.ID); got.exists {
			t.Fatalf("removed row 25h old still exists: %+v, want deleted by next removal", got)
		}
		if got := readRoomState(t, database, youngDoc.ID); !got.exists || !got.removed {
			t.Fatalf("removed row 23h old = %+v, want kept", got)
		}
		requireRoomState(t, "triggerDoc removed row", readRoomState(t, database, triggerDoc.ID), 0, 1, true)
	})

	t.Run("snapshot", func(t *testing.T) {
		handler, database, rig := newRoomStateRig(t, testserver.TestServerOptions{})
		issue := apitest.CreateArtifactIssue(t, handler)
		art := newDocument(t, handler, issue.Key, "snapshot.md", "Snapshot text.\n")
		headBefore := readHeadVersion(t, ctx, database, art.ID)
		requireRoomState(t, "document creation before snapshot", readRoomState(t, database, art.ID), 0, headBefore, false)

		listener := rig.listen(t, issue.Key)
		if _, err := rig.versioned.CaptureSnapshot(ctx, art.ID, "snap-1", makeDocUpdate(t, 71, "Snapshot text.\n")); err != nil {
			t.Fatalf("CaptureSnapshot: %v", err)
		}
		notes := listener.collect(t)
		requireRoomState(t, "snapshot leaves row unchanged", readRoomState(t, database, art.ID), 0, headBefore, false)
		if got := signalsOf(notes, art.ID, roombus.ChangeHead); len(got) != 0 {
			t.Fatalf("snapshot sent the head signals %+v, want none", got)
		}
	})

	t.Run("compaction", func(t *testing.T) {
		handler, database, rig := newRoomStateRig(t, testserver.TestServerOptions{})
		issue := apitest.CreateArtifactIssue(t, handler)
		art := newDocument(t, handler, issue.Key, "compaction.md", "Line one.\n")
		edited := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+art.ID+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "Line two.\n"}},
		}, "alice")
		if edited.Code != http.StatusOK {
			t.Fatalf("edit before compaction: status=%d body=%s", edited.Code, edited.Body.String())
		}
		headBefore := readHeadVersion(t, ctx, database, art.ID)
		requireRoomState(t, "edit before compaction", readRoomState(t, database, art.ID), 0, headBefore, false)

		listener := rig.listen(t, issue.Key)
		deleted, err := rig.versioned.Compact(ctx, art.ID, 1)
		if err != nil {
			t.Fatalf("Compact: %v", err)
		}
		if deleted == 0 {
			t.Fatalf("Compact deleted 0 rows, want >= 1")
		}
		notes := listener.collect(t)
		requireRoomState(t, "compaction leaves row unchanged", readRoomState(t, database, art.ID), 0, headBefore, false)
		if got := signalsOf(notes, art.ID, roombus.ChangeHead); len(got) != 0 {
			t.Fatalf("compaction sent the head signals %+v, want none", got)
		}
	})

	t.Run("recovery by a snapshot", func(t *testing.T) {
		handler, database, rig := newRoomStateRig(t, testserver.TestServerOptions{})
		installRollbackTriggers(t, database)
		issue := apitest.CreateArtifactIssue(t, handler)
		art := newDocument(t, handler, issue.Key, "recovery.md", "Keep.\n")
		if _, err := rig.versioned.AppendUpdate(ctx, art.ID, makeDocUpdate(t, 72, "Pruned.\n")); err != nil {
			t.Fatalf("append update to prune: %v", err)
		}
		clearRoomState(t, database, art.ID)

		setAbortCheckpointDelete(t, database, art.ID, true)
		if err := rig.versioned.PruneAfter(ctx, art.ID, persistence.Version(1), makeDocUpdate(t, 73, "Keep.\n")); err == nil {
			t.Fatalf("PruneAfter with tx 2 trigger succeeded, want rollback error")
		}
		requireDeferredRollback(t, database)
		setAbortCheckpointDelete(t, database, art.ID, false)

		if ceiling, ok := readCheckpointCeiling(t, database, art.ID); !ok || ceiling != 1 {
			t.Fatalf("stranded checkpoint = (%d, %t), want (1, true)", ceiling, ok)
		}
		requireRoomState(t, "stranded prune tx 1 before recovery", readRoomState(t, database, art.ID), 1, 1, false)

		listener := rig.listen(t, issue.Key)
		if _, err := rig.versioned.CaptureSnapshot(ctx, art.ID, "after-recovery", makeDocUpdate(t, 73, "Keep.\n")); err != nil {
			t.Fatalf("CaptureSnapshot recovery: %v", err)
		}
		if _, ok := readCheckpointCeiling(t, database, art.ID); ok {
			t.Fatalf("checkpoint still present after CaptureSnapshot recovery")
		}
		if head := readHeadVersion(t, ctx, database, art.ID); head != 1 {
			t.Fatalf("headVersion after recovery = %d, want 1", head)
		}
		notes := listener.collect(t)
		requireRoomState(t, "recovery by a snapshot leaves row unchanged", readRoomState(t, database, art.ID), 1, 1, false)
		if got := signalsOf(notes, art.ID, roombus.ChangeHead); len(got) != 0 {
			t.Fatalf("recovery by a snapshot sent the head signals %+v, want none", got)
		}
	})
}

// TestAChangeThatRollsBackLeavesItsDocumentsRoomStateAsItStood: a transaction that rolls back leaves
// a standing row, history and checkpoint unchanged and sends no signal, whether its row's write or
// another of its writes failed.
func TestAChangeThatRollsBackLeavesItsDocumentsRoomStateAsItStood(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)

	t.Run("browser batch", func(t *testing.T) {
		eachCause(t, func(t *testing.T, arm func(*testing.T, *store.Store, string)) {
			handler, database, rig := newRoomStateRig(t, testserver.TestServerOptions{DocumentSocket: true})
			installRollbackTriggers(t, database)
			issue := apitest.CreateArtifactIssue(t, handler)
			art := newDocument(t, handler, issue.Key, "rb-browser.md", "Initial.\n")
			rowBefore := standRoomState(t, ctx, database, art.ID)
			peer := apitest.ConnectBrowserPeer(t, rig.documents, art.ID)
			listener := rig.listen(t, issue.Key)
			headBefore := readHeadVersion(t, ctx, database, art.ID)
			countBefore := apitest.StoredUpdateCount(t, database, art.ID)

			arm(t, database, art.ID)
			peer.AppendParagraph(t, "Should roll back.\n")

			ended := false
			testwait.Until(t, "browser batch to fail or commit", func() (string, bool) {
				select {
				case <-peer.Connection().Ended:
					ended = true
					return "peer ended", true
				default:
				}
				if readHeadVersion(t, ctx, database, art.ID) > headBefore {
					return "committed past head", true
				}
				return "waiting", false
			})
			if !ended {
				t.Fatalf("browser batch rollback: peer socket stayed open and doc_updates advanced to %d (the deferred abort did not fire)", readHeadVersion(t, ctx, database, art.ID))
			}
			assertUnchangedAfterRollback(t, "browser batch", database, listener, art.ID, rowBefore, headBefore, countBefore)
		})
	})

	t.Run("parked append", func(t *testing.T) {
		eachCause(t, func(t *testing.T, arm func(*testing.T, *store.Store, string)) {
			handler, database, rig := newRoomStateRig(t, testserver.TestServerOptions{})
			installRollbackTriggers(t, database)
			issue := apitest.CreateArtifactIssue(t, handler)
			art := newDocument(t, handler, issue.Key, "rb-parked.md", "Initial.\n")
			rowBefore := standRoomState(t, ctx, database, art.ID)
			listener := rig.listen(t, issue.Key)
			headBefore := readHeadVersion(t, ctx, database, art.ID)
			countBefore := apitest.StoredUpdateCount(t, database, art.ID)

			arm(t, database, art.ID)
			if _, err := rig.versioned.AppendParkedUpdate(ctx, art.ID, makeDocUpdate(t, 81, "Parked.\n")); err == nil {
				t.Fatalf("AppendParkedUpdate succeeded with the deferred abort armed, want error")
			}
			assertUnchangedAfterRollback(t, "parked append", database, listener, art.ID, rowBefore, headBefore, countBefore)
		})
	})

	t.Run("append outside a ledger", func(t *testing.T) {
		eachCause(t, func(t *testing.T, arm func(*testing.T, *store.Store, string)) {
			handler, database, rig := newRoomStateRig(t, testserver.TestServerOptions{})
			installRollbackTriggers(t, database)
			issue := apitest.CreateArtifactIssue(t, handler)
			art := newDocument(t, handler, issue.Key, "rb-no-ledger.md", "Initial.\n")
			rowBefore := standRoomState(t, ctx, database, art.ID)
			headBefore := readHeadVersion(t, ctx, database, art.ID)
			countBefore := apitest.StoredUpdateCount(t, database, art.ID)

			arm(t, database, art.ID)
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin tx: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := rig.versioned.AppendUpdateTx(ctx, tx, art.ID, makeDocUpdate(t, 82, "Outside.\n"), true); err != nil {
				t.Fatalf("AppendUpdateTx before the deferred commit failure: %v", err)
			}
			if err := tx.Commit(ctx); err == nil {
				t.Fatal("AppendUpdateTx committed with the deferred abort armed, want error")
			}
			assertStoredStateUnchangedAfterRollback(t, "append outside a ledger", database, art.ID, rowBefore, headBefore, countBefore)
		})
	})

	t.Run("api edit", func(t *testing.T) {
		eachCause(t, func(t *testing.T, arm func(*testing.T, *store.Store, string)) {
			handler, database, rig := newRoomStateRig(t, testserver.TestServerOptions{})
			installRollbackTriggers(t, database)
			issue := apitest.CreateArtifactIssue(t, handler)
			art := newDocument(t, handler, issue.Key, "rb-edit.md", "Initial.\n")
			rowBefore := standRoomState(t, ctx, database, art.ID)
			listener := rig.listen(t, issue.Key)
			headBefore := readHeadVersion(t, ctx, database, art.ID)
			countBefore := apitest.StoredUpdateCount(t, database, art.ID)

			arm(t, database, art.ID)
			resp := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+art.ID+"/edits", map[string]any{
				"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "Rolled back.\n"}},
			}, "alice")
			if resp.Code == http.StatusOK {
				t.Fatalf("api edit succeeded (200) with the deferred abort armed, want error")
			}
			assertUnchangedAfterRollback(t, "api edit", database, listener, art.ID, rowBefore, headBefore, countBefore)
		})
	})

	t.Run("rebuild route", func(t *testing.T) {
		eachCause(t, func(t *testing.T, arm func(*testing.T, *store.Store, string)) {
			handler, database, rig := newRoomStateRig(t, testserver.TestServerOptions{})
			installRollbackTriggers(t, database)
			issue := apitest.CreateArtifactIssue(t, handler)
			art := newDocument(t, handler, issue.Key, "rb-rebuild.md", "Initial.\n")
			rowBefore := standRoomState(t, ctx, database, art.ID)
			listener := rig.listen(t, issue.Key)
			headBefore := readHeadVersion(t, ctx, database, art.ID)
			countBefore := apitest.StoredUpdateCount(t, database, art.ID)

			arm(t, database, art.ID)
			rig.broken.FailNextLoad(art.ID)
			resp := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+art.ID+"/rebuild", map[string]any{}, "alice")
			if resp.Code == http.StatusOK {
				t.Fatalf("rebuild route succeeded (200) with the deferred abort armed, want error")
			}
			assertUnchangedAfterRollback(t, "rebuild route", database, listener, art.ID, rowBefore, headBefore, countBefore)
		})
	})

	t.Run("prune tx 1", func(t *testing.T) {
		eachCause(t, func(t *testing.T, arm func(*testing.T, *store.Store, string)) {
			handler, database, rig := newRoomStateRig(t, testserver.TestServerOptions{})
			installRollbackTriggers(t, database)
			issue := apitest.CreateArtifactIssue(t, handler)
			art := newDocument(t, handler, issue.Key, "rb-prune1.md", "First.\n")
			if _, err := rig.versioned.AppendUpdate(ctx, art.ID, makeDocUpdate(t, 83, "Second.\n")); err != nil {
				t.Fatalf("append second update: %v", err)
			}
			rowBefore := standRoomState(t, ctx, database, art.ID)
			listener := rig.listen(t, issue.Key)
			headBefore := readHeadVersion(t, ctx, database, art.ID)
			countBefore := apitest.StoredUpdateCount(t, database, art.ID)

			arm(t, database, art.ID)
			if err := rig.versioned.PruneAfter(ctx, art.ID, persistence.Version(1), makeDocUpdate(t, 84, "First.\n")); err == nil {
				t.Fatalf("PruneAfter tx 1 succeeded with the deferred abort armed, want error")
			}
			if ownTake := readRoomState(t, database, art.ID); ownTake.ownerFence == rowBefore.ownerFence+1 {
				rowBefore.ownerFence = ownTake.ownerFence
			}
			assertUnchangedAfterRollback(t, "prune tx 1", database, listener, art.ID, rowBefore, headBefore, countBefore)
		})
	})

	t.Run("prune tx 2", func(t *testing.T) {
		handler, database, rig := newRoomStateRig(t, testserver.TestServerOptions{})
		installRollbackTriggers(t, database)
		issue := apitest.CreateArtifactIssue(t, handler)
		art := newDocument(t, handler, issue.Key, "rb-prune2.md", "First.\n")
		if _, err := rig.versioned.AppendUpdate(ctx, art.ID, makeDocUpdate(t, 85, "Second.\n")); err != nil {
			t.Fatalf("append second update: %v", err)
		}
		standRoomState(t, ctx, database, art.ID)
		listener := rig.listen(t, issue.Key)

		setAbortCheckpointDelete(t, database, art.ID, true)
		if err := rig.versioned.PruneAfter(ctx, art.ID, persistence.Version(1), makeDocUpdate(t, 86, "First.\n")); err == nil {
			t.Fatalf("PruneAfter tx 2 succeeded under deferred doc_checkpoints delete abort trigger, want error")
		}
		requireDeferredRollback(t, database)
		if ceiling, ok := readCheckpointCeiling(t, database, art.ID); !ok || ceiling != 1 {
			t.Fatalf("after prune tx 2 rollback: checkpoint = (%d, %t), want (1, true)", ceiling, ok)
		}
		if count := apitest.StoredUpdateCount(t, database, art.ID); count != 2 {
			t.Fatalf("after prune tx 2 rollback: doc_updates count = %d, want 2 (tx 2 delete rolled back)", count)
		}
		if head := readHeadVersion(t, ctx, database, art.ID); head != 1 {
			t.Fatalf("after prune tx 2 rollback: headVersion = %d, want 1", head)
		}
		requireRoomState(t, "after prune tx 2 rollback", readRoomState(t, database, art.ID), standingGeneration+1, 1, false)
		notes := listener.collect(t)
		heads := signalsOf(notes, art.ID, roombus.ChangeHead)
		if len(heads) != 1 {
			t.Fatalf("after prune tx 2 rollback: the process sent %d head signals (%+v), want 1 (tx 1 only)", len(heads), heads)
		}
		requireHeadSignal(t, "prune tx 1 before tx 2 rollback", notes, art.ID, standingGeneration+1, 1)
	})

	t.Run("history delete", func(t *testing.T) {
		eachCause(t, func(t *testing.T, arm func(*testing.T, *store.Store, string)) {
			handler, database, rig := newRoomStateRig(t, testserver.TestServerOptions{})
			installRollbackTriggers(t, database)
			issue := apitest.CreateArtifactIssue(t, handler)
			art := newDocument(t, handler, issue.Key, "rb-delete.md", "Keep.\n")
			rowBefore := standRoomState(t, ctx, database, art.ID)
			listener := rig.listen(t, issue.Key)
			headBefore := readHeadVersion(t, ctx, database, art.ID)
			countBefore := apitest.StoredUpdateCount(t, database, art.ID)

			arm(t, database, art.ID)
			if err := rig.versioned.Delete(ctx, art.ID); err == nil {
				t.Fatalf("Delete succeeded with the deferred abort armed, want error")
			}
			assertUnchangedAfterRollback(t, "history delete", database, listener, art.ID, rowBefore, headBefore, countBefore)
		})
	})

	t.Run("removal", func(t *testing.T) {
		eachCause(t, func(t *testing.T, arm func(*testing.T, *store.Store, string)) {
			handler, database, rig := newRoomStateRig(t, testserver.TestServerOptions{})
			installRollbackTriggers(t, database)
			issue := apitest.CreateArtifactIssue(t, handler)
			art := apitest.EmptyDocument(t, handler, issue.Key, "rb-removal.md")
			rowBefore := standRoomState(t, ctx, database, art.ID)
			listener := rig.listen(t, issue.Key)
			headBefore := readHeadVersion(t, ctx, database, art.ID)
			countBefore := apitest.StoredUpdateCount(t, database, art.ID)

			arm(t, database, art.ID)
			resp := apitest.RemoveDocument(t, handler, art.ID)
			if resp.Code == http.StatusNoContent {
				t.Fatalf("DELETE artifact succeeded (204) with the deferred abort armed, want error")
			}
			if !documentRowStands(t, ctx, database, art.ID) {
				t.Fatalf("artifact %s was deleted despite the rollback", art.ID)
			}
			assertUnchangedAfterRollback(t, "removal", database, listener, art.ID, rowBefore, headBefore, countBefore)
		})
	})
}

func assertRolledBackUploadRebuildChangesNothing(t *testing.T, arm func(*testing.T, *store.Store, string)) {
	t.Helper()
	ctx := testwait.Context(t)
	handler, database, rig := newRoomStateRig(t, testserver.TestServerOptions{})
	installRollbackTriggers(t, database)
	issue := apitest.CreateArtifactIssue(t, handler)
	art := newDocument(t, handler, issue.Key, "rb-upload.md", "Before.\n")
	if _, err := database.Pool.Exec(ctx, `update doc_updates set update = $2 where artifact_id = $1`, art.ID, nearCapHistory(t)); err != nil {
		t.Fatalf("seed near-cap history: %v", err)
	}
	base := apitest.UploadBase(t, handler, art.ID)
	rowBefore := standRoomState(t, ctx, database, art.ID)
	listener := rig.listen(t, issue.Key)
	headBefore := readHeadVersion(t, ctx, database, art.ID)
	countBefore := apitest.StoredUpdateCount(t, database, art.ID)

	arm(t, database, art.ID)
	resp := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "rb-upload.md", "content": "After rolled back upload rebuild.\n\n" + strings.Repeat("Extra paragraph.\n\n", 40),
		"precondition": base,
	}, "alice")
	if resp.Code == http.StatusOK || resp.Code == http.StatusCreated {
		t.Fatalf("upload rebuild succeeded (%d) with the deferred abort armed, want error", resp.Code)
	}
	assertUnchangedAfterRollback(t, "upload rebuild", database, listener, art.ID, rowBefore, headBefore, countBefore)
}

// TestAnUploadThatRebuildsItsDocumentWritesTheRoomStateInItsTransaction holds the rule of
// TestEachStoredChangeWritesItsDocumentsRoomStateInItsTransaction for an upload that rebuilds a
// document because its stored history is near the decoder's limit.
//
//nolint:paralleltest // it rebuilds a history of about a million items
func TestAnUploadThatRebuildsItsDocumentWritesTheRoomStateInItsTransaction(t *testing.T) {
	ctx := testwait.Context(t)
	handler, database, rig := newRoomStateRig(t, testserver.TestServerOptions{})
	issue := apitest.CreateArtifactIssue(t, handler)
	art := newDocument(t, handler, issue.Key, "upload-rebuild.md", "Before.\n")
	if _, err := database.Pool.Exec(ctx, `update doc_updates set update = $2 where artifact_id = $1`, art.ID, nearCapHistory(t)); err != nil {
		t.Fatalf("seed near-cap history: %v", err)
	}
	base := apitest.UploadBase(t, handler, art.ID)
	clearRoomState(t, database, art.ID)
	listener := rig.listen(t, issue.Key)

	if before := readRoomState(t, database, art.ID); before.exists {
		t.Fatalf("row before upload rebuild = %+v, want none", before)
	}
	uploaded := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "upload-rebuild.md", "content": "After upload rebuild.\n\n" + strings.Repeat("Extra paragraph.\n\n", 40),
		"precondition": base,
	}, "alice")
	if uploaded.Code != http.StatusCreated && uploaded.Code != http.StatusOK {
		t.Fatalf("upload rebuild: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	var retiredCount int
	if err := database.Pool.QueryRow(ctx, `select count(*) from doc_retired_clients where artifact_id = $1`, art.ID).Scan(&retiredCount); err != nil {
		t.Fatalf("count doc_retired_clients: %v", err)
	}
	if retiredCount == 0 {
		t.Fatalf("upload wrote no doc_retired_clients rows; upload did not take the rebuildUpload path")
	}
	headAfter := readHeadVersion(t, ctx, database, art.ID)
	notes := listener.collect(t)
	requireRoomState(t, "upload rebuild", readRoomState(t, database, art.ID), 1, headAfter, false)
	requireHeadSignal(t, "upload rebuild", notes, art.ID, 1, headAfter)
}

// TestAnUploadRebuildWhoseRoomStateWriteFailsChangesNothing: the rebuild rolls back whole when the
// write of its room state fails.
//
//nolint:paralleltest // it rebuilds a history of about a million items
func TestAnUploadRebuildWhoseRoomStateWriteFailsChangesNothing(t *testing.T) {
	assertRolledBackUploadRebuildChangesNothing(t, func(t *testing.T, database *store.Store, artifactID string) {
		setAbortRoomState(t, database, artifactID, true)
	})
}

// TestAnUploadRebuildWhoseOtherWriteFailsChangesNothing: the rebuild rolls back whole when another
// of its writes fails.
//
//nolint:paralleltest // it rebuilds a history of about a million items
func TestAnUploadRebuildWhoseOtherWriteFailsChangesNothing(t *testing.T) {
	assertRolledBackUploadRebuildChangesNothing(t, setAbortOtherWrites)
}
