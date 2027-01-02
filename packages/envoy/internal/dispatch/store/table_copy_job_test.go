//go:build testhooks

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
	"github.com/sjawhar/envoy/internal/dispatch/store/tablecopytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type probeCopy struct {
	calls   []string
	onCall  func()
	fill    func(ctx context.Context, tx pgx.Tx, place string) (next string, texts int, done bool, err error)
	again   func(ctx context.Context, tx pgx.Tx, item OpenTableCopyItem) (bool, error)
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

func (c *probeCopy) Again(ctx context.Context, tx pgx.Tx, item OpenTableCopyItem) (bool, error) {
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
			again:   func(context.Context, pgx.Tx, OpenTableCopyItem) (bool, error) { return false, nil },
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

func (p *tableCopyProbe) steps() *tablecopytest.Steps {
	p.t.Helper()
	return tablecopytest.Of(p.t, p.database.Pool, "probe", func() tablecopytest.Job { return p.newJob() })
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
		{name: "two texts of one batch differ", batches: [2]TableCopyCompared{{Differs: []OpenTableCopyItem{comment("c1"), comment("c2")}}},
			unequal: "c1", calls: walk + "|equal c1|equal c2", open: "c1 differs words"},
	} {
		run := func(t *testing.T, comparison func(probe *tableCopyProbe)) {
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
			comparison(probe)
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
		}
		t.Run(test.name, func(t *testing.T) {
			run(t, func(probe *tableCopyProbe) {
				probe.tick("the comparison", tableCopyIdleWait, strings.Split(test.calls, "|")...)
			})
		})
		t.Run(test.name+", and the process ends behind each step", func(t *testing.T) {
			run(t, func(probe *tableCopyProbe) {
				if err := probe.steps().Run(probe.t.Context()); err != nil {
					probe.t.Fatal(err)
				}
			})
		})
	}
}

