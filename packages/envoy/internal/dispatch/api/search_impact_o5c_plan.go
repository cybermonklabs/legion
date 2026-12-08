package api

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	o5cMarkDrive   = "/* seedspeed-impact-o5c:drive */\n"
	o5cMarkLookup  = "/* seedspeed-impact-o5c:lookup */\n"
	o5cMarkCheck   = "/* seedspeed-impact-o5c:check */\n"
	o5cMarkCount   = "/* seedspeed-impact-o5c:count */\n"
	o5cMarkTied    = "/* seedspeed-impact-o5c:tied */\n"
	o5cMarkTerms   = "/* seedspeed-impact-o5c:terms */\n"
	o5cMarkOutside = "/* seedspeed-impact-o5c:outside */\n"
)

// Every positive word is counted exactly, by project/kind ranges of o5_impact_ordered. No
// visibility or corpus statistic affects scoring. The left join returns zero for absent words.
const o5cTermsSQL = o5cMarkTerms + `select w.slot, k.kind, count(p.item), coalesce(max(p.impact), 0::float8)
  from unnest($1::text[]) with ordinality w(word, slot)
  cross join unnest(array['issue','document','comment','ask','message']) k(kind)
  left join public.o5_impact_postings p on p.lexeme = w.word and p.kind = k.kind
    and p.project_key = any($2::text[])
 group by w.slot, k.kind order by w.slot, k.kind`

// The GIN-compatible walk can reach stored projects outside the readable-project count
// cache. One first entry of o5_impact_ordered per extra project/word/kind supplies their exact
// maxima without counting their postings. The driver frontier supplies its own bound.
const o5cMaximaSQL = o5cMarkTerms + `select w.slot, k.kind, max(p.impact)
  from unnest($1::text[]) with ordinality w(word, slot)
  cross join unnest($2::text[]) projects(project_key)
  cross join unnest($3::text[]) k(kind)
  cross join lateral (select impact from public.o5_impact_postings
    where lexeme = w.word and project_key = projects.project_key and kind = k.kind
    order by impact desc, item limit 1) p
 where w.word <> $4::text
 group by w.slot, k.kind order by w.slot, k.kind`

// The two cursor seeks stay separate, as in impactPostingsSQL. fetched retains every posting
// the seeks return before the per-kind merge, so fetched_count reports those reads, not just the
// rows that survived the merge's depth. An item has at most one project in the postings.
const o5cDriveSQL = o5cMarkDrive + `with fetched as materialized (
  select l.slot, p.item, p.impact
    from unnest($1::text[], $2::text[], $3::float8[], $4::text[]) with ordinality
         l(word, kind, frontier, last_item, slot)
    cross join unnest($5::text[]) projects(project_key)
    cross join lateral (
      (select item, impact from public.o5_impact_postings
        where lexeme = l.word and project_key = projects.project_key and kind = l.kind
          and impact = l.frontier and item > l.last_item order by item limit $6)
      union all
      (select item, impact from public.o5_impact_postings
        where lexeme = l.word and project_key = projects.project_key and kind = l.kind
          and impact < l.frontier order by impact desc, item limit $6)
    ) p
), numbered as (
  select *, row_number() over(partition by slot order by impact desc, item) as pos,
    count(*) over(partition by slot) as fetched_count from fetched)
select slot, item, impact, fetched_count from numbered where pos <= $6 order by slot, pos`

// One row is returned for every requested term, absent keys included. The known driver impact
// ($4/$5) needs no primary-key probe. OFFSET 0 keeps the other terms as parameterized probes
// rather than a join against every posting of a lexeme. Row order preserves C-sorted positive
// summation, with the driver term in its original position; negative terms follow.
const o5cLookupSQL = o5cMarkLookup + `select c.kind, c.id, w.slot,
    case when w.word = $4::text then c.known_impact else coalesce(p.impact, 0::float8) end
  from unnest($1::text[], $2::text[], $5::float8[]) with ordinality c(kind, id, known_impact, candidate)
  cross join unnest($3::text[]) with ordinality w(word, slot)
  left join lateral (select impact from public.o5_impact_postings
    where w.word <> $4::text and kind = c.kind and item = c.id and lexeme = w.word offset 0) p on true
 order by c.candidate, w.slot`

