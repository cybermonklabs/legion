package main

import (
	"cmp"
	"context"
	"fmt"
	"math/rand/v2"
	"sync"

	"github.com/jackc/pgx/v5"
)

type mixTarget struct {
	id         string
	key        string
	person     string
	session    string
	source     string
	replica    int
	proven     bool
	version    int64
	versions   []string
	attributes map[string]any
	checks     []mixRecordedCheck
	holders    map[string]string
	gate       mixHeldGate
	body       map[string]any
	refused    bool
	bound      bool
	fed        *mixTarget
	landed     func()
}

type mixReplicaOf struct {
	source  string
	replica int
}

type mixSources struct {
	list  []string
	stand map[string]string
	tail  []string
}

func (src *mixSources) spread(spread mixKeySpread) {
	held := make(map[string]bool, len(src.list))
	for _, id := range src.list {
		held[id] = true
	}
	named := map[string]bool{}
	for _, kw := range spread.Top {
		named[kw.Key] = true
	}
	var others []string
	for _, id := range src.list {
		if !named[id] {
			others = append(others, id)
		}
	}
	src.stand = map[string]string{}
	next := 0
	for _, kw := range spread.Top {
		if held[kw.Key] || len(others) == 0 {
			continue
		}
		src.stand[kw.Key] = others[next%len(others)]
		next++
	}
	if rest := spreadRest(spread); rest > 0 && len(others) > 0 {
		from := next
		if from >= len(others) {
			from = 0
		}
		src.tail = others[from:min(len(others), from+rest)]
	}
}

type mixTargetPool struct {
	mu         sync.Mutex
	held       []mixTarget
	refused    *mixTargetPool
	byID       map[string]int
	replicas   map[mixReplicaOf]int
	sources    mixSources
	named      map[string]bool
	perReplica bool
	unused     map[int]int
	unusedAll  int
	used       map[string]bool
	uses       map[string]int
	read       func(ctx context.Context, conn *pgx.Conn) ([]mixTarget, error)
	exhausted  bool
}

func newMixTargetPool(perReplica bool, read func(ctx context.Context, conn *pgx.Conn) ([]mixTarget, error)) *mixTargetPool {
	return &mixTargetPool{byID: map[string]int{}, replicas: map[mixReplicaOf]int{}, named: map[string]bool{}, perReplica: perReplica,
		unused: map[int]int{}, used: map[string]bool{}, uses: map[string]int{}, read: read}
}

func (p *mixTargetPool) hold(t mixTarget) bool {
	i, held := p.byID[t.id]
	if !held {
		i = len(p.held)
		p.byID[t.id] = i
		p.held = append(p.held, t)
		p.unused[t.replica]++
		p.unusedAll++
	}
	if _, ok := p.replicas[mixReplicaOf{t.source, t.replica}]; !ok {
		p.replicas[mixReplicaOf{t.source, t.replica}] = i
	}
	if !p.named[t.source] {
		p.named[t.source] = true
		p.sources.list = append(p.sources.list, t.source)
	}
	return !held
}

func (p *mixTargetPool) add(t mixTarget) {
	p.mu.Lock()
	defer p.mu.Unlock()
	t.source = t.id
	p.hold(t)
}

func (p *mixTargetPool) spend(t mixTarget) {
	if p.used[t.id] {
		return
	}
	p.used[t.id] = true
	p.unused[p.held[p.byID[t.id]].replica]--
	p.unusedAll--
}

func (p *mixTargetPool) wanted() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exhausted
}

func (p *mixTargetPool) refill(rows []mixTarget) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.exhausted = false
	added := 0
	for _, t := range rows {
		if p.hold(t) {
			added++
		}
	}
	return added
}

func writable(t mixTarget, spec mixTargetSpec) bool {
	return !spec.writerUnproven || !t.proven
}

func (p *mixTargetPool) usable(t mixTarget, spec mixTargetSpec, person bool) bool {
	return (!spec.once || !p.used[t.id]) && (!spec.byKind || (t.person != "") == person) && writable(t, spec)
}

