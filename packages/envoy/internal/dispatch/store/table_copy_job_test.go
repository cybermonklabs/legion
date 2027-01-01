package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type probeCopy struct {
	calls   []string
	onCall  func()
	fill    func(ctx context.Context, tx pgx.Tx, place string) (next string, texts int, done bool, err error)
	again   func(ctx context.Context, tx pgx.Tx, item OpenTableCopyItem) error
	compare func(place string) (TableCopyCompared, error)
	equal   func(ctx context.Context, tx pgx.Tx, item OpenTableCopyItem) (bool, error)
}

func (c *probeCopy) called(call string) {
	c.calls = append(c.calls, call)
	if c.onCall != nil {
		c.onCall()
	}
}

func (c *probeCopy) Fill(ctx context.Context, tx pgx.Tx, place json.RawMessage) (json.RawMessage, int, bool, error) {
	c.called("fill " + string(place))
	next, texts, done, err := c.fill(ctx, tx, string(place))
	return json.RawMessage(next), texts, done, err
}

func (c *probeCopy) Again(ctx context.Context, tx pgx.Tx, item OpenTableCopyItem) error {
	c.called("again " + item.ID)
	return c.again(ctx, tx, item)
}

func (c *probeCopy) Compare(_ context.Context, _ pgx.Tx, place json.RawMessage) (TableCopyCompared, error) {
	c.called("compare " + string(place))
	return c.compare(string(place))
}

func (c *probeCopy) Equal(ctx context.Context, tx pgx.Tx, item OpenTableCopyItem) (bool, error) {
	c.called("equal " + item.ID)
	return c.equal(ctx, tx, item)
}

type tableCopyProbe struct {
	*probeCopy
	t        *testing.T
	database *Store
	now      *clocktest.Fake
	logged   *bytes.Buffer
	job      *TableCopyJob
}

func newTableCopyProbe(t *testing.T) *tableCopyProbe {
	t.Helper()
	probe := &tableCopyProbe{
		t: t, database: openTestStore(t), now: clocktest.New(time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)), logged: &bytes.Buffer{},
		probeCopy: &probeCopy{
			fill:    func(context.Context, pgx.Tx, string) (string, int, bool, error) { return `"end"`, 0, true, nil },
			again:   func(context.Context, pgx.Tx, OpenTableCopyItem) error { return nil },
			compare: func(string) (TableCopyCompared, error) { return TableCopyCompared{Done: true}, nil },
			equal:   func(context.Context, pgx.Tx, OpenTableCopyItem) (bool, error) { return true, nil },
		},
	}
	probe.exec(`create table probe (id int primary key)`)
	probe.exec(`insert into table_copies (copy) values ('probe')`)
	probe.job = probe.newJob()
	return probe
}

func (p *tableCopyProbe) newJob() *TableCopyJob {
	return p.database.NewTableCopyJob("probe", p.probeCopy, slog.New(slog.NewTextHandler(p.logged, nil)), p.now, 0)
}

func (p *tableCopyProbe) exec(sql string, arguments ...any) {
	p.t.Helper()
	if _, err := p.database.Pool.Exec(p.t.Context(), sql, arguments...); err != nil {
		p.t.Fatalf("%s: %v", sql, err)
	}
}

func (p *tableCopyProbe) tick(what string, wait time.Duration, calls ...string) {
	p.t.Helper()
	p.calls = nil
	if got := p.job.tick(p.t.Context()); got != wait || !reflect.DeepEqual(p.calls, calls) {
		p.t.Fatalf("%s: the tick called %q and waits %s, want %q and %s\n%s", what, p.calls, got, calls, wait, p.logged)
	}
}

func (p *tableCopyProbe) row(columns, want string) {
	p.t.Helper()
	var got string
	if err := p.database.Pool.QueryRow(p.t.Context(), `select concat_ws(' ', `+columns+`) from table_copies where copy = 'probe'`).Scan(&got); err != nil {
		p.t.Fatal(err)
	}
	if got != want {
		p.t.Fatalf("%s of the copy is %q, want %q\n%s", columns, got, want, p.logged)
	}
}

const isCompared = `compared_at is not null`

