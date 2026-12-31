package searchkit

import (
	"cmp"
	"context"

	"fmt"

	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	relatedTermLimit   = 25
	relatedMatchBudget = 3000
	relatedCommonFloor = 10
)

func relatedQOpener(seen int) string {
	return fmt.Sprintf(`
with q as (select $1::tsquery as tsq, $2::text as check_project, $4::text as term, '{}'::text[] as own_keys,
                  ''::text as status_filter, ''::text as author_filter, null::timestamptz as updated_since,
                  $%d::jsonb as viewer),
`, seen+1)
}

func BeginBounded(ctx context.Context, pool *store.Pool, bound time.Duration) (pgx.Tx, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(bound)); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return nil, err
	}
	return tx, nil
}

type RelatedExclusion struct {
	issueKey   string
	artifactID string
}

func (exclude RelatedExclusion) artifact() *string {
	if exclude.artifactID == "" {
		return nil
	}
	return &exclude.artifactID
}

type relatedTerm struct {
	Lexeme  string
	Surface string
	DF      int
	IDF     float64
	Score   float64
}

type RelatedTerms struct {
	Terms       []relatedTerm
	TSQuery     string
	Items       int
	NoLexemes   bool
	TextLexemes int
}

const relatedTermsSQL = `
with body as (
  select search_document_text($1::text) as text
),
text_lexemes as (
  select u.lexeme, coalesce(array_length(u.positions, 1), 1) as tf
    from body cross join lateral unnest(search_vector('', body.text)) u
),
words as (
  select w.word, min(w.n) as n
    from regexp_split_to_table(search_text($2::text), '\s+') with ordinality w(word, n)
   where w.word <> ''
   group by w.word
),
surfaces as (
  select distinct on (u.lexeme) u.lexeme, regexp_replace(w.word, '^[^[:alnum:]]+|[^[:alnum:]]+$', '', 'g') as word
    from words w
    cross join lateral (select to_tsvector('english', w.word) as vector) wv
    cross join lateral unnest(wv.vector) u
   order by u.lexeme, length(wv.vector) > 1, w.n
)
select l.lexeme, l.tf, quote_literal(l.lexeme), coalesce(sf.word, '')
  from text_lexemes l
  left join surfaces sf on sf.lexeme = l.lexeme`

var relatedTermRowReadable = searchBM25OwnerFilter(searchOneProject, "$6") + `
       and ` + refs.VisibleEnd(SearchRowKinds, "s.node_kind", "s.node_id", true, "$5")

var relatedTermRowOwn = `(coalesce(s.issue_key = $3, false)
         or ($4::uuid is not null and (
               (s.kind = 'document' and s.id = $4::uuid::text)
            or (s.kind = 'comment' and exists (select 1 from comments c
                                               where c.id = ` + store.CastableUUID("s.id") + ` and c.artifact_id = $4::uuid))
            or (s.kind = 'ask' and exists (select 1 from ` + askrows.Judged(askrows.ID, askrows.ArtifactID, askrows.BlockArtifactID) + ` k
                                           where k.id = ` + store.CastableUUID("s.id") + `
                                             and coalesce(k.artifact_id, k.block_artifact_id) = $4::uuid)))))`

const relatedTermRowWorded = `length(s.search) > 0`

var relatedTermCountsSQL = `
with total as materialized (
  select count(*)::int as items
    from search_items s
   where s.project_key = $2 and ` + relatedTermRowWorded + `
     and ` + relatedTermRowReadable + `
)
select null::text, t.items from total t
union all
select l.lexeme, (
  select count(*)::int from (
    select 1 from search_items s
     where s.search @@ quote_literal(l.lexeme)::tsquery and s.project_key = $2
       and ` + relatedTermRowReadable + `
       and not ` + relatedTermRowOwn + `
     limit (select least(greatest(` + strconv.Itoa(relatedCommonFloor) + `, t.items / 10), ` +
	strconv.Itoa(relatedMatchBudget) + `) + 1 from total t)) held)
  from unnest($1::text[]) l(lexeme)`

