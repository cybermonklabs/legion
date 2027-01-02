package onesource

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// Beside asks for each list and makes each write at a fixed rate while others make the load.
type Beside struct {
	Log        *Log
	Database   *pgx.ConnConfig
	Paces      []Pace
	Statements map[string][]string
	Every      bool
	Passes     []string
	Processors float64
	Plans      func(context.Context) ([]Explained, error)
	Cut        <-chan error
	Mark       func(context.Context) error
	Five       time.Duration
	Journal    io.Writer
	Now        func() time.Time
}

// Pace is one list or one write with its rate.
type Pace struct {
	Name   Word
	Limits Limits
	Every  time.Duration
	Ready  func(context.Context) (Timed, error)
}

// Timed makes one request and gives its time.
type Timed func(context.Context) (time.Duration, error)

// ErrLeftOut is the end of a request that shows nothing about the server, such as a write to an
// issue that the load has closed since.
var ErrLeftOut = Refuse("the request shows nothing")

// Five is the record of five minutes.
type Five struct {
	From    time.Time           `json:"from"`
	To      time.Time           `json:"to"`
	Numbers []Number            `json:"numbers"`
	Uses    map[string]Use      `json:"uses"`
	Plans   map[string][]string `json:"plans,omitempty"`
	LeftOut int                 `json:"left_out,omitempty"`
	Failed  map[string]int      `json:"failed,omitempty"`

	indexes []string
}

const (
	lockEvery = time.Second
	notReady  = 0.05
)

type sample struct {
	subject string
	due     time.Time
	took    time.Duration
	failed  string
	out     bool
}

type samples struct {
	mu    sync.Mutex
	all   []sample
	late  map[string]int
	asked map[string]int
	locks map[string]float64
}

// Run starts at once, and what it measures from the one moment to the other is the hour. One that
// was cut short comes back with the word for it in Broken.
func (b *Beside) Run(ctx context.Context, from, end time.Time) (Hour, error) {
	db, err := pgx.ConnectConfig(ctx, b.Database)
	if err != nil {
		return Hour{}, Fail("connecting for the counters", err)
	}
	defer func() { _ = db.Close(context.WithoutCancel(ctx)) }()
	if _, err := db.Exec(ctx, `set statement_timeout = 0`); err != nil {
		return Hour{}, Fail("the program's own connection", err)
	}
	watch, err := pgx.ConnectConfig(ctx, b.Database)
	if err != nil {
		return Hour{}, Fail("connecting for the waits", err)
	}
	defer func() { _ = watch.Close(context.WithoutCancel(ctx)) }()
	running, stop := context.WithCancel(ctx)
	defer stop()
	seen := &samples{late: map[string]int{}, asked: map[string]int{}, locks: map[string]float64{}}
	start := b.Now()
	var requests, others sync.WaitGroup
	for i, pace := range b.Paces {
		first := start.Add(time.Duration(i) * pace.Every / time.Duration(len(b.Paces)))
		others.Go(func() { b.pace(running, ctx, pace, first, end, seen, &requests) })
	}
	watching := make(chan error, 1)
	others.Go(func() { watching <- b.locks(running, watch, seen) })

	hour := Hour{From: from, To: end, Statements: map[string]map[string]Statement{}, Fives: map[string][]float64{}, Middle: map[string]float64{}}
	before, began, fives, err := b.fives(ctx, db, seen, from, end, watching)
	var after map[entry]counter
	var uncounted error
	if used := worked(ctx, db); used != nil && began != nil && err == nil {
		used := *used - *began
		hour.Worked = &used
	}
	if b.Every && ctx.Err() == nil {
		after, uncounted = everyCount(ctx, db)
	}
	stop()
	others.Wait()
	requests.Wait()
	if ctx.Err() != nil {
		return hour, Fail("the hour", ctx.Err())
	}
	if err != nil {
		hour.Broken = said(err)
	}
	b.sum(&hour, fives, seen)
	if before != nil && after != nil {
		var uses map[string]Use
		uses, hour.Forgot = gained(before, after)
		for id, use := range uses {
			use.LockMs = seen.locks[id]
			uses[id] = use
		}
		if len(hour.Forgot) > 0 {
			b.Log.Say("the database forgot the counts of statements in this hour, so none of them counts for it", Count("statements", len(hour.Forgot)))
		}
		if hour.Every, uncounted = b.everyStatement(ctx, db, uses); uncounted == nil {
			hour.Recounts, uncounted = Recounts(ctx, db, hour.Every)
		}
	}
	return hour, uncounted
}

func until(ctx context.Context, now func() time.Time, at time.Time) error {
	if wait := at.Sub(now()); wait > 0 {
		return pause(ctx, wait)
	}
	return ctx.Err()
}

func (b *Beside) underLoad(ctx context.Context, at time.Time) error {
	timer := time.NewTimer(at.Sub(b.Now()))
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return Fail("a wait", ctx.Err())
	case err := <-b.Cut:
		return Fail("the load ended early", err)
	}
}

