package refs

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (s *editionsSave) direct(body string) string {
	s.w.t.Helper()
	var id string
	if err := s.tx.QueryRow(s.w.t.Context(), `insert into comments (direct_session_id, author, body, created_at) values ('ses-direct', '{"kind":"user","id":"alice"}', $1, $2) returning id::text`,
		body, s.at).Scan(&id); err != nil {
		s.w.t.Fatal(err)
	}
	s.index(id)
	return id
}

func (w *editionsWorld) marks(id string) string {
	w.t.Helper()
	return strings.Join(w.read(`select concat_ws(' ', why, nullif(detail, '')) from table_copy_open where id = $1`, id), ", ")
}

func (w *editionsWorld) beside(begin func(s *editionsSave), then func()) {
	w.t.Helper()
	w.saves++
	s := &editionsSave{w: w, at: editionsBegan.Add(time.Duration(w.saves) * time.Second)}
	if err := pgx.BeginFunc(w.t.Context(), w.database.Pool, func(tx pgx.Tx) error {
		if err := storetest.LetSitIdle(w.t.Context(), tx); err != nil {
			return err
		}
		s.tx = tx
		begin(s)
		then()
		return nil
	}); err != nil {
		w.t.Fatal(err)
	}
}

// TestWhoMayChangeAMarkOfTextEditions has each step that meets a text, with each mark that the text can
// have in table_copy_open before it.
func TestWhoMayChangeAMarkOfTextEditions(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	type text struct {
		kind, id string
		edit     func()
	}
	comment := func() text {
		id, body := "", "A"
		w.save(func(s *editionsSave) { id = s.post(body); s.index(id) })
		edit := func() { body += "!"; w.save(func(s *editionsSave) { s.reword(id, body); s.index(id) }) }
		edit()
		return text{"comment", id, edit}
	}
	question := func() text {
		var ask *model.Ask
		w.save(func(s *editionsSave) { ask = s.open("Q", "a") })
		edit := func() { w.save(func(s *editionsSave) { s.rewordAsk(ask, ask.Question+"?", "a") }) }
		edit()
		return text{"ask", ask.ID, edit}
	}
	gone := func(kind string) func() text {
		return func() text { return text{kind: kind, id: w.read(`select gen_random_uuid()::text`)[0]} }
	}
	const rows = `text_editions where $1::uuid in (comment_id, ask_id)`
	refused := func(of text) {
		w.exec(`delete from `+rows, of.id)
		w.exec(`alter table text_editions add constraint refuses_two check (number is distinct from 2) not valid`)
		w.again()
		w.exec(`alter table text_editions drop constraint refuses_two`)
	}

	for _, step := range []struct {
		what                            string
		texts                           []func() text
		run                             func(of text)
		unmarked, failed, left, differs string
	}{
		{
			what: "the follow copies a save", texts: []func() text{comment, question},
			run:     func(of text) { of.edit() },
			differs: "differs old",
		},
		{
			what: "the follow cannot copy a save and has no error", texts: []func() text{comment},
			run: func(of text) {
				w.exec(`delete from `+rows, of.id)
				of.edit()
			},
			unmarked: "to_build revision", failed: "to_build revision", left: "to_build revision", differs: "differs old",
		},
		{
			what: "the follow has an error", texts: []func() text{comment, question},
			run: func(of text) {
				w.exec(`alter table text_editions add constraint refuses_three check (number is distinct from 3) not valid`)
				of.edit()
				w.exec(`alter table text_editions drop constraint refuses_three`)
			},
			unmarked: "failed 23514 refuses_three", failed: "failed 23514 refuses_three", left: "failed 23514 refuses_three", differs: "differs old",
		},
		{
			what: "the fill leaves the text for later", texts: []func() text{func() text {
				var id string
				w.before(func() { w.save(func(s *editionsSave) { id = s.direct("A") }) })
				return text{kind: "comment", id: id}
			}},
			run: func(of text) {
				w.beside(func(s *editionsSave) {
					s.exec(`update comment_block_state set owed_at = now() where comment_id = $1`, of.id)
				}, func() {
					if _, err := w.fill(); err != nil {
						t.Error(err)
					}
				})
			},
			unmarked: "to_build locked", failed: "failed old", left: "to_build old", differs: "differs old",
		},
		{
			what: "the table refuses a question that the job builds", texts: []func() text{question},
			run:    refused,
			failed: "failed 23514 refuses_two", left: "failed 23514 refuses_two", differs: "differs old",
		},
		{
			what: "the job builds a question that the table refused before", texts: []func() text{question},
			run:     func(of text) { refused(of); w.again() },
			differs: "differs old",
		},
		{
			what: "the comparison finds a difference", texts: []func() text{comment, question},
			run: func(of text) {
				w.exec(`update `+strings.Replace(rows, " where", " set next_part = 77 where", 1)+` and words_in = 'item'`, of.id)
				w.compare()
			},
			unmarked: "differs next_part", failed: "failed old", left: "to_build old", differs: "differs next_part",
		},
		{
			what: "the comparison finds the text equal", texts: []func() text{comment, question},
			run:    func(text) { w.compare() },
			failed: "failed old", left: "to_build old",
		},
		{
			what: "the text has no row in any place any more", texts: []func() text{gone("comment"), gone("ask")},
			run: func(text) { w.again(); w.compare() },
		},
	} {
		for _, make := range step.texts {
			for _, mark := range []struct{ why, want string }{
				{"", step.unmarked}, {store.TableCopyFailed, step.failed}, {store.TableCopyToBuild, step.left}, {store.TableCopyDiffers, step.differs},
			} {
				of := make()
				if mark.why != "" {
					w.exec(`insert into table_copy_open (copy, kind, id, why, detail) values ('text_editions', $1, $2, $3, 'old')`, of.kind, of.id, mark.why)
				}
				step.run(of)
				if got := w.marks(of.id); got != mark.want {
					t.Errorf("%s: the %s with the mark %q has the mark %q after it, want %q", step.what, of.kind, mark.why, got, mark.want)
				}
				w.exec(`delete from `+of.kind+`s where id = $1`, of.id)
				w.exec(`delete from table_copy_open`)
			}
		}
	}
}

