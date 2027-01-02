package searchkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const searchAsOfDocumentWords = `v.search @@ ` + searchAsOfQueryWords

func searchAsOfPriceOfRow(number string) string {
	return ` and (case when ` + number + ` < 0 then (select count(*) from generate_series(1, ` + number + `)) else 0 end) is not null`
}

var searchAsOfPriceOfWords = searchAsOfPriceOfRow("v.number")

const searchAsOfPhrase = `(
          select found[1]
            from q cross join lateral regexp_matches(querytree(q.tsq), '''(?:[^'']|'''')*''(?: <(?:-|[0-9]+)> ''(?:[^'']|'''')*'')+', 'g') found
           where regexp_replace(querytree(q.tsq), '''(?:[^'']|'''')*''', '', 'g') !~ '\|'
           order by regexp_count(found[1], ' <'), found[1] limit 1)`

func searchAsOfWordsOf(query string) string {
	return `array(
          select distinct replace(replace(found[1], '''''', ''''), '\\', '\')
            from q cross join lateral regexp_matches(` + query + `, '''((?:[^'']|'''')*)''', 'g') found)`
}

func searchAsOfDocumentsWithTheWords(cut, written string) string {
	return `(
              select v.artifact_id, v.created_at, case when v.words_version = v.number then v.words_no end as no, v.search
                from document_search v, q
               where querytree(q.tsq) <> 'T' and ` + searchAsOfDocumentWords + searchAsOfPriceOfWords + ` and v.created_at <= ` + cut + written + `
              union all
              select v.artifact_id, v.created_at, null::integer, v.search
                from document_search v, q
               where querytree(q.tsq) = 'T' and v.created_at <= ` + cut + written + `
              offset 0)`
}

func searchAsOfDocumentsOfTheReader(cut, written string) string {
	ofTheReader := `a.project_key in (select p.key from projects p where ` + searchOneProject.ofReadable("p.key") + `)`
	return `(
          select v.artifact_id, v.created_at, v.no, v.search, a.kind, a.issue_key, a.created_by
            from ` + searchAsOfDocumentsWithTheWords(cut, written) + ` v
            join public.artifacts a on a.id = v.artifact_id
           where ` + searchPlanNeutral(asof.DocumentMayStand("a", cut)+` and `+ofTheReader) + `
          offset 0)`
}

func searchAsOfNewestDocuments(cut, written, filters string) string {
	return `
      with hits as materialized (
        select v.artifact_id, v.created_at, v.no, case when v.no is null then v.search end as search
          from ` + searchAsOfDocumentsOfTheReader(cut, written) + ` v, q
         where v.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = v.artifact_id and ad.deleted_at is not null)` + filters + `
      ), holders as materialized (
        select w.no
          from document_words w
         where w.word = any(` + searchAsOfWordsOf(searchAsOfPhrase) + `)
           and w.no = any(array(select hits.no from hits where hits.no is not null))
         group by w.no
        having ` + store.SearchOfDocumentWords("w") + ` @@ ` + searchAsOfPhrase + `::tsquery
      )
      select hits.artifact_id, hits.created_at, hits.search from hits where hits.no is null
      union all
      select any_value(r.artifact_id), any_value(r.created_at), ` + store.SearchOfDocumentWords("r") + `
        from (select hits.no, hits.artifact_id, hits.created_at, null::text as word, null::text as places
                from hits where hits.no is not null
              union all
              select w.no, null, null, w.word, w.places
                from document_words w
               where w.word = any(` + searchAsOfWordsOf("q.tsq::text") + `)
                 and w.no = any(case when ` + searchAsOfPhrase + ` is null then array(select hits.no from hits where hits.no is not null)
                                     else array(select holders.no from holders) end)) r
       group by r.no`
}

func searchAsOfDocumentsThen(cut, columns, issue, issueOfChanged, written string, filters func(status, author string) string) string {
	return columns + `
    from (` + searchAsOfNewestDocuments(cut, written, filters(searchAsOfIssueStatusOf("v.issue_key", cut), "v.created_by")) + `) v
    join artifacts a on a.id = v.artifact_id` + issue + `, q
   where v.search @@ q.tsq
  union all
` + columns + `
    from q cross join document_search d
    join public.artifacts changed on changed.id = d.artifact_id
    join projects p on p.key = changed.project_key
    cross join lateral (
      select o.number, o.created_at, ` + versions.SearchForQuery("o", searchAsOfWordsRead) + ` as search
        from (select n.id, n.artifact_id, n.number, n.created_at, n.search from artifact_versions n
               where n.artifact_id = changed.id and ` + versions.IsDocument("n") + `
               order by n.number desc limit 1) o
      offset 0) v
    cross join lateral (select x.* from artifacts x where x.id = changed.id and v.search @@ q.tsq offset 0) a` + issueOfChanged + `
   where changed.kind = 'doc' and ` + asof.DocumentMayStand("changed", cut) + `
     and not exists (select 1 from artifact_deletions ad where ad.artifact_id = changed.id and ad.deleted_at is not null)
     and d.created_at > ` + cut + ` and v.search @@ q.tsq and ` + searchOneProject.ofReadable("p.key") + filters("i.status", "changed.created_by") + `
  union all
` + columns + `
    from q cross join lateral (` + searchAsOfReadableVersionsWithoutWords + `
      offset 0) w
    cross join lateral (select w.created_at, document_version_words(` + versions.TextOf("w") + `) as search offset 0) v
    join artifacts a on a.id = w.artifact_id` + issueOfChanged + `
   where v.search @@ q.tsq` + filters("i.status", "a.created_by")
}

var searchAsOfReadableVersionsWithoutWords = `
      select n.artifact_id, n.number, n.created_at, n.markdown
        from unnest(array(select x.id from artifact_versions x where x.search is null and x.mime is null` + searchAsOfPriceOfRow("x.number") + `)) as waiting (id)
        join artifact_versions n on n.id = waiting.id
        join artifacts a on a.id = n.artifact_id
        join projects p on p.key = a.project_key
       where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
         and n.number = (select l.number from artifact_versions l
                          where l.artifact_id = n.artifact_id and ` + versions.IsDocument("l") + `
                          order by l.number desc limit 1)
         and ` + searchOneProject.ofReadable("p.key")