func (b *Beside) pace(running, whole context.Context, pace Pace, first, end time.Time, seen *samples, requests *sync.WaitGroup) {
	name := string(pace.Name)
	for due := first; due.Before(end); due = due.Add(pace.Every) {
		if until(running, b.Now, due.Add(-pace.Every/2)) != nil {
			return
		}
		timed, err := pace.Ready(running)
		if until(running, b.Now, due) != nil {
			return
		}
		late := err != nil || b.Now().Sub(due) > pace.Every
		seen.mu.Lock()
		seen.asked[name]++
		if late && !errors.Is(err, ErrLeftOut) {
			seen.late[name]++
		}
		seen.mu.Unlock()
		if err != nil {
			continue
		}
		requests.Go(func() {
			took, err := timed(whole)
			one := sample{subject: name, due: due, took: took}
			if errors.Is(err, ErrLeftOut) {
				one.out = true
			} else if err != nil {
				one.failed, one.took = said(err), requestWithin
			}
			seen.mu.Lock()
			defer seen.mu.Unlock()
			seen.all = append(seen.all, one)
		})
	}
}

func (b *Beside) locks(ctx context.Context, db *pgx.Conn, seen *samples) error {
	var last *time.Time
	for pause(ctx, lockEvery) == nil {
		rows, err := db.Query(ctx, `with look as materialized (select clock_timestamp() as at)
			select look.at, coalesce(w.id, ''), coalesce(1000 * extract(epoch from look.at - greatest(w.since, $1::timestamptz)), 0)::float8 from look left join lateral (
				select a.query_id::text as id, coalesce(l.waitstart, look.at) as since from pg_locks l join pg_stat_activity a using (pid)
				where not l.granted and a.query_id is not null and a.datname = current_database()) w on true`, last)
		var waits []wait
		if err == nil {
			waits, err = pgx.CollectRows(rows, pgx.RowToStructByPos[wait])
		}
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return Fail("the waits for a lock", err)
		}
		seen.mu.Lock()
		for _, one := range waits {
			if one.Statement != "" {
				seen.locks[one.Statement] += max(one.Ms, 0)
			}
			last = &one.At
		}
		seen.mu.Unlock()
	}
	return nil
}

type wait struct {
	At        time.Time
	Statement string
	Ms        float64
}

func (b *Beside) ids() (ids []int64) {
	plans := map[string]Plan{}
	for _, all := range b.Statements {
		for _, id := range all {
			plans[id] = Plan{}
		}
	}
	return idsOf(plans)
}

func (b *Beside) fives(ctx context.Context, db *pgx.Conn, seen *samples, from, end time.Time, watching <-chan error) (every map[entry]counter, began *float64, fives []Five, err error) {
	if err := b.underLoad(ctx, from); err != nil {
		return nil, nil, nil, err
	}
	seen.mu.Lock()
	clear(seen.locks)
	seen.mu.Unlock()
	began = worked(ctx, db)
	if b.Every {
		if every, err = everyCount(ctx, db); err != nil {
			return nil, nil, nil, err
		}
	}
	take := func() (map[string]Use, error) {
		uses, err := Counted(ctx, db, b.ids())
		seen.mu.Lock()
		defer seen.mu.Unlock()
		for id, use := range uses {
			use.LockMs = seen.locks[id]
			uses[id] = use
		}
		return uses, err
	}
	before, err := take()
	if err != nil {
		return every, began, nil, err
	}
	for at := from; at.Before(end); {
		to := at.Add(b.Five)
		if end.Sub(to) < b.Five/2 {
			to = end
		}
		select {
		case err := <-watching:
			if err != nil {
				return every, began, fives, err
			}
		default:
		}
		if err := b.underLoad(ctx, to); err != nil {
			return every, began, fives, err
		}
		after, err := take()
		if err != nil {
			return every, began, fives, err
		}
		for id, use := range before {
			if after[id].Calls < use.Calls {
				return every, began, fives, Refuse("the database forgot the counts of a statement, for which pg_stat_statements.max is too low")
			}
		}
		five := Five{From: at, To: to, Uses: map[string]Use{}, Plans: map[string][]string{}}
		for id, use := range after {
			five.Uses[id] = use.minus(before[id])
		}
		if b.Plans != nil {
			explained, err := b.Plans(ctx)
			if err != nil {
				return every, began, fives, err
			}
			five.Plans = shapes(explained)
			for _, one := range explained {
				five.indexes = one.Plan.addIndexes(five.indexes)
			}
		}
		if b.Mark != nil {
			if err := b.Mark(ctx); err != nil {
				return every, began, fives, err
			}
		}
		fives, before, at = append(fives, five), after, to
	}
	return every, began, fives, nil
}

func shapes(explained []Explained) map[string][]string {
	out := map[string][]string{}
	for _, one := range explained {
		id := IDOf(one.Plan)
		if shape := one.Plan.Shape(); !slices.Contains(out[id], shape) {
			out[id] = append(out[id], shape)
		}
	}
	for _, all := range out {
		slices.Sort(all)
	}
	return out
}

