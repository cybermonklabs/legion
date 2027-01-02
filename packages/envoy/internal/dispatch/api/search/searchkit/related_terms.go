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

	"github.com/sjawhar/envoy/internal/contracts"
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

	relatedItemsCountMax = core.RelatedCommonShare*relatedMatchBudget + 1

	relatedOpenChangesMax = 200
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
	Cut         bool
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

var relatedTermRowOwn = `(coalesce(s.issue_key = $3, false)
         or ($4::uuid is not null and (
               (s.kind = 'document' and s.id = $4::uuid::text)
            or (s.kind = 'comment' and exists (select 1 from comments c
                                               where c.id = ` + store.CastableUUID("s.id") + ` and c.artifact_id = $4::uuid))
            or (s.kind = 'ask' and exists (select 1 from ` + askrows.Judged(askrows.ID, askrows.ArtifactID, askrows.BlockArtifactID) + ` k
                                           where k.id = ` + store.CastableUUID("s.id") + `
                                             and coalesce(k.artifact_id, k.block_artifact_id) = $4::uuid)))))`

const relatedTermRowWorded = `pg_column_size(s.search) > pg_column_size(''::tsvector)`

var relatedTermCountsSQL = relatedTermCountsOf("", "")

var relatedTermShownCountsSQL = relatedTermCountsOf("with "+relatedHiddenKeysSQL, `
       and (not `+relatedHiddenStatusRow+`
            or exists (select from comments c where c.id = `+store.CastableUUID("s.id")+`
                         and `+relatedStatusCountedVector("c.body")+` @@ quote_literal(l.lexeme)::tsquery))`)

func relatedTermCountsOf(with, shown string) string {
	return with + `
select l.lexeme, case when l.lexeme is null then (
  select count(*)::int from (
    select 1 from search_items s
     where s.project_key = $2 and ` + relatedTermRowWorded + `
     limit ` + strconv.Itoa(relatedItemsCountMax) + `) held)
  else (
  select count(*)::int from (
    select 1 from search_items s
     where s.search @@ quote_literal(l.lexeme)::tsquery and s.project_key = $2
       and not ` + relatedTermRowOwn + shown + `
     limit ` + strconv.Itoa(relatedMatchBudget+1) + `) held)
  end
  from unnest(array_append($1::text[], null)) l(lexeme)`
}

const relatedViewer = "$5"

var relatedHiddenKeyWordsSQL = `
select coalesce(array_agg(distinct k.lexeme) filter (where k.lexeme is not null), '{}'),
       coalesce(bool_or(k.lexeme is null), false)
  from projects p
  left join lateral unnest(tsvector_to_array(to_tsvector('english', p.key))) k (lexeme) on true
 where not ` + access.ProjectClause("p.key", "$1")

const relatedHiddenKeysSQL = `hidden_keys as materialized (
  select (select string_agg(quote_literal(w.lexeme), ' | ')::tsquery from unnest($6::text[]) w (lexeme)) as query,
         $7::boolean as keyless
)`

var relatedHiddenStatusRow = `(s.kind = 'comment' and ` + refs.StatusCommentAuthorSQL("s.author") + `
              and (coalesce(s.search @@ (select h.query from hidden_keys h), false) or (select h.keyless from hidden_keys h)))`

func readRelatedHiddenKeyWords(ctx context.Context, q core.Queryer, viewer model.Viewer) (words []string, keyless bool, err error) {
	defer core.AuthTimeOf(ctx).Span()()
	err = store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, relatedHiddenKeyWordsSQL, access.VisibilityArgument(viewer)).Scan(&words, &keyless)
	})
	if err != nil {
		return nil, false, fmt.Errorf("read the words of the keys of the projects that the reader does not see: %w", err)
	}
	return words, keyless, nil
}

func relatedStatusCountedVector(body string) string {
	return searchStatusCommentVectorSQL(refs.StatusCommentCountedSQL(body, relatedViewer))
}

func relatedTermPickedOf(lexemes string) string {
	const picked = `array_to_tsvector($1::text[])`
	return `tsvector_to_array(ts_delete(` + picked + `, tsvector_to_array(ts_delete(` + picked + `, ` + lexemes + `))))`
}

