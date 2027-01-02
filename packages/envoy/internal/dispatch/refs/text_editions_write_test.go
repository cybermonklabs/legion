package refs

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTextEditionsWriter saves comments and questions as this release does, and says what each save leaves.
func TestTextEditionsWriter(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	w.writes = true
	var id string
	w.save(func(s *editionsSave) { id = s.post("A\n\nB"); s.index(id) })
	w.expect("a new comment", "comment", id, `1 e1 item b1:1/1="A" b2:1/1="B" @1`)
	w.save(func(s *editionsSave) { s.reword(id, "B\n\nC 🙂\n\nD") })
	w.save(func(s *editionsSave) { s.reword(id, "A\n\nB") })
	w.requireEqual("after two edits")
	w.save(func(s *editionsSave) { s.reword(id, "A\n\nB") })
	w.save(func(s *editionsSave) { s.reword(id, "") })
	w.requireEqual("after an edit that changes nothing and one that takes all words")
	w.saveOpen(func(s *editionsSave) { s.reword(id, "B\n\nE"); s.index(id) })
	w.saveOpen(func(s *editionsSave) { s.reword(id, "B\n\nF"); s.index(id) })
	w.save(func(s *editionsSave) { s.reword(id, "B\n\nG") })
	w.requireEqual("after an edit of a text whose last two editions were open")
	w.save(func(s *editionsSave) { s.remove(id) })
	w.requireEqual("after the delete")
	var ask *model.Ask
	w.save(func(s *editionsSave) { ask = s.open("Which?", "yes", "no — not now") })
	w.save(func(s *editionsSave) { s.rewordAsk(ask, "Which one?", "no — not now", "yes") })
	w.save(func(s *editionsSave) { s.answer(ask, "bob", "fine", "yes") })
	w.save(func(s *editionsSave) { s.answer(ask, "carol", "fine", "yes") })
	w.saveOpen(func(s *editionsSave) { s.answer(ask, "bob", "no", "yes") })
	w.save(func(s *editionsSave) { s.answer(ask, "carol", "fine") })
	w.requireEqual("after the edits and the answers of a question")
	t.Log(strings.Join(append(w.editions("comment", id), w.editions("ask", ask.ID)...), "\n"))
}

// TestThePartsOfTheOldTablesTakeTheTimeOfTheirEdition: the time at which the row of a part was written stands
// nowhere else, so a row that this release writes holds none but the time of an edition.
//
// Control: a trigger that leaves created_at to its default writes the time of the save.
func TestThePartsOfTheOldTablesTakeTheTimeOfTheirEdition(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	w.writes = true
	var id string
	var ask *model.Ask
	w.save(func(s *editionsSave) { id = s.post("A\n\nB"); s.index(id); ask = s.open("Which?", "yes") })
	w.save(func(s *editionsSave) {
		s.reword(id, "A\n\nB and C\n\nD")
		s.index(id)
		s.rewordAsk(ask, "Which?", "yes", "no")
	})
	for kind, item := range map[string]string{"comment": id, "ask": ask.ID} {
		times := w.read(`
			select b.block_id || ' ' || (b.created_at = (select e.at from text_editions e, unnest(e.part_ids, e.part_made) as part (id, made)
				where e.` + kind + `_id = b.` + kind + `_id and part.id = b.block_id and part.made = e.number))
			from ` + kind + `_blocks b where b.` + kind + `_id = '` + item + `' order by 1`)
		if want := []string{"b1 true", "b2 true", "b3 true"}; !slices.Equal(times, want) {
			t.Errorf("whether the parts of the %s have the time of the edition that made them: %q, want %q", kind, times, want)
		}
	}
}

// TestTextEditionsWriteRandomSaves lets this release and the one before save the same texts in turn.
func TestTextEditionsWriteRandomSaves(t *testing.T) {
	t.Parallel()
	r := newRandomEditions(t, 4)
	for range 5 {
		for range 100 {
			r.writes, r.spent = r.random.IntN(3) > 0, ""
			if !r.writes && r.random.IntN(3) == 0 {
				r.spent = noTimeToFollow
			}
			r.saves(1)
		}
		r.writes, r.spent = false, ""
		r.indexOwed()
		r.again()
		r.requireEqual("after random saves of both releases")
		r.requireWords()
	}
	if open := r.read(`select kind || ' ' || why || ' ' || detail from table_copy_open where copy = 'text_editions'`); len(open) > 0 {
		t.Errorf("texts are open after the saves: %q", open)
	}
}

