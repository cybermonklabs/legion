package store_test

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Use the same seeded statements and transaction harness as the store tests.
var (
	keyExec            = store.PlacementTestExec
	readKeys           = store.PlacementTestReadKeys
	checkCensusOf      = store.PlacementTestCheckCensus
	placeWithNoTrigger = store.PlacementTestWithoutTriggers
	citationOf         = store.PlacementTestCitation
	commitBeside       = store.PlacementTestCommitBeside
	statements         = store.PlacementTestStatements
	inTransaction      = store.PlacementTestInTransaction
	eventSubject       = []string{"subject_project", "subject_owner", "subject_parties"}
)

const keyNull = "<null>"

const sessionMessageWrites = `insert into messages (id, author, body, target)
	values ('61680000-0000-4000-8000-000000000606', '{"kind":"user","id":"alice"}', 'Placement?', 'session:ses_free')`

const sessionMessageEvent = `insert into events (seq, type, actor, payload, notify)
	values (0, 'message.created', '{"kind":"user","id":"alice"}', '{"id":"61680000-0000-4000-8000-000000000606","seed":"6k"}', false)`

const sessionMessageExpiry = `insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at)
	select id, 'reviewer', 1, 1, '6k', now(), now() from events where payload->>'seed' = '6k'`

func assertSessionMessageCopies(t *testing.T, database *store.Store, want []string) {
	t.Helper()
	if got := readKeys(t, t.Context(), database.Pool, "events", `payload->>'seed' = '6k'`, eventSubject); !slices.Equal(got, want) {
		t.Errorf("message event keys = %v, want %v", got, want)
	}
	if got := readKeys(t, t.Context(), database.Pool, "outbox_role_copy_expiries", "dedupe_key = '6k'", []string{"project_key", "owner", "parties"}); !slices.Equal(got, want) {
		t.Errorf("message copy expiry keys = %v, want %v", got, want)
	}
}

func seedMessagePlacement(t *testing.T, activate bool) *store.Store {
	t.Helper()
	ctx := t.Context()
	database := store.OpenEmptyTestStore(t)
	if err := database.MigrateThrough(ctx, store.PlacementDarkVersion); err != nil {
		t.Fatal(err)
	}
	if activate {
		const commit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		r, err := processes.Register(ctx, database.Pool, processes.Instance{Commit: commit, SigningKeys: []string{"placement-test"}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = r.Deregister(context.Background()) })
		if err := store.FillKeys(ctx, database, slog.Default()); err != nil {
			t.Fatal(err)
		}
		if _, err := database.ActivatePlacement(ctx, store.PlacementBounds{Lock: time.Second, Transaction: 30 * time.Second}, []string{commit}); err != nil {
			t.Fatal(err)
		}
	}
	keyExec(t, ctx, database.Pool, "placeable session's project",
		`insert into projects (key, name, default_assignee) values ('PRIV', 'Private', 'alice')`)
	return database
}

func TestTheEventsOfAMessageFollowItsSessionsPlacement(t *testing.T) {
	t.Parallel()
	database := seedMessagePlacement(t, true)
	keyExec(t, t.Context(), database.Pool, "write a direct message and its copies before placement",
		sessionMessageWrites, sessionMessageEvent, sessionMessageExpiry)
	assertSessionMessageCopies(t, database, []string{keyNull, "person:alice", "{person:alice,session:ses_free}"})
	keyExec(t, t.Context(), database.Pool, "place the target",
		`insert into agent_sessions (id, project_key) values ('ses_free', 'PRIV')`)
	assertSessionMessageCopies(t, database, []string{"PRIV", keyNull, keyNull})
	keyExec(t, t.Context(), database.Pool, "tie that name without changing its project",
		`insert into session_owners (session_id, login) values ('ses_free', 'mallory')`)
	assertSessionMessageCopies(t, database, []string{"PRIV", keyNull, keyNull})
}

