package api

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type meaningVectorParams struct {
	first    int
	arms     []*meaningVectorArmKind
	cut      string
	labelled bool
}

func (p meaningVectorParams) bound() []*meaningVectorArmKind {
	if p.arms != nil {
		return p.arms
	}
	return meaningVectorArmKinds
}

func (p meaningVectorParams) walked(arm *meaningVectorArmKind) int {
	return p.first + 2*slices.Index(p.bound(), arm)
}
func (p meaningVectorParams) exact(arm *meaningVectorArmKind) int { return p.walked(arm) + 1 }
func (p meaningVectorParams) next() int                           { return p.first + 2*len(p.bound()) }

type meaningVectorArmKind struct {
	name, kind             string
	search                 int
	selection              string
	reads                  string
	live                   func(credential string) string
	readable               string
	filters                func(window searchWindow) string
	projection             string
	exactWhenUnwalkable    bool
	exactWhenShort         bool
	atCut                  func(cut, credential string) string
	cutReads               string
	projectAtCut           string
	rowsJoins, rowsCounted string
	graph                  store.MeaningGraphKind
	relations              []string
	itemLive               string
}

type meaningColumn struct{ name, typeName string }

func meaningColumnsSQL(columns []meaningColumn) string {
	typed := make([]string, len(columns))
	for index, column := range columns {
		typed[index] = column.name + " " + column.typeName
	}
	return strings.Join(typed, ", ")
}

func meaningColumnNames(columns []meaningColumn, alias string) string {
	names := make([]string, len(columns))
	for index, column := range columns {
		names[index] = alias + "." + column.name
	}
	return strings.Join(names, ", ")
}

func meaningGraphKind(key string) store.MeaningGraphKind {
	kind, ok := store.MeaningGraphKindOf(key)
	if !ok {
		panic("dispatch search: no meaning graph kind " + key)
	}
	return kind
}

func meaningGraphBits(kind store.MeaningGraphKind) bool {
	return kind.OpClass == "bit_hamming_ops"
}

func (arm *meaningVectorArmKind) walkOrder(query string) string {
	if meaningGraphBits(arm.graph) {
		return "v." + arm.graph.Column + " <~> " + query + "::bit(1024)"
	}
	return "v." + arm.graph.Column + " <=> " + query + "::halfvec(1024)"
}

func meaningWalkVector(graph store.MeaningGraphKind, vector []float32) string {
	prefix := vector[:min(len(vector), 1024)]
	if !meaningGraphBits(graph) {
		return embed.Literal(prefix)
	}
	bits := make([]byte, len(prefix))
	for index, value := range prefix {
		bits[index] = '0'
		if value > 0 {
			bits[index] = '1'
		}
	}
	return string(bits)
}

var meaningVectorArmKinds = slices.Concat(searchMeaningVectorArms, meaningVectorFormArms)

func (k searchKinds) hasVectorArm() bool {
	return slices.ContainsFunc(meaningVectorArmKinds, func(arm *meaningVectorArmKind) bool { return arm.rankedIn(k) })
}

func (arm *meaningVectorArmKind) rankedIn(kinds searchKinds) bool {
	return kinds&(1<<arm.search) == 0
}

func searchMeaningVectorArm(k *meaningVectorArmKind, window searchWindow, seen int, p meaningVectorParams) string {
	return searchMeaningVectorArmAt(k, window, seen, p.exact(k), p)
}