const o5cGINOutsideSource = `(select si.* from search_items si where si.project_key is null
  union all
  select si.* from graph_nodes g join search_items si on si.node_kind = g.kind and si.node_id = g.id
    where g.visibility = 'author' and si.project_key is not null
  union all
  select si.* from public.o5b_unposted u join search_items si on si.kind = u.kind and si.id = u.item
    where si.project_key is not null and not exists(select from graph_nodes g
      where g.kind = si.node_kind and g.id = si.node_id and g.visibility = 'author')) s`

// o5cLiveRows checks the same match, kind predicates, filters, visibility and access as
// buildSearchKeywordLegsFrom plus searchKindsCTE, without any score computation or depth cut.
// source supplies candidate(kind,id,score). Each candidate probes search_items by primary key
// behind OFFSET 0: even a large count cannot turn this into the full-word GIN bitmap O5b's
// later count batches could build. Every issue-owned item uses the joined live issue's project
// for access, never the posting's or search_items' cached project. Projectless ownership retains
// searchItemAccess's own conversation/document rule.
func (r impactRead) o5cLiveRows(source string) string {
	item := store.CanonicalUUID("s.id")
	issueKey := `case s.kind when 'issue' then i.key when 'document' then a.issue_key
    when 'comment' then c.issue_key when 'ask' then k.issue_key when 'message' then m.issue_key end`
	ownerProject := `case when s.kind = 'document' then p.key else owner_project.key end`
	projectAccess := `(case when ` + issueKey + ` is not null then ` + access.ProjectClause("i.project_key", "$9") + `
    else ` + searchItemAccess("s.kind", "s.id", issueKey, ownerProject, "$9") + ` end)`
	visible := refs.VisibleEnd(`case s.kind when 'document' then 'artifact' else s.kind end`, "s.id", false, "$8")
	predicates := []string{
		`(s.kind = 'issue' and i.key is not null and not (i.key = any(q.own_keys))` + searchRowFilters("i.status", "i.created_by", "i.updated_at", searchUntil) + `)`,
		`(s.kind = 'document' and a.kind = 'doc' and p.key is not null` + searchRowFilters("i.status", "a.created_by", "s.written_at", searchUntil) + `)`,
		`(s.kind = 'comment' and c.id is not null and c.deleted_at is null` + searchRowFilters("i.status", "c.author", "coalesce(c.edited_at, c.created_at)", searchUntil) + `)`,
		`(s.kind = 'ask' and k.id is not null` + searchRowFilters("i.status", "k.author", "coalesce(k.edited_at, k.created_at)", searchUntil) + `)`,
		`(s.kind = 'message' and m.id is not null and m.deleted_at is null and i.key is not null` + searchRowFilters("i.status", "m.author", "coalesce(m.edited_at, m.created_at)", searchUntil) + `)`,
	}
	var selected []string
	for i, kind := range searchIndexedKinds {
		if r.parameters.kinds.ranks(kind) {
			selected = append(selected, predicates[i])
		}
	}
	predicate := "false"
	if len(selected) != 0 {
		predicate = strings.Join(selected, "\n or ")
	}
	return `select s.kind, s.id, candidate.score as r,
    case s.kind when 'issue' then i.updated_at when 'document' then coalesce(i.updated_at, s.written_at)
      when 'comment' then coalesce(i.updated_at, c.created_at) when 'ask' then coalesce(i.updated_at, k.created_at)
      when 'message' then i.updated_at end as updated_at
  from ` + source + `
  cross join lateral (select si.* from search_items si
    where si.kind = candidate.kind and si.id = candidate.id offset 0) s
  left join artifacts a on s.kind = 'document' and a.id = ` + item + `
  left join comments c on s.kind = 'comment' and c.id = ` + item + `
  left join asks k on s.kind = 'ask' and k.id = ` + item + `
  left join messages m on s.kind = 'message' and m.id = ` + item + `
  left join issues i on i.key = case s.kind when 'issue' then s.id when 'document' then a.issue_key
    when 'comment' then c.issue_key when 'ask' then k.issue_key when 'message' then m.issue_key end
  left join projects p on s.kind = 'document' and p.key = a.project_key
  left join artifacts owner_document on owner_document.id = case s.kind when 'comment' then c.artifact_id
    when 'ask' then coalesce(k.artifact_id, k.block_artifact_id) end
  left join projects owner_project on owner_project.key = owner_document.project_key
  cross join q
 where s.search @@ q.tsq and ` + r.parameters.projectScope().of("s.project_key") + `
   and (` + predicate + `) and ` + visible + ` and ` + projectAccess
}

