package refs

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTextEditionsFill fills the table with the comments and questions that stood before its triggers.
// Each row of the spec's "What differs today" that is about parts is one of them.
func TestTextEditionsFill(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	type filled struct {
		what, kind, id string
		want           []string
	}
	var cases []filled
	var id string
	created := func(body string) int {
		w.save(func(s *editionsSave) { id = s.post(body); s.index(id) })
		return w.saves
	}
	edit := func(body string) int {
		w.save(func(s *editionsSave) { s.reword(id, body); s.index(id) })
		return w.saves
	}
	expect := func(what, kind, id string, want ...string) {
		cases = append(cases, filled{what: what, kind: kind, id: id, want: want})
	}
	at := func(line string, second int) string { return line + " @" + strconv.Itoa(second) }

	w.before(func() {
		first := created("A\n\nB")
		second := edit("A\n\nC")
		third := edit("D\n\nA")
		expect("a comment with three editions", "comment", id,
			at(`1 e1 here b1:1/1="A" b2:1/1="B" until bob`, first), at(`2 e2 here b1:1/1="A" b2:1/2="C" until bob`, second),
			at(`3 e3 item b3:3/3="D" b1:1/1="A"`, third))

		first = created("A")
		w.exec(`update comment_blocks set made_at = null where comment_id = $1`, id)
		second = edit("A\n\nB")
		expect("a part that has no time at which it was made", "comment", id,
			at(`1 e1 here b1:0/1="A" until bob`, first), at(`2 e2 item b1:0/1="A" b2:2/2="B"`, second))

		first = created("A")
		second = edit("B")
		w.exec(`delete from post_body_history where comment_id = $1`, id)
		expect("a first wording that stands in its event alone", "comment", id,
			at(`1 e1 event b1:1/1="A"`, first), at(`2 e2 item b1:1/2="B"`, second))

		first = created("A")
		second = edit("A")
		w.save(func(s *editionsSave) { s.reword(id, "B") })
		third = edit("C")
		expect("more wordings than editions", "comment", id,
			`1 - next "A" until bob`, at(`2 e1 here b1:1/1="A" until bob`, first), `3 - here "B" until bob`, at(`4 e2 item b1:1/2="C"`, third))

		first = created("A")
		second = edit("A\n\nB")
		w.exec(`update comment_blocks set made_at = made_at - interval '1 millisecond' where comment_id = $1 and block_id = 'b2'`, id)
		expect("a part that was made just before the event of its words", "comment", id,
			at(`1 e1 here b1:1/1="A" until bob`, first), at(`2 e2 item b1:1/1="A" b2:2/2="B"`, second))

		first = created("x\r\ny\r\n\r\nz")
		second = edit("x\ny\n\nz")
		third = edit("x\ny\n\nw")
		expect("an earlier text with CRLF in a comment that has LF now", "comment", id,
			at(`1 e1 here b1:1/1="x\r\ny" b2:1/1="z" until bob`, first), at(`2 e2 here b1:1/1="x\ny" b2:1/1="z" until bob`, second),
			at(`3 e3 item b1:1/1="x\ny" b2:1/3="w"`, third))

		first = created("A")
		second = edit("B")
		third = edit("C")
		w.exec(`delete from post_body_history where comment_id = $1 and body = 'B'`, id)
		w.exec(`update comment_blocks set changed_revision = 1 where comment_id = $1`, id)
		expect("an edition whose words nobody kept", "comment", id,
			at(`1 e1 here b1:1/1="A" until bob`, third), `2 e2 lost b1:1/2=?`, at(`3 e3 item b1:1/3="C"`, third))

		first = created("A")
		second = edit("B\n\nD")
		third = edit("C")
		w.exec(`delete from post_body_history where comment_id = $1 and body = E'B\n\nD'`, id)
		expect("a part that only an edition had whose words nobody kept", "comment", id,
			at(`1 e1 here b1:1/1="A" until bob`, first), at(`2 e2 lost b1:1/2=? b2:2/2=?`, second), at(`3 e3 item b1:1/3="C"`, third))

		first = created("A\n\nB")
		w.save(func(s *editionsSave) {
			s.exec(`update comment_block_state set revision = 2 where comment_id = $1`, id)
			s.exec(`update comment_blocks set type = 'text', changed_revision = 2 where comment_id = $1 and block_id = 'b1'`, id)
		})
		second = edit("A\n\nC")
		expect("an edition that another reading of the same words made", "comment", id,
			at(`1 e1 next b1:1/1="A" b2:1/1="B"`, first), at(`2 e2 here b1:1/1="A" b2:1/1="B" until bob`, first), at(`3 e3 item b1:1/1="A" b2:1/3="C"`, second))

		first = created("A")
		second = edit("B")
		w.save(func(s *editionsSave) { s.remove(id) })
		expect("a deleted comment", "comment", id,
			at(`1 e1 here until bob`, first), at(`2 e2 here until bob`, second), at(`3 e3 item`, w.saves))

		w.save(func(s *editionsSave) { id = s.post("A") })
		expect("a comment that no index has read", "comment", id)
		created("A")
		w.save(func(s *editionsSave) { s.reword(id, "B") })
		expect("a comment whose index is behind", "comment", id, at(`1 e1 item b1:1/1="B"`, w.saves-1), "to_build revision")
		w.save(func(s *editionsSave) { id = s.direct("A") })
		w.save(func(s *editionsSave) { s.reword(id, "B") })
		expect("a direct comment whose index is behind", "comment", id, at(`1 e1 item b1:1/1="B"`, w.saves-1), "to_build revision")

		var ask *model.Ask
		w.save(func(s *editionsSave) { ask = s.open("Q", "a", "b") })
		first = w.saves
		w.save(func(s *editionsSave) { s.rewordAsk(ask, "Q2", "b") })
		w.save(func(s *editionsSave) { s.answer(ask, "bob", "", "b") })
		w.exec(`update ask_blocks set made_at = null where ask_id = $1 and block_id = 'b1'`, ask.ID)
		w.exec(`delete from events where type = 'ask.edited' and payload ->> 'id' = $1`, ask.ID)
		expect("a question with more editions than events", "ask", ask.ID,
			at(`1 e1 event ask.opened b1:0/1 b2:1/1 b3:1/1`, first), at(`2 e2 here b1:0/2="Q2" b3:1/1="b"`, first+1), at(`3 e3 item b1:0/2 b3:1/1 b4:3/3`, first+2))
	})

	if err := w.fill(); err != nil {
		t.Fatal(err)
	}
	left := w.read(`select id from table_copy_open where kind = 'comment' and why = 'to_build' and detail = 'revision' order by id`)
	if earlier := w.read(`select s.comment_id::text from comment_block_state s join comments c on c.id = s.comment_id
		where s.revision > 1 or s.body_sha256 <> text_edition_sum(c.body) order by 1`); !slices.Equal(left, earlier) {
		t.Errorf("the fill leaves the comments %q to the job, want those with a second edition or an index that is behind, %q", left, earlier)
	}
	check := func(when string) {
		for _, filled := range cases {
			if got := w.editions(filled.kind, filled.id); !slices.Equal(got, filled.want) {
				t.Errorf("%s %s: the editions are\n\t%s\nwant\n\t%s", filled.what, when, strings.Join(got, "\n\t"), strings.Join(filled.want, "\n\t"))
			}
		}
	}
	w.again()
	check("after the first build")
	before := w.read(`select t::text from (select e.*, e.ctid from text_editions e) t order by 1`)
	if err := w.fill(); err != nil {
		t.Fatal(err)
	}
	if after := w.read(`select t::text from (select e.*, e.ctid from text_editions e) t order by 1`); !slices.Equal(before, after) {
		t.Errorf("a second fill changed the rows from\n\t%s\nto\n\t%s", strings.Join(before, "\n\t"), strings.Join(after, "\n\t"))
	}
	for _, filled := range cases {
		if filled.kind == "comment" && len(filled.want) > 0 {
			w.exec(`insert into table_copy_open (copy, kind, id, why, detail) values ('text_editions', 'comment', $1, 'to_build', 'revision') on conflict do nothing`, filled.id)
		}
	}
	w.again()
	check("after a second build")
}