func searchMeaningVectorArmAt(k *meaningVectorArmKind, window searchWindow, seen, exact int, p meaningVectorParams) string {
	credential := searchParam(seen)
	tests := `
     and ` + k.live(credential) + `
     and ` + k.readable + k.filters(window)
	exactSource := meaningVectorSourceRead(k.kind, "$11", p.cut)
	if p.cut != "" {
		tests += `
     and ` + k.atCut(p.cut, credential)
		exactSource = `
    cross join lateral (select v.id, v.covers) e`
	}
	exactProjects := searchParam(exact) + "::text[]"
	copiesOf := func(projects string) string {
		return `select v.project_key, v.kind, v.id, v.model, v.covers, (v.embedding <=> $9::vector) + 0 as distance
            from embeddings v
           where ` + projects + ` and v.kind = '` + k.kind + `' and v.model = $11 and v.embedding is not null
             and v.embedded_at <= ` + p.cut + ` and ` + meaningVectorTestNeutral("v.embedded_hash = v.content_hash")
	}
	present := func(labels string) string {
		return `select o.project_key, w.kind, w.id, o.owner_id, w.model, w.embedding
            from embeddings w cross join lateral public.meaning_vectors_owner(w.kind, w.id) o
           where ` + labels + ` and w.kind = '` + k.kind + `' and w.model = $11
             and w.embedding is not null`
	}
	copies := present("w.project_key = any(" + exactProjects + ")")
	if p.cut != "" {
		copies = copiesOf("v.project_key = any(" + exactProjects + ")")
	}
	exactWhere := "true"
	switch {
	case p.cut == "":
		copies += "\n           union all\n" + present("w.project_key is null and o.project_key = any("+exactProjects+")")
		copies = `select w.project_key, w.kind, w.id, w.owner_id, w.model, (w.embedding <=> $9::vector) + 0 as distance
            from (` + copies + `
                  offset 0) w`
	case !p.labelled:
		copies += "\n           union all\n" + copiesOf("v.project_key is null")
		if k.projectAtCut != "" {
			exactWhere = "(v.project_key is not null or " + k.projectAtCut + " = any(" + exactProjects + "))"
		}
	}
	reads := k.name + `_exact as materialized (
  select ` + k.selection + `,
         v.distance
    from (` + copies + `
           order by distance) v` + k.reads + exactSource + `, q` + k.cutReads + `
   where ` + exactWhere + tests + `
   order by v.distance
   ` + searchWindowLimit + `
),
`
	return reads + k.name + `_candidates as (
  select * from ` + k.name + `_exact
   order by distance
   ` + searchWindowLimit + `
),
` + k.projection
}

func meaningVectorTestNeutral(test string) string {
	return `(nullif(` + test + `, false) is not null)`
}

func meaningVectorSourceRead(kind, model, cut string) string {
	atCut := ""
	if cut != "" {
		atCut = " and e.embedded_at <= " + cut
	}
	return `
    join lateral (select e.id, e.covers from embeddings e
                   where e.kind = '` + kind + `' and e.id = v.id and e.embedding is not null and e.model = ` + model + atCut + `
                     and ` + meaningVectorTestNeutral("e.embedded_hash = e.content_hash") + `
                   limit 1) e on true`
}

const meaningVectorLocksSQL = `select 1 from public.meaning_vectors where $1::text[] is null or project_key = any($1::text[]) limit 0`

func meaningVectorGraphs(p meaningVectorParams) string {
	columns := []string{"false as current"}
	for _, arm := range p.bound() {
		columns = append(columns, searchParam(p.walked(arm))+"::text[] as "+arm.name+"_walked",
			searchParam(p.exact(arm))+"::text[] as "+arm.name+"_exact")
	}
	return `meaning_vector_graphs as materialized (
  select ` + strings.Join(columns, ", ") + `
),
`
}

const meaningVectorGraphsGate = `(select current from meaning_vector_graphs)`

type meaningVectorReach struct {
	walked, exact, skipped map[int][]string
	failed                 bool
}

func (r meaningVectorReach) argumentsOf(arms []*meaningVectorArmKind) []any {
	list := func(projects []string) []string {
		if projects == nil {
			return []string{}
		}
		return projects
	}
	arguments := make([]any, 0, 2*len(arms))
	for _, arm := range arms {
		arguments = append(arguments, list(r.walked[arm.search]), list(r.exact[arm.search]))
	}
	return arguments
}

