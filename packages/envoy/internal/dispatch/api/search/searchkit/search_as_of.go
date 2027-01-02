package searchkit

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func searchAsOfVersions(versions searchVersions, ranksFirst bool, seen int, kinds SearchKinds) string {
	posts := searchAsOfPosts
	if ranksFirst {
		posts = searchAsOfRankedTexts(versions, seen, "$7", kinds.candidateKinds()) + ",\n" + searchAsOfKeptTexts
	}
	return searchAsOfMatchedTexts(versions, ranksFirst, kinds) + posts + searchAsOfIssues(searchAsOfLiteral(versions), ranksFirst, kinds.candidateKinds())
}

func searchAsOfMeaningTexts(versions searchVersions, ranksFirst bool, kinds SearchKinds) string {
	if !ranksFirst {
		return searchAsOfVersions(versions, false, searchMeaningSeenParam, kinds)
	}
	return "text_versions as not materialized " + versions.SQL() + ",\n" + searchAsOfWordsHeld + searchAsOfKeptTexts + searchAsOfIssues(searchAsOfLiteral(versions), true, kinds.candidateKinds())
}

func searchAsOfMatchedTexts(versions searchVersions, ranksFirst bool, kinds SearchKinds) string {
	columns := "v.kind, v.id, "
	if ranksFirst {
		columns = "v.kind, v.id, v.issue_key, v.project_key, "
	}
	wanted := " and " + kinds.versionsOn("v.stored_kind")
	if ranksFirst {
		wanted += SearchAsOfTextsOfProject
	}
	projection, ordinary, projected := "", "", ""
	if kinds&(1<<SearchCommentKind) == 0 {
		projection = searchAsOfProjectedStatusComments(searchAsOfLiteral(versions))
		ordinary = " and (v.kind <> 'comment' or v.id not in (select id from status_comment_versions))"
		projected = "\n  union all\n  " + "select " + columns + searchKeywordRank("v.search") + ` as r
    from status_comment_versions v, q where v.search @@ q.tsq`
	}
	matched := "select " + columns + searchKeywordRank("v.search") + " as r"
	return "text_versions as not materialized " + versions.SQL() + ",\n" + projection +
		"text_matched as materialized (\n" +
		"  " + matched + "\n" +
		"    from (select " + columns + "v.search from text_versions v, q\n" +
		"           where " + searchAsOfQueryTree + " <> 'T' and " + searchAsOfTextWords(versions) + wanted + ordinary + "\n" +
		"          offset 0) v, q\n" +
		"   where v.search @@ q.tsq\n" +
		"  union all\n" +
		"  " + matched + "\n" +
		"    from (select " + columns + "v.search from text_versions v, q\n" +
		"           where " + searchAsOfQueryTree + " = 'T'" + wanted + ordinary + "\n" +
		"          offset 0) v, q\n" +
		"   where v.search @@ q.tsq" + projected + "\n" +
		"),\n"
}

func searchAsOfProjectedStatusComments(cut string) string {
	return `status_comment_versions as materialized (
  select 'comment'::text as kind, c.id::text as id, c.issue_key, v.project_key,
         ` + searchStatusCommentVectorSQL(refs.StatusCommentProjectedSQL("v.body", searchViewer)) + ` as search
    from public.comments c
   cross join ` + searchAsOfVersionAt("comment", "c.id::text", "n.body, n.project_key", cut) + `
   where ` + refs.ViewerHidesProjectsSQL(searchViewer) + `
     and c.deleted_at is null and ` + refs.StatusCommentAuthorSQL("c.author") + `
),
`
}

const searchAsOfQueryTree = `(select querytree(q.tsq) from q)`

const searchAsOfQueryWords = `regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery`

func searchAsOfTextWords(versions searchVersions) string {
	if !versions.keyed {
		return "v.match_search @@ " + searchAsOfQueryWords
	}
	return "v.item = any(array(select k.item from q, public.dispatch_text_version_search_keys(" + searchAsOfQueryWords + ", null, null) k))"
}

func searchAsOfDocumentMatch(versions searchVersions) string {
	if !versions.keyed {
		return "v.search @@ " + searchAsOfDocumentWords
	}
	return "v.ctid = any(array(select k.item from q, public.dispatch_document_search_keys(" + searchAsOfDocumentWords + ", null, null) k))"
}