var relatedTermSetSQL = relatedTermSetOf(`coalesce(o.items, 0) <= coalesce(p.items, 0)`, "", `
  union all
  select l.lexeme, 0, 0 from unnest($1::text[]) l (lexeme)`, `case when w.total <= w.own and (select k.open from kept k) then (
         select count(*) from (
           select 1 from search_items s
            where s.search @@ quote_literal(w.lexeme)::tsquery and s.project_key = $2
              and not `+relatedTermRowOwn+`
            limit `+strconv.Itoa(relatedMatchBudget+1)+`) fresh)
       else greatest(w.total - w.own, 0) end`)

var relatedTermShownSetSQL = relatedTermSetOf(`o.changes <= `+strconv.Itoa(relatedOpenChangesMax), `,
`+relatedHiddenKeysSQL+`,
unread as materialized (
  select tsvector_to_array(s.search) as stored, c.body
    from search_items s
    join comments c on c.id = `+store.CastableUUID("s.id")+`
   where s.project_key = $2 and s.kind = 'comment'
     and (s.`+store.FilteredPassAuthorIDSQL+`) = `+store.QuoteLiteral(contracts.DispatchStatusCommentActor)+`
     and s.search @@ (select case when h.keyless then picked.query else picked.query && h.query end
                        from hidden_keys h
                       cross join (select string_agg(quote_literal(l.lexeme), ' | ')::tsquery as query from unnest($1::text[]) l (lexeme)) picked)
     and `+relatedHiddenStatusRow+`
     and not (exists (select from held h where h.kind = s.kind and h.id = s.id) and `+relatedTermRowOwn+`)
)`, `
  union all
  select u.word, u.change, 0
    from search_word_changes c cross join lateral unnest(c.words, c.changes) u (word, change)
   where c.project_key = $2 and u.word = any($1::text[])
  union all
  select u.lexeme, -1, 0 from unread r cross join lateral unnest(`+relatedTermPickedOf("r.stored")+`) u (lexeme)
  union all
  select u.lexeme, 1, 0 from unread r
   cross join lateral unnest(`+relatedTermPickedOf("tsvector_to_array("+relatedStatusCountedVector("r.body")+")")+`) u (lexeme)`, `greatest(w.total - w.own, 0)`)

func relatedTermSetOf(keptWhile, unread, changes, count string) string {
	return `
with kept as materialized (
  select not coalesce(p.listed, false) and ` + keptWhile + ` as answers,
         greatest(coalesce(p.items, 0) + coalesce(o.items, 0), 0)::int as items,
         o.changes > 0 as open
    from (select $2::text as key) k left join search_word_projects p on p.project_key = k.key
   cross join (select count(*) as changes, sum(c.items) as items from search_word_changes c where c.project_key = $2) o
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
)` + unread + `,
weighed as materialized (
  select c.lexeme, sum(c.total) as total, sum(c.own) as own
    from (
  select w.word, w.items, 0 from search_word_counts w where w.project_key = $2 and w.word = any($1::text[])
  union all
  select u.lexeme, 0, 1 from owned r cross join lateral unnest(r.held) u (lexeme)` + changes + `
    ) c (lexeme, total, own)
   where (select k.answers from kept k)
   group by c.lexeme
)
select null::text, case when k.answers then k.items end from kept k
union all
select w.lexeme, (` + count + `)::int from weighed w`
}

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
	tf        int
	quoted    string
	uncounted bool
}

func compareRelatedCountOrder(a, b relatedCandidate) int {
	afterTitle := func(candidate relatedCandidate) int {
		if candidate.Surface == "" {
			return 1
		}
		return 0
	}
	return cmp.Or(cmp.Compare(afterTitle(a), afterTitle(b)),
		cmp.Compare(len(b.Lexeme), len(a.Lexeme)), strings.Compare(a.Lexeme, b.Lexeme))
}

const (
	dropUnheldTerms  = true
	PriceUnheldTerms = false
)

func (s *Server) PickRelatedTerms(
	ctx context.Context, q core.RelatedTermReader, project, text, title string, exclude RelatedExclusion,
	viewer model.Viewer, drop bool,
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
	slices.SortFunc(candidates, compareRelatedCountOrder)
	lexemes := make([]string, len(candidates))
	for index, candidate := range candidates {
		lexemes[index] = candidate.Lexeme
	}
	counts, err := readRelatedTermCounts(ctx, q, project, lexemes, exclude, viewer)
	if err != nil {
		return RelatedTerms{}, err
	}
	for index := range candidates {
		count, counted := counts.Df[candidates[index].Lexeme]
		candidates[index].DF, candidates[index].uncounted = count, counts.Cut && !counted
	}
	picked := chooseRelatedTerms(candidates, counts.Items, drop)
	picked.Cut = counts.Cut
	return picked, nil
}

