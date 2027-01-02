package refs

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
)

type movedPart struct {
	text    string
	recut   bool
	undated bool
	madeAt  time.Time
}

type owedPartText struct {
	ID  string `json:"block_id"`
	Sum string `json:"text_sha256"`
}

func (s *editionsSave) move(body string, earlier []string, parts ...movedPart) string {
	s.w.t.Helper()
	created := s.at.Add(-500 * time.Millisecond)
	var id string
	if err := s.tx.QueryRow(s.w.t.Context(), `insert into comments (issue_key, author, body, created_at, moved) values ('EDN-1', '{"kind":"user","id":"alice"}', $1, $2, true) returning id::text`,
		body, created).Scan(&id); err != nil {
		s.w.t.Fatal(err)
	}
	for _, words := range earlier {
		s.exec(`insert into post_body_history (comment_id, body, edited_by, edited_at) values ($1, $2, '{"kind":"user","id":"alice"}', $3)`, id, words, created)
	}
	s.exec(`insert into comment_block_state (comment_id, revision, next_block, body_sha256) values ($1, 1, $2, $3)
		on conflict (comment_id) do update set revision = excluded.revision, next_block = excluded.next_block, body_sha256 = excluded.body_sha256, owed_at = null`, id, len(parts)+1, itemblocks.BodySHA256(body))
	var owed []owedPartText
	for index, part := range parts {
		text := owedPartText{ID: "b" + strconv.Itoa(index+1), Sum: itemblocks.Hash(part.text)}
		if part.recut {
			text.Sum = itemblocks.Hash("another cut of " + part.text)
		}
		if part.madeAt.IsZero() {
			part.madeAt = created
		}
		owed = append(owed, text)
		madeAt := &part.madeAt
		if part.undated {
			madeAt = nil
		}
		s.exec(`insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at)
			values ($1::uuid, $2, 'comment/' || $1::uuid || '#' || $2, $3, 'paragraph', $4, '', $5, 1, $6)`, id, text.ID, index, text.Sum, madeAt, part.madeAt)
	}
	encoded, err := json.Marshal(owed)
	if err != nil {
		s.w.t.Fatal(err)
	}
	s.exec(`insert into comment_block_texts_owed values ($1, 1, $2, $3)`, id, itemblocks.BodySHA256(body), encoded)
	return id
}

func (s *editionsSave) drain(id string) {
	s.w.t.Helper()
	var body string
	var encoded []byte
	if err := s.tx.QueryRow(s.w.t.Context(), `
		select words.body, o.blocks from comment_block_texts_owed o
		cross join lateral (select c.body from comments c where c.id = o.comment_id union all select h.body from post_body_history h where h.comment_id = o.comment_id) words
		where o.comment_id = $1 and encode(sha256(convert_to(words.body, 'UTF8')), 'hex') = o.body_sha256 limit 1`, id).Scan(&body, &encoded); err != nil {
		s.w.t.Fatal(err)
	}
	var owed []owedPartText
	if err := json.Unmarshal(encoded, &owed); err != nil {
		s.w.t.Fatal(err)
	}
	blocks := itemblocks.Split(body)
	for _, text := range owed {
		if found := slices.IndexFunc(blocks, func(block itemblocks.Block) bool { return block.Hash == text.Sum }); found >= 0 {
			s.exec(`insert into comment_block_texts (comment_id, block_id, revision, text) values ($1, $2, 1, $3)`, id, text.ID, blocks[found].Text)
		}
	}
	s.exec(`delete from comment_block_texts_owed where comment_id = $1`, id)
}

func (w *editionsWorld) rebuilt(what, id string) {
	w.t.Helper()
	before := w.editions("comment", id)
	for index := range len(before) - 1 {
		before[index] = strings.Replace(before[index], `b1:1/1=? b2:1/1="x"`, `b2:1/1="x" b1:1/1=?`, 1)
	}
	w.exec(`insert into table_copy_open (copy, kind, id, why, detail) values ('text_editions', 'comment', $1, 'to_build', 'number')`, id)
	w.again()
	w.expect(what+", built anew", "comment", id, before...)
}

