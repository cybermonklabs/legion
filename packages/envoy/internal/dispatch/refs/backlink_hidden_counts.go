package refs

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// grouped keeps edge multiplicity while storing one row per target/source pair. It checks
// each distinct source once and each distinct file once. Arms that already checked a source's
// project do not need to retain its key beyond the arm.
func (t backlinkTarget) grouped(arms []string) string {
	union := strings.Join(arms, " union all ")
	if t.hides == "" {
		return `select to_id, count(*)::int from (` + union + `) edge (to_id) group by to_id`
	}
	return `with edges as materialized (
			select to_id, kind, id, count(*) as n from (` + union + `) edge (to_id, kind, id)
			group by to_id, kind, id
		), sources as materialized (
			select distinct kind, id from edges where kind is not null and not ` + readsEveryRow(t.hides) + `
		), ` + referenceFileVisibility(t.hides) + `,
		hidden as materialized (
			select kind, id from sources source where exists (
				select 1 from graph_nodes unread
				where unread.kind = source.kind and unread.id = source.id and ` + t.hiddenProject("unread") + `
				offset 0
			) or exists (
				select 1 from file_owners owner join hidden_files file on file.id = owner.file_id
				where owner.kind = source.kind and owner.id = source.id
			)
		)
		select edge.to_id, sum(edge.n)::int from edges edge
		where not exists (select 1 from hidden where hidden.kind = edge.kind and hidden.id = edge.id)
		group by edge.to_id`
}

// ReferenceFileSource identifies a node whose real document owner or parent can affect whether it
// appears in a reference read. Artifact keys are ref_keys, except artifact_id uses the row UUID.
// An item's block uses its parent item's key, not the displayed block's key.
type ReferenceFileSource struct {
	Kind string
	ID   string
}