// TestATableCopyTriesItsOpenTextsAgainBetweenItsBatches: c6 and c7 run into the time limit, so the tries
// after the first one wait ten minutes and then an hour. c7 waits without a statement: the end of a hold that
// cancels one closes the connection, and PostgreSQL can then still hold the row of the copy at the next step.
func TestATableCopyTriesItsOpenTextsAgainBetweenItsBatches(t *testing.T) {
	t.Parallel()
	probe := newTableCopyProbe(t)
	for id, why := range map[string]string{
		"c1": "failed", "c2": "to_build", "c3": "differs", "c4": "to_build", "c5": "to_build", "c6": "to_build", "c7": "to_build",
	} {
		probe.exec(`insert into table_copy_open (copy, kind, id, why, detail) values ('probe', 'comment', $1, $2, '')`, id, why)
	}
	parts := 0
	probe.again = func(ctx context.Context, tx pgx.Tx, item OpenTableCopyItem) (bool, error) {
		if item.ID == "c1" {
			_, err := tx.Exec(ctx, `select 'the secret words of a person'::int`)
			return false, fmt.Errorf("copy the text: %w", err)
		}
		if item.ID == "c5" {
			_, err := tx.Exec(ctx, `update table_copy_open set why = 'failed', detail = '23514 to_id' where id = $1`, item.ID)
			return false, err
		}
		if item.ID == "c6" {
			_, err := tx.Exec(ctx, `select set_config('statement_timeout', '10ms', true)`)
			if err == nil {
				_, err = tx.Exec(ctx, `select pg_sleep(10)`)
			}
			return false, fmt.Errorf("copy the text: %w", err)
		}
		if item.ID == "c7" {
			_, err := HoldOwner(ctx, tx, IssueOwner("PROBE-1"))
			if err == nil {
				<-ctx.Done()
				err = ctx.Err()
			}
			return false, fmt.Errorf("copy the text: %w", err)
		}
		if item.ID == "c4" && parts < 2 {
			parts++
			return true, nil
		}
		return false, CloseTableCopyOpen(ctx, tx, "probe", item)
	}
	batches := 0
	probe.fill = func(context.Context, pgx.Tx, string) (string, int, bool, error) {
		batches++
		probe.now.Advance(tableCopyIdleWait / 2)
		return `1`, 1, batches == 11, nil
	}
	probe.job.budget, probe.job.longest = time.Hour, 200*time.Millisecond
	probe.compare = func(string) (TableCopyCompared, error) {
		return TableCopyCompared{Done: true, Waits: true}, nil
	}
	probe.tick("one tick", tableCopyIdleWait,
		"again c1", "fill ", "again c2", "fill 1", "again c4", "fill 1", "again c4", "fill 1", "again c4", "fill 1", "again c5", "fill 1",
		"again c6", "fill 1", "again c7", "fill 1", "fill 1", "fill 1", "again c1", "fill 1", "again c5", "compare ", "equal c3")
	probe.now.Advance(tableCopySlowAgain - 5*tableCopyIdleWait/2 - time.Second)
	probe.tick("just before ten minutes", tableCopyIdleWait, "again c1", "again c5")
	probe.now.Advance(tableCopyIdleWait)
	probe.tick("after ten minutes", tableCopyIdleWait, "again c1", "again c5", "again c6", "again c7")
	probe.now.Advance(tableCopySlowLater - time.Second)
	probe.tick("just before an hour", tableCopyIdleWait, "again c1", "again c5")
	probe.now.Advance(tableCopyIdleWait)
	probe.tick("after an hour", tableCopyIdleWait, "again c1", "again c5", "again c6", "again c7")
	logged := probe.logged.String()
	for _, want := range []string{"22P02:1", "23514 to_id:1", "57014:1", "held too long:1", "last=\"comment c7\"",
		`took too long for a text" copy=probe text="comment c6"`, `took too long for a text" copy=probe text="comment c7"`} {
		if !strings.Contains(logged, want) {
			t.Errorf("the log has to name a text and the code of each error, and lacks %q:\n%s", want, logged)
		}
	}
	if strings.Contains(logged, "secret") {
		t.Errorf("the log holds a word of a text:\n%s", logged)
	}
}