func TestATableCopyFillsThenComparesAndThenComparesEachDay(t *testing.T) {
	t.Parallel()
	probe := newTableCopyProbe(t)
	probe.fill = func(ctx context.Context, tx pgx.Tx, place string) (string, int, bool, error) {
		batch := map[string]int{"": 1, "1": 2, "2": 3}[place]
		_, err := tx.Exec(ctx, `insert into probe select generate_series($1::int, $2::int)`, batch*10_000, batch*10_000+5_999)
		return fmt.Sprint(batch), 6_000, batch == 3, err
	}
	rowsKnown := func(want int) {
		t.Helper()
		var known int
		if err := probe.database.Pool.QueryRow(t.Context(), `select reltuples::int from pg_class where oid = 'probe'::regclass`).Scan(&known); err != nil {
			t.Fatal(err)
		}
		if known != want {
			t.Fatalf("PostgreSQL knows of %d rows in the new table, want %d", known, want)
		}
	}
	probe.job.budget = 0
	probe.tick("the first batch", tableCopyTickWait, "fill ")
	rowsKnown(-1)
	probe.row(`copy_started_at is not null, copied_at is null`, "t t")
	probe.now.Advance(time.Minute)
	probe.tick("the batch that passes 10,000 texts", tableCopyTickWait, "fill 1")
	rowsKnown(-1)
	probe.tick("the step behind it", tableCopyTickWait)
	rowsKnown(12_000)
	probe.tick("the last batch", tableCopyTickWait, "fill 2")
	probe.tick("the step behind the last batch", tableCopyTickWait)
	rowsKnown(18_000)
	probe.row(`copied_at - copy_started_at, compare_started_at is null`, "00:01:00 t")

	probe.job.budget = tableCopyTickBudget
	probe.compare = func(place string) (TableCopyCompared, error) {
		return TableCopyCompared{Next: json.RawMessage(`7`), Done: place == "7", Counts: map[string]int64{"texts": 2, "skipped": 1}}, nil
	}
	probe.tick("the first comparison, which begins as the fill ends", tableCopyIdleWait, "compare ", "compare 7")
	probe.row(isCompared+`, counts`, `t {"texts": 4, "skipped": 2}`)
	probe.now.Advance(tableCopyCompareEvery - time.Second)
	probe.tick("within the day", tableCopyIdleWait)
	probe.now.Advance(time.Second)
	probe.tick("a day later", tableCopyIdleWait, "compare ", "compare 7")
	probe.row(isCompared+`, counts`, `t {"texts": 4, "skipped": 2}`)

	probe.exec(`update table_copies set compared_at = null`)
	probe.tick("just after a comparison, once a release emptied compared_at", tableCopyIdleWait)
	probe.now.Advance(tableCopyCompareAgain)
	probe.tick("a while after it", tableCopyIdleWait, "compare ", "compare 7")
	probe.row(isCompared, "t")
}

