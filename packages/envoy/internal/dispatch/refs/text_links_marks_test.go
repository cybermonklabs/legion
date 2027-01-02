package refs

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each row is something that happens to a text, and each column the mark that stood before it.
func TestWhatHappensToATextDecidesItsMark(t *testing.T) {
	t.Parallel()
	marks := []string{"", "failed 42703", "to_build moved", "differs created_at"}
	const link = `insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id) values ($1, 'b2', '', 'issue', $2)`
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
		{"a save makes it large", func(t *testing.T, w *linkWorld, id string) {
			w.linkBlocks(t, linkedText{"comment", id}, "LNK", 10, 2010)
		}, [4]string{"to_build large", "to_build large", "to_build large", "differs created_at"}},
		{"its commit has no time left", func(t *testing.T, w *linkWorld, id string) {
			tx := w.begin(t)
			w.exec(t, tx, `set local dispatch.table_copies_spent = '600'`)
			w.exec(t, tx, link, id, "LNK-2")
			w.commit(t, tx)
		}, [4]string{"to_build commit", "to_build commit", "to_build commit", "differs created_at"}},
		{"the fill leaves it for later", func(t *testing.T, w *linkWorld, id string) {
			holder := w.begin(t)
			w.exec(t, holder, `select from comments where id = $1 for key share`, id)
			w.beginFill(t)
			w.mustRun(t)
		}, [4]string{"to_build locked", "failed 42703", "to_build locked", "differs created_at"}},
		{"the job finds it equal", func(t *testing.T, w *linkWorld, id string) {
			w.compare(t)
		}, [4]string{}},
		{"the job finds a difference", func(t *testing.T, w *linkWorld, id string) {
			w.spoil(t, `delete from text_links where from_id = $1`, id)
			w.compare(t)
		}, [4]string{"differs missing", "", "", "differs missing"}},
		{"it loses its links in both places", func(t *testing.T, w *linkWorld, id string) {
			w.withoutTriggers(t, func() { w.save(t, `delete from comment_block_refs where comment_id = $1`, id) })
			w.spoil(t, `delete from text_links where from_id = $1`, id)
			w.compare(t)
		}, [4]string{}},
	} {
		t.Run(row.happens, func(t *testing.T) {
			t.Parallel()
			w := newLinkWorld(t)
			id := w.texts[7].ID
			w.save(t, `alter table text_links add constraint no_secret check (to_id <> 'secret words')`)
			w.save(t, `insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id) values ($1, 'b1', '', 'issue', 'LNK-1')`, id)
			for column, mark := range marks {
				w.save(t, `delete from comment_block_refs where comment_id = $1 and block_id <> 'b1'`, id)
				w.save(t, `insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id) values ($1, 'b1', '', 'issue', 'LNK-1') on conflict do nothing`, id)
				w.save(t, `select text_links_follow('comment', $1, false)`, id)
				w.save(t, `delete from table_copy_open`)
				if mark != "" {
					w.save(t, `insert into table_copy_open (copy, kind, id, why, detail) values ($1, 'comment', $2, split_part($3, ' ', 1), split_part($3, ' ', 2))`, TextLinksCopy, id, mark)
				}
				row.act(t, w, id)
				var want []string
				if row.want[column] != "" {
					want = []string{"comment " + id + " " + row.want[column]}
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
		t.Run(text.Kind+" "+text.ID, func(t *testing.T) {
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

// A save comes to the marks of two texts in the order of its own writes, and the fill in the order of
// their ids, which is the other one here. The fill leaves both texts for later, since the save holds
// their links. The holder keeps the save at its first mark until the fill waits there too.
//
// Control: a fill that marks both texts in one step holds the mark that the save needs next, and
// PostgreSQL ends one of the two with 40P01.
func TestTheFillAndASaveThatMeetAtTwoMarksBothGoOn(t *testing.T) {
	t.Parallel()
	low, high := "00000000-0000-4000-8000-00000000000a", "00000000-0000-4000-8000-00000000000b"
	for _, test := range []struct {
		name  string
		stood bool
		mark  string
		save  func(ctx context.Context, pool Pool) error
		want  []string
	}{
		{
			name:  "a delete of the old links takes marks away that stood before",
			stood: true,
			mark:  `update table_copy_open set at = at where id = $1`,
			save: func(ctx context.Context, pool Pool) error {
				_, err := pool.Exec(ctx, `delete from refs where from_id = any($1)`, []string{low, high})
				return err
			},
		},
		{
			name: "a save whose copies fail makes new marks",
			mark: `insert into table_copy_open (copy, kind, id, why, detail) values ('text_links', 'comment', $1, 'failed', '42703')`,
			save: func(ctx context.Context, pool Pool) error {
				_, err := pool.Exec(ctx, `update refs set to_id = 'secret words' where from_id = any($1)`, []string{low, high})
				return err
			},
			want: []string{"comment " + low + " failed 23514 no_secret", "comment " + high + " failed 23514 no_secret"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			w := newLinkWorld(t)
			w.save(t, `alter table text_links add constraint no_secret check (to_id <> 'secret words')`)
			w.withoutTriggers(t, func() {
				for _, id := range []string{high, low} {
					w.save(t, `insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', $1, 'issue', 'LNK-1')`, id)
					if test.stood {
						w.save(t, `insert into table_copy_open (copy, kind, id, why, detail) values ($1, 'comment', $2, 'failed', '42703')`, TextLinksCopy, id)
					}
				}
			})
			holder := w.begin(t)
			w.exec(t, holder, test.mark, high)
			saved, filled := make(chan error, 1), make(chan error, 1)
			go func() { saved <- test.save(t.Context(), w.database.Pool) }()
			w.waitBlocked(t, "the save to wait for the mark of its first text", 1)
			w.save(t, `update table_copies set copied_at = null, place = '{"fill": {"walk": "texts", "kind": "comment", "id": "00000000-0000-4000-8000-000000000000", "size": 2}}' where copy = $1`, TextLinksCopy)
			go func() { filled <- w.steps.Run(t.Context()) }()
			w.waitBlocked(t, "the fill to wait for the same mark", 2)
			w.commit(t, holder)
			for what, ended := range map[string]chan error{"the save": saved, "the fill": filled} {
				if err := testwait.Receive(t, what, ended); err != nil {
					t.Errorf("%s: %v", what, err)
				}
			}
			w.mustRun(t)
			if open := w.open(t); !slices.Equal(open, test.want) {
				t.Errorf("table_copy_open holds %q, want %q", open, test.want)
			}
		})
	}
}
