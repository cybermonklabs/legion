package api

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func searchColumnKeywordLegs(rank func(searchColumn string) string) string {
	issue := `
  select 'issue' as kind, 'keyword' as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, ` + rank("i.search") + ` as r
    from issues i, q
   where i.search @@ q.tsq and not (i.key = any(q.own_keys)) and ` + searchOneProject.ofReadable("i.project_key") +
		searchRowFilters("i.status", "i.created_by", "i.updated_at", searchSince) + `
  union all
  select 'issue', 'keyword', i.key, null::uuid, null::uuid, i.key, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         true, ` + rank("i.search") + `
    from q, unnest(q.own_keys) as named(key), issues i
   where i.key = named.key and ` + searchOneProject.ofReadable("i.project_key") +
		searchRowFilters("i.status", "i.created_by", "i.updated_at", searchSince)
	commentLeg := func(from, vector, match string) string {
		return `
  select 'comment' as kind, 'keyword', c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, ` + rank(vector) + `
    from ` + from + `
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key, q
   where ` + match + ` and ` + searchOneProject.ofOwnedReadable("coalesce(i.project_key, p.key)", "a.session_id") +
			searchRowFilters("i.status", "c.author", "coalesce(c.edited_at, c.created_at)", searchSince)
	}
	projectStatus := searchStatusProjectFilterSQL(searchViewer) + " and " + searchStatusCommentAuthorSQL("c.author")
	comment := commentLeg("comments c", "c.search", "c.search @@ q.tsq and not ("+projectStatus+")") +
		"\n  union all" + commentLeg(`(select c.*, `+
		searchStatusCommentVectorSQL(searchStatusProjectedBodySQL("c.body", searchViewer))+` as visible_search
                   from comments c where `+projectStatus+` offset 0) c`,
		"c.visible_search", "c.visible_search @@ q.tsq")
	ask := `
  select 'ask' as kind, 'keyword', k.issue_key, case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) else null::uuid end,
         coalesce(k.artifact_id, k.block_artifact_id, ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `), k.id::text, ` + askBlockNodeSQL + `,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name, coalesce(i.updated_at, k.created_at),
         false, ` + rank("k.search") + `
    from asks k
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key, q
   where k.search @@ q.tsq and ` + searchOneProject.ofOwnedReadable("coalesce(i.project_key, p.key)", "a.session_id") +
		searchRowFilters("i.status", "k.author", "coalesce(k.edited_at, k.created_at)", searchSince)
	message := `
  select 'message' as kind, 'keyword', m.issue_key, null::uuid, null::uuid, m.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         false, ` + rank("m.search") + `
    from messages m join issues i on i.key = m.issue_key, q
   where m.search @@ q.tsq and ` + searchOneProject.ofReadable("i.project_key") +
		searchRowFilters("i.status", "m.author", "coalesce(m.edited_at, m.created_at)", searchSince)
	return strings.Join([]string{issue, "\n" + searchColumnDocumentKeywordLeg(rank), comment, ask, message}, "\n  union all")
}

func searchColumnDocumentKeywordLeg(rank func(searchColumn string) string) string {
	return `  select 'document' as kind, 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, v.created_at),
         false, ` + rank("v.search") + `
    from document_search v
    join artifacts a on a.id = v.artifact_id
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key, q
   where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null) and v.search @@ q.tsq and ` + searchOneProject.ofReadable("p.key") +
		searchRowFilters("i.status", "a.created_by", "v.created_at", searchSince)
}

var searchKeywordLegsSQL = searchColumnKeywordLegs(searchKeywordRank)

func searchSplitLiteral(t *testing.T, value any, vector string) string {
	t.Helper()
	switch v := value.(type) {
	case nil:
		return "null"
	case bool:
		return strconv.FormatBool(v)
	case string:
		if v == vector {
			return searchSplitVectorVariable
		}
		return store.QuoteLiteral(v)
	case []byte:
		return store.QuoteLiteral(string(v))
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64)
	case []string:
		elements := make([]string, len(v))
		for index, element := range v {
			elements[index] = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(element) + `"`
		}
		return store.QuoteLiteral("{" + strings.Join(elements, ",") + "}")
	case []time.Time:
		elements := make([]string, len(v))
		for index, value := range v {
			elements[index] = value.Format(time.RFC3339Nano)
		}
		return searchSplitLiteral(t, elements, vector)
	case *time.Time:
		if v == nil {
			return "null"
		}
		return store.QuoteLiteral(v.Format(time.RFC3339Nano))
	}
	t.Fatalf("split.sql has no literal for a %T (%v)", value, value)
	return ""
}

const searchSplitVectorVariable = ":'query_vector'"

func searchSplitValues(literals []string, vector string) []string {
	values := slices.Clone(literals)
	for index, literal := range values {
		if literal == searchSplitVectorVariable {
			values[index] = store.QuoteLiteral(vector)
		}
	}
	return values
}

var searchSplitTextLiteral = regexp.MustCompile(`^'((?:[^']|'')*)'::text$`)

func searchSplitLiterals(output []string) (kind, list string, ok bool) {
	if len(output) < 2 {
		return "", "", false
	}
	first, second := searchSplitTextLiteral.FindStringSubmatch(output[0]), searchSplitTextLiteral.FindStringSubmatch(output[1])
	if first == nil || second == nil {
		return "", "", false
	}
	return strings.ReplaceAll(first[1], "''", "'"), strings.ReplaceAll(second[1], "''", "'"), true
}
