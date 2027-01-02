package refs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (w *linkWorld) linkBlocks(t *testing.T, text linkedText, prefix string, from, to int) {
	t.Helper()
	source, err := textLinkSourceOf(text.Kind)
	if err != nil {
		t.Fatal(err)
	}
	version, one := "", ""
	if text.Kind == "artifact" {
		version, one = ", created_version", ", 1"
	}
	w.save(t, `insert into `+source.links+` (`+source.item+`, block_id, from_node, to_kind, to_id`+version+`)
		select $1, 'b' || n, '', 'issue', $2 || '-' || n`+one+` from generate_series($3::int, $4::int) n`, text.ID, prefix, from, to)
}

func (w *linkWorld) linkWholeText(t *testing.T, text linkedText, prefix string, from, to int) {
	t.Helper()
	w.save(t, `insert into refs (from_kind, from_id, to_kind, to_id) select $1, $2, 'issue', $3 || '-' || n from generate_series($4::int, $5::int) n`, text.Kind, text.ID, prefix, from, to)
}

func (w *linkWorld) copiedRows(t *testing.T, text linkedText, prefix string) (rows int) {
	t.Helper()
	if err := w.database.Pool.QueryRow(t.Context(), `select count(*) from text_links where from_kind = $1 and from_id = $2 and to_id like $3 || '-%'`, text.Kind, text.ID, prefix).Scan(&rows); err != nil {
		t.Fatalf("count the rows of %s %s: %v", text.Kind, text.ID, err)
	}
	return rows
}

func (w *linkWorld) requireEqualAfterTheJob(t *testing.T, when string) {
	t.Helper()
	w.mustRun(t)
	w.requireEqual(t, when)
}

// A save of a text with more than 2,000 links, or with more rows in text_links, copies nothing.
//
// Control: without the limit, a save writes or deletes every row of the text at its commit.
func TestASaveLeavesALargeTextToTheJob(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	comment := w.texts[4]
	w.linkBlocks(t, comment, "BIG", 1, 2000)
	if rows, open := w.copiedRows(t, comment, "BIG"), w.open(t); rows != 2000 || len(open) > 0 {
		t.Errorf("a save with 2,000 links left %d rows and %q in table_copy_open, want each link and no mark", rows, open)
	}
	mark := []string{"comment " + comment.ID + " to_build large"}
	for _, save := range []struct {
		name       string
		write      func()
		rows, then int
	}{
		{"one more link", func() { w.linkBlocks(t, comment, "BIG", 2001, 2001) }, 2000, 2001},
		{"all links but ten go", func() {
			w.save(t, `delete from comment_block_refs where comment_id = $1 and block_id !~ '^b.$|^b10$'`, comment.ID)
		}, 2001, 10},
	} {
		save.write()
		if rows, open := w.copiedRows(t, comment, "BIG"), w.open(t); rows != save.rows || !slices.Equal(open, mark) {
			t.Errorf("%s: the save left %d rows and %q in table_copy_open, want the %d from before and %q", save.name, rows, open, save.rows, mark)
		}
		w.requireEqualAfterTheJob(t, save.name)
		if rows := w.copiedRows(t, comment, "BIG"); rows != save.then {
			t.Errorf("%s: the job left %d rows, want %d", save.name, rows, save.then)
		}
	}
}

// A trigger makes the copy of each text take 0.3 s, so the half second of a commit ends with the second text at the latest.
//
// Control: without the limit, the commit copies all eight texts, and so it does with one that looks at each text alone.
func TestTheTextsOfOneCommitShareHalfASecond(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	w.save(t, `create function slow_link() returns trigger language plpgsql as $$ begin perform pg_sleep(0.3); return new; end $$`)
	w.save(t, `create trigger slow_link before insert on text_links for each row execute function slow_link()`)
	for _, target := range []string{"LNK-1", "LNK-2"} {
		tx := w.begin(t)
		for _, text := range w.texts {
			w.exec(t, tx, `insert into refs (from_kind, from_id, to_kind, to_id) values ($1, $2, 'issue', $3)`, text.Kind, text.ID, target)
		}
		w.commit(t, tx)
		var copied, left int
		if err := w.database.Pool.QueryRow(t.Context(), `select (select count(*) from text_links where to_id = $1), (select count(*) from table_copy_open where why = 'to_build' and detail = 'commit')`, target).Scan(&copied, &left); err != nil {
			t.Fatal(err)
		}
		if copied < 1 || copied > 2 || copied+left != len(w.texts) {
			t.Errorf("a commit with %d texts copied %d of them and left %d to the job, want one or two copied and each other one left", len(w.texts), copied, left)
		}
		w.requireEqualAfterTheJob(t, "after the job copied the others")
	}
}

