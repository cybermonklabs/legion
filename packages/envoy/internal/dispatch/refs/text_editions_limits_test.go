package refs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestTextEditionsLeavesWhatTakesLongToTheJob has each count that the time of a follow grows with, at its
// limit and one above. A save holds the lock of its issue while its commit follows a text, and so does the
// fill. Both copy the text at the limit and leave the other one to the job, which copies it whole.
func TestTextEditionsLeavesWhatTakesLongToTheJob(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	reworded := func(s *editionsSave, id, end string, times int) {
		for time := range times {
			s.reword(id, "A"+strings.Repeat(end, time+1))
		}
		s.index(id)
	}
	for _, text := range []struct {
		what, mark string
		most       int
		first      func() string
		last       func(s *editionsSave, id string, many int) string
	}{
		{"parts of a comment", "parts", 2000, nil, func(s *editionsSave, _ string, many int) string {
			id := s.post(manyParts("A", many-1))
			s.index(id)
			return id
		}},
		{"parts of a comment, most of them removed", "parts", 2000, func() (id string) {
			w.save(func(s *editionsSave) { id = s.post(manyParts("A", 1899)); s.index(id) })
			w.save(func(s *editionsSave) { s.reword(id, "A"); s.index(id) })
			return id
		}, func(s *editionsSave, id string, many int) string {
			s.reword(id, "A"+strings.Repeat("\n\nnew", many-1900))
			s.index(id)
			return id
		}},
		{"wordings between two editions of a comment", "correction_id", 20, func() (id string) {
			w.save(func(s *editionsSave) { id = s.post("A"); s.index(id) })
			return id
		}, func(s *editionsSave, id string, many int) string {
			reworded(s, id, "B", many)
			return id
		}},
		{"wordings of the first edition of a comment", "correction_id", 20, nil, func(s *editionsSave, _ string, many int) string {
			id := s.post("A")
			reworded(s, id, "\n", many)
			return id
		}},
		{"parts of a comment that come back", "part_made", 0, func() (id string) {
			w.save(func(s *editionsSave) { id = s.post("A\n\nB"); s.index(id) })
			w.save(func(s *editionsSave) { s.reword(id, "A"); s.index(id) })
			return id
		}, func(s *editionsSave, id string, many int) string {
			s.reword(id, "A\n\n"+[]string{"C", "B"}[many])
			s.index(id)
			return id
		}},
		{"missing editions of a question", "revision", 20, nil, func(s *editionsSave, _ string, many int) string {
			ask := s.open("Q", "a", "b")
			for edition := range many - 1 {
				s.rewordAsk(ask, "Q"+strconv.Itoa(edition), "a", "b")
			}
			return ask.ID
		}},
		{"events of a question", "words_event", 300, nil, func(s *editionsSave, _ string, many int) string {
			ask := s.open("Q", "a", "b")
			s.exec(`insert into events (issue_key, seq, type, actor, payload, notify, created_at)
				select issue_key, seq + n, 'ask.resolved', actor, payload, false, created_at
				from events cross join generate_series(1, $2::integer) n where payload ->> 'id' = $1`, ask.ID, many-2)
			w.events += many
			s.rewordAsk(ask, "Q2", "a", "b")
			return ask.ID
		}},
		{"parts of a question, most of them gone", "parts", 100, nil, func(s *editionsSave, _ string, many int) string {
			options := make([]string, many-1)
			for index := range options {
				options[index] = "option " + strconv.Itoa(index)
			}
			ask := s.open("Q", options...)
			s.rewordAsk(ask, "Q", options[0])
			return ask.ID
		}},
	} {
		for _, by := range []string{"a save", "the fill"} {
			for many, mark := range map[int]string{text.most: "", text.most + 1: "to_build " + text.mark} {
				var id string
				if text.first != nil {
					id = text.first()
				}
				if by == "a save" {
					w.save(func(s *editionsSave) { id = text.last(s, id, many) })
				} else {
					w.before(func() { w.save(func(s *editionsSave) { id = text.last(s, id, many) }) })
					if err := w.fill(); err != nil {
						t.Fatal(err)
					}
				}
				if got := w.marks(id); got != mark {
					t.Errorf("%s of a text with %d %s leaves the mark %q, want %q", by, many, text.what, got, mark)
				}
				w.again()
				w.requireEqual(fmt.Sprintf("after %s of a text with %d %s, and the job,", by, many, text.what))
			}
		}
	}
}

