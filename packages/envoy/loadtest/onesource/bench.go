package onesource

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Bench measures each list and each write on one server that nobody else uses, behind a tap.
type Bench struct {
	Client  *Client
	Tap     *Tap
	DB      *pgx.Conn
	Direct  *Direct
	Times   Times
	Runs    int
	Restart func(context.Context) error

	idle   map[string]bool
	still  []Sent
	others map[string]bool
}

const (
	warmRuns     = 2
	settledRuns  = 6
	restarts     = 6
	idleWindow   = 65 * time.Second
	keptInMemory = "the server answered from its memory after each restart"
)

// Listen watches what the server sends while nobody asks it for anything. It keeps the last transaction
// with each statement whole and in its order, since a statement can read a setting that an earlier one of
// its transaction made.
func (b *Bench) Listen(ctx context.Context, window time.Duration) error {
	return b.listen(func() error { return pause(ctx, window) })
}

func (b *Bench) listen(during func() error) error {
	type turn struct{ line, turn int }
	var err error
	sent, last, kept := b.Tap.During(func() { err = during() }), map[string]turn{}, map[turn]bool{}
	for _, one := range sent {
		last[one.text] = turn{one.line, one.turn}
	}
	b.idle, b.others = map[string]bool{}, nil
	for text, of := range last {
		b.idle[text], kept[of] = true, true
	}
	b.still = slices.DeleteFunc(sent, func(one Sent) bool { return !kept[turn{one.line, one.turn}] })
	return err
}

func pause(ctx context.Context, long time.Duration) error {
	timer := time.NewTimer(long)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return Fail("a wait", ctx.Err())
	}
}

// Seen is what the server sent for one item, to run again, with its plans and how often each came.
type Seen struct {
	Sent  []Sent
	Plans map[string]Plan
	Calls map[string]float64
}

// Asked is one item of one list.
type Asked struct {
	List   List
	Target Target
}

// See gives what the server sends for each item the first time that anybody asks for it. A later
// request can be answered from the server's memory, which would hide what the list costs the
// database.
func (b *Bench) See(ctx context.Context, asked []Asked) (map[string]Seen, error) {
	seen := map[string]Seen{}
	for range restarts {
		if err := b.Restart(ctx); err != nil {
			return nil, Fail("a server that holds no answer", err)
		}
		for _, one := range asked {
			if _, known := seen[one.key()]; known {
				continue
			}
			got, whole, err := b.seeOnce(ctx, one)
			if err != nil {
				return nil, Fail(one.List.Name, err)
			}
			if whole {
				seen[one.key()] = got
			}
		}
		if len(seen) == len(asked) {
			return seen, nil
		}
	}
	for _, one := range asked {
		if _, known := seen[one.key()]; !known {
			return nil, Fail(one.List.Name, Refuse(keptInMemory))
		}
	}
	return seen, nil
}

func (b *Bench) ask(ctx context.Context, one Asked) (rows int64, took time.Duration, err error) {
	return askFor(ctx, b.Client, b.Direct, one, b.Times)
}

func askFor(ctx context.Context, client *Client, direct *Direct, one Asked, times Times) (rows int64, took time.Duration, err error) {
	if one.List.Statement == "" {
		answer, err := client.Do(ctx, one.List.Request(one.Target, times))
		if err != nil {
			return 0, 0, err
		}
		rows, err = one.List.RowsIn(answer.Body)
		return rows, answer.Took, err
	}
	return direct.Ask(ctx, direct.Sent(one.List.Statement, one.Target.ID))
}

func (a Asked) key() string { return string(a.List.Name) + "/" + a.Target.Place }

func (b *Bench) seeOnce(ctx context.Context, one Asked) (seen Seen, whole bool, err error) {
	var rows int64
	var sent []Sent
	if one.List.Statement != "" {
		sent = []Sent{b.Direct.Sent(one.List.Statement, one.Target.ID)}
	} else if sent = b.own(b.Tap.During(func() { rows, _, err = b.ask(ctx, one) })); err != nil {
		return Seen{}, false, err
	}
	if one.List.Statement == "" && one.Target.Largest && one.Target.sessions == nil && rows == 0 {
		return Seen{}, false, Refuse("the list has no row for its largest item, so it would show nothing")
	}
	explained, err := b.Tap.Explain(ctx, sent)
	if err != nil {
		return Seen{}, false, err
	}
	if table := one.List.Kept; table != "" {
		if !slices.ContainsFunc(explained, func(e Explained) bool { return e.Plan.mostRows(table) >= float64(max(1, rows)) }) {
			return Seen{}, false, nil
		}
	}
	if len(explained) == 0 {
		return Seen{}, false, nil
	}
	return Seen{Sent: sent, Plans: byID(explained), Calls: callsIn(explained)}, true, nil
}

