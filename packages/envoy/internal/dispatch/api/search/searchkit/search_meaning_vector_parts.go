package searchkit

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type meaningVectorParams struct{ first int }

func (p meaningVectorParams) walked(arm *meaningVectorArmKind) int {
	return p.first + 2*slices.Index(meaningVectorArmKinds, arm)
}
func (p meaningVectorParams) exact(arm *meaningVectorArmKind) int { return p.walked(arm) + 1 }
func (p meaningVectorParams) next() int                           { return p.first + 2*len(meaningVectorArmKinds) }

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
	rowsJoins, rowsCounted string
	graph                  store.MeaningGraphKind
	relations              []string
	itemLive               string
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

func (arm *meaningVectorArmKind) rankedIn(kinds SearchKinds) bool {
	return kinds&(1<<arm.search) == 0
}

func meaningVectorTestNeutral(test string) string {
	return `(nullif(` + test + `, false) is not null)`
}

func meaningVectorTextUnchanged(kind, id, hash string) string {
	return meaningVectorTestNeutral("not exists (select 1 from (select w.id, w.content_hash from embedding_queue w where w.kind = '" + kind + "' and w.id >= " + id + " order by w.id limit 1) w where w.id = " + id + " and w.content_hash <> " + hash + ")")
}

func meaningVectorSourceRead(kind, model string) string {
	return `
    join lateral (select e.id, e.covers from embeddings e
                   where e.kind = '` + kind + `' and e.id = v.id and e.embedding is not null and e.model = ` + model + `
                     and ` + meaningVectorTestNeutral("e.embedded_hash = e.content_hash") + `
                     and ` + meaningVectorTextUnchanged(kind, "e.id", "e.embedded_hash") + `
                   limit 1) e on true`
}

const meaningVectorLocksSQL = `select 1 from public.meaning_vectors where $1::text[] is null or project_key = any($1::text[]) limit 0`

const meaningVectorGraphsGate = `(select current from meaning_vector_graphs)`