// HiddenReferenceFiles reads all the sources' file access in one statement. Sources with no
// document keep the ordinary project rule applied by the caller. tag retains the issue closure's
// statement tag, so the access read stays inside its budget and accounting.
func HiddenReferenceFiles(ctx context.Context, q store.Queryer, viewer model.Viewer, sources map[ReferenceFileSource]struct{}, tag string) (map[ReferenceFileSource]bool, error) {
	if len(sources) == 0 {
		return nil, nil
	}
	kinds, ids := make([]string, 0, len(sources)), make([]string, 0, len(sources))
	for source := range sources {
		kinds, ids = append(kinds, source.Kind), append(ids, source.ID)
	}
	rows, err := q.Query(ctx, tag+`with sources as (select * from unnest($1::text[], $2::text[]) source(kind, id)), `+
		referenceFileVisibility("$3")+`
		select distinct owner.kind, owner.id from file_owners owner join hidden_files file on file.id = owner.file_id`,
		kinds, ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read reference file visibility: %w", err)
	}
	var hidden map[ReferenceFileSource]bool
	var key ReferenceFileSource
	if _, err := pgx.ForEachRow(rows, []any{&key.Kind, &key.ID}, func() error {
		if hidden == nil {
			hidden = make(map[ReferenceFileSource]bool)
		}
		hidden[key] = true
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read reference file visibility: %w", err)
	}
	return hidden, nil
}

// referenceFileVisibility is shared by request graph reads and counts. Find owners in the records
// that hold them, not in an edge's spelling, display parent, or the author's project. The actual
// document behind an anchor can also supply the parent returned to a reader. The materialized
// file set prevents the planner from repeating the document's content check for each citation.
func referenceFileVisibility(viewer string) string {
	id := store.CastableUUID("source.id")
	return `file_owners as materialized (
		select source.kind, source.id, owner.file_id from sources source cross join lateral (
			select ` + id + ` where source.kind = 'artifact_id'
			union all select a.id from artifacts a where source.kind = 'artifact' and a.ref_key = source.id
			union all select b.artifact_id from document_blocks b where source.kind = 'block' and b.node_id = source.id
			union all select parent.id from comments c
				cross join lateral (values (c.artifact_id), (` + store.CastableUUID("c.anchor->>'artifact_id'") + `)) parent(id)
				where c.id = case source.kind when 'comment' then ` + id + `
					when 'comment_block' then (select b.comment_id from comment_blocks b where b.node_id = source.id) end
			union all select parent.id from asks k
				cross join lateral (values (k.artifact_id), (k.block_artifact_id), (` + store.CastableUUID("k.anchor->>'artifact_id'") + `),
					(` + store.CastableUUID("k.approval->>'artifact_id'") + `)) parent(id)
				where k.id = case source.kind when 'ask' then ` + id + `
					when 'ask_block' then (select b.ask_id from ask_blocks b where b.node_id = source.id) end
		) owner(file_id) where owner.file_id is not null
	), hidden_files as materialized (
		select a.id from (select distinct file_id from file_owners) files
		cross join lateral (select a.id from artifacts a where a.id = files.file_id and not (
			case when a.project_key is null and a.session_id is null then ` + access.OpenClause(viewer) + `
			else ` + access.DocumentClause("a", viewer) + ` end
		) offset 0) a
	)`
}

// hiddenProject checks a stored source's project independently of its file's access. A source
// with no stored project uses the ordinary open-viewer rule; the real file owner is checked too.
func (t backlinkTarget) hiddenProject(alias string) string {
	return `(case when ` + alias + `.project_key is null then not ` + access.OpenClause(t.hides) +
		` else not ` + access.ProjectClause(alias+`.project_key`, t.hides) + ` end)`
}

// CountKey distinguishes the viewer scopes for event-page metadata validators. A feed cannot
// reuse a metadata validator if session access can change its answer independently of the key.
func CountKey(viewer model.Viewer) string {
	return fmt.Sprintf("all=%t open=%t private=%t sees=%s", viewer.All, viewer.Open, viewer.AnyPrivate, strings.Join(viewer.Sees, ","))
}

func (t backlinkTarget) countSource(kind, id string) string {
	if t.hides == "" {
		return ""
	}
	return `, ` + kind + `, ` + id
}

func (t backlinkTarget) countKind(kind, id string) string {
	return t.countSource(`'`+StoredKindOf(kind)+`'`, id)
}

// visibleUnheldMentions normalizes a raw artifact UUID to its graph address once per
// source, before applying actor visibility. Rejoin by the raw key so neither the lookup
// nor source deduplication changes which targets or how many mentions are counted.
func visibleUnheldMentions(target backlinkTarget, rows string) string {
	rawID := `source.from_id`
	artifact := `(select store_artifact.ref_key from artifacts store_artifact
		where store_artifact.id = ` + store.CastableUUID(rawID) + ` and store_artifact.id::text = ` + rawID + `)`
	return `(
		with mentions (to_id, from_kind, from_id) as materialized (` + rows + `),
		mention_sources as materialized (
			select source.from_kind, source.from_id, case source.from_kind when 'artifact' then ` + artifact + ` else source.from_id end as address
			from (select distinct from_kind, from_id from mentions) source
		), visible_sources as materialized (
			select source.* from mention_sources source
			where ` + VisibleEnd(refsSources, `source.from_kind`, `source.address`, true, backlinkSeen) + `
		)
		select m.to_id` + target.countSource(storedKindSQL(`s.from_kind`), `s.address`) + `
		from mentions m join visible_sources s using (from_kind, from_id)
	)`
}

func (t backlinkTarget) countItem(item ItemKind, alias string) string {
	tables, _ := item.tables()
	return t.countKind(string(item), alias+`.`+tables.item+`::text`)
}

// readsEveryRow is independent of the source, so the database evaluates it once.
func readsEveryRow(param string) string {
	return `(select ` + access.ViewerFlag(param, "all") + ` or (` + access.OpenClause(param) + ` and not ` + access.ViewerFlag(param, "private") + `))`
}
