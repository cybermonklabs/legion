package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type riskBlockParentEvidence struct {
	SourceKind     string                           `json:"source_kind"`
	SourceID       string                           `json:"source_id"`
	Endpoint       string                           `json:"endpoint"`
	EndpointState  string                           `json:"endpoint_state,omitempty"`
	Readable       bool                             `json:"readable"`
	Resolution     string                           `json:"resolution"`
	DocumentID     string                           `json:"document_id,omitempty"`
	DocumentRefKey string                           `json:"document_ref_key,omitempty"`
	ExpectedParent *model.NodeParent                `json:"expected_parent,omitempty"`
	ExpectedPin    *int                             `json:"expected_version,omitempty"`
	Reason         string                           `json:"reason"`
	LookupBatch    []referencedByRiskObservedLookup `json:"lookup_batch"`
	Facts          json.RawMessage                  `json:"facts"`
}

type riskFixtureNode struct {
	Kind       string      `json:"kind"`
	ID         string      `json:"id"`
	State      string      `json:"state"`
	Visibility string      `json:"visibility"`
	MadeBy     model.Actor `json:"made_by"`
}

type riskFixtureArtifact struct {
	ID            string           `json:"artifact_id"`
	IssueKey      *string          `json:"current_issue_key"`
	ProjectKey    *string          `json:"project_key"`
	SessionID     *string          `json:"session_id"`
	Slug          string           `json:"slug"`
	Kind          string           `json:"kind"`
	IsPrimary     bool             `json:"is_primary"`
	RefKey        string           `json:"current_ref_key"`
	Deleted       bool             `json:"deleted"`
	Retired       bool             `json:"retired"`
	LatestVersion *int             `json:"latest_version"`
	GraphNode     *riskFixtureNode `json:"document_graph_node"`
}

type riskFixtureHolder struct {
	riskFixtureArtifact
	NodeID         string           `json:"node_id"`
	NodeKind       *string          `json:"node_kind"`
	NodeAddress    *string          `json:"node_address"`
	BlockID        string           `json:"block_id"`
	StoredBlockRow *riskFixtureNode `json:"stored_block_graph_node"`
}

type riskFixtureNamedDocument struct {
	riskFixtureArtifact
	BlockID             string `json:"block_id_from_endpoint"`
	HasCurrentBlock     bool   `json:"has_current_block"`
	LatestRemoval       *int   `json:"latest_removal_version"`
	IndexedPredecessor  *int   `json:"indexed_predecessor_version"`
	HasPredecessorBlock bool   `json:"has_predecessor_block"`
}

type riskFixtureFacts struct {
	SourceKind      string                     `json:"source_kind"`
	SourceID        string                     `json:"source_id"`
	SourceNode      *riskFixtureNode           `json:"source_node"`
	PlacementToKind *string                    `json:"placement_to_kind"`
	PlacementToID   *string                    `json:"placement_to_id"`
	PlacementCount  int                        `json:"placement_count"`
	EndpointNode    *riskFixtureNode           `json:"endpoint_node"`
	Holders         []riskFixtureHolder        `json:"holders"`
	NamedDocuments  []riskFixtureNamedDocument `json:"named_documents"`
}