// TestTextEditionsOfACommentThatWasAMessage has the comments that the copy of the messages makes.
// Their parts come before their texts, and a part that the cut of today does not find never gets one.
func TestTextEditionsOfACommentThatWasAMessage(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	const body = "old words\n\nx"
	oldCut := []movedPart{{text: "old words", recut: true}, {text: "x"}}
	var id string
	moved := func(earlier ...string) int {
		w.save(func(s *editionsSave) { id = s.move(body, earlier, oldCut...) })
		return w.saves - 1
	}
	edit := func(words string) int {
		w.save(func(s *editionsSave) { s.reword(id, words); s.index(id) })
		return w.saves
	}
	drain := func() { w.save(func(s *editionsSave) { s.drain(id) }) }
	at := func(line string, second int) string { return line + " @" + strconv.Itoa(second) }

	first := moved("first words\n\nx")
	w.expect("a comment whose texts are to come", "comment", id, "to_build comment_block_texts_owed")
	w.again()
	w.expect("a comment whose texts are still to come, after a round", "comment", id, "to_build comment_block_texts_owed")
	drain()
	w.expect("a comment with a part that gets no text", "comment", id, "to_build text")
	w.again()
	w.expect("edition 1 of a message that was edited before", "comment", id,
		`1 - here "first words\n\nx" until alice`, at(`2 e1 item b1:1/1=? b2:1/1="x"`, first))
	w.rebuilt("edition 1", id)

	built := func() int {
		first := moved()
		drain()
		w.again()
		return first
	}
	first = built()
	second := edit("new words\n\nx")
	e1 := at(`1 e1 here b1:1/1=? b2:1/1="x" until bob`, first)
	w.expect("the part is reworded", "comment", id, e1, at(`2 e2 item b1:1/2="new words" b2:1/1="x"`, second))
	w.rebuilt("the part is reworded", id)
	third := edit("newer words\n\nx")
	w.expect("the part is reworded twice", "comment", id, at(`1 e1 here b2:1/1="x" b1:1/1=? until bob`, first),
		at(`2 e2 here b1:1/2="new words" b2:1/1="x" until bob`, second), at(`3 e3 item b1:1/3="newer words" b2:1/1="x"`, third))
	w.rebuilt("the part is reworded twice", id)

	first = built()
	second = edit("x")
	e1 = at(`1 e1 here b1:1/1=? b2:1/1="x" until bob`, first)
	w.expect("the part is removed", "comment", id, e1, at(`2 e2 item b2:1/1="x"`, second))
	w.rebuilt("the part is removed", id)

	first = built()
	second = edit("new words\n\nx")
	third = edit("x")
	fourth := edit("new words\n\nx")
	if mark := w.marks(id); mark != "to_build part_made" {
		t.Errorf("a part that comes back leaves the mark %q, want to_build part_made", mark)
	}
	w.again()
	w.expect("the part is reworded, goes and comes back", "comment", id, at(`1 e1 here b2:1/1="x" b1:1/1=? until bob`, first),
		at(`2 e2 here b1:1/2="new words" b2:1/1="x" until bob`, second), at(`3 e3 here b2:1/1="x" until bob`, third),
		at(`4 e4 item b1:1/4="new words" b2:1/1="x"`, fourth))
	w.rebuilt("the part is reworded, goes and comes back", id)

	first = built()
	second = edit("- old words\n\nx")
	w.expect("the part gets another type", "comment", id, at(`1 e1 here b1:1/1=? b2:1/1="x" until bob`, first),
		at(`2 e2 item b3:2/2:bullet_list="- old words" b2:1/1="x"`, second))
	w.rebuilt("the part gets another type", id)

	oldCut[0].undated = true
	first = built()
	second = edit("new words\n\nx")
	w.expect("a part without a time is reworded", "comment", id, at(`1 e1 here b1:1/1=? b2:1/1="x" until bob`, first),
		at(`2 e2 item b1:1/2="new words" b2:1/1="x"`, second))
	w.rebuilt("a part without a time is reworded", id)
	edit("newer words\n\nx")
	fourth = edit("newest words\n\nx")
	w.exec(`delete from post_body_history where comment_id = $1 and body like 'newer words%'`, id)
	w.exec(`delete from events where payload ->> 'id' = $1 and payload ->> 'body' like 'newer words%'`, id)
	for _, when := range []string{"once", "twice"} {
		w.exec(`insert into table_copy_open (copy, kind, id, why, detail) values ('text_editions', 'comment', $1, 'to_build', 'number')`, id)
		w.again()
		w.expect("a part without a time, one of whose editions lost its words, built "+when, "comment", id, at(`1 e1 here b2:1/1="x" b1:1/1=? until bob`, first),
			at(`2 e2 here b1:1/2="new words" b2:1/1="x" until bob`, second), at(`3 e3 lost b1:1/3=? b2:1/1=?`, fourth-1), at(`4 e4 item b1:1/4="newest words" b2:1/1="x"`, fourth))
	}
	oldCut[0].undated = false

	first = moved()
	second = edit("new words\n\nx")
	w.expect("an edit before the texts come", "comment", id, "to_build comment_block_texts_owed")
	third = edit("newer words\n\nx")
	drain()
	w.expect("two edits before the texts come", "comment", id, "to_build revision")
	w.again()
	w.expect("two edits before the texts come, built", "comment", id, at(`1 e1 here b2:1/1="x" b1:1/1=? until bob`, first),
		at(`2 e2 here b1:1/2="new words" b2:1/1="x" until bob`, second), at(`3 e3 item b1:1/3="newer words" b2:1/1="x"`, third))

	first = moved()
	second = edit("new words\n\nx\n\ny")
	third = edit("new words\n\nx\n\nz")
	drain()
	w.again()
	w.expect("the first edit adds a part too, and the second one rewords that", "comment", id, at(`1 e1 here b2:1/1="x" b1:1/1=? until bob`, first),
		at(`2 e2 here b1:1/2="new words" b2:1/1="x" b3:2/2="y" until bob`, second), at(`3 e3 item b1:1/2="new words" b2:1/1="x" b3:2/3="z"`, third))

	first = moved()
	w.save(func(s *editionsSave) { s.reword(id, "new words\n\nx") })
	second = edit("newer words\n\nx")
	drain()
	w.again()
	w.expect("two edits of that part alone under one index", "comment", id, `1 - here "old words\n\nx" until bob`,
		at(`2 e1 here b2:1/1="x" b1:1/1=? until bob`, first), at(`3 e2 item b1:1/2="newer words" b2:1/1="x"`, second))

	late := editionsBegan.Add(time.Duration(w.saves) * time.Second).Add(700 * time.Millisecond)
	oldCut[0].madeAt = late
	first = moved("x")
	second = edit("new words\n\nx")
	third = edit("newer words\n\nx")
	drain()
	w.again()
	w.expect("a part that an edit of the message made", "comment", id, `1 - here "x" until alice`,
		at(`2 e1 here b2:1/1="x" b1:1/1=? until bob`, first), at(`3 e2 here b1:1/2="new words" b2:1/1="x" until bob`, second),
		at(`4 e3 item b1:1/3="newer words" b2:1/1="x"`, third))
}