var searchAsOfPosts = `text_posts as materialized (
  select 'comment' as kind, text_post.id, text_post.issue_key, text_post.artifact_id, text_post.author, text_post.created_at, v.r
    from text_matched v cross join lateral ` + store.KeyOf("text_post", store.Key{Column: "id", Value: store.CanonicalUUID(`v.id`)}) + `
    join public.comments text_post on text_post.id = text_post_key.id
   where v.kind = 'comment' and text_post.deleted_at is null and ` + core.SearchCommentOwned("text_post") + `
  union all
  select 'ask', k.id, k.issue_key, k.artifact_id, k.author, k.created_at, v.r
    from text_matched v cross join lateral ` + store.KeyOf("k", store.Key{Column: "id", Value: store.CanonicalUUID(`v.id`)}) + `
    join ` + askrows.Now(askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.Author, askrows.CreatedAt)) + ` k on k.id = k_key.id
   where v.kind = 'ask'
),
`

func searchAsOfRankedTexts(versions searchVersions, seen int, depth string, kinds SearchKinds) string {
	matched := store.CanonicalUUID(`v.id`)
	readable := func(kind string) string {
		project := searchOneProject.ofReadable("v.project_key")
		posts, file, owned := "public.comments", "public.artifacts owned_file on owned_file.id = owned_post.artifact_id", core.SearchCommentOwned("owned_post")+" and "
		if kind == "ask" {
			owned = ""
			posts = askrows.Now(askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID))
			file = "lateral " + store.KeyOf("owned_file", store.Key{Column: "id", Value: "coalesce(owned_post.artifact_id, owned_post.block_artifact_id)"}) + ` on true
         left join public.artifacts owned_file on owned_file.id = owned_file_key.id`
		}
		return `(case when v.issue_key is not null then ` + project + `
       else exists (
         select from ` + store.KeyOf("owned_post", store.Key{Column: "id", Value: matched}) + `
         join ` + posts + ` owned_post on owned_post.id = owned_post_key.id
         left join public.issues owned_issue on owned_issue.key = owned_post.issue_key
         left join ` + file + `
          where ` + owned + searchOneProject.ofOwnedReadable("coalesce(owned_issue.project_key, owned_file.project_key)", "owned_file.session_id") + `
          offset 0) end)`
	}
	standing := func(kind, deleted string) string {
		arm := `  select v.kind, v.id, v.issue_key, null::timestamptz as created_at, v.r
    from text_matched v
   where v.kind = '` + kind + `' and ` + readable(kind) + `
     and ` + matched + ` is not null`
		if deleted != "" {
			arm += `
     and not exists (select from ` + store.KeyOf("d", store.Key{Column: "id", Value: matched}) + ` join public.` + deleted + ` d on d.id = d_key.id where d.deleted_at is not null)`
		}
		return arm
	}
	visible := func(kind string) string {
		if kind == "document" {
			return refs.VisibleEnd(SearchRowKinds, "'artifact'::text", "s.id", false, searchParam(seen))
		}
		return refs.VisibleKind(kind, "s.id", searchParam(seen))
	}
	bound := func(kind string) string {
		return `  select '` + kind + `' as kind, (
           select min(top.r) from (
             select s.r from (select w.id, w.r from text_standing w where w.kind = '` + kind + `' order by w.r desc offset 0) s
              where ` + visible(kind) + `
              order by s.r desc limit ` + depth + `) top) as r`
	}
	matchedDocuments, standingDocuments, documentBound := "", "", ""
	if kinds&(1<<searchDocumentKind) == 0 {
		matchedDocuments = "document_matched as materialized (\n" + searchAsOfMatchedDocuments(versions) + "\n),\n"
		standingDocuments = "\n  union all\n  select 'document', d.id::text, d.issue_key, d.created_at, d.r from document_matched d"
		documentBound = "\n  union all\n" + bound("document")
	}
	return matchedDocuments + `text_standing as materialized (
` + standing("comment", "comments") + `
  union all
` + standing("ask", "") + `
  union all
` + searchAsOfStandingIssues + standingDocuments + `
),
text_bounds as materialized (
` + bound("comment") + `
  union all
` + bound("ask") + `
  union all
` + bound("issue") + documentBound + `
)`
}

var searchAsOfKeptTexts = `text_candidates as materialized (
  select w.kind, w.id::uuid as id, w.r
    from text_standing w join text_bounds b on b.kind = w.kind and w.r >= b.r
   where w.kind in ('comment', 'ask')
),
text_posts as materialized (
` + searchAsOfKept("comment", "text_post.id, text_post.issue_key, text_post.artifact_id, text_post.created_at", "public.comments", "text_post") + ` and ` + core.SearchCommentOwned("text_post") + `
  union all
` + searchAsOfKept("ask", "k.id, k.issue_key, k.artifact_id, k.created_at",
	askrows.Now(askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.CreatedAt)), "k") + `
),
`

func searchAsOfKept(kind, columns, posts, alias string) string {
	return `  select w.kind, ` + columns + `, w.r
    from text_candidates w
    join ` + posts + ` ` + alias + ` on ` + alias + `.id = w.id
   where w.kind = '` + kind + `'`
}

const searchWordsDepthParam = "$3"

