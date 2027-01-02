package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type mixTarget struct {
	id         string
	key        string
	person     string
	session    string
	source     string
	replica    int
	proven     bool
	others     bool
	owners     []string
	version    int64
	versions   []string
	attributes map[string]any
	checks     []mixRecordedCheck
	holders    map[string]string
	gate       mixHeldGate
	body       map[string]any
	refused    bool
	last       bool
	line       []string
	records    []map[string]any
	path       map[string]string
	fed        *mixTarget
	generated  *mixTarget
	landed     func(context.Context) error
	picks      []string
	write      func(r *rand.Rand, in mixBodyIn) any
}

type mixTargetIdentity struct {
	id     string
	person string
}

func (t mixTarget) identity() mixTargetIdentity {
	return mixTargetIdentity{id: t.id, person: t.person}
}

type mixReplicaOf struct {
	source  string
	person  string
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
	mu           sync.Mutex
	held         []mixTarget
	refused      *mixTargetPool
	byID         map[mixTargetIdentity]int
	replicas     map[mixReplicaOf]int
	families     []mixTargetIdentity
	people       map[string][]string
	sources      mixSources
	named        map[string]bool
	perReplica   bool
	replicaCount int
	unused       map[int]int
	unusedAll    int
	used         map[mixTargetIdentity]bool
	uses         map[mixTargetIdentity]int
	read         func(ctx context.Context, conn *pgx.Conn) ([]mixTarget, error)
	exhausted    bool
	owners       map[string]string
	mount        string
}

func newMixTargetPool(perReplica bool, read func(ctx context.Context, conn *pgx.Conn) ([]mixTarget, error)) *mixTargetPool {
	return &mixTargetPool{byID: map[mixTargetIdentity]int{}, replicas: map[mixReplicaOf]int{}, named: map[string]bool{},
		people: map[string][]string{}, perReplica: perReplica, unused: map[int]int{}, used: map[mixTargetIdentity]bool{},
		uses: map[mixTargetIdentity]int{}, read: read}
}