func (p *mixTargetPool) take(r *rand.Rand, spec mixTargetSpec, src string, pooled bool, replica int, person, pinned bool) (mixTarget, bool, bool) {
	source, remapped := src, false
	if stand, ok := p.sources.stand[src]; ok && !pooled {
		source, remapped = stand, true
	}
	if spec.once && (p.unusedAll == 0 || (pinned && p.perReplica && p.unused[replica] == 0)) {
		p.exhausted = true
		return mixTarget{}, remapped, false
	}
	usable := func(t mixTarget) bool { return p.usable(t, spec, person) }
	if i, ok := p.replicas[mixReplicaOf{source, replica}]; ok && usable(p.held[i]) {
		return p.held[i], remapped, true
	}
	remapped = remapped || (!pooled && src != "")
	fits := []func(mixTarget) bool{usable}
	if !spec.once {
		fits = append(fits, func(t mixTarget) bool { return writable(t, spec) })
	}
	for _, fit := range fits {
		if t, ok := p.anyOf(r, replica, fit); ok {
			return t, remapped, true
		}
		if pinned {
			continue
		}
		if t, ok := p.anyHeld(r, fit); ok {
			return t, remapped, true
		}
	}
	p.exhausted = true
	return mixTarget{}, remapped, false
}

func (p *mixTargetPool) anyOf(r *rand.Rand, replica int, fit func(mixTarget) bool) (mixTarget, bool) {
	list := p.sources.list
	return p.find(r, len(list), func(k int) (int, bool) {
		i, ok := p.replicas[mixReplicaOf{list[k], replica}]
		return i, ok && fit(p.held[i])
	})
}

func (p *mixTargetPool) anyHeld(r *rand.Rand, fit func(mixTarget) bool) (mixTarget, bool) {
	return p.find(r, len(p.held), func(i int) (int, bool) { return i, fit(p.held[i]) })
}

func (p *mixTargetPool) find(r *rand.Rand, n int, at func(k int) (int, bool)) (mixTarget, bool) {
	for range min(64, n) {
		if i, ok := at(r.IntN(n)); ok {
			return p.held[i], true
		}
	}
	for k := range n {
		if i, ok := at(k); ok {
			return p.held[i], true
		}
	}
	return mixTarget{}, false
}

func (p *mixTargetPool) refusal(r *rand.Rand, replica int) mixTarget {
	from := p
	if p.refused != nil {
		from = p.refused
	}
	all := func(mixTarget) bool { return true }
	t, ok := from.anyOf(r, replica, all)
	if !ok {
		t, _ = from.anyHeld(r, all)
	}
	t.refused = true
	return t
}

func (d *mixDrawer) drawPooled(r *rand.Rand, e *mixEntry, pool *mixTargetPool, spec mixTargetSpec, person bool) (t mixTarget, source string, remapped int, ok bool) {
	s := d.s
	src, pooled := "", true
	if h := s.holeOf(e, spec.hole); h != nil {
		src, pooled = h.draw(r)
	}
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if !spec.noRefusal && (spec.refused == "" || pool.refused != nil) && r.Float64() < refusedShare(e.source) {
		return d.advance(pool.refusal(r, s.drawReplica(r)), pool, spec), src, 0, true
	}
	t, moved, ok := pool.take(r, spec, src, pooled, s.drawReplica(r), person, s.pin > 0)
	if !ok {
		return mixTarget{}, "", 0, false
	}
	if spec.once {
		pool.spend(t)
	}
	t.bound = spec.byKind
	if moved {
		remapped = 1
	}
	return d.advance(t, pool, spec), cmp.Or(src, t.source), remapped, true
}

func (d *mixDrawer) advance(t mixTarget, pool *mixTargetPool, spec mixTargetSpec) mixTarget {
	if spec.next == nil {
		return t
	}
	held := t.id
	t = spec.next(t, pool.uses[held], d.nonce)
	pool.uses[held]++
	if fed, feeds := t.fed, d.s.pools.targets[spec.feeds]; fed != nil && feeds != nil {
		t.landed = func() { feeds.add(*fed) }
	}
	return t
}

const mixRefusedTargetLimit = 5000

type mixReplicaForm struct {
	multiple   int
	key        bool
	replicated bool
	spans      map[string]int
}