// Each copy of an old table adds its time to the same setting, so a commit that fills two new tables has half a second in
// all. The setting ends with the transaction.
func TestTheCopiesOfOneCommitAddUpTheirTime(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	comment := w.texts[4]
	for _, c := range []struct {
		spent  string
		copied bool
	}{{"500.125", false}, {"499.125", true}, {"", true}} {
		w.save(t, `delete from refs`)
		w.mustRun(t)
		tx := w.begin(t)
		if c.spent != "" {
			w.exec(t, tx, `select set_config('dispatch.table_copies_spent', $1, true)`, c.spent)
		}
		w.exec(t, tx, `insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', $1, 'issue', 'LNK-1')`, comment.ID)
		w.exec(t, tx, `set constraints all immediate`)
		var more bool
		if err := tx.QueryRow(t.Context(), `select current_setting('dispatch.table_copies_spent')::numeric > coalesce(nullif($1, ''), '0')::numeric`, c.spent).Scan(&more); err != nil {
			t.Fatal(err)
		}
		w.commit(t, tx)
		mark := []string{"comment " + comment.ID + " to_build commit"}
		if c.copied {
			mark = nil
		}
		if rows, open := w.copiedRows(t, comment, "LNK"), w.open(t); (rows == 1) != c.copied || more != c.copied || !slices.Equal(open, mark) {
			t.Errorf("with %q ms spent before, the save left %d rows and %q in table_copy_open and added its time: %t, want a copy: %t", c.spent, rows, open, more, c.copied)
		}
	}
}

// A transaction that changes the links of many texts in turn queues a call for each row, because a text has left
// dispatch.text_links_queued by the time of its next row. Each call after the half second finds the mark there.
func TestATransactionMarksATextOnce(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	comment := w.texts[4]
	mark := `select ctid || ' ' || why || ' ' || detail || ' ' || (at = now()) from table_copy_open`
	tx := w.begin(t)
	w.exec(t, tx, `select set_config('dispatch.table_copies_spent', '501', true)`)
	var marks []string
	for _, target := range []string{"LNK-1", "LNK-2"} {
		w.exec(t, tx, `set constraints all deferred`)
		w.exec(t, tx, `insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', $1, 'issue', $2)`, comment.ID, target)
		w.exec(t, tx, `set constraints all immediate`)
		marks = append(marks, linesIn(t, tx, mark)...)
	}
	if len(marks) != 2 || marks[0] != marks[1] || !strings.HasSuffix(marks[0], " to_build commit true") {
		t.Errorf("the two calls of a transaction left the marks %q, want the first one untouched by the second", marks)
	}
	w.exec(t, tx, `update table_copy_open set why = 'failed', detail = 'a refusal'`)
	w.exec(t, tx, `set constraints all deferred`)
	w.exec(t, tx, `delete from refs where from_id = $1`, comment.ID)
	w.exec(t, tx, `set constraints all immediate`)
	if after := linesIn(t, tx, `select why || ' ' || detail from table_copy_open`); !slices.Equal(after, []string{"to_build commit"}) {
		t.Errorf("a call after a failed one left the marks %q, want to_build commit", after)
	}
	w.commit(t, tx)
	next := w.begin(t)
	w.exec(t, next, `select set_config('dispatch.table_copies_spent', '501', true)`)
	w.exec(t, next, `insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', $1, 'issue', 'LNK-1')`, comment.ID)
	w.exec(t, next, `set constraints all immediate`)
	if after := linesIn(t, next, `select why || ' ' || detail || ' ' || (at = now()) from table_copy_open`); !slices.Equal(after, []string{"to_build commit true"}) {
		t.Errorf("a call of the next transaction left the marks %q, want its own time", after)
	}
}