func searchAsOfWordsQuery(versions searchVersions, kinds SearchKinds) string {
	documents := "'[]'"
	if kinds&(1<<searchDocumentKind) == 0 {
		documents = `(select coalesce(json_agg(d), '[]') from document_matched d where d.id::text in (select w.id from text_kept w where w.kind = 'document'))`
	}
	cut, seen := searchAsOfLiteral(versions), 9
	return searchQOpener(5, true) + searchAsOfMatchedTexts(versions, true, kinds) +
		searchAsOfRankedTexts(versions, seen, searchWordsDepthParam, kinds.candidateKinds()) + ",\n" + searchAsOfTiedTexts(cut, seen, searchWordsDepthParam) + `
select (select coalesce(json_agg(w), '[]') from text_kept w),
       (select coalesce(json_agg(b), '[]') from text_bounds b where b.r is not null),
       ` + documents + `,
       (select coalesce(json_agg(o), '[]') from (
          select rest.kind, string_agg(rest.id, ' ') as ids
            from (select v.kind, v.id from text_visible v where v.r < v.bound
                  union all
                  select t.kind, t.id from text_tied t where t.place > ` + searchWordsDepthParam + `) rest
           group by rest.kind) o)
`
}

func searchAsOfTiedTexts(cut string, seen int, depth string) string {
	ofPost := func(column string) string {
		of := func(kind, posts string) string {
			return ` when '` + kind + `' then (select post.` + column + ` from ` + store.KeyOf("post", store.Key{Column: "id", Value: store.CanonicalUUID("t.id")}) + ` join ` + posts + ` post on post.id = post_key.id)`
		}
		return `case t.kind` + of("comment", "public.comments") +
			of("ask", askrows.Now(askrows.Judged(askrows.ID, askrows.IssueKey, askrows.CreatedAt))) + ` end`
	}
	return `text_visible as materialized (
  select w.kind, w.id, w.issue_key, w.created_at, w.r, b.r as bound
    from text_standing w join text_bounds b on b.kind = w.kind
   where ` + refs.VisibleEnd(SearchRowKinds, `case w.kind when 'document' then 'artifact' else w.kind end`, "w.id", false, searchParam(seen)) + `
),
text_overfull as materialized (
  select v.kind from text_visible v where v.r >= v.bound group by v.kind having count(*) > ` + depth + `
),
text_tied as materialized (
  select t.kind, t.id,
         row_number() over (partition by t.kind order by coalesce(i.updated_at, t.created_at, ` + ofPost("created_at") + `) desc, t.id) as place
    from (
      select t.issue_key, array_agg(t.kind) as kinds, array_agg(t.id) as ids, array_agg(t.created_at) as created
        from (select t.kind, t.id, t.created_at, coalesce(t.issue_key, ` + ofPost("issue_key") + `) as issue_key
                from text_visible t
               where t.r = t.bound and t.kind in (select o.kind from text_overfull o)) t
       group by t.issue_key
    ) of_issue
    left join lateral (
      select i.updated_at
        from public.issues present_issue` + asof.IssueThen("present_issue", cut, "i", "key", "updated_at") + `
       where present_issue.key = of_issue.issue_key
    ) i on true
    cross join lateral unnest(of_issue.kinds, of_issue.ids, of_issue.created) as t(kind, id, created_at)
   where i.updated_at is not null or t.kind <> 'issue'
),
text_kept as materialized (
  select v.kind, v.id, v.r
    from text_visible v
   where v.r > v.bound or v.r = v.bound and v.kind not in (select o.kind from text_overfull o)
  union all
  select t.kind, t.id, b.r
    from text_tied t join text_bounds b on b.kind = t.kind
   where t.place <= ` + depth + `
)`
}

type rankedWords struct{ standing, bounds, documents, others json.RawMessage }

func (w rankedWords) with(other rankedWords) rankedWords {
	return rankedWords{joinedJSON(w.standing, other.standing), joinedJSON(w.bounds, other.bounds), joinedJSON(w.documents, other.documents), joinedJSON(w.others, other.others)}
}

func (w rankedWords) encoded() json.RawMessage {
	return slices.Concat([]byte(`{"standing":`), w.standing, []byte(`,"bounds":`), w.bounds, []byte(`,"documents":`), w.documents, []byte(`,"others":`), w.others, []byte(`}`))
}

func joinedJSON(a, b json.RawMessage) json.RawMessage {
	const empty = len(`[]`)
	switch {
	case b == nil:
		return a
	case len(a) <= empty:
		return b
	case len(b) <= empty:
		return a
	}
	return slices.Concat(a[:len(a)-1], []byte(","), b[1:])
}

type searchVersions struct {
	store.TextVersions
	keyed bool
}