// TestATableCopyFillsBesideASteadyStreamOfOpenTexts: behind each text that the job copies, a save leaves it
// the next one.
func TestATableCopyFillsBesideASteadyStreamOfOpenTexts(t *testing.T) {
	t.Parallel()
	probe := newTableCopyProbe(t)
	const leave = `insert into table_copy_open (copy, kind, id, why, detail) values ('probe', 'comment', $1, 'to_build', '')`
	probe.exec(leave, "c10")
	left := 10
	probe.again = func(ctx context.Context, tx pgx.Tx, item OpenTableCopyItem) (bool, error) {
		probe.now.Advance(time.Second)
		left++
		if _, err := tx.Exec(ctx, leave, fmt.Sprintf("c%d", left)); err != nil {
			return false, err
		}
		return false, CloseTableCopyOpen(ctx, tx, "probe", item)
	}
	batches := 0
	probe.fill = func(context.Context, pgx.Tx, string) (string, int, bool, error) {
		batches++
		return fmt.Sprint(batches), 1, batches == 3, nil
	}
	probe.job.budget = 4 * time.Second
	probe.tick("one tick", tableCopyTickWait, "again c10", "fill ", "again c11", "fill 1", "again c12", "fill 2", "again c13")
	probe.row(`copied_at is not null`, "t")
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
	ended, steps := make(chan error, 1), probe.steps()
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
	go func() { ended <- steps.Run(ctx) }()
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

// A step waits for the lock of the owner of c1, which a save has. Meanwhile its work becomes other work,
// because another process did it or because the text moved. A later try asks for that lock before it reads
// anything. So it may not go on with the other work, and the step that does it holds no lock of an owner
// while it waits.
//
// Control: a job that lets a later try do whatever it finds does c2 and marks it under the lock of c1, and a
// turn that remembers two owners holds the first one while it waits for the second.
func TestAStepOfATableCopyDoesNoOtherWorkUnderTheLockThatItWaitedFor(t *testing.T) {
	t.Parallel()
	const differs = `insert into table_copy_open (copy, kind, id, why, detail) values ('probe', 'comment', 'c1', 'differs', ''); ` +
		`update table_copies set copied_at = now(), place = '{"comparing": true, "mark": {}}'`
	for _, test := range []struct{ name, before, change, then string }{
		{"another process did the batch of the fill, and the next one has another owner",
			`update table_copies set place = '{"fill": "c1"}'`,
			`update table_copies set place = '{"fill": "c2"}'`, "advisory"},
		{"another process copied the open text, and the next one has another owner",
			`update table_copies set copied_at = now(); insert into table_copy_open (copy, kind, id, why, detail) values ('probe', 'comment', 'c1', 'to_build', ''), ('probe', 'comment', 'c2', 'to_build', '')`,
			`delete from table_copy_open where id = 'c1'`, "advisory"},
		{"another process copied the open text, and the next one has the same owner",
			`update table_copies set copied_at = now(); insert into table_copy_open (copy, kind, id, why, detail) values ('probe', 'comment', 'c1', 'to_build', ''), ('probe', 'comment', 'c1b', 'to_build', '')`,
			`delete from table_copy_open where id = 'c1'`, ""},
		{"another process ended the fill and found that c2 differs",
			`update table_copies set place = '{"fill": "c1"}'`,
			`update table_copies set copied_at = now(), place = '{"comparing": true, "mark": {}, "differs": [{"kind": "comment", "id": "c2", "why": "differs", "detail": ""}]}'`, "transactionid"},
		{"the text that differs moves to an owner whose lock a save has", differs,
			`update owned set owner = (select owner from owned where text = 'c2') where text = 'c1'`, "advisory"},
		{"the text that differs moves to an owner whose lock is free", differs,
			`update owned set owner = 'PROBE-3' where text = 'c1'`, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			probe := newTableCopyProbe(t)
			limits := quickTurns
			limits.GiveWay, limits.Round, limits.Partial = time.Millisecond, time.Hour, time.Hour
			turns := probe.database.Pool.turns
			turns.mu.Lock()
			turns.limits = limits
			turns.mu.Unlock()
			probe.exec(`create table owned (text text primary key, owner text not null)`)
			for _, owner := range []string{"PROBE-1", "PROBE-2"} {
				probe.exec(`insert into owned values ($1, $2)`, IssueOwner(owner).LockKey(), owner)
			}
			probe.exec(`update owned set text = 'c' || place.number from (select text as was, row_number() over (order by pg_catalog.hashtext(text)) as number from owned) place where text = was`)
			probe.exec(`insert into owned select 'c1b', owner from owned where text = 'c1'`)
			probe.exec(test.before)
			hold := func(ctx context.Context, tx pgx.Tx, text string) error {
				var owner string
				if err := tx.QueryRow(ctx, `select owner from owned where text = $1`, text).Scan(&owner); err != nil {
					return err
				}
				_, err := HoldOwner(ctx, tx, IssueOwner(owner))
				return err
			}
			const held = `select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and granted`
			tried := ""
			work := func(ctx context.Context, tx pgx.Tx, text string) error {
				var before, now int
				if err := tx.QueryRow(ctx, held).Scan(&before); err != nil {
					return err
				}
				if before > 0 && tried != text {
					t.Errorf("a try does %s under the lock that the step asked for to do %s", text, tried)
				}
				tried = text
				if err := hold(ctx, tx, text); err != nil {
					return err
				}
				if err := tx.QueryRow(ctx, held).Scan(&now); err != nil || now != 1 {
					t.Errorf("the step does %s with the locks of %d owners (%v), want its own one", text, now, err)
				}
				return nil
			}
			probe.fill = func(ctx context.Context, tx pgx.Tx, place string) (string, int, bool, error) {
				return place, 1, true, work(ctx, tx, strings.Trim(place, `"`))
			}
			probe.again = func(ctx context.Context, tx pgx.Tx, item OpenTableCopyItem) (bool, error) {
				return false, work(ctx, tx, item.ID)
			}
			probe.equal = func(ctx context.Context, tx pgx.Tx, item OpenTableCopyItem) (bool, error) {
				return true, work(ctx, tx, item.ID)
			}
			saves := map[string]pgx.Tx{}
			for _, text := range []string{"c1", "c2"} {
				save, err := probe.database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer save.Rollback(context.Background())
				if _, err := save.Exec(ctx, `set local idle_in_transaction_session_timeout = 0`); err != nil {
					t.Fatal(err)
				}
				if err := hold(ctx, save, text); err != nil {
					t.Fatal(err)
				}
				saves[text] = save
			}
			if test.then == "transactionid" {
				if err := MarkTableCopyOpen(ctx, saves["c2"], "probe", []OpenTableCopyItem{{Kind: "comment", ID: "c2", Why: TableCopyFailed}}); err != nil {
					t.Fatal(err)
				}
			}
			waits := func(what, text, locktype string) (holds int) {
				t.Helper()
				testwait.Eventually(t, what, func() bool {
					err := probe.database.Pool.QueryRow(ctx, `
						select (select count(*) from pg_locks held where held.pid = waits.pid and held.locktype = 'advisory' and held.granted)
						from pg_locks waits join pg_stat_activity activity on activity.pid = waits.pid and activity.datname = current_database()
						where not waits.granted and waits.locktype = $1 and (waits.locktype <> 'advisory'
							or waits.objid::bigint = (select pg_catalog.hashtext('issue:' || owner)::bigint & 4294967295 from owned where text = $2))`, locktype, text).Scan(&holds)
					if err != nil && !errors.Is(err, pgx.ErrNoRows) {
						t.Fatal(err)
					}
					return err == nil
				})
				return holds
			}
			ended := make(chan error, 1)
			go func() {
				for {
					if more, err := probe.job.Step(ctx); err != nil || !more {
						ended <- err
						return
					}
				}
			}()
			waits("the step to wait for the owner of c1", "c1", "advisory")
			probe.exec(test.change)
			if err := saves["c1"].Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if test.then != "" {
				if holds := waits("the job to wait for the save of c2", "c2", test.then); holds > 0 {
					t.Errorf("the step holds %d locks of owners while it waits for the save of c2", holds)
				}
			}
			if err := saves["c2"].Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the job behind both saves", ended); err != nil {
				t.Errorf("the job behind both saves: %v", err)
			}
		})
	}
}