// A step deletes 5,000 rows at most, and changes and adds 5,000 at most together. The next one goes on with the
// same text at once. A save between two steps changes what is left to do.
//
// Control: without the limit, the first step does the whole text, and with one limit for the changes and another for the
// additions it writes 6,000 rows.
func TestTheJobCopiesALargeTextInParts(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	w.mustRun(t)
	document := w.texts[1]
	w.linkWholeText(t, document, "OLD", 1, 6000)
	w.requireEqualAfterTheJob(t, "the first links")
	w.save(t, `delete from refs where from_id = $1`, document.ID)
	w.linkWholeText(t, document, "NEW", 1, 6000)
	job := w.newJob()
	step := func(old, written int, want ...string) {
		t.Helper()
		if more, err := job.Step(t.Context()); err != nil || !more {
			t.Fatalf("a step of the job ended with %t, %v", more, err)
		}
		if gotOld, gotNew, open := w.copiedRows(t, document, "OLD"), w.copiedRows(t, document, "NEW"), w.open(t); gotOld != old || gotNew != written || !slices.Equal(open, want) {
			t.Errorf("text_links holds %d old and %d new rows, and table_copy_open %q, want %d, %d and %q", gotOld, gotNew, open, old, written, want)
		}
	}
	mark := "artifact " + document.ID + " to_build large"
	step(1000, 5000, mark)
	w.save(t, `delete from refs where from_id = $1 and to_id in (select to_id from text_links where from_id = $1::uuid and to_id like 'NEW-%' limit 10)`, document.ID)
	step(0, 5990)
	w.requireEqual(t, "after both parts")

	w.save(t, `update refs set created_at = '2026-10-01Z' where from_id = $1 and to_id in (select to_id from refs where from_id = $1 order by to_id limit 3000)`, document.ID)
	w.linkWholeText(t, document, "MORE", 1, 3000)
	job = w.newJob()
	for _, want := range []struct {
		written int
		open    []string
	}{{5000, []string{mark}}, {6000, nil}} {
		if more, err := job.Step(t.Context()); err != nil || !more {
			t.Fatalf("a step of the job ended with %t, %v", more, err)
		}
		var changed int
		if err := w.database.Pool.QueryRow(t.Context(), `select count(*) from text_links where from_id = $1 and created_at = '2026-10-01Z'`, document.ID).Scan(&changed); err != nil {
			t.Fatal(err)
		}
		if added, open := w.copiedRows(t, document, "MORE"), w.open(t); changed+added != want.written || !slices.Equal(open, want.open) {
			t.Errorf("text_links holds %d changed and %d added rows, and table_copy_open %q, want %d together and %q", changed, added, open, want.written, want.open)
		}
	}
	w.requireEqual(t, "after links changed and others came")
}

// PostgreSQL takes the text for a small one here, because it read the tables while they were empty or has
// not read them at all.
//
// Control: a nested loop over the two lists of 12,000 links runs into the limit of each step. In the second
// case a merge join does so too, because it matches the links by to_kind alone.
func TestTheJobCopiesALargeTextThatTheStatisticsTakeForASmallOne(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name               string
		analyzed, inBlocks bool
	}{
		{"the tables were empty when PostgreSQL read them", true, true},
		{"PostgreSQL has not read the tables and refs alone names the links", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newLinkWorld(t)
			w.mustRun(t)
			for _, table := range append([]string{"text_links"}, oldLinkTables...) {
				w.save(t, `alter table `+table+` set (autovacuum_enabled = off)`)
				if c.analyzed {
					w.save(t, `analyze `+table)
				}
			}
			document := w.texts[1]
			for _, prefix := range []string{"OLD", "NEW"} {
				w.save(t, `delete from block_refs`)
				w.save(t, `delete from refs`)
				if c.inBlocks {
					w.linkBlocks(t, document, prefix, 1, 12000)
				}
				w.linkWholeText(t, document, prefix, 1, 12000)
				w.mustRun(t)
				if rows := w.copiedRows(t, document, prefix); rows != 12000 {
					t.Errorf("text_links holds %d rows %s, want 12,000", rows, prefix)
				}
			}
			w.requireEqual(t, "after both rounds")
		})
	}
}