func callsIn(explained []Explained) map[string]float64 {
	calls := map[string]float64{}
	for _, one := range explained {
		calls[IDOf(one.Plan)]++
	}
	return calls
}

func (b *Bench) own(sent []Sent) []Sent {
	return slices.DeleteFunc(sent, func(s Sent) bool { return b.idle[s.text] })
}

func (n Node) mostRows(table string) (most float64) {
	if n.Table == table {
		most = n.Rows * max(1, n.Loops)
	}
	for _, child := range n.Children {
		most = max(most, child.mostRows(table))
	}
	return most
}

// Takes makes as many requests as an item has runs and gives what one of them takes, by what PostgreSQL
// counts for every statement of the database: a trigger that waits for the end of a transaction runs
// statements that no server sent. What the server sends without a request, and what the program reads
// these counts with, is no part of it.
func (b *Bench) Takes(ctx context.Context, do func(context.Context) error) (Taken, error) {
	if b.others == nil {
		quiet, err := b.quiet(ctx)
		if err != nil {
			return Taken{}, err
		}
		if _, err := everyCount(ctx, b.DB); err != nil {
			return Taken{}, err
		}
		own, err := column(ctx, b.DB, `select queryid::text from pg_stat_statements where query like '%pg_stat_statements%' and queryid is not null`)
		if err != nil {
			return Taken{}, Fail("the program's own statements", err)
		}
		b.others = map[string]bool{}
		for id := range quiet {
			b.others[id] = true
		}
		for _, id := range own {
			b.others[id] = true
		}
	}
	before, err := everyCount(ctx, b.DB)
	if err != nil {
		return Taken{}, err
	}
	var times []float64
	for range b.Runs {
		began := time.Now()
		if err := do(ctx); err != nil {
			return Taken{}, err
		}
		times = append(times, milliseconds(time.Since(began)))
	}
	after, err := everyCount(ctx, b.DB)
	if err != nil {
		return Taken{}, err
	}
	commits, err := column(ctx, b.DB, `select queryid::text from pg_stat_statements where toplevel and query ~* '^[[:space:]]*(commit|end)([[:space:];]|$)'`)
	if err != nil {
		return Taken{}, Fail("the commits that the database counts", err)
	}
	taken := Taken{Calls: map[string]float64{}, Alone: map[string]Cost{}, RequestMs: Median(times)}
	for id, use := range gained(before, after) {
		if b.others[id] {
			continue
		}
		taken.Calls[id], taken.Alone[id] = use.Calls/float64(b.Runs), Cost{use.pagesEach(), use.workEach()}
		if slices.Contains(commits, id) {
			taken.Commits = append(taken.Commits, id)
		}
	}
	return taken, nil
}

// TakesRead is Takes for a list. What its first request sends counts, since a later one can be answered
// from the server's memory, and a statement that only the first one sent counts with its plan.
func (b *Bench) TakesRead(ctx context.Context, one Asked, seen Seen) (Taken, error) {
	later, err := b.Takes(ctx, func(ctx context.Context) error { _, _, err := b.ask(ctx, one); return err })
	if err != nil {
		return Taken{}, Fail(one.List.Name, err)
	}
	taken := seen.takes()
	for id := range taken.Calls {
		if cost, again := later.Alone[id]; again {
			taken.Alone[id] = cost
		}
	}
	for _, id := range later.Commits {
		taken.Calls[id], taken.Alone[id] = later.Calls[id], later.Alone[id]
	}
	taken.Commits, taken.RequestMs = later.Commits, later.RequestMs
	return taken, nil
}

func (s Seen) takes() Taken {
	taken := Taken{Calls: maps.Clone(s.Calls), Alone: map[string]Cost{}}
	for id, plan := range s.Plans {
		taken.Alone[id] = Cost{plan.Pages(), plan.ExecutionMs}
	}
	return taken
}

func (b *Bench) quiet(ctx context.Context) (map[string]Plan, error) {
	quiet, err := b.Tap.Explain(ctx, b.still)
	if err != nil {
		return nil, Fail("the plans of what the server sends without a request", err)
	}
	return byID(quiet), nil
}