// TestTextEditionsOfACutEvent: a part that changed twice no longer has the time of its first change,
// and the event that had it is cut. The follow wrote the time and the job finds none, and neither is a
// difference.
func TestTextEditionsOfACutEvent(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	var id string
	w.save(func(s *editionsSave) { id = s.post("A"); s.index(id) })
	for _, body := range []string{"B and more words", "C and more words"} {
		w.save(func(s *editionsSave) { s.reword(id, body); s.index(id) })
	}
	w.exec(`update events set payload = jsonb_set(payload, '{body}', to_jsonb(left(payload ->> 'body', 5)))`)
	first, last := `1 e1 here b1:1/1="A" until bob @1`, `3 e3 item b1:1/3="C and more words" @3`
	w.expect("the follow", "comment", id, first, `2 e2 here b1:1/2="B and more words" until bob @2`, last)
	if counts := w.requireEqual("after the follow"); counts["times_unknown"] != 1 {
		t.Errorf("the comparison counted %v, want one edition whose time the old tables do not have", counts)
	}
	w.exec(`delete from text_editions`)
	if err := w.fill(); err != nil {
		t.Fatal(err)
	}
	w.again()
	w.expect("the job", "comment", id, first, `2 e2 here b1:1/2="B and more words" until bob`, last)
	w.requireEqual("after the job")
}

