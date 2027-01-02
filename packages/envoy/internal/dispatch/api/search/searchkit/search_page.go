package searchkit

import (
	"fmt"
	"strconv"
	"strings"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const askBlockNodeSQL = `case when exists (select 1 from document_blocks d where d.artifact_id = k.block_artifact_id and d.block_id = k.block_id) then k.block_id end`

var searchOwnKeyScoreSQL = fmt.Sprintf(`%g + 1.0 / (1 + coalesce(array_position((select own_keys from q), id), cardinality((select own_keys from q))))`, searchOwnKeyLead)

var searchFusedSQL = fmt.Sprintf(`fused as (
  select kind, id, bool_or(own) as own_lead,
         case when bool_or(own) then %[3]s
              else sum(case list when 'keyword' then %[1]g * r else %[2]g * r end) / ($8 + 1)
          end as score
    from legs group by kind, id
),
`, searchKeywordWeight, searchMeaningWeight, searchOwnKeyScoreSQL)

var (
	windowOwnerUUID = store.CanonicalUUID(`split_part(e.id, '#', 1)`)
	windowItemUUID  = store.CanonicalUUID("split_part(split_part(e.id, '#', 1), '/', 2)")
)

var searchPresentTexts = `  -- Mirrors the kind arms in kinds above (issue/document/comment/ask -> table and text
  -- column); the two must stay in sync. issue reuses r.issue_title, already carried from the
  -- same issues row by kinds, rather than re-reading it. ask reads the text its search vector is
  -- built from (asks_search: the question, then ask_search_suffix's option labels and
  -- descriptions, answer text and selected labels), so its snippet shows what the query matched,
  -- with the answer read from the ask's node (askrows.FoundText). A document hit that is an
  -- uploaded text file has no markdown, and its snippet is cut from the part of its file text
  -- that its search item holds (store.SearchedFileText).
  left join lateral (
    select case r.kind
      when 'issue' then r.issue_title
      when 'document' then coalesce(
        (select ` + versions.TextOf("v") + ` from artifact_versions v where v.artifact_id = r.artifact_id order by v.number desc limit 1), -- re-resolves the latest version kinds already found once; accepted, bounded by the page size
        (select ` + store.SearchedFileText("f.text") + ` from file_text f where f.artifact_id = r.artifact_id and f.state = 'text'))
      when 'comment' then (select ` + refs.StatusCommentBodySQL("c.body", "c.author", searchViewer) + ` from comments c where c.id = r.id::uuid)
      when 'ask' then (select k.found_text from ` + askrows.Judged(askrows.ID, askrows.FoundText) + ` k where k.id = r.id::uuid)
    end as text
  offset 0) txt on true
`

const (
	searchHeadlineSelectSQL = `ts_headline('english', src.text, q.tsq,
         'StartSel=' || sel.start_sel || ', StopSel=' || sel.stop_sel || ', ' || $5) as headline,
       src.text, sel.start_sel, sel.stop_sel, sel.is_free,
       src.window_start, origin.text as origin_text, origin.pieces as origin_pieces`
	searchSentinelLateralSQL = `  -- The pair of private-use characters the headline is cut and read with (searchHeadlineSelectSQL).
  left join lateral (
    select p.start_sel, p.stop_sel,
           coalesce(strpos(src.text, p.start_sel) = 0 and strpos(src.text, p.stop_sel) = 0, false) as is_free
      from (values (1, U&'\E000', U&'\E001'), (2, U&'\E002', U&'\E003'), (3, U&'\E004', U&'\E005'),
                   (4, U&'\E006', U&'\E007'), (5, U&'\E008', U&'\E009'), (6, U&'\E00A', U&'\E00B'),
                   (7, U&'\E00C', U&'\E00D'), (8, U&'\E00E', U&'\E00F')) as p(ord, start_sel, stop_sel)
     order by is_free desc, p.ord
     limit 1
  ) sel on true
`
)

const searchPartsSelectSQL = `case when ` + searchPartsGateSQL + `
            then ts_headline('english',
                             regexp_replace(p.text, '([[:alnum:]])[.:/](?=[[:alnum:]])', '\1 ', 'g'),
                             (select q.tsq from q),
                             'StartSel=' || p.start_sel || ', StopSel=' || p.stop_sel || ', ' || $5)
       end as headline_parts,
       case when ` + searchPartsGateSQL + `
            then regexp_replace(p.text, '([[:alnum:]])[.:/](?=[[:alnum:]])', '\1 ', 'g')
       end as text_parts`

const searchPartsGateSQL = `p.is_free and strpos(p.headline, p.start_sel) = 0
       and p.text ~ '[[:alnum:]][.:/][[:alnum:]]'
       and exists (select from regexp_matches((select q.tsq from q)::text, '''([^'']+)''', 'g') as lexeme(word)
                    where strpos(lower(p.text), lexeme.word[1]) > 0
                       or lexeme.word[1] like '%i'
                          and strpos(lower(p.text), left(lexeme.word[1], -1) || 'y') > 0)`

func searchPageAndTailReading(legsSource, texts, shown string, seen int) string {
	page := "page"
	if shown != "" {
		page = searchAsOfRankedPage
	}
	return fmt.Sprintf(`%[2]s as (
  select l.*, f.score, f.own_lead
    from %[1]s l join fused f using (kind, id)
   order by f.score desc, case when f.own_lead then l.id end, l.updated_at desc, l.id
   limit $3 offset $6
)%[3]s
select p.total, p.reachable, p.kind, p.owner_kind,
       p.issue_key, p.issue_title, p.issue_status,
       p.owner_project, p.owner_slug, p.owner_artifact_id, p.owner_name,
       p.artifact_slug, p.artifact_name, p.artifact_is_primary, p.id, p.block_id, p.hit_block_id, p.score::float8,
       p.headline, p.text, p.start_sel, p.stop_sel, p.is_free,
       p.window_start, p.origin_text, p.origin_pieces,
       %[6]s, p.capped
  from (
select t.total, t.reachable, r.kind, case when r.owner_artifact_id is null then 'issue' else 'document' end as owner_kind,
       r.issue_key, r.issue_title, r.issue_status,
       r.owner_project, r.owner_slug, r.owner_artifact_id::text as owner_artifact_id, r.owner_name,
       ar.slug as artifact_slug, ar.name as artifact_name, coalesce(ar.is_primary, false) as artifact_is_primary,
       r.id, r.block_id, hit.block_id as hit_block_id, r.score,
       %[4]s, t.capped,
       r.own_lead, r.updated_at
  from totals t cross join q
  left join (page r left join artifacts ar on ar.id = r.artifact_id) on true
%[5]s order by r.score desc, case when r.own_lead then r.id end, r.updated_at desc, r.id
  ) p
 order by p.score desc, case when p.own_lead then p.id end, p.updated_at desc, p.id
`, legsSource, page, shown, searchHeadlineSelectSQL, searchSnippetLaterals(texts, seen), searchPartsSelectSQL)
}

func searchSnippetLaterals(texts string, seen int) string {
	visibleBlock := `case when r.kind = 'document' then ` + refs.VisibleKindGated(refs.BlockNodeKind, `ar.ref_key || '#' || covered.block_id`, searchParam(seen)) +
		` else ` + refs.VisibleEndGated(searchItemBlockKinds, `r.kind || '_block'`, `r.kind || '/' || r.id || '#' || covered.block_id`, true, searchParam(seen)) + ` end`
	return fmt.Sprintf(`%[1]s  -- The window is selected beside the headline as well, so the scan has the very text
  -- ts_headline read and can set the headline back into it (pmdoc.SearchSnippet).
  left join lateral (
    select case when q.term <> '' and strpos(lower(txt.text), lower(q.term)) > 0
             then greatest(1, strpos(lower(txt.text), lower(q.term)) - 1500)
             else 1 end as window_start
  ) source_start on true
  left join lateral (
    select search_text(substr(txt.text, source_start.window_start, %[5]d)) as text,
           source_start.window_start
  offset 0) src on true
%[3]s
%[4]s  -- The words of a comment and of an ask, read once a row and not once for each block it covers, while
  -- they are those of its present edition. One covered block needs none, since nothing ranks beside it.
  -- The id is computed before it is compared (refs.namedPartSQL).
  left join lateral (
    select e.part_ids, e.part_from, e.part_to, c.body || '' as words
      from (select case when r.kind = 'comment' and cardinality(r.covers) > 1 then r.id::uuid end as id offset 0) found
      join %[7]s on e.comment_id = found.id
  offset 0) standing on true
  left join lateral (
    select e.part_ids, said.words
      from (select case when r.kind = 'ask' and cardinality(r.covers) > 1 then r.id::uuid end as id offset 0) found
      join text_editions e on e.ask_id = found.id and e.words_in = 'item'
      join public.asks a on a.id = e.ask_id
      cross join lateral (select text_edition_ask_words(a.question, a.options, a.answer) as words offset 0) said
     where text_edition_sum(array_to_string(text_edition_ask_sums(said.words, e.part_types, a.answer ->> 'user'), E'\n')) = e.text_sha256
  offset 0) asked on true
  -- The block of r.covers that matched, if the row carries a window. A document's block texts are
  -- kept per version, the latest being the current text, and a comment's and an ask's stand in
  -- their present edition.
  left join lateral (
    select covered.block_id
      from unnest(r.covers) with ordinality as covered(block_id, ord)
      cross join lateral (
        select case r.kind
          when 'document' then (select x.text from document_block_history x
                                 where x.artifact_id = r.artifact_id and x.block_id = covered.block_id
                                 order by x.version desc limit 1)
          when 'comment' then (select substr(standing.words, standing.part_from[at.place] + 1,
                                             standing.part_to[at.place] - standing.part_from[at.place])
                                 from (select array_position(standing.part_ids, covered.block_id) as place) at)
          when 'ask' then asked.words[array_position(asked.part_ids, covered.block_id)]
        end as text
      ) block
     where %[2]s
     order by ts_rank_cd(to_tsvector('english', search_text(left(coalesce(block.text, ''), %[6]d))), q.tsq) desc, covered.ord
     limit 1
  ) hit on true
`, texts, visibleBlock, searchOriginLateral(seen), searchSentinelLateralSQL, pmdoc.SearchWindowChars, searchHitRankChars, refs.PresentCommentsFrom)
}

var searchRerankTexts = strings.Replace(searchPresentTexts, "\n    end as text\n", "\n    end || '' as text\n", 1)

const searchRerankPlanTaskOpening = `'(:::plan_task)[ \t]*\{[^\r\n]*', '\1', 'g'`

var searchRerankFileCut = "exists (select from file_text f where f.artifact_id = r.artifact_id and f.state = 'text' and " + store.FileTextIsCut("f.text") + ")"

func searchRerankDocumentText(text, cut string) string {
	return fmt.Sprintf("search_document_text(regexp_replace(left(%[1]s, %[2]d), %[3]s), length(left(%[1]s, %[2]d + 1)) > %[2]d or %[4]s)",
		text, searchHitRankChars, searchRerankPlanTaskOpening, cut)
}

func searchPresentPageAndTail(seen int, rerank bool) string {
	pageStart, pageEnd := "", "limit $3 offset $6"
	texts := searchPresentTexts
	snippetColumns, lookup, payload, payloadInner, passagePage := "", "", "", "", ""
	if rerank {
		texts = searchRerankTexts
		pageStart = "select h.*, row_number() over (order by " + searchPresentOrder("h") + ") as position from (\n  "
		pageEnd = fmt.Sprintf("limit greatest(%d, $3::bigint + $6::bigint)) h", SearchRerankDepth)
		snippetColumns = "r.position, indexed.rerank_text, "
		payload, payloadInner = ", p.rerank_text, p.passage_id, p.own_lead", ", x.rerank_text"
		passagePage = " and false"
		lookup = fmt.Sprintf(`  -- Each item's text in the form store's search item sources index it, built from the current
    -- content and not read from search_items, whose row can be older than the item. Posts use the
    -- caller-visible text. A plan task's opening keeps its name and loses its attribute set: ids
    -- and references say nothing of what the text is about, and a reference can name an item the
    -- caller cannot read. Each text is cut to its first %[2]d characters, the bound a block's rank
    -- reads. search_document_text reads a longer document body, uploaded file text or issue
    -- specification as cut, so it takes out an ask the cut leaves open to the end of the cut, as it
    -- takes out every other one, and no part of it reaches the reranker, which reads an opening and
    -- at most one later passage. Its length is read on the characters up to one past the bound, and
    -- the key and title or the name and slug before it do not count toward the bound. An uploaded
    -- file's text comes cut to what its search item holds, so its stored text says whether it is longer.
  left join lateral (
    select case r.kind
      when 'issue' then (select search_text(r.id) || ' ' || search_text(txt.text) || E'\n' ||
                                %[3]s
                           from (select coalesce((select v.markdown from artifacts a
                                                    join artifact_versions v on v.artifact_id = a.id
                                                   where a.issue_key = r.id and a.is_primary
                                                     and not exists (select 1 from artifact_deletions ad
                                                                      where ad.artifact_id = a.id and ad.deleted_at is not null)
                                                   order by v.number desc limit 1), '') || '' as markdown offset 0) s)
      when 'document' then search_text(ar.name) || ' ' || search_text(ar.slug) || E'\n' ||
                           %[4]s
      else search_text(left(txt.text, %[2]d))
    end as rerank_text
    where r.position <= %[1]d
  ) indexed on true
`, SearchRerankDepth, searchHitRankChars, searchRerankDocumentText("s.markdown", "false"), searchRerankDocumentText("coalesce(txt.text, '')", searchRerankFileCut))
	}
	statement := fmt.Sprintf(`page as (
  %[6]sselect * from (select l.*, f.score, f.own_lead, f.passage_id, f.passage_score
                   from legs_unique l join fused f using (kind, id)) h
   order by %[1]s
   %[7]s
),
snippets as (
  select r.kind, r.id, r.issue_key, r.issue_title, r.issue_status,
         r.owner_project, r.owner_slug, r.owner_artifact_id, r.owner_name,
         r.block_id, r.score, r.own_lead, r.updated_at, r.passage_id, r.passage_score,
         ar.slug as ar_slug, ar.name as ar_name, ar.is_primary as ar_is_primary,
         hit.block_id as match_block_id,
         %[8]s%[3]s
    from page r cross join q
    left join artifacts ar on ar.id = r.artifact_id
%[4]s%[9]s)
select p.total, p.reachable, p.kind, p.owner_kind,
       p.issue_key, p.issue_title, p.issue_status,
       p.owner_project, p.owner_slug, p.owner_artifact_id, p.owner_name,
       p.ar_slug, p.ar_name, p.ar_is_primary, p.id, p.block_id, p.hit_block_id, p.score,
       p.headline, p.text, p.start_sel, p.stop_sel, p.is_free,
       p.window_start, p.origin_text, p.origin_pieces,
       %[5]s, p.capped%[10]s
  from (
select t.total, t.reachable, x.kind, case when x.owner_artifact_id is null then 'issue' else 'document' end as owner_kind,
       x.issue_key, x.issue_title, x.issue_status,
       x.owner_project, x.owner_slug, x.owner_artifact_id::text as owner_artifact_id, x.owner_name,
       x.ar_slug, x.ar_name, coalesce(x.ar_is_primary, false) as ar_is_primary, x.id, x.block_id,
       x.match_block_id as hit_block_id,
       x.score::float8 as score,
       case when p.id is not null then p.headline else x.headline end as headline,
       case when p.id is not null then p.text else x.text end as text,
       -- A page with no hit answers one row of totals and no snippet row (x is null), which the
       -- scanner skips on its null kind; its sentinel pair and window start are still read into
       -- non-null columns, so they fall back to the first pair and the text's head as the inline
       -- sel lateral gives them for a null text (searchSentinelLateralSQL). Each snippet column
       -- carries the name the scanner and searchTaskOriginColumns read it by, as main's does.
       case when p.id is not null then p.start_sel else coalesce(x.start_sel, U&'\E000') end as start_sel,
       case when p.id is not null then p.stop_sel else coalesce(x.stop_sel, U&'\E001') end as stop_sel,
       case when p.id is not null then p.is_free else coalesce(x.is_free, false) end as is_free,
       case when p.id is not null then p.window_start else coalesce(x.window_start, 1) end as window_start,
       case when p.id is not null then p.origin_text else x.origin_text end as origin_text,
       case when p.id is not null then p.origin_pieces else x.origin_pieces end as origin_pieces,
       t.capped, x.passage_score, x.passage_id, x.own_lead, x.updated_at%[11]s
  from totals t cross join q
  left join snippets x on true
  left join snippets p on x.passage_id is not null and p.id = x.passage_id and p.kind = 'document'%[12]s
  ) p
 order by %[2]s
`, searchPresentOrder("h"), searchPresentOrder("p"), searchHeadlineSelectSQL, searchSnippetLaterals(texts, seen), searchPartsSelectSQL,
		pageStart, pageEnd, snippetColumns, lookup, payload, payloadInner, passagePage)
	return statement
}

func searchPresentOrder(a string) string {
	return "coalesce(" + a + ".passage_score, " + a + ".score) desc, case when " + a + ".own_lead then " + a + ".id end, " +
		a + ".updated_at desc, case when " + a + ".passage_score is not null then " + a + ".passage_id else " + a + ".id end, " +
		a + ".passage_score is null"
}

var (
	SearchRowNodeKinds = []string{"issue", "artifact", string(refs.ItemAsk), string(refs.ItemComment)}

	SearchRowKinds       = refs.KindsOf(SearchRowNodeKinds...)
	searchItemBlockKinds = refs.KindsOf(refs.ItemAsk.BlockKind(), refs.ItemComment.BlockKind())
)

func searchQueryBody(keywordLegs, fused, exclude string, seen int) string {
	return searchQueryBodyReading(keywordLegs, fused, exclude, searchPresentTexts, "", seen)
}

func searchQueryBodyReading(keywordLegs, fused, exclude, texts, shown string, seen int) string {
	return searchKindsCTE(keywordLegs, exclude, shown, seen) + `ranked as (
  select *, row_number() over (partition by kind order by own desc, r desc, updated_at desc, id) as pos,
         count(*) over (partition by kind) as matches
    from kinds
),
legs as (
  select * from ranked where pos <= $7
),
` + fused + `totals as (
  select (select coalesce(sum(matches), 0) from (select max(matches) as matches from legs group by kind) each_kind) as total,
         (select count(*) from fused) as reachable,
         false as capped
),
` + searchPageAndTailReading("legs", texts, shown, seen)
}

var searchWindowLimit = "limit " + strconv.Itoa(searchWindowCandidates)
