package onesource_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/loadtest/onesource"
)

func paced(name onesource.Word, every time.Duration, take func(n int64) (time.Duration, error)) onesource.Pace {
	var asked atomic.Int64
	return onesource.Pace{
		Name: name, Every: every, Limits: onesource.Limits{P95: 300, P99: 1000},
		Ready: func(context.Context) (onesource.Timed, error) {
			n := asked.Add(1)
			return func(context.Context) (time.Duration, error) { return take(n) }, nil
		},
	}
}

func beside(t *testing.T, log io.Writer, paces ...onesource.Pace) *onesource.Beside {
	t.Helper()
	return &onesource.Beside{
		Log: onesource.NewLog(log, time.Now), Database: storetest.Open(t).Pool.Config().ConnConfig.Copy(), Paces: paces,
		Five: 5 * time.Minute, Processors: 1, Now: time.Now, Statements: map[string][]string{},
	}
}

func numberOf(t *testing.T, numbers []onesource.Number, name string) onesource.Number {
	t.Helper()
	for _, n := range numbers {
		if n.Name == name {
			return n
		}
	}
	t.Fatalf("no number %q", name)
	return onesource.Number{}
}

func TestAnHourGivesTheTimesOfEachRequestThatFellDueInIt(t *testing.T) {
	t.Parallel()
	var journal, log bytes.Buffer
	b := beside(t, &log,
		paced("even", 2*time.Second, func(n int64) (time.Duration, error) {
			if n <= 150 {
				return time.Hour, nil
			}
			return time.Duration(n%10+1) * 10 * time.Millisecond, nil
		}),
		paced("breaks", 10*time.Second, func(n int64) (time.Duration, error) {
			switch n % 4 {
			case 0:
				return time.Millisecond, errors.New("a planted word")
			case 1:
				return time.Hour, onesource.ErrLeftOut
			}
			return time.Millisecond, nil
		}))
	b.Paces = append(b.Paces, onesource.Pace{Name: "never", Every: 2 * time.Second, Limits: onesource.Limits{P95: 300, P99: 1000}, Ready: func(context.Context) (onesource.Timed, error) {
		return nil, onesource.ErrLeftOut
	}})
	b.Journal, b.Passes = &journal, []string{pass}
	marks := 0
	b.Mark = func(context.Context) error { marks++; return nil }
	synctest.Test(t, func(t *testing.T) {
		hour, err := b.Run(context.Background(), time.Now().Add(5*time.Minute), time.Now().Add(16*time.Minute))
		if err != nil || hour.Broken != "" {
			t.Fatalf("the hour ends with %v, broken %q", err, hour.Broken)
		}
		if n := numberOf(t, hour.Numbers, "p95 of even"); n.Value != 100 || n.Limit != 300 || n.Requests != 330 {
			t.Errorf("the p95 of even times from 10 to 100 ms is %+v; want 100 ms over the 330 requests of 11 minutes, and nothing of the warm-up", n)
		}
		if n := numberOf(t, hour.Numbers, "p99 of even"); n.Limit != 1000 {
			t.Errorf("the p99 is held to %v", n.Limit)
		}
		if hour.Middle["even"] != 50 {
			t.Errorf("the median is %v", hour.Middle["even"])
		}
		if n := numberOf(t, hour.Numbers, "p95 of breaks"); !n.Missed() || n.Requests != 50 {
			t.Errorf("a request in three failed, and the p95 is %+v; want a missed limit over 50 requests, without the 16 that were left out", n)
		}
		if slices.ContainsFunc(hour.Numbers, func(n onesource.Number) bool { return n.Subject == "never" }) || !slices.Equal(hour.Unread, []string{"p95 of never", "p99 of never"}) {
			t.Errorf("a list that no request of the hour read has to stand among those without a number, and there are %q", hour.Unread)
		}
		if !slices.Equal(hour.Unshared, []string{pass}) || !strings.Contains(log.String(), "a background pass did not run in this hour") {
			t.Errorf("the pass %s never ran, and named are %q", pass, hour.Unshared)
		}
		if marks != 2 || len(hour.Fives["p95 of even"]) != 2 {
			t.Errorf("%d marks and %d records; want 2 of each, the last one with the minute that is left", marks, len(hour.Fives["p95 of even"]))
		}
		lines := bytes.Split(bytes.TrimSpace(journal.Bytes()), []byte("\n"))
		var five onesource.Five
		if len(lines) != 2 || json.Unmarshal(lines[1], &five) != nil || five.LeftOut == 0 || len(five.Failed) != 1 || !five.To.Equal(hour.To) {
			t.Errorf("the journal holds %d lines, the last %+v", len(lines), five)
		}
	})
	if strings.Contains(log.String()+journal.String(), "planted") {
		t.Error("the words of a failed request came out")
	}
}