// TestTextEditionsOfALongComment: the fill, which holds the owner, leaves a comment with two editions to
// Again. Again builds it before it asks for the owner. Where the owner is busy it does not build it a
// second time with the owner held, and where the comment changed meanwhile it leaves it for later.
func TestTextEditionsOfALongComment(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	words := 1<<20/len(longWord) + 1
	long, short := strings.Repeat(longWord+" ", words)+"end", strings.Repeat("é… ", words)+"end"
	var id, other string
	w.before(func() {
		w.save(func(s *editionsSave) { id = s.post(long); s.index(id) })
		w.save(func(s *editionsSave) { s.reword(id, "B"); s.index(id) })
		w.save(func(s *editionsSave) { other = s.post("other"); s.index(other) })
	})
	if err := w.fill(); err != nil {
		t.Fatal(err)
	}
	w.expect("after the fill", "comment", id, "to_build revision")

	item := store.OpenTableCopyItem{Kind: "comment", ID: id, Why: store.TableCopyToBuild, Detail: "revision"}
	hasty := &TextEditions{hold: time.Millisecond}
	if err := w.step(func(tx pgx.Tx) error { _, err := hasty.Again(t.Context(), tx, item); return err }); err == nil {
		t.Error("a comment that takes longer than its owner may be held is written")
	}
	w.expect("after a write that took too long", "comment", id, "to_build revision")

	copied := &TextEditions{}
	for _, step := range []struct {
		during, text, body string
		want               []string
	}{
		{"a save of the comment", id, "C", []string{"to_build revision"}},
		{"a save of another text", other, "other words", []string{
			fmt.Sprintf(`1 e1 here b1:1/1=%q until bob @1`, short), `2 e2 here b1:1/2="B" until bob @2`, `3 e3 item b1:1/3="C" @4`,
		}},
	} {
		asked := make(chan struct{})
		var background sync.WaitGroup
		calls, ahead := 0, []*builtComment(nil)
		w.save(func(s *editionsSave) {
			if err := storetest.LetSitIdle(t.Context(), s.tx); err != nil {
				t.Fatal(err)
			}
			background.Go(func() {
				if err := w.database.Pool.InBackground(t.Context(), store.BackgroundStep{
					Name: "table-copies", Hold: -1,
					Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
						calls, ahead = calls+1, append(ahead, copied.ahead)
						_, err := copied.Again(ctx, tx, item)
						if calls == 1 {
							close(asked)
						}
						return err
					},
					Work: func(context.Context, pgx.Tx) error { return nil },
				}); err != nil {
					t.Error(err)
				}
			})
			testwait.Receive(t, "the first try during "+step.during, asked)
			s.reword(step.text, step.body)
			s.index(step.text)
		})
		background.Wait()
		if calls < 2 || ahead[0] != nil || ahead[1] == nil {
			t.Errorf("%s: %d tries began with %v built, want the second one to begin with what the first one built", step.during, calls, ahead)
		}
		w.expect("after "+step.during, "comment", id, step.want...)
	}
	w.requireEqual("at the end")
}

