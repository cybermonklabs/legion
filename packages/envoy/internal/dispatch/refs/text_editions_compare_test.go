package refs

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

var wholeTextEditionsComparison = textEditionsComparison{texts: 500, remembered: 10_000}

type comparedWorld struct {
	*editionsWorld
	ids, names map[string]string
}

func (w *comparedWorld) name(name, id string) { w.ids[name], w.names[id] = id, name }

func (w *comparedWorld) post(name, body string) {
	w.t.Helper()
	w.save(func(s *editionsSave) {
		id := s.post(body)
		s.index(id)
		w.name(name, id)
	})
}

func (w *comparedWorld) edit(name string, bodies ...string) {
	w.t.Helper()
	w.save(func(s *editionsSave) {
		for _, body := range bodies {
			s.reword(w.ids[name], body)
		}
		s.index(w.ids[name])
	})
}

func (w *comparedWorld) ask(name, question string, labels ...string) *model.Ask {
	w.t.Helper()
	var ask *model.Ask
	w.save(func(s *editionsSave) { ask = s.open(question, labels...) })
	w.name(name, ask.ID)
	return ask
}

func newComparedWorld(t testing.TB) *comparedWorld {
	t.Helper()
	w := &comparedWorld{editionsWorld: newEditionsWorld(t), ids: map[string]string{}, names: map[string]string{}}

	w.post("edited", "One 🙂 x\r\n\r\nTwo\r\nlines\r\n\r\nThree")
	w.edit("edited", "One 🙂 x\n\nTwo\nlines")
	w.edit("edited", "One 🙂 y\n\nTwo\nlines\n\nThree")
	w.edit("edited", "Three\n\nOne 🙂 y\n\nTwo\nlines")
	w.edit("edited", "Three\n\nOne 🙂 y\n\nTwo\nlines\n")

	w.post("kept", "A\n\nB")
	w.edit("kept", "A\n\nB")
	w.edit("kept", "A\n\nC", "A\n\nD")

	for _, name := range []string{"reread", "lost"} {
		w.post(name, "A\n\nB")
		w.save(func(s *editionsSave) {
			s.exec(`update comment_block_state set revision = 2, next_block = 4 where comment_id = $1`, w.ids[name])
			s.exec(`update comment_blocks set type = 'text' where comment_id = $1 and block_id = 'b1'`, w.ids[name])
		})
	}
	w.exec(`update text_editions set words_in = 'lost', text_sha256 = null, part_from = '{null,null}', part_to = '{null,null}'
		where comment_id = $1 and number = 1`, w.ids["lost"])

	w.post("deleted", "A\n\nB")
	w.edit("deleted", "A\n\nC")
	w.save(func(s *editionsSave) { s.remove(w.ids["deleted"]) })

	w.post("moved", "M 🙂\n\nN\n\nO")
	w.edit("moved", "M2\n\nN")
	w.before(func() {
		moved := w.ids["moved"]
		w.exec(`insert into messages (id, issue_key, author, body, created_at) select id, issue_key, author, body, created_at from comments where id = $1`, moved)
		w.exec(`delete from comment_block_texts where comment_id = $1 and revision = 1`, moved)
		w.exec(`update comment_blocks set made_at = made_at - interval '1 hour',
			changed_at = changed_at - case changed_revision when 1 then interval '1 hour' else '0' end where comment_id = $1`, moved)
		w.exec(`update text_editions set part_from = '{null,null,null}', part_to = '{null,null,null}' where comment_id = $1 and number = 1`, moved)
		w.exec(`update text_editions set part_from[2] = null, part_to[2] = null where comment_id = $1 and number = 2`, moved)
	})

	w.post("twins", "A\n\nA")
	w.post("unplaced", "A\n\nB")
	w.exec(`update comment_block_texts set text = 'B that was cut' where comment_id = $1 and block_id = 'b2'`, w.ids["unplaced"])
	w.exec(`update text_editions set part_from = '{null,null}', part_to = '{null,null}' where comment_id = $1`, w.ids["unplaced"])
	w.post("blank", " \n")

	answered := w.ask("answered", "Which?", "a — long", "b")
	w.save(func(s *editionsSave) { s.rewordAsk(answered, "Which?", "b", "a — long") })
	w.save(func(s *editionsSave) { s.rewordAsk(answered, "Which\r\none?", "b") })
	w.save(func(s *editionsSave) { s.answer(answered, "bob", "yes", "b") })
	w.save(func(s *editionsSave) { s.answer(answered, "carol", "yes", "b") })

	var here, earlier *model.Ask
	w.before(func() {
		here = w.ask("here", "Which?", "a — long", "b")
		w.save(func(s *editionsSave) { s.answer(here, "bob", "no") })
		w.save(func(s *editionsSave) { s.rewordAsk(here, "Now?", "a — long", "b") })
		earlier = w.ask("earlier", "Q", "a")
		w.save(func(s *editionsSave) { s.rewordAsk(earlier, "Q2", "a") })
		w.save(func(s *editionsSave) { s.rewordAsk(earlier, "Q", "a") })
	})
	w.exec(`update events set payload = jsonb_set(payload, '{question}', '"other"') where type = 'ask.answered' and payload ->> 'id' = $1`, here.ID)
	w.save(func(s *editionsSave) { s.rewordAsk(here, "Then?", "a — long", "b") })
	w.exec(`delete from events where type = 'ask.edited' and payload ->> 'id' = $1 and payload ->> 'question' = 'Q'`, earlier.ID)
	w.save(func(s *editionsSave) { s.rewordAsk(earlier, "Q3", "a") })
	return w
}