func (p *mixTargetPool) hold(t mixTarget) bool {
	p.replicaCount = max(p.replicaCount, t.replica+1)
	i, held := p.byID[t.identity()]
	if !held {
		i = len(p.held)
		p.byID[t.identity()] = i
		p.held = append(p.held, t)
		p.unused[t.replica]++
		p.unusedAll++
	}
	family := mixTargetIdentity{id: t.source, person: t.person}
	replica := mixReplicaOf{source: t.source, person: t.person, replica: t.replica}
	if _, ok := p.replicas[replica]; !ok {
		p.replicas[replica] = i
		if people := p.people[t.source]; !slices.Contains(people, t.person) {
			p.people[t.source] = append(people, t.person)
			p.families = append(p.families, family)
		}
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
	t.source = cmp.Or(t.source, t.id)
	p.hold(t)
}

func (p *mixTargetPool) spend(t mixTarget) {
	id := t.identity()
	if p.used[id] {
		return
	}
	p.used[id] = true
	p.unused[p.held[p.byID[id]].replica]--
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

// writable tells whether the server takes the spec's write of t. A broker's token speaks for one session, so
// an authored write presents its author's (mixRequest.author), whom Dispatch refuses while its newest ties name two persons.
func writable(t mixTarget, spec mixTargetSpec) bool {
	return (!spec.writerUnproven || !t.proven) && (!spec.personalToken || !t.others) &&
		(!spec.writerBound || spec.anyWriter || t.session == "" || (spec.authored && len(t.owners) < 2)) &&
		(t.person == "" || spec.caller == mixPersonKind ||
			(spec.person != "" && model.CanonicalLogin(t.person) == model.CanonicalLogin(spec.person)))
}

func (p *mixTargetPool) usable(t mixTarget, spec mixTargetSpec, person bool) bool {
	return p.free(t) && (!spec.once || !p.used[t.identity()]) && (!spec.byKind || (t.person != "") == person) && writable(t, spec) &&
		(spec.fit == nil || spec.fit(t))
}

func (d *mixDrawer) take(r *rand.Rand, p *mixTargetPool, spec mixTargetSpec, src string, pooled bool, replica int, person, pinned bool) (mixTarget, bool, bool) {
	source, remapped := src, false
	if stand, ok := p.sources.stand[src]; ok && !pooled {
		source, remapped = stand, true
	}
	if spec.once && (p.unusedAll == 0 || (pinned && p.perReplica && p.unused[replica] == 0)) {
		p.exhausted = true
		return mixTarget{}, remapped, false
	}
	usable := func(t mixTarget) bool { return p.usable(t, spec, person) }
	if spec.sole {
		usable = p.preferred(usable)
	}
	if pinned {
		t, ok := d.pinned(r, p, source, replica, usable)
		if !ok {
			p.exhausted = true
		}
		return t, remapped || (!pooled && src != "" && t.source != source), ok
	}
	if t, ok := p.ofSource(r, source, replica, usable); ok {
		return t, remapped, true
	}
	remapped = remapped || (!pooled && src != "")
	if t, ok := p.anyOf(r, replica, usable); ok {
		return t, remapped, true
	}
	if t, ok := p.anyHeld(r, usable); ok {
		return t, remapped, true
	}
	p.exhausted = true
	return mixTarget{}, remapped, false
}

func (d *mixDrawer) pinned(r *rand.Rand, p *mixTargetPool, source string, replica int, fit func(mixTarget) bool) (mixTarget, bool) {
	if d.pinArrival && d.pinReady && d.pinPool == p {
		i, held := p.replicas[mixReplicaOf{source: d.pinFamily.id, person: d.pinFamily.person, replica: replica}]
		if held && fit(p.held[i]) {
			return p.held[i], true
		}
		return mixTarget{}, false
	}
	eligible := func(family mixTargetIdentity) (int, bool) {
		copies := p.replicaCount
		if d.s != nil && d.s.opt.phaseCopies > 0 {
			copies = min(copies, d.s.opt.phaseCopies)
		}
		for k := range copies {
			if i, held := p.replicas[mixReplicaOf{source: family.id, person: family.person, replica: k}]; held && fit(p.held[i]) {
				return i, true
			}
		}
		return 0, false
	}
	var family mixTarget
	var ok bool
	if people := p.people[source]; len(people) > 0 {
		family, ok = p.find(r, len(people), func(k int) (int, bool) {
			return eligible(mixTargetIdentity{id: source, person: people[k]})
		})
	}
	if !ok {
		family, ok = p.find(r, len(p.families), func(k int) (int, bool) { return eligible(p.families[k]) })
	}
	if !ok {
		return mixTarget{}, false
	}
	d.pinPool, d.pinFamily, d.pinReady = p, mixTargetIdentity{id: family.source, person: family.person}, true
	i, held := p.replicas[mixReplicaOf{source: family.source, person: family.person, replica: replica}]
	if !held || !fit(p.held[i]) {
		return mixTarget{}, false
	}
	return p.held[i], true
}

func (p *mixTargetPool) ofSource(r *rand.Rand, source string, replica int, fit func(mixTarget) bool) (mixTarget, bool) {
	people := p.people[source]
	return p.find(r, len(people), func(k int) (int, bool) {
		i, ok := p.replicas[mixReplicaOf{source: source, person: people[k], replica: replica}]
		return i, ok && fit(p.held[i])
	})
}

func (p *mixTargetPool) anyOf(r *rand.Rand, replica int, fit func(mixTarget) bool) (mixTarget, bool) {
	return p.find(r, len(p.families), func(k int) (int, bool) {
		family := p.families[k]
		i, ok := p.replicas[mixReplicaOf{source: family.id, person: family.person, replica: replica}]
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

func (d *mixDrawer) refusal(r *rand.Rand, p *mixTargetPool, spec mixTargetSpec, source string, replica int, person, pinned bool) (mixTarget, bool) {
	from := p
	if spec.refused != "" {
		from = p.refused
	}
	if from == nil {
		return mixTarget{}, false
	}
	fit := func(t mixTarget) bool { return (!spec.byKind || (t.person != "") == person) && writable(t, spec) }
	var t mixTarget
	var ok bool
	if pinned {
		t, ok = d.pinned(r, from, "", replica, fit)
	} else {
		if t, ok = from.ofSource(r, source, replica, fit); !ok {
			t, ok = from.anyOf(r, replica, fit)
		}
		if !ok {
			t, ok = from.anyHeld(r, fit)
		}
	}
	t.refused = true
	return t, ok
}

func (d *mixDrawer) drawSource(r *rand.Rand, e *mixEntry, pool *mixTargetPool, hole string) (src string, pooled, standIn bool) {
	if d.s.spreadsEdits(e) {
		src, standIn = d.drawEdit(r)
		return src, false, standIn
	}
	if items := e.poolItems[pool]; items != nil {
		src, standIn = items.drawKey(r)
		return src, false, standIn
	}
	src, pooled = d.drawWithoutItems(r, e, hole)
	return src, pooled, false
}

func (d *mixDrawer) drawWithoutItems(r *rand.Rand, e *mixEntry, hole string) (src string, pooled bool) {
	if h := d.s.holeOf(e, hole); h != nil {
		return h.draw(r)
	}
	return "", true
}

func (d *mixDrawer) drawPooled(r *rand.Rand, e *mixEntry, pool *mixTargetPool, spec mixTargetSpec, person bool) (t mixTarget, source string, remapped int, ok bool) {
	s := d.s
	src, pooled, standIn := d.drawSource(r, e, pool, spec.hole)
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if !spec.noRefusal && r.Float64() < refusedShare(e.source) {
		named := ""
		if s.spreadsEdits(e) {
			named = src
		}
		t, held := d.refusal(r, pool, spec, named, s.drawReplica(r), person, s.pin > 0)
		if !held {
			return mixTarget{}, src, 0, false
		}
		return d.advance(t, pool, spec), src, 0, true
	}
	var use *mixIssueUse
	if e.poolItems[pool] != nil {
		use = d.issueUse(e)
	}
	var moved bool
	if use != nil {
		t, moved, ok = d.takeWithin(r, e, pool, spec, use, src, person)
	} else {
		t, moved, ok = d.take(r, pool, spec, src, pooled, s.drawReplica(r), person, s.pin > 0)
	}
	if !ok {
		return mixTarget{}, "", 0, false
	}
	if use != nil {
		d.issueWrite = use.take(t.source, src, standIn)
	}
	pool.own(t)
	if spec.once {
		pool.spend(t)
	}
	if moved || standIn {
		remapped = 1
	}
	if spec.refusesOnceTaken {
		taken := t
		t.landed = func(context.Context) error {
			pool.refuse(taken)
			return nil
		}
	}
	return d.advance(t, pool, spec), cmp.Or(src, t.source), remapped, true
}

func (p *mixTargetPool) refuse(t mixTarget) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.refused == nil {
		p.refused = newMixTargetPool(p.perReplica, nil)
	}
	t.refused = true
	p.refused.hold(t)
}

func (d *mixDrawer) advance(t mixTarget, pool *mixTargetPool, spec mixTargetSpec) mixTarget {
	if spec.next == nil {
		return t
	}
	held := t.identity()
	t = spec.next(t, pool.uses[held], d.nonce)
	if !t.refused {
		pool.uses[held]++
	}
	if generated := t.generated; generated != nil {
		fed := t.fed
		t.landed = func(ctx context.Context) error {
			if err := d.s.recordTargetFamily(ctx, *generated); err != nil {
				return err
			}
			if feeds := d.s.pools.targets[spec.feeds]; fed != nil && feeds != nil {
				feeds.add(*fed)
			}
			return nil
		}
	}
	return t
}

const mixRefusedTargetLimit = 5000

type mixReplicaForm struct {
	multiple   int
	key        bool
	project    bool
	replicated bool
	spans      map[string]int
	table      mixIDTable
	copyID     string
	closes     *mixCloseHold
	owner      string
	listText   mixListText
}

func mixReplicaFormOf(s *mixSetup, p *mixPools, e *mixEntry, spec mixTargetSpec) mixReplicaForm {
	f := mixReplicaForm{multiple: max(1, s.copy.Multiple), spans: s.spans, copyID: s.copy.CopyID, closes: p.closes, owner: model.CanonicalLogin(p.personalOwner), listText: s.listText}
	var table mixIDTable
	switch spec.hole {
	case "key":
		f.key, f.project = !spec.project, spec.project
		return f
	case "":
		table = mixUUIDTables[spec.owns]
	default:
		_, table = holeResolver(e.Route, spec.hole)
	}
	how, _ := table.held()
	f.replicated = how == mixIDReplicated
	f.table = table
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

func loadMixTargetPool(ctx context.Context, conn *pgx.Conn, p *mixPools, s *mixSetup, e *mixEntry, spec mixTargetSpec, sources int) (*mixTargetPool, error) {
	spread := holeSpread(e.source.Keys, spec.hole)
	form := mixReplicaFormOf(s, p, e, spec)
	top := append(mixTargetTop(s, spread, spec.hole), s.poolItemKeys(e, spec)...)
	sources = max(sources, len(top))
	list := "targets of " + e.Method + " " + e.Route
	if spec.writeKind != "" {
		list += ", " + spec.writeKind
	}
	reads := []string{spec.held}
	if spec.heldWithin != nil && s.editItems(e) == nil {
		_, from, to := s.uploadWindow()
		reads = []string{spec.heldWithin(from, to), spec.held}
	}
	var read func(ctx context.Context, conn *pgx.Conn) ([]mixTarget, error)
	var rows []mixTarget
	var err error
	for _, held := range reads {
		read = func(ctx context.Context, conn *pgx.Conn) ([]mixTarget, error) {
			rows, err := readMixTargets(ctx, conn, held, spec.needsProof, spec.decode, top, sources, form)
			if e.authoredPerSecond() > 0 {
				rows = s.ofRegisteredAuthors(rows)
			}
			return rows, err
		}
		done := s.listing("the " + list)
		if rows, err = read(ctx, conn); err != nil {
			return nil, err
		}
		done(len(rows))
		if len(rows) > 0 {
			break
		}
	}
	if len(rows) == 0 {
		return nil, err
	}
	pool := newMixTargetPool(form.key || form.replicated, read)
	for _, t := range rows {
		pool.hold(t)
	}
	pool.sources.spread(spread)
	if spec.refused != "" {
		done, refused := s.listing("the refused "+list), 0
		if pool.refused, err = readMixRefusals(ctx, conn, spec, form); err != nil {
			return nil, err
		}
		if pool.refused != nil {
			refused = len(pool.refused.held)
		}
		done(refused)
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
	args := []any{top, max(1, sources), f.multiple}
	families := `select h.*, h.id as source, r.k as replica from h cross join generate_series(0, $3::integer - 1) r(k)`
	switch {
	case f.key:
		families = `select h.*, split_part(h.id, '-', 1) || '-' || (1 + (split_part(h.id, '-', 2)::bigint - 1) % span.n) as source,
			(split_part(h.id, '-', 2)::bigint - 1) / span.n as replica
			from h cross join lateral (select ($4::jsonb ->> split_part(h.id, '-', 1))::bigint n) span
			where split_part(h.id, '-', 2) ~ '^[0-9]+$' and span.n > 0
				and split_part(h.id, '-', 2)::bigint between 1 and span.n * $3::integer`
		args = append(args, f.spans)
	case f.project:
		families += ` where ($4::jsonb ->> h.id)::bigint > 0`
		args = append(args, f.spans)
	case f.replicated && f.multiple > 1:
		ids := `select distinct ` + quoteIdent(f.table.Column) + `::text as id from public.` + quoteIdent(f.table.Table)
		families = `with ids as materialized (` + ids + `),
			originals as (select source.id from ids source join ids twin on twin.id = md5(source.id || ':1')::uuid::text),
			families as (select h.id, h.person, h.session, h.extra, h.proven, null as origin, null::integer as k, false as recorded from h
				union all select case when r.k = 0 then source.id else md5(source.id || ':' || r.k)::uuid::text end, null, null, null, null, source.id, r.k, false
				from originals source cross join generate_series(0, $3::integer - 1) r(k)
				union all select record->>'id', null, null, null, null, record->>'source', replica, true
				from public.loadtest_copy_progress where copy_id = $4 and step = 'mix-target-family'
					and table_name = $5 || ':' || (record->>'source') and replica between 0 and $3::integer - 1),
			placed as (select families.*, coalesce(max(origin) filter (where recorded) over family, max(origin) over family) as source,
				coalesce(max(k) filter (where recorded) over family, max(k) over family) as replica from families window family as (partition by id))
			select id, person, session, extra, proven, source, replica from placed where origin is null and source is not null`
		args = append(args, f.copyID, f.table.Table)
	}
	args = append(args, f.closes.ids(), f.owner)
	rows, err := conn.Query(ctx, `with h as materialized (select t.id, t.person, t.session, t.extra, `+cmp.Or(needsProof, "false")+` proven
			from (`+f.listText.of(held)+`) t(id, person, session, extra)
			where t.id <> all(coalesce($`+strconv.Itoa(len(args)-1)+`::text[], '{}'))),
		f as (`+families+`)
		select f.id, f.person, f.session, f.extra, f.proven, exists (select 1 from (select login from public.session_owners
			where session_id = f.session order by first_at desc fetch first row with ties) newest where newest.login <> $`+strconv.Itoa(len(args))+`),
			array(select login from public.session_owners where session_id = f.session order by first_at desc fetch first row with ties), f.source, f.replica
		from (select f.*, dense_rank() over (order by (f.source = any($1)) desc, md5(f.source), f.source) as o from f) f
		where f.o <= $2 order by f.o, f.replica, f.person`, args...)
	if err != nil {
		return nil, err
	}
	var out []mixTarget
	var row mixTarget
	var extra string
	_, err = pgx.ForEachRow(rows, []any{&row.id, &row.person, &row.session, &extra, &row.proven, &row.others, &row.owners, &row.source, &row.replica}, func() error {
		t := row
		if decode != nil {
			if err := decode(&t, extra); err != nil {
				return fmt.Errorf("%s holds %.200q: %w", t.id, extra, err)
			}
		}
		line := f.closes.without(t.line)
		if f.closes.holds(t) || len(line) == 0 && len(t.line) > 0 {
			return nil
		}
		t.line = line
		out = append(out, t)
		return nil
	})
	return out, err
}

func (s *mixSetup) recordTargetFamily(ctx context.Context, target mixTarget) error {
	if s.pools.dry || s.unsent {
		return nil
	}
	if s.edits == nil {
		return fmt.Errorf("record the generated target's family: no replay database")
	}
	if err := s.edits.connect(ctx); err != nil {
		return err
	}
	raw, err := json.Marshal(map[string]string{"id": target.id, "source": target.source})
	if err != nil {
		return err
	}
	_, err = s.edits.pool.Exec(ctx, `insert into public.loadtest_copy_progress
		(copy_id, step, table_name, replica, record) values ($1, 'mix-target-family', $2, $3, $4::jsonb)
		on conflict (copy_id, step, table_name, replica) do update set record = excluded.record, done_at = now()`,
		s.copy.CopyID, "workflow_nodes:"+target.source, target.replica, raw)
	if err != nil {
		return fmt.Errorf("record the generated target %s's family: %w", target.id, err)
	}
	return nil
}