// SeeWrite makes the write with each of the calls and gives what the server sent for the last one,
// with its plans.
func (b *Bench) SeeWrite(ctx context.Context, shop *Shop, write Write, calls []Call) (sent []Sent, explained []Explained, err error) {
	for _, call := range calls {
		var answer Answer
		sent = b.own(b.Tap.During(func() { answer, err = b.Client.Do(ctx, call) }))
		if err != nil {
			return nil, nil, Fail(write.Name, err)
		}
		shop.Made(call, answer)
	}
	sent = naming(sent, write.Table)
	if explained, err = b.Tap.Explain(ctx, sent); err != nil {
		return nil, nil, Fail("the plans of "+write.Name, err)
	}
	return sent, explained, nil
}

func naming(sent []Sent, table string) []Sent {
	if table == "" {
		return sent
	}
	type turn struct{ line, turn int }
	named := map[turn]bool{}
	for _, one := range sent {
		named[turn{one.line, one.turn}] = named[turn{one.line, one.turn}] || strings.Contains(one.text, table)
	}
	return slices.DeleteFunc(slices.Clone(sent), func(one Sent) bool { return !named[turn{one.line, one.turn}] })
}

// IDOf is the id under which PostgreSQL counts the statement of the plan.
func IDOf(plan Plan) string { return strconv.FormatInt(plan.QueryID, 10) }

func (n Node) addIndexes(known []string) []string {
	if n.Index != "" && !slices.Contains(known, n.Index) {
		known = append(known, n.Index)
	}
	for _, child := range n.Children {
		known = child.addIndexes(known)
	}
	return known
}

func byID(explained []Explained) map[string]Plan {
	plans := map[string]Plan{}
	for _, one := range explained {
		id := IDOf(one.Plan)
		if known, ok := plans[id]; !ok || known.Pages() < one.Plan.Pages() {
			plans[id] = one.Plan
		}
	}
	return plans
}

// Named refuses a database whose plans have no query id, which ties a plan to what
// pg_stat_statements counts.
func Named(ctx context.Context, db *pgx.Conn) error {
	var raw []byte
	if err := db.QueryRow(ctx, `explain (verbose, format json) select 1`).Scan(&raw); err != nil {
		return Fail("the plan of a plain statement", err)
	}
	plan, err := ReadPlan(raw)
	if err == nil && plan.QueryID == 0 {
		err = Refuse("a plan has no query id, so compute_query_id is off")
	}
	return err
}

// Replay runs the statements again and gives the item their time and pages, once PostgreSQL has settled on
// a plan for each. Planning does not count.
func (b *Bench) Replay(ctx context.Context, item *Item, sent []Sent) error {
	what := Word(item.Subject)
	replay, err := b.Tap.Replay(ctx, sent)
	if err != nil {
		return Fail(what, err)
	}
	defer replay.Close(ctx)
	var times, read []float64
	var last []Explained
	for i := range settledRuns + b.Runs {
		if last, err = replay.Run(ctx, true); err != nil {
			return Fail("running the statements of "+what+" again", err)
		}
		if i < settledRuns {
			continue
		}
		var took, touched float64
		for _, one := range last {
			took, touched = took+one.Plan.ExecutionMs, touched+one.Plan.Pages()
		}
		times, read = append(times, took), append(read, touched)
	}
	for _, one := range last {
		if one.Write {
			item.Planned++
		}
	}
	item.Median, item.Pages = Median(times), Median(read)
	item.Plans = byID(last)
	return nil
}

// List measures one item of a list: its statements alone, and the whole request beside them.
func (b *Bench) List(ctx context.Context, one Asked, seen Seen) (Item, error) {
	item := Item{Subject: string(one.List.Name), Item: one.Target.name(), Largest: one.Target.Largest, Runs: b.Runs, Limit: readLimits.P95}
	var requests []float64
	for i := range warmRuns + b.Runs {
		rows, took, err := b.ask(ctx, one)
		if err != nil {
			return Item{}, Fail(one.List.Name, err)
		}
		if i >= warmRuns {
			item.Rows, requests = rows, append(requests, milliseconds(took))
		}
	}
	item.Request = Median(requests)
	return item, b.Replay(ctx, &item, seen.Sent)
}

