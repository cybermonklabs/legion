package searchkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func searchAsOfWordsOf(query string) string {
	return `array(select distinct replace(replace(found[1], '''''', ''''), '\\', '\')
                from regexp_matches(` + query + `, '''((?:[^'']|'''')*)''', 'g') found)`
}

const searchAsOfPhrase = `(
        select found[1]
          from regexp_matches(querytree(q.tsq), '''(?:[^'']|'''')*''(?: <(?:-|[0-9]+)> ''(?:[^'']|'''')*'')+', 'g') found
         where regexp_replace(querytree(q.tsq), '''(?:[^'']|'''')*''', '', 'g') !~ '\|'
         order by regexp_count(found[1], ' <') limit 1)`

func searchAsOfDocumentWords(cut string) string {
	return `(select v.* from q cross join lateral dispatch_document_words(
        ` + searchAsOfWordsOf("q.tsq::text") + `,
        case when querytree(q.tsq) <> 'T' then ` + searchAsOfQueryWords + ` end,
        ` + searchAsOfWordsOf(searchAsOfPhrase) + `,
        ` + searchAsOfPhrase + `::tsquery, $2, ` + cut + `) v)`
}

func searchAsOfDocumentsThen(cut, columns, issue, issueOfChanged, filters string) string {
	newest := `
    join artifacts a on a.id = v.artifact_id` + issue + `
    join projects p on p.key = a.project_key, q
   where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
     and v.search @@ q.tsq and ` + searchOneProject.ofReadable("p.key") + ` and v.created_at <= ` + cut + filters
	return columns + `
    from ` + searchAsOfDocumentWords(cut) + ` v` + newest + `
  union all
` + columns + `
    from document_search v` + newest + ` and ` + searchAsOfQueryTree + ` = 'T'
  union all
` + columns + `
    from q cross join document_search d
    join public.artifacts changed on changed.id = d.artifact_id
    join projects p on p.key = changed.project_key
    cross join lateral (select n.number, n.created_at, ` + versions.SearchOf("n") + ` as search from artifact_versions n
                         where n.artifact_id = changed.id and ` + searchAsOfByNumberAndTime("n") + ` and ` + versions.IsDocument("n") + `
                         order by n.number desc limit 1) v
    cross join lateral (select x.* from artifacts x where x.id = changed.id and v.search @@ q.tsq offset 0) a` + issueOfChanged + `
   where changed.kind = 'doc' and ` + asof.DocumentMayStand("changed", cut) + `
     and not exists (select 1 from artifact_deletions ad where ad.artifact_id = changed.id and ad.deleted_at is not null)
     and d.created_at > ` + cut + ` and v.search @@ q.tsq and ` + searchOneProject.ofReadable("p.key") + filters + `
  union all
` + columns + `
    from q cross join lateral (` + searchAsOfReadableVersionsWithoutWords + `
      offset 0) w
    cross join lateral (select w.created_at, document_version_words(` + versions.TextOf("w") + `) as search offset 0) v
    join artifacts a on a.id = w.artifact_id` + issueOfChanged + `
    join projects p on p.key = a.project_key
   where v.search @@ q.tsq` + filters
}

func searchAsOfByNumberAndTime(version string) string {
	return "(" + version + ".number, " + version + ".created_at) <= (2147483647, 'infinity')"
}

var searchAsOfReadableVersionsWithoutWords = `
      select n.artifact_id, n.number, n.created_at, n.markdown
        from unnest(array(select x.id from artifact_versions x where x.search is null and x.mime is null)) as waiting (id)
        join artifact_versions n on n.id = waiting.id
        join artifacts a on a.id = n.artifact_id
        join projects p on p.key = a.project_key
       where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
         and n.number = (select l.number from artifact_versions l
                          where l.artifact_id = n.artifact_id and ` + searchAsOfByNumberAndTime("l") + ` and ` + versions.IsDocument("l") + `
                          order by l.number desc limit 1)
         and ` + searchOneProject.ofReadable("p.key")