func TestATableCopyIsEqualOnlyAfterAWholePassWithNothingOpen(t *testing.T) {
	t.Parallel()
	const walk = "compare |compare 1"
	comment := func(id string) OpenTableCopyItem {
		return OpenTableCopyItem{Kind: "comment", ID: id, Detail: "words"}
	}
	for _, test := range []struct {
		name    string
		batches [2]TableCopyCompared
		before  map[string]string
		unequal string
		broken  string
		calls   string
		equal   bool
		open    string
	}{
		{name: "both sides are the same", calls: walk, equal: true},
		{name: "a text differs in the first batch", batches: [2]TableCopyCompared{{Differs: []OpenTableCopyItem{comment("c1")}}},
			unequal: "c1", calls: walk + "|equal c1", open: "c1 differs words"},
		{name: "a text that differs is the same once the job has its lock", batches: [2]TableCopyCompared{{Differs: []OpenTableCopyItem{comment("c1")}}},
			calls: walk + "|equal c1"},
		{name: "a text has to be read again", batches: [2]TableCopyCompared{{Waits: true}}, calls: walk},
		{name: "a save failed meanwhile", before: map[string]string{"c2": "failed"}, calls: "again c2|" + walk, open: "c2 failed 42703"},
		{name: "a text that differed is the same by now", before: map[string]string{"c1": "differs"}, calls: walk + "|equal c1", equal: true},
		{name: "one of two texts that differed is the same by now", before: map[string]string{"c1": "differs", "c2": "differs"}, unequal: "c1",
			calls: walk + "|equal c1|equal c2", open: "c1 differs 42703"},
		{name: "the job cannot compare one of the texts again", before: map[string]string{"c1": "differs", "c2": "differs"}, broken: "c1",
			calls: walk + "|equal c1|equal c2", open: "c1 differs 42703"},
		{name: "a text that is to be done again is no equal one", before: map[string]string{"c1": "to_build"}, calls: "again c1|" + walk, open: "c1 to_build 42703"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			probe := newTableCopyProbe(t)
			for id, why := range test.before {
				probe.exec(`insert into table_copy_open (copy, kind, id, why, detail) values ('probe', 'comment', $1, $2, '42703')`, id, why)
			}
			probe.exec(`update table_copies set copied_at = now(), compared_at = now()`)
			probe.compare = func(place string) (TableCopyCompared, error) {
				compared := test.batches[len(place)]
				compared.Next, compared.Done = json.RawMessage(`1`), place == "1"
				return compared, nil
			}
			probe.equal = func(ctx context.Context, tx pgx.Tx, item OpenTableCopyItem) (bool, error) {
				if item.ID != test.broken {
					return item.ID != test.unequal, nil
				}
				_, err := tx.Exec(ctx, `select 'the secret words of a person'::int`)
				return true, err
			}
			probe.tick("the comparison", tableCopyIdleWait, strings.Split(test.calls, "|")...)
			probe.row(isCompared, map[bool]string{true: "t", false: "f"}[test.equal])
			var open string
			if err := probe.database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(concat_ws(' ', id, why, detail), ', ' order by id), '') from table_copy_open`).Scan(&open); err != nil {
				t.Fatal(err)
			}
			if open != test.open {
				t.Errorf("open are %q, want %q", open, test.open)
			}
			logged := probe.logged.String()
			if named := strings.Contains(logged, "comment c1") && strings.Contains(logged, "22P02"); named != (test.broken != "") || strings.Contains(logged, "secret") {
				t.Errorf("the log names the text and the code of an error that it met, and no word of a text:\n%s", logged)
			}
		})
	}
}

func TestATableCopyTriesItsOpenTextsAgainBetweenItsBatches(t *testing.T) {
	t.Parallel()
	probe := newTableCopyProbe(t)
	for id, why := range map[string]string{"c1": "failed", "c2": "to_build", "c3": "differs", "c4": "to_build", "c5": "to_build"} {
		probe.exec(`insert into table_copy_open (copy, kind, id, why, detail) values ('probe', 'comment', $1, $2, '')`, id, why)
	}
	probe.again = func(ctx context.Context, tx pgx.Tx, item OpenTableCopyItem) error {
		if item.ID == "c1" {
			_, err := tx.Exec(ctx, `select 'the secret words of a person'::int`)
			return fmt.Errorf("copy the text: %w", err)
		}
		if item.ID == "c5" {
			return MarkTableCopyOpen(ctx, tx, "probe", []OpenTableCopyItem{{Kind: item.Kind, ID: item.ID, Why: TableCopyFailed, Detail: "23514 to_id"}})
		}
		return CloseTableCopyOpen(ctx, tx, "probe", item)
	}
	batches := 0
	probe.fill = func(context.Context, pgx.Tx, string) (string, int, bool, error) {
		batches++
		probe.now.Advance(tableCopyIdleWait / 2)
		return `1`, 1, batches == 3, nil
	}
	probe.job.budget = time.Hour
	probe.compare = func(string) (TableCopyCompared, error) {
		return TableCopyCompared{Done: true, Waits: true}, nil
	}
	probe.tick("one tick", tableCopyIdleWait,
		"again c1", "again c2", "again c4", "again c5", "fill ", "fill 1", "again c1", "again c5", "fill 1", "compare ", "equal c3")
	logged := probe.logged.String()
	for _, want := range []string{"22P02:1", "23514 to_id:1", "comment c5"} {
		if !strings.Contains(logged, want) {
			t.Errorf("the log has to name a text and the code of each error, and lacks %q:\n%s", want, logged)
		}
	}
	if strings.Contains(logged, "secret") {
		t.Errorf("the log holds a word of a text:\n%s", logged)
	}
}

// A save marks two texts that the comparison finds different, in the other order than the comparison
// found them, and holds its first mark until the job waits for it.
//
// Control: a job that marks both in one transaction holds the mark that the save needs next, and
// PostgreSQL ends one of the two with 40P01.
func TestAComparisonAndASaveThatMarkTheSameTextsBothGoOn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	probe := newTableCopyProbe(t)
	probe.exec(`update table_copies set copied_at = now()`)
	first, second := OpenTableCopyItem{Kind: "comment", ID: "c1", Detail: "words"}, OpenTableCopyItem{Kind: "comment", ID: "c2", Detail: "words"}
	probe.compare = func(string) (TableCopyCompared, error) {
		return TableCopyCompared{Differs: []OpenTableCopyItem{first, second}, Done: true}, nil
	}
	probe.equal = func(context.Context, pgx.Tx, OpenTableCopyItem) (bool, error) { return false, nil }
	save, err := probe.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer save.Rollback(context.Background())
	mark := func(item OpenTableCopyItem) {
		t.Helper()
		item.Why, item.Detail = TableCopyFailed, "23514"
		if err := MarkTableCopyOpen(ctx, save, "probe", []OpenTableCopyItem{item}); err != nil {
			t.Fatalf("the save marks %s: %v", item.ID, err)
		}
	}
	mark(second)
	ended := make(chan error, 1)
	go func() {
		for {
			if more, err := probe.job.Step(ctx); err != nil || !more {
				ended <- err
				return
			}
		}
	}()
	testwait.Eventually(t, "the job to wait for the mark of the save", func() bool {
		var waits bool
		if err := probe.database.Pool.QueryRow(ctx, `
			select exists (select from pg_stat_activity where datname = current_database() and cardinality(pg_blocking_pids(pid)) > 0)`).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits
	})
	mark(first)
	if err := save.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the job after the save", ended); err != nil {
		t.Errorf("the job after the save: %v", err)
	}
	probe.row(`(select string_agg(concat_ws(' ', id, why, detail), ', ' order by id) from table_copy_open)`, "c1 differs words, c2 failed 23514")
}

func TestATableCopyThatCannotRunWaits(t *testing.T) {
	t.Parallel()
	t.Run("another process runs a step", func(t *testing.T) {
		t.Parallel()
		probe := newTableCopyProbe(t)
		if err := pgx.BeginFunc(t.Context(), probe.database.Pool, func(tx pgx.Tx) error {
			_, err := HoldTableCopy(t.Context(), tx, "probe")
			probe.tick("beside another process", tableCopyIdleWait)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		probe.tick("once it is done", tableCopyIdleWait, "fill ", "compare ")
	})
	t.Run("two processes take steps in turn", func(t *testing.T) {
		t.Parallel()
		probe := newTableCopyProbe(t)
		probe.fill = func(ctx context.Context, tx pgx.Tx, place string) (string, int, bool, error) {
			batch := len(place)
			_, err := tx.Exec(ctx, `insert into probe values ($1)`, batch)
			return strings.Repeat("1", batch+1), 10, batch == 2, err
		}
		probe.compare = func(place string) (TableCopyCompared, error) {
			return TableCopyCompared{Next: json.RawMessage(`1`), Counts: map[string]int64{"texts": 15}, Done: place != ""}, nil
		}
		other := probe.newJob()
		jobs := []*TableCopyJob{probe.job, other}
		for number, step := range []string{"first batch", "second batch", "last batch", "analyze", "first comparison", "last comparison", "end"} {
			if more, err := jobs[number%2].Step(t.Context()); !more || err != nil {
				t.Fatalf("the step %s: %t, %v\n%q", step, more, err, probe.calls)
			}
		}
		if want := []string{"fill ", "fill 1", "fill 11", "compare ", "compare 1"}; !reflect.DeepEqual(probe.calls, want) {
			t.Errorf("the two jobs called %q, want %q", probe.calls, want)
		}
		probe.row(`(select string_agg(id::text, ',' order by id) from probe), place ->> 'texts', counts, `+isCompared, `0,1,2 30 {"texts": 30} t`)
	})
	t.Run("a save has the lock of the text", func(t *testing.T) {
		t.Parallel()
		probe := newTableCopyProbe(t)
		owner := IssueOwner("PROBE-1")
		holdOwner := func(ctx context.Context, tx pgx.Tx) error {
			_, err := HoldOwner(ctx, tx, owner)
			return err
		}
		probe.fill = func(ctx context.Context, tx pgx.Tx, _ string) (string, int, bool, error) {
			return `"end"`, 1, true, holdOwner(ctx, tx)
		}
		probe.again = func(ctx context.Context, tx pgx.Tx, item OpenTableCopyItem) error {
			if err := holdOwner(ctx, tx); err != nil {
				return err
			}
			return CloseTableCopyOpen(ctx, tx, "probe", item)
		}
		for _, step := range []struct{ name, open, call string }{
			{"again", `insert into table_copy_open (copy, kind, id, why, detail) values ('probe', 'comment', 'c1', 'failed', '23514')`, "again c1"},
			{"fill", ``, "fill "},
		} {
			if step.open != "" {
				probe.exec(step.open)
			}
			probe.calls = nil
			save, err := probe.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer save.Rollback(context.Background())
			if _, err := save.Exec(t.Context(), `set local idle_in_transaction_session_timeout = 0`); err != nil {
				t.Fatal(err)
			}
			if err := holdOwner(t.Context(), save); err != nil {
				t.Fatal(err)
			}
			tried := make(chan struct{}, 1)
			probe.onCall = func() {
				select {
				case tried <- struct{}{}:
				default:
				}
			}
			ended := make(chan error, 1)
			go func() {
				_, err := probe.job.Step(t.Context())
				ended <- err
			}()
			testwait.Receive(t, "the first try of "+step.name, tried)
			testwait.Eventually(t, "the row of the copy to be free while "+step.name+" waits", func() bool {
				return pgx.BeginFunc(t.Context(), probe.database.Pool, func(tx pgx.Tx) error {
					_, err := HoldTableCopy(t.Context(), tx, "probe")
					return err
				}) == nil
			})
			if err := save.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, step.name+" after the save", ended); err != nil {
				t.Errorf("%s after the save: %v", step.name, err)
			}
			for _, call := range probe.calls {
				if call != step.call {
					t.Errorf("a repeat of %s called %q", step.name, call)
				}
			}
		}
		probe.row(`place ->> 'texts', copied_at is not null, (select count(*) from table_copy_open)`, "1 t 0")
	})
	t.Run("the copy has no row", func(t *testing.T) {
		t.Parallel()
		probe := newTableCopyProbe(t)
		probe.exec(`delete from table_copies`)
		probe.tick("without the row", tableCopyIdleWait)
		if probe.logged.Len() > 0 {
			t.Errorf("the job logs a copy that ended: %s", probe.logged)
		}
	})
	t.Run("a batch fails", func(t *testing.T) {
		t.Parallel()
		probe := newTableCopyProbe(t)
		probe.exec(`update table_copies set place = '{"fill": 4}'`)
		probe.fill = func(ctx context.Context, tx pgx.Tx, _ string) (string, int, bool, error) {
			_, err := tx.Exec(ctx, `select 'the secret words of a person'::int`)
			return `5`, 1, true, err
		}
		probe.tick("the failing batch", tableCopyIdleWait, "fill 4")
		probe.fill = func(context.Context, pgx.Tx, string) (string, int, bool, error) {
			return `5`, 1, true, errors.New("no place")
		}
		probe.tick("the same batch again", tableCopyIdleWait, "fill 4")
		probe.row(`place, copied_at is null`, `{"fill": 4} t`)
		if logged := probe.logged.String(); !strings.Contains(logged, "22P02") || !strings.Contains(logged, "no place") || strings.Contains(logged, "secret") {
			t.Errorf("the log has to hold the code of the database's error and the job's own error, and no word of a text:\n%s", logged)
		}
	})
}