func TestAListThatMissedMostOfItsTurnsHasNoNumberAndOnlyOneListIsJudgedAlone(t *testing.T) {
	t.Parallel()
	leaves := func(of int64) func(int64) (time.Duration, error) {
		return func(n int64) (time.Duration, error) {
			if n%5 < of {
				return 0, onesource.ErrLeftOut
			}
			return time.Millisecond, nil
		}
	}
	b := beside(t, io.Discard, paced("mostly left out", 10*time.Second, leaves(3)), paced("mostly read", 10*time.Second, leaves(2)), paced(onesource.ControlSubject, 10*time.Second, leaves(0)))
	synctest.Test(t, func(t *testing.T) {
		hour, err := b.Run(context.Background(), time.Now(), time.Now().Add(10*time.Minute))
		if err != nil || hour.Broken != "" {
			t.Fatalf("the hour ends with %v, broken %q", err, hour.Broken)
		}
		if !slices.Equal(hour.Unread, []string{"p95 of mostly left out", "p99 of mostly left out"}) {
			t.Errorf("without a number stand %q", hour.Unread)
		}
		if n := numberOf(t, hour.Numbers, "p95 of mostly read"); n.Requests != 36 || !n.Beside {
			t.Errorf("a list that lost two requests of five is %+v; want the 36 others, beside its family", n)
		}
		if n := numberOf(t, hour.Numbers, "p95 of "+string(onesource.ControlSubject)); n.Beside {
			t.Errorf("the list that no route gives is not judged: %+v", n)
		}
	})
}

func TestWhatARequestNeedsFirstIsMadeBetweenTwoRequests(t *testing.T) {
	t.Parallel()
	var going atomic.Int64
	write := onesource.Pace{Name: "a write", Every: 10 * time.Second, Ready: func(context.Context) (onesource.Timed, error) {
		if time.Sleep(time.Second); going.Load() != 0 {
			t.Error("the next write is made ready while one is measured")
		}
		return func(context.Context) (time.Duration, error) {
			going.Add(1)
			defer going.Add(-1)
			time.Sleep(4 * time.Second)
			return 4 * time.Second, nil
		}, nil
	}}
	b := beside(t, io.Discard, write)
	synctest.Test(t, func(t *testing.T) {
		if hour, err := b.Run(context.Background(), time.Now(), time.Now().Add(5*time.Minute)); err != nil || hour.Broken != "" {
			t.Errorf("the hour ends with %v, broken %q", err, hour.Broken)
		}
	})
}

func TestAnHourWhoseLoadEndsEarlyIsBroken(t *testing.T) {
	t.Parallel()
	b := beside(t, io.Discard, paced("even", 2*time.Second, func(int64) (time.Duration, error) { return 200 * time.Millisecond, nil }))
	synctest.Test(t, func(t *testing.T) {
		cut := make(chan error, 1)
		b.Cut = cut
		time.AfterFunc(8*time.Minute, func() { cut <- errors.New("a planted word") })
		hour, err := b.Run(context.Background(), time.Now().Add(time.Minute), time.Now().Add(61*time.Minute))
		if err != nil || !strings.HasPrefix(hour.Broken, "the load ended early") || strings.Contains(hour.Broken, "planted") {
			t.Fatalf("the hour ends with %v, broken %q", err, hour.Broken)
		}
		if n := numberOf(t, hour.Numbers, "p95 of even"); n.Value != 200 || n.Requests != 150 || hour.To.Sub(hour.From) != 5*time.Minute {
			t.Errorf("the hour holds %+v over %v; want the one whole record before the cut", n, hour.To.Sub(hour.From))
		}
	})
}