func TestTheKeyCensusCountsAStaleMessageEvent(t *testing.T) {
	t.Parallel()
	database := seedMessagePlacement(t, false)
	ctx := t.Context()
	keyExec(t, ctx, database.Pool, "write the message and its old copies", sessionMessageWrites, sessionMessageEvent, sessionMessageExpiry)
	checkCensusOf(t, ctx, database, "before missing placement trigger", "events", "outbox_role_copy_expiries")
	placeWithNoTrigger(t, ctx, database)
	for _, query := range store.PlacementTestEventCensus() {
		var count int
		if err := database.Pool.QueryRow(ctx, query).Scan(&count); err != nil || count != 1 {
			t.Errorf("the census counted %d rows after a bypassed placement, want 1: %v", count, err)
		}
	}
}

func TestTheMessageFillReKeysEventsWrittenBeforeIt(t *testing.T) {
	t.Parallel()
	database := seedMessagePlacement(t, false)
	ctx := t.Context()
	keyExec(t, ctx, database.Pool, "write direct message and old copies", sessionMessageWrites, sessionMessageEvent, sessionMessageExpiry)
	placeWithNoTrigger(t, ctx, database)
	assertSessionMessageCopies(t, database, []string{keyNull, "person:alice", "{person:alice,session:ses_free}"})
	if err := store.FillKeys(ctx, database, slog.Default()); err != nil {
		t.Fatal(err)
	}
	assertSessionMessageCopies(t, database, []string{"PRIV", keyNull, keyNull})
	checkCensusOf(t, ctx, database, "after fill", "events", "outbox_role_copy_expiries", "search_term_queue")
}

func TestAMessageWrittenBesideItsPartysPlacementTakesTheNewKey(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"message", "placement"} {
		t.Run(first+" first", func(t *testing.T) {
			database := seedMessagePlacement(t, true)
			ctx := testwait.Context(t)
			message := []string{sessionMessageWrites, sessionMessageEvent, sessionMessageExpiry}
			placement := []string{`insert into agent_sessions (id, project_key) values ('ses_free', 'PRIV')`}
			if first == "placement" {
				message, placement = placement, message
			}
			commitBeside(t, ctx, database, statements(message...), inTransaction(database, placement...), nil)
			want := []string{"PRIV", keyNull, keyNull}
			assertSessionMessageCopies(t, database, want)
			got := readKeys(t, ctx, database.Pool, "messages", "id = '61680000-0000-4000-8000-000000000606'",
				[]string{"project_key", "owner", "parties"})
			if !slices.Equal(got, want) {
				t.Errorf("message keys after %s first = %v, want %v", first, got, want)
			}
		})
	}
}

func TestACitationOfADirectMessageFollowsItsPartysPlacement(t *testing.T) {
	t.Parallel()
	testDirectMessageCitation(t, false)
}

func TestTheMessageFillReReadsTargetsWrittenBeforeTheArm(t *testing.T) {
	t.Parallel()
	testDirectMessageCitation(t, true)
}

func testDirectMessageCitation(t *testing.T, fill bool) {
	t.Helper()
	database := seedMessagePlacement(t, !fill)
	ctx := t.Context()
	keyExec(t, ctx, database.Pool, "write the document and its citation of an unplaced direct message", sessionMessageWrites,
		`insert into artifacts (slug, name, kind, project_key, created_by)
		  values ('sixk', 'Six k', 'doc', 'PRIV', '{"kind":"user","id":"alice"}')`,
		citationOf("PRIV/sixk", "c1", "message", "61680000-0000-4000-8000-000000000606"))
	const where = `to_kind = 'message' and to_id = '61680000-0000-4000-8000-000000000606'`
	keys := []string{"target_project_key"}
	check := func(want string) {
		t.Helper()
		if got := readKeys(t, ctx, database.Pool, "block_refs", where, keys); !slices.Equal(got, []string{want}) {
			t.Errorf("stored target = %v, want %s", got, want)
		}
	}
	check(keyNull)
	if fill {
		placeWithNoTrigger(t, ctx, database)
		check(keyNull)
		if err := store.FillKeys(ctx, database, slog.Default()); err != nil {
			t.Fatal(err)
		}
	} else {
		keyExec(t, ctx, database.Pool, "place the message's target", `insert into agent_sessions (id, project_key) values ('ses_free', 'PRIV')`)
	}
	check("PRIV")
}