// TestALateEditionRaisesTheCommentList: until words have an edition, a list shows their comment, and each reply
// to a part of it, with the parts of the older words. The index and the job that make the edition mark both.
func TestALateEditionRaisesTheCommentList(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	w.writes = true
	var id, reply string
	w.save(func(s *editionsSave) { id = s.post("A\n\nB"); s.index(id) })
	w.save(func(s *editionsSave) {
		reply = s.post("yes")
		s.index(reply)
		s.exec(`update comments set reply_to = $2::uuid, replies_to_block = 'comment/' || $2 || '#b2' where id = $1`, reply, id)
	})
	marks := func(what string, write func(), want ...string) {
		t.Helper()
		before := w.read(`select seq::text from comment_watermarks where issue_key = 'EDN-1'`)[0]
		write()
		got := w.read(`select case comment_id when $1::uuid then 'the comment' when $2::uuid then 'the reply' else 'another' end
			from comment_list_marks where seq > $3::text::bigint order by 1`, id, reply, before)
		if !slices.Equal(got, want) {
			t.Errorf("%s marks %q, want %q", what, got, want)
		}
	}
	marks("a save that only moves the part", func() {
		w.save(func(s *editionsSave) { s.reword(id, "C\n\nA\n\nB") })
	}, "the comment")
	w.writes = false
	w.save(func(s *editionsSave) { s.reword(id, "A\n\nB\n\nC") })
	w.writes = true
	marks("an index of words without an edition", func() {
		w.save(func(s *editionsSave) { s.index(id) })
	}, "the comment", "the reply")
	w.saveOpen(func(s *editionsSave) { s.reword(id, "C\n\nA\n\nB"); s.index(id) })
	marks("the job that makes an edition", w.again, "the comment", "the reply")
	w.saveOpen(func(s *editionsSave) { s.reword(id, "A\n\nB\n\nC"); s.index(id) })
	marks("a save that finds the edition before it missing", func() {
		w.save(func(s *editionsSave) { s.index(id) })
	}, "the comment", "the reply")
	w.requireEqual("after the late editions")
}

const noTimeToFollow = "501"

// saveOpen is a save of the release before whose commit leaves the text to the job.
func (w *editionsWorld) saveOpen(write func(s *editionsSave)) {
	w.t.Helper()
	w.writes, w.spent = false, noTimeToFollow
	w.save(write)
	w.writes, w.spent = true, ""
	if open := w.read(`select why from table_copy_open where copy = 'text_editions'`); len(open) != 1 {
		w.t.Fatalf("%d texts are open after a save without time to copy them, want 1", len(open))
	}
}

// requireWords compares the words of each part of each edition, and who answered, with the old tables. Those keep
// the older words of a part where only its line ends changed.
func (w *editionsWorld) requireWords() {
	w.t.Helper()
	for kind, old := range map[string]string{
		"comment": `select (select t.text from comment_block_texts t where t.comment_id = e.comment_id and t.block_id = part.id and t.revision <= e.number order by t.revision desc limit 1),
				null from comments c where c.id = e.comment_id and c.deleted_at is null`,
		"ask": `select (select t.text from ask_block_texts t where t.ask_id = e.ask_id and t.block_id = part.id and t.revision <= e.number order by t.revision desc limit 1),
				b.made_by ->> 'id' from ask_blocks b where b.ask_id = e.ask_id and b.block_id = part.id`,
	} {
		rows := w.read(`
			select e.` + kind + `_id || ' ' || e.number || ' ' || part.id || ': ' || concat_ws(' / ', quote_nullable(said.words), quote_nullable(said.by), quote_nullable(old.words), quote_nullable(old.by))
				|| case when (replace(said.words, E'\r\n', E'\n'), said.by) is distinct from (replace(old.words, E'\r\n', E'\n'), old.by) then ' WRONG' else '' end
			from text_editions e
			cross join unnest(e.part_ids, e.part_types) with ordinality as part (id, type, step)
			cross join lateral (` + old + `) old (words, by)
			cross join lateral (select text_edition_part_words(e, part.step::integer) as words, case when part.type = 'answer' then text_edition_answered_by(e) end as by) said
			where e.words_in <> 'lost'`)
		if wrong := slices.DeleteFunc(slices.Clone(rows), func(row string) bool { return !strings.HasSuffix(row, " WRONG") }); len(wrong) > 0 || len(rows) < 10 {
			w.t.Errorf("of %d parts of editions of a %s, these have other words or another person than the old tables: %q", len(rows), kind, wrong[:min(len(wrong), 5)])
		}
	}
	if wrong := w.read(`select e.comment_id || ' ' || e.place from text_editions e where e.comment_id is not null and e.words_in <> 'lost' and text_edition_sum(text_edition_words(e)) is distinct from e.text_sha256`); len(wrong) > 0 {
		w.t.Errorf("text_edition_words gives other words than these editions had: %q", wrong)
	}
}