func searchVersionsIn(tx pgx.Tx, versions store.TextVersions) searchVersions {
	return searchVersions{TextVersions: versions, keyed: store.RunsAsRequest(tx) || tx != nil}
}

func (s *Server) rankWordsAtACut(ctx context.Context, tx pgx.Tx, parameters SearchParameters, kinds SearchKinds) (rankedWords, error) {
	var words rankedWords
	batch := &pgx.Batch{}
	batch.Queue(SearchWordsMemory)
	batch.Queue(searchAsOfWordsQuery(searchVersionsIn(tx, *parameters.Versions), kinds), searchAsOfWordsArguments(parameters)...).QueryRow(func(row pgx.Row) error {
		return row.Scan(&words.standing, &words.bounds, &words.documents, &words.others)
	})
	batch.Queue(SearchWordsMemoryReset)
	err := s.SendInOneTrip(ctx, tx, batch).Close()
	return words, err
}

func searchAsOfWordsArguments(parameters SearchParameters) []any {
	arguments := append([]any{parameters.Text, parameters.projectArgument(), contracts.SearchKindDepth, parameters.queryReading().FirstTerm()},
		searchQOpenerArguments(parameters)...)
	return append(arguments, refs.VisibilityArg(parameters.Who), access.VisibilityArgument(parameters.Viewer))
}

var searchAsOfWordsHeld = `text_standing as materialized (
  select w.kind, w.id, w.r from json_to_recordset(` + searchParam(searchWordsParam) + `::json->'standing') as w(kind text, id text, r real)
),
document_matched as materialized (
  select d.id, d.issue_key, d.project_key, d.slug, d.name, d.created_at, d.r
    from json_to_recordset(` + searchParam(searchWordsParam) + `::json->'documents') as d(id uuid, issue_key text, project_key text, slug text, name text, created_at timestamptz, r real)
),
text_bounds as materialized (
  select b.kind, b.r from json_to_recordset(` + searchParam(searchWordsParam) + `::json->'bounds') as b(kind text, r real)
),
text_others as materialized (
  select o.kind, string_to_table(o.ids, ' ') as id from json_to_recordset(` + searchParam(searchWordsParam) + `::json->'others') as o(kind text, ids text)
),
`

var searchAsOfStandingIssues = `  select v.kind, v.id, v.id, null::timestamptz, v.r
    from text_matched v
   where v.kind = 'issue' and not (v.id = any((select q.own_keys from q)::text[]))
     and (case when exists (select from public.issues standing_issue
                             where standing_issue.key = v.id and ` + searchOneProject.ofReadable("standing_issue.project_key") + `)
          then exists (select from events state_event
                        where state_event.issue_key = v.id and state_event.type in ` + asof.IssueStateList() + `)
          else false end)`

func searchAsOfIssues(cut string, ranksFirst bool, kinds SearchKinds) string {
	keys := `select p.issue_key from text_posts p`
	if ranksFirst {
		keys += `
                   union all
                   select w.id from text_standing w join text_bounds b on b.kind = w.kind and w.r >= b.r where w.kind = 'issue'`
		if kinds&(1<<searchDocumentKind) == 0 {
			keys += `
                   union all
                   select d.issue_key from document_matched d join text_bounds b on b.kind = 'document' and d.r >= b.r`
		}
	}
	return `text_issues as materialized (
  select i.key, i.project_key, i.title, i.status, i.updated_at
    from public.issues present_issue` + asof.IssueThen("present_issue", cut, "i", "key", "project_key", "title", "status", "updated_at") + `
   where present_issue.key in (` + keys + `)
),
text_issues_by_key as materialized (
  select jsonb_object_agg(i.key, jsonb_build_array(i.project_key, i.title, i.status, i.updated_at)) as issues from text_issues i
),
`
}

func searchAsOfLiteral(versions searchVersions) string {
	return asof.CutAt(versions.Cut).Literal()
}

func searchAsOfKeywordLegs(versions searchVersions, ranksFirst bool, kinds SearchKinds) string {
	posts, documents := searchAsOfPostArms, searchAsOfDocumentLegs(versions)
	from, rankOf := `text_matched v join issues i on i.key = v.id, q
   where v.kind = 'issue' and not (i.key = any(q.own_keys)) and `+searchOneProject.ofReadable("i.project_key")+
		searchRowFilters("i.status", "i.created_by", "i.updated_at", searchSince), `v.r`
	if ranksFirst {
		posts, documents = searchAsOfBoundedPostArms, searchAsOfBoundedDocumentArm
		from, rankOf = `(select jsonb_object_agg(w.id, w.r) as of_key
            from text_standing w join text_bounds b on b.kind = w.kind and w.r >= b.r
           where w.kind = 'issue') ranks
    join text_issues i on ranks.of_key ? i.key`, `(ranks.of_key ->> i.key)::real`
	}
	rank := searchKeywordRank("v.search")
	issue := `
  select 'issue' as kind, 'keyword' as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, ` + rankOf + ` as r
    from ` + from + `
  union all
  select 'issue', 'keyword', i.key, null::uuid, null::uuid, i.key, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         true, ` + rank + `
    from q, unnest(q.own_keys) as named(key), issues i, text_versions v
   where i.key = named.key and v.stored_kind = 'issue' and v.id = i.key and ` + searchOneProject.ofReadable("i.project_key") +
		searchRowFilters("i.status", "i.created_by", "i.updated_at", searchSince) + `
     and ` + searchNamedKeyMeets(`v.search @@ q.tsq`)
	return joinKeywordSearchArms(kinds, [...]string{issue, "\n" + documents, posts[0], posts[1]})
}

