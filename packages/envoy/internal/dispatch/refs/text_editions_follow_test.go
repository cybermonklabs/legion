package refs

import (
	"crypto/sha512"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestTextEditionsFollowAComment has each state of a comment that text_editions_follow_comment tells
// apart.
func TestTextEditionsFollowAComment(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	var id string
	created := func(body string) int {
		w.save(func(s *editionsSave) { id = s.post(body); s.index(id) })
		return w.saves
	}
	edit := func(body string) {
		w.save(func(s *editionsSave) { s.reword(id, body); s.index(id) })
	}
	at := func(line string, seconds ...any) string {
		for _, second := range seconds {
			line = strings.Replace(line, "#", strconv.Itoa(second.(int)), 1)
		}
		return line
	}

	first := created("A\n\nB 🙂 b\n")
	one := at(`1 e1 item b1:1/1="A" b2:1/1="B 🙂 b" @#`, first)
	w.expect("the first index", "comment", id, one)

	w.save(func(s *editionsSave) { s.reword(id, "A\n\nC") })
	if stands := w.read(`select concat_ws(' ', e.number, e.words_in, o.why) from text_editions e left join table_copy_open o on o.id = e.comment_id::text where e.comment_id = $1`, id); !slices.Equal(stands, []string{"1 item"}) {
		t.Errorf("an edit before its index leaves %q, want the one row as it was", stands)
	}
	w.save(func(s *editionsSave) { s.index(id) })
	w.expect("the index of the edit", "comment", id,
		at(`1 e1 here b1:1/1="A" b2:1/1="B 🙂 b" until bob @#`, first), at(`2 e2 item b1:1/1="A" b2:1/2="C" @#`, first+2))

	first = created("Sum  \r\n\r\n<details>\r\n\r\nA 🙂 \r\nb \t\r\n\r\n</details>\t")
	w.expect("parts that end in white space", "comment", id,
		at(`1 e1 item b1:1/1:text="Sum  " b2:1/1:text="<details>" b3:1/1:text="A 🙂 \r\nb \t" b4:1/1:text="</details>\t" @#`, first))

	first = created("A\n\nB")
	edit("A\n\nB")
	w.expect("an edit that changes nothing", "comment", id, `1 - next "A\n\nB" until bob`, at(`2 e1 item b1:1/1="A" b2:1/1="B" @#`, first))
	edit("A")
	edit("A  ")
	w.expect("an edit of white space alone, after one that removed a part", "comment", id,
		`1 - next "A\n\nB" until bob`, at(`2 e1 here b1:1/1="A" b2:1/1="B" until bob @#`, first),
		at(`3 e2 here b1:1/1="A" until bob @#`, first+2), at(`4 e3 item b1:1/1="A" @#`, first+3))

	w.save(func(s *editionsSave) { id = s.post("A") })
	w.save(func(s *editionsSave) { s.reword(id, "B") })
	w.save(func(s *editionsSave) { s.reword(id, "B") })
	w.save(func(s *editionsSave) { s.reword(id, "C") })
	w.expect("a comment that no index has read", "comment", id)
	w.save(func(s *editionsSave) { s.index(id) })
	w.expect("edits before the first index", "comment", id,
		`1 - here "A" until bob`, `2 - next "B" until bob`, `3 - here "B" until bob`, at(`4 e1 item b1:0/1="C" @#`, w.saves))

	first = created("A")
	w.save(func(s *editionsSave) { s.reword(id, "B") })
	w.save(func(s *editionsSave) { s.reword(id, "C"); s.index(id) })
	w.expect("two edits under one index", "comment", id,
		at(`1 e1 here b1:1/1="A" until bob @#`, first), `2 - here "B" until bob`, at(`3 e2 item b1:1/2="C" @#`, first+2))

	first = created("A")
	w.save(func(s *editionsSave) { s.reword(id, "B") })
	w.save(func(s *editionsSave) { s.reword(id, "A"); s.index(id) })
	w.expect("an edit there and back under one index", "comment", id,
		`1 - here "A" until bob`, `2 - here "B" until bob`, at(`3 e1 item b1:1/1="A" @#`, first))

	first = created("A\n\nB")
	w.save(func(s *editionsSave) {
		s.exec(`update comment_block_state set revision = 2, next_block = 4 where comment_id = $1`, id)
		s.exec(`update comment_blocks set type = 'text' where comment_id = $1 and block_id = 'b1'`, id)
	})
	w.expect("another reading of the same words", "comment", id,
		at(`1 e1 next b1:1/1="A" b2:1/1="B" @#`, first), at(`2 e2 item b1:1/1:text="A" b2:1/1="B" @#`, first))
	w.exec(`update comment_block_state set next_block = 9 where comment_id = $1`, id)
	w.expect("another next part alone", "comment", id,
		at(`1 e1 next b1:1/1="A" b2:1/1="B" @#`, first), at(`2 e2 item b1:1/1:text="A" b2:1/1="B" @#`, first))
	if next := w.read(`select next_part::text from text_editions where comment_id = $1 and words_in = 'item'`, id); next[0] != "9" {
		t.Errorf("the next part is %s, want 9", next)
	}

	first = created("A")
	w.save(func(s *editionsSave) { s.reword(id, "B"); s.index(id); s.reword(id, "C"); s.index(id) })
	w.expect("two editions in one commit, whose first row stays as it was beside the new words", "comment", id, at(`1 e1 item b1:1/1="C" @#`, first), "to_build revision")

	w.before(func() { created("A"); edit("B") })
	edit("C")
	w.expect("the third edition of a comment without a row", "comment", id, "to_build revision")

	first = created("x\ny")
	edit("x\r\ny")
	w.expect("a part whose stored text is shorter than its words", "comment", id, at(`1 e1 item b1:1/1="x\r\n" @#`, first), "to_build text_sha256")
	first = created("x\r\ny\r\n\r\nz")
	edit("x\ny\n\nz")
	w.expect("a part whose stored text is longer than its words", "comment", id,
		at(`1 e1 here b1:1/1="x\r\ny" b2:1/1="z" until bob @#`, first), at(`2 e2 item b1:1/1="x\ny" b2:1/1="z" @#`, first+1))

	first = created("A\n\nB")
	w.save(func(s *editionsSave) { s.remove(id) })
	w.expect("a deleted comment", "comment", id, at(`1 e1 here b1:1/1="A" b2:1/1="B" until bob @#`, first), at(`2 e2 item @#`, first+1))
	w.exec(`delete from comments where id = $1`, id)
	w.expect("a comment that is gone", "comment", id)

	first = created("  " + longWord + "\n\n- " + longWord + "x\n- b\n\n" + longWord + "y" + strings.Repeat("\n", 9000))
	w.expect("parts longer than a piece of the body", "comment", id,
		at(`1 e1 item b1:1/1="  é…" b2:1/1:bullet_list="- é…x\n- b" b3:1/1="é…y" @#`, first))
}

// TestTextEditionsFollowAQuestion has each state of a question that text_editions_follow_ask tells apart,
// and the edits whose edition no text of a part shows.
func TestTextEditionsFollowAQuestion(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	var ask *model.Ask
	save := func(write func(s *editionsSave)) int { w.save(write); return w.saves }

	save(func(s *editionsSave) { ask = s.open("Which?", "a — long", "b") })
	w.expect("a new question", "ask", ask.ID, `1 e1 item b1:1/1 b2:1/1 b3:1/1 @1`)
	save(func(s *editionsSave) { s.rewordAsk(ask, "Which?", "b", "a — long") })
	save(func(s *editionsSave) { s.rewordAsk(ask, "Which?", "b") })
	save(func(s *editionsSave) { s.rewordAsk(ask, "Which?", "b", "a — long") })
	save(func(s *editionsSave) { s.answer(ask, "bob", "yes", "b") })
	w.expect("another order of the options, an option that goes and comes back, and an answer", "ask", ask.ID,
		`1 e1 event ask.opened b1:1/1 b2:1/1 b3:1/1 @1`,
		`2 e2 event ask.edited b1:1/1 b3:1/1 b2:1/1 @2`,
		`3 e3 event ask.edited b1:1/1 b3:1/1 @3`,
		`4 e4 event ask.edited b1:1/1 b3:1/1 b2:1/4 @4`,
		`5 e5 item b1:1/1 b3:1/1 b2:1/4 b4:5/5 @5`)
	save(func(s *editionsSave) {
		s.event("ask.resolved", model.NewAskEventPayload(*ask, model.ReferenceChanges{}, ""))
	})
	save(func(s *editionsSave) { s.answer(ask, "carol", "yes", "b") })
	w.expect("the same answer from another person, after an event that made no edition", "ask", ask.ID,
		`1 e1 event ask.opened b1:1/1 b2:1/1 b3:1/1 @1`,
		`2 e2 event ask.edited b1:1/1 b3:1/1 b2:1/1 @2`,
		`3 e3 event ask.edited b1:1/1 b3:1/1 @3`,
		`4 e4 event ask.edited b1:1/1 b3:1/1 b2:1/4 @4`,
		`5 e5 event ask.answered b1:1/1 b3:1/1 b2:1/4 b4:5/5 by bob @5`,
		`6 e6 item b1:1/1 b3:1/1 b2:1/4 b5:6/6 @7`)

	first := save(func(s *editionsSave) { ask = s.open("Approve version 1?", "yes", "yes") })
	save(func(s *editionsSave) {
		s.rewordAsk(ask, "Approve version 2?", "yes", "yes")
		s.answer(ask, "bob", "", "yes")
	})
	w.expect("a renewed and an answered request in one commit", "ask", ask.ID,
		`1 e1 event ask.opened b1:1/1 b2:1/1 b3:1/1 @`+strconv.Itoa(first),
		`2 e2 event ask.edited b1:1/2 b2:1/1 b3:1/1 @`+strconv.Itoa(first+1),
		`3 e3 item b1:1/2 b2:1/1 b3:1/1 b4:3/3 @`+strconv.Itoa(first+1))

	w.before(func() {
		first = save(func(s *editionsSave) { ask = s.open("Q", "a") })
		save(func(s *editionsSave) { s.rewordAsk(ask, "Q2", "a") })
		save(func(s *editionsSave) { s.rewordAsk(ask, "Q3", "a") })
	})
	w.exec(`update events set payload = jsonb_set(payload, '{question}', '"other"') where payload ->> 'question' = 'Q2'`)
	w.expect("a question from before the triggers", "ask", ask.ID)
	w.save(func(s *editionsSave) { s.rewordAsk(ask, "Q", "a") })
	w.save(func(s *editionsSave) {
		s.exec(`delete from events where type = 'ask.edited' and payload ->> 'id' = $1 and id = (select max(id) from events)`, ask.ID)
	})
	save(func(s *editionsSave) { s.rewordAsk(ask, "Q5", "a") })
	w.expect("an edition without an event, and one that only an earlier event has", "ask", ask.ID,
		`1 e1 event ask.opened b1:1/1 b2:1/1 @`+strconv.Itoa(first),
		`2 e2 here b1:1/2="Q2" b2:1/1="a"`,
		`3 e3 event ask.edited b1:1/3 b2:1/1 @`+strconv.Itoa(first+2),
		`4 e4 event ask.opened b1:1/4 b2:1/1 @`+strconv.Itoa(first+3),
		`5 e5 item b1:1/5 b2:1/1 @`+strconv.Itoa(first+5))

	w.exec(`update ask_block_state set revision = 4, next_block = 7 where ask_id = $1`, ask.ID)
	w.exec(`delete from ask_block_texts where ask_id = $1 and revision = 5`, ask.ID)
	w.expect("a question whose newest row is ahead of its state", "ask", ask.ID,
		`1 e1 event ask.opened b1:1/1 b2:1/1 @`+strconv.Itoa(first),
		`2 e2 here b1:1/2="Q2" b2:1/1="a"`,
		`3 e3 event ask.edited b1:1/3 b2:1/1 @`+strconv.Itoa(first+2),
		`4 e4 item b1:1/4 b2:1/1 @`+strconv.Itoa(first+5))
	w.exec(`delete from asks where id = $1`, ask.ID)
	w.expect("a question that is gone", "ask", ask.ID)
}

// TestAnErrorOfTextEditionsRefusesNoSave makes the table refuse the second edition of a text.
func TestAnErrorOfTextEditionsRefusesNoSave(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	var comment string
	var ask *model.Ask
	w.save(func(s *editionsSave) { comment = s.post("secret words"); s.index(comment) })
	w.save(func(s *editionsSave) { ask = s.open("secret question", "a") })
	w.exec(`alter table text_editions add constraint refuses_two check (number is distinct from 2)`)
	w.save(func(s *editionsSave) { s.reword(comment, "other secret words"); s.index(comment) })
	w.save(func(s *editionsSave) { s.rewordAsk(ask, "other secret question", "a") })
	w.expect("an edit that the table refuses", "comment", comment, `1 e1 item b1:1/1="other secret" @1`, "failed 23514 refuses_two")
	w.expect("an edit that the table refuses", "ask", ask.ID, `1 e1 item b1:1/1 b2:1/1 @2`, "failed 23514 refuses_two")
	w.exec(`alter table text_editions drop constraint refuses_two`)
	w.again()
	w.expect("the edit done again", "comment", comment, `1 e1 here b1:1/1="secret words" until bob @1`, `2 e2 item b1:1/2="other secret words" @3`)
	w.expect("the edit done again", "ask", ask.ID, `1 e1 event ask.opened b1:1/1 b2:1/1 @2`, `2 e2 item b1:1/2 b2:1/1 @4`)
}

// TestTheFollowOfTextEditionsReadsNoWholeTable: a connection keeps the plans that it made while the tables
// were empty. With one that reads a whole table for each part, a save would hold the lock of its issue
// longer with each row that any text adds.
func TestTheFollowOfTextEditionsReadsNoWholeTable(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	w.exec(`vacuum analyze comments, asks, events, comment_blocks, comment_block_state, comment_block_texts, ask_blocks, ask_block_state, ask_block_texts, post_body_history, text_editions, table_copy_open`)
	var posted, edited, removed string
	var asked, reworded *model.Ask
	w.save(func(s *editionsSave) {
		edited, removed = s.post("A\n\nB"), s.post("A")
		s.index(edited)
		s.index(removed)
	})
	w.save(func(s *editionsSave) { reworded = s.open("Q", "a", "b") })
	w.save(func(s *editionsSave) { s.reword(edited, "A"); s.index(edited) })
	w.before(func() {
		w.save(func(s *editionsSave) { posted = s.post("A\n\nB"); s.index(posted) })
		w.save(func(s *editionsSave) { asked = s.open("Q", "a", "b") })
		w.save(func(s *editionsSave) { s.reword(edited, "C\n\nB"); s.index(edited); s.remove(removed) })
		w.save(func(s *editionsSave) { s.rewordAsk(reworded, "Q2", "b", "c") })
	})
	if err := pgx.BeginFunc(t.Context(), w.database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local plan_cache_mode = force_generic_plan`); err != nil {
			return err
		}
		whole := func() (tables map[string]int) {
			if err := tx.QueryRow(t.Context(), `select coalesce(json_object_agg(relname, seq_scan) filter (where seq_scan > 0), '{}') from pg_stat_xact_user_tables`).Scan(&tables); err != nil {
				t.Fatal(err)
			}
			return tables
		}
		follow := func(kind, id string) (outcome string, read map[string]int) {
			before := whole()
			if err := tx.QueryRow(t.Context(), `select text_editions_follow($1, $2::uuid)`, kind, id).Scan(&outcome); err != nil {
				t.Fatal(err)
			}
			read = whole()
			maps.DeleteFunc(read, func(table string, scans int) bool { return before[table] == scans })
			return outcome, read
		}
		for _, text := range []struct{ what, kind, id string }{
			{"a new comment", "comment", posted}, {"an edit of a comment", "comment", edited}, {"a deleted comment", "comment", removed},
			{"a new question", "ask", asked.ID}, {"an edit of a question", "ask", reworded.ID},
		} {
			if outcome, read := follow(text.kind, text.id); outcome != "right" || len(read) > 0 {
				t.Errorf("%s: the follow says %q and read these tables whole: %v", text.what, outcome, read)
			}
		}
		control, err := tx.Begin(t.Context())
		if err != nil {
			return err
		}
		for _, statement := range []string{
			`alter function text_editions_follow(text, uuid) reset enable_seqscan`, `discard plans`, `delete from text_editions where part_ids = '{b1,b2}'`,
		} {
			if _, err := control.Exec(t.Context(), statement); err != nil {
				return err
			}
		}
		if outcome, read := follow("comment", posted); outcome != "right" || read["comment_block_texts"] == 0 {
			t.Errorf("without its setting the follow says %q and reads these tables whole: %v, so this test shows nothing", outcome, read)
		}
		return control.Rollback(t.Context())
	}); err != nil {
		t.Fatal(err)
	}
	w.requireEqual("after the follow")
}

func (w *editionsWorld) followReads(id, relation string) (reads int) {
	w.t.Helper()
	if err := w.step(func(tx pgx.Tx) error {
		const read = `select idx_scan from pg_stat_xact_all_tables where relid = $1::regclass`
		var before int
		if err := tx.QueryRow(w.t.Context(), read, relation).Scan(&before); err != nil {
			return err
		}
		var outcome string
		if err := tx.QueryRow(w.t.Context(), `select text_editions_follow('comment', $1::uuid)`, id).Scan(&outcome); err != nil || outcome != "right" {
			return fmt.Errorf("the follow says %q: %w", outcome, err)
		}
		if err := tx.QueryRow(w.t.Context(), read, relation).Scan(&reads); err != nil {
			return err
		}
		reads -= before
		return nil
	}); err != nil {
		w.t.Fatal(err)
	}
	return reads
}

// TestTextEditionsReadsItsEditionsOnceForAllPartsThatComeBack: the edition in which a part was made stands
// in an earlier edition when the part comes back. With a search for each such part, the commit would take
// longer with each edition and with each part. The counters of a transaction still hold what earlier ones of
// its connection read, so followReads takes the difference.
func TestTextEditionsReadsItsEditionsOnceForAllPartsThatComeBack(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	reads := map[int]int{}
	for _, parts := range []int{3, 30} {
		var id string
		w.save(func(s *editionsSave) { id = s.post("A") })
		w.save(func(s *editionsSave) { s.reword(id, manyParts("A", parts)); s.index(id) })
		w.save(func(s *editionsSave) { s.reword(id, "A"); s.index(id) })
		w.before(func() {
			w.save(func(s *editionsSave) { s.reword(id, manyParts("A", parts)); s.index(id) })
		})
		reads[parts] = w.followReads(id, "text_editions")
		if made := w.read(`select part_made::text from text_editions where comment_id = $1 and words_in = 'item'`, id); made[0] != "{0"+strings.Repeat(",0", parts)+"}" {
			t.Errorf("%d parts came back with %s as the editions in which they were made, want those of the first edition", parts, made)
		}
	}
	if reads[3] != reads[30] {
		t.Errorf("the follow read text_editions %d times for 3 parts that came back and %d times for 30", reads[3], reads[30])
	}
	w.requireEqual("at the end")
}

// TestTextEditionsReadsTheWordsOfACommentInPieces: a long comment stands in a table beside comments, and
// each look at its words fetches all of them from there. One look for each part that ends in white space
// would make the commit of a comment of 1 MB take seconds.
func TestTextEditionsReadsTheWordsOfACommentInPieces(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	words := w.read(`select reltoastrelid::regclass::text from pg_class where oid = 'comments'::regclass`)[0]
	const parts = 30
	reads := map[string]int{}
	for _, end := range []string{".", "\t"} {
		var body strings.Builder
		for part := range parts {
			fmt.Fprintf(&body, "<div>%x</b>%s\n\n", sha512.Sum512([]byte(strconv.Itoa(part))), end)
		}
		var id string
		w.before(func() {
			w.save(func(s *editionsSave) { id = s.post(body.String()); s.index(id) })
		})
		reads[end] = w.followReads(id, words)
		if ends := w.read(`select count(*)::text from comment_block_texts where comment_id = $1 and right(text, 1) = $2`, id, end); ends[0] != strconv.Itoa(parts) {
			t.Errorf("%s parts end in %q, want %d", ends, end, parts)
		}
	}
	if reads["."] == 0 || reads["."] != reads["\t"] {
		t.Errorf("the follow fetched the words %d times, and %d times where each part ends in white space", reads["."], reads["\t"])
	}
	w.requireEqual("at the end")
}

// TestTextEditionsLeavesACommentOfVeryManyPartsToTheJob: a save holds the lock of its issue while the
// commit finds the place of each part, and the fill holds it too.
func TestTextEditionsLeavesACommentOfVeryManyPartsToTheJob(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	for parts, mark := range map[int]string{2000: "", 2001: "to_build parts"} {
		var id string
		post := func(s *editionsSave) { id = s.post(manyParts("A", parts-1)); s.index(id) }
		for what, write := range map[string]func(){
			"a save": func() { w.save(post) },
			"an edit of one part": func() {
				w.save(func(s *editionsSave) { s.reword(id, manyParts("B", parts-1)); s.index(id) })
			},
			"the fill": func() {
				w.before(func() { w.save(post) })
				if _, err := w.fill(); err != nil {
					t.Fatal(err)
				}
			},
		} {
			if what == "an edit of one part" {
				w.save(post)
				w.again()
			}
			write()
			if got := w.marks(id); got != mark {
				t.Errorf("%s with %d parts leaves the mark %q, want %q", what, parts, got, mark)
			}
			w.again()
			w.requireEqual(fmt.Sprintf("after %s with %d parts and the job", what, parts))
		}
	}
}

// TestAChangeOfKeysAloneWritesNoEdition changes the columns that say who may read a text, and the marks
// of owed work.
func TestAChangeOfKeysAloneWritesNoEdition(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	w.owner = store.ArtifactOwner(w.document)
	w.save(func(s *editionsSave) { s.index(s.post("A")); s.open("Q", "a") })
	rows := `select e.xmin::text from text_editions e order by e.ctid`
	before := w.read(rows)
	w.exec(`update comment_block_state set owed_at = now(), windows_owed_at = now(), project_key = null`)
	w.exec(`update ask_block_state set owed_at = now(), windows_owed_at = now(), project_key = null`)
	w.exec(`update comment_block_texts set project_key = null`)
	if after := w.read(rows); len(before) != 2 || !slices.Equal(before, after) {
		t.Errorf("a change of keys and marks wrote the rows %q, which were %q", after, before)
	}
	w.exec(`update artifacts set project_key = 'EDP' where id = $1`, w.document)
	if keys := w.read(`select project_key from text_editions`); !slices.Equal(keys, []string{"EDP", "EDP"}) {
		t.Errorf("after the document moved to EDP the rows have the projects %q", keys)
	}
}

func manyParts(first string, parts int) string {
	var body strings.Builder
	body.WriteString(first + "\n\n")
	for part := range parts {
		fmt.Fprintf(&body, "Part %d\n\n", part)
	}
	return body.String()
}

// TestACommitFollowsEachTextOfTextEditionsOnce counts how often a commit reads a whole text again, for each
// outcome. A save writes a row for each part, so one call for each row would hold the lock of its issue for
// minutes.
func TestACommitFollowsEachTextOfTextEditionsOnce(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	w.exec(`create sequence follows`)
	w.exec(`alter function text_editions_follow(text, uuid) rename to text_editions_follow_counted`)
	w.exec(`create function text_editions_follow(of_kind text, of_id uuid) returns text language plpgsql as $$
		begin perform nextval('follows'); return text_editions_follow_counted(of_kind, of_id); end $$`)
	follows := func(what string, want int, mark string, write func(s *editionsSave) string) {
		t.Helper()
		w.exec(`select setval('follows', 1, false)`)
		var id string
		w.save(func(s *editionsSave) { id = write(s) })
		if got := w.read(`select (nextval('follows') - 1)::text`)[0]; got != strconv.Itoa(want) {
			t.Errorf("%s: the commit followed %s times, want %d", what, got, want)
		}
		if got := w.marks(id); got != mark {
			t.Errorf("%s: the marks are %q, want %q", what, got, mark)
		}
	}
	post := func(body string) func(s *editionsSave) string {
		return func(s *editionsSave) string {
			id := s.post(body)
			s.index(id)
			return id
		}
	}
	follows("a comment that the commit makes right", 1, "", post(manyParts("A", 30)))

	var unknown, refused string
	w.before(func() { w.save(func(s *editionsSave) { unknown = post("A")(s) }) })
	follows("a comment that is left to the job", 1, "to_build revision", func(s *editionsSave) string {
		s.reword(unknown, manyParts("A", 30))
		s.index(unknown)
		return unknown
	})
	w.save(func(s *editionsSave) { refused = post(manyParts("A", 30))(s) })
	w.exec(`alter table text_editions add constraint refused check (cardinality(part_ids) < 40)`)
	follows("a comment that the table refuses", 1, "failed 23514 refused", func(s *editionsSave) string {
		s.reword(refused, manyParts("B", 60))
		s.index(refused)
		return refused
	})
	follows("a comment whose last words no index has read", 1, "to_build revision", func(s *editionsSave) string {
		id := post(manyParts("A", 5))(s)
		s.reword(id, "B")
		return id
	})
	follows("two comments of one commit", 2, "", func(s *editionsSave) string {
		post(manyParts("A", 5))(s)
		return post(manyParts("B", 5))(s)
	})
	follows("a question with two writes in one commit", 1, "", func(s *editionsSave) string {
		ask := s.open("Q", "a", "b")
		s.rewordAsk(ask, "Q2", "a")
		return ask.ID
	})
	follows("a comment that each statement follows at once", 2, "", func(s *editionsSave) string {
		id := post("A")(s)
		s.exec(`set constraints all immediate`)
		s.exec(`insert into post_body_history (comment_id, body, edited_by, edited_at) select id, body, '{"kind":"user","id":"bob"}', $2 from comments where id = $1`, id, s.at)
		return id
	})
}
