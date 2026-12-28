package store

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestAWindowThatLostItsItemIsHiddenOnceAnythingIsPrivate: a window copies the words of its item. Where no item has the
// id that it names, nobody can say whose words they are.
func TestAWindowThatLostItsItemIsHiddenOnceAnythingIsPrivate(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	const message = "7a000000-0000-4000-8000-000000000001"
	changeRow(t, database, `insert into messages (id, issue_key, author, body) values ($1, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'a word')`, message)
	for _, id := range []string{"message/" + message + "#w1", message + "#w1", "message/7a000000-0000-4000-8000-00000000000f#w1"} {
		changeRow(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash) values ('message_block', $1, 'a word', 'hash')`, id)
	}
	everybody := Viewer{Person: "carol", Sees: []string{"SEEDA", "SEEDB"}, Open: true}
	read := func() (held int) {
		t.Helper()
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
				return err
			}
			if err := SetViewer(t.Context(), tx, everybody); err != nil {
				return err
			}
			return tx.QueryRow(t.Context(), `select count(*) from embeddings where kind = 'message_block'`).Scan(&held)
		}); err != nil {
			t.Fatal(err)
		}
		return held
	}
	if held := read(); held != 3 {
		t.Errorf("while everything is public a full member reads %d windows, want all 3", held)
	}
	changeRow(t, database, `update projects set visibility = 'private', owner = 'carol@example.com' where key = 'SEEDB'`)
	if held := read(); held != 1 {
		t.Errorf("beside a private project a full member of every project reads %d windows, want the one whose message stands", held)
	}
	requireRowSecurityExpectedKeys(t, database, []string{"embeddings"})
}