var (
	searchAsOfCommentArm = `  select 'comment' as kind, 'keyword', c.issue_key, c.artifact_id, null::uuid, c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, c.r
    from text_posts c` + SearchAsOfIssueOf("c") + `
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key`
	searchAsOfAskArm = `  select 'ask' as kind, 'keyword', k.issue_key, null::uuid, null::uuid, k.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, coalesce(i.updated_at, k.created_at),
         false, k.r
    from text_posts k` + SearchAsOfIssueOf("k")
)

var searchAsOfPostArms = [...]string{
	"\n" + searchAsOfCommentArm + `, q
   where c.kind = 'comment' and ` + searchOneProject.ofOwnedReadable("coalesce(i.project_key, p.key)", "a.session_id") +
		searchAsOfPostRowFilters("i.status", "c", searchAsOfEditedAt("comments", "c.id")),
	"\n" + searchAsOfAskArm + `, q
   where k.kind = 'ask' and ($2 = '' or ` + searchAsOfAskProject + ` = $2) and ` +
		searchAsOfOwnedReadable("(k.issue_key is not null or "+searchAsOfAskDocumentProject+" is not null)", searchAsOfAskProject, searchAsOfAskDocumentSession) +
		searchAsOfPostRowFilters("i.status", "k", searchAsOfEditedAt(askrows.Judged(askrows.ID, askrows.EditedAt), "k.id")),
}

var searchAsOfBoundedPostArms = [...]string{
	"\n" + searchAsOfCommentArm + ` where c.kind = 'comment'`,
	"\n" + searchAsOfAskArm + ` where k.kind = 'ask'`,
}

const searchAsOfBoundedTail = `  select w.kind, 'keyword', null::text, null::uuid, null::uuid, w.id, null::text,
         null::text, null::text[],
         null::text, null::text, null::text, null::text, null::text, null::timestamptz,
         false, w.r
    from text_standing w join text_bounds b on b.kind = w.kind
   where w.r < b.r`

func searchAsOfEditedAt(posts, id string) string {
	return "(select x.edited_at from " + posts + " x where x.id = " + id + ")"
}

func searchAsOfPostRowFilters(status, post, edited string) string {
	return searchStatusFilter(status) + searchAuthorFilter(post+".author") + `
     and (case when q.updated_since is null or ` + post + `.created_at >= q.updated_since then true
               else coalesce(` + edited + `, ` + post + `.created_at) >= q.updated_since end)`
}

var searchAsOfAskProject = `coalesce(i.project_key, ` + searchAsOfAskDocumentProject + `)`

var searchAsOfAskDocument = store.KeyOf("a", store.Key{Column: "id", Value: `coalesce(k.artifact_id, (select b.block_artifact_id from ` + askrows.Judged(askrows.ID, askrows.BlockArtifactID) + ` b where b.id = k.id))`}) + `
            join artifacts a on a.id = a_key.id`

var searchAsOfAskDocumentProject = `(
           select p.key from ` + searchAsOfAskDocument + `
            join projects p on p.key = a.project_key)`

var searchAsOfAskDocumentSession = `(
           select a.session_id from ` + searchAsOfAskDocument + `)`

var searchAsOfBoundedDocumentArm = `  select 'document' as kind, 'keyword', d.issue_key, case when d.issue_key is null then d.id else null::uuid end, d.id, d.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, d.project_key, d.slug, d.name,
         coalesce(i.updated_at, d.created_at),
         false, d.r
    from document_matched d join text_bounds b on b.kind = 'document' and d.r >= b.r` + SearchAsOfIssueOf("d")

func searchAsOfMatchedDocuments(versions searchVersions) string {
	return searchAsOfDocumentsThen(versions, `  select a.id, a.issue_key, a.project_key, a.slug, a.name, v.created_at, `+searchKeywordRank("v.search")+` as r`, "", "", func(string) string { return "" })
}