func (w *comparedWorld) pass(tx pgx.Tx, by textEditionsComparison, before func(call int)) (pass store.TableCopyCompared) {
	w.t.Helper()
	pass.Counts = map[string]int64{}
	for call := 0; !pass.Done; call++ {
		if before != nil {
			before(call)
		}
		step, err := by.next(w.t.Context(), tx, pass.Next)
		if err != nil {
			w.t.Fatal(err)
		}
		pass.Differs = append(pass.Differs, step.Differs...)
		pass.Next, pass.Done, pass.Waits = step.Next, step.Done, pass.Waits || step.Waits
		for name, count := range step.Counts {
			pass.Counts[name] += count
		}
		if call > 1000 {
			w.t.Fatal("the pass does not end")
		}
	}
	return pass
}

func (w *comparedWorld) rolledBack(run func(tx pgx.Tx)) {
	w.t.Helper()
	tx, err := w.database.Pool.Begin(w.t.Context())
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(w.t.Context()) }()
	run(tx)
}

func (w *comparedWorld) lines(items []store.OpenTableCopyItem) []string {
	lines := make([]string, len(items))
	for index, item := range items {
		name := w.names[item.ID]
		if name == "" {
			name = item.ID
		}
		lines[index] = strings.TrimSpace(item.Kind + " " + name + " " + item.Detail)
	}
	slices.Sort(lines)
	return lines
}

