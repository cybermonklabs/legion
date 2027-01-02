package searchkit

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const searchWordsFirstLead = 0.5

var searchExactNumberPattern = regexp.MustCompile(`^[0-9]{10,}$`)

func (p SearchParameters) listsWordsFirst() bool {
	return !p.KindsNamed && p.Kinds == 0 && searchExactNumberPattern.MatchString(strings.TrimSpace(p.Text))
}

type searchExactNumberSource struct {
	kind, id string
	fields   []string
}

type searchExactNumberProjection struct {
	kinds, ids, texts []string
}

func searchExactNumberSourcesSQL() string {
	spec := `(select ` + versions.TextOf("v") + `
                   from public.artifacts a join public.artifact_versions v on v.artifact_id = a.id
                  where a.issue_key = i.key and a.is_primary
                  order by v.number desc limit 1)`
	body := `coalesce((select ` + versions.TextOf("v") + ` from public.artifact_versions v
                  where v.artifact_id = a.id order by v.number desc limit 1),
                 (select f.text from public.file_text f where f.artifact_id = a.id and f.state = 'text'), '')`
	return `with selected as materialized (
  select c.kind, c.id
    from jsonb_to_recordset($2::jsonb) as c(kind text, id text)
)
select s.kind, s.id,
       case s.kind
         when 'issue' then (select array[i.key, i.title, coalesce(` + spec + `, '')]
                              from public.issues i where i.key = s.id)
         when 'document' then (select array[a.name, a.slug, ` + body + `]
                                 from public.artifacts a where a.id = ` + store.CanonicalUUID("s.id") + `)
         when 'comment' then (select array[` + refs.StatusCommentBodySQL("c.body", "c.author", "$1") + `]
                                from public.comments c where c.id = ` + store.CanonicalUUID("s.id") + `)
         when 'ask' then (select k.found_pieces from ` + askrows.Now(askrows.Judged(askrows.ID, askrows.FoundPieces)) + ` k where k.id = ` + store.CanonicalUUID("s.id") + `)
         when 'message' then (select array[m.body] from public.messages m where m.id = ` + store.CanonicalUUID("s.id") + `)
       end as fields
  from selected s`
}

const searchExactNumberMeetingSQL = `select c.kind, c.id
  from jsonb_to_recordset($2::jsonb) as c(kind text, id text)
  join public.search_items s on s.kind = c.kind and s.id = c.id
 where s.search @@ phraseto_tsquery('english', $1)`

func boundAndReadExactNumberMeeting(ctx context.Context, tx pgx.Tx, parameters SearchParameters, deadline time.Time, statementLimit time.Duration, candidates searchExactNumberCandidates) (map[[2]string]bool, error) {
	setting, err := searchRemainingBoundSetting(ctx, parameters, deadline, statementLimit)
	if err != nil {
		return nil, err
	}
	batch := &pgx.Batch{}
	store.QueueExec(batch, "bound the exact-number sources", setting)
	meeting := map[[2]string]bool{}
	if err := store.QueueReadAsOwner(ctx, tx, batch, store.OwnerPicksSearchCandidates, func(b *pgx.Batch) {
		b.Queue(searchExactNumberMeetingSQL, strings.TrimSpace(parameters.Text), candidates.items).Query(func(rows pgx.Rows) error {
			for rows.Next() {
				var kind, id string
				if err := rows.Scan(&kind, &id); err != nil {
					return fmt.Errorf("scan an exact-number candidate that holds the number: %w", err)
				}
				meeting[[2]string{kind, id}] = true
			}
			return rows.Err()
		})
	}); err != nil {
		return nil, err
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, fmt.Errorf("read exact-number candidates that hold the number: %w", err)
	}
	return meeting, nil
}