func searchAsOfDocumentLegs(versions searchVersions) string {
	columns := `  select 'document' as kind, 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, v.created_at),
         false, ` + searchKeywordRank("v.search")
	return searchAsOfDocumentsThen(versions, columns, `
    left join issues i on i.key = a.issue_key`, `
    left join lateral (select x.* from issues x where x.key = a.issue_key and v.search @@ q.tsq offset 0) i on true`,
		func(author string) string { return searchRowFilters("i.status", author, "v.created_at", searchSince) })
}

const searchAsOfDocumentWords = `(case when $2 = '' or querytree(q.tsq) = 'T' then q.tsq else ` + searchAsOfQueryWords + ` end)`

const searchAsOfPriceOfWords = `
     and (case when v.number < 0 then to_tsvector('english', v.number::text)::text else '' end) is not null`

func searchAsOfDocumentsThen(at searchVersions, columns, issue, issueOfChanged string, filters func(author string) string) string {
	cut := searchAsOfLiteral(at)
	return columns + `
    from document_search v
    join artifacts a on a.id = v.artifact_id` + issue + `
    join projects p on p.key = a.project_key, q
   where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
     and ` + searchAsOfDocumentMatch(at) + searchAsOfPriceOfWords + `
     and (case when ` + searchAsOfDocumentWords + ` = q.tsq then true when a.project_key = $2 then v.search @@ q.tsq else false end)
     and ` + searchOneProject.ofReadable("p.key") + ` and v.created_at <= ` + cut + filters("a.created_by") + `
  union all
` + columns + `
    from q cross join document_search d
    join public.artifacts changed on changed.id = d.artifact_id
    join projects p on p.key = changed.project_key
    cross join lateral (select n.number, n.created_at, ` + versions.SearchOf("n") + ` as search from artifact_versions n
                         where n.artifact_id = changed.id and ` + versions.IsDocument("n") + `
                         order by n.number desc limit 1) v
    cross join lateral (select x.* from artifacts x where x.id = changed.id and v.search @@ q.tsq offset 0) a` + issueOfChanged + `
   where changed.kind = 'doc' and ` + asof.DocumentMayStand("changed", cut) + `
     and not exists (select 1 from artifact_deletions ad where ad.artifact_id = changed.id and ad.deleted_at is not null)
     and d.created_at > ` + cut + ` and v.search @@ q.tsq and ` + searchOneProject.ofReadable("p.key") + filters("changed.created_by") + `
  union all
` + columns + `
    from q cross join lateral (` + searchAsOfReadableVersionsWithoutWords + `
      offset 0) w
    cross join lateral (select w.created_at, document_version_words(` + versions.TextOf("w") + `) as search offset 0) v
    join artifacts a on a.id = w.artifact_id` + issueOfChanged + `
    join projects p on p.key = a.project_key
   where v.search @@ q.tsq` + filters("a.created_by")
}

var searchAsOfReadableVersionsWithoutWords = `
      select n.artifact_id, n.number, n.created_at, n.markdown
        from unnest(array(select x.id from artifact_versions x where x.search is null and x.mime is null)) as waiting (id)
        join artifact_versions n on n.id = waiting.id
        join artifacts a on a.id = n.artifact_id
        join projects p on p.key = a.project_key
       where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
         and n.number = (select l.number from artifact_versions l
                          where l.artifact_id = n.artifact_id and ` + versions.IsDocument("l") + `
                          order by l.number desc limit 1)
         and ` + searchOneProject.ofReadable("p.key")

var searchAsOfTexts = `  -- At a cut, each hit's text as it stood at the cut: a document's newest version at the cut, an
  -- ask's text from the asks shadow, as the present reads it, and every other kind's version in
  -- the keyword table, which its arm matched.
  left join lateral (
    select case r.kind
      when 'document' then (select ` + versions.TextOf("v") + ` from artifact_versions v where v.artifact_id = r.artifact_id order by v.number desc limit 1)
      when 'ask' then (select k.found_text from ` + store.KeyOf("k", store.Key{Column: "id", Value: "r.id::uuid"}) + ` join ` + askrows.Judged(askrows.ID, askrows.FoundText) + ` k on k.id = k_key.id)
      when 'comment' then (select ` + refs.StatusCommentBodySQL("tv.body", searchStatusStoredAuthorSQL("tv.id"), searchViewer) + `
        from text_versions tv where tv.stored_kind in ('comment', 'message') and tv.id = r.id)
      else (select tv.body from text_versions tv where tv.stored_kind = r.kind and tv.id = r.id)
    end as text
  offset 0) txt on true
`

const searchAsOfRankedPage = "ranked_page"

