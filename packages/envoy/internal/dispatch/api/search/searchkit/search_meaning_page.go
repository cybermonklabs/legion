package searchkit

import (
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type meaningProjectScope int

const (
	meaningEveryProject meaningProjectScope = iota
	meaningOneProject
)

func joinMeaningSearchArms(kinds SearchKinds, arms [len(SearchIndexedKinds)]string) string {
	var sql strings.Builder
	for index, arm := range arms {
		if kinds&(1<<index) == 0 {
			sql.WriteString(arm)
		}
	}
	return sql.String()
}

const searchMeaningSimilarity = `1 - distance`

var (
	searchMeaningIssueProjection = `meaning_issue as (
  select 'issue' as kind, 'meaning' as list, issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         issue_title, issue_status, null::text as owner_project, null::text as owner_slug, null::text as owner_name, updated_at,
         false as own, ` + searchMeaningSimilarity + ` as r
    from meaning_issue_candidates where ` + searchMeaningSimilarity + ` >= $10
),
`
	searchMeaningDocumentProjection = `meaning_document as (
  select distinct on (meaning_document_candidates.id) 'document' as kind, 'meaning' as list, issue_key, case when issue_key is null then id else null::uuid end, id, id::text, null::text,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, ` + searchMeaningSimilarity + ` as r
    from meaning_document_candidates where ` + searchMeaningSimilarity + ` >= $10
   order by meaning_document_candidates.id, r desc, window_id
),
`
	searchMeaningAskProjection = `meaning_ask as (
  select distinct on (meaning_ask_candidates.id) 'ask' as kind, 'meaning' as list, issue_key, case when issue_key is null then coalesce(artifact_id, block_artifact_id) else null::uuid end,
         coalesce(artifact_id, block_artifact_id, ` + store.CastableUUID(`anchor->>'artifact_id'`) + `), id::text, block_id,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, ` + searchMeaningSimilarity + ` as r
    from meaning_ask_candidates where ` + searchMeaningSimilarity + ` >= $10
   order by meaning_ask_candidates.id, r desc, window_id
),
`
	searchMeaningMessageProjection = `meaning_message as (
  select distinct on (meaning_message_candidates.id) 'message' as kind, 'meaning' as list, issue_key, null::uuid, null::uuid, id::text, null::text,
         window_id, covers,
         issue_title, issue_status, null::text, null::text, null::text, updated_at,
         false, ` + searchMeaningSimilarity + ` as r
    from meaning_message_candidates where ` + searchMeaningSimilarity + ` >= $10
   order by meaning_message_candidates.id, r desc, window_id
),
`
)

func searchMeaningRankedPage(keywordLegs, fused, exclude, texts, shown string, seen int, kinds SearchKinds, legs, counted string) string {
	var arms strings.Builder
	arms.WriteString(keywordLegs)
	for index, kind := range SearchIndexedKinds {
		if kinds&(1<<index) == 0 {
			arms.WriteString("\n  union all select * from meaning_")
			arms.WriteString(kind)
		}
	}
	return searchKindsCTE(arms.String(), exclude, shown, seen) + `ranked as (
  select *, row_number() over (partition by kind, list order by own desc, r desc, updated_at desc, id) as pos
    from kinds
),
` + legs + fused + `legs_unique as (
  select distinct on (kind, id) kind, issue_key, owner_artifact_id, artifact_id, id, block_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at
    from legs
   order by kind, id, (window_id is null), r desc
),
totals as (
  select (select count(*) from (select distinct kind, id from ` + counted + `) u) as total,
         (select count(*) from fused) as reachable,
         false as capped
),
` + searchPageAndTailReading("legs_unique", texts, shown, seen)
}

const searchRankedLegs = `legs as (
  select * from ranked where pos <= $7
),
`

type searchOwnWindowKind struct {
	kind                 int
	windowKind, ownerKey string
	blockKind            string
	blockOwner           func(owner string) string
	blockRow             string
	join                 string
	budget               int
	project              string
}

var searchOwnWindowKinds = [...]searchOwnWindowKind{searchOwnWindowDocument, searchOwnWindowComment}

var searchOwnWindowDocument = searchOwnWindowKind{kind: searchDocumentKind, windowKind: refs.DocumentWindowKind, ownerKey: "l.id",
	blockKind: refs.BlockNodeKind, blockOwner: func(owner string) string { return owner + ".ref_key" },
	blockRow: "ar", join: "\n    join artifacts ar on ar.id = l.artifact_id",
	budget: SearchOwnWindowDocumentWindows, project: "l.owner_project"}

var searchOwnWindowComment = searchOwnWindowKind{kind: searchCommentKind, windowKind: refs.ItemComment.WindowKind(), ownerKey: "'" + refs.ItemComment.WindowOwnerKey("") + "' || l.id",
	blockKind: refs.ItemComment.BlockKind(), blockOwner: func(owner string) string { return "'" + refs.ItemComment.WindowOwnerKey("") + "' || " + owner + ".id" },
	blockRow: "l", budget: SearchOwnWindowCommentWindows,
	project: "coalesce((select ci.project_key from issues ci where ci.key = l.issue_key), l.owner_project)"}

func (own searchOwnWindowKind) blocksSeen(window, owner, seen string) string {
	return refs.VisibleBlocksGated(own.blockKind, window+".covers", own.blockOwner(owner), seen)
}

func searchOwnWindowLegs(kinds SearchKinds, seen, vectorParams int, lists SearchKeywordLists, extra ...string) string {
	var legs, names strings.Builder
	for _, own := range searchOwnWindowKinds {
		if kinds&(1<<own.kind) != 0 {
			continue
		}
		credential := searchParam(seen)
		found, copies := "", ""
		if arm := meaningVectorArmOf[own.kind]; vectorParams != 0 && arm != nil {
			p := meaningVectorParams{first: vectorParams}
			found = "(" + meaningVectorReached(arm, own.project, p) + " and exists (" + meaningVectorArmFinds(own, arm, p, credential) + "))"
			copies = " and v.project_key = any(coalesce(" + searchParam(p.readers()) + "::text[], array[e.project_key]))"
		}
		legs.WriteString(searchOwnWindowLeg(own, credential, found, copies, extra))
		names.WriteString("\n  union all select * from " + searchOwnWindowLegName(own))
	}
	cut := searchPageCut(lists)
	if names.Len() == 0 {
		return `legs as (
  select * from ranked where ` + cut + `
),
`
	}
	return `ranked_legs as (
  select * from ranked where ` + cut + `
),
` + legs.String() + `legs as (
  select * from ranked_legs` + names.String() + `
),
`
}

const (
	SearchOwnWindowDocumentWindows = contracts.SearchOwnWindowDocumentWindows
	SearchOwnWindowCommentWindows  = contracts.SearchOwnWindowCommentWindows
)

func searchOwnWindowLegName(own searchOwnWindowKind) string {
	return "own_window_" + SearchIndexedKinds[own.kind]
}

func searchOwnWindowLeg(own searchOwnWindowKind, credential, found, copies string, extra []string) string {
	name, windowKind, ownerKey, join := searchOwnWindowLegName(own), own.windowKind, own.ownerKey, own.join
	visibleText := ""
	if own.kind == searchCommentKind {
		visibleText = ` and not case when ` + refs.ViewerHidesProjectsSQL(searchViewer) + ` then exists (
       select from comments comment_source where comment_source.id = ` + store.CanonicalUUID("l.id") + `
         and ` + refs.StatusCommentAuthorSQL("comment_source.author") + `
     ) else false end`
	}
	seen := func(alias string) string {
		return own.blocksSeen(alias, own.blockRow, credential)
	}
	unwalked := ""
	if found != "" {
		unwalked = `
                   and not ` + found
	}
	count := func(limit string) string {
		return `cross join lateral (
        select count(*) as windows
          from (select from embeddings c
                 where c.kind = '` + windowKind + `' and split_part(c.id, '#', 1) = ` + ownerKey + `
                   and ` + seen("c") + visibleText + unwalked + `
                 limit ` + limit + `) c
      ) n`
	}
	within, past := strconv.Itoa(own.budget), strconv.Itoa(own.budget+1)
	keyword := `l.kind = '` + SearchIndexedKinds[own.kind] + `' and l.list = 'keyword'`
	return name + `_fit as (
  with recursive walk(pos, reach) as (
    select l.pos, n.windows
      from ranked_legs l` + join + `
      ` + count(past) + `
     where ` + keyword + ` and l.pos = 1
    union all
    select l.pos, w.reach + n.windows
      from walk w
      join ranked_legs l on ` + keyword + ` and l.pos = w.pos + 1` + join + `
      ` + count(past+" - w.reach") + `
     where w.reach <= ` + within + `
  )
  select l.*
    from walk w
    join ranked_legs l on ` + keyword + ` and l.pos = w.pos
   where w.reach <= ` + within + `
),
` + name + ` as (
  select l.kind, 'meaning' as list, l.issue_key, l.owner_artifact_id, l.artifact_id, l.id, l.block_id,
         w.window_id, w.covers,
         l.issue_title, l.issue_status, l.owner_project, l.owner_slug, l.owner_name, l.updated_at,
         false as own, w.r` + extraLegColumns("l", extra) + `,
         row_number() over (order by w.r desc, l.updated_at desc, l.id) as pos
    from ` + name + `_fit l` + join + `
    cross join lateral (
      select e.id as window_id, e.covers, 1 - (v.embedding <=> $9::vector::halfvec(1536)) as r
        from embeddings e
        join meaning_vectors v on v.project_key = e.project_key` + copies + ` and v.kind = e.kind and v.id = e.id and v.model = $11
       where e.kind = '` + windowKind + `' and split_part(e.id, '#', 1) = ` + ownerKey + `
         and e.model = $11 and (v.embedding <=> $9::vector::halfvec(1536)) < 'NaN'
         and ` + seen("e") + visibleText + unwalked + `
       order by r desc, window_id
       limit 1
    ) w
   where w.r >= $10
),
`
}

func extraLegColumns(alias string, extra []string) string {
	var columns strings.Builder
	for _, name := range extra {
		columns.WriteString(", " + alias + "." + name)
	}
	return columns.String()
}

const searchMeaningCommentProject = `coalesce(i.project_key, p.key)`

const searchMeaningCommentJoinedProjection = `meaning_comment as (
  select distinct on (meaning_comment_candidates.id) 'comment' as kind, 'meaning' as list, issue_key, artifact_id, coalesce(artifact_id, (anchor->>'artifact_id')::uuid), id::text, null::text,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, ` + searchMeaningSimilarity + ` as r
    from meaning_comment_candidates where ` + searchMeaningSimilarity + ` >= $10
   order by meaning_comment_candidates.id, r desc, window_id
)`