func readSearchExactNumberSources(ctx context.Context, tx pgx.Tx, parameters SearchParameters, candidates searchExactNumberCandidates, meeting map[[2]string]bool) ([]searchExactNumberSource, error) {
	rows, err := tx.Query(ctx, searchExactNumberSourcesSQL(), access.VisibilityArgument(parameters.Viewer), candidates.items)
	if err != nil {
		return nil, fmt.Errorf("read exact-number sources: %w", err)
	}
	defer rows.Close()
	var sources []searchExactNumberSource
	for rows.Next() {
		var source searchExactNumberSource
		if err := rows.Scan(&source.kind, &source.id, &source.fields); err != nil {
			return nil, fmt.Errorf("scan exact-number source: %w", err)
		}
		if meeting[[2]string{source.kind, source.id}] {
			sources = append(sources, source)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read exact-number sources: %w", err)
	}
	return sources, nil
}

func projectSearchExactNumberSources(ctx context.Context, parameters SearchParameters, deadline time.Time, sources []searchExactNumberSource) (searchExactNumberProjection, error) {
	var projection searchExactNumberProjection
	for _, source := range sources {
		for _, field := range source.fields {
			if err := searchWithinBound(ctx, parameters, deadline); err != nil {
				return searchExactNumberProjection{}, err
			}
			projected, err := pmdoc.SearchTextOutsideLinkAddresses(field)
			if err != nil {
				return searchExactNumberProjection{}, fmt.Errorf("project exact-number %s %s: %w", source.kind, source.id, err)
			}
			projection.kinds = append(projection.kinds, source.kind)
			projection.ids = append(projection.ids, source.id)
			projection.texts = append(projection.texts, projected)
		}
	}
	return projection, nil
}

type searchExactNumberCandidates struct {
	items            json.RawMessage
	total, reachable int64
	capped           bool
}

func searchExactNumberCandidatesSQL(projects searchProjectScope, window searchWindow, kinds SearchKinds, p searchBM25Params, missing store.SearchIndexSet) string {
	inputs := fmt.Sprintf(`page_inputs as (
  select $3::integer as page_limit, $5::text as headline_options, $6::bigint as page_offset,
         $%d::boolean as origins, $%d::timestamptz as cut
),
`, p.seen+2, p.seen+3)
	return inputs + searchBM25FusedAs(kinds&(1<<searchIssueKind) == 0, window, "fused_unplaced") + `fused as (
  select * from fused_unplaced
),
` + searchBM25LegsUnique + strings.TrimSuffix(searchBM25Totals(projects, kinds, p, missing), ",\n") + `
select (select coalesce(jsonb_agg(to_jsonb(l) || to_jsonb(f)), '[]'::jsonb)
          from legs_unique l join fused_unplaced f using (kind, id)),
       t.total, t.reachable, t.capped
  from totals t`
}

func readSearchExactNumberCandidates(ctx context.Context, tx pgx.Tx, statement string, arguments []any) (searchExactNumberCandidates, error) {
	var candidates searchExactNumberCandidates
	if err := tx.QueryRow(ctx, statement, arguments...).Scan(&candidates.items, &candidates.total, &candidates.reachable, &candidates.capped); err != nil {
		return searchExactNumberCandidates{}, fmt.Errorf("read exact-number candidates: %w", err)
	}
	return candidates, nil
}

func querySearchPage(ctx context.Context, tx pgx.Tx, parameters SearchParameters, read searchBM25Read, statement string, arguments []any, statementLimit time.Duration) (pgx.Rows, error) {
	if parameters.Versions != nil || !parameters.listsWordsFirst() {
		return tx.Query(ctx, statement, arguments...)
	}
	if err := setSearchRemainingBound(ctx, tx, parameters, read.deadline, statementLimit); err != nil {
		return nil, err
	}
	candidates, err := readSearchExactNumberCandidates(ctx, tx, statement, arguments)
	if err != nil {
		return nil, err
	}
	meeting, err := boundAndReadExactNumberMeeting(ctx, tx, parameters, read.deadline, statementLimit, candidates)
	if err != nil {
		return nil, err
	}
	sources, err := readSearchExactNumberSources(ctx, tx, parameters, candidates, meeting)
	if err != nil {
		return nil, err
	}
	literal, err := projectSearchExactNumberSources(ctx, parameters, read.deadline, sources)
	if err != nil {
		return nil, err
	}
	if err := setSearchRemainingBound(ctx, tx, parameters, read.deadline, statementLimit); err != nil {
		return nil, err
	}
	pageArguments := appendSearchOrigins(ctx, []any{arguments[0], candidates.items, parameters.Limit,
		parameters.queryReading().FirstTerm(), headlineOptions, parameters.Offset,
		refs.VisibilityArg(parameters.Who), access.VisibilityArgument(parameters.Viewer)}, parameters.Trees)
	pageArguments = append(pageArguments, literal.kinds, literal.ids, literal.texts, candidates.total, candidates.reachable, candidates.capped)
	return tx.Query(ctx, searchExactNumberPageSQL, pageArguments...)
}

const searchLiteralItemsSQL = `literal_items as materialized (
  select candidate.kind, candidate.id,
         exists (select from literal_texts own
                  where own.kind = candidate.kind and own.id = candidate.id
                    and case when position(substring($1 from '[0-9]+') in own.text) > 0
                             then exists (select from ts_parse('default', public.search_text(own.text)) word
                                           where word.token = substring($1 from '[0-9]+'))
                             else false end) as literal
    from fused_unplaced candidate
),
`

var searchExactNumberPageSQL = `with q as (
  select websearch_to_tsquery('english', ` + searchWebsearchText + `) as tsq,
         $4::text as term, $8::jsonb as viewer
),
candidates as (
  select * from jsonb_to_recordset($2::jsonb) as c(
    kind text, id text, issue_key text, owner_artifact_id uuid, artifact_id uuid,
    block_id text, covers text[], issue_title text, issue_status text,
    owner_project text, owner_slug text, owner_name text, updated_at timestamptz,
    own_lead boolean, score numeric, passage_id text, passage_score numeric)
),
fused_unplaced as (
  select kind, id, own_lead, score, passage_id, passage_score from candidates
),
literal_texts as (
  select t.kind, t.id, t.text
    from unnest($11::text[], $12::text[], $13::text[]) as t(kind, id, text)
),
` + searchLiteralItemsSQL + fmt.Sprintf(`fused as (
  select f.kind, f.id, f.own_lead,
         f.score + case when l.literal and not f.own_lead then %[1]g else 0 end as score,
         f.passage_id,
         f.passage_score + case when l.literal and not f.own_lead then %[1]g else 0 end as passage_score
    from fused_unplaced f join literal_items l using (kind, id)
),
legs_unique as (
  select kind, issue_key, owner_artifact_id, artifact_id, id, block_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at
    from candidates
),
totals as (
  select $14::bigint as total, $15::bigint as reachable, $16::boolean as capped
),
`, searchWordsFirstLead) + searchPresentPageAndTail(7, false)
