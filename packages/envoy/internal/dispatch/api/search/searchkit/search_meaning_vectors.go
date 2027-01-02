package searchkit

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	meaningVectorDocumentArm = meaningVectorArmKind{
		name: "meaning_document", kind: refs.DocumentWindowKind, search: searchDocumentKind,
		graph: meaningGraphKind("document"), relations: []string{"artifacts", "issues", "projects", "document_search", "artifact_deletions"},
		selection: `a.issue_key, a.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, p.key as owner_project, a.slug as owner_slug, a.name as owner_name,
         coalesce(i.updated_at, ds.created_at) as updated_at`,
		reads:    meaningVectorDocumentReads,
		live:     meaningVectorDocumentLive,
		readable: searchJoinedReadable("p.key"),
		filters: func(window searchWindow) string {
			return searchRowFilters("i.status", "a.created_by", "ds.created_at", window)
		},
		projection: searchMeaningDocumentProjection,
		rowsJoins: `
          left join lateral (select s.search from search_items s where s.kind = 'document' and s.id = a.id::text limit 1) s on true
          left join lateral (select x.slug from artifacts x where x.id::text = a.id::text limit 1) x on true`,
		rowsCounted: `count(e.covers) + count(i.updated_at) + count(p.key) + count(ds.created_at) + count(s.search) + count(x.slug)`,
		itemLive: `
    join lateral (select 1 from artifacts la
                   where la.id = ` + store.CanonicalUUID("s.id") + `
                     and ` + meaningVectorTestNeutral("not exists (select 1 from artifact_deletions ad where ad.artifact_id = la.id and ad.deleted_at is not null)") + `
                   limit 1) live on true`,
	}
	meaningVectorCommentArm = meaningVectorArmKind{
		name: "meaning_comment", kind: refs.ItemComment.WindowKind(), search: searchCommentKind,
		graph: meaningGraphKind("comment"), relations: []string{"comments", "issues", "artifacts", "projects", "session_projects_filled"},
		selection: `c.issue_key, c.artifact_id, c.anchor, c.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, p.key as owner_project, a.slug as owner_slug, a.name as owner_name,
         coalesce(i.updated_at, c.created_at) as updated_at`,
		reads:    meaningVectorCommentReads,
		live:     meaningVectorCommentLive,
		readable: searchOwnedReadable(searchMeaningCommentProject, "a.session_id"),
		filters: func(window searchWindow) string {
			return searchRowFilters("i.status", "c.author", "coalesce(c.edited_at, c.created_at)", window)
		},
		projection: searchMeaningCommentJoinedProjection + ",\n",
		rowsJoins: `
          left join lateral (select s.search from search_items s where s.kind = 'comment' and s.id = c.id::text limit 1) s on true`,
		rowsCounted: `count(e.covers) + count(i.updated_at) + count(a.slug) + count(p.key) + count(s.search)`,
		itemLive: `
    join lateral (select 1 from comments lc where lc.id = ` + store.CanonicalUUID("s.id") + ` and lc.deleted_at is null limit 1) live on true`,
	}
)

var meaningVectorFormArms = []*meaningVectorArmKind{&meaningVectorDocumentArm, &meaningVectorCommentArm}

func (k SearchKinds) hasVectorFormArm() bool {
	return slices.ContainsFunc(meaningVectorFormArms, func(arm *meaningVectorArmKind) bool { return arm.rankedIn(k) })
}

var meaningVectorArmOf = func() (of [len(SearchIndexedKinds)]*meaningVectorArmKind) {
	for _, arm := range meaningVectorArmKinds {
		of[arm.search] = arm
	}
	return of
}()

func (p SearchParameters) withStatementArms() SearchParameters {
	p.Kinds |= searchMeaningUnindexedKinds
	return p
}