func (r impactRead) o5cCheckStatement(marker string) string {
	return marker + r.q() + r.o5cLiveRows(`unnest($10::text[], $11::text[], $12::float8[]) candidate(kind,id,score)`) + `
   and not exists(select from graph_nodes g where g.kind = s.node_kind
     and g.id = s.node_id and g.visibility = 'author')`
}

// This is O5's own complete count, with only its cap removed. The untimed reference pass binds
// r.args and reads the exact full-query visible count; no word frequency approximates access.
func (r impactRead) o5cReferenceCountStatement() string {
	return strings.Replace(r.countStatement(), "impact_counted as (select 1 from kinds limit 10001)",
		"impact_counted as (select 1 from kinds)", 1)
}

// These are the exact outside-list candidates the native count examines, scoped and kind
// filtered but not matched or access filtered. The reference pass uses their count as the
// additive work allowance; o5b_unposted alone omits later author-only revocations.
func (r impactRead) o5cOutsideRows() string {
	return `select s.kind, s.id from ` + o5cGINOutsideSource + ` where ` +
		r.parameters.projectScope().of("s.project_key") + ` and not (` + impactExcludedKinds(r.parameters.kinds) + `)`
}

func (r impactRead) o5cOutsideCountStatement() string {
	return "/* seedspeed-impact-o5c:outside-count */\n" + r.q() + `select count(*) from (` + r.o5cOutsideRows() + `) outside_rows`
}

// One lazy statement walks the driver postings in index key order, checks each candidate, and
// ends at the 10,001st visible row. The sentinel makes an exhausted walk report trailing rejected
// rows too. row_number() without an order streams; the only consumer stops on its visible limit,
// so neither the counter nor a second CTE consumer forces the rest of the posting range to run.
func (r impactRead) o5cCountStatement() string {
	own := strings.TrimSuffix(strings.TrimPrefix(r.kinds(`(select * from search_items where false) s`, false), r.prefix), ",\n")
	excluded := r.parameters.kinds.exclusionOn("p.kind")
	if excluded == "" {
		excluded = "false"
	}
	// kinds is used only for the independent own-key arm here. All matching issue rows exclude
	// those keys, exactly as O5 does, so the keys are counted once even if they also match.
	return o5cMarkCount + r.prefix + own + `,
  own_count as (select count(*) as n from kinds),
  raw_candidates as (
    ` + r.o5cOutsideRows() + `
    union all
    select p.kind, p.item from unnest($11::text[]) projects(project_key)
    cross join lateral (select kind, item from public.o5_impact_postings p
      where lexeme = $10 and project_key = projects.project_key
        and not (` + excluded + `)
      order by kind, impact desc, item offset 0) p
    where not exists(select from search_items si join graph_nodes g
      on g.kind = si.node_kind and g.id = si.node_id and g.visibility = 'author'
      where si.kind = p.kind and si.id = p.item)
  ), numbered as materialized (
    select row_number() over() as scanned, raw.kind, raw.id, raw.sentinel from (
      select kind, id, false as sentinel from raw_candidates
      union all select null::text, null::text, true) raw
  ), counted as materialized (
    select n.scanned, n.sentinel from numbered n
     where n.sentinel or exists (` + r.o5cLiveRows(`(select n.kind, n.id, 0::float8 as score) candidate`) + `)
     limit (select greatest(0, 10001 - n) from own_count)
  ) select least(10001, (select n from own_count) + count(*) filter(where not sentinel)),
      coalesce(max(scanned - case when sentinel then 1 else 0 end), 0)
    from counted`
}
