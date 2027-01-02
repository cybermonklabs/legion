//go:build testhooks

package refs

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestASaveOfACommentWithoutAnOwnerMeetsItsDeleteAndItsFirstKeys has a save of a direct comment, or an
// index of it, do all but its commit, and then begins a delete of the comment or gives it its first keys.
// No owner's lock stands before the two. At the commit the stamp of text_editions locks the comment, and
// the other one queues for it by then, so only a writer that already holds the comment gets through.
//
// Control: a writer that holds the editions of the comment alone ends in a deadlock with each of the two.
func TestASaveOfACommentWithoutAnOwnerMeetsItsDeleteAndItsFirstKeys(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]string{
		"a delete":   `delete from comments where id = $1`,
		"first keys": `update comments set project_key = null where id = $1`,
	} {
		for _, writer := range []string{"a save", "an index", "the control"} {
			t.Run(writer+" beside "+name, func(t *testing.T) {
				t.Parallel()
				w := newEditionsWorld(t)
				w.exec(`insert into agent_sessions (id, person) values ('ses-direct', 'bob')`)
				w.exec(`insert into key_fills (table_name, started_at) select unnest(array['message_deliveries', 'comment_deliveries', 'comments', 'comment_blocks', 'comment_block_state', 'comment_block_texts', 'text_editions']), now()
					on conflict (table_name) do update set started_at = excluded.started_at`)
				var id string
				w.save(func(s *editionsSave) { id = s.direct("The first words.") })
				if writer == "an index" {
					w.save(func(s *editionsSave) { s.reword(id, "The second words.") })
				}
				w.save(func(s *editionsSave) {
					s.exec(`set local session_replication_role = replica`)
					for _, table := range []string{"comments", "text_editions"} {
						s.exec(`update ` + table + ` set project_key = null, owner = null, parties = null, target_project_keys = null`)
					}
				})
				if keyed := w.read(`select owner from comments where owner is not null union all select owner from text_editions where owner is not null`); len(keyed) > 0 {
					t.Fatalf("before the first keys the owners are %q", keyed)
				}

				tx, err := w.database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if err := storetest.LetSitIdle(t.Context(), tx); err != nil {
					t.Fatal(err)
				}
				save := &editionsSave{w: w, tx: tx, at: editionsBegan.Add(time.Hour)}
				switch writer {
				case "a save":
					save.reword(id, "The second words.")
					save.index(id)
				case "an index":
					save.index(id)
				default:
					save.exec(`select from text_editions where comment_id = $1 for no key update`, id)
				}
				changed := make(chan error, 1)
				go func() {
					changed <- pgx.BeginFunc(t.Context(), w.database.Pool, func(tx pgx.Tx) error {
						_, err := tx.Exec(t.Context(), change, id)
						return err
					})
				}()
				storetest.WaitForLockWaiters(t, tx, 1)
				var saved error
				if writer == "the control" {
					_, saved = tx.Exec(t.Context(), `select from comments where id = $1 for key share`, id)
				}
				saved = errors.Join(saved, tx.Commit(context.WithoutCancel(t.Context())))
				ended := errors.Join(saved, testwait.Receive(t, name, changed))
				if writer == "the control" {
					if !store.ReadSQLState(ended).Is(pgerrcode.DeadlockDetected) {
						t.Fatalf("a writer that holds the editions alone ends with %v, want a deadlock", ended)
					}
					return
				}
				if ended != nil {
					t.Fatalf("%s beside %s: %v", writer, name, ended)
				}
				want := []string(nil)
				if name == "first keys" {
					want = []string{"1 person:alice", "2 person:alice"}
				}
				if got := w.read(`select concat_ws(' ', number, owner) from text_editions where comment_id = $1 order by place`, id); !slices.Equal(got, want) {
					t.Errorf("the editions have the numbers and owners %q, want %q", got, want)
				}
			})
		}
	}
}