var meaningVectorDocumentReads = `
    join lateral (select * from artifacts a where a.id = ` + store.CanonicalUUID("v.owner_id") + ` limit 1) a on true
    left join lateral (select * from issues i where i.key = a.issue_key limit 1) i on true
    join lateral (select * from projects p where p.key = a.project_key limit 1) p on true
    join lateral (select ds.created_at from document_search ds where ds.artifact_id = a.id limit 1) ds on true`

var meaningVectorCommentReads = `
    join lateral (select * from comments c where c.id = ` + store.CanonicalUUID("v.owner_id") + ` limit 1) c on true
    left join lateral (select * from issues i where i.key = c.issue_key limit 1) i on true
    left join lateral (select * from artifacts a where a.id = c.artifact_id limit 1) a on true
    left join lateral (select * from projects p where p.key = a.project_key limit 1) p on true`

func meaningVectorDocumentLive(seen string) string {
	return `a.kind = 'doc' and ` + meaningVectorTestNeutral("a.project_key = v.project_key") + `
     and ` + meaningVectorTestNeutral("not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)") + `
     and ` + refs.VisibleKindGated("artifact", "a.ref_key", seen) + `
     and ` + searchOwnWindowDocument.blocksSeen("e", "a", seen)
}

func meaningVectorCommentLive(seen string) string {
	return `c.deleted_at is null and ` + meaningVectorTestNeutral("not "+refs.StatusCommentAuthorSQL("c.author")) + `
     and ` + meaningVectorTestNeutral(searchMeaningCommentProject+" = v.project_key") + `
     and ` + refs.VisibleKindGated("comment", "c.id::text", seen) + `
     and ` + searchOwnWindowComment.blocksSeen("e", "c", seen)
}

func meaningVectorReachedProjects(arm *meaningVectorArmKind, p meaningVectorParams) string {
	return searchParam(p.walked(arm)) + "::text[] || " + searchParam(p.exact(arm)) + "::text[]"
}

func meaningVectorArmFinds(own searchOwnWindowKind, arm *meaningVectorArmKind, p meaningVectorParams, credential string) string {
	reached := meaningVectorReachedProjects(arm, p)
	notStatus := ""
	if own.kind == searchCommentKind {
		notStatus = `
                              and not (v.author_kind = 'system' and ` + refs.StatusCommentAuthorSQL(searchStatusStoredAuthorSQL("l.id")) + `)`
	}
	return `select from meaning_vectors v` + meaningVectorSourceRead(own.windowKind, "$11") + `
                            where v.project_key = ` + own.project + ` and v.project_key = any(` + reached + `)
                              and v.kind = '` + own.windowKind + `'
                              and v.owner_id = l.id and v.model = $11` + notStatus + `
                              and ` + own.blocksSeen("e", own.blockRow, credential)
}

func meaningVectorRowsSQL(arm *meaningVectorArmKind) string {
	return `with v as materialized (
  select v.project_key, v.kind, v.id, v.owner_id, v.model from meaning_vectors v
   where v.project_key = $1 and v.kind = '` + arm.kind + `' and v.id > $3 order by v.id limit $4
)
select (select count(*) from v), (select max(v.id) from v), (select ` + arm.rowsCounted + `
          from v` + arm.reads + meaningVectorSourceRead(arm.kind, "v.model") + arm.rowsJoins + `
         where ` + arm.live("$2") + `)`
}

func (s *Server) meaningVectorFormArmsRun(ctx context.Context, q store.Queryer, parameters SearchParameters) bool {
	return parameters.Versions == nil && parameters.Kinds.hasVectorFormArm() && s.meaningVectorArmsFill(ctx, q, parameters.VectorArms) != core.FillNotDone
}

func meaningVectorReachColumns(p meaningVectorParams) []string {
	var columns []string
	for _, arm := range meaningVectorArmKinds {
		columns = append(columns, searchParam(p.walked(arm))+"::text[] as "+arm.name+"_walked",
			searchParam(p.exact(arm))+"::text[] as "+arm.name+"_exact")
	}
	return columns
}