// TestTheJobOfTextEditionsHoldsAnOwnerUntilOneDeadline reads how long a statement may still take when it
// writes text_editions, after another one under the same lock took its time.
func TestTheJobOfTextEditionsHoldsAnOwnerUntilOneDeadline(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	var comment string
	var ask *model.Ask
	w.save(func(s *editionsSave) { comment = s.post("A"); s.index(comment); ask = s.open("Q", "a") })
	w.exec(`create sequence delete_left`)
	w.exec(`create sequence insert_left`)
	w.exec(`create function take_time() returns trigger language plpgsql as $$
		begin
			perform setval(lower(tg_op) || '_left', ceil(1000 * extract(epoch from current_setting('statement_timeout')::interval))::bigint);
			perform pg_sleep(0.1);
			return null;
		end $$`)
	w.exec(`create trigger take_time after insert or delete on text_editions for each row execute function take_time()`)
	w.exec(`create or replace function text_edition_sum(words text) returns text language plpgsql immutable as $$
		begin perform pg_sleep(0.1); return encode(sha256(convert_to(words, 'UTF8')), 'hex'); end $$`)
	const hold, took = time.Minute, 100 * time.Millisecond
	for kind, of := range map[ItemKind]struct {
		id     string
		before map[string]time.Duration
	}{
		ItemComment: {comment, map[string]time.Duration{"delete": took, "insert": 2 * took}},
		ItemAsk:     {ask.ID, map[string]time.Duration{"delete": 0, "insert": took}},
	} {
		w.exec(`insert into table_copy_open (copy, kind, id, why, detail) values ('text_editions', $1, $2, 'to_build', '')`, string(kind), of.id)
		if err := w.step(func(tx pgx.Tx) error {
			_, err := (&TextEditions{hold: hold}).Again(t.Context(), tx, store.OpenTableCopyItem{Kind: string(kind), ID: of.id, Why: store.TableCopyToBuild})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		for write, before := range of.before {
			left, err := strconv.Atoi(w.read(`select last_value::text from ` + write + `_left`)[0])
			if err != nil {
				t.Fatal(err)
			}
			if most := hold - before; time.Duration(left)*time.Millisecond > most {
				t.Errorf("%s: the %s may take %d ms, want at most %s of %s", kind, write, left, most, hold)
			}
		}
	}
}

// TestTextEditionsOfACommentThatChangesDuringItsBuild has each way in which a comment can change between
// its build and the lock of its owner. Again then writes nothing and leaves the mark for the next round.
func TestTextEditionsOfACommentThatChangesDuringItsBuild(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	w.exec(`insert into issues (key, project_key, number, title, created_by, rank) values ('EDN-2', 'EDN', 2, 'Another one', '{"kind":"user","id":"alice"}', 'V')`)
	for _, change := range []struct {
		what string
		make func(s *editionsSave, id string)
	}{
		{"nothing", nil},
		{"an edit", func(s *editionsSave, id string) { s.reword(id, "D"); s.index(id) }},
		{"an edit that no index has read yet", func(s *editionsSave, id string) { s.reword(id, "D") }},
		{"a delete", func(s *editionsSave, id string) { s.remove(id) }},
		{"a move to another issue", func(s *editionsSave, id string) {
			s.exec(`update comments set issue_key = 'EDN-2' where id = $1`, id)
		}},
		{"another index of the same words", func(s *editionsSave, id string) {
			s.exec(`update comment_block_state set revision = revision + 1 where comment_id = $1`, id)
			s.exec(`update comment_blocks set type = 'text', changed_revision = changed_revision + 1 where comment_id = $1`, id)
		}},
		{"a text of a part that comes late", func(s *editionsSave, id string) {
			s.exec(`insert into comment_block_texts (comment_id, block_id, revision, text) values ($1, 'b1', 1, 'A')`, id)
		}},
	} {
		var id string
		w.before(func() {
			w.save(func(s *editionsSave) { id = s.post("A"); s.index(id) })
			w.save(func(s *editionsSave) { s.reword(id, "B"); s.index(id) })
			w.exec(`delete from comment_block_texts where comment_id = $1 and revision = 1`, id)
		})
		item := store.OpenTableCopyItem{Kind: "comment", ID: id, Why: store.TableCopyToBuild, Detail: "revision"}
		w.exec(`insert into table_copy_open (copy, kind, id, why, detail) values ('text_editions', $1, $2, $3, $4)`, item.Kind, item.ID, item.Why, item.Detail)
		if err := w.step(func(tx pgx.Tx) error {
			copied := &TextEditions{}
			built, err := copied.commentAhead(t.Context(), tx, id)
			if err != nil {
				return err
			}
			if change.make != nil {
				w.save(func(s *editionsSave) { change.make(s, id) })
			}
			_, err = copied.againHeld(t.Context(), tx, item, built)
			return err
		}); err != nil {
			t.Errorf("%s during the build: %v", change.what, err)
		}
		got := w.editions("comment", id)
		if left := len(got) == 1 && strings.HasPrefix(got[0], "to_build "); left != (change.make != nil) {
			t.Errorf("%s during the build leaves\n\t%s", change.what, strings.Join(got, "\n\t"))
		}
	}
}

type txWithAPause struct {
	pgx.Tx
	after int
	then  func()
}

func (p *txWithAPause) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	then := p.then
	if then == nil {
		return p.Tx.SendBatch(ctx, batch)
	}
	p.then = nil
	queries := batch.QueuedQueries
	if err := p.Tx.SendBatch(ctx, &pgx.Batch{QueuedQueries: queries[:p.after]}).Close(); err != nil {
		panic(err)
	}
	then()
	return p.Tx.SendBatch(ctx, &pgx.Batch{QueuedQueries: queries[p.after:]})
}

// TestTextEditionsOfACommentThatChangesWhileItIsRead has an edit after each statement that reads a
// comment for its build. Each statement sees what stands when it begins, so the build would mix two
// editions.
func TestTextEditionsOfACommentThatChangesWhileItIsRead(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	for after := 1; after < 6; after++ {
		var id string
		w.before(func() {
			w.save(func(s *editionsSave) { id = s.post("A"); s.index(id) })
			w.save(func(s *editionsSave) { s.reword(id, "B"); s.index(id) })
		})
		item := store.OpenTableCopyItem{Kind: "comment", ID: id, Why: store.TableCopyToBuild, Detail: "revision"}
		w.exec(`insert into table_copy_open (copy, kind, id, why, detail) values ('text_editions', $1, $2, $3, $4)`, item.Kind, item.ID, item.Why, item.Detail)
		if err := w.step(func(tx pgx.Tx) error {
			_, err := (&TextEditions{}).Again(t.Context(), &txWithAPause{Tx: tx, after: after, then: func() {
				w.save(func(s *editionsSave) { s.reword(id, "B\n\nnew"); s.index(id) })
			}}, item)
			return err
		}); err != nil {
			t.Errorf("an edit after statement %d: %v", after, err)
		}
		w.expect(fmt.Sprintf("an edit after statement %d", after), "comment", id, "to_build revision")
	}
	w.again()
	w.requireEqual("after the next try")
}

// TestTextEditionsBuildIsNeverSilentForLong builds a comment for longer than the server lets a session
// be silent within a transaction.
func TestTextEditionsBuildIsNeverSilentForLong(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	var id string
	w.save(func(s *editionsSave) { id = s.post("A"); s.index(id) })
	for edit := range 12 {
		w.save(func(s *editionsSave) { s.reword(id, "A"+strings.Repeat("B", edit)); s.index(id) })
	}
	build := func(silent time.Duration) error {
		return w.step(func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local idle_in_transaction_session_timeout = '1s'`); err != nil {
				return err
			}
			awake := keepAwake(t.Context(), tx, silent)
			_, err := buildCommentEditions(t.Context(), tx, id, func() error {
				testwait.Pause(40 * time.Millisecond)
				return awake()
			})
			return err
		})
	}
	if err := build(40 * time.Millisecond); err != nil {
		t.Errorf("a build that says something now and then: %v", err)
	}
	if err := build(time.Hour); err == nil {
		t.Error("the server lets a silent build go on, so this test shows nothing")
	}
}

// TestTextEditionsOfATextThatDiffers: a save of a text that the comparison found wrong loses no row and
// keeps the mark, and the job leaves the text alone until a person has it built again.
func TestTextEditionsOfATextThatDiffers(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	ids := map[string]string{}
	for _, name := range []string{"saved", "left to the job"} {
		w.save(func(s *editionsSave) { ids[name] = s.post("A\n\nB"); s.index(ids[name]) })
		w.save(func(s *editionsSave) { s.reword(ids[name], "A\n\nC"); s.index(ids[name]) })
	}
	w.exec(`update text_editions set part_from[2] = part_from[2] - 1 where number = 1`)
	w.compare()
	rows := func(id string) []string {
		return w.read(`select t::text from (select place, number, part_from, part_to, words from text_editions where comment_id = $1 and number < 2 order by place) t`, id)
	}
	wrong := map[string][]string{}
	for name, id := range ids {
		if wrong[name] = rows(id); len(wrong[name]) != 1 {
			t.Fatalf("%s: the wrong edition is %q", name, wrong[name])
		}
	}

	w.save(func(s *editionsSave) { s.reword(ids["saved"], "A\n\nD"); s.index(ids["saved"]) })
	w.save(func(s *editionsSave) {
		s.reword(ids["left to the job"], "E")
		s.reword(ids["left to the job"], "A\n\nF")
		s.index(ids["left to the job"])
	})
	w.again()
	for name, id := range ids {
		if after := rows(id); !slices.Equal(after, wrong[name]) {
			t.Errorf("%s: a save and the job changed the wrong edition from %q to %q", name, wrong[name], after)
		}
		if marks := w.read(`select why || ' ' || detail from table_copy_open where id = $1`, id); !slices.Equal(marks, []string{"differs part_from"}) {
			t.Errorf("%s: the marks are %q after a save", name, marks)
		}
	}

	for _, id := range ids {
		w.exec(`update table_copy_open set why = 'to_build', detail = '' where id = $1`, id)
	}
	w.again()
	w.requireEqual("after a person had both built again")
}
