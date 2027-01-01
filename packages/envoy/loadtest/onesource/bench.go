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

	idle map[string]bool
}

const (
	warmRuns     = 2
	settledRuns  = 6
	restarts     = 6
	idleWindow   = 65 * time.Second
	calmFor      = 200 * time.Millisecond
	calmTries    = 10
	keptInMemory = "the server answered from its memory after each restart"
)

// Listen watches what the server sends while nobody asks it for anything.
func (b *Bench) Listen(ctx context.Context, window time.Duration) error {
	return b.listen(func() error { return pause(ctx, window) })
}

func (b *Bench) listen(during func() error) error {
	var err error
	sent := b.Tap.During(func() { err = during() })
	b.idle = map[string]bool{}
	for _, one := range sent {
		b.idle[one.text] = true
	}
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

// Takes makes as many requests as an item has runs and gives what one of them takes: the middle of the
// runs for each statement of plans, which the server sends up to its answer, for the commits, and for
// each statement that no server ever sent: a trigger that waits for the end of its transaction runs those.
// So what the server does by itself, or only after an answer, is no part of it.
func (b *Bench) Takes(ctx context.Context, plans map[string]Plan, do func(context.Context) error) (Taken, error) {
	before, err := everyCount(ctx, b.DB)
	if err != nil {
		return Taken{}, err
	}
	var times []float64
	var runs []map[string]Use
	for range b.Runs {
		began := time.Now()
		if err := do(ctx); err != nil {
			return Taken{}, err
		}
		times = append(times, milliseconds(time.Since(began)))
		now, err := everyCount(ctx, b.DB)
		if err != nil {
			return Taken{}, err
		}
		runs, before = append(runs, gained(before, now)), now
	}
	texts, err := textsOf(ctx, b.DB)
	if err != nil {
		return Taken{}, err
	}
	taken := Taken{Calls: map[string]float64{}, Alone: map[string]Cost{}, RequestMs: Median(times)}
	for id, use := range middleUse(runs) {
		text, commit := texts[id], commits.MatchString(texts[id])
		if _, own := plans[id]; !own && !commit && (strings.Contains(text, "pg_stat_statements") || b.Tap.sends(text)) {
			continue
		}
		taken.Calls[id], taken.Alone[id] = use.Calls, Cost{use.pagesEach(), use.workEach()}
		if commit {
			taken.Commits = append(taken.Commits, id)
		}
	}
	return taken, nil
}

func middleUse(runs []map[string]Use) map[string]Use {
	all := map[string]Use{}
	for _, run := range runs {
		maps.Copy(all, run)
	}
	for id := range all {
		middle := func(part func(Use) float64) float64 {
			values := make([]float64, 0, len(runs))
			for _, run := range runs {
				values = append(values, part(run[id]))
			}
			return Median(values)
		}
		all[id] = Use{
			Calls: middle(func(u Use) float64 { return u.Calls }), ExecMs: middle(func(u Use) float64 { return u.ExecMs }),
			ReadMs: middle(func(u Use) float64 { return u.ReadMs }), Pages: middle(func(u Use) float64 { return u.Pages }),
		}
		if all[id].Calls == 0 {
			delete(all, id)
		}
	}
	return all
}

func (t Taken) pages() (pages float64) {
	for id, calls := range t.Calls {
		pages += calls * t.Alone[id].Pages
	}
	return pages
}

// TakesRead is Takes for a list. What its first request sends counts, since a later one can be answered
// from the server's memory, and a statement that only the first one sent counts with its plan.
func (b *Bench) TakesRead(ctx context.Context, one Asked, seen Seen) (Taken, error) {
	later, err := b.Takes(ctx, seen.Plans, func(ctx context.Context) error { _, _, err := b.ask(ctx, one); return err })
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

func (b *Bench) calm(ctx context.Context) error {
	for range calmTries {
		var err error
		sent := b.own(b.Tap.During(func() { err = pause(ctx, calmFor) }))
		if err != nil || len(sent) == 0 {
			return err
		}
	}
	return nil
}

// SeeWrite makes the write with each of the calls and gives what the server sent for the last one,
// with the plans of what the answer to the last one needed and the server sent for most of them. Before
// each call it waits until the server has done what the one before it left to do.
func (b *Bench) SeeWrite(ctx context.Context, shop *Shop, write Write, calls []Call) (sent []Sent, explained []Explained, err error) {
	seen := map[string]int{}
	for i, call := range calls {
		if err := b.calm(ctx); err != nil {
			return nil, nil, Fail("waiting for the server before "+write.Name, err)
		}
		var answer Answer
		watch := b.Tap.During
		if i == len(calls)-1 {
			watch = b.Tap.Needed
		}
		sent = b.own(watch(func() { answer, err = b.Client.Do(ctx, call) }))
		if err != nil {
			return nil, nil, Fail(write.Name, err)
		}
		shop.Made(call, answer)
		texts := map[string]bool{}
		for _, one := range sent {
			texts[one.text] = true
		}
		for text := range texts {
			seen[text]++
		}
	}
	sent = naming(sent, write.Table)
	if explained, err = b.Tap.Explain(ctx, sent); err != nil {
		return nil, nil, Fail("the plans of "+write.Name, err)
	}
	return sent, slices.DeleteFunc(explained, func(one Explained) bool { return 2*seen[one.text] <= len(calls) }), nil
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

// Writes measures each write for one issue, as Takes does. Each is timed as a request, up to its answer,
// which comes after its commit.
func (b *Bench) Writes(ctx context.Context, shop *Shop, writes []Write, item string, largest bool) ([]Item, error) {
	type ready struct {
		shop  *Shop
		write Write
		calls []Call
		plans map[string]Plan
	}
	var all []ready
	for _, write := range writes {
		shop := shop.Newcomer()
		_, explained, left, err := b.look(ctx, shop, write)
		if err != nil {
			return nil, err
		}
		all = append(all, ready{shop, write, left, byID(explained)})
	}
	var items []Item
	for _, one := range all {
		taken, err := b.takesWrite(ctx, one.shop, one.calls, one.plans)
		if err != nil {
			return nil, Fail(one.write.Name, err)
		}
		items = append(items, Item{
			Subject: string(one.write.Name), Item: item, Largest: largest, Write: true, Runs: len(one.calls), Limit: writeLimits.P95,
			Median: taken.RequestMs, Request: taken.RequestMs, Pages: taken.pages(), Plans: one.plans, Takes: &taken,
		})
	}
	return items, nil
}

func (b *Bench) look(ctx context.Context, shop *Shop, write Write) (sent []Sent, explained []Explained, left []Call, err error) {
	calls, err := write.Make(ctx, shop, warmRuns+1+b.Runs)
	if err != nil {
		return nil, nil, nil, Fail("getting ready for "+write.Name, err)
	}
	sent, explained, err = b.SeeWrite(ctx, shop, write, calls[:warmRuns+1])
	return sent, explained, calls[warmRuns+1:], err
}

func (b *Bench) takesWrite(ctx context.Context, shop *Shop, calls []Call, plans map[string]Plan) (Taken, error) {
	return b.Takes(ctx, plans, func(ctx context.Context) error {
		answer, err := b.Client.Do(ctx, calls[0])
		if err == nil {
			shop.Made(calls[0], answer)
			calls = calls[1:]
		}
		return err
	})
}
