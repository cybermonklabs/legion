package api

import (
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

var zzForm atomic.Int32

const (
	zzRow = iota
	zzHead
	zzMain
)

func zzMainPostWindows(kind, cut, key string, scope meaningProjectScope, windowFilter, kept, check, held, limit string) string {
	return `(
      with item_tests as materialized (
        select jsonb_object_agg(` + key + `::text, ` + kept + `) as kept` + check + `
      )
      select w.window_id, w.covers, w.item, w.distance, w.kept
        from ` + searchAsOfWindows(kind, cut, windowItemUUID, scope, windowFilter, "true", "entry.kept", `
                  from (select (select t.kept from item_tests t) -> (`+windowItemUUID+`)::text as kept offset 0) entry, q
                 where case when entry.kept is null then false else `+held+` end`, limit) + `
    ) w`
}

func zzMainDocumentLegs(cut string) string {
	columns := `  select 'document' as kind, 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, v.created_at),
         false, ` + searchKeywordRank("v.search")
	return columns + `
    from document_search v
    join artifacts a on a.id = v.artifact_id
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key, q
   where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
     and v.search @@ q.tsq and ` + searchOneProject.ofReadable("p.key") + ` and v.created_at <= ` + cut +
		searchRowFilters("i.status", "a.created_by", "v.created_at", searchSince) + `
  union all
` + columns + `
    from document_search d
    join artifacts a on a.id = d.artifact_id
    cross join lateral (select n.number, n.created_at, ` + versions.SearchOf("n") + ` as search from artifact_versions n
                         where n.artifact_id = a.id and ` + versions.IsDocument("n") + `
                         order by n.number desc limit 1) v
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key, q
   where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
     and d.created_at > ` + cut + ` and v.search @@ q.tsq and ` + searchOneProject.ofReadable("p.key") +
		searchRowFilters("i.status", "a.created_by", "v.created_at", searchSince)
}

func zzHeadDocumentLegs(cut string) string {
	columns := `  select 'document' as kind, 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, v.created_at),
         false, ` + searchKeywordRank("v.search")
	return columns + `
    from document_search v
    join artifacts a on a.id = v.artifact_id
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key, q
   where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
     and v.search @@ q.tsq and ` + searchOneProject.ofReadable("p.key") + ` and v.created_at <= ` + cut +
		searchRowFilters("i.status", "a.created_by", "v.created_at", searchSince) + `
  union all
` + columns + `
    from q cross join document_search d
    join artifacts a on a.id = d.artifact_id
    cross join lateral (select n.number, n.created_at, ` + versions.SearchOf("n") + ` as search from artifact_versions n
                         where n.artifact_id = a.id and ` + versions.IsDocument("n") + `
                         order by n.number desc limit 1) v
    left join lateral (select x.* from issues x where x.key = a.issue_key and v.search @@ q.tsq offset 0) i on true
    join projects p on p.key = a.project_key
   where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
     and d.created_at > ` + cut + ` and v.search @@ q.tsq and ` + searchOneProject.ofReadable("p.key") +
		searchRowFilters("i.status", "a.created_by", "v.created_at", searchSince)
}

func zzText(sql string) string {
	if zzForm.Load() != zzMain {
		return sql
	}
	if strings.Count(sql, "end as text\n    offset 0\n") != 1 {
		panic("the text block is not there once")
	}
	return strings.Replace(sql, "end as text\n    offset 0\n", "end as text\n", 1)
}