// TestTextEditionsGiveNoNumberToTheWordsOfAMessage has a message that was corrected, whose parts do not fit its words
// any more. An index of the same words then makes edition 2. Edition 1 has the words that the message had last, in
// whichever order the job and the index come, and the words before them are no edition.
func TestTextEditionsGiveNoNumberToTheWordsOfAMessage(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	const buildAgain = `insert into table_copy_open (copy, kind, id, why, detail) values ('text_editions', 'comment', $1, 'to_build', 'number')
		on conflict do nothing`
	for _, order := range []struct {
		name     string
		jobFirst bool
	}{{"the job before the index", true}, {"the index before the job", false}} {
		var id string
		index := func() int {
			w.save(func(s *editionsSave) { s.index(id) })
			return w.saves
		}
		w.save(func(s *editionsSave) {
			id = s.move("old words\n\nx", []string{"first words\n\nx"}, movedPart{text: "old words", recut: true}, movedPart{text: "x"})
		})
		first := w.saves - 1
		w.save(func(s *editionsSave) { s.drain(id) })
		if order.jobFirst {
			w.again()
		}
		second := index()
		w.again()
		before, next := `1 - here "first words\n\nx" until alice`, fmt.Sprintf(`2 e1 next b2:1/1="x" b1:1/1=? @%d`, first)
		followed := next
		if order.jobFirst {
			followed = fmt.Sprintf(`2 e1 next b1:1/1=? b2:1/1="x" @%d`, first)
		}
		w.expect(order.name, "comment", id, before, followed, fmt.Sprintf(`3 e2 item b1:1/2="old words" b2:1/1="x" @%d`, second))
		w.rebuilt(order.name, id)

		w.save(func(s *editionsSave) { s.reword(id, "new words\n\nx"); s.index(id) })
		edited := []string{before, next, fmt.Sprintf(`3 e2 here b1:1/2="old words" b2:1/1="x" until bob @%d`, second),
			fmt.Sprintf(`4 e3 item b1:1/3="new words" b2:1/1="x" @%d`, w.saves)}
		w.expect(order.name+", and an edit", "comment", id, edited...)
		w.rebuilt(order.name+", and an edit", id)

		w.save(func(s *editionsSave) {
			s.exec(`select set_config('dispatch.copy_mirrors', 'on', true)`)
			s.exec(`with e1 as (delete from text_editions where comment_id = $1 and place = 2 returning *)
				update text_editions wrong set number = 1, at = e1.at, part_ids = e1.part_ids, part_types = e1.part_types,
					part_made = e1.part_made, part_changed = e1.part_changed,
					part_from = (select array_agg(place + 2 order by step) from unnest(e1.part_from) with ordinality as part (place, step)),
					part_to = (select array_agg(place + 2 order by step) from unnest(e1.part_to) with ordinality as part (place, step))
				from e1 where wrong.comment_id = e1.comment_id and wrong.place = 1`, id)
			for place := 3; place <= 4; place++ {
				s.exec(`update text_editions set place = place - 1 where comment_id = $1 and place = $2`, id, place)
			}
		})
		w.compare()
		if mark := w.marks(id); mark != "to_build number" {
			t.Errorf("%s: a number for the first words of the message leaves the mark %q, want to_build number", order.name, mark)
		}
		w.again()
		w.expect(order.name+", with a wrong number", "comment", id, edited...)

		w.save(func(s *editionsSave) { s.remove(id) })
		w.exec(buildAgain, id)
		w.again()
		w.expect(order.name+", and a delete", "comment", id, before, fmt.Sprintf(`2 e1 lost @%d`, first), fmt.Sprintf(`3 e2 here until bob @%d`, second),
			fmt.Sprintf(`4 e3 here until bob @%d`, w.saves-2), fmt.Sprintf(`5 e4 item @%d`, w.saves))

		w.save(func(s *editionsSave) {
			id = s.move("old words\n\nx", []string{"first words\n\nx"}, movedPart{text: "old words", recut: true}, movedPart{text: "x"})
		})
		first = w.saves - 1
		w.save(func(s *editionsSave) { s.drain(id) })
		second = index()
		if order.jobFirst {
			w.again()
		}
		w.save(func(s *editionsSave) { s.remove(id) })
		w.exec(buildAgain, id)
		w.again()
		w.expect(order.name+", and a delete without an edit", "comment", id, before, fmt.Sprintf(`2 e1 lost @%d`, first),
			fmt.Sprintf(`3 e2 here until bob @%d`, second), fmt.Sprintf(`4 e3 item @%d`, w.saves))
		w.rebuilt(order.name+", and a delete without an edit", id)

		w.save(func(s *editionsSave) {
			id = s.move("old words\n\nx", nil, movedPart{text: "old words"}, movedPart{text: "x"})
		})
		first = w.saves - 1
		w.save(func(s *editionsSave) { s.drain(id) })
		if order.jobFirst {
			w.again()
		}
		w.save(func(s *editionsSave) { s.reword(id, "new words\n\nx"); s.index(id) })
		w.again()
		w.expect(order.name+", with parts that fit, and an edit", "comment", id,
			fmt.Sprintf(`1 e1 here b1:1/1="old words" b2:1/1="x" until bob @%d`, first), fmt.Sprintf(`2 e2 item b1:1/2="new words" b2:1/1="x" @%d`, w.saves))
		w.rebuilt(order.name+", with parts that fit, and an edit", id)
	}
	w.requireEqual("the comments of two messages")
}