var RelatedTermReadOptions = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

func relatedTermPickedOf(lexemes string) string {
	const picked = `array_to_tsvector($1::text[])`
	return `tsvector_to_array(ts_delete(` + picked + `, tsvector_to_array(ts_delete(` + picked + `, ` + lexemes + `))))`
}

var relatedTermSetSQL = `
with kept as materialized (
  select not coalesce(p.listed, false) as answers,
         coalesce(p.items, 0) as items
    from (select $2::text as key) k left join search_word_projects p on p.project_key = k.key
),
held (kind, id) as (
  select 'issue', $3::text where $3::text <> ''
  union
  select 'document', a.id::text from artifacts a where a.issue_key = $3::text
  union
  select 'comment', c.id::text from comments c where c.issue_key = $3::text
  union
  select 'ask', k.id::text from ` + askrows.Judged(askrows.ID, askrows.IssueKey) + ` k where k.issue_key = $3::text
  union
  select 'message', m.id::text from messages m where m.issue_key = $3::text
  union
  select 'document', $4::uuid::text where $4::uuid is not null
  union
  select 'comment', c.id::text from comments c where c.artifact_id = $4::uuid
  union
  select 'ask', k.id::text from ` + askrows.Judged(askrows.ID, askrows.ArtifactID, askrows.BlockArtifactID, askrows.Anchor) + ` k
   where k.artifact_id = $4::uuid or coalesce(k.block_artifact_id, (k.anchor->>'artifact_id')::uuid) = $4::uuid
),
owned as materialized (
  select ` + relatedTermPickedOf("tsvector_to_array(s.search)") + ` as held
    from held h join search_items s on s.kind = h.kind and s.id = h.id
   where s.project_key = $2 and ` + relatedTermRowOwn + `
),
changed (lexeme, delta) as (
  select w.word, w.items from search_word_counts w where w.project_key = $2 and w.word = any($1::text[])
  union all
  select u.lexeme, -1 from owned r cross join lateral unnest(r.held) u (lexeme)
)
select null::text, case when k.answers then k.items end from kept k
union all
select c.lexeme, sum(c.delta)::int
  from changed c
 where (select k.answers from kept k)
 group by c.lexeme`

var (
	relatedDigitsLexeme = regexp.MustCompile(`^[0-9[:punct:]]+$`)
	relatedHexLexeme    = regexp.MustCompile(`^[0-9a-f[:punct:]]*[0-9a-f]{12,}[0-9a-f[:punct:]]*$`)
)

func relatedNoise(lexeme string) bool {
	return relatedDigitsLexeme.MatchString(lexeme) || relatedHexLexeme.MatchString(lexeme) ||
		strings.ContainsRune(lexeme, '\\')
}

type relatedCandidate struct {
	relatedTerm
	tf     int
	quoted string
}

const (
	dropUnheldTerms  = true
	PriceUnheldTerms = false
)

func (s *Server) PickRelatedTerms(
	ctx context.Context, q core.Queryer, project, text, title string, exclude RelatedExclusion,
	who model.Actor, viewer model.Viewer, drop bool,
) (RelatedTerms, error) {
	rows, err := q.Query(ctx, relatedTermsSQL, text, title)
	if err != nil {
		return RelatedTerms{}, err
	}
	var candidates []relatedCandidate
	for rows.Next() {
		var candidate relatedCandidate
		if err := rows.Scan(&candidate.Lexeme, &candidate.tf, &candidate.quoted, &candidate.Surface); err != nil {
			rows.Close()
			return RelatedTerms{}, err
		}
		candidates = append(candidates, candidate)
	}
	if err := rows.Err(); err != nil {
		return RelatedTerms{}, err
	}
	if len(candidates) == 0 {
		return RelatedTerms{NoLexemes: true}, nil
	}
	candidates = slices.DeleteFunc(candidates, func(candidate relatedCandidate) bool {
		return relatedNoise(candidate.Lexeme)
	})
	if len(candidates) == 0 {
		return chooseRelatedTerms(candidates, 0, drop), nil
	}
	lexemes := make([]string, len(candidates))
	for index, candidate := range candidates {
		lexemes[index] = candidate.Lexeme
	}
	items, df, err := readRelatedTermCounts(ctx, q, project, lexemes, exclude, who, viewer)
	if err != nil {
		return RelatedTerms{}, err
	}
	for index := range candidates {
		candidates[index].DF = df[candidates[index].Lexeme]
	}
	return chooseRelatedTerms(candidates, items, drop), nil
}

