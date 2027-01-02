package refs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

const textLinksKeyStamp = `
	create function text_links_key_stamp() returns trigger language plpgsql as $$
	begin
		perform 1 from artifacts p where new.from_kind = 'artifact' and p.id = new.from_id for key share;
		perform 1 from asks p where new.from_kind = 'ask' and p.id = new.from_id for key share;
		perform 1 from comments p where new.from_kind = 'comment' and p.id = new.from_id for key share;
		perform 1 from artifacts p where new.to_kind in ('artifact', 'block') and p.ref_key = split_part(new.to_id, '#', 1) for key share;
		new.project_key := 'LNK';
		return new;
	end $$;
	create trigger zz_row_security_stamp before insert or update of from_kind, from_id, to_kind, to_id on text_links
		for each row execute function text_links_key_stamp()`

func (w *linkWorld) deleteText(ctx context.Context, tx pgx.Tx, text linkedText, source textLinkSource) error {
	_, err := tx.Exec(ctx, `delete from `+source.items+` where id = $1`, text.ID)
	return err
}

func (w *linkWorld) moveText(ctx context.Context, tx pgx.Tx, text linkedText, source textLinkSource) error {
	for _, statement := range []string{
		`select 1 from ` + source.items + ` where id = $1::uuid for update`,
		`update ` + source.links + ` set project_key = 'MOVED' where ` + source.item + ` = $1::uuid`,
		`update refs set project_key = 'MOVED' where from_kind = '` + source.kind + `' and from_id = $1::text`,
		`update text_links set project_key = 'MOVED' where from_kind = '` + source.kind + `' and from_id = $1::uuid`,
	} {
		if _, err := tx.Exec(ctx, statement, text.ID); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	return nil
}

func (w *linkWorld) saveBesideChanges(t *testing.T, text linkedText, ownerFirst bool, plant func(t *testing.T), save func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	source, err := textLinkSourceOf(text.Kind)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct {
		name string
		of   func(context.Context, pgx.Tx, linkedText, textLinkSource) error
	}{{"a move", w.moveText}, {"a delete", w.deleteText}} {
		t.Run(change.name, func(t *testing.T) {
			plant(t)
			saved := w.begin(t)
			if err := save(t.Context(), saved); err != nil {
				t.Fatalf("the save before %s: %v", change.name, err)
			}
			changed := make(chan error, 1)
			go func() {
				changed <- func() error {
					tx, err := w.database.Pool.Begin(t.Context())
					if err != nil {
						return err
					}
					defer tx.Rollback(context.Background())
					if ownerFirst {
						if err := w.hold(t.Context(), tx, text); err != nil {
							return err
						}
					}
					if err := change.of(t.Context(), tx, text, source); err != nil {
						return err
					}
					return tx.Commit(t.Context())
				}()
			}()
			w.waitBlockedOr(t, change.name+" to wait for the save", 1, changed)
			if err := saved.Commit(t.Context()); err != nil {
				t.Errorf("the save beside %s: %v", change.name, err)
			}
			if err := testwait.Receive(t, change.name, changed); err != nil {
				t.Errorf("%s beside the save: %v", change.name, err)
			}
			w.requireEqual(t, "after the save and "+change.name)
		})
	}
}

// The row-security stamp of a table of links locks the text of each row that it sees inserted. A save that changes a link
// holds its row in the old table by then, and the delete or the move of the text, which holds the text, waits for that row.
//
// Control: a follow that inserts each row that differs, and updates it on a conflict, asks for the text at the commit, and
// PostgreSQL ends one of the two with 40P01.
func TestASaveThatChangesALinkAndAChangeOfItsTextBothGoOn(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	w.save(t, textLinksKeyStamp)
	for _, text := range slices.Backward(w.texts) {
		t.Run(text.Kind+" "+text.ID, func(t *testing.T) {
			source, err := textLinkSourceOf(text.Kind)
			if err != nil {
				t.Fatal(err)
			}
			w.saveBesideChanges(t, text, false, func(t *testing.T) { w.linkBlocks(t, text, t.Name(), 1, 3) }, func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update `+source.links+` set source_seq = $2 where `+source.item+` = $1`, text.ID, w.events[0])
				return err
			})
		})
	}
}

// A writer that adds links holds the lock of the text's owner or the text itself before its first write, and so does one
// that only takes references away, because a save of a text that is open in table_copy_open builds it first.
//
// Control: a rebuild or a reindex that writes the references of a direct comment before it holds that comment ends
// with 40P01 beside the move.
func TestAWriterThatAddsLinksAndAChangeOfItsTextBothGoOn(t *testing.T) {
	t.Parallel()
	for _, writer := range []struct {
		name string
		text int
		held string
		save func(ctx context.Context, t *testing.T, tx pgx.Tx, id string) error
	}{
		{"an edit of a comment", 4, "Cites dispatch://LNK-1 and dispatch://LNK/artifact/alone-md.", func(_ context.Context, t *testing.T, tx pgx.Tx, id string) error {
			indexItemAsAWriteDoes(t, tx, ItemComment, id, "One line.\n\nCites dispatch://LNK-1 in another block, and dispatch://LNK-2.", text.Origins{}, time.Now())
			return nil
		}},
		{"a rebuild of a direct comment", 7, "", func(ctx context.Context, _ *testing.T, tx pgx.Tx, id string) error {
			read, err := sourceRead(string(ItemComment), id)
			if err != nil {
				return err
			}
			var body string
			var author []byte
			if found, err := readSourceUnderOwner(ctx, tx, string(ItemComment), id, read, &body, &author, new(time.Time)); err != nil || !found {
				return errors.Join(err, fmt.Errorf("the comment was found: %t", found))
			}
			writer, err := writerOf(author)
			if err != nil {
				return err
			}
			located := NewReader(ctx, tx, writer, string(ItemComment), id, text.Origins{}).Mentions(body)
			replacement, err := PlanReplace(ctx, tx, string(ItemComment), id, text.Refs(located), nil)
			if err != nil {
				return err
			}
			return writeReplacement(ctx, tx, replacement)
		}},
		{"a reindex of a direct comment", 7, "", func(ctx context.Context, _ *testing.T, tx pgx.Tx, id string) error {
			owed := Owed{Queue: RefsGrammarOwed, Kind: string(ItemComment), ID: id}
			if err := tx.QueryRow(ctx, `insert into refs_grammar_owed (kind, id) values ($1, $2)
				on conflict (kind, id) do update set enqueued_at = now() returning enqueued_at`, owed.Kind, owed.ID).Scan(&owed.EnqueuedAt); err != nil {
				return err
			}
			_, err := ReindexOwed(ctx, tx.Begin, owed, text.Origins{})
			return err
		}},
	} {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			w := newLinkWorld(t)
			w.save(t, textLinksKeyStamp)
			target := w.texts[writer.text]
			w.saveBesideChanges(t, target, true, func(t *testing.T) {
				if writer.held != "" {
					tx := w.begin(t)
					indexItemAsAWriteDoes(t, tx, ItemKind(target.Kind), target.ID, writer.held, text.Origins{}, time.Now())
					w.commit(t, tx)
					return
				}
				w.withoutTriggers(t, func() {
					w.linkWholeText(t, target, t.Name(), 1, 1)
					w.linkBlocks(t, target, t.Name(), 2, 2)
				})
				w.save(t, `insert into table_copy_open (copy, kind, id, why, detail) values ($1, $2, $3, 'to_build', 'large')`, TextLinksCopy, target.Kind, target.ID)
			}, func(ctx context.Context, tx pgx.Tx) error {
				if err := w.hold(ctx, tx, target); err != nil {
					return err
				}
				return writer.save(ctx, t, tx, target.ID)
			})
		})
	}
}