func meaningVectorReadProjects(parameters searchParameters) []string {
	readable := func(projects []string) []string {
		out := []string{}
		for _, project := range projects {
			if parameters.viewer.All || slices.Contains(parameters.viewer.Sees, project) {
				out = append(out, project)
			}
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	switch {
	case parameters.projectScope() == searchSeveralProjects:
		return readable(parameters.projects)
	case parameters.project != "":
		return readable([]string{parameters.project})
	case parameters.viewer.All:
		return nil
	}
	return readable(parameters.viewer.Sees)
}

func (s *server) meaningVectorsFilled(ctx context.Context) bool {
	return s.meaningVectorsFill.done(asof.WithoutCut(ctx), s.clock(), s.deps.Store.MeaningVectorsFillDone, meaningVectorsFillReadFailedLine)
}

func (s *server) meaningVectorsFilledOn(ctx context.Context, q store.Queryer) bool {
	return s.meaningVectorsFill.done(asof.WithoutCut(ctx), s.clock(), func(ctx context.Context) (bool, error) {
		return store.ReadMeaningVectorsFillDone(ctx, q)
	}, meaningVectorsFillReadFailedLine)
}

const meaningVectorsFillReadFailedLine = "dispatch search: read whether the meaning vector fill is finished; the vector arms read embeddings exactly until a read answers"

func meaningVectorReachBeforeFill(ctx context.Context, q store.Queryer, parameters searchParameters) (meaningVectorReach, error) {
	var reach meaningVectorReach
	if !parameters.kinds.hasVectorArm() {
		return reach, nil
	}
	projects := meaningVectorReadProjects(parameters)
	if projects == nil {
		rows, err := q.Query(ctx, `select key from public.projects order by key`)
		if err != nil {
			return meaningVectorReach{}, fmt.Errorf("read the projects the meaning arms read exactly: %w", err)
		}
		if projects, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return meaningVectorReach{}, fmt.Errorf("read the projects the meaning arms read exactly: %w", err)
		}
	}
	if len(projects) == 0 {
		return reach, nil
	}
	for _, arm := range meaningVectorArmKinds {
		if arm.rankedIn(parameters.kinds) {
			if reach.exact == nil {
				reach.exact = map[int][]string{}
			}
			reach.exact[arm.search] = slices.Clone(projects)
		}
	}
	return reach, nil
}

func meaningVectorReached(arm *meaningVectorArmKind, project string, p meaningVectorParams) string {
	return "((coalesce(" + project + " = any(" + searchParam(p.walked(arm)) + "::text[]), false) and " + meaningVectorGraphsGate + ")" +
		" or coalesce(" + project + " = any(" + searchParam(p.exact(arm)) + "::text[]), false))"
}

const meaningVectorReadFailedLine = "dispatch search: reading how the meaning arms reach their projects failed, so the search ranks without them, marked degraded"

type meaningItemKind int

const (
	meaningWalkItem meaningItemKind = iota
	meaningExactItem
	meaningShortItem
	meaningCandidatesItem
	meaningPassItem
	meaningCodeItem
)

var meaningItemMarker = [...]string{"walk", "exact", "short", "candidates", "pass", "code"}

type meaningItemStatement struct {
	sql    string
	first  int
	unread []int
}

type meaningItemArm struct {
	arm       *meaningVectorArmKind
	opener    string
	prelude   string
	window    searchWindow
	seen      int
	cut       string
	labelled  bool
	projected string
	columns   []meaningColumn
}

func meaningItemArmOf(arm *meaningVectorArmKind, window searchWindow, projects searchProjectScope) meaningItemArm {
	seen := searchMeaningSeenParam
	if window == searchUntil {
		seen = searchMeaningSeenParamUntil
	}
	return meaningItemArm{arm: arm, opener: searchQOpenerIn(12, window, true, projects), window: window, seen: seen, projected: arm.name}
}

type meaningItemFormKey struct {
	arm      *meaningVectorArmKind
	kind     meaningItemKind
	window   searchWindow
	projects searchProjectScope
}

var meaningItemForms sync.Map

func meaningItemSQL(arm *meaningVectorArmKind, kind meaningItemKind, window searchWindow, projects searchProjectScope) meaningItemStatement {
	key := meaningItemFormKey{arm: arm, kind: kind, window: window, projects: projects}
	if built, ok := meaningItemForms.Load(key); ok {
		return built.(meaningItemStatement)
	}
	built, _ := meaningItemForms.LoadOrStore(key, meaningItemArmOf(arm, window, projects).statement(kind))
	return built.(meaningItemStatement)
}

func meaningItemRows(cte string) string {
	return "coalesce((select jsonb_agg(to_jsonb(x)) from " + cte + " x), '[]')::text"
}

func (a meaningItemArm) statement(kind meaningItemKind) meaningItemStatement {
	k := a.arm
	first := a.seen + 4
	param := func(offset int) string { return searchParam(first + offset) }
	credential := searchParam(a.seen)
	tests := `
     and ` + k.live(credential) + `
     and ` + k.readable + k.filters(a.window)
	if a.cut != "" {
		tests += `
     and ` + k.atCut(a.cut, credential)
	}
	source := meaningVectorSourceRead(k.kind, "$11", a.cut)
	scope := ` and v.kind = '` + k.kind + `' and v.model = $11`
	row := func(project, distance string) string {
		if a.cut == "" {
			return "v.id as meaning_id, v.owner_id as meaning_owner, " + distance + " as meaning_distance"
		}
		return "v.id as meaning_id, " + project + " as meaning_project, " + k.selection + ",\n         " + distance + " as meaning_distance"
	}
	marker := "/* meaning " + meaningItemMarker[kind] + " " + k.graph.Key
	if a.cut != "" {
		marker += " cut"
	}
	var body, answer string
	own := 0
	switch kind {
	case meaningWalkItem:
		project, order := param(0), k.walkOrder(param(1))
		own = 3
		body = `meaning_vector_graphs as materialized (
  ` + meaningGraphCurrentSQL("array["+project+"::text]", k.graph.Key) + `
),
` + k.name + `_walk as materialized (
  select ` + row("v.project_key", "("+order+")::float8") + `
    from meaning_vectors v` + k.reads + source + `, q` + k.cutReads + `
   where ` + meaningVectorGraphsGate + ` and v.project_key = ` + project + scope + tests + `
   order by ` + order + `
   limit ` + param(2) + `
),
`
		answer = "select (select current from meaning_vector_graphs), " + meaningItemRows(k.name+"_walk")
	case meaningExactItem, meaningShortItem:
		project := param(0)
		own = 1
		copies := `select v.project_key, v.kind, v.id, v.owner_id, v.model, v.embedding <=> $9::vector::halfvec(1536) as distance
            from meaning_vectors v
           where v.project_key = ` + project + scope
		exactSource, where := source, "true"
		if a.cut != "" {
			labelled := func(labels string) string {
				return `select v.project_key, v.kind, v.id, v.model, v.covers, (v.embedding <=> $9::vector) + 0 as distance
            from embeddings v
           where ` + labels + scope + ` and v.embedding is not null
             and v.embedded_at <= ` + a.cut + ` and ` + meaningVectorTestNeutral("v.embedded_hash = v.content_hash")
			}
			copies, exactSource = labelled("v.project_key = "+project), `
    cross join lateral (select v.id, v.covers) e`
			if !a.labelled {
				copies += "\n           union all\n" + labelled("v.project_key is null")
				if k.projectAtCut != "" {
					where = "(v.project_key is not null or " + k.projectAtCut + " = " + project + ")"
				}
			}
		}
		flag := "true"
		if kind == meaningShortItem {
			walked := param(1)
			own = 2
			body = `counted as materialized (
  select count(*) as n from (
    select 1
      from meaning_vectors v` + k.reads + source + `, q` + k.cutReads + `
     where v.project_key = ` + project + scope + tests + `
     limit ` + walked + ` + 1) s
),
`
			where += " and (select n from counted) > " + walked
			flag = "(select n from counted) > " + walked
		}
		body += k.name + `_exact as materialized (
  select ` + row(project+"::text", "v.distance") + `
    from (` + copies + `
           order by distance) v` + k.reads + exactSource + `, q` + k.cutReads + `
   where ` + where + tests + `
   order by v.distance
   ` + searchWindowLimit + `
),
`
		answer = "select " + flag + ", " + meaningItemRows(k.name+"_exact")
	case meaningCandidatesItem:
		if a.cut == "" {
			own = 8
			body = `meaning_keyed as (
  select w.project_key, w.id, w.owner_id, m.embedding <=> $9::vector::halfvec(1536) as distance
    from unnest(` + param(0) + `::text[], ` + param(1) + `::text[], ` + param(2) + `::text[]) as w(project_key, id, owner_id)
    cross join lateral (select m.embedding from meaning_vectors m
                         where m.project_key = w.project_key and m.project_key = any(` + param(3) + `::text[])
                           and m.kind = '` + k.kind + `' and m.id = w.id
                        offset 0) m
  union all
  select * from unnest(` + param(4) + `::text[], ` + param(5) + `::text[], ` + param(6) + `::text[], ` + param(7) + `::float8[]) as x(project_key, id, owner_id, distance)
),
` + k.name + `_candidates as (
  select ` + k.selection + `, v.distance
    from (select * from meaning_keyed order by distance ` + searchWindowLimit + `) v` + k.reads + source + `, q
   order by v.distance
   ` + searchWindowLimit + `
),
` + k.projection
		} else {
			own = 2
			body = k.name + `_candidates as (
  select * from (
    select ` + meaningColumnNames(a.columns, "w") + `, s.embedding <=> $9::vector as distance
      from jsonb_to_recordset(` + param(0) + `::jsonb) as w(meaning_id text, ` + meaningColumnsSQL(a.columns) + `)
      cross join lateral (select s.embedding from embeddings s
                           where s.kind = '` + k.kind + `' and s.id = w.meaning_id
                          offset 0) s
    union all
    select ` + meaningColumnNames(a.columns, "x") + `, x.meaning_distance
      from jsonb_to_recordset(` + param(1) + `::jsonb) as x(` + meaningColumnsSQL(a.columns) + `, meaning_distance float8)
  ) u
   order by distance
   ` + searchWindowLimit + `
),
` + k.projection
		}
		answer = "select true, coalesce((select jsonb_agg(to_jsonb(a) order by " + meaningArmOrder + ") from " + a.projected + " a(" + meaningArmColumnNames + ")), '[]')::text"
	}
	prelude := a.prelude
	if kind == meaningCandidatesItem {
		prelude = ""
	}
	text := marker + " */" + a.opener + prelude + body
	unread := searchParamsUnread(text+answer, first+own-1)
	return meaningItemStatement{sql: text + meaningArmsUnreadSQL(unread) + answer, first: first, unread: unread}
}

func meaningGraphCurrentSQL(projects, key string) string {
	return `select coalesce(bool_and(case when x.oid is null then false
                                    else x.oid = to_regclass(format('public.%I', x.relname))::oid
                                         and x.relfilenode = pg_relation_filenode(x.oid)
                                         and c.relfilenode = pg_relation_filenode(c.oid) end), false) as current
    from unnest(` + projects + `) k
    left join pg_class c on c.relnamespace = 'public'::regnamespace and c.relname = public.meaning_vectors_partition_name(k)
    left join pg_class x on x.relnamespace = c.relnamespace and x.relname = c.relname || '` + store.MeaningGraphName("", key) + `'`
}

type meaningSlice struct {
	arm     *meaningVectorArmKind
	project string
	reach   store.MeaningReach
}

func (s *server) meaningGraphKindOf(arm *meaningVectorArmKind) store.MeaningGraphKind {
	kind := arm.graph
	switch {
	case s.forceMeaningVectorWalk, s.meaningVectorExactWindows < 0:
		kind.ExactBound = 0
	case s.meaningVectorExactWindows > 0:
		kind.ExactBound = int(s.meaningVectorExactWindows)
	}
	if s.meaningGraphTuning != nil {
		kind = s.meaningGraphTuning(kind)
	}
	return kind
}

func (s *server) readMeaningSlices(ctx context.Context, q store.Queryer, arms []*meaningVectorArmKind, projects []string) ([]meaningSlice, error) {
	if len(arms) == 0 || (projects != nil && len(projects) == 0) {
		return nil, nil
	}
	kinds := make([]store.MeaningGraphKind, len(arms))
	for index, arm := range arms {
		kinds[index] = s.meaningGraphKindOf(arm)
	}
	read, err := store.ReadMeaningReach(ctx, q, projects, kinds)
	if err != nil {
		return nil, fmt.Errorf("read how the meaning arms reach their projects: %w", err)
	}
	var out []meaningSlice
	for _, arm := range arms {
		byProject := read[arm.graph.Key]
		for _, project := range slices.Sorted(maps.Keys(byProject)) {
			out = append(out, meaningSlice{arm: arm, project: project, reach: byProject[project]})
		}
	}
	return out, nil
}