// Control: without enable_seqscan = off, a follow with these plans reads four tables from end to end.
func TestTheFollowOfTextLinksReadsNoTableWhole(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	w.mustRun(t)
	w.save(t, `vacuum analyze text_links, refs, block_refs, comment_block_refs, ask_block_refs, document_blocks, graph_tuples, graph_nodes, events, table_copy_open`)
	w.withoutTriggers(t, func() {
		for _, text := range w.texts {
			w.linkBlocks(t, text, "NEW", 1, 3)
			w.linkWholeText(t, text, "NEW", 2, 5)
		}
	})
	tx := w.begin(t)
	w.exec(t, tx, `set local plan_cache_mode = force_generic_plan`)
	whole := func() (scans map[string]int) {
		if err := tx.QueryRow(t.Context(), `select coalesce(json_object_agg(relname, seq_scan) filter (where seq_scan > 0), '{}') from pg_stat_xact_user_tables`).Scan(&scans); err != nil {
			t.Fatal(err)
		}
		return scans
	}
	for _, call := range []string{`select text_links_large($1, $2)`, `select text_links_follow($1, $2, false)`} {
		for _, text := range w.texts {
			before := whole()
			w.exec(t, tx, call, text.Kind, text.ID)
			if after := whole(); !maps.Equal(before, after) {
				t.Errorf("%s of the %s %s read a table whole: %v before it, %v after it", call, text.Kind, text.ID, before, after)
			}
		}
	}
	w.commit(t, tx)
	w.requireEqual(t, "after each text was followed")
}

