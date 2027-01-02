package refs

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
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
	w.newTableAlone()
	type text struct {
		kind, id string
		edit     func(spent string)
	}
	comment := func() text {
		id, body := "", "A"
		w.save(func(s *editionsSave) { id = s.post(body); s.index(id) })
		edit := func(spent string) {
			body += "!"
			w.save(func(s *editionsSave) { s.spend(spent); s.reword(id, body); s.index(id) })
		}
		edit(timeToFollowEachText)
		return text{"comment", id, edit}
	}
	question := func() text {
		var ask *model.Ask
		w.save(func(s *editionsSave) { ask = s.open("Q", "a") })
		edit := func(spent string) {
			w.save(func(s *editionsSave) { s.spend(spent); s.rewordAsk(ask, ask.Question+"?", "a") })
		}
		edit(timeToFollowEachText)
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
			run:     func(of text) { of.edit(timeToFollowEachText) },
			differs: "differs old",
		},
		{
			what: "the follow cannot copy a save and has no error", texts: []func() text{comment},
			run: func(of text) {
				w.exec(`delete from `+rows, of.id)
				of.edit(timeToFollowEachText)
			},
			unmarked: "to_build revision", failed: "to_build revision", left: "to_build revision", differs: "differs old",
		},
		{
			what: "the follow has an error", texts: []func() text{comment, question},
			run: func(of text) {
				w.exec(`alter table text_editions add constraint refuses_three check (number is distinct from 3) not valid`)
				of.edit(timeToFollowEachText)
				w.exec(`alter table text_editions drop constraint refuses_three`)
			},
			unmarked: "failed 23514 refuses_three", failed: "failed 23514 refuses_three", left: "failed 23514 refuses_three", differs: "differs old",
		},
		{
			what: "the commit has no time left for the text", texts: []func() text{comment, question},
			run:      func(of text) { of.edit("501") },
			unmarked: "to_build commit", failed: "to_build commit", left: "to_build commit", differs: "differs old",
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
					if err := w.fill(); err != nil {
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
			what: "the job meets a comment that no index has read since its last edit", texts: []func() text{func() text {
				of := comment()
				w.save(func(s *editionsSave) { s.reword(of.id, "Not indexed") })
				return of
			}},
			run:    func(text) { w.again() },
			failed: "failed old", left: "to_build old", differs: "differs old",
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
		if err := w.fill(); err != nil {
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
			_, _, _, err := copied.Fill(t.Context(), tx, []byte(`{"walk": "texts", "kind": "comment"}`))
			return err
		},
		"a second build": func(copied *TextEditions, tx pgx.Tx) error {
			_, err := copied.Again(t.Context(), tx, store.OpenTableCopyItem{Kind: "comment", ID: free, Why: store.TableCopyToBuild})
			return err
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
			filled <- w.fill()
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
	place, steps := []byte(`{"walk": "texts", "kind": "comment"}`), []int{}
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

// TestACommentWhoseIndexIsBehindKeepsTheGateClosed: the job cannot build the editions of a comment whose
// present words no index has read. While the new table lacks an edition that the old ones have, nothing
// may say that both places are equal, and the next index lets the job build them all.
func TestACommentWhoseIndexIsBehindKeepsTheGateClosed(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	gate := func(what, want string) {
		t.Helper()
		if gate := w.read(`select case when compared_at >= copied_at and not exists (select from table_copy_open) then 'open' else 'closed' end from table_copies where copy = $1`, TextEditionsCopy)[0]; gate != want {
			t.Errorf("%s: the gate is %s, want %s", what, gate, want)
		}
	}
	run := func(what, want string) {
		t.Helper()
		if err := w.run(&TextEditions{}); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		gate(what, want)
	}
	var id, other string
	w.save(func(s *editionsSave) { id, other = s.post("A"), s.post("A"); s.index(id); s.index(other) })
	run("two comments with their only edition", "open")

	w.save(func(s *editionsSave) { s.reword(other, "B") })
	gate("an edit that no index has read, of a comment that has each edition of the old tables", "open")
	w.save(func(s *editionsSave) { s.index(other) })
	gate("the index of that edit", "open")
	w.save(func(s *editionsSave) { s.reword(other, "C"); s.index(other); s.reword(other, "D") })
	gate("an edition and an edit that no index has read, in one save", "closed")
	run("the job after that save", "closed")
	w.save(func(s *editionsSave) { s.index(other) })
	w.exec(`update table_copies set place = place - 'compare_ended_at' where copy = $1`, TextEditionsCopy)
	run("the index of that save", "open")
	if editions := len(w.editions("comment", other)); editions != 4 {
		t.Errorf("the comment has %d editions, want 4", editions)
	}

	w.save(func(s *editionsSave) {
		s.reword(id, "B")
		s.index(id)
		s.reword(id, "C")
		s.index(id)
	})
	w.save(func(s *editionsSave) { s.reword(id, "D") })
	run("two editions of one save, and then one that no index has read", "closed")

	w.exec(`delete from table_copy_open`)
	w.exec(`update table_copies set place = '{}', copied_at = null, compared_at = null where copy = $1`, TextEditionsCopy)
	run("a fill that meets such a comment, whose indexed editions are all here", "open")
	if editions := len(w.editions("comment", id)); editions != 3 {
		t.Errorf("the comment has %d editions before its next index, want the 3 that an index has read", editions)
	}

	w.save(func(s *editionsSave) { s.index(id) })
	w.exec(`update table_copies set place = place - 'compare_ended_at' where copy = $1`, TextEditionsCopy)
	run("the index has read the comment", "open")
	if editions := len(w.editions("comment", id)); editions != 4 {
		t.Errorf("the comment has %d editions, want 4", editions)
	}
}

type triedEditions struct {
	*TextEditions
	tried  chan struct{}
	goneOn *atomic.Pointer[json.RawMessage]
}

func newTriedEditions() triedEditions {
	return triedEditions{TextEditions: &TextEditions{}, tried: make(chan struct{}, 1), goneOn: &atomic.Pointer[json.RawMessage]{}}
}

func (c triedEditions) try() {
	select {
	case c.tried <- struct{}{}:
	default:
	}
}

func (c triedEditions) Fill(ctx context.Context, tx pgx.Tx, place json.RawMessage) (json.RawMessage, int, bool, error) {
	defer c.try()
	goneOn := c.goneOn.Load()
	if goneOn != nil {
		place = *goneOn
	}
	next, texts, done, err := c.TextEditions.Fill(ctx, tx, place)
	if err == nil {
		c.goneOn.CompareAndSwap(goneOn, nil)
	}
	return next, texts, done, err
}

func (c triedEditions) Again(ctx context.Context, tx pgx.Tx, item store.OpenTableCopyItem) (bool, error) {
	defer c.try()
	return c.TextEditions.Again(ctx, tx, item)
}

func (c triedEditions) Equal(ctx context.Context, tx pgx.Tx, item store.OpenTableCopyItem) (bool, error) {
	defer c.try()
	return c.TextEditions.Equal(ctx, tx, item)
}

// TestAStepOfTextEditionsWaitsForOneOwnerAtATime has each way in which a step that waits for the owner of
// one text needs another owner when it is tried again. If it kept the lock of the first one while it
// waits for the second, each save of the first would wait too. A turn takes the lock of a document before
// that of an issue, so only with the document first does a step that remembers both keep one of them.
func TestAStepOfTextEditionsWaitsForOneOwnerAtATime(t *testing.T) {
	t.Parallel()
	type text struct {
		id    string
		owner store.Owner
	}
	place := func(w *editionsWorld, at text) json.RawMessage {
		walk := walkIssues
		if at.owner.Kind == store.OwnerArtifact {
			walk = walkDocuments
		}
		place, err := json.Marshal(textEditionsFillPlace{Walk: walk, Owner: at.owner.Key})
		if err != nil {
			w.t.Fatal(err)
		}
		return place
	}
	mark := func(why string) func(w *editionsWorld, copied triedEditions, at text) {
		return func(w *editionsWorld, _ triedEditions, at text) {
			w.exec(`with done as (delete from table_copy_open) insert into table_copy_open (copy, kind, id, why, detail) values ($1, 'comment', $2, $3, '')`, TextEditionsCopy, at.id, why)
		}
	}
	for _, test := range []struct {
		name        string
		begin, then func(w *editionsWorld, copied triedEditions, at text)
	}{
		{"the fill, when its place has gone on", func(w *editionsWorld, _ triedEditions, at text) {
			w.exec(`update table_copies set copied_at = null, place = jsonb_build_object('fill', $1::jsonb)`, string(place(w, at)))
		}, func(w *editionsWorld, copied triedEditions, at text) {
			goneOn := place(w, at)
			copied.goneOn.Store(&goneOn)
		}},
		{"a text that is copied again, when another worker has done it", mark(store.TableCopyToBuild), mark(store.TableCopyToBuild)},
		{"a mark that is compared again, when another worker has closed it", mark(store.TableCopyDiffers), mark(store.TableCopyDiffers)},
		{"a mark that is compared again, when its text has moved", mark(store.TableCopyDiffers), nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			w := newEditionsWorld(t)
			made := func(owner store.Owner) (at text) {
				w.owner, at.owner = owner, owner
				w.save(func(s *editionsSave) { at.id = s.post("A"); s.index(at.id) })
				return at
			}
			first, second := made(store.ArtifactOwner(w.document)), made(store.IssueOwner("EDN-1"))
			if err := w.fill(); err != nil {
				t.Fatal(err)
			}
			copied := newTriedEditions()
			test.begin(w, copied, first)
			ended := make(chan error, 1)
			var kept int
			w.owner = second.owner
			w.beside(func(s *editionsSave) { s.hold(second.owner) }, func() {
				w.beside(func(s *editionsSave) { s.hold(first.owner) }, func() {
					go func() { ended <- w.run(copied) }()
					testwait.Receive(t, "the first try of the step", copied.tried)
					if test.then != nil {
						test.then(w, copied, second)
						return
					}
					w.exec(`update comments set issue_key = $2, artifact_id = null where id = $1`, first.id, second.owner.Key)
				})
				kept = w.keptByTheWaiter(second.owner, ended)
			})
			if kept > 0 {
				t.Errorf("a step that waits for %s keeps the lock of %s", second.owner.LockKey(), first.owner.LockKey())
			}
			if err := testwait.Receive(t, "the end of the steps", ended); err != nil {
				t.Errorf("the steps after both saves: %v", err)
			}
			w.requireEqual("after the steps")
		})
	}
}

func (s *editionsSave) hold(owner store.Owner) {
	s.w.t.Helper()
	if _, err := store.HoldOwner(s.w.t.Context(), s.tx, owner); err != nil {
		s.w.t.Fatal(err)
	}
}

func (w *editionsWorld) keptByTheWaiter(owner store.Owner, ended <-chan error) (kept int) {
	w.t.Helper()
	testwait.Eventually(w.t, "a step that waits for "+owner.LockKey(), func() bool {
		if len(ended) > 0 {
			w.t.Fatalf("the steps end and none waits for %s: %v", owner.LockKey(), <-ended)
		}
		err := w.database.Pool.QueryRow(w.t.Context(), `
			select (select count(*) from pg_locks held where held.pid = waits.pid and held.locktype = 'advisory' and held.granted)
			from pg_locks waits
			where waits.locktype = 'advisory' and not waits.granted and waits.database = (select oid from pg_database where datname = current_database())
			limit 1`).Scan(&kept)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			w.t.Fatal(err)
		}
		return err == nil
	})
	return kept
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
		copied := newTriedEditions()
		ended := make(chan error, 1)
		w.beside(func(s *editionsSave) { s.exec(`select from comments where id = $1 for update`, id) }, func() {
			go func() {
				_, err := w.job(copied).Step(t.Context())
				ended <- err
			}()
			testwait.Receive(t, "the first try of the step", copied.tried)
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