func readRelatedTermCounts(
	ctx context.Context, q core.Queryer, project string, lexemes []string, exclude RelatedExclusion,
	who model.Actor, viewer model.Viewer,
) (int, map[string]int, error) {
	if !viewer.Reads(project) {
		return 0, nil, nil
	}
	arguments := []any{lexemes, project, exclude.issueKey, exclude.artifact()}
	items, df, err := queryRelatedTermCounts(ctx, q, relatedTermSetSQL, append([]any{pgx.QueryExecModeCacheDescribe}, arguments...)...)
	if err != nil {
		return 0, nil, err
	}
	if items == nil {
		items, df, err = queryRelatedTermCounts(ctx, q, relatedTermCountsSQL, append(arguments, refs.VisibilityArg(who), access.VisibilityArgument(viewer))...)
		if err != nil {
			return 0, nil, err
		}
	}
	return *items, df, nil
}

func queryRelatedTermCounts(ctx context.Context, q core.Queryer, statement string, arguments ...any) (*int, map[string]int, error) {
	rows, err := q.Query(ctx, statement, arguments...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var items *int
	df := make(map[string]int)
	for rows.Next() {
		var lexeme *string
		var count *int
		if err := rows.Scan(&lexeme, &count); err != nil {
			return nil, nil, err
		}
		if lexeme == nil {
			items = count
		} else {
			df[*lexeme] = *count
		}
	}
	return items, df, rows.Err()
}

func chooseRelatedTerms(candidates []relatedCandidate, items int, drop bool) RelatedTerms {
	picked := RelatedTerms{Items: items, TextLexemes: len(candidates)}
	if !drop {
		rarest := 0
		for _, candidate := range candidates {
			if candidate.DF > 0 && (rarest == 0 || candidate.DF < rarest) {
				rarest = candidate.DF
			}
		}
		if rarest == 0 {
			rarest = 1
		}
		for index := range candidates {
			if candidates[index].DF == 0 {
				candidates[index].DF = rarest
			}
		}
	}

	commonAbove := max(float64(relatedCommonFloor), float64(items)/10)
	candidates = slices.DeleteFunc(candidates, func(candidate relatedCandidate) bool {
		return candidate.DF == 0 || float64(candidate.DF) > commonAbove
	})
	for index := range candidates {
		candidate := &candidates[index]
		n := float64(max(items, candidate.DF))
		df := float64(candidate.DF)
		candidate.IDF = math.Log(1 + (n-df+0.5)/(df+0.5))
		candidate.Score = float64(candidate.tf) * candidate.IDF
	}
	slices.SortFunc(candidates, func(a, b relatedCandidate) int {
		return cmp.Or(cmp.Compare(b.Score, a.Score), cmp.Compare(a.DF, b.DF), strings.Compare(a.Lexeme, b.Lexeme))
	})

	quoted := make([]string, 0, relatedTermLimit)
	matches := 0
	for _, candidate := range candidates {
		if len(picked.Terms) == relatedTermLimit {
			break
		}
		if matches+candidate.DF > relatedMatchBudget {
			continue
		}
		matches += candidate.DF
		picked.Terms = append(picked.Terms, candidate.relatedTerm)
		quoted = append(quoted, candidate.quoted)
	}
	picked.TSQuery = strings.Join(quoted, " | ")
	return picked
}