type meaningVectorReach struct {
	walked, exact map[int][]string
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

func meaningVectorReadProjects(parameters SearchParameters) []string {
	readable := func(projects []string) []string {
		out := []string{}
		for _, project := range projects {
			if parameters.Viewer.All || slices.Contains(parameters.Viewer.Sees, project) {
				out = append(out, project)
			}
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	switch {
	case parameters.projectScope() == searchSeveralProjects:
		return readable(parameters.Projects)
	case parameters.Project != "":
		return readable([]string{parameters.Project})
	case parameters.Viewer.All:
		return nil
	}
	return readable(parameters.Viewer.Sees)
}

func (s *Server) meaningVectorsFillOn(ctx context.Context, q store.Queryer) core.FillState {
	return s.MeaningVectorsFill.State(asof.WithoutCut(ctx), s.Clock(), func(ctx context.Context) (bool, error) {
		return store.ReadMeaningVectorsFillDone(ctx, q)
	}, meaningVectorsFillReadFailedLine)
}

const MeaningVectorArmsHeader = "Dispatch-Meaning-Vector-Arms"

// MeaningVectorArmsAsked reads MeaningVectorArmsHeader: a value other than on and all asks for nothing.
func MeaningVectorArmsAsked(header http.Header) core.MeaningVectorArms {
	switch header.Get(MeaningVectorArmsHeader) {
	case "on":
		return core.MeaningVectorArmsOn
	case "all":
		return core.MeaningVectorArmsAll
	}
	return core.MeaningVectorArmsOff
}

func (s *Server) meaningVectorArms(asked core.MeaningVectorArms) core.MeaningVectorArms {
	return max(s.Deps.MeaningVectorArms, asked)
}

func (s *Server) meaningVectorArmsFill(ctx context.Context, q store.Queryer, asked core.MeaningVectorArms) core.FillState {
	if s.meaningVectorArms(asked) == core.MeaningVectorArmsOff {
		return core.FillNotDone
	}
	return s.meaningVectorsFillOn(ctx, q)
}

const meaningVectorsFillReadFailedLine = "dispatch search: read whether the meaning vector fill is finished; until a read answers, a search leaves its meaning half out, marked degraded"

const meaningVectorReadFailedLine = "dispatch search: reading how the meaning arms reach their projects failed, so the search ranks without them, marked degraded"

const (
	meaningWalkItem core.MeaningItemKind = iota
	meaningExactItem
	meaningShortItem
	meaningCandidatesItem
	meaningPassItem
	meaningCodeItem
	meaningKeptItem
)

var meaningItemMarker = [...]string{"walk", "exact", "short", "candidates", "pass", "code", "kept"}

type meaningItemStatement struct {
	sql     string
	first   int
	unread  []int
	without bool
}

type meaningItemArm struct {
	arm     *meaningVectorArmKind
	opener  string
	window  searchWindow
	seen    int
	without bool
}

func meaningItemArmOf(arm *meaningVectorArmKind, window searchWindow, projects searchProjectScope) meaningItemArm {
	seen := searchMeaningSeenParam
	if window == searchUntil {
		seen = searchMeaningSeenParamUntil
	}
	return meaningItemArm{arm: arm, opener: searchQOpenerIn(12, window, true, projects), window: window, seen: seen}
}

func (a meaningItemArm) leftOut(first, own int) (string, int) {
	if !a.without {
		return "", own
	}
	return "\n     and v.owner_id <> all(" + searchParam(first+own) + "::text[])", own + 1
}

type meaningItemFormKey struct {
	arm      *meaningVectorArmKind
	kind     core.MeaningItemKind
	window   searchWindow
	projects searchProjectScope
	without  bool
}

var meaningItemForms sync.Map

func meaningItemSQL(arm *meaningVectorArmKind, kind core.MeaningItemKind, window searchWindow, projects searchProjectScope) meaningItemStatement {
	return meaningItemSQLOf(meaningItemFormKey{arm: arm, kind: kind, window: window, projects: projects})
}

func meaningItemSQLOf(key meaningItemFormKey) meaningItemStatement {
	if built, ok := meaningItemForms.Load(key); ok {
		return built.(meaningItemStatement)
	}
	a := meaningItemArmOf(key.arm, key.window, key.projects)
	a.without = key.without && key.kind != meaningCandidatesItem
	built, _ := meaningItemForms.LoadOrStore(key, a.statement(key.kind))
	return built.(meaningItemStatement)
}

func meaningItemRows(cte string) string {
	return "coalesce((select jsonb_agg(to_jsonb(x)) from " + cte + " x), '[]')::text"
}

func (a meaningItemArm) statement(kind core.MeaningItemKind) meaningItemStatement {
	k := a.arm
	first := a.seen + 4
	param := func(offset int) string { return searchParam(first + offset) }
	credential := searchParam(a.seen)
	tests := `
     and ` + k.live(credential) + `
     and ` + k.readable + k.filters(a.window)
	source := meaningVectorSourceRead(k.kind, "$11")
	scope := ` and v.kind = '` + k.kind + `' and v.model = $11`
	row := func(distance string) string {
		return "v.id as meaning_id, v.owner_id as meaning_owner, v.project_key as meaning_project, " + distance + " as meaning_distance"
	}
	marker := "/* meaning " + meaningItemMarker[kind] + " " + k.graph.Key
	var body, answer string
	own := 0
	switch kind {
	case meaningWalkItem:
		project, order := param(0), k.walkOrder(param(1))
		var left string
		left, own = a.leftOut(first, 3)
		body = `meaning_vector_graphs as materialized (
  ` + meaningGraphCurrentSQL("array["+project+"::text]", k.graph.Key) + `
),
` + k.name + `_walk as materialized (
  select ` + row("("+order+")::float8") + `
    from meaning_vectors v` + k.reads + source + `, q
   where ` + meaningVectorGraphsGate + ` and v.project_key = ` + project + scope + tests + left + `
   order by ` + order + `
   limit ` + param(2) + `
),
`
		answer = "select (select current from meaning_vector_graphs), " + meaningItemRows(k.name+"_walk")
	case meaningExactItem, meaningShortItem:
		projects := ` = any(` + param(0) + `::text[])`
		own = 1
		if kind == meaningShortItem {
			own = 2
		}
		var left string
		left, own = a.leftOut(first, own)
		copies := `select v.project_key, v.kind, v.id, v.owner_id, v.model, coalesce(v.item_vector, v.embedding) <=> $9::vector::halfvec(1536) as distance
            from meaning_vectors v
           where v.project_key` + projects + scope + left
		flag, where := "true", "true"
		if kind == meaningShortItem {
			walked := param(1)
			body = `counted as materialized (
  select count(*) as n from (
    select 1
      from meaning_vectors v` + k.reads + source + `, q
     where v.project_key` + projects + scope + tests + left + `
     limit ` + walked + ` + 1) s
),
`
			where += " and (select n from counted) > " + walked
			flag = "(select n from counted) > " + walked
		}
		body += k.name + `_exact as materialized (
  select ` + row("v.distance") + `
    from (` + copies + `
           order by distance) v` + k.reads + source + `, q
   where ` + where + tests + `
   order by v.distance
   ` + searchWindowLimit + `
),
`
		answer = "select " + flag + ", " + meaningItemRows(k.name+"_exact")
	case meaningCandidatesItem:
		own = 8
		body = `meaning_keyed as (
  select w.project_key, w.id, w.owner_id, m.embedding <=> $9::vector::halfvec(1536) as distance
    from unnest(` + param(0) + `::text[], ` + param(1) + `::text[], ` + param(2) + `::text[]) as w(project_key, id, owner_id)
    cross join lateral (select coalesce(m.item_vector, m.embedding) as embedding from meaning_vectors m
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
		answer = "select true, coalesce((select jsonb_agg(to_jsonb(a) order by " + meaningArmOrder + ") from " + k.name + " a(" + meaningArmColumnNames + ")), '[]')::text"
	}
	text := marker + " */" + a.opener + body
	unread := searchParamsUnread(text+answer, first+own-1)
	return meaningItemStatement{sql: text + meaningArmsUnreadSQL(unread) + answer, first: first, unread: unread, without: a.without}
}

func meaningGraphCurrentSQL(projects, key string) string {
	return `select coalesce(bool_and(case when x.oid is null then false
                                    else x.oid = to_regclass(format('public.%I', x.relname))::oid
                                         and x.relfilenode = pg_relation_filenode(x.oid)
                                         and c.relfilenode = pg_relation_filenode(c.oid)
                                         and pg_partition_root(c.oid) is not null end), false) as current
    from unnest(` + projects + `) k
    left join pg_class c on c.relnamespace = 'public'::regnamespace and c.relname = public.meaning_vectors_partition_name(k)
    left join pg_class x on x.relnamespace = c.relnamespace and x.relname = c.relname || '` + store.MeaningGraphName("", key) + `'`
}

type meaningSlice struct {
	arm     *meaningVectorArmKind
	project string
	reach   store.MeaningReach
}

func (s *Server) meaningGraphKindOf(arm *meaningVectorArmKind) store.MeaningGraphKind {
	return s.aroundMeaningGraphKind(arm.graph)
}

func (s *Server) queueMeaningSlices(b *pgx.Batch, arms []*meaningVectorArmKind, projects []string, read *[]meaningSlice) {
	kinds := make([]store.MeaningGraphKind, len(arms))
	for index, arm := range arms {
		kinds[index] = s.meaningGraphKindOf(arm)
	}
	store.QueueMeaningReach(b, projects, kinds, func(reach map[string]map[string]store.MeaningReach) {
		for _, arm := range arms {
			byProject := reach[arm.graph.Key]
			for _, project := range slices.Sorted(maps.Keys(byProject)) {
				*read = append(*read, meaningSlice{arm: arm, project: project, reach: byProject[project]})
			}
		}
	})
}