// A trigger makes each row of the two slow texts take longer than a step may hold a text. One of them has an
// owner, and the other one is a direct comment.
//
// Control: a fill without the limit holds each text until its rows are written, and one that ends at the
// limit never comes to the texts behind it.
func TestTheJobGoesOnWithoutATextThatIsTooSlow(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	w.save(t, `create function slow_link() returns trigger language plpgsql as $$ begin perform pg_sleep(20); return new; end $$`)
	w.save(t, `create trigger slow_link before insert on text_links for each row when (new.to_id like 'SLOW-%') execute function slow_link()`)
	slow := []linkedText{w.texts[4], w.texts[7]}
	w.withoutTriggers(t, func() {
		for _, text := range w.texts {
			w.linkWholeText(t, text, "LNK", 1, 1)
		}
		for _, text := range slow {
			w.linkWholeText(t, text, "SLOW", 1, 1)
		}
	})
	var logged bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logged, nil))
	w.links = NewTextLinks(log)
	job := w.database.NewTableCopyJob(TextLinksCopy, w.links, log, clock.Real(), 0)
	for more := true; more; {
		var err error
		if more, err = job.Step(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for _, text := range w.texts {
		line := `took too long for a text" copy=text_links text="` + text.Kind + " " + text.ID
		if strings.Contains(logged.String(), line) != slices.Contains(slow, text) {
			t.Errorf("the log of the fill has to name the two slow texts and no other one, and is wrong for %s %s:\n%s", text.Kind, text.ID, logged.String())
		}
	}
	want := []string{"comment " + slow[0].ID + " to_build slow", "comment " + slow[1].ID + " to_build slow"}
	slices.Sort(want)
	if open := w.open(t); !slices.Equal(open, want) {
		t.Errorf("table_copy_open holds %q, want %q", open, want)
	}
	for _, text := range w.texts {
		if rows := w.copiedRows(t, text, "LNK"); (rows == 1) == slices.Contains(slow, text) {
			t.Errorf("text_links holds %d rows of %s %s", rows, text.Kind, text.ID)
		}
	}
	w.save(t, `drop trigger slow_link on text_links`)
	w.requireEqualAfterTheJob(t, "once both texts are fast")
}

// The texts before were cheap, so the next batch is a large one, and each of its texts takes 0.3 seconds or more.
//
// Control: with the limit of a single text, the step copies all three at once and holds them for that long.
func TestABatchOfSeveralTextsHoldsThemForHalfASecond(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		place func(w *linkWorld) string
		texts func(w *linkWorld) []linkedText
	}{
		{"of an issue", func(w *linkWorld) string {
			return `{"walk": "issues", "owner": "LNK-1", "kind": "artifact", "id": "` + w.texts[0].ID + `", "size": 500}`
		}, func(w *linkWorld) []linkedText { return []linkedText{w.texts[2], w.texts[4], w.texts[6]} }},
		{"without an owner", func(*linkWorld) string {
			return `{"walk": "texts", "kind": "comment", "size": 500}`
		}, func(w *linkWorld) []linkedText {
			texts := []linkedText{w.texts[7]}
			for range 2 {
				texts = append(texts, linkedText{"comment", w.lines(t, `insert into comments (direct_session_id, author, body) values ('s1', '{"kind":"user","id":"alice"}', 'cites') returning id::text`)[0]})
			}
			return texts
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			w := newLinkWorld(t)
			texts := test.texts(w)
			w.withoutTriggers(t, func() {
				for _, text := range texts {
					w.linkWholeText(t, text, "LNK", 1, 1)
				}
			})
			w.save(t, `create or replace function public.text_links_large(of_kind text, of_id uuid) returns boolean language plpgsql
				as $$ begin perform pg_sleep(0.3); return false; end $$`)
			step := w.begin(t)
			next, copied, _, err := w.links.Fill(t.Context(), step, []byte(test.place(w)))
			if err != nil {
				t.Fatal(err)
			}
			var before, after textLinksFillPlace
			if err := errors.Join(json.Unmarshal([]byte(test.place(w)), &before), json.Unmarshal(next, &after)); err != nil {
				t.Fatal(err)
			}
			if before.Size = 1; copied != 0 || !reflect.DeepEqual(after, before) {
				t.Errorf("the step copied %d texts and goes on at %+v, want none and %+v", copied, after, before)
			}
			w.commit(t, step)
			w.save(t, `update table_copies set copied_at = null, place = jsonb_build_object('fill', $2::jsonb) where copy = $1`, TextLinksCopy, string(next))
			w.mustRun(t)
			w.requireEqual(t, "after the steps behind it")
			for _, text := range texts {
				if rows := w.copiedRows(t, text, "LNK"); rows != 1 {
					t.Errorf("text_links holds %d rows of %s %s, want 1", rows, text.Kind, text.ID)
				}
			}
		})
	}
}

// A direct comment has no owner, so the limit of a whole step does not count how long the fill holds it while an edit
// of it waits. Neither of the two slow statements runs into the limit alone.
//
// Control: a fill that limits each statement for itself holds the comment for both and copies it.
func TestTheStatementsThatHoldADirectCommentShareOneLimit(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	w.links.hold = time.Second
	direct := w.texts[7]
	w.withoutTriggers(t, func() { w.linkWholeText(t, direct, "LNK", 1, 1) })
	w.save(t, `create or replace function public.text_links_large(of_kind text, of_id uuid) returns boolean language plpgsql
		as $$ begin perform pg_sleep(0.6); return false; end $$`)
	batch, started := w.begin(t), time.Now()
	next, texts, _, err := w.links.Fill(t.Context(), batch, []byte(`{"walk": "texts", "kind": "comment"}`))
	if err != nil {
		t.Fatal(err)
	}
	var place textLinksFillPlace
	if err := json.Unmarshal(next, &place); err != nil {
		t.Fatal(err)
	}
	if want := []store.OpenTableCopyItem{leftToAgain(direct, "slow")}; texts != 0 || !slices.Equal(place.Left, want) {
		t.Fatalf("the batch copied %d texts and leaves %v, want %v", texts, place.Left, want)
	}
	w.save(t, `update comments set body = 'edited' where id = $1`, direct.ID)
	if waited := time.Since(started); waited > 3*time.Second {
		t.Errorf("an edit of the comment waited %s for the fill, longer than a save may wait", waited)
	}
}