// TestADiffersMarkOfTextEditionsGoesOnlyUnderTheLockOfASave: between the comparison that finds a text
// equal and the delete of its mark, a save can add an edition that the follow cannot copy. The mark is
// then the only trace of it.
func TestADiffersMarkOfTextEditionsGoesOnlyUnderTheLockOfASave(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	var ids []string
	w.save(func(s *editionsSave) {
		for range 3 {
			ids = append(ids, s.post("A"))
			s.index(ids[len(ids)-1])
		}
	})
	w.save(func(s *editionsSave) { ids = append(ids, s.direct("A"), s.direct("B")) })
	untouched, saved, moved, direct, begun := ids[0], ids[1], ids[2], ids[3], ids[4]
	w.exec(`insert into table_copy_open (copy, kind, id, why, detail) select 'text_editions', 'comment', id::text, 'differs', 'old' from comments`)
	w.exec(`alter table text_editions add constraint refuses_two check (number is distinct from 2)`)
	w.save(func(s *editionsSave) { s.reword(saved, "B"); s.index(saved) })
	again := func(id string) (equal bool) {
		t.Helper()
		if err := w.step(func(tx pgx.Tx) (err error) {
			equal, err = (&TextEditions{}).Equal(t.Context(), tx, store.OpenTableCopyItem{Kind: "comment", ID: id, Why: store.TableCopyDiffers})
			return err
		}); err != nil {
			t.Errorf("compare %s again: %v", id, err)
		}
		return equal
	}
	if again(saved) {
		t.Error("a text with an edition that the follow could not copy counts as equal")
	}
	w.beside(func(s *editionsSave) { s.correct(begun) }, func() {
		if again(begun) {
			t.Error("a text without an owner counts as equal while a save of it goes on")
		}
	})
	for what, id := range map[string]string{"untouched": untouched, "another one of the same issue": moved, "without an owner": direct} {
		if !again(id) {
			t.Errorf("a text that is equal still (%s) does not count as equal", what)
		}
	}

	if err := w.step(func(tx pgx.Tx) error {
		if _, err := (&TextEditions{}).Equal(t.Context(), tx, store.OpenTableCopyItem{Kind: "comment", ID: untouched, Why: store.TableCopyDiffers}); err != nil {
			return err
		}
		w.requireWaits("a save of the issue", func(ctx context.Context, other pgx.Tx) error {
			return store.LockOwner(ctx, other, w.owner)
		})
		return nil
	}); err != nil {
		t.Error(err)
	}
}