func (w *comparedWorld) want(what string, got, want []string) {
	w.t.Helper()
	if !slices.Equal(got, want) {
		w.t.Errorf("%s: got\n\t%s\nwant\n\t%s", what, strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
}

var comparedWorldCounts = map[string]int64{
	"questions": 3, "comments": 9, "editions": 32, "lost": 1, "here": 1, "earlier_event": 1,
	"parts_without_places": 2, "moved_comments": 1, "times_unknown": 6,
}

// TestTextEditionsCompareRightRows has a text of each kind whose rows are right.
func TestTextEditionsCompareRightRows(t *testing.T) {
	t.Parallel()
	w := newComparedWorld(t)
	w.rolledBack(func(tx pgx.Tx) {
		pass := w.pass(tx, wholeTextEditionsComparison, nil)
		w.want("differs", w.lines(pass.Differs), nil)
		if pass.Waits {
			t.Error("the pass waits, and no text is open")
		}
		if !maps.Equal(pass.Counts, comparedWorldCounts) {
			t.Errorf("the counts are %v, want %v", pass.Counts, comparedWorldCounts)
		}
	})
}

// TestTextEditionsCompareOneWrongThing makes one thing wrong in one text, on one of the sides.
func TestTextEditionsCompareOneWrongThing(t *testing.T) {
	t.Parallel()
	w := newComparedWorld(t)
	edition := func(set string, number int) string {
		return fmt.Sprintf(`update text_editions set %s where $1 in (comment_id, ask_id) and number = %d`, set, number)
	}
	wording := func(set string, place int) string {
		return fmt.Sprintf(`update text_editions set %s where comment_id = $1 and place = %d`, set, place)
	}
	history := func(place int) string {
		return fmt.Sprintf(`(select id from post_body_history where comment_id = $1 order by id offset %d limit 1)`, place-1)
	}
	present := func(body string) []string {
		const bodySum = `(select encode(sha256(convert_to(body, 'UTF8')), 'hex') from comments where id = $1)`
		return []string{
			`update comments set body = ` + body + ` where id = $1`,
			`update comment_block_state set body_sha256 = ` + bodySum + ` where comment_id = $1`,
			edition(`text_sha256 = `+bodySum, 1),
		}
	}
	const sum = `, text_sha256 = encode(sha256(convert_to(%s, 'UTF8')), 'hex')`
	for _, test := range []struct {
		name, text, want string
		wrong            []string
	}{
		{"an edition is missing", "reread", "place, number", []string{`delete from text_editions where comment_id = $1 and number = 1`}},
		{"an edition is missing and the places have no gap", "answered", "number", []string{
			`delete from text_editions where ask_id = $1 and number = 2`,
			`update text_editions set place = place + 100 where ask_id = $1 and place > 2`,
			`update text_editions set place = place - 101 where ask_id = $1 and place > 2`}},
		{"a gap in the places", "kept", "place", []string{wording(`place = 5`, 4)}},
		{"the numbers do not ascend", "reread", "number", []string{
			wording(`number = 9`, 1), wording(`number = 1`, 2), wording(`number = 2`, 1)}},
		{"the state has another revision", "edited", "number", []string{`update comment_block_state set revision = 6 where comment_id = $1`}},
		{"the present row is not the last one", "kept", "words_in", []string{
			wording(`place = 9`, 3), wording(`place = 3`, 4), wording(`place = 4`, 9)}},

		{"a time is a microsecond off", "edited", "at", []string{edition(`at = at + interval '1 microsecond'`, 3)}},
		{"a time is missing", "edited", "at", []string{edition(`at = null`, 3)}},
		{"the time of an edit of white space", "edited", "at", []string{edition(`at = at + interval '1 microsecond'`, 5)}},
		{"a time that the old tables no longer have", "edited", "", []string{edition(`at = at + interval '1 microsecond'`, 2)}},
		{"an edited_at that is later than the save that brought the words", "edited", "", []string{`update comments set edited_at = edited_at + interval '1 microsecond' where id = $1`}},
		{"another created_at", "blank", "at", []string{`update comments set created_at = created_at + interval '1 microsecond' where id = $1`}},
		{"another changed_at", "reread", "at", []string{`update comment_blocks set changed_at = changed_at + interval '1 microsecond' where comment_id = $1 and block_id = 'b2'`}},
		{"another made_at", "here", "at", []string{`update ask_blocks set made_at = made_at + interval '1 microsecond' where ask_id = $1 and block_id = 'b1'`}},
		{"another removed_at", "answered", "at", []string{`update ask_blocks set removed_at = removed_at + interval '1 microsecond' where ask_id = $1 and block_id = 'b2'`}},

		{"the sum of the present text", "kept", "text_sha256", []string{edition(`text_sha256 = 'x'`, 2)}},
		{"the sum of an earlier text", "edited", "text_sha256", []string{edition(`text_sha256 = 'x'`, 1)}},
		{"the sum of an earlier question", "answered", "text_sha256", []string{edition(`text_sha256 = 'x'`, 4)}},
		{"the next part", "kept", "next_part", []string{edition(`next_part = next_part + 1`, 2)}},
		{"the state has another next part", "here", "next_part", []string{`update ask_block_state set next_block = 90 where ask_id = $1`}},

		{"the words of a wording", "kept", "words", []string{wording(`words = 'A'`+fmt.Sprintf(sum, `'A'`), 3)}},
		{"the words of an edition", "edited", "part_from, words", []string{
			edition(`words = replace(words, 'Three', 'Threx')`+fmt.Sprintf(sum, `replace(words, 'Three', 'Threx')`), 1)}},
		{"words that are not those of the next row", "edited", "text_sha256, part_from, words_in", []string{edition(`words_in = 'next', words = null`, 1)}},
		{"words that are lost beside a correction", "edited", "words_in", []string{
			edition(`words_in = 'lost', words = null, text_sha256 = null, part_from = '{null,null,null}', part_to = '{null,null,null}'`, 1)}},
		{"an event that is gone", "answered", "words_event", []string{edition(`words_event = 0`, 2)}},
		{"another event", "answered", "text_sha256, words_event", []string{
			edition(`words_event = (select min(o.words_event) from text_editions o where o.ask_id = $1)`, 2)}},
		{"the words of a part", "here", "text_sha256, part_words", []string{edition(`part_words[1] = 'X'`, 2)}},
		{"another person answered", "here", "text_sha256, answered_by", []string{edition(`answered_by = 'carol'`, 2)}},
		{"a person beside a question without an answer", "here", "answered_by", []string{
			edition(`words_in = 'here', words_event = null, part_words = array['Which?', 'a — long', 'b'], answered_by = 'bob'`, 1)}},
		{"the part has another maker", "answered", "answered_by", []string{
			`update ask_blocks set made_by = '{"kind":"user","id":"dave"}' where ask_id = $1 and block_id = 'b5'`}},

		{"a correction that the history does not have", "edited", "correction_id", []string{edition(`correction_id = 999999`, 2)}},
		{"two corrections are swapped", "kept", "words, correction_id", []string{
			wording(`correction_id = 999999`, 2), wording(`correction_id = `+history(2), 3), wording(`correction_id = `+history(3), 2)}},
		{"a wording without its correction", "kept", "correction_id", []string{wording(`correction_id = null, replaced_by = null, replaced_at = null`, 3)}},
		{"an edition without its correction", "edited", "correction_id", []string{edition(`correction_id = null, replaced_by = null, replaced_at = null`, 2)}},
		{"another person corrected", "edited", "replaced_by", []string{edition(`replaced_by = '{"kind":"user","id":"carol"}'`, 2)}},
		{"another time of the correction", "edited", "replaced_at", []string{edition(`replaced_at = replaced_at + interval '1 microsecond'`, 2)}},
		{"one more correction in the history", "reread", "correction_id", []string{
			`insert into post_body_history (comment_id, body, edited_by) values ($1, 'A', '{"kind":"user","id":"bob"}')`}},
		{"a correction is gone from the history", "edited", "correction_id", []string{
			`delete from post_body_history where id = (select min(id) from post_body_history where comment_id = $1)`}},
		{"other words in the history", "kept", "words_in", []string{
			`update post_body_history set body = 'X' where id = (select min(id) from post_body_history where comment_id = $1)`}},
		{"another order of the history", "kept", "replaced_at, correction_id", []string{
			`update post_body_history set edited_at = edited_at + interval '1 hour' where id = (select min(id) from post_body_history where comment_id = $1)`}},

		{"a part is missing", "edited", "part_from, part_ids", []string{
			edition(`part_ids = part_ids[:2], part_types = part_types[:2], part_made = part_made[:2], part_changed = part_changed[:2], part_from = part_from[:2], part_to = part_to[:2]`, 1)}},
		{"a part that is not in the edition", "edited", "part_ids", []string{
			edition(`part_ids = part_ids || 'b3'::text, part_types = part_types || 'paragraph'::text, part_made = part_made || 1, part_changed = part_changed || 1,
				part_from = part_from || null::integer, part_to = part_to || null::integer`, 2)}},
		{"a part stands twice", "edited", "part_ids, part_from", []string{
			edition(`part_ids = part_ids || 'b1'::text, part_types = part_types || 'paragraph'::text, part_made = part_made || 1, part_changed = part_changed || 1,
				part_from = part_from || null::integer, part_to = part_to || null::integer`, 1)}},
		{"another order of the present parts", "reread", "part_from, part_ids", []string{
			edition(`part_ids = '{b2,b1}', part_types = '{paragraph,text}', part_from = '{null,null}', part_to = '{null,null}'`, 2)}},
		{"another type of a present part", "reread", "part_types", []string{edition(`part_types = '{paragraph,paragraph}'`, 2)}},
		{"another type of an earlier part of a question", "answered", "part_types", []string{edition(`part_types = '{option,question,option}'`, 2)}},
		{"the edition that made a part", "edited", "part_made", []string{edition(`part_made[1] = 2`, 3)}},
		{"no edition that made a part", "edited", "part_made", []string{edition(`part_made[1] = null`, 3)}},
		{"a part without a time at which it was made", "reread", "part_made", []string{`update comment_blocks set made_at = null where comment_id = $1 and block_id = 'b2'`}},
		{"the edition that changed a part", "edited", "part_changed", []string{edition(`part_changed[1] = 1`, 3)}},
		{"another changed_revision", "twins", "part_changed", []string{`update comment_blocks set changed_revision = 0 where comment_id = $1 and block_id = 'b2'`}},

		{"a part begins a character late", "edited", "part_from", []string{edition(`part_from[2] = part_from[2] + 1`, 1)}},
		{"a part ends a character early", "edited", "part_from", []string{edition(`part_to[2] = part_to[2] - 1`, 1)}},
		{"a part ends a character late", "edited", "part_from", []string{edition(`part_to[1] = part_to[1] + 1`, 3)}},
		{"a part has no end", "edited", "part_from", []string{edition(`part_to[2] = null`, 1)}},
		{"a part ends behind the text", "edited", "part_from", []string{edition(`part_to[3] = part_to[3] + 1`, 1)}},
		{"a part without its place", "edited", "part_from", []string{edition(`part_from[2] = null, part_to[2] = null`, 1)}},
		{"no part with its place", "edited", "part_from", []string{edition(`part_from = '{null,null,null}', part_to = '{null,null,null}'`, 1)}},
		{"one part with a place beside one that does not stand in the words", "unplaced", "part_from", []string{edition(`part_from[1] = 0, part_to[1] = 1`, 1)}},
		{"two parts have one place", "twins", "part_from", []string{edition(`part_from = '{0,0}', part_to = '{1,1}'`, 1)}},
		{"the places do not ascend", "twins", "part_from", []string{edition(`part_from = '{3,0}', part_to = '{4,1}'`, 1)}},
		{"words between two parts", "twins", "part_from", append(present(`'A more' || substr(body, 2)`), edition(`part_from[2] = part_from[2] + 5, part_to[2] = part_to[2] + 5`, 1))},
		{"words behind the last part", "twins", "part_from", present(`body || ' more'`)},
		{"white space behind the last part", "twins", "", present(`body || E' \r\n\t'`)},
		{"no part in words of other white space", "blank", "", present(`E'\v\u00a0\n\u3000'`)},
		{"words of a question that are lost", "answered", "words_in", []string{edition(`words_in = 'lost', words_event = null, text_sha256 = null`, 1)}},
		{"places in words that are lost", "lost", "part_from", []string{edition(`part_from = '{0,3}', part_to = '{1,4}'`, 1)}},

		{"other words of a part in the old table", "reread", "part_from", []string{`update comment_block_texts set text = 'X' where comment_id = $1 and block_id = 'b2'`}},
		{"other words of a part of a question in the old table", "answered", "words_event", []string{`update ask_block_texts set text = 'X' where ask_id = $1 and block_id = 'b2' and revision = 1`}},
		{"other words of an answer in the old table", "here", "words_in, words_event, part_words", []string{
			`update ask_block_texts set text = 'X' where ask_id = $1 and block_id = 'b4'`}},
		{"one more part in the old table", "reread", "part_ids", []string{`insert into comment_block_texts (comment_id, block_id, revision, text) values ($1, 'b9', 1, 'X')`}},
		{"a later text of a part in the old table", "reread", "part_changed", []string{`insert into comment_block_texts (comment_id, block_id, revision, text) values ($1, 'b2', 2, 'B')`}},

		{"a comment that only the new table has", "edited", "comment_id", []string{`delete from comments where id = $1`}},
		{"a question that only the new table has", "answered", "ask_id", []string{`delete from asks where id = $1`}},
		{"a comment without a state", "edited", "comment_id", []string{`delete from comment_block_state where comment_id = $1`}},
		{"a comment that only the old tables have", "reread", "number", []string{`delete from text_editions where comment_id = $1`}},
		{"a question that only the old tables have", "answered", "number", []string{`delete from text_editions where ask_id = $1`}},

		{"the present time of a deleted comment", "deleted", "at", []string{edition(`at = at + interval '1 microsecond'`, 3)}},
		{"an earlier time of a deleted comment", "deleted", "", []string{edition(`at = at + interval '1 microsecond'`, 1)}},
		{"the parts of a deleted comment", "deleted", "", []string{edition(`part_from[1] = 1, part_made[1] = 7, part_changed[1] = 7`, 1)}},
		{"the words of a correction of a deleted comment", "deleted", "words", []string{
			`update post_body_history set body = 'X' where id = (select min(id) from post_body_history where comment_id = $1)`}},
		{"a deleted comment without an edition", "deleted", "place, number, correction_id", []string{`delete from text_editions where comment_id = $1 and number = 1`}},
		{"the next part of a deleted comment", "deleted", "next_part", []string{edition(`next_part = next_part + 1`, 3)}},

		{"the first time of a comment from a message", "moved", "", []string{edition(`at = at + interval '1 microsecond'`, 1)}},
		{"a later time of a comment from a message", "moved", "at", []string{edition(`at = at + interval '1 microsecond'`, 2)}},
		{"a comment from a message and the edition that made a part", "moved", "part_made", []string{edition(`part_made[1] = 0`, 2)}},
		{"a comment from a message and the edition of the first recorded text", "moved", "", []string{edition(`part_made[1] = 2`, 2)}},
		{"a part without a recorded text has a place", "moved", "part_from", []string{edition(`part_from[2] = 4, part_to[2] = 5`, 2)}},
		{"a part without a recorded text changed", "moved", "part_changed", []string{edition(`part_changed[2] = 2`, 2)}},
		{"a part without a recorded text is missing", "moved", "part_ids", []string{
			edition(`part_ids = part_ids[:2], part_types = part_types[:2], part_made = part_made[:2], part_changed = part_changed[:2], part_from = part_from[:2], part_to = part_to[:2]`, 1)}},
		{"a part that left the message before it was moved", "moved", "", []string{
			`insert into comment_blocks (comment_id, block_id, node_id, type, text_sha256, excerpt, changed_revision, changed_at, removed_at)
				values ($1::uuid, 'b9', 'comment/' || $1::uuid || '#b9', 'paragraph', 'x', '', 1, now(), now())`}},
		{"a part without a recorded text, in a comment from no message", "moved", "part_made, part_ids, at", []string{`delete from messages where id = $1`}},
	} {
		w.rolledBack(func(tx pgx.Tx) {
			id := w.ids[test.text]
			for _, statement := range test.wrong {
				changed, err := tx.Exec(t.Context(), statement, id)
				if err != nil {
					t.Fatalf("%s: %v", test.name, err)
				}
				if changed.RowsAffected() == 0 {
					t.Fatalf("%s: the statement changes no row: %s", test.name, statement)
				}
			}
			var want []string
			if test.want != "" {
				kind := "comment "
				if slices.Contains([]string{"answered", "here", "earlier"}, test.text) {
					kind = "ask "
				}
				want = []string{kind + test.text + " " + test.want}
			}
			pass := w.pass(tx, wholeTextEditionsComparison, nil)
			w.want(test.name, w.lines(pass.Differs), want)
			if pass.Waits {
				t.Errorf("%s: the pass waits, and no text is open", test.name)
			}
		})
	}
}

func (w *comparedWorld) open(tx pgx.Tx, why, kind string, texts ...string) {
	w.t.Helper()
	for _, text := range texts {
		if err := store.MarkTableCopyOpen(w.t.Context(), tx, "text_editions", []store.OpenTableCopyItem{{Kind: kind, ID: text, Why: why, Detail: "place"}}); err != nil {
			w.t.Fatal(err)
		}
	}
}

// TestTextEditionsCompareLeavesTextsForTheEnd has the texts that the walk leaves out, and what they are
// when the pass reads them again.
func TestTextEditionsCompareLeavesTextsForTheEnd(t *testing.T) {
	t.Parallel()
	w := newComparedWorld(t)
	var unread string
	w.save(func(s *editionsSave) { unread = s.post("A") })
	w.name("unread", unread)
	for _, name := range []string{"behind", "late", "late and wrong"} {
		w.post(name, "A")
		w.save(func(s *editionsSave) { s.reword(w.ids[name], "B") })
	}
	w.exec(`update asks set question = 'Edited by an old build?' where id = $1`, w.ids["answered"])
	w.before(func() {
		w.exec(`delete from comment_block_state where comment_id = $1`, w.ids["unplaced"])
		w.exec(`delete from text_editions where comment_id = $1`, w.ids["unplaced"])
	})

	w.rolledBack(func(tx pgx.Tx) {
		run := func(statement string, args ...any) {
			if _, err := tx.Exec(t.Context(), statement, args...); err != nil {
				t.Fatal(err)
			}
		}
		w.open(tx, store.TableCopyFailed, "comment", w.ids["edited"])
		w.open(tx, store.TableCopyToBuild, "comment", w.ids["kept"], w.ids["reread"])
		w.open(tx, store.TableCopyToBuild, "ask", w.ids["here"])
		w.open(tx, store.TableCopyDiffers, "comment", w.ids["twins"], w.ids["blank"], w.ids["behind"])
		run(`update text_editions set at = null where comment_id in ($1, $2)`, w.ids["edited"], w.ids["blank"])

		var place json.RawMessage
		for range 2 {
			step, err := wholeTextEditionsComparison.next(t.Context(), tx, place)
			if err != nil {
				t.Fatal(err)
			}
			if step.Waits || step.Counts["open"]+step.Counts["behind"] > 0 {
				t.Errorf("the walk waits %v and counts %v, before it has read the open texts again", step.Waits, step.Counts)
			}
			place = step.Next
		}

		pass := w.pass(tx, wholeTextEditionsComparison, func(call int) {
			if call != 2 {
				return
			}
			run(`delete from table_copy_open where id = any($1)`, []string{w.ids["reread"], w.ids["here"]})
			for _, name := range []string{"late", "late and wrong"} {
				(&editionsSave{w: w.editionsWorld, tx: tx, at: editionsBegan.Add(time.Hour)}).index(w.ids[name])
			}
			run(`set constraints all immediate`)
			run(`update text_editions set next_part = 77 where comment_id = $1 and words_in = 'item'`, w.ids["late and wrong"])
			run(`update text_editions set next_part = 77 where ask_id = $1 and words_in = 'item'`, w.ids["here"])
		})
		w.want("differs", w.lines(pass.Differs), []string{"ask here next_part", "comment blank at", "comment late and wrong next_part"})
		if !pass.Waits || pass.Counts["open"] != 2 || pass.Counts["behind"] != 4 {
			t.Errorf("the pass waits %v with %v, want that it waits for 2 open texts and counts 4 behind", pass.Waits, pass.Counts)
		}

		run(`delete from table_copy_open where why <> 'differs'`)
		if pass = w.pass(tx, wholeTextEditionsComparison, nil); pass.Waits || pass.Counts["open"] != 0 || pass.Counts["behind"] != 4 {
			t.Errorf("the pass waits %v with %v, want that texts behind alone do not hold it", pass.Waits, pass.Counts)
		}
		for remembered, waits := range map[int]bool{3: true, 4: false} {
			if pass = w.pass(tx, textEditionsComparison{texts: 1, remembered: remembered}, nil); pass.Waits != waits || pass.Counts["behind"] != 4 {
				t.Errorf("a pass that remembers %d of 4 texts waits %v with %v", remembered, pass.Waits, pass.Counts)
			}
		}
	})
}

// TestTextEditionsCompareRefusesAPlaceItCannotRead has places that no step of a pass writes.
func TestTextEditionsCompareRefusesAPlaceItCannotRead(t *testing.T) {
	t.Parallel()
	for place, want := range map[string]string{
		`[]`:                 "read the place of the comparison of text_editions",
		`{"step":"another"}`: `the comparison of text_editions has no step "another"`,
	} {
		if compared, err := compareTextEditions(t.Context(), nil, json.RawMessage(place)); err == nil || !strings.Contains(err.Error(), want) || compared.Done {
			t.Errorf("the place %s answers %+v and %v, want the error %q", place, compared, err, want)
		}
	}
}

// TestTextEditionsCompareInBatches compares a pass of small batches with one that reads all in one.
func TestTextEditionsCompareInBatches(t *testing.T) {
	t.Parallel()
	w := newComparedWorld(t)
	w.save(func(s *editionsSave) { s.reword(w.ids["twins"], "B") })
	w.exec(`update text_editions set at = null where number = 1 and at is not null`)
	w.exec(`delete from comments where id = $1`, w.ids["blank"])
	w.rolledBack(func(tx pgx.Tx) {
		w.open(tx, store.TableCopyToBuild, "comment", w.ids["edited"], w.ids["kept"])
		w.open(tx, store.TableCopyDiffers, "comment", w.ids["moved"])
		whole := w.pass(tx, wholeTextEditionsComparison, nil)
		if len(whole.Differs) == 0 || !whole.Waits {
			t.Fatalf("the world has nothing to compare by: %+v", whole)
		}
		for _, texts := range []int{1, 2, 3} {
			pass := w.pass(tx, textEditionsComparison{texts: texts, remembered: 10_000}, nil)
			w.want(fmt.Sprintf("differs, by %d", texts), w.lines(pass.Differs), w.lines(whole.Differs))
			if pass.Waits != whole.Waits || !maps.Equal(pass.Counts, whole.Counts) {
				t.Errorf("by %d the pass waits %v with %v, want %v with %v", texts, pass.Waits, pass.Counts, whole.Waits, whole.Counts)
			}
		}
	})
}

// TestTextEditionsCompareReadsByKey copies the world many times and reads the plan of each statement.
func TestTextEditionsCompareReadsByKey(t *testing.T) {
	t.Parallel()
	w := newComparedWorld(t)
	const copies = 300
	w.before(func() {
		newID := func(column string) string {
			return `'` + column + `', md5(n::text || t.` + column + `::text)::uuid`
		}
		nodeID := func(kind string) string {
			return `, 'node_id', '` + kind + `/' || md5(n::text || t.` + kind + `_id::text)::uuid || '#' || t.block_id`
		}
		if err := pgx.BeginFunc(t.Context(), w.database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
				return err
			}
			for _, table := range []struct{ name, changes string }{
				{"comments", newID("id")}, {"asks", newID("id")}, {"messages", newID("id")},
				{"events", `'id', t.id + n * 1000000, 'seq', t.seq + n * 1000000`},
				{"comment_block_state", newID("comment_id")}, {"ask_block_state", newID("ask_id")},
				{"comment_blocks", newID("comment_id") + nodeID("comment")}, {"ask_blocks", newID("ask_id") + nodeID("ask")},
				{"comment_block_texts", newID("comment_id")}, {"ask_block_texts", newID("ask_id")},
				{"post_body_history", newID("comment_id") + `, 'id', t.id + n * 1000000`},
				{"text_editions", newID("comment_id") + `, ` + newID("ask_id") + `, 'words_event', t.words_event + n * 1000000, 'correction_id', t.correction_id + n * 1000000`},
			} {
				if _, err := tx.Exec(t.Context(), `insert into `+table.name+` overriding system value
					select (jsonb_populate_record(t, jsonb_build_object(`+table.changes+`))).* from `+table.name+` t cross join generate_series(1, `+fmt.Sprint(copies)+`) n`); err != nil {
					return fmt.Errorf("copy %s: %w", table.name, err)
				}
				if _, err := tx.Exec(t.Context(), `analyze `+table.name); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
	var sent []explaintest.Statement
	w.rolledBack(func(tx pgx.Tx) {
		recorded := &explaintest.RecordedTx{Tx: tx}
		pass := w.pass(recorded, wholeTextEditionsComparison, nil)
		w.want("differs", w.lines(pass.Differs), nil)
		for name, count := range comparedWorldCounts {
			if pass.Counts[name] != count*(copies+1) {
				t.Errorf("the pass counts %d %s, want %d", pass.Counts[name], name, count*(copies+1))
			}
		}
		sent = recorded.Sent
	})
	keyed := map[string]string{"table_copy_open": explaintest.AnyIndex}
	for _, table := range []string{"comments", "asks", "messages", "events", "comment_block_state", "ask_block_state", "comment_blocks", "ask_blocks",
		"comment_block_texts", "ask_block_texts", "post_body_history", "text_editions"} {
		keyed[table] = explaintest.AnyIndex
	}
	keys := explaintest.NewIndexKeys(w.database.Pool)
	for index, statement := range sent {
		for _, mode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainBuffered(t, t.Context(), w.database.Pool, statement, mode, "json")
			if forbidden, _ := explaintest.UnprobedReads(t, keys, plan, keyed); len(forbidden) > 0 {
				t.Errorf("statement %d under %s reads other than by a key:\n\t%s\n%s", index, mode, strings.Join(forbidden, "\n\t"), statement.SQL)
			}
		}
	}
}

// TestTextEditionsCompareWordsSavedAgain has editions that changed no part and whose words were then saved
// again. The old tables have the time of the last save alone, and the follow wrote that of the first.
func TestTextEditionsCompareWordsSavedAgain(t *testing.T) {
	t.Parallel()
	w := &comparedWorld{editionsWorld: newEditionsWorld(t), ids: map[string]string{}, names: map[string]string{}}
	w.post("spaces", "A")
	w.edit("spaces", "A ")
	w.edit("spaces", "A ")
	w.edit("spaces", "A ")
	w.post("read anew", "A")
	w.save(func(s *editionsSave) {
		s.exec(`update comment_block_state set revision = 2 where comment_id = $1`, w.ids["read anew"])
	})
	w.edit("read anew", "A")
	swapped := w.ask("swapped", "Q", "a", "b")
	for _, labels := range [][]string{{"b", "a"}, {"a", "b"}, {"b", "a"}} {
		w.save(func(s *editionsSave) { s.rewordAsk(swapped, "Q", labels...) })
	}
	order := w.ask("order", "Q", "a", "b")
	w.save(func(s *editionsSave) { s.rewordAsk(order, "Q", "b", "a") })
	w.save(func(s *editionsSave) { s.rewordAsk(order, "Q", "b", "a") })

	w.expect("words saved again", "comment", w.ids["spaces"], `1 e1 here b1:1/1="A" until bob @1`, `2 - next "A " until bob`, `3 - next "A " until bob`, `4 e2 item b1:1/1="A" @2`)
	compare := func(what string, earlier int64, want ...string) {
		t.Helper()
		w.rolledBack(func(tx pgx.Tx) {
			pass := w.pass(tx, wholeTextEditionsComparison, nil)
			w.want(what, w.lines(pass.Differs), want)
			if pass.Counts["times_of_an_earlier_save"] != earlier {
				t.Errorf("%s: the counts are %v, want %d times of an earlier save", what, pass.Counts, earlier)
			}
		})
	}
	compare("as the follow wrote them", 3)
	at := func(name, time string) {
		w.exec(`update text_editions e set at = `+time+` where $1 in (e.comment_id, e.ask_id) and words_in = 'item'`, w.ids[name])
	}
	edited := `(select (v.payload ->> 'edited_at')::timestamptz from events v where v.type = 'comment.edited' and v.payload ->> 'id' = e.comment_id::text order by v.id limit 1)`
	at("spaces", edited+` + interval '1 second'`)
	compare("the time of the second save", 3)
	w.exec(`update events set payload = payload || '{"body": "", "body_truncated": true}' where payload ->> 'id' = $1`, w.ids["spaces"])
	compare("the time of a save whose event has not all its words", 3)
	w.exec(`update events set payload = payload - 'body_truncated' where payload ->> 'id' = $1`, w.ids["spaces"])
	compare("the time of a save of other words", 2, "comment spaces at")
	at("spaces", edited+` + interval '1 microsecond'`)
	at("order", `(select edited_at + interval '1 microsecond' from asks a where a.id = e.ask_id)`)
	at("read anew", `(select created_at + interval '1 microsecond' from comments c where c.id = e.comment_id)`)
	compare("times that no save had", 0, "ask order at", "comment read anew at", "comment spaces at")
	at("order", `(select edited_at - interval '300 milliseconds' from asks a where a.id = e.ask_id)`)
	compare("a question's time between two saves", 0, "ask order at", "comment read anew at", "comment spaces at")
	at("order", `(select b.at from text_editions b where b.ask_id = e.ask_id and b.number = 1)`)
	compare("a question's time that is that of the edition before", 0, "ask order at", "comment read anew at", "comment spaces at")

	at("swapped", `(select b.at from text_editions b where b.ask_id = e.ask_id and b.number = 2)`)
	compare("a question's time that is that of an earlier run of the same words", 0, "ask order at", "ask swapped at", "comment read anew at", "comment spaces at")

	w.exec(`delete from text_editions`)
	if _, err := w.fill(); err != nil {
		t.Fatal(err)
	}
	compare("as the fill wrote them", 0)
}