// TestTextEditionsReadsEachEventOfAQuestionOnce counts how often a follow takes an event of a question
// apart. Once for each event and each edition would be a square of the edits, and each event has the whole
// question.
func TestTextEditionsReadsEachEventOfAQuestionOnce(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	w.exec(`create sequence events_read`)
	w.exec(`alter function text_editions_ask_event(jsonb) rename to text_editions_ask_event_counted`)
	w.exec(`create function text_editions_ask_event(payload jsonb, out keys text[], out keys_sum text, out sorted_sum text, out answered_by text) language plpgsql as $$
		begin
			perform nextval('events_read');
			select said.* into keys, keys_sum, sorted_sum, answered_by from text_editions_ask_event_counted(payload) said;
		end $$`)
	for _, editions := range []int{5, 20, 60} {
		w.exec(`select setval('events_read', 1, false)`)
		w.save(func(s *editionsSave) {
			ask := s.open("Q", "a", "b")
			for edition := range editions - 1 {
				s.rewordAsk(ask, "Q"+strconv.Itoa(edition), "a", "b")
			}
		})
		w.again()
		if got, want := w.read(`select (nextval('events_read') - 1)::text`)[0], strconv.Itoa(editions+editions-1); got != want {
			t.Errorf("the follow read events %s times for a question with %d editions, want %s: each one, and once more that of each earlier edition", got, editions, want)
		}
	}
	w.requireEqual("at the end")
}

// TestTextEditionsReadsFewWordsForEachPart counts the characters that the search for the places of the
// parts looks at. A long part that is read in one piece must leave nothing of it to look at for each of the
// short parts in front of it.
func TestTextEditionsReadsFewWordsForEachPart(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	for _, statement := range []string{
		`create schema counted`, `create sequence counted.characters minvalue 0`,
		`create function counted.rtrim(words text, signs text) returns text language plpgsql as $$
			begin
				perform setval('counted.characters', nextval('counted.characters') + length(words));
				return pg_catalog.rtrim(words, signs);
			end $$`,
		`create function counted.rtrim(words bytea, signs bytea) returns bytea language plpgsql as $$
			begin
				perform setval('counted.characters', nextval('counted.characters') + octet_length(words));
				return pg_catalog.rtrim(words, signs);
			end $$`,
		`alter function text_editions_comment_parts(uuid, text, integer, text_editions) set search_path = counted, pg_catalog, public, pg_temp`,
	} {
		w.exec(statement)
	}
	const long, short, piece = 32_000, 200, 64
	for what, ends := range map[string][2]string{
		"with a line break at its end":          {"", strings.Repeat("b", long) + "\n"},
		"without one":                           {"", strings.Repeat("b", long)},
		"whose last part is mostly white space": {"<details>\n\n", "b" + strings.Repeat(" ", long-1) + "\n"},
	} {
		body := ends[0] + strings.Repeat("a", long) + "\n\n" + strings.Repeat("x\n\n", short) + ends[1]
		w.exec(`select setval('counted.characters', 0)`)
		w.save(func(s *editionsSave) { s.index(s.post(body)) })
		characters, err := strconv.Atoi(w.read(`select last_value::text from counted.characters`)[0])
		if err != nil {
			t.Fatal(err)
		}
		if most := 6*long + 2*short*piece; characters < 2*long || characters > most {
			t.Errorf("a comment %s: the follow looked at %d characters, want at least those of the long paragraphs and at most %d", what, characters, most)
		}
	}
	w.requireEqual("at the end")
}