func (w *editionsWorld) requireWaits(what string, write func(ctx context.Context, tx pgx.Tx) error) {
	w.t.Helper()
	err := pgx.BeginFunc(w.t.Context(), w.database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(w.t.Context(), `set local lock_timeout = '50ms'`); err != nil {
			return err
		}
		return write(w.t.Context(), tx)
	})
	if state := store.ReadSQLState(err); !state.Is("55P03") {
		w.t.Errorf("%s does not wait for the job: %v", what, err)
	}
}

// TestTextEditionsOfATextWithoutAnOwner: no lock of an owner orders the writes of a direct comment. So
// the job leaves one alone that a save has begun to write, and a save waits for the job before it adds
// a row in any place.
func TestTextEditionsOfATextWithoutAnOwner(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	var begun, free string
	w.before(func() { w.save(func(s *editionsSave) { begun, free = s.direct("A"), s.direct("A\n\nB") }) })
	w.beside(func(s *editionsSave) { s.correct(begun) }, func() {
		if _, err := w.fill(); err != nil {
			t.Error(err)
		}
		if got := w.marks(begun); got != "to_build locked" {
			t.Errorf("a direct comment that a save has begun to write has the mark %q after the fill, want to_build locked", got)
		}
	})
	w.expect("a direct comment beside it", "comment", free, `1 e1 item b1:1/1="A" b2:1/1="B" @1`)
	w.requireEqual("after the save, which copies its own text")

	for what, run := range map[string]func(copied *TextEditions, tx pgx.Tx) error{
		"the fill": func(copied *TextEditions, tx pgx.Tx) error {
			_, _, _, err := copied.Fill(t.Context(), tx, []byte(`{"walk": "texts", "kind": "comment", "counts": {}}`))
			return err
		},
		"a second build": func(copied *TextEditions, tx pgx.Tx) error {
			return copied.Again(t.Context(), tx, store.OpenTableCopyItem{Kind: "comment", ID: free, Why: store.TableCopyToBuild})
		},
	} {
		w.exec(`delete from text_editions where comment_id = $1`, free)
		if err := w.step(func(tx pgx.Tx) error {
			if err := run(&TextEditions{}, tx); err != nil {
				return err
			}
			for table, write := range map[string]string{
				"post_body_history":   `insert into post_body_history (comment_id, body, edited_by, edited_at) values ($1, 'A', '{"kind":"user","id":"bob"}', now())`,
				"comment_block_texts": `insert into comment_block_texts (comment_id, block_id, revision, text) values ($1, 'b9', 1, 'x')`,
				"comment_block_state": `update comment_block_state set revision = revision + 1 where comment_id = $1`,
			} {
				w.requireWaits("beside "+what+", a write of "+table, func(ctx context.Context, other pgx.Tx) error {
					_, err := other.Exec(ctx, write, free)
					return err
				})
			}
			return nil
		}); err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	w.requireEqual("after the writes that waited in vain")
}

// TestTextEditionsFillStopsNoSaveOfTwoTextsWithoutAnOwner: a save that writes two direct comments marks
// both at its commit, in the order of its writes. A step of the fill that held the mark of one while it
// waits for the mark of the other would stop that save with a deadlock.
func TestTextEditionsFillStopsNoSaveOfTwoTextsWithoutAnOwner(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	w.before(func() { w.save(func(s *editionsSave) { s.direct("A"); s.direct("B") }) })
	ids := w.read(`select id::text from comments order by id`)
	filled := make(chan error, 1)
	w.beside(func(s *editionsSave) {
		s.correct(ids[0])
		s.reword(ids[1], "B!")
		s.index(ids[1])
		s.exec(`set constraints all immediate`)
		go func() {
			_, err := w.fill()
			filled <- err
		}()
		storetest.WaitForLockWaiters(t, s.tx, 1)
		s.reword(ids[0], "A!")
		s.index(ids[0])
	}, func() {})
	if err := testwait.Receive(t, "the fill beside the save", filled); err != nil {
		t.Errorf("the fill beside a save of two texts: %v", err)
	}
	w.again()
	w.requireEqual("after the save and the fill")
}

// TestTextEditionsFillReadsTheIndexInSlices: most texts have their editions when the last walk of the
// fill begins, and no statement of it reads all of them to find the few that have none.
func TestTextEditionsFillReadsTheIndexInSlices(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	w.save(func(s *editionsSave) {
		for range 7 {
			s.direct("A")
		}
	})
	ids := w.read(`select id::text from comments order by id`)
	w.exec(`delete from text_editions where comment_id = any($1)`, []string{ids[1], ids[6]})
	place, steps := []byte(`{"walk": "texts", "kind": "comment", "counts": {}}`), []int{}
	for done := false; !done; {
		if err := w.step(func(tx pgx.Tx) (err error) {
			next, texts, ended, err := (&TextEditions{slice: 2}).Fill(t.Context(), tx, place)
			place, done, steps = next, ended, append(steps, texts)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if want := []int{1, 0, 0, 1}; !slices.Equal(steps, want) {
		t.Errorf("the steps over seven texts in slices of two copied %v, want %v", steps, want)
	}
	w.requireEqual("after the fill")
}

type triedEditions struct {
	*TextEditions
	tried chan struct{}
}

func (c triedEditions) try() {
	select {
	case c.tried <- struct{}{}:
	default:
	}
}

func (c triedEditions) Fill(ctx context.Context, tx pgx.Tx, place json.RawMessage) (json.RawMessage, int, bool, error) {
	c.try()
	return c.TextEditions.Fill(ctx, tx, place)
}

func (c triedEditions) Again(ctx context.Context, tx pgx.Tx, item store.OpenTableCopyItem) error {
	c.try()
	return c.TextEditions.Again(ctx, tx, item)
}

// TestTheJobOfTextEditionsWaitsForARowWithoutTheLockOfItsIssue: a step that meets a comment which another
// transaction is deleting gives back the lock of the comment's issue and starts again. Otherwise each
// save of the issue would wait for that delete.
func TestTheJobOfTextEditionsWaitsForARowWithoutTheLockOfItsIssue(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	var id string
	w.before(func() { w.save(func(s *editionsSave) { id = s.post("A"); s.index(id) }) })
	for _, mark := range []string{"", store.TableCopyToBuild} {
		w.exec(`delete from text_editions`)
		w.exec(`update table_copies set place = '{}', copied_at = null`)
		if mark != "" {
			w.exec(`insert into table_copy_open (copy, kind, id, why, detail) values ('text_editions', 'comment', $1, $2, '')`, id, mark)
		}
		copied := triedEditions{TextEditions: &TextEditions{}, tried: make(chan struct{}, 1)}
		ended := make(chan error, 1)
		w.beside(func(s *editionsSave) { s.exec(`select from comments where id = $1 for update`, id) }, func() {
			go func() {
				_, err := w.job(copied).Step(t.Context())
				ended <- err
			}()
			testwait.Receive(t, "the first try of the step", copied.tried)
			testwait.Eventually(t, "the row of the copy to be free", func() bool { return w.step(func(pgx.Tx) error { return nil }) == nil })
			w.save(func(*editionsSave) {})
			if len(ended) > 0 {
				t.Fatalf("with the mark %q the step ends beside the delete: %v", mark, <-ended)
			}
		})
		if err := testwait.Receive(t, "the step after the other transaction", ended); err != nil {
			t.Errorf("with the mark %q the step fails: %v", mark, err)
		}
		w.expect("after the step", "comment", id, `1 e1 item b1:1/1="A" @1`)
	}
}