func readR3RiskBlockParentEvidence(ctx context.Context, t *testing.T, q store.Queryer, who model.Actor, query ReferencedByQuery, throughs []edgeRow) map[string]riskBlockParentEvidence {
	t.Helper()
	rows, err := q.Query(ctx, `
		select distinct source.id from (
			select r.from_id as id from refs r
			where r.from_kind = 'risk' and r.to_kind = 'issue' and r.to_id = $1
			union
			select t.from_id from graph_tuples t
			where t.from_kind = 'risk' and t.to_kind = 'issue' and t.to_id = $1
		) source order by source.id`, query.Issue)
	if err != nil {
		t.Fatalf("read stored risk identities for independent evidence of %s: %v", query.Issue, err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			t.Fatalf("scan stored risk identity for independent evidence of %s: %v", query.Issue, err)
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		t.Fatalf("iterate stored risk identities for independent evidence of %s: %v", query.Issue, err)
	}
	evidence := readRiskBlockParentEvidence(ctx, t, q, who, query.Viewer, ids)
	batch := make([]referencedByRiskObservedLookup, len(throughs))
	for at, row := range throughs {
		batch[at] = referencedByRiskObservedLookup{Kind: row.otherKind, ID: row.otherID}
	}
	for id, one := range evidence {
		one.LookupBatch = batch
		evidence[id] = one
	}
	return evidence
}

func readRiskBlockParentEvidence(ctx context.Context, t *testing.T, q store.Queryer, who model.Actor, viewer model.Viewer, sourceIDs []string) map[string]riskBlockParentEvidence {
	t.Helper()
	if len(sourceIDs) == 0 {
		return nil
	}
	unique := slices.Clone(sourceIDs)
	slices.Sort(unique)
	unique = slices.Compact(unique)
	rows, err := q.Query(ctx, riskBlockParentEvidenceSQL, unique)
	if err != nil {
		t.Fatalf("read independent post-removal risk parent evidence: %v", err)
	}
	defer rows.Close()
	evidence := map[string]riskBlockParentEvidence{}
	unpinned, endpoints := map[string]riskFixtureFacts{}, map[string]bool{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan independent post-removal risk parent evidence: %v", err)
		}
		var facts riskFixtureFacts
		if err := json.Unmarshal(raw, &facts); err != nil {
			t.Fatalf("decode independent post-removal risk parent evidence: %v", err)
		}
		if facts.PlacementToKind == nil || facts.PlacementToID == nil || !isIndependentDocumentBlockEndpoint(*facts.PlacementToKind, *facts.PlacementToID) {
			continue
		}
		if facts.PlacementCount > 1 {
			t.Fatalf("independent risk parent evidence for %s has %d latest placements; selection is ambiguous", facts.SourceID, facts.PlacementCount)
		}
		one := evaluateRiskBlockParentEvidence(t, facts, who, viewer)
		one.Facts = raw
		evidence[facts.SourceID] = one
		if one.Resolution == "placed" {
			unpinned[facts.SourceID], endpoints[one.Endpoint] = facts, true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate independent post-removal risk parent evidence: %v", err)
	}
	for id, facts := range unpinned {
		evidence[id] = nameRiskBlockParent(t, evidence[id], facts, endpoints, who, viewer)
	}
	return evidence
}

func nameRiskBlockParent(t *testing.T, placed riskBlockParentEvidence, facts riskFixtureFacts, endpoints map[string]bool, who model.Actor, viewer model.Viewer) riskBlockParentEvidence {
	t.Helper()
	documents := map[string]bool{}
	for endpoint := range endpoints {
		document, _, _ := strings.Cut(endpoint, "#")
		documents[document] = true
	}
	var holders []riskFixtureHolder
	for _, holder := range facts.Holders {
		if holder.NodeID == placed.Endpoint && (len(endpoints) == 1 || documents[holder.RefKey]) &&
			independentAuthorVisible(holder.StoredBlockRow, who) && independentArtifactReadable(t, holder.riskFixtureArtifact, who, viewer) {
			holders = append(holders, holder)
		}
	}
	if len(holders) == 0 {
		placed.Resolution, placed.Reason = "erased", "no_readable_row_the_lookup_reaches"
		return placed
	}
	if len(holders) > 1 && len(endpoints) > 1 {
		t.Fatalf("independent risk parent evidence found %d readable rows for %s at %s, looked up with other blocks: the lookup's choice is not in the facts", len(holders), facts.SourceID, placed.Endpoint)
	}
	named, _, _ := strings.Cut(placed.Endpoint, "#")
	slices.SortFunc(holders, func(left, right riskFixtureHolder) int {
		if leftStands, rightStands := left.RefKey == named, right.RefKey == named; leftStands != rightStands {
			if rightStands {
				return -1
			}
			return 1
		}
		return strings.Compare(left.ID, right.ID)
	})
	placed.Readable = true
	placed.Resolution, placed.Reason = "readable_row", "readable_row_at_the_old_address"
	placed.DocumentID, placed.DocumentRefKey = holders[0].ID, holders[0].RefKey
	placed.ExpectedParent = &model.NodeParent{Kind: BlockNodeKind, ID: placed.Endpoint, Ref: independentBlockRef(holders[0].riskFixtureArtifact, holders[0].BlockID)}
	return placed
}

func independentPlacementKept(t *testing.T, facts riskFixtureFacts, who model.Actor, viewer model.Viewer) bool {
	t.Helper()
	readable := func(document riskFixtureArtifact) bool {
		document.Deleted = false
		return independentArtifactReadable(t, document, who, viewer)
	}
	namedReadable := len(facts.NamedDocuments) == 1 && readable(facts.NamedDocuments[0].riskFixtureArtifact)
	if namedReadable && facts.NamedDocuments[0].IndexedPredecessor != nil {
		return true
	}
	standing, standingReadable := false, false
	for _, holder := range facts.Holders {
		stored := holder.NodeID
		if holder.NodeAddress != nil {
			stored = *holder.NodeAddress
			if holder.NodeKind == nil || *holder.NodeKind != BlockNodeKind {
				continue
			}
		}
		if stored == *facts.PlacementToID {
			standing, standingReadable = true, standingReadable || readable(holder.riskFixtureArtifact)
		}
	}
	if standing {
		return standingReadable
	}
	return len(facts.NamedDocuments) == 0 || namedReadable
}

func isIndependentDocumentBlockEndpoint(kind, id string) bool {
	if kind != BlockNodeKind || !strings.Contains(id, "#") {
		return false
	}
	prefix, _, _ := strings.Cut(id, "#")
	if strings.HasPrefix(prefix, graphstore.KindLens+"/") {
		return false
	}
	for _, item := range itemKinds {
		if strings.HasPrefix(prefix, string(item)+"/") {
			return false
		}
	}
	return true
}

func independentAuthorVisible(node *riskFixtureNode, who model.Actor) bool {
	if node == nil || node.Visibility != graphstore.VisibilityAuthor {
		return true
	}
	writerKind, writerID := independentFixtureAuthor(node.MadeBy)
	readerKind, readerID := independentFixtureAuthor(who)
	return writerKind != "" && readerKind != "" && writerKind == readerKind && writerID == readerID
}

func independentFixtureAuthor(actor model.Actor) (string, string) {
	switch {
	case actor.Owner != nil && *actor.Owner != "":
		return "person", model.CanonicalLogin(*actor.Owner)
	case actor.Kind == "user" && actor.ID != "":
		return "person", model.CanonicalLogin(actor.ID)
	case actor.ID != "" && (actor.Kind != "session" || actor.Proven):
		return actor.Kind, actor.ID
	case actor.Service != nil && *actor.Service != "":
		return "service", *actor.Service
	default:
		return "", ""
	}
}

func independentArtifactReadable(t *testing.T, doc riskFixtureArtifact, who model.Actor, viewer model.Viewer) bool {
	t.Helper()
	if doc.Deleted || !independentAuthorVisible(doc.GraphNode, who) {
		return false
	}
	if viewer.All {
		return true
	}
	if doc.ProjectKey != nil && *doc.ProjectKey != "" {
		if !viewer.AnyPrivate && viewer.Open {
			return true
		}
		return slices.Contains(viewer.Sees, *doc.ProjectKey)
	}
	if doc.SessionID != nil && *doc.SessionID != "" {
		if viewer.Session == *doc.SessionID {
			return true
		}
		t.Fatalf("independent risk parent evidence encountered conversation-owned document %s (session %s) without project ownership: ambiguous under test-only project rules", doc.ID, *doc.SessionID)
	}
	t.Fatalf("independent risk parent evidence encountered document %s with neither project_key nor session_id", doc.ID)
	return false
}

func independentArtifactRef(doc riskFixtureArtifact) string {
	project := ""
	if doc.ProjectKey != nil {
		project = *doc.ProjectKey
	}
	if doc.SessionID != nil {
		return "dispatch://agent/" + *doc.SessionID + "/artifact/" + doc.Slug
	}
	if doc.IssueKey == nil {
		if project == "" {
			return ""
		}
		return "dispatch://" + project + "/artifact/" + doc.Slug
	}
	if doc.IsPrimary && doc.Kind == "doc" {
		return "dispatch://" + *doc.IssueKey + "/spec"
	}
	return "dispatch://" + *doc.IssueKey + "/artifact/" + doc.Slug
}

func independentBlockRef(doc riskFixtureArtifact, blockID string) string {
	base := independentArtifactRef(doc)
	if base == "" {
		return ""
	}
	return base + "#b-" + text.EncodeBlockID(blockID)
}

func evaluateRiskBlockParentEvidence(t *testing.T, facts riskFixtureFacts, who model.Actor, viewer model.Viewer) riskBlockParentEvidence {
	t.Helper()
	endpoint := *facts.PlacementToID
	out := riskBlockParentEvidence{
		SourceKind: facts.SourceKind,
		SourceID:   facts.SourceID,
		Endpoint:   endpoint,
	}
	if facts.EndpointNode != nil {
		out.EndpointState = facts.EndpointNode.State
	}
	if !independentAuthorVisible(facts.SourceNode, who) {
		out.Resolution = "erased"
		out.Reason = "source_reserved"
		return out
	}
	if !independentAuthorVisible(facts.EndpointNode, who) {
		out.Resolution = "erased"
		out.Reason = "endpoint_reserved"
		return out
	}

	if len(facts.NamedDocuments) > 1 {
		t.Fatalf("independent risk parent evidence found %d named documents for %s at %s", len(facts.NamedDocuments), facts.SourceID, endpoint)
	}
	oldRowReadable := slices.ContainsFunc(facts.Holders, func(holder riskFixtureHolder) bool {
		document := holder.riskFixtureArtifact
		document.Deleted = false
		return holder.NodeID == endpoint && independentAuthorVisible(holder.StoredBlockRow, who) && independentArtifactReadable(t, document, who, viewer)
	})
	if !oldRowReadable && len(facts.NamedDocuments) == 1 {
		named := facts.NamedDocuments[0]
		if independentArtifactReadable(t, named.riskFixtureArtifact, who, viewer) &&
			!named.HasCurrentBlock && named.LatestRemoval != nil && named.IndexedPredecessor != nil && named.HasPredecessorBlock {
			version := *named.IndexedPredecessor
			ref := independentBlockRef(named.riskFixtureArtifact, named.BlockID)
			if ref != "" {
				ref += "@v" + strconv.Itoa(version)
			}
			out.Readable = true
			out.Resolution = "historical_pin"
			out.DocumentID = named.ID
			out.DocumentRefKey = named.RefKey
			out.ExpectedParent = &model.NodeParent{Kind: BlockNodeKind, ID: endpoint, Ref: ref}
			out.ExpectedPin = &version
			out.Reason = "readable_named_removed_history"
			return out
		}
	}

	if oldRowReadable && len(facts.NamedDocuments) == 1 {
		named := facts.NamedDocuments[0]
		if named.Retired && named.LatestVersion != nil && independentArtifactReadable(t, named.riskFixtureArtifact, who, viewer) {
			version := *named.LatestVersion
			ref := independentBlockRef(named.riskFixtureArtifact, named.BlockID)
			if ref != "" {
				ref += "@v" + strconv.Itoa(version)
			}
			out.Readable = true
			out.Resolution = "retired_pin"
			out.DocumentID = named.ID
			out.DocumentRefKey = named.RefKey
			out.ExpectedParent = &model.NodeParent{Kind: BlockNodeKind, ID: endpoint, Ref: ref}
			out.ExpectedPin = &version
			out.Reason = "readable_retired_named_document"
			return out
		}
	}

	if facts.EndpointNode != nil && facts.EndpointNode.State == graphstore.StateGone {
		out.Resolution = "erased"
		out.Reason = "endpoint_gone_without_pin"
		return out
	}
	if !independentPlacementKept(t, facts, who, viewer) {
		out.Resolution = "erased"
		out.Reason = "no_readable_holder_or_allowed_pin"
		return out
	}
	out.Resolution = "placed"
	return out
}

type riskBlockParentReporter interface {
	Helper()
	Name() string
	Errorf(string, ...any)
	Fatalf(string, ...any)
	Logf(string, ...any)
}

type riskBlockParentReportCapture struct {
	*testing.T
	name   string
	errors []string
	fatals []string
	logs   []string
}

type riskBlockParentCapturedFatal struct{}

func (r *riskBlockParentReportCapture) Name() string {
	if r.name != "" {
		return r.name
	}
	return r.T.Name()
}

func (r *riskBlockParentReportCapture) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func (r *riskBlockParentReportCapture) Fatalf(format string, args ...any) {
	r.fatals = append(r.fatals, fmt.Sprintf(format, args...))
	panic(riskBlockParentCapturedFatal{})
}

func (r *riskBlockParentReportCapture) Logf(format string, args ...any) {
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}

func applyRiskBlockParentMask(t riskBlockParentReporter, who model.Actor, query ReferencedByQuery, preMask model.GraphNode, whole map[[2]string]model.GraphNode, taken map[[2]string]bool, riskEvidence map[string]riskBlockParentEvidence) model.GraphNode {
	t.Helper()
	oldResult := referencedByUnnamed(preMask, whole, taken)
	if preMask.Kind != graphstore.KindRisk || riskEvidence == nil {
		return oldResult
	}
	if preMask.Parent != nil && !isIndependentDocumentBlockEndpoint(preMask.Parent.Kind, preMask.Parent.ID) {
		return oldResult
	}
	evidence, ok := riskEvidence[preMask.ID]
	if !ok {
		if preMask.Parent != nil && isIndependentDocumentBlockEndpoint(preMask.Parent.Kind, preMask.Parent.ID) {
			t.Errorf("risk %s has document-block parent %#v but no independent post-removal placement evidence", preMask.ID, preMask.Parent)
		}
		return oldResult
	}
	// Name erasure must not restore a placement the whole read omitted.
	node := preMask
	if !evidence.Readable {
		node.Parent, node.ParentVersion = nil, nil
	} else if node.Parent != nil && !riskEvidenceMatchesNode(evidence, node) {
		t.Errorf("risk %s parent %#v version %v disagrees with independent fixture evidence parent %#v version %v (%s)",
			preMask.ID, node.Parent, node.ParentVersion, evidence.ExpectedParent, evidence.ExpectedPin, evidence.Reason)
	}
	if node.IssueKey != nil && taken[[2]string{graphstore.KindIssue, *node.IssueKey}] {
		node.IssueKey = nil
	}
	logRiskBlockParentMaskDecision(t, who, query, preMask, oldResult, node, evidence, taken)
	return node
}

func riskEvidenceMatchesNode(evidence riskBlockParentEvidence, node model.GraphNode) bool {
	return evidence.Readable && evidence.SourceKind == node.Kind && evidence.SourceID == node.ID &&
		reflect.DeepEqual(node.Parent, evidence.ExpectedParent) && reflect.DeepEqual(node.ParentVersion, evidence.ExpectedPin)
}

func logRiskBlockParentMaskDecision(t riskBlockParentReporter, who model.Actor, query ReferencedByQuery, preMask, oldNode, newNode model.GraphNode, evidence riskBlockParentEvidence, taken map[[2]string]bool) {
	t.Helper()
	oldErased := preMask.Parent != nil && oldNode.Parent == nil
	newErased := preMask.Parent != nil && newNode.Parent == nil
	changed := !reflect.DeepEqual(oldNode.Parent, newNode.Parent) || !reflect.DeepEqual(oldNode.ParentVersion, newNode.ParentVersion) || !reflect.DeepEqual(oldNode.IssueKey, newNode.IssueKey)
	encoded, err := json.Marshal(struct {
		Test          string                           `json:"test"`
		Reader        model.Actor                      `json:"reader"`
		Viewer        *model.Viewer                    `json:"viewer"`
		Query         ReferencedByQuery                `json:"query"`
		SourceKind    string                           `json:"source_kind"`
		SourceID      string                           `json:"source_id"`
		Evidence      riskBlockParentEvidence          `json:"evidence"`
		Taken         []referencedByRiskObservedLookup `json:"taken"`
		PreMaskParent *model.NodeParent                `json:"pre_mask_parent"`
		PreMaskPin    *int                             `json:"pre_mask_version"`
		PreMaskKey    *string                          `json:"pre_mask_issue_key"`
		OldParent     *model.NodeParent                `json:"old_parent"`
		OldPin        *int                             `json:"old_version"`
		OldKey        *string                          `json:"old_issue_key"`
		NewParent     *model.NodeParent                `json:"new_parent"`
		NewPin        *int                             `json:"new_version"`
		NewKey        *string                          `json:"new_issue_key"`
		OldErased     bool                             `json:"old_erased"`
		NewErased     bool                             `json:"new_erased"`
		Changed       bool                             `json:"changed"`
	}{t.Name(), who, who.Viewer, query, preMask.Kind, preMask.ID, evidence, referencedByRiskObservedKeys(taken),
		preMask.Parent, preMask.ParentVersion, preMask.IssueKey,
		oldNode.Parent, oldNode.ParentVersion, oldNode.IssueKey,
		newNode.Parent, newNode.ParentVersion, newNode.IssueKey,
		oldErased, newErased, changed})
	if err != nil {
		t.Fatalf("encode risk parent mask decision for %s: %v", preMask.ID, err)
	}
	t.Logf("risk R3 decision: %s", encoded)
	if !changed || strings.HasPrefix(t.Name(), "TestRiskBlockParentEvidenceIndependentControls/") {
		return
	}
	var wantParent *model.NodeParent
	var wantVersion *int
	var wantKey *string
	if who.Kind == "user" && model.CanonicalLogin(who.ID) == "bob" {
		switch preMask.ID {
		case "55555555-5555-4555-8555-555555555663":
			wantParent = &model.NodeParent{Kind: BlockNodeKind, ID: "ACME-64/left-md#b1", Ref: "dispatch://ACME-65/artifact/left-md#b-b1"}
		case "55555555-5555-4555-8555-555555555691":
			version, key := 2, "ACME-91"
			wantParent = &model.NodeParent{Kind: BlockNodeKind, ID: "ACME-91/pinned-md#b1", Ref: "dispatch://ACME-91/artifact/pinned-md#b-b1@v2"}
			wantVersion, wantKey = &version, &key
		}
	}
	if wantParent == nil || !reflect.DeepEqual(newNode.Parent, wantParent) ||
		!reflect.DeepEqual(newNode.ParentVersion, wantVersion) || !reflect.DeepEqual(newNode.IssueKey, wantKey) {
		t.Fatalf("unapproved risk mask decision change; preserve the preceding complete risk R3 decision entry for the parent's disposition")
	}
}

const riskBlockParentEvidenceSQL = `
with sources as (
	select id from unnest($1::text[]) as s (id)
), latest_relations as (
	select distinct on (t.from_id, t.to_kind, t.to_id) t.from_id, t.to_kind, t.to_id, t.asserted
	from graph_tuples t
	join sources s on s.id = t.from_id
	where t.from_kind = 'risk' and t.kind = 'part_of' and t.to_kind <> 'value'
	order by t.from_id, t.to_kind, t.to_id, t.seq desc
), placement as (
	select distinct on (r.from_id) r.from_id, r.to_kind, r.to_id
	from latest_relations r
	where r.asserted
	order by r.from_id, r.to_kind, r.to_id
)
select jsonb_build_object(
	'source_kind', 'risk',
	'source_id', s.id,
	'source_node', (select jsonb_build_object('kind', n.kind, 'id', n.id, 'state', n.state, 'visibility', n.visibility, 'made_by', n.made_by)
		from graph_nodes n where n.kind = 'risk' and n.id = s.id),
	'placement_to_kind', p.to_kind,
	'placement_to_id', p.to_id,
	'placement_count', (select count(*) from latest_relations r where r.from_id = s.id and r.asserted),
	'endpoint_node', (select jsonb_build_object('kind', n.kind, 'id', n.id, 'state', n.state, 'visibility', n.visibility, 'made_by', n.made_by)
		from graph_nodes n where n.kind = p.to_kind and n.id = p.to_id),
	'holders', coalesce((
		select jsonb_agg(jsonb_build_object(
			'artifact_id', a.id,
			'current_issue_key', a.issue_key,
			'project_key', a.project_key,
			'session_id', a.session_id,
			'slug', a.slug,
			'kind', a.kind,
			'is_primary', a.is_primary,
			'current_ref_key', a.ref_key,
			'deleted', exists (select 1 from artifact_deletions del where del.artifact_id = a.id and del.deleted_at is not null),
			'retired', exists (select 1 from artifact_retirements ret where ret.artifact_id = a.id),
			'latest_version', (select max(v.number) from artifact_versions v where v.artifact_id = a.id),
			'document_graph_node', (select jsonb_build_object('kind', n.kind, 'id', n.id, 'state', n.state, 'visibility', n.visibility, 'made_by', n.made_by)
				from graph_nodes n where n.kind = 'artifact' and n.id = a.ref_key),
			'node_id', d.node_id,
			'node_kind', d.node_kind,
			'node_address', d.node_address,
			'block_id', d.block_id,
			'stored_block_graph_node', (select jsonb_build_object('kind', n.kind, 'id', n.id, 'state', n.state, 'visibility', n.visibility, 'made_by', n.made_by)
				from graph_nodes n where n.kind = coalesce(d.node_kind, 'block') and n.id = coalesce(d.node_address, d.node_id))
		) order by d.artifact_id, d.block_id)
		from document_blocks d
		join artifacts a on a.id = d.artifact_id
		where p.to_kind = 'block' and (coalesce(d.node_address, d.node_id) = p.to_id or d.node_id = p.to_id)
	), '[]'::jsonb),
	'named_documents', coalesce((
		select jsonb_agg(jsonb_build_object(
			'artifact_id', a.id,
			'current_issue_key', a.issue_key,
			'project_key', a.project_key,
			'session_id', a.session_id,
			'slug', a.slug,
			'kind', a.kind,
			'is_primary', a.is_primary,
			'current_ref_key', a.ref_key,
			'deleted', exists (select 1 from artifact_deletions del where del.artifact_id = a.id and del.deleted_at is not null),
			'retired', exists (select 1 from artifact_retirements ret where ret.artifact_id = a.id),
			'latest_version', (select max(v.number) from artifact_versions v where v.artifact_id = a.id),
			'document_graph_node', (select jsonb_build_object('kind', n.kind, 'id', n.id, 'state', n.state, 'visibility', n.visibility, 'made_by', n.made_by)
				from graph_nodes n where n.kind = 'artifact' and n.id = a.ref_key),
			'block_id_from_endpoint', substr(p.to_id, strpos(p.to_id, '#') + 1),
			'has_current_block', exists (select 1 from document_blocks d where d.artifact_id = a.id and d.block_id = substr(p.to_id, strpos(p.to_id, '#') + 1)),
			'latest_removal_version', removal.version,
			'indexed_predecessor_version', predecessor.version,
			'has_predecessor_block', coalesce((select h.text is not null from document_block_texts h
				where h.artifact_id = a.id and h.block_id = substr(p.to_id, strpos(p.to_id, '#') + 1)
					and h.version <= predecessor.version order by h.version desc limit 1), false)
		) order by a.id)
		from artifacts a
		cross join lateral (select max(h.version) as version from document_block_texts h
			where h.artifact_id = a.id and h.block_id = substr(p.to_id, strpos(p.to_id, '#') + 1) and h.text is null) removal
		cross join lateral (select max(i.version) as version from document_indexed_versions i
			where i.artifact_id = a.id and i.version < removal.version) predecessor
		where p.to_kind = 'block' and a.ref_key = split_part(p.to_id, '#', 1)
	), '[]'::jsonb)
)
from sources s
left join placement p on p.from_id = s.id
order by s.id`

func TestRiskBlockParentEvidenceIndependentControls(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("erase branch clears risk parent with no readable holder or allowed pin", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		s := beginReferencedBySeed(t, database)
		createReferenceProject(t, s.tx, "ACME")
		createPrivateReferenceProject(t, s.tx, "PRIV")
		for _, key := range []string{"ACME-1", "PRIV-1"} {
			s.issue(key, nil, s.at(0))
		}
		privateDoc, _ := s.documentIn("PRIV", "PRIV-1", "secret-md", s.at(1))
		s.indexedBlockLinks(privateDoc, 1, s.at(1), "A private note.\n")
		const riskID = "66666666-6666-4666-8666-666666666601"
		const endpoint = "PRIV-1/secret-md#b1"
		s.placedRisk(riskID, endpoint, "ACME-1", 10)
		s.commit()

		who := referencedByBob.actor()
		query := referencedByQueryFor("ACME-1", ReferencedByHeader, referencedByBob)
		evidence := readRiskBlockParentEvidence(ctx, t, database.Pool, who, query.Viewer, []string{riskID})
		got, found := evidence[riskID]
		if !found {
			t.Fatalf("missing independent evidence for risk %s", riskID)
		}
		if got.Readable || got.Resolution != "erased" || got.Reason != "no_readable_holder_or_allowed_pin" ||
			got.ExpectedParent != nil || got.ExpectedPin != nil {
			t.Fatalf("private holder evidence is %+v, want no_readable_holder_or_allowed_pin erasure with no parent or pin", got)
		}
		var facts riskFixtureFacts
		if err := json.Unmarshal(got.Facts, &facts); err != nil {
			t.Fatalf("decode the private holder's raw evidence: %v", err)
		}
		if facts.PlacementToKind == nil || *facts.PlacementToKind != BlockNodeKind ||
			facts.PlacementToID == nil || *facts.PlacementToID != endpoint || len(facts.Holders) != 1 {
			t.Fatalf("raw evidence has placement %v/%v and %d holders, want %s/%s and the private document alone",
				facts.PlacementToKind, facts.PlacementToID, len(facts.Holders), BlockNodeKind, endpoint)
		}
		holder := facts.Holders[0]
		stored := holder.NodeID
		if holder.NodeAddress != nil {
			stored = *holder.NodeAddress
		}
		if holder.ID != privateDoc || holder.RefKey != "PRIV-1/secret-md" ||
			holder.ProjectKey == nil || *holder.ProjectKey != "PRIV" || holder.BlockID != "b1" || stored != endpoint {
			t.Fatalf("raw evidence names holder %+v, want the private document %s at %s", holder, privateDoc, endpoint)
		}
		aliceEvidence := readRiskBlockParentEvidence(ctx, t, database.Pool, referencedByAlice.actor(), referencedByAlice.viewer, []string{riskID})
		alice := aliceEvidence[riskID]
		wantAlice := &model.NodeParent{Kind: BlockNodeKind, ID: endpoint, Ref: "dispatch://PRIV-1/artifact/secret-md#b-b1"}
		if !alice.Readable || alice.Resolution != "readable_row" || alice.DocumentID != privateDoc ||
			!reflect.DeepEqual(alice.ExpectedParent, wantAlice) || alice.ExpectedPin != nil {
			t.Fatalf("alice's evidence is %+v, want the same private holder %#v with no pin", alice, wantAlice)
		}

		version := 1
		key := "ACME-1"
		preMask := model.GraphNode{
			Kind:          graphstore.KindRisk,
			ID:            riskID,
			IssueKey:      &key,
			Project:       "ACME",
			Ref:           "dispatch://risk/66666666-6666-4666-8666-666666666601",
			Text:          "Keep unrelated source fields.",
			State:         graphstore.StateLive,
			Visibility:    graphstore.VisibilityProject,
			Parent:        &model.NodeParent{Kind: BlockNodeKind, ID: endpoint, Ref: "dispatch://PRIV-1/artifact/secret-md#b-b1"},
			ParentVersion: &version,
		}
		// Empty taken map ensures only the new risk-evidence erase branch can clear Parent/ParentVersion.
		masked := applyRiskBlockParentMask(t, who, query, preMask, nil, map[[2]string]bool{}, evidence)
		if masked.Parent != nil || masked.ParentVersion != nil {
			t.Errorf("risk erase branch left parent %#v version %v, want both nil", masked.Parent, masked.ParentVersion)
		}
		if masked.IssueKey == nil || *masked.IssueKey != key {
			t.Errorf("risk erase branch altered unrelated issue key to %v, want %q", masked.IssueKey, key)
		}
		want := preMask
		want.Parent, want.ParentVersion = nil, nil
		if !reflect.DeepEqual(masked, want) {
			t.Errorf("risk erase branch changed fields outside parent/version: got %#v, want %#v", masked, want)
		}
	})

	t.Run("non-risk source at same endpoint stays governed by generic taken mask", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		s := beginReferencedBySeed(t, database)
		createReferenceProject(t, s.tx, "ACME")
		for _, key := range []string{"ACME-1", "ACME-64", "ACME-65"} {
			s.issue(key, nil, s.at(0))
		}
		left := s.indexedDocumentWithID("ffffffff-ffff-4fff-bfff-fffffffff701", "ACME-64", "left-md", 1, "A moved note.\n")
		s.moveDocument(left, "ACME-65")
		const riskID = "66666666-6666-4666-8666-666666666602"
		const lensID = "66666666-6666-4666-8666-666666666603"
		const endpoint = "ACME-64/left-md#b1"
		s.placedRisk(riskID, endpoint, "ACME-1", 10)
		s.storeNode(graphstore.KindLens, lensID, "ACME", s.at(11))
		s.storeTuple(graphstore.KindLens, lensID, graphstore.TuplePartOf, BlockNodeKind, endpoint, s.at(11))
		s.mention(graphstore.KindLens, lensID, "ACME-1", s.at(11))
		s.commit()

		who := referencedByBob.actor()
		query := referencedByQueryFor("ACME-1", ReferencedByHeader, referencedByBob)
		evidence := readRiskBlockParentEvidence(ctx, t, database.Pool, who, query.Viewer, []string{riskID, lensID})
		// Evidence for another source at this endpoint must not authorize a lens.
		if _, found := evidence[lensID]; found {
			t.Fatal("risk evidence query admitted a non-risk source")
		}
		evidence[lensID] = evidence[riskID]
		if got := evidence[riskID]; !got.Readable || got.Resolution != "readable_row" ||
			got.ExpectedParent == nil || got.ExpectedParent.ID != endpoint || got.ExpectedParent.Ref != "dispatch://ACME-65/artifact/left-md#b-b1" {
			t.Fatalf("risk evidence is %+v, want readable moved ACME-65 holder", got)
		}
		taken := map[[2]string]bool{{BlockNodeKind, endpoint}: true}
		parent := &model.NodeParent{Kind: BlockNodeKind, ID: endpoint, Ref: "dispatch://ACME-65/artifact/left-md#b-b1"}
		riskMasked := applyRiskBlockParentMask(t, who, query, model.GraphNode{Kind: graphstore.KindRisk, ID: riskID, Parent: parent}, nil, taken, evidence)
		if !reflect.DeepEqual(riskMasked.Parent, parent) {
			t.Errorf("risk parent is %#v, want %#v", riskMasked.Parent, parent)
		}
		lensPre := model.GraphNode{Kind: graphstore.KindLens, ID: lensID, Parent: parent}
		lensMasked := applyRiskBlockParentMask(t, who, query, lensPre, nil, taken, evidence)
		if lensMasked.Parent != nil || lensMasked.ParentVersion != nil {
			t.Errorf("non-risk lens at same endpoint kept parent %#v version %v, want generic taken mask erasure", lensMasked.Parent, lensMasked.ParentVersion)
		}
		directBlock := model.GraphNode{Kind: BlockNodeKind, ID: riskID, Parent: parent}
		directMasked := applyRiskBlockParentMask(t, who, query, directBlock, nil, taken, evidence)
		if directMasked.Parent != nil || directMasked.ParentVersion != nil {
			t.Errorf("generic direct block kept parent %#v version %v, want generic taken mask erasure", directMasked.Parent, directMasked.ParentVersion)
		}
	})

	t.Run("historical pin rejects wrong named document, wrong version and other source history", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		s := beginReferencedBySeed(t, database)
		createReferenceProject(t, s.tx, "ACME")
		for _, key := range []string{"ACME-1", "ACME-91", "ACME-92"} {
			s.issue(key, nil, s.at(0))
		}
		named, _ := s.indexedDocument("ACME-91", "pinned-md", s.at(1), "First.\n")
		s.indexedBlockLinks(named, 2, s.at(2), "Second.\n")
		s.indexedBlockLinks(named, 3, s.at(3))
		other, _ := s.indexedDocument("ACME-92", "other-md", s.at(4), "Other first.\n")
		s.indexedBlockLinks(other, 2, s.at(5), "Other second.\n")
		s.indexedBlockLinks(other, 3, s.at(6))
		s.indexedDocument("ACME-92", "live-md", s.at(7), "A different document holds a live b1.\n")
		const (
			riskNamed = "66666666-6666-4666-8666-666666666604"
			riskWrong = "66666666-6666-4666-8666-666666666605"
		)
		s.placedRisk(riskNamed, "ACME-91/pinned-md#b1", "ACME-1", 10)
		s.placedRisk(riskWrong, "ACME-92/missing-md#b1", "ACME-1", 11)
		s.commit()

		who := referencedByBob.actor()
		query := referencedByQueryFor("ACME-1", ReferencedByHeader, referencedByBob)
		evidence := readRiskBlockParentEvidence(ctx, t, database.Pool, who, query.Viewer, []string{riskNamed, riskWrong})
		gotNamed := evidence[riskNamed]
		if !gotNamed.Readable || gotNamed.Resolution != "historical_pin" ||
			gotNamed.DocumentID != named || gotNamed.DocumentRefKey != "ACME-91/pinned-md" ||
			gotNamed.ExpectedParent == nil || gotNamed.ExpectedParent.ID != "ACME-91/pinned-md#b1" ||
			gotNamed.ExpectedParent.Ref != "dispatch://ACME-91/artifact/pinned-md#b-b1@v2" ||
			gotNamed.ExpectedPin == nil || *gotNamed.ExpectedPin != 2 {
			t.Fatalf("named history evidence is %+v, want ACME-91/pinned-md@v2", gotNamed)
		}
		if gotNamed.ExpectedParent.Ref == "dispatch://ACME-91/artifact/pinned-md#b-b1@v1" || *gotNamed.ExpectedPin == 1 {
			t.Fatalf("history selected wrong predecessor v1 instead of v2")
		}
		if gotNamed.DocumentID == other || gotNamed.ExpectedParent.Ref == "dispatch://ACME-92/artifact/other-md#b-b1@v2" {
			t.Fatalf("history selected wrong document %s", gotNamed.DocumentID)
		}
		version2, version1 := 2, 1
		correct := model.GraphNode{Kind: graphstore.KindRisk, ID: riskNamed,
			Parent:        &model.NodeParent{Kind: BlockNodeKind, ID: "ACME-91/pinned-md#b1", Ref: "dispatch://ACME-91/artifact/pinned-md#b-b1@v2"},
			ParentVersion: &version2}
		if !riskEvidenceMatchesNode(gotNamed, correct) {
			t.Fatal("independent history assertion rejected the literal named document at v2")
		}
		wrongDocument := correct
		wrongDocument.Parent = &model.NodeParent{Kind: BlockNodeKind, ID: "ACME-91/pinned-md#b1", Ref: "dispatch://ACME-92/artifact/other-md#b-b1@v2"}
		if riskEvidenceMatchesNode(gotNamed, wrongDocument) {
			t.Error("independent history assertion accepted the wrong historical document")
		}
		wrongVersion := correct
		wrongVersion.Parent = &model.NodeParent{Kind: BlockNodeKind, ID: "ACME-91/pinned-md#b1", Ref: "dispatch://ACME-91/artifact/pinned-md#b-b1@v1"}
		wrongVersion.ParentVersion = &version1
		if riskEvidenceMatchesNode(gotNamed, wrongVersion) {
			t.Error("independent history assertion accepted the wrong historical version")
		}
		wrongPin := correct
		wrongPin.ParentVersion = &version1
		if riskEvidenceMatchesNode(gotNamed, wrongPin) {
			t.Error("independent history assertion accepted a wrong version with the correct reference")
		}
		wrongRef := correct
		wrongRef.Parent = wrongVersion.Parent
		if riskEvidenceMatchesNode(gotNamed, wrongRef) {
			t.Error("independent history assertion accepted a wrong versioned reference with the correct version")
		}
		wrongSource := correct
		wrongSource.ID = riskWrong
		if riskEvidenceMatchesNode(gotNamed, wrongSource) {
			t.Error("independent history assertion accepted another source's evidence")
		}
		gotWrong := evidence[riskWrong]
		if gotWrong.Readable || gotWrong.Resolution != "erased" || gotWrong.ExpectedParent != nil || gotWrong.ExpectedPin != nil {
			t.Fatalf("missing named document evidence is %+v, want erased despite other removed b1 history", gotWrong)
		}
		maskEvidence := map[string]riskBlockParentEvidence{riskNamed: gotNamed, riskWrong: gotNamed}
		for _, test := range []struct {
			name      string
			node      model.GraphNode
			wantError bool
		}{
			{"correct historical parent", correct, false},
			{"wrong historical document", wrongDocument, true},
			{"wrong historical version", wrongVersion, true},
			{"wrong pin with correct reference", wrongPin, true},
			{"wrong reference with correct pin", wrongRef, true},
			{"another source's evidence", wrongSource, true},
		} {
			t.Run("mask reports "+test.name, func(t *testing.T) {
				reports := &riskBlockParentReportCapture{T: t}
				masked := applyRiskBlockParentMask(reports, who, query, test.node, nil, nil, maskEvidence)
				if !reflect.DeepEqual(masked, test.node) {
					t.Errorf("mask changed the reported node: got %#v, want complete input %#v", masked, test.node)
				}
				wantErrors := 0
				if test.wantError {
					wantErrors = 1
				}
				if len(reports.errors) != wantErrors || len(reports.fatals) != 0 {
					t.Fatalf("mask reports errors %q and fatals %q, want %d discrepancy errors and no fatal", reports.errors, reports.fatals, wantErrors)
				}
				if test.wantError && (!strings.Contains(reports.errors[0], "disagrees with independent fixture evidence") ||
					!strings.Contains(reports.errors[0], test.node.ID)) {
					t.Errorf("mask reported %q, want the source's independent-evidence discrepancy", reports.errors[0])
				}
				if len(reports.logs) != 1 || !strings.HasPrefix(reports.logs[0], "risk R3 decision: ") {
					t.Errorf("mask decision logs are %q, want one complete decision entry", reports.logs)
				}
			})
		}
	})

	t.Run("retained decision gate reports unapproved changes after logging", func(t *testing.T) {
		t.Parallel()
		who := referencedByBob.actor()
		query := referencedByQueryFor("ACME-1", ReferencedByHeader, referencedByBob)
		const sourceID = "66666666-6666-4666-8666-666666666607"
		const endpoint = "ACME-65/left-md#b1"
		preMask := model.GraphNode{
			Kind: graphstore.KindRisk, ID: sourceID, Project: "ACME",
			Ref:  "dispatch://risk/66666666-6666-4666-8666-666666666607",
			Text: "Keep the complete source.", State: graphstore.StateLive, Visibility: graphstore.VisibilityProject,
			Parent: &model.NodeParent{Kind: BlockNodeKind, ID: endpoint, Ref: "dispatch://ACME-65/artifact/left-md#b-b1"},
		}
		evidence := map[string]riskBlockParentEvidence{sourceID: {
			SourceKind: graphstore.KindRisk, SourceID: sourceID, Endpoint: endpoint,
			Readable: true, Resolution: "readable_row",
			ExpectedParent: &model.NodeParent{Kind: BlockNodeKind, ID: endpoint, Ref: "dispatch://ACME-65/artifact/left-md#b-b1"},
		}}
		for _, test := range []struct {
			name    string
			changed bool
		}{{"unchanged", false}, {"unapproved change", true}} {
			t.Run(test.name, func(t *testing.T) {
				reports := &riskBlockParentReportCapture{T: t, name: "TestRiskBlockParentMaskRetainedGate/" + test.name}
				taken := map[[2]string]bool{}
				if test.changed {
					taken[[2]string{BlockNodeKind, endpoint}] = true
				}
				stopped, returned := false, false
				var masked model.GraphNode
				func() {
					defer func() {
						if failure := recover(); failure != nil {
							if _, captured := failure.(riskBlockParentCapturedFatal); !captured {
								panic(failure)
							}
							stopped = true
						}
					}()
					masked = applyRiskBlockParentMask(reports, who, query, preMask, nil, taken, evidence)
					returned = true
				}()
				wantFatals := 0
				if test.changed {
					wantFatals = 1
				}
				if stopped != test.changed || returned == test.changed ||
					len(reports.errors) != 0 || len(reports.fatals) != wantFatals {
					t.Fatalf("gate stopped %t, returned %t, errors %q, fatals %q; want changed %t with %d fatal",
						stopped, returned, reports.errors, reports.fatals, test.changed, wantFatals)
				}
				if test.changed && !strings.Contains(reports.fatals[0], "unapproved risk mask decision change") {
					t.Errorf("gate fatal is %q, want unapproved-change rejection", reports.fatals[0])
				}
				if returned && !reflect.DeepEqual(masked, preMask) {
					t.Errorf("unchanged gate altered the complete node: got %#v, want %#v", masked, preMask)
				}
				if len(reports.logs) != 1 || !strings.HasPrefix(reports.logs[0], "risk R3 decision: ") {
					t.Fatalf("gate logs are %q, want one decision entry before any rejection", reports.logs)
				}
				var decision struct {
					Test          string            `json:"test"`
					SourceKind    string            `json:"source_kind"`
					SourceID      string            `json:"source_id"`
					PreMaskParent *model.NodeParent `json:"pre_mask_parent"`
					OldParent     *model.NodeParent `json:"old_parent"`
					NewParent     *model.NodeParent `json:"new_parent"`
					OldErased     bool              `json:"old_erased"`
					NewErased     bool              `json:"new_erased"`
					Changed       bool              `json:"changed"`
				}
				if err := json.Unmarshal([]byte(strings.TrimPrefix(reports.logs[0], "risk R3 decision: ")), &decision); err != nil {
					t.Fatalf("decode captured gate decision: %v", err)
				}
				if decision.Test != reports.name || decision.SourceKind != graphstore.KindRisk || decision.SourceID != sourceID ||
					!reflect.DeepEqual(decision.PreMaskParent, preMask.Parent) || !reflect.DeepEqual(decision.NewParent, preMask.Parent) ||
					decision.OldErased != test.changed || decision.NewErased || decision.Changed != test.changed {
					t.Errorf("gate decision is %+v, want the literal source and old/new erasure change %t", decision, test.changed)
				}
				if test.changed {
					if decision.OldParent != nil {
						t.Errorf("changed gate logged old parent %#v, want nil", decision.OldParent)
					}
				} else if !reflect.DeepEqual(decision.OldParent, preMask.Parent) {
					t.Errorf("unchanged gate logged old parent %#v, want %#v", decision.OldParent, preMask.Parent)
				}
			})
		}
	})

	t.Run("endpoint author reservation stays enforced independently of current projection", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		s := beginReferencedBySeed(t, database)
		createReferenceProject(t, s.tx, "ACME")
		for _, key := range []string{"ACME-1", "ACME-101"} {
			s.issue(key, nil, s.at(0))
		}
		doc, _ := s.indexedDocument("ACME-101", "kept-md", s.at(1), "Reserved.\n")
		endpoint := s.blockNode(doc, "b1")
		s.reserveBlock(doc, "b1")
		s.indexedBlockLinks(doc, 2, s.at(2), "Reserved changed.\n")
		s.indexedBlockLinks(doc, 3, s.at(3))
		const riskID = "66666666-6666-4666-8666-666666666606"
		s.placedRisk(riskID, endpoint, "ACME-1", 10)
		s.commit()

		bobEvidence := readRiskBlockParentEvidence(ctx, t, database.Pool, referencedByBob.actor(), referencedByBob.viewer, []string{riskID})
		if got := bobEvidence[riskID]; got.Readable || got.Reason != "endpoint_reserved" || got.ExpectedParent != nil || got.ExpectedPin != nil {
			t.Errorf("bob evidence for removed reserved block is %+v, want endpoint_reserved erased", got)
		}
		aliceEvidence := readRiskBlockParentEvidence(ctx, t, database.Pool, referencedByAlice.actor(), referencedByAlice.viewer, []string{riskID})
		if got := aliceEvidence[riskID]; !got.Readable || got.Resolution != "historical_pin" ||
			got.ExpectedParent == nil || got.ExpectedParent.Ref != "dispatch://ACME-101/artifact/kept-md#b-b1@v2" ||
			got.ExpectedPin == nil || *got.ExpectedPin != 2 {
			t.Errorf("alice evidence for removed reserved block is %+v, want historical_pin v2", got)
		}
		viewer := referencedByBob.viewer
		version := 2
		reservedPre := model.GraphNode{Kind: graphstore.KindRisk, ID: riskID,
			Parent:        &model.NodeParent{Kind: BlockNodeKind, ID: endpoint, Ref: "dispatch://ACME-101/artifact/kept-md#b-b1@v2"},
			ParentVersion: &version}
		masked := applyRiskBlockParentMask(t, referencedByBob.actor(), ReferencedByQuery{Viewer: viewer}, reservedPre, nil, nil, bobEvidence)
		if masked.Parent != nil || masked.ParentVersion != nil {
			t.Errorf("reserved historical endpoint kept parent %#v version %v", masked.Parent, masked.ParentVersion)
		}
	})

	t.Run("literal post-removal expectations for 5663 and 5691 match independent fixture evidence", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		s := beginReferencedBySeed(t, database)
		createReferenceProject(t, s.tx, "ACME")
		for _, key := range []string{"ACME-6", "ACME-64", "ACME-65", "ACME-9", "ACME-91", "ACME-92"} {
			s.issue(key, nil, s.at(0))
		}
		left := s.indexedDocumentWithID("ffffffff-ffff-4fff-bfff-ffffffffff64", "ACME-64", "left-md", 4, "A note that left.\n")
		s.moveDocument(left, "ACME-65")
		const risk5663 = "55555555-5555-4555-8555-555555555663"
		s.placedRisk(risk5663, "ACME-64/left-md#b1", "ACME-6", 12)

		removes, _ := s.indexedDocument("ACME-91", "pinned-md", s.at(31), "A note the document removes.\n")
		s.indexedBlockLinks(removes, 2, s.at(32), "A note the document removes, changed.\n")
		s.indexedBlockLinks(removes, 3, s.at(33))
		const risk5691 = "55555555-5555-4555-8555-555555555691"
		s.placedRisk(risk5691, "ACME-91/pinned-md#b1", "ACME-9", 34)
		s.commit()

		evidence := readRiskBlockParentEvidence(ctx, t, database.Pool, referencedByBob.actor(), referencedByBob.viewer, []string{risk5663, risk5691})
		e63 := evidence[risk5663]
		want63 := &model.NodeParent{Kind: BlockNodeKind, ID: "ACME-64/left-md#b1", Ref: "dispatch://ACME-65/artifact/left-md#b-b1"}
		if !e63.Readable || e63.Resolution != "readable_row" || !reflect.DeepEqual(e63.ExpectedParent, want63) || e63.ExpectedPin != nil {
			t.Errorf("5663 evidence is %+v, want %#v with nil version", e63, want63)
		}
		e91 := evidence[risk5691]
		want91 := &model.NodeParent{Kind: BlockNodeKind, ID: "ACME-91/pinned-md#b1", Ref: "dispatch://ACME-91/artifact/pinned-md#b-b1@v2"}
		if !e91.Readable || e91.Resolution != "historical_pin" || !reflect.DeepEqual(e91.ExpectedParent, want91) || e91.ExpectedPin == nil || *e91.ExpectedPin != 2 {
			t.Errorf("5691 evidence is %+v, want %#v at version 2", e91, want91)
		}
		got63, found63, err := Node(ctx, database.Pool, referencedByBob.actor(), graphstore.KindRisk, risk5663, true)
		if err != nil || !found63 || !reflect.DeepEqual(got63.Parent, want63) || got63.ParentVersion != nil || got63.IssueKey != nil {
			t.Errorf("5663 post-removal node is %#v (found %t, err %v), want parent %#v, no version, no key", got63, found63, err, want63)
		}
		got91, found91, err := Node(ctx, database.Pool, referencedByBob.actor(), graphstore.KindRisk, risk5691, true)
		if err != nil || !found91 || !reflect.DeepEqual(got91.Parent, want91) || got91.ParentVersion == nil || *got91.ParentVersion != 2 || got91.IssueKey == nil || *got91.IssueKey != "ACME-91" {
			t.Errorf("5691 post-removal node is %#v (found %t, err %v), want parent %#v, version 2, key ACME-91", got91, found91, err, want91)
		}
	})

	t.Run("a retired pin rests on an old block row its reader may read", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		s := beginReferencedBySeed(t, database)
		createReferenceProject(t, s.tx, "ACME")
		for _, key := range []string{"ACME-1", "ACME-31", "ACME-32", "ACME-41", "ACME-42"} {
			s.issue(key, nil, s.at(0))
		}
		retire := func(document string) {
			execFixture(t, s.tx, "version "+document+" twice", `
				insert into artifact_versions (artifact_id, number, authors) values ($1::uuid, 1, '[]'), ($1::uuid, 2, '[]')`, document)
			execFixture(t, s.tx, "retire "+document, `insert into artifact_retirements (artifact_id) values ($1::uuid)`, document)
		}
		moved, _ := s.indexedDocument("ACME-31", "pinned-md", s.at(1), "A note that moved.\n")
		s.moveDocument(moved, "ACME-32")
		s.indexedBlockLinks(moved, 2, s.at(2), "A note that moved, indexed again.\n")
		s.reserveDocument(moved)
		reused, _ := s.document("ACME-31", "pinned-md", s.at(3))
		retire(reused)
		rehomed, _ := s.indexedDocument("ACME-41", "pinned-md", s.at(4), "A retired note that moved.\n")
		s.moveDocument(rehomed, "ACME-42")
		s.indexedBlockLinks(rehomed, 2, s.at(5), "A retired note that moved, indexed again.\n")
		retire(rehomed)
		const riskReused, riskRehomed = "66666666-6666-4666-8666-666666666608", "66666666-6666-4666-8666-666666666609"
		s.placedRisk(riskReused, "ACME-31/pinned-md#b1", "ACME-1", 10)
		s.placedRisk(riskRehomed, "ACME-42/pinned-md#b1", "ACME-1", 11)
		s.commit()

		read := func(reader referencedByReader) map[string]riskBlockParentEvidence {
			t.Helper()
			return readRiskBlockParentEvidence(ctx, t, database.Pool, reader.actor(), reader.viewer, []string{riskReused, riskRehomed})
		}
		alice, bob := read(referencedByAlice), read(referencedByBob)
		want := &model.NodeParent{Kind: BlockNodeKind, ID: "ACME-31/pinned-md#b1", Ref: "dispatch://ACME-31/artifact/pinned-md#b-b1@v2"}
		if got := alice[riskReused]; got.Resolution != "retired_pin" || got.DocumentID != reused || !reflect.DeepEqual(got.ExpectedParent, want) ||
			got.ExpectedPin == nil || *got.ExpectedPin != 2 {
			t.Errorf("alice's evidence at the reused address is %+v, want %#v at version 2", got, want)
		}
		if got := bob[riskReused]; got.Resolution != "erased" || got.ExpectedParent != nil || got.ExpectedPin != nil {
			t.Errorf("bob's evidence at the reused address is %+v, want no parent and no version", got)
		}
		for reader, evidence := range map[string]riskBlockParentEvidence{"alice": alice[riskRehomed], "bob": bob[riskRehomed]} {
			if evidence.ExpectedPin != nil {
				t.Errorf("%s's evidence at the retired document's new address is %+v, want no version", reader, evidence)
			}
		}
	})
}