func mixReplicaFormOf(s *mixSetup, e *mixEntry, spec mixTargetSpec) mixReplicaForm {
	f := mixReplicaForm{multiple: max(1, s.copy.Multiple), spans: s.spans}
	var table mixIDTable
	switch spec.hole {
	case "key":
		f.key = true
		return f
	case "":
		table = mixUUIDTables[spec.owns]
	default:
		_, table = holeResolver(e.Route, spec.hole)
	}
	how, _ := table.held()
	f.replicated = how == mixIDReplicated
	return f
}

func mixTargetTop(s *mixSetup, spread mixKeySpread, hole string) []string {
	var out []string
	for _, kw := range spread.Top {
		if hole == "key" {
			project, number, err := splitIssueKey(kw.Key)
			if span := s.spans[project]; err != nil || span == 0 || number > span {
				continue
			}
		}
		out = append(out, kw.Key)
	}
	return out
}

func loadMixTargetPool(ctx context.Context, conn *pgx.Conn, s *mixSetup, e *mixEntry, spec mixTargetSpec, sources int) (*mixTargetPool, error) {
	spread := holeSpread(e.source.Keys, spec.hole)
	form := mixReplicaFormOf(s, e, spec)
	top := mixTargetTop(s, spread, spec.hole)
	read := func(ctx context.Context, conn *pgx.Conn) ([]mixTarget, error) {
		return readMixTargets(ctx, conn, spec.held, spec.needsProof, spec.decode, top, sources, form)
	}
	rows, err := read(ctx, conn)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	pool := newMixTargetPool(form.key || form.replicated, read)
	for _, t := range rows {
		pool.hold(t)
	}
	pool.sources.spread(spread)
	if pool.refused, err = readMixRefusals(ctx, conn, spec, form); err != nil {
		return nil, err
	}
	return pool, nil
}

func readMixRefusals(ctx context.Context, conn *pgx.Conn, spec mixTargetSpec, f mixReplicaForm) (*mixTargetPool, error) {
	if spec.refused == "" {
		return nil, nil
	}
	rows, err := readMixTargets(ctx, conn, spec.refused, "", spec.decode, nil, max(1, mixRefusedTargetLimit/f.multiple), f)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	refused := newMixTargetPool(f.key || f.replicated, nil)
	for _, t := range rows {
		t.refused = true
		refused.hold(t)
	}
	return refused, nil
}

func readMixTargets(ctx context.Context, conn *pgx.Conn, held, needsProof string, decode func(t *mixTarget, extra string) error,
	top []string, sources int, f mixReplicaForm) ([]mixTarget, error) {
	source, replica := "true", "s.id"
	args := []any{top, max(1, sources), f.multiple}
	switch {
	case f.key:
		source = `split_part(h.id, '-', 2) ~ '^[0-9]+$' and split_part(h.id, '-', 2)::bigint <= ($4::jsonb ->> split_part(h.id, '-', 1))::bigint`
		replica = `split_part(s.id, '-', 1) || '-' || (split_part(s.id, '-', 2)::bigint + r.k * ($4::jsonb ->> split_part(s.id, '-', 1))::bigint)`
		args = append(args, f.spans)
	case f.replicated && f.multiple > 1:
		source = `exists (select 1 from h twin where twin.id = md5(h.id || ':1')::uuid::text)`
		replica = `case when r.k = 0 then s.id else md5(s.id || ':' || r.k)::uuid::text end`
	}
	rows, err := conn.Query(ctx, `with h as materialized (select t.id, t.person, t.session, t.extra, `+cmp.Or(needsProof, "false")+` proven
			from (`+held+`) t(id, person, session, extra)),
		s as (select h.id, row_number() over (order by (h.id = any($1)) desc, md5(h.id)) o from h where `+source+` order by o limit $2)
		select h.id, h.person, h.session, h.extra, h.proven, s.id, r.k from s cross join generate_series(0, $3::integer - 1) r(k)
		join h on h.id = `+replica+` order by s.o, r.k`, args...)
	if err != nil {
		return nil, err
	}
	var out []mixTarget
	var row mixTarget
	var extra string
	_, err = pgx.ForEachRow(rows, []any{&row.id, &row.person, &row.session, &extra, &row.proven, &row.source, &row.replica}, func() error {
		t := row
		if decode != nil {
			if err := decode(&t, extra); err != nil {
				return fmt.Errorf("%s holds %.200q: %w", t.id, extra, err)
			}
		}
		out = append(out, t)
		return nil
	})
	return out, err
}
