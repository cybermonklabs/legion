//go:build testhooks

package store

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

const (
	hiddenRoom      = "9f000000-0000-4000-8000-000000000001"
	hiddenRoomNew   = "9f000000-0000-4000-8000-000000000002"
	hiddenRoomStale = "9f000000-0000-4000-8000-000000000003"
	seenRoom        = "9f000000-0000-4000-8000-000000000004"
	seenRoomStale   = "9f000000-0000-4000-8000-000000000005"

	// The statements with which docs replaces a history and records a removal.
	replaceRoomHistory = `insert into doc_room_state (artifact_id, generation, head) values ($1, 1, 5)
		on conflict (artifact_id) do update set generation = doc_room_state.generation + 1, head = excluded.head
		returning generation || ' ' || head`
	recordRoomRemoval = `with state as (
			insert into doc_room_state (artifact_id, removed, removed_at) values ($1::uuid, true, now())
			on conflict (artifact_id) do update set removed = true, removed_at = now()
		), stale as (
			delete from doc_room_state where removed and removed_at < now() - interval '1 day' and artifact_id <> $1::uuid returning 1
		) select count(*)::text from stale`
	readRoomGeneration = `select coalesce((select generation::text from doc_room_state where artifact_id = $1), 'none')`
)

// TestARequestKeepsARoomStateByTheRuleOfItsDocument: the row is the present state of a document's history, so whoever may
// see the document now reads and writes it, and nobody else.
func TestARequestKeepsARoomStateByTheRuleOfItsDocument(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `insert into artifacts (id, project_key, slug, name, kind, created_by)
		select room.id::uuid, room.project, 'room-' || right(room.id, 1), 'Room', 'doc', '{"kind":"user","id":"carol"}'
		from (values ('`+hiddenRoom+`', 'SEEDB'), ('`+hiddenRoomNew+`', 'SEEDB'), ('`+hiddenRoomStale+`', 'SEEDB'), ('`+seenRoom+`', 'SEEDA'), ('`+seenRoomStale+`', 'SEEDA')) room(id, project)`)
	changeRow(t, database, `insert into doc_room_state (artifact_id, generation, head) values ('`+hiddenRoom+`', 3, 4), ('`+seenRoom+`', 3, 4)`)
	changeRow(t, database, `insert into doc_room_state (artifact_id, removed, removed_at) values
		('`+hiddenRoomStale+`', true, now() - interval '2 days'), ('`+seenRoomStale+`', true, now() - interval '2 days')`)
	changeRow(t, database, `update projects set visibility = 'private', owner = 'carol' where key = 'SEEDB'`)
	requireRowSecurityExpectedKeys(t, database, []string{"doc_room_state"})

	inside := Viewer{Person: "carol", Sees: []string{"SEEDA", "SEEDB"}, Open: true}
	outside := Viewer{Person: "dave", Sees: []string{"SEEDA"}, Open: true}
	const refused = "refused"
	for _, request := range []struct {
		name            string
		viewer          Viewer
		statement, room string
		want            string
	}{
		{"a member reads the state", inside, readRoomGeneration, hiddenRoom, "3"},
		{"a member replaces the history", inside, replaceRoomHistory, hiddenRoom, "4 5"},
		{"a member's first replacement makes the row", inside, replaceRoomHistory, hiddenRoomNew, "1 5"},
		{"a member's removal ends every old one", inside, recordRoomRemoval, hiddenRoom, "2"},
		{"a full member outside finds no state", outside, readRoomGeneration, hiddenRoom, "none"},
		{"a full member outside replaces no history", outside, replaceRoomHistory, hiddenRoom, refused},
		{"a full member outside makes no row", outside, replaceRoomHistory, hiddenRoomNew, refused},
		{"a full member outside records no removal", outside, recordRoomRemoval, hiddenRoom, refused},
		{"a full member outside keeps the state of what they see", outside, replaceRoomHistory, seenRoom, "4 5"},
		{"a full member outside ends the old removals that they see", outside, recordRoomRemoval, seenRoom, "1"},
	} {
		readAsTextSearcher(t, database, request.viewer, func(tx pgx.Tx) {
			var got string
			err := tx.QueryRow(t.Context(), request.statement, request.room).Scan(&got)
			if refusedByPolicy(err) {
				got, err = refused, nil
			}
			if err != nil || got != request.want {
				t.Errorf("%s: %q (%v), want %q", request.name, got, err, request.want)
			}
		})
	}

	changeRow(t, database, `update artifacts set project_key = 'SEEDA' where id = $1`, hiddenRoom)
	for project, want := range map[string]string{"SEEDA": "3", "SEEDB": "none"} {
		readAsTextSearcher(t, database, Viewer{Person: "erin", Sees: []string{project}}, func(tx pgx.Tx) {
			var got string
			if err := tx.QueryRow(t.Context(), readRoomGeneration, hiddenRoom).Scan(&got); err != nil || got != want {
				t.Errorf("once the document stands in SEEDA, a member of %s alone reads the generation %q (%v), want %q", project, got, err, want)
			}
		})
	}
}