// TestTextEditionsCountsAMovedCommentThatIsNotExact has the two comments of which neither the old tables
// nor the events say everything.
func TestTextEditionsCountsAMovedCommentThatIsNotExact(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	var id string
	edit := func(words string) { w.save(func(s *editionsSave) { s.reword(id, words); s.index(id) }) }
	build := func() (inexact bool) {
		if err := w.step(func(tx pgx.Tx) error {
			built, err := buildCommentEditions(t.Context(), tx, id, func() error { return nil })
			if err == nil {
				inexact = built.inexact
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return inexact
	}
	w.save(func(s *editionsSave) {
		id = s.move("old words\n\nx", nil, movedPart{text: "old words", recut: true}, movedPart{text: "x"})
	})
	edit("new words\n\nx")
	w.save(func(s *editionsSave) { s.drain(id) })
	if build() {
		t.Error("a comment with one edit counts as not exact")
	}
	w.save(func(s *editionsSave) {
		id = s.move("old words\n\nx", nil, movedPart{text: "old words", recut: true}, movedPart{text: "x"})
	})
	w.save(func(s *editionsSave) { s.reword(id, "new words\n\nx") })
	edit("newer words\n\nx")
	w.save(func(s *editionsSave) { s.drain(id) })
	if !build() {
		t.Error("two edits of one part under one index count as exact")
	}
	w.save(func(s *editionsSave) {
		id = s.move("old words\n\nx", nil, movedPart{text: "old words", recut: true, madeAt: s.at.Add(-100 * time.Millisecond)}, movedPart{text: "x"})
	})
	edit("new words\n\nx")
	edit("newer words\n\nx")
	w.exec(`update events set payload = payload || '{"body": "new", "body_truncated": true}' where payload ->> 'id' = $1`, id)
	w.save(func(s *editionsSave) { s.drain(id) })
	if !build() {
		t.Error("a part whose edit has a cut event counts as exact")
	}
	w.exec(`delete from comment_block_texts t where comment_id = $1 and block_id = 'b1'
		and revision < (select max(revision) from comment_block_texts l where l.comment_id = t.comment_id and l.block_id = t.block_id)`, id)
	w.exec(`update comment_block_texts set revision = 9 where comment_id = $1 and block_id = 'b1'`, id)
	if !build() {
		t.Error("a part whose first text is newer than the comment counts as exact")
	}
}