var searchAsOfShown = `,
page as (
  select r.kind, r.issue_key,
         case r.kind when 'ask' then shown_ask.owner_artifact_id else r.owner_artifact_id end as owner_artifact_id,
         case r.kind when 'ask' then shown_ask.artifact_id when 'comment' then shown_comment.artifact_id else r.artifact_id end as artifact_id,
         r.id, case r.kind when 'ask' then shown_ask.block_id else r.block_id end as block_id, r.covers,
         r.issue_title, r.issue_status,
         case r.kind when 'ask' then shown_ask.owner_project else r.owner_project end as owner_project,
         case r.kind when 'ask' then shown_ask.owner_slug else r.owner_slug end as owner_slug,
         case r.kind when 'ask' then shown_ask.owner_name else r.owner_name end as owner_name,
         r.updated_at, r.score, r.own_lead
    from ` + searchAsOfRankedPage + ` r
    left join lateral (
      select case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) end as owner_artifact_id,
             coalesce(k.artifact_id, k.block_artifact_id, ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `) as artifact_id,
             ` + askBlockNodeSQL + ` as block_id,
             p.key as owner_project, a.slug as owner_slug, a.name as owner_name
        from ` + store.KeyOf("k", store.Key{Column: "id", Value: store.CanonicalUUID(`r.id`)}) + `
        join ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID, askrows.BlockID, askrows.Anchor) + ` k on k.id = k_key.id
        left join lateral ` + store.KeyOf("a", store.Key{Column: "id", Value: "coalesce(k.artifact_id, k.block_artifact_id)"}) + ` on true
        left join artifacts a on a.id = a_key.id
        left join projects p on p.key = a.project_key
       where r.kind = 'ask'
      offset 0
    ) shown_ask on true
    left join lateral (
      select coalesce(shown_post.artifact_id, (shown_post.anchor->>'artifact_id')::uuid) as artifact_id
        from ` + store.KeyOf("shown_post", store.Key{Column: "id", Value: store.CanonicalUUID(`r.id`)}) + ` join comments shown_post on shown_post.id = shown_post_key.id
       where r.kind = 'comment'
      offset 0
    ) shown_comment on true
)`

func searchAsOfQuery(versions searchVersions, ranksFirst bool, kinds SearchKinds) string {
	return searchAsOfKeywordQuery(versions, ranksFirst, kinds, false)
}

func searchAsOfKeywordQuery(versions searchVersions, ranksFirst bool, kinds SearchKinds, inline bool) string {
	legs := searchAsOfKeywordLegs(versions, ranksFirst, kinds.candidateKinds())
	if ranksFirst {
		legs = "select * from (" + legs + ") kept\n  union all\n" + searchAsOfBoundedTail
	}
	return searchQOpener(9, inline) + searchAsOfVersions(versions, ranksFirst, searchSeenParam, kinds) +
		searchQueryBodyReading(legs, searchFusedSQL, kinds.exclusion(), searchAsOfTexts, searchAsOfShown, searchSeenParam)
}

func searchAsOfVisibleItem(kind, id string, seen int) string {
	return id + ` not in (
                   select item_node.id from graph_nodes item_node
                    where item_node.kind = '` + kind + `' and ` + refs.MayBeRefusedRow(kind, "item_node") + `
                      and not ` + refs.VisibleKindRow(kind, "item_node", searchParam(seen)) + `)`
}

const searchAsOfEntryIssue = `entry.issue_key`

func searchAsOfEntryIssueAtCut(cut string) string {
	return asof.IssueAtCut(searchAsOfEntryIssue, cut)
}

func searchAsOfAskWindowProject(cut string, scope meaningProjectScope) string {
	issueProject := "true"
	if scope != meaningOneProject {
		issueProject = searchAsOfIssueProject(searchAsOfEntryIssue) + " = $2"
	}
	return `(case when ` + searchAsOfEntryIssue + ` is null or $2 = '' then true
                       when ` + searchAsOfEntryIssueAtCut(cut) + ` then ` + issueProject + `
                       else (select ` + searchAsOfAskDocumentProject + ` = $2 from ` + store.KeyOf("k", store.Key{Column: "id", Value: windowItemUUID}) + `
                              join ` + askrows.Now(askrows.Judged(askrows.ID, askrows.ArtifactID)) + ` k on k.id = k_key.id)
                  end)`
}

func searchAsOfIssueProject(key string) string {
	return "(select present_issue.project_key from " + store.KeyOf("present_issue", store.Key{Column: "key", Value: key}) + " join public.issues present_issue on present_issue.key = present_issue_key.key)"
}

var searchSeesEveryProject = `(select ` + access.EveryProjectClause(searchViewer) + `)`

func searchAsOfReadable(project string) string {
	return searchPlanNeutral(`(case when ` + searchSeesEveryProject + ` then true else ` + searchReadable(project) + ` end)`)
}