// TestAStepOfATableCopyThatHoldsASaveTooLongIsNotStored: the limit counts from the lock of an owner, so a
// step can prepare its work before it for as long as it needs.
func TestAStepOfATableCopyThatHoldsASaveTooLongIsNotStored(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name          string
		before, under time.Duration
		place         string
	}{
		{"it holds the owner for longer", 0, 300 * time.Millisecond, `{}`},
		{"control: it takes the same time before the lock", 300 * time.Millisecond, 0, `{"fill": "c1", "texts": 1}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			probe := newTableCopyProbe(t)
			probe.job.longest = 200 * time.Millisecond
			probe.fill = func(ctx context.Context, tx pgx.Tx, _ string) (string, int, bool, error) {
				if _, err := tx.Exec(ctx, `select pg_sleep($1)`, test.before.Seconds()); err != nil {
					return "", 0, false, err
				}
				if _, err := HoldOwner(ctx, tx, IssueOwner("PROBE-1")); err != nil {
					return "", 0, false, err
				}
				_, err := tx.Exec(ctx, `select pg_sleep($1)`, test.under.Seconds())
				return `"c1"`, 1, false, err
			}
			_, err := probe.job.Step(t.Context())
			if ended := (*HoldEndedError)(nil); errors.As(err, &ended) != (test.under > 0) || ended == nil && err != nil {
				t.Errorf("the step ended with %v", err)
			}
			probe.row(`place`, test.place)
		})
	}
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
		probe.again = func(ctx context.Context, tx pgx.Tx, item OpenTableCopyItem) (bool, error) {
			if err := holdOwner(ctx, tx); err != nil {
				return false, err
			}
			return false, CloseTableCopyOpen(ctx, tx, "probe", item)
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

type stepOfATest func(ctx context.Context) error

func (s stepOfATest) Step(ctx context.Context) (bool, error) { return false, s(ctx) }

// Control: a helper that reads the place under another key than the one that the job writes, or that does not
// see who marked a text, lets the steps pass that break a rule.
func TestTheStepsOfATestRefuseAJobThatBreaksARule(t *testing.T) {
	t.Parallel()
	place := func(place tableCopyPlace) string {
		t.Helper()
		written, err := json.Marshal(place)
		if err != nil {
			t.Fatal(err)
		}
		return `update table_copies set place = '` + string(written) + `'`
	}
	mark := `insert into table_copy_open (copy, kind, id, why, detail) select 'probe', 'comment', 'c' || n, 'to_build', '' from generate_series(1, %d) n`
	for _, rule := range []struct{ name, step, refusal string }{
		{"equal while its place says that it is not", place(tableCopyPlace{Unequal: true}) + `, compared_at = now()`, "keeps compared_at"},
		{"not equal as its place says", place(tableCopyPlace{Unequal: true}), ""},
		{"equal", place(tableCopyPlace{}) + `, compared_at = now()`, ""},
		{"two marks in one transaction", fmt.Sprintf(mark, 2), "marked more than one text: comment c1, comment c2"},
		{"one mark", fmt.Sprintf(mark, 1), ""},
	} {
		t.Run(rule.name, func(t *testing.T) {
			t.Parallel()
			probe := newTableCopyProbe(t)
			steps := tablecopytest.Of(t, probe.database.Pool, "probe", func() tablecopytest.Job {
				return stepOfATest(func(ctx context.Context) error {
					_, err := probe.database.Pool.Exec(ctx, rule.step)
					return err
				})
			})
			_, err := steps.Take(t.Context())
			if rule.refusal == "" && err != nil || rule.refusal != "" && (err == nil || !strings.Contains(err.Error(), rule.refusal)) {
				t.Errorf("the step answers %v, want a refusal that says %q", err, rule.refusal)
			}
		})
	}
}

func TestATableCopyIsComparedAnewOnceNoOtherBuildServes(t *testing.T) {
	t.Parallel()
	probe := newTableCopyProbe(t)
	probe.tick("the release before", tableCopyIdleWait, "fill ", "compare ")
	probe.row(isCompared, "t")

	alone := false
	begin := func() {
		probe.job = probe.newJob().CompareAnewOnceAlone("next", func(context.Context, Queryer) (bool, error) { return alone, nil })
	}
	begin()
	probe.tick("while the build before serves", tableCopyIdleWait)
	probe.row(isCompared, "t")

	alone = true
	probe.compare = func(string) (TableCopyCompared, error) { return TableCopyCompared{Waits: true, Done: true}, nil }
	probe.tick("once this build serves alone", tableCopyIdleWait, "compare ")
	probe.row(isCompared, "f")

	probe.compare = func(string) (TableCopyCompared, error) { return TableCopyCompared{Done: true}, nil }
	probe.now.Advance(tableCopyCompareAgain)
	begin()
	probe.tick("a later process of this build", tableCopyIdleWait, "compare ")
	probe.row(isCompared, "t")
	begin()
	probe.tick("and another one", tableCopyIdleWait)
}
