package api

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// meaningVectorWalkDepth is the number of windows walked before reranking by the full vector.
const meaningVectorWalkDepth = 3000

const meaningVectorPrefixDistance = `v.embedding_prefix <=> subvector($9::vector, 1, 1024)::halfvec(1024)`

// meaningVectorParams locates each arm's walked and exact project arrays and the shared no-project
// flag in a statement. Arms register in meaningVectorArmKinds in their binding order.
type meaningVectorParams struct{ first int }

func (p meaningVectorParams) walked(arm *meaningVectorArmKind) int {
	return p.first + 2*slices.Index(meaningVectorArmKinds, arm)
}
func (p meaningVectorParams) exact(arm *meaningVectorArmKind) int { return p.walked(arm) + 1 }
func (p meaningVectorParams) noProject() int                      { return p.first + 2*len(meaningVectorArmKinds) }

// meaningVectorArmKind supplies one kind's owner joins, visibility and filters to the shared walk.
// A statement writes meaningVectorGraphs before its arms and binds every registered arm's project
// arrays and the no-project flag where meaningVectorParams places them.
type meaningVectorArmKind struct {
	name, kind string
	selection  string
	reads      string
	live       func(credential string) string
	readable   string
	filters    func(window searchWindow) string
	projection string
	none       *meaningVectorNoProjectRead
}

// meaningVectorNoProjectRead describes an exact read of windows that have no project partition.
type meaningVectorNoProjectRead struct {
	reads string
	where func(credential string) string
}

// No search arm is registered yet; each consumer adds its arm in its binding order.
var meaningVectorArmKinds = []*meaningVectorArmKind{}

// searchMeaningVectorArm builds a kind's partition walk, exact read, optional no-project read and
// full-vector rerank. Every owner, visibility and query filter applies before the candidate limit.
func searchMeaningVectorArm(k *meaningVectorArmKind, window searchWindow, seen int, p meaningVectorParams) string {
	credential := searchParam(seen)
	tests := `
     and ` + k.live(credential) + `
     and ` + k.readable + k.filters(window)
	walk := k.name + `_walk as materialized (
  select ` + k.selection + `,
         v.embedding <=> $9::vector::halfvec(1536) as distance
    from meaning_vectors v` + k.reads + meaningVectorSourceRead(k.kind, "$11") + `, q
   where ` + meaningVectorGraphsGate + ` and v.project_key = any(` + searchParam(p.walked(k)) + `::text[]) and v.kind = '` + k.kind + `' and v.model = $11` + tests + `
   order by ` + meaningVectorPrefixDistance + `
   limit ` + strconv.Itoa(meaningVectorWalkDepth) + `
),
`
	exact := k.name + `_exact as materialized (
  select ` + k.selection + `,
         v.distance
    from (select v.project_key, v.kind, v.id, v.owner_id, v.model, v.embedding <=> $9::vector::halfvec(1536) as distance
            from meaning_vectors v
           where v.project_key = any(` + searchParam(p.exact(k)) + `::text[]) and v.kind = '` + k.kind + `' and v.model = $11
           order by distance) v` + k.reads + meaningVectorSourceRead(k.kind, "$11") + `, q
   where true` + tests + `
   order by v.distance
   ` + searchWindowLimit + `
),
`
	reads := "select * from (select * from " + k.name + "_walk order by distance " + searchWindowLimit + ") w\n   union all select * from " + k.name + "_exact"
	none := ""
	if k.none != nil {
		none = k.name + `_none as materialized (
  select ` + k.selection + `,
         e.embedding <=> $9::vector as distance
    from embeddings e` + k.none.reads + `, q
   where ` + searchParam(p.noProject()) + `::boolean and e.kind = '` + k.kind + `' and e.project_key is null
     and e.embedding is not null and e.model = $11
     and ` + meaningVectorTestNeutral("e.embedded_hash = e.content_hash") + `
     and ` + k.none.where(credential) + k.filters(window) + `
   order by (e.embedding <=> $9::vector) + 0
   ` + searchWindowLimit + `
),
`
		reads += "\n   union all select * from " + k.name + "_none"
	}
	return walk + exact + none + k.name + `_candidates as (
  select * from (` + reads + `) u
   order by distance
   ` + searchWindowLimit + `
),
` + k.projection
}