func searchAsOfOwnedReadable(owned, project, session string) string {
	return searchPlanNeutral(`(case when ` + owned + ` then ` + searchAsOfReadable(project) +
		` else ` + access.OwnedRowClause("null::text", session, searchViewer) + ` end)`)
}

var searchAsOfAskSessionNow = `(select owned_document.session_id from ` + store.KeyOf("owned_document", store.Key{Column: "id", Value: "coalesce(k.artifact_id, k.block_artifact_id)"}) + `
                   join public.artifacts owned_document on owned_document.id = owned_document_key.id)`

var searchAsOfAsksOfProject = `($2 = '' or ` + searchAsOfIssueProject("k.issue_key") + ` = $2
                   or case when k.issue_key is null then ` + searchAsOfAskDocumentProject + ` = $2 end)`

var searchAsOfAsksOfEveryProject = `($2 = '' or coalesce(` + searchAsOfIssueProject("k.issue_key") + `, ` + searchAsOfAskDocumentProject + `) = $2
                   or case when k.issue_key is not null then ` + searchAsOfAskBlockProject + ` = $2 end)`

const searchAsOfAskBlockProject = `(select present_block.project_key from public.artifacts present_block where present_block.id = k.block_artifact_id)`

func searchAsOfIssueStatus(present, cut string) string {
	return `(case when ` + asof.IssueUnchangedAfter(present, cut) + ` then ` + present + `.status
                   else (select x.status from issues x where x.key = ` + present + `.key) end)`
}

func searchAsOfIssueStatusOf(key, cut string) string {
	return "(select " + searchAsOfIssueStatus("present_issue", cut) +
		" from " + store.KeyOf("present_issue", store.Key{Column: "key", Value: key}) + " join public.issues present_issue on present_issue.key = present_issue_key.key)"
}

func searchAsOfPostFilters(posts, post, cut string) string {
	return searchStatusFilter(searchAsOfIssueStatusOf(post+".issue_key", cut)) + `
                 and (case when q.updated_since is null or ` + post + `.created_at >= q.updated_since then true
                           when ` + post + `.edited_at >= q.updated_since then ` + searchAsOfEditedAt(posts, post+".id") + ` >= q.updated_since
                           else false end)`
}

func searchAsOfVersionThen(kind, post, cut string) string {
	return searchAsOfVersionAt(kind, post+".id::text", "n.body, n.project_key", cut)
}

func searchAsOfVersionAt(kind, id, columns, cut string) string {
	return `lateral (
                  select r.* from ` + store.KeyOf("n", store.Key{Column: "id", Value: id}) + `
                  cross join lateral (
                    select ` + columns + ` from public.search_text_versions n
                     where n.kind = '` + kind + `' and n.id = n_key.id and n.started_at <= ` + cut + `
                     order by n.event_seq desc limit 1
                  ) r
                ) v`
}

var searchAskBlocksMovedStatement = `select k.id::text from ` + askrows.Judged(askrows.ID, askrows.BlockArtifactID, askrows.BlockID) + ` k
	cross join lateral ` + store.KeyOf("n", store.Key{Column: "artifact_id", Value: "k.block_artifact_id"}) + `
	where k.id = any($1::uuid[]) and k.block_artifact_id is not null and k.block_id is not null
	  and (select max(n.number) from artifact_versions n where n.artifact_id = n_key.artifact_id)
	      is distinct from (select max(p.number) from public.artifact_versions p where p.artifact_id = n_key.artifact_id)`

type asksAtTheCut struct {
	moved, wordingUnknown map[string]bool
}

func (r *asksAtTheCut) leaveOut(ctx context.Context, results []displaymodel.SearchResult, asks []string, trees bool) {
	for index, result := range results {
		if result.Kind != "ask" {
			continue
		}
		place := "/results/" + strconv.Itoa(index)
		lost := !slices.Contains(asks, result.ID)
		if lost || r.moved[result.ID] {
			asof.LeaveOut(ctx, place+"/href")
		}
		if lost || r.wordingUnknown[result.ID] {
			asof.LeaveOut(ctx, place+"/snippet")
			if trees {
				asof.LeaveOut(ctx, place+"/snippet_tree")
				asof.LeaveOut(ctx, place+"/snippet_tree_task_comments")
			}
		}
	}
}

func queueAsksAtTheCut(batch *pgx.Batch, asks []string, cut asof.Cut) *asksAtTheCut {
	read := &asksAtTheCut{}
	batch.Queue(searchAskBlocksMovedStatement, asks).Query(func(rows pgx.Rows) error {
		moved, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("read which asks' block documents changed after the cut: %w", err)
		}
		read.moved = map[string]bool{}
		for _, id := range moved {
			read.moved[id] = true
		}
		return nil
	})
	asof.QueueIDsAt(batch, asof.AsksWordingUnknownStatement, asks, cut, &read.wordingUnknown)
	return read
}