// Control: a fill that gives the copy a limit of its own copies the document after 1.2 seconds, one that queues it before the
// limit begins queues it twice, and one that leaves the limit of the document on ends the statement behind it.
func TestTheQueueAndTheCopyOfADocumentShareOneLimit(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name              string
		hold, queue, copy time.Duration
		left              string
	}{
		{"longer than the limit together", time.Second, 600 * time.Millisecond, 600 * time.Millisecond, "slow"},
		{"just within the limit", 4 * time.Second, 0, 2500 * time.Millisecond, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			w := newLinkWorld(t)
			w.links.hold = test.hold
			document := w.texts[1]
			w.withoutTriggers(t, func() { w.linkBlocks(t, document, "LNK", 9, 9) })
			w.save(t, `delete from refs_forms_owed`)
			w.save(t, `create sequence queued`)
			w.save(t, fmt.Sprintf(`create function slow_queue() returns trigger language plpgsql as $$ begin perform nextval('public.queued'), pg_sleep(%f); return new; end $$`, test.queue.Seconds()))
			w.save(t, `create trigger slow_queue before insert on refs_forms_owed for each row execute function slow_queue()`)
			w.save(t, fmt.Sprintf(`create or replace function public.text_links_large(of_kind text, of_id uuid) returns boolean language plpgsql
				as $$ begin perform pg_sleep(%f); return false; end $$`, test.copy.Seconds()))
			step := w.begin(t)
			next, texts, _, err := w.links.Fill(t.Context(), step, []byte(`{"walk": "documents"}`))
			if err != nil {
				t.Fatal(err)
			}
			var place textLinksFillPlace
			if err := json.Unmarshal(next, &place); err != nil {
				t.Fatal(err)
			}
			var want []store.OpenTableCopyItem
			if test.left != "" {
				want = append(want, leftToAgain(document, test.left))
			}
			if texts != 1-len(want) || !slices.Equal(place.Left, want) {
				t.Errorf("the step copied %d texts and leaves %v, want %v", texts, place.Left, want)
			}
			if queued := w.lines(t, `select last_value::text from queued where is_called`); !slices.Equal(queued, []string{"1"}) {
				t.Errorf("the step queued the document %q times, want once", queued)
			}
			w.exec(t, step, `select pg_sleep(2)`)
		})
	}
}

// Control: a fill that lets the function leave the large texts marks both in one transaction.
func TestTheWalkWithoutOwnersLeavesEachLargeTextToAStepOfItsOwn(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	gone := []linkedText{{"comment", "00000000-0000-4000-8000-00000000000a"}, {"comment", "00000000-0000-4000-8000-00000000000b"}}
	w.withoutTriggers(t, func() {
		for _, text := range gone {
			w.linkWholeText(t, text, "BIG", 1, 2001)
		}
	})
	batch := w.begin(t)
	next, texts, _, err := w.links.Fill(t.Context(), batch, []byte(`{"walk": "texts", "kind": "comment", "size": 2}`))
	if err != nil {
		t.Fatal(err)
	}
	var place textLinksFillPlace
	if err := json.Unmarshal(next, &place); err != nil {
		t.Fatal(err)
	}
	if want := []store.OpenTableCopyItem{leftToAgain(gone[0], "large"), leftToAgain(gone[1], "large")}; texts != 0 || !slices.Equal(place.Left, want) {
		t.Errorf("the batch copied %d texts and leaves %v, want %v", texts, place.Left, want)
	}
	var marks int
	if err := batch.QueryRow(t.Context(), `select count(*) from table_copy_open`).Scan(&marks); err != nil || marks > 0 {
		t.Errorf("the batch itself marked %d texts (%v), want none", marks, err)
	}
	if err := batch.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.requireEqualAfterTheJob(t, "after the job copied both")
}