func readRelatedTermCounts(
	ctx context.Context, q core.RelatedTermReader, project string, lexemes []string, exclude RelatedExclusion,
	viewer model.Viewer,
) (counts core.RelatedTermCounts, err error) {
	if !viewer.Reads(project) {
		return core.RelatedTermCounts{}, nil
	}
	set, live := relatedTermSetSQL, relatedTermCountsSQL
	arguments := []any{pgx.QueryExecModeCacheDescribe, lexemes, project, exclude.issueKey, exclude.artifact()}
	if !access.SeesEveryRow(viewer) {
		words, keyless, err := readRelatedHiddenKeyWords(ctx, q, viewer)
		if err != nil {
			return core.RelatedTermCounts{}, err
		}
		set, live, arguments = relatedTermShownSetSQL, relatedTermShownCountsSQL, append(arguments, access.VisibilityArgument(viewer), words, keyless)
	}
	err = weighRelatedTermsAsOwner(ctx, q, func(q core.RelatedTermReader) error {
		items, df, err := queryRelatedTermCounts(ctx, q, set, arguments...)
		switch {
		case err != nil:
			return err
		case items == nil:
			counts, err = countRelatedTerms(ctx, q, live, arguments)
			return err
		}
		counts = core.RelatedTermCounts{Items: *items, Df: df}
		return nil
	})
	return counts, err
}

func weighRelatedTermsAsOwner(ctx context.Context, q core.RelatedTermReader, read func(core.RelatedTermReader) error) error {
	tx, ok := q.(pgx.Tx)
	if !ok {
		return pgx.BeginFunc(ctx, q, func(tx pgx.Tx) error { return weighRelatedTermsAsOwner(ctx, tx, read) })
	}
	return store.AsOwner(ctx, tx, store.OwnerWeighsRelatedTerms, func(tx pgx.Tx) error { return read(tx) })
}

func countRelatedTerms(ctx context.Context, q core.RelatedTermReader, statement string, arguments []any) (core.RelatedTermCounts, error) {
	var items *int
	var df map[string]int
	cut, err := core.ReadWithin(ctx, q, core.RelatedCountBound, func(tx pgx.Tx) (err error) {
		items, df, err = queryRelatedTermCounts(ctx, tx, statement, arguments...)
		return err
	})
	switch {
	case err != nil:
		return core.RelatedTermCounts{}, err
	case cut:
		return core.RelatedTermCounts{Items: relatedItemsCountMax, Df: df, Cut: true}, nil
	}
	return core.RelatedTermCounts{Items: *items, Df: df}, nil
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
	var uncounted []relatedCandidate
	candidates = slices.DeleteFunc(candidates, func(candidate relatedCandidate) bool {
		if candidate.uncounted {
			candidate.DF = relatedMatchBudget + 1
			uncounted = append(uncounted, candidate)
		}
		return candidate.uncounted
	})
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

	commonAbove := max(float64(relatedCommonFloor), float64(items)/core.RelatedCommonShare)
	candidates = slices.DeleteFunc(candidates, func(candidate relatedCandidate) bool {
		return candidate.DF == 0 || float64(candidate.DF) > commonAbove
	})
	for index := range candidates {
		candidates[index].weigh(items)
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
	room := relatedTermLimit - len(picked.Terms)
	if drop {
		room = 0
		if len(picked.Terms) == 0 {
			room = relatedSearchQueryTerms
		}
	}
	for _, candidate := range uncounted[:min(len(uncounted), room)] {
		candidate.weigh(items)
		picked.Terms = append(picked.Terms, candidate.relatedTerm)
		quoted = append(quoted, candidate.quoted)
	}
	picked.TSQuery = strings.Join(quoted, " | ")
	return picked
}

func (c *relatedCandidate) weigh(items int) {
	n, df := float64(max(items, c.DF)), float64(c.DF)
	c.IDF = math.Log(1 + (n-df+0.5)/(df+0.5))
	c.Score = float64(c.tf) * c.IDF
}
