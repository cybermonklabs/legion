package refs

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type referencedByRiskObservation struct {
	t      *testing.T
	reader referencedByReader
	query  ReferencedByQuery
	ids    []string
}

type referencedByRiskObservedLookup struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type referencedByRiskObservedNode struct {
	Requested referencedByRiskObservedLookup `json:"requested"`
	Node      model.GraphNode                `json:"node"`
}

func referencedByRiskObservationEnabled(t *testing.T) bool {
	return strings.HasPrefix(t.Name(), "TestReferencedByPagesReadEachPartOfARowFromTheItemsTheReaderMayRead/")
}

func referencedByRiskObservedIDs(issue string) []string {
	switch issue {
	case "ACME-6":
		return []string{"55555555-5555-4555-8555-555555555663"}
	case "ACME-9":
		return []string{"55555555-5555-4555-8555-555555555691"}
	default:
		return nil
	}
}

func newReferencedByRiskObservation(t *testing.T, reader referencedByReader, query ReferencedByQuery, before []Edge, throughs []edgeRow) *referencedByRiskObservation {
	t.Helper()
	if !referencedByRiskObservationEnabled(t) {
		return nil
	}
	ids := referencedByRiskObservedIDs(query.Issue)
	if len(ids) == 0 {
		return nil
	}
	o := &referencedByRiskObservation{t: t, reader: reader, query: query, ids: ids}
	lookups := make([]referencedByRiskObservedLookup, len(throughs))
	blockIDs := map[string]bool{}
	for at, row := range throughs {
		lookups[at] = referencedByRiskObservedLookup{Kind: row.otherKind, ID: row.otherID}
		if row.otherKind == BlockNodeKind {
			blockIDs[row.otherID] = true
		}
	}
	o.log("original", struct {
		Reader               model.Actor                      `json:"reader"`
		Viewer               *model.Viewer                    `json:"viewer"`
		VisibilityArgument   json.RawMessage                  `json:"visibility_argument"`
		Before               []Edge                           `json:"before"`
		Throughs             []referencedByRiskObservedLookup `json:"throughs"`
		DistinctBlockIDs     []string                         `json:"distinct_block_ids"`
		DistinctBlockIDCount int                              `json:"distinct_block_id_count"`
	}{reader.actor(), reader.actor().Viewer, referencedByRiskVisibilityArgument(t, reader.actor()), before, lookups,
		referencedByRiskSortedBlockIDs(blockIDs), len(blockIDs)})
	return o
}

func referencedByRiskVisibilityArgument(t *testing.T, who model.Actor) json.RawMessage {
	t.Helper()
	argument := VisibilityArg(who)
	if argument == nil {
		return json.RawMessage(`null`)
	}
	raw, ok := argument.([]byte)
	if !ok || !json.Valid(raw) {
		t.Fatalf("risk R3 observation has a non-JSON visibility argument of type %T: %v", argument, argument)
	}
	return json.RawMessage(raw)
}