// meaningVectorTestNeutral keeps a true/false/null test equivalent while avoiding the planner's
// default equality selectivity for comparisons between columns.
func meaningVectorTestNeutral(test string) string {
	return `(nullif(` + test + `, false) is not null)`
}

// meaningVectorSourceRead joins the current source row for the copy's kind, id and model.
func meaningVectorSourceRead(kind, model string) string {
	return `
    join lateral (select e.id, e.covers from embeddings e
                   where e.kind = '` + kind + `' and e.id = v.id and e.embedding is not null and e.model = ` + model + `
                     and ` + meaningVectorTestNeutral("e.embedded_hash = e.content_hash") + `
                   limit 1) e on true`
}

// meaningVectorLocksSQL takes ACCESS SHARE on the selected partitions and their indexes until the
// transaction ends. With force_custom_plan, it does not lock unselected partitions.
const meaningVectorLocksSQL = `select 1 from public.meaning_vectors where $1::text[] is null or project_key = any($1::text[]) limit 0`

// meaningVectorGraphsSQL compares the snapshot's named partition and graph with the catalog view
// of a statement. A previously prepared standalone gate can still see the old graph once after a
// swap, so the gate belongs in the same statement as the walk, not in a preceding read. The
// post-walk check detects a replacement once the backend sees it. An empty or missing graph set
// is not current. The transaction must use repeatable read.
func meaningVectorGraphsSQL(projects string) string {
	return `select coalesce(bool_and(case when x.oid is null then false
                                    else x.oid = to_regclass(format('public.%I', x.relname))::oid
                                         and x.relfilenode = pg_relation_filenode(x.oid)
                                         and c.relfilenode = pg_relation_filenode(c.oid) end), false) as current
    from unnest(` + projects + `) k
    left join pg_class c on c.relnamespace = 'public'::regnamespace and c.relname = public.meaning_vectors_partition_name(k)
    left join pg_class x on x.relnamespace = c.relnamespace and x.relname = c.relname || '_hnsw'`
}

// meaningVectorGraphs is the CTE meaningVectorGraphsGate reads, over the projects every arm walks.
// It also names every arm's exact projects and the no-project flag, so a parameter that an arm the
// statement does not rank leaves unread still has a type, as PostgreSQL requires of every bound
// parameter.
func meaningVectorGraphs(p meaningVectorParams) string {
	walked := make([]string, 0, len(meaningVectorArmKinds))
	columns := []string{"g.current"}
	for _, arm := range meaningVectorArmKinds {
		walked = append(walked, searchParam(p.walked(arm))+"::text[]")
		columns = append(columns, searchParam(p.exact(arm))+"::text[] as "+arm.name+"_exact")
	}
	columns = append(columns, searchParam(p.noProject())+"::boolean as no_project")
	return `meaning_vector_graphs as materialized (
  select ` + strings.Join(columns, ", ") + `
    from (` + meaningVectorGraphsSQL(strings.Join(walked, " || ")) + `) g
),
`
}

// meaningVectorGraphsGate is evaluated before a walk and prevents it from using a swapped graph.
const meaningVectorGraphsGate = `(select current from meaning_vector_graphs)`

// meaningVectorGraphsHeld reports whether the walked graphs still match the transaction's snapshot.
// A failed check is not evidence that a graph is held.
func meaningVectorGraphsHeld(ctx context.Context, tx pgx.Tx, walked []string) bool {
	var held bool
	if err := tx.QueryRow(ctx, meaningVectorGraphsSQL("$1::text[]"), walked).Scan(&held); err != nil {
		slog.Warn("dispatch search: checking meaning vector graphs failed", "error", err)
		return false
	}
	return held
}
