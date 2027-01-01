package refs

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each row is something that happens to a text, and each column the mark that stood before it.
func TestWhatHappensToATextChangesItsMarkAsThePlanSays(t *testing.T) {
	t.Parallel()
	marks := []string{"", "failed 42703", "to_build moved", "differs created_at"}
	const link = `insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id) values ($1, 'b2', '', 'issue', $2)`
	for _, row := range []struct {
		happens string
		act     func(t *testing.T, w *linkWorld, id string)
		want    [4]string
	}{
		{"a save is copied", func(t *testing.T, w *linkWorld, id string) {
			w.save(t, link, id, "LNK-2")
		}, [4]string{"", "", "", "differs created_at"}},
		{"the copy of a save fails", func(t *testing.T, w *linkWorld, id string) {
			w.save(t, link, id, "secret words")
		}, [4]string{"failed 23514 no_secret", "failed 23514 no_secret", "failed 23514 no_secret", "differs created_at"}},
		{"the fill leaves it for later", func(t *testing.T, w *linkWorld, id string) {
			holder := w.begin(t)
			w.exec(t, holder, `select from messages where id = $1 for key share`, id)
			w.beginFill(t)
			w.mustRun(t)
		}, [4]string{"to_build locked", "failed 42703", "to_build locked", "differs created_at"}},
		{"the job finds it equal", func(t *testing.T, w *linkWorld, id string) {
			w.compare(t)
		}, [4]string{}},
		{"the job finds a difference", func(t *testing.T, w *linkWorld, id string) {
			w.save(t, `delete from text_links where from_id = $1`, id)
			w.compare(t)
		}, [4]string{"differs missing", "", "", "differs missing"}},
		{"it loses its links in both places", func(t *testing.T, w *linkWorld, id string) {
			w.withoutTriggers(t, func() { w.save(t, `delete from message_block_refs where message_id = $1`, id) })
			w.save(t, `delete from text_links where from_id = $1`, id)
			w.compare(t)
		}, [4]string{}},
	} {
		t.Run(row.happens, func(t *testing.T) {
			t.Parallel()
			w := newLinkWorld(t)
			id := w.texts[7].ID
			w.save(t, `alter table text_links add constraint no_secret check (to_id <> 'secret words')`)
			w.save(t, `insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id) values ($1, 'b1', '', 'issue', 'LNK-1')`, id)
			for column, mark := range marks {
				w.save(t, `delete from message_block_refs where message_id = $1 and block_id <> 'b1'`, id)
				w.save(t, `insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id) values ($1, 'b1', '', 'issue', 'LNK-1') on conflict do nothing`, id)
				w.save(t, `select text_links_follow('message', $1)`, id)
				w.save(t, `delete from table_copy_open`)
				if mark != "" {
					w.save(t, `insert into table_copy_open (copy, kind, id, why, detail) values ($1, 'message', $2, split_part($3, ' ', 1), split_part($3, ' ', 2))`, TextLinksCopy, id, mark)
				}
				row.act(t, w, id)
				var want []string
				if row.want[column] != "" {
					want = []string{"message " + id + " " + row.want[column]}
				}
				if open := w.open(t); !slices.Equal(open, want) {
					t.Errorf("with the mark %q before, table_copy_open holds %q, want %q", mark, open, want)
				}
			}
		})
	}
}

// The job found a text equal that stands as different, and has not deleted the mark yet. A save then
// writes a link whose copy fails. The mark that stands already says differs, so the save leaves none of
// its own.
//
// Control: a job that compares without the lock of the save lets it commit first, and then deletes the
// only mark of a text that is wrong.
func TestASaveWaitsWhileTheJobTakesAMarkAway(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	w.save(t, `alter table text_links add constraint no_secret check (to_id <> 'secret words')`)
	for _, text := range []linkedText{w.texts[4], w.texts[7]} {
		t.Run(text.Kind, func(t *testing.T) {
			source, err := textLinkSourceOf(text.Kind)
			if err != nil {
				t.Fatal(err)
			}
			link := `insert into ` + source.links + ` (` + source.item + `, block_id, from_node, to_kind, to_id) values ($1, $2, '', 'artifact', $3)`
			w.save(t, link, text.ID, "b1", "LNK/a-md")
			marked := store.OpenTableCopyItem{Kind: text.Kind, ID: text.ID, Why: store.TableCopyDiffers, Detail: "created_at"}
			job := w.begin(t)
			if err := store.MarkTableCopyOpen(t.Context(), job, TextLinksCopy, []store.OpenTableCopyItem{marked}); err != nil {
				t.Fatal(err)
			}
			w.commit(t, job)
			job = w.begin(t)
			if equal, err := w.links.Equal(t.Context(), job, marked); err != nil || !equal {
				t.Fatalf("the text is equal: %t (%v), want that it is", equal, err)
			}
			saved := make(chan error, 1)
			go func() {
				saved <- func() error {
					tx, err := w.database.Pool.Begin(t.Context())
					if err != nil {
						return err
					}
					defer tx.Rollback(t.Context())
					if err := w.hold(t.Context(), tx, text); err != nil {
						return err
					}
					if _, err := tx.Exec(t.Context(), link, text.ID, "b2", "secret words"); err != nil {
						return err
					}
					return tx.Commit(t.Context())
				}()
			}()
			w.waitBlockedOr(t, "the save to wait for the job, or to commit", 1, saved)
			if err := store.CloseTableCopyOpen(t.Context(), job, TextLinksCopy, marked); err != nil {
				t.Fatal(err)
			}
			w.commit(t, job)
			if err := testwait.Receive(t, "the save", saved); err != nil {
				t.Fatalf("save beside the job: %v", err)
			}
			if open, want := w.open(t), []string{text.Kind + " " + text.ID + " failed 23514 no_secret"}; !slices.Equal(open, want) {
				t.Errorf("table_copy_open holds %q, want %q", open, want)
			}
			w.save(t, `delete from `+source.links+` where `+source.item+` = $1`, text.ID)
		})
	}
}