func TestAnHourInWhichRequestsMissTheirTurnIsBroken(t *testing.T) {
	t.Parallel()
	slow := onesource.Pace{Name: "slow to make", Every: 10 * time.Second, Ready: func(context.Context) (onesource.Timed, error) {
		time.Sleep(30 * time.Second)
		return func(context.Context) (time.Duration, error) { return time.Millisecond, nil }, nil
	}}
	b := beside(t, io.Discard, slow)
	synctest.Test(t, func(t *testing.T) {
		hour, err := b.Run(context.Background(), time.Now(), time.Now().Add(5*time.Minute))
		if err != nil || !strings.Contains(hour.Broken, "slow to make missed their turn") {
			t.Errorf("the hour ends with %v, broken %q", err, hour.Broken)
		}
	})
}

func TestAnHourCountsTheTimeThatAStatementWaitsForALock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b := beside(t, io.Discard)
	owner, err := pgx.ConnectConfig(ctx, b.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close(ctx) }()
	mustExec(t, owner, `create table public.held (id int)`)
	waiter, err := pgx.ConnectConfig(ctx, b.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = waiter.Close(ctx) }()
	if err := onesource.Named(ctx, owner); err != nil {
		t.Skip("PostgreSQL counts no statements here: ", err)
	}
	mustExec(t, owner, `create extension if not exists pg_stat_statements`)
	if _, err := waiter.Prepare(ctx, "the count", `select count(*) from held`); err != nil {
		t.Fatal(err)
	}
	for range 300 {
		mustExec(t, waiter, "the count")
	}
	var raw []byte
	if err := owner.QueryRow(ctx, `explain (verbose, format json) select count(*) from held`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	plan, err := onesource.ReadPlan(raw)
	if err != nil {
		t.Fatal(err)
	}
	id := slices.Collect(func(yield func(string) bool) { yield(onesource.IDOf(plan)) })
	b.Statements["the count"] = id
	mustExec(t, owner, `begin`)
	mustExec(t, owner, `lock table held in access exclusive mode`)
	waited, marks := make(chan error, 1), 0
	var began time.Time
	var took time.Duration
	b.Five = time.Second
	b.Mark = func(context.Context) error {
		switch marks++; marks {
		case 1:
			began = time.Now()
			go func() {
				_, err := waiter.Exec(ctx, "the count")
				took = time.Since(began)
				waited <- err
			}()
		case 4:
			time.Sleep(time.Until(began.Add(4 * time.Second)))
			_, err := owner.Exec(ctx, `commit`)
			return errors.Join(err, <-waited)
		}
		return nil
	}
	hour, err := b.Run(ctx, time.Now(), time.Now().Add(8*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if use := hour.Statements["the count"][id[0]].Use; hour.Broken != "" || took < 500*time.Millisecond || math.Abs(use.LockMs-float64(took.Milliseconds())) > float64(took.Milliseconds())/2 || use.Calls != 1 {
		t.Errorf("the statement counts %+v; want about %v of waiting and one call, and an hour that is not broken: %q", use, took, hour.Broken)
	}
	mustExec(t, owner, `begin`)
	mustExec(t, owner, `lock table held in access exclusive mode`)
	time.AfterFunc(2500*time.Millisecond, func() { _, _ = owner.Exec(ctx, `commit`) })
	from := time.Now().Add(3500 * time.Millisecond)
	go func() {
		_, err := waiter.Exec(ctx, "the count")
		waited <- err
	}()
	marks, b.Every = 0, true
	b.Mark = func(context.Context) error {
		if marks++; marks > 1 {
			return nil
		}
		held := <-waited
		_, free := waiter.Exec(ctx, "the count")
		return errors.Join(held, free)
	}
	hour, err = b.Run(ctx, from, from.Add(3*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if use, every := hour.Statements["the count"][id[0]].Use, hour.Every[id[0]].Use; hour.Broken != "" || use.LockMs != 0 || every.LockMs != 0 || every.Calls != 1 {
		t.Errorf("a statement that waited in the warm-up alone counts %+v and %+v; want one call and no waiting in the hour, which is broken by %q", use, every, hour.Broken)
	}
}

func TestAnHourInWhichTheDatabaseForgetsAStatementIsBroken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b := beside(t, io.Discard)
	db, err := pgx.ConnectConfig(ctx, b.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(ctx) }()
	if err := onesource.Named(ctx, db); err != nil {
		t.Skip("PostgreSQL counts no statements here: ", err)
	}
	mustExec(t, db, `create extension if not exists pg_stat_statements`)
	mustExec(t, db, `create table public.counted (id int)`)
	const counted = `select count(*) from counted`
	for range 300 {
		mustExec(t, db, counted)
	}
	var id string
	if err := db.QueryRow(ctx, `select queryid::text from pg_stat_statements where query = $1 and dbid = (select oid from pg_database where datname = current_database())`, counted).Scan(&id); err != nil {
		t.Fatal(err)
	}
	b.Statements["the count"] = []string{id}
	for _, c := range []struct{ meanwhile, broken string }{
		{counted, ""},
		{`select pg_stat_statements_reset(0, (select oid from pg_database where datname = current_database()), ` + id + `)`, "the database forgot the counts of a statement, for which pg_stat_statements.max is too low"},
	} {
		marks := 0
		b.Five = time.Second
		b.Mark = func(ctx context.Context) error {
			if marks++; marks > 1 {
				return nil
			}
			_, err := db.Exec(ctx, c.meanwhile)
			return err
		}
		if hour, err := b.Run(ctx, time.Now(), time.Now().Add(2*time.Second)); err != nil || hour.Broken != c.broken {
			t.Errorf("%s: the hour ends with %v, broken %q; want %q", c.meanwhile, err, hour.Broken, c.broken)
		}
	}
}

func TestTheTimeOfPostgresOwnProcessesHoldsThatOfOneThatHasEnded(t *testing.T) {
	t.Parallel()
	conn, ctx := connected(t), context.Background()
	began := onesource.Worked(ctx, conn)
	if began == nil {
		t.Skip("the login may not read files of the server")
	}
	works, err := pgx.ConnectConfig(ctx, conn.Config())
	if err != nil {
		t.Fatal(err)
	}
	var took float64
	if err := works.QueryRow(ctx, `with t as materialized (select clock_timestamp() as at), n as materialized (select count(*) from generate_series(1, 3000000), t) select extract(epoch from clock_timestamp() - t.at)::float8 from t, n`).Scan(&took); err != nil {
		t.Fatal(err)
	}
	if err := works.Close(ctx); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		var alive int
		if err := conn.QueryRow(ctx, `select count(*) from pg_stat_activity where pid = $1`, works.PgConn().PID()).Scan(&alive); err != nil {
			t.Fatal(err)
		}
		if alive == 0 || time.Now().After(end) {
			break
		}
	}
	var gone float64
	if err := conn.QueryRow(ctx, `select (f[14]::float8 + f[15]::float8) / 100 from (select string_to_array(regexp_replace(pg_read_file('/proc/' || split_part(pg_read_file('postmaster.pid'), E'\n', 1) || '/stat'), '^.*\) ', ''), ' ') as f) x`).Scan(&gone); err != nil {
		t.Fatal(err)
	}
	if ended := onesource.Worked(ctx, conn); ended == nil || *ended <= *began || *ended < gone {
		t.Errorf("the processes had used %v before a connection worked for %.2f s and ended, and %v after it, of which %v by those that ended", *began, took, ended, gone)
	}
}

func TestTheShareOfAPassIsItsTimeInTheHourOfAllTheProcessors(t *testing.T) {
	t.Parallel()
	b := &onesource.Beside{Passes: []string{pass}, Processors: 32, Statements: map[string][]string{pass: {"1", "2"}, "inbox": {"3"}}}
	second := float64(time.Second / time.Millisecond)
	shares, numbers := onesource.SharesIn(b, map[string]onesource.Use{"1": {Calls: 1, ExecMs: 3600 * second}, "2": {Calls: 2, ExecMs: 1800 * second}, "3": {ExecMs: 9e9}}, time.Hour)
	if want := 1.5 / 32; len(shares) != 1 || shares[pass] != want {
		t.Errorf("the shares are %v; want %v for the pass", shares, want)
	}
	if len(numbers) != 0 {
		t.Errorf("a limit judges the pass: %+v", numbers)
	}
	if shares, _ := onesource.SharesIn(b, map[string]onesource.Use{"1": {}, "3": {Calls: 1, ExecMs: 9e9}}, time.Hour); len(shares) != 0 {
		t.Errorf("a pass that never ran has the share %v", shares)
	}
}