func referencedByRiskSortedBlockIDs(ids map[string]bool) []string {
	out := make([]string, 0, len(ids))
	for id := range ids {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func referencedByRiskObservedKeys(keys map[[2]string]bool) []referencedByRiskObservedLookup {
	out := make([]referencedByRiskObservedLookup, 0, len(keys))
	for key := range keys {
		out = append(out, referencedByRiskObservedLookup{Kind: key[0], ID: key[1]})
	}
	slices.SortFunc(out, func(a, b referencedByRiskObservedLookup) int {
		if order := strings.Compare(a.Kind, b.Kind); order != 0 {
			return order
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

func (o *referencedByRiskObservation) log(stage string, value any) {
	if o == nil {
		return
	}
	o.t.Helper()
	encoded, err := json.Marshal(struct {
		Stage      string            `json:"stage"`
		ReaderName string            `json:"reader_name"`
		Query      ReferencedByQuery `json:"query"`
		Value      any               `json:"value"`
	}{stage, o.reader.name, o.query, value})
	if err != nil {
		o.t.Fatalf("encode risk R3 observation %s: %v", stage, err)
	}
	o.t.Logf("risk R3 observation: %s", encoded)
}

func (o *referencedByRiskObservation) resolved(stage string, who model.Actor, rows []edgeRow, nodes map[[2]string]resolvedNode) {
	if o == nil {
		return
	}
	keys := make(map[[2]string]bool, len(nodes))
	for key := range nodes {
		keys[key] = true
	}
	resolved := make([]referencedByRiskObservedNode, 0, len(nodes))
	for _, key := range referencedByRiskObservedKeys(keys) {
		resolved = append(resolved, referencedByRiskObservedNode{Requested: key, Node: nodes[[2]string{key.Kind, key.ID}].GraphNode})
	}
	lookups := make([]referencedByRiskObservedLookup, len(rows))
	for at, row := range rows {
		lookups[at] = referencedByRiskObservedLookup{Kind: row.otherKind, ID: row.otherID}
	}
	o.log(stage, struct {
		Reader             model.Actor                      `json:"reader"`
		Viewer             *model.Viewer                    `json:"viewer"`
		VisibilityArgument json.RawMessage                  `json:"visibility_argument"`
		Throughs           []referencedByRiskObservedLookup `json:"throughs"`
		Resolved           []referencedByRiskObservedNode   `json:"resolved"`
	}{who, who.Viewer, referencedByRiskVisibilityArgument(o.t, who), lookups, resolved})
}

func (o *referencedByRiskObservation) taken(stage string, keys map[[2]string]bool) {
	if o != nil {
		o.log(stage, referencedByRiskObservedKeys(keys))
	}
}

func (o *referencedByRiskObservation) fixture(ctx context.Context, q store.Queryer) {
	if o == nil {
		return
	}
	o.t.Helper()
	for _, id := range o.ids {
		var raw []byte
		if err := q.QueryRow(ctx, referencedByRiskFixtureObservationSQL, id).Scan(&raw); err != nil {
			o.t.Fatalf("read independent post-removal risk fixture %s: %v", id, err)
		}
		if !json.Valid(raw) {
			o.t.Fatalf("independent post-removal risk fixture %s is not JSON: %q", id, raw)
		}
		o.log("post-removal-independent-sql", struct {
			Reader model.Actor     `json:"reader"`
			Viewer *model.Viewer   `json:"viewer"`
			Facts  json.RawMessage `json:"facts"`
		}{o.reader.actor(), o.reader.actor().Viewer, json.RawMessage(raw)})
	}
}

func observeReferencedByRiskMask(t *testing.T, who model.Actor, query ReferencedByQuery, before, after model.GraphNode, whole map[[2]string]model.GraphNode, taken map[[2]string]bool) {
	t.Helper()
	if !referencedByRiskObservationEnabled(t) || whole == nil || taken == nil || before.Kind != graphstore.KindRisk ||
		!slices.Contains(referencedByRiskObservedIDs(query.Issue), before.ID) {
		return
	}
	o := &referencedByRiskObservation{t: t, reader: referencedByReader{name: who.ID, who: who, viewer: query.Viewer}, query: query}
	parent := before.Parent
	original, found := whole[[2]string{before.Kind, before.ID}]
	usedOriginal := found && before.Kind != BlockNodeKind && original.Parent != nil
	if usedOriginal {
		parent = original.Parent
	}
	var through *referencedByRiskObservedLookup
	parentTaken, itemIntermediate := false, false
	if parent != nil {
		key := referencedByThrough(parent.Kind, parent.ID)
		through = &referencedByRiskObservedLookup{Kind: key[0], ID: key[1]}
		parentTaken = taken[key]
		itemIntermediate = parent.Kind != BlockNodeKind || slices.ContainsFunc(itemKinds, func(kind ItemKind) bool {
			return strings.HasPrefix(parent.ID, string(kind)+"/")
		})
	}
	issueTaken := before.IssueKey != nil && taken[[2]string{graphstore.KindIssue, *before.IssueKey}]
	o.log("mask", struct {
		Reader               model.Actor                      `json:"reader"`
		Viewer               *model.Viewer                    `json:"viewer"`
		Original             model.GraphNode                  `json:"original"`
		OriginalFound        bool                             `json:"original_found"`
		UsedOriginalParent   bool                             `json:"used_original_parent"`
		ParentTested         *model.NodeParent                `json:"parent_tested"`
		ThroughTested        *referencedByRiskObservedLookup  `json:"through_tested"`
		ParentTaken          bool                             `json:"parent_taken"`
		ItemIntermediate     bool                             `json:"item_intermediate"`
		IssueTaken           bool                             `json:"issue_taken"`
		Taken                []referencedByRiskObservedLookup `json:"taken"`
		PreMask              model.GraphNode                  `json:"pre_mask"`
		Final                model.GraphNode                  `json:"final"`
		ParentChanged        bool                             `json:"parent_changed"`
		ParentVersionChanged bool                             `json:"parent_version_changed"`
		IssueKeyChanged      bool                             `json:"issue_key_changed"`
	}{who, who.Viewer, original, found, usedOriginal, parent, through, parentTaken, itemIntermediate, issueTaken,
		referencedByRiskObservedKeys(taken), before, after, !reflect.DeepEqual(before.Parent, after.Parent),
		!reflect.DeepEqual(before.ParentVersion, after.ParentVersion), !reflect.DeepEqual(before.IssueKey, after.IssueKey)})
}

const referencedByRiskFixtureObservationSQL = `
with latest_relations as (
	select distinct on (t.to_kind, t.to_id) t.*
	from graph_tuples t
	where t.from_kind = 'risk' and t.from_id = $1::text and t.kind = 'part_of' and t.to_kind <> 'value'
	order by t.to_kind, t.to_id, t.seq desc
), placement as (
	select * from latest_relations where asserted order by to_kind, to_id limit 1
)
select jsonb_build_object(
	'source_kind', 'risk',
	'source_id', $1::text,
	'source_node', (select to_jsonb(n) from graph_nodes n where n.kind = 'risk' and n.id = $1::text),
	'part_of_tuples', coalesce((select jsonb_agg(to_jsonb(t) order by t.seq) from graph_tuples t
		where t.from_kind = 'risk' and t.from_id = $1::text and t.kind = 'part_of'), '[]'::jsonb),
	'latest_part_of_relations', coalesce((select jsonb_agg(to_jsonb(r) order by r.to_kind, r.to_id) from latest_relations r), '[]'::jsonb),
	'stored_placement', (select to_jsonb(p) from placement p),
	'endpoint_node', (select to_jsonb(n) from graph_nodes n join placement p on n.kind = p.to_kind and n.id = p.to_id),
	'surviving_same_stored_endpoint_holders', coalesce((
		select jsonb_agg(jsonb_build_object(
			'artifact_id', d.artifact_id,
			'current_ref_key', a.ref_key,
			'current_issue_key', a.issue_key,
			'project_key', a.project_key,
			'session_id', a.session_id,
			'node_id', d.node_id,
			'node_kind', d.node_kind,
			'node_address', d.node_address,
			'block_id', d.block_id,
			'changed_version', d.changed_version,
			'block_record', to_jsonb(d),
			'document_graph_node', (select to_jsonb(n) from graph_nodes n where n.kind = 'artifact' and n.id = a.ref_key),
			'stored_block_graph_node', (select to_jsonb(n) from graph_nodes n
				where n.kind = coalesce(d.node_kind, 'block') and n.id = coalesce(d.node_address, d.node_id)),
			'project_record', (select to_jsonb(project) from projects project where project.key = a.project_key),
			'deletion_record', (select to_jsonb(deletion) from artifact_deletions deletion where deletion.artifact_id = d.artifact_id)
		) order by d.artifact_id, d.block_id)
		from placement p join document_blocks d on coalesce(d.node_address, d.node_id) = p.to_id
		left join artifacts a on a.id = d.artifact_id
	), '[]'::jsonb),
	'named_documents', coalesce((
		select jsonb_agg(jsonb_build_object(
			'artifact_id', a.id,
			'current_ref_key', a.ref_key,
			'current_issue_key', a.issue_key,
			'project_key', a.project_key,
			'session_id', a.session_id,
			'block_id_from_endpoint', substr(p.to_id, strpos(p.to_id, '#') + 1),
			'document_graph_node', (select to_jsonb(n) from graph_nodes n where n.kind = 'artifact' and n.id = a.ref_key),
			'project_record', (select to_jsonb(project) from projects project where project.key = a.project_key),
			'deletion_record', (select to_jsonb(deletion) from artifact_deletions deletion where deletion.artifact_id = a.id),
			'artifact_versions', coalesce((select jsonb_agg(jsonb_build_object('number', v.number, 'authors', v.authors, 'created_at', v.created_at) order by v.number)
				from artifact_versions v where v.artifact_id = a.id), '[]'::jsonb),
			'indexed_versions', coalesce((select jsonb_agg(i.version order by i.version)
				from document_indexed_versions i where i.artifact_id = a.id), '[]'::jsonb),
			'current_block_projections', coalesce((select jsonb_agg(to_jsonb(d) order by d.node_id)
				from document_blocks d where d.artifact_id = a.id and d.block_id = substr(p.to_id, strpos(p.to_id, '#') + 1)), '[]'::jsonb),
			'block_history', coalesce((select jsonb_agg(to_jsonb(h) order by h.version)
				from document_block_texts h where h.artifact_id = a.id and h.block_id = substr(p.to_id, strpos(p.to_id, '#') + 1)), '[]'::jsonb),
			'latest_removal_version', removal.version,
			'indexed_predecessor_version', predecessor.version,
			'predecessor_block_record', (select to_jsonb(h) from document_block_texts h
				where h.artifact_id = a.id and h.block_id = substr(p.to_id, strpos(p.to_id, '#') + 1) and h.version <= predecessor.version
				order by h.version desc limit 1)
		) order by a.id)
		from placement p join artifacts a on a.ref_key = split_part(p.to_id, '#', 1)
		cross join lateral (select max(h.version) as version from document_block_texts h
			where h.artifact_id = a.id and h.block_id = substr(p.to_id, strpos(p.to_id, '#') + 1) and h.text is null) removal
		cross join lateral (select max(i.version) as version from document_indexed_versions i
			where i.artifact_id = a.id and i.version < removal.version) predecessor
	), '[]'::jsonb)
)`
