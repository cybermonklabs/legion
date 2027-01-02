package onesource

import (
	"context"
	"errors"
	"fmt"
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
	Machine *Machine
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

	rows int64
	most float64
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
	seen, last := map[string]Seen{}, map[string]Seen{}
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
			if last[one.key()] = got; whole {
				seen[one.key()] = got
			}
		}
		if len(seen) == len(asked) {
			return seen, nil
		}
	}
	for _, one := range asked {
		if _, known := seen[one.key()]; !known {
			got := last[one.key()]
			return nil, Fail(one.List.Name, Fail(Word(fmt.Sprintf("%s: a plan reads at most %.0f of the %d rows of the answer", one.Target.Place, got.most, got.rows)), Refuse(keptInMemory)))
		}
	}
	return seen, nil
}

func (b *Bench) seeOthers(ctx context.Context, asked []Asked) (seen map[string]Seen, silent int, err error) {
	if len(asked) == 0 {
		return nil, 0, Refuse("the copy has no item for it")
	}
	if seen, err = b.See(ctx, asked); !errors.Is(err, Refuse(keptInMemory)) {
		return seen, 0, err
	}
	seen = map[string]Seen{}
	for _, one := range asked {
		got, err := b.See(ctx, []Asked{one})
		if errors.Is(err, Refuse(keptInMemory)) {
			silent++
			continue
		}
		if err != nil {
			return nil, 0, err
		}
		seen[one.key()] = got[one.key()]
	}
	return seen, silent, nil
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

func (a Asked) mustShow() bool {
	return a.List.Statement == "" && a.Target.Largest && a.Target.sessions == nil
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
	if one.mustShow() && rows == 0 {
		return Seen{}, false, Refuse("the list has no row for its largest item, so it would show nothing")
	}
	explained, err := b.Tap.Explain(ctx, sent)
	if err != nil {
		return Seen{}, false, err
	}
	if table := one.List.Kept; table != "" {
		var most float64
		for _, e := range explained {
			most = max(most, e.Plan.mostRows(table))
		}
		if most < float64(max(1, rows)) {
			return Seen{rows: rows, most: most}, false, nil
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

const roundedRows = 0.005

func (n Node) mostRows(table string) (most float64) {
	if n.Table == table {
		if most = n.Rows; n.Loops > 1 {
			most = (n.Rows + roundedRows) * n.Loops
		}
	}
	for _, child := range n.Children {
		most = max(most, child.mostRows(table))
	}
	return most
}

// Takes makes as many requests as an item has runs and gives what one of them takes: the middle of the
// runs for each statement of plans, which the server sends up to its answer, for the commits, and for
// each statement that the server did not send as often: a trigger that waits for the end of its transaction runs those.
// What the server sends besides, by itself or only after an answer, is no part of it and stands aside.
func (b *Bench) Takes(ctx context.Context, plans map[string]Plan, do func(context.Context) error) (Taken, error) {
	got, err := b.counts(ctx, b.Runs, nil, do)
	if err != nil {
		return Taken{}, err
	}
	texts, err := textsOf(ctx, b.DB)
	if err != nil {
		return Taken{}, err
	}
	taken := b.taken(plans, texts, got)
	taken.RequestMs = Median(got.requests)
	return taken, nil
}

func timesSent(sent []Sent) map[string]float64 {
	times := map[string]float64{}
	for _, one := range sent {
		times[withoutValues(one.text)]++
	}
	return times
}

func (p part) sentEach(text string) float64 {
	times := make([]float64, len(p.sent))
	for i, run := range p.sent {
		times[i] = run[withoutValues(text)]
	}
	return Median(times)
}

func (b *Bench) taken(plans map[string]Plan, texts map[string]string, runs part) Taken {
	taken := Taken{Calls: map[string]float64{}, Alone: map[string]Cost{}, Aside: map[string]Sends{}}
	for id, use := range middleUse(runs.within) {
		if use.Pages > pagesMargin {
			if taken.Within == nil {
				taken.Within = map[string]Inner{}
			}
			taken.Within[id] = Inner{Pages: use.Pages}
		}
	}
	for id, use := range middleUse(runs.uses) {
		text, commit := texts[id], commits.MatchString(texts[id])
		_, own := plans[id]
		switch {
		case own || commit:
		case strings.Contains(text, "pg_stat_statements"), text == versionOf:
			continue
		case b.Tap.sends(text):
			more := use.Calls - runs.sentEach(text)
			if more < 1 {
				taken.Aside[id] = Sends{Calls: use.Calls, Pages: use.pagesEach(), WorkMs: use.workEach()}
				continue
			}
			taken.Calls[id], taken.Alone[id] = more, Cost{use.pagesEach(), use.workEach()}
			continue
		}
		taken.Calls[id], taken.Alone[id] = use.Calls, Cost{use.pagesEach(), use.workEach()}
		if commit {
			taken.Commits = append(taken.Commits, id)
		}
	}
	return taken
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

func (t Taken) work() (work float64) {
	for id, calls := range t.Calls {
		work += calls * t.Alone[id].WorkMs
	}
	return work
}

func (t Taken) with(other Taken) Taken {
	t.Calls, t.Alone = maps.Clone(t.Calls), maps.Clone(t.Alone)
	for id := range other.Calls {
		if _, counts := t.Calls[id]; counts {
			continue
		}
		if aside, sent := t.Aside[id]; sent {
			t.Calls[id], t.Alone[id] = aside.Calls, Cost{aside.Pages, aside.WorkMs}
		}
	}
	return t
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
	taken.Commits, taken.RequestMs, taken.Aside = later.Commits, later.RequestMs, later.Aside
	maps.DeleteFunc(taken.Aside, func(id string, _ Sends) bool { _, counts := taken.Calls[id]; return counts })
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
		if call, err = call.now(ctx); err != nil {
			return nil, nil, Fail("getting ready for "+write.Name, err)
		}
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

func (b *Bench) replayed(ctx context.Context, item *Item, sent []Sent, runs int) (got part, err error) {
	replay, err := b.Tap.Replay(ctx, sent)
	if err != nil {
		return got, err
	}
	defer replay.Close(ctx)
	var last []Explained
	for i := range settledRuns + runs {
		if last, err = replay.Run(ctx, true); err != nil {
			return got, Fail("running the statements again", err)
		}
		if i < settledRuns {
			continue
		}
		var took, touched float64
		for _, one := range last {
			took, touched = took+one.Plan.ExecutionMs, touched+one.Plan.Pages()
		}
		got.took, got.pages = append(got.took, took), append(got.pages, touched)
	}
	got.plans = byID(last)
	item.Plans, item.Planned = got.plans, 0
	for _, one := range last {
		if one.Write {
			item.Planned++
		}
	}
	return got, nil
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

func (b *Bench) look(ctx context.Context, shop *Shop, write Write) (sent []Sent, explained []Explained, left []Call, err error) {
	calls, err := write.Make(ctx, shop, warmRuns+1+b.Runs)
	if err != nil {
		return nil, nil, nil, Fail("getting ready for "+write.Name, err)
	}
	sent, explained, err = b.SeeWrite(ctx, shop, write, calls[:warmRuns+1])
	return sent, explained, calls[warmRuns+1:], err
}