func share(times []float64, of float64) float64 {
	if len(times) == 0 {
		return 0
	}
	return times[min(len(times), int(math.Ceil(of*float64(len(times)))))-1]
}

func (b *Beside) numbers(all []sample, uses map[string]Use, long time.Duration) (numbers []Number, unread []string, middle, shares map[string]float64) {
	times, out := map[string][]float64{}, map[string]int{}
	for _, one := range all {
		if one.out {
			out[one.subject]++
			continue
		}
		times[one.subject] = append(times[one.subject], milliseconds(one.took))
	}
	middle, shares = map[string]float64{}, map[string]float64{}
	for _, pace := range b.Paces {
		name := string(pace.Name)
		mine := times[name]
		slices.Sort(mine)
		if len(mine) > 0 {
			middle[name] = share(mine, 0.5)
		}
		for _, n := range []struct {
			word  string
			of    float64
			limit float64
		}{{"p95 of ", 0.95, pace.Limits.P95}, {"p99 of ", 0.99, pace.Limits.P99}} {
			if len(mine) == 0 || out[name] > len(mine) {
				unread = append(unread, n.word+name)
				continue
			}
			numbers = append(numbers, Number{Name: n.word + name, Subject: name, Limit: n.limit, Value: share(mine, n.of), Requests: int64(len(mine)), Beside: name != ControlSubject})
		}
	}
	for _, pass := range b.Passes {
		var used Use
		for _, id := range b.Statements[pass] {
			used = used.plus(uses[id])
		}
		if used.Calls > 0 {
			shares[pass] = used.ExecMs / milliseconds(long) / b.Processors
		}
	}
	return numbers, unread, middle, shares
}

func (b *Beside) sum(hour *Hour, fives []Five, seen *samples) {
	seen.mu.Lock()
	defer seen.mu.Unlock()
	uses, plans := map[string]Use{}, map[string][]string{}
	within := func(one sample, from, to time.Time) bool { return !one.due.Before(from) && one.due.Before(to) }
	for _, five := range fives {
		var mine []sample
		five.Failed = map[string]int{}
		for _, one := range seen.all {
			if within(one, five.From, five.To) {
				mine = append(mine, one)
				if one.out {
					five.LeftOut++
				}
				if one.failed != "" {
					five.Failed[one.subject+": "+one.failed]++
				}
			}
		}
		five.Numbers, _, _, _ = b.numbers(mine, five.Uses, five.To.Sub(five.From))
		for _, n := range five.Numbers {
			hour.Fives[n.Name] = append(hour.Fives[n.Name], n.Value)
		}
		for id, use := range five.Uses {
			uses[id] = uses[id].plus(use)
		}
		for id, all := range five.Plans {
			for _, shape := range all {
				if !slices.Contains(plans[id], shape) {
					plans[id] = append(plans[id], shape)
				}
			}
		}
		hour.Indexes = append(hour.Indexes, five.indexes...)
		for what, n := range five.Failed {
			b.Log.Say("requests failed beside the load", At("from", five.From), Name("answer", Word(what)), Count("requests", n))
		}
		b.Log.Say("five minutes of the load", At("from", five.From), At("to", five.To), Count("requests", len(mine)), Count("left_out", five.LeftOut))
		if b.Journal != nil {
			if raw, err := json.Marshal(five); err == nil {
				_, _ = b.Journal.Write(append(raw, '\n'))
			}
		}
	}
	if len(fives) > 0 {
		hour.To = fives[len(fives)-1].To
	}
	var counted []sample
	for _, one := range seen.all {
		if within(one, hour.From, hour.To) {
			counted = append(counted, one)
		}
	}
	hour.Numbers, hour.Unread, hour.Middle, hour.Shares = b.numbers(counted, uses, hour.To.Sub(hour.From))
	for _, pass := range b.Passes {
		if _, ran := hour.Shares[pass]; !ran {
			hour.Unshared = append(hour.Unshared, pass)
			b.Log.Say("a background pass did not run in this hour, so it has no share", Name("pass", Word(pass)))
		}
	}
	for _, all := range plans {
		slices.Sort(all)
	}
	slices.Sort(hour.Indexes)
	hour.Indexes = slices.Compact(hour.Indexes)
	for subject, ids := range b.Statements {
		hour.Statements[subject] = map[string]Statement{}
		for _, id := range ids {
			hour.Statements[subject][id] = Statement{Use: uses[id], Plans: plans[id]}
		}
	}
	for _, name := range slices.SortedFunc(maps.Keys(seen.late), cmp.Compare) {
		late := seen.late[name]
		b.Log.Say("requests that missed their turn", Name("subject", Word(name)), Count("late", late), Count("asked", seen.asked[name]))
		if hour.Broken == "" && float64(late) > notReady*float64(seen.asked[name]) {
			hour.Broken = "too many requests of " + strings.TrimSpace(name) + " missed their turn"
		}
	}
}
