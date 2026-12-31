package docs

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const roomStateDocument = "9f600000-0000-4000-8000-000000000001"

func openRoomStatePolicy(t *testing.T) (database *store.Store, request *store.Pool) {
	t.Helper()
	ctx := testwait.Context(t)
	database = storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, visibility) values
			('OLD', 'Old', 'alice', 'private'), ('NEW', 'New', 'alice', 'private'), ('PUB', 'Public', 'alice', 'public')`,
		`insert into artifacts (id, project_key, slug, name, kind, created_by)
			values ('` + roomStateDocument + `', 'OLD', 'plan', 'plan.md', 'doc', '{"kind":"user","id":"alice"}')`,
		`update row_security_switch set turned_on_at = clock_timestamp(), seen_at = null`,
		`update row_security_switch set seen_at = clock_timestamp()`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	request, err := store.OpenRequestPoolForTest(ctx, database.Pool)
	if err != nil {
		t.Fatalf("open the request pool: %v", err)
	}
	t.Cleanup(request.Close)
	return database, request
}

func roomStateReader(t *testing.T, person string, open bool, sees ...string) context.Context {
	t.Helper()
	return store.WithViewer(testwait.Context(t), store.Viewer{Person: person, Sees: sees, Open: open})
}

type seenRoomState struct {
	stands           bool
	generation, head int64
	removed          bool
}

func requireSeenRoomState(t *testing.T, request *store.Pool, reader context.Context, what string, want seenRoomState) {
	t.Helper()
	got := seenRoomState{stands: true}
	err := request.QueryRow(reader, `select generation, head, removed from doc_room_state where artifact_id = $1`, roomStateDocument).
		Scan(&got.generation, &got.head, &got.removed)
	if errors.Is(err, pgx.ErrNoRows) {
		got = seenRoomState{}
	} else if err != nil {
		t.Fatalf("%s: read the room state row: %v", what, err)
	}
	if got != want {
		t.Errorf("%s: the reader sees %+v, want %+v", what, got, want)
	}
	var generation int64
	if err := request.QueryRow(reader, `select `+historyGenerationSQL, roomStateDocument).Scan(&generation); err != nil || generation != want.generation {
		t.Errorf("%s: the history generation reads %d (%v), want %d", what, generation, err, want.generation)
	}
}

// TestTheRoomStateIsReadInTheProjectWhereItsDocumentStands: with older keys, a reader in the document's new project would
// find no row and would read generation 0 with no error.
func TestTheRoomStateIsReadInTheProjectWhereItsDocumentStands(t *testing.T) {
	t.Parallel()
	database, request := openRoomStatePolicy(t)
	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `insert into doc_room_state (artifact_id, generation, head) values ($1, 3, 7)`, roomStateDocument); err != nil {
		t.Fatal(err)
	}
	before, after := roomStateReader(t, "olga", false, "OLD"), roomStateReader(t, "nora", false, "NEW")
	stands := seenRoomState{stands: true, generation: 3, head: 7}
	requireSeenRoomState(t, request, before, "a member of the first project before the move", stands)
	requireSeenRoomState(t, request, after, "a member of the next project before the move", seenRoomState{})

	if _, err := database.Pool.Exec(ctx, `update artifacts set project_key = 'NEW' where id = $1`, roomStateDocument); err != nil {
		t.Fatal(err)
	}
	requireSeenRoomState(t, request, before, "a member of the first project after the move", seenRoomState{})
	requireSeenRoomState(t, request, after, "a member of the next project after the move", stands)
}

// TestAMembersWritesReachTheRoomStateOfAPrivateDocument runs the statements of a save, of a replaced history and of a
// removal as a member of the private project, and then as somebody outside it.
func TestAMembersWritesReachTheRoomStateOfAPrivateDocument(t *testing.T) {
	t.Parallel()
	for _, open := range []bool{false, true} {
		t.Run(map[bool]string{false: "a limited member", true: "a full member"}[open], func(t *testing.T) {
			t.Parallel()
			_, request := openRoomStatePolicy(t)
			member, outsider := roomStateReader(t, "olga", open, "OLD", "PUB"), roomStateReader(t, "eve", true, "PUB")
			replace := func(head int64) func(context.Context, pgx.Tx) error {
				return func(ctx context.Context, tx pgx.Tx) error {
					_, err := announceDocumentReplacement(ctx, tx, roomStateDocument, head, "a process")
					return err
				}
			}
			for _, step := range []struct {
				what  string
				write func(context.Context, pgx.Tx) error
				want  seenRoomState
			}{
				{"a save", func(ctx context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, appendUpdatesStatement, roomStateDocument, roomStateDocument, int64(1),
						[]int64{1}, [][]byte{{0, 0}}, []bool{true}, false, "a process")
					return err
				}, seenRoomState{stands: true, head: 1}},
				{"a replaced history", replace(2), seenRoomState{stands: true, generation: 1, head: 2}},
				{"another replaced history", replace(3), seenRoomState{stands: true, generation: 2, head: 3}},
				{"a removal", func(ctx context.Context, tx pgx.Tx) error {
					_, err := AnnounceDocumentRemoved(ctx, tx, roomStateDocument)
					return err
				}, seenRoomState{stands: true, generation: 2, head: 3, removed: true}},
			} {
				if err := pgx.BeginFunc(member, request, func(tx pgx.Tx) error { return step.write(member, tx) }); err != nil {
					t.Fatalf("%s by a member: %v", step.what, err)
				}
				requireSeenRoomState(t, request, member, step.what, step.want)
				requireSeenRoomState(t, request, outsider, step.what+", read from outside", seenRoomState{})
				if err := pgx.BeginFunc(outsider, request, func(tx pgx.Tx) error { return replace(9)(outsider, tx) }); !store.ReadSQLState(err).Is("42501") {
					t.Errorf("%s: a replaced history from outside the project ended with %v, want SQLSTATE 42501", step.what, err)
				}
				requireSeenRoomState(t, request, member, step.what+", after the refused write", step.want)
			}
		})
	}
}