// TestAStepOfTheFillOfTextEditionsEndsWhenItsTimeIsOver: each text may take as long as a save may wait, so
// a step that went on with the next one could take that time for each text of its owner.
func TestAStepOfTheFillOfTextEditionsEndsWhenItsTimeIsOver(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	w.before(func() {
		w.save(func(s *editionsSave) {
			s.index(s.post("A"))
			s.index(s.post("B"))
			s.open("Q", "a")
			s.direct("C")
			s.direct("D")
		})
	})
	for _, fill := range []struct {
		time time.Duration
		want []int
	}{{time.Nanosecond, []int{1, 1, 1, 1, 1}}, {time.Hour, []int{3, 2}}} {
		w.exec(`delete from text_editions`)
		var place json.RawMessage
		var steps []int
		for done := false; !done; {
			if err := w.step(func(tx pgx.Tx) (err error) {
				next, texts, ended, err := (&TextEditions{fillTime: fill.time}).Fill(t.Context(), tx, place)
				if place, done = next, ended; texts > 0 {
					steps = append(steps, texts)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		if !slices.Equal(steps, fill.want) {
			t.Errorf("the steps of %s copied %v texts, want %v", fill.time, steps, fill.want)
		}
		w.requireEqual("after the steps of " + fill.time.String())
	}
}

// TestTheJobOfTextEditionsGoesOnWithoutATextThatIsTooSlow has a question of an issue and a comment without
// an owner that take 20 seconds to copy. The fill and the later tries stop them and do every other text.
func TestTheJobOfTextEditionsGoesOnWithoutATextThatIsTooSlow(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	var quick, slow []string
	w.before(func() {
		w.save(func(s *editionsSave) {
			for range 2 {
				owned := s.post("A")
				s.index(owned)
				quick = append(quick, owned, s.open("Q", "a").ID, s.direct("B"))
			}
			slow = []string{s.open("Slow?", "a").ID, s.direct("slow")}
		})
	})
	w.exec(`create function slow_edition() returns trigger language plpgsql as $$ begin perform pg_sleep(20); return new; end $$`)
	w.exec(`create trigger slow_edition before insert on text_editions for each row when (new.ask_id = '` + slow[0] + `' or new.comment_id = '` + slow[1] + `') execute function slow_edition()`)
	var logged bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logged, nil))
	job := w.database.NewTableCopyJob(TextEditionsCopy, &TextEditions{log: log, hold: time.Second}, log, clock.Real(), 0)
	for more := true; more; {
		var err error
		if more, err = job.Step(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range append(quick, slow...) {
		mark := ""
		if slices.Contains(slow, id) {
			mark = "to_build slow"
		}
		named := regexp.MustCompile(`took too long for a text" copy=text_editions text="\w+ ` + id).MatchString(logged.String())
		if got := w.marks(id); got != mark || named != (mark != "") {
			t.Errorf("the text %s has the mark %q, and the log names it: %t, want the mark %q\n%s", id, got, named, mark, logged.String())
		}
	}
	if copied := w.read(`select coalesce(ask_id, comment_id)::text from text_editions`); len(copied) != len(quick) {
		t.Errorf("text_editions has the texts %q, want one edition of each of %q", copied, quick)
	}
	w.exec(`drop trigger slow_edition on text_editions`)
	w.again()
	w.requireEqual("once both texts are fast")
}

// TestTextEditionsComparesATextAgainBeforeItHoldsIt: to compare a large text takes longer than a save may
// wait. So the comparison runs beside a save of its owner, and the answer under the lock holds only for
// the text that it compared.
func TestTextEditionsComparesATextAgainBeforeItHoldsIt(t *testing.T) {
	t.Parallel()
	for _, change := range []struct {
		what  string
		equal bool
		make  func(s *editionsSave, id string)
	}{
		{"a save of another text", true, func(s *editionsSave, _ string) { s.index(s.post("other")) }},
		{"an edit of the text", false, func(s *editionsSave, id string) { s.reword(id, "B"); s.index(id) }},
		{"a change of its editions alone", false, func(s *editionsSave, id string) {
			s.exec(`update text_editions set part_from = '{1}' where comment_id = $1`, id)
		}},
	} {
		w := newEditionsWorld(t)
		var id string
		w.save(func(s *editionsSave) { id = s.post("A"); s.index(id) })
		item := store.OpenTableCopyItem{Kind: "comment", ID: id, Why: store.TableCopyDiffers}
		copied := &TextEditions{}
		w.save(func(s *editionsSave) {
			w.requireWaits("the lock that the job asks for", func(ctx context.Context, tx pgx.Tx) error {
				_, err := copied.Equal(ctx, tx, item)
				return err
			})
			if copied.compared == nil {
				t.Errorf("%s: nothing was compared before the job asked for the lock", change.what)
			}
			change.make(s, id)
		})
		if err := w.step(func(tx pgx.Tx) error {
			equal, err := copied.Equal(t.Context(), tx, item)
			if equal != change.equal {
				t.Errorf("after %s the text counts as equal: %t, want %t", change.what, equal, change.equal)
			}
			return err
		}); err != nil {
			t.Error(err)
		}
	}
}

// TestAComparisonOfTextEditionsThatRanIntoTheTimeLimitTakesASmallerBatch: a batch that is too large for
// the time limit of a statement would come again as it is, and the comparison would never end.
func TestAComparisonOfTextEditionsThatRanIntoTheTimeLimitTakesASmallerBatch(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	w.save(func(s *editionsSave) {
		for range 3 {
			s.index(s.post("A"))
		}
	})
	copied := &TextEditions{compareSize: 4}
	compare := func(limit string) (compared store.TableCopyCompared, err error) {
		err = w.step(func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `select set_config('statement_timeout', $1, true)`, limit); err != nil {
				return err
			}
			compared, err = copied.Compare(t.Context(), tx, []byte(`{"kind": "comment"}`))
			return err
		})
		return compared, err
	}
	for _, size := range []int{2, 1, 1} {
		w.save(func(s *editionsSave) {
			s.exec(`lock table comment_block_state`)
			if _, err := compare("100ms"); !store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
				t.Fatalf("a batch beside the lock answers %v, want the time limit", err)
			}
		})
		if copied.compareSize != size {
			t.Errorf("the next batch takes %d texts, want %d", copied.compareSize, size)
		}
	}
	compared, err := compare("30s")
	if err != nil {
		t.Fatal(err)
	}
	if compared.Done || compared.Counts["comments"] != 1 {
		t.Errorf("the batch after the lock compared %v, want one of three comments", compared.Counts)
	}
}