func milliseconds(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func idsOf(plans map[string]Plan) (ids []int64) {
	for id := range plans {
		n, err := strconv.ParseInt(id, 10, 64)
		if err == nil {
			ids = append(ids, n)
		}
	}
	return ids
}

func (u Use) minus(v Use) Use {
	return Use{u.Calls - v.Calls, u.ExecMs - v.ExecMs, u.ReadMs - v.ReadMs, u.LockMs - v.LockMs, u.Pages - v.Pages}
}

// Counted reads what pg_stat_statements holds for these statements, over every role that sent them.
// It never resets them: the program that makes the clone reads the same counters.
func Counted(ctx context.Context, db *pgx.Conn, ids []int64) (map[string]Use, error) {
	if len(ids) == 0 {
		return map[string]Use{}, nil
	}
	rows, err := db.Query(ctx, `select queryid::text, sum(calls)::float8, sum(total_exec_time)::float8, sum(shared_blk_read_time)::float8, sum(shared_blks_hit + shared_blks_read)::float8
		from pg_stat_statements(false) where dbid = (select oid from pg_database where datname = current_database()) and queryid = any($1) group by 1`, ids)
	if err != nil {
		return nil, Fail("pg_stat_statements", err)
	}
	out := map[string]Use{}
	var id string
	var use Use
	if _, err := pgx.ForEachRow(rows, []any{&id, &use.Calls, &use.ExecMs, &use.ReadMs, &use.Pages}, func() error {
		out[id] = use
		return nil
	}); err != nil {
		return nil, Fail("pg_stat_statements", err)
	}
	return out, nil
}

// Writes measures each write for one issue. Each is timed as a request, up to its answer, which
// comes after its commit. Its pages come from what PostgreSQL counts for every statement of the
// database, since explain leaves out what a trigger reads at the end of a transaction. What the server
// sends without a request does not count, and the median leaves a burst out.
func (b *Bench) Writes(ctx context.Context, shop *Shop, writes []Write, item string, largest bool) ([]Item, error) {
	type ready struct {
		write Write
		calls []Call
		plans map[string]Plan
	}
	var all []ready
	for _, write := range writes {
		calls, err := write.Make(ctx, shop, warmRuns+1+b.Runs)
		if err != nil {
			return nil, Fail("getting ready for "+write.Name, err)
		}
		_, explained, err := b.SeeWrite(ctx, shop, write, calls[:warmRuns+1])
		if err != nil {
			return nil, err
		}
		all = append(all, ready{write, calls[warmRuns+1:], byID(explained)})
	}
	idle, err := b.quiet(ctx)
	if err != nil {
		return nil, err
	}
	before, err := b.counted(ctx)
	if err != nil {
		return nil, err
	}
	var items []Item
	for _, one := range all {
		var times, pages []float64
		for _, call := range one.calls {
			answer, err := b.Client.Do(ctx, call)
			if err != nil {
				return nil, Fail(one.write.Name, err)
			}
			shop.Made(call, answer)
			now, err := b.counted(ctx)
			if err != nil {
				return nil, err
			}
			times, pages, before = append(times, milliseconds(answer.Took)), append(pages, pagesSince(before, now, idle)), now
		}
		median := Median(times)
		items = append(items, Item{
			Subject: string(one.write.Name), Item: item, Largest: largest, Write: true, Runs: len(times), Limit: writeLimits.P95, Median: median, Request: median,
			Pages: Median(pages), Plans: one.plans,
		})
	}
	return items, nil
}

func (b *Bench) counted(ctx context.Context) (map[string]Use, error) {
	rows, err := b.DB.Query(ctx, `select queryid::text, sum(calls)::float8, sum(shared_blks_hit + shared_blks_read)::float8
		from pg_stat_statements(false) where toplevel and queryid is not null and dbid = (select oid from pg_database where datname = current_database()) group by 1`)
	if err != nil {
		return nil, Fail("pg_stat_statements", err)
	}
	all := map[string]Use{}
	var id string
	var use Use
	if _, err := pgx.ForEachRow(rows, []any{&id, &use.Calls, &use.Pages}, func() error {
		all[id] = use
		return nil
	}); err != nil {
		return nil, Fail("pg_stat_statements", err)
	}
	return all, nil
}

func pagesSince(before, now map[string]Use, idle map[string]Plan) (pages float64) {
	for id, use := range gained(before, now) {
		if _, without := idle[id]; !without {
			pages += use.Pages
		}
	}
	return pages
}
