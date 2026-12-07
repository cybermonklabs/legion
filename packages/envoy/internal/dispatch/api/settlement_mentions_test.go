package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Part (2) of c-index-after-commit (Verification v22): the reconciliation that pays the owed index
// of a version of more than 2,000 blocks - an issue's spec created past the bound, and a project
// document uploaded past it - appends one artifact.references_indexed on the version's own stream,
// the issue's for the spec and the document's own for the project document, whose
// references_changed names the target the new block mention points at, and stamps that version's
// new block_refs row, and the tuple it projects, with the event's id, while the tuple's graph
// cause stays the version's own event. A reader of GET /api/v1/references?since= and one of GET
// /api/v2/references?after= whose cursors passed the version's own event before the payment (a
// later comment's mention moved them past it) read the block mention on their next read. The
// version's references in refs are its write's own, stamped with its own event, which both readers
// read before their cursors passed it.
func TestALateIndexStampsItsNewMentionsWithAnEventOnTheVersionsStream(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, clock: clocktest.Held()})
	createReferenceAPIProject(t, handler, "DEBT")
	service := deps.Docs.(*docs.Service)

	for _, row := range []struct {
		name    string
		project bool
	}{
		{name: "an issue's spec created past the bound"},
		{name: "a project document uploaded past the bound", project: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			target := createSpecForIndex(t, handler, "Mention target: "+row.name, "")
			targetRef := "dispatch://" + target.Key
			large := deferralList(itemsOverTheBlockBound, targetRef)
			var artifactID, documentRef string
			var number int
			var issueKey, streamArtifact *string
			var versionEvent int64
			if row.project {
				original := uploadDocument(t, handler, "/api/v1/projects/DEBT", "heavy.md", "Start with a short document.\n")
				requireIndexedAt(t, database, original.Artifact.ID, 1)
				edited := uploadDocument(t, handler, "/api/v1/projects/DEBT", "heavy.md", large)
				if edited.Artifact.ID != original.Artifact.ID || edited.Version.Number != 2 {
					t.Fatalf("the upload wrote %s version %d, want %s version 2", edited.Artifact.ID, edited.Version.Number, original.Artifact.ID)
				}
				artifactID, number, streamArtifact = edited.Artifact.ID, 2, &edited.Artifact.ID
				documentRef = refs.ArtifactRef(nil, "DEBT", nil, edited.Artifact.Slug, "doc", false)
			} else {
				spec := createSpecForIndex(t, handler, "A spec past the bound", large)
				artifactID, number, issueKey = spec.PrimaryArtifactID, 1, &spec.Key
				documentRef = "dispatch://" + spec.Key + "/spec"
			}
			if blockIndexVersion(t, database, artifactID) != nil {
				t.Fatalf("the write left %s's blocks indexed, want version %d's block index owed", artifactID, number)
			}
			versionEvent = versionWrittenBy(t, database, artifactID, number).event
			if versionEvent == 0 {
				t.Fatalf("no event recorded version %d of %s", number, artifactID)
			}
			later := createReferenceAPIComment(t, handler, target.Key, "Later: see "+targetRef+".")
			feeds := mentionFeeds(t, handler, targetRef, later.ID, versionEvent)

			runCreatedSpecIndexPass(t, service)
			requireIndexedAt(t, database, artifactID, number)
			stamp := requireIndexSettlementStream(t, database, artifactID, issueKey, streamArtifact)
			if stamp <= versionEvent {
				t.Fatalf("the settlement event %d does not follow the version's own event %d", stamp, versionEvent)
			}
			requireNewBlockMentions(t, feeds, documentRef, stamp)
			if changed := settlementReferencesChanged(t, database, artifactID); !slices.ContainsFunc(changed, func(reference model.ChangedReference) bool {
				return reference.Kind == "issue" && reference.ID == target.Key
			}) {
				t.Errorf("the settlement event's references_changed = %+v, want the issue %s its new block mention points at", changed, target.Key)
			}
			if n := countRows(t, database, `
				select count(*) from block_refs b join graph_tuples g
				  on g.from_kind = 'block' and g.from_id = b.from_node and g.kind = b.kind and g.to_kind = b.to_kind and g.to_id = b.to_id
				where b.artifact_id = $1 and b.kind = 'mentions' and b.to_id = $2 and b.created_version = $3 and b.source_seq = $4
				  and g.asserted and g.legacy_source_seq = $4 and g.source_event = $5
			`, artifactID, target.Key, number, stamp, versionEvent); n != 1 {
				t.Errorf("found %d block mentions of %s new in version %d stamped with the settlement event %d and caused by the version's event %d, want one",
					n, target.Key, number, stamp, versionEvent)
			}
			if n := countRows(t, database, `
				select count(*) from refs where from_kind = 'artifact' and from_id = $1 and to_kind = 'issue' and to_id = $2
				  and source_seq = $3
			`, artifactID, target.Key, versionEvent); n != 1 {
				t.Errorf("the document's reference to %s has %d rows stamped with its version's own event %d, want its write's one", target.Key, n, versionEvent)
			}
		})
	}
}

// A rebuild of a version a late index already indexed re-indexes it: it keeps the settlement's
// event and the block mention's stamp, and appends no second artifact.references_indexed.
func TestRebuildingAnIndexedVersionAppendsNoReferencesIndexedEvent(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	createReferenceAPIProject(t, handler, "DEBT")
	target := createReferenceAPIIssue(t, handler, "DEBT")
	spec := createSpecForIndex(t, handler, "Rebuild this index", deferralList(itemsOverTheBlockBound, "dispatch://"+target.Key))
	service := deps.Docs.(*docs.Service)
	runCreatedSpecIndexPass(t, service)
	requireIndexedAt(t, database, spec.PrimaryArtifactID, 1)
	stamp := requireIndexSettlementStream(t, database, spec.PrimaryArtifactID, &spec.Key, nil)
	if edge := mentionOf(t, handler, "dispatch://"+target.Key); edge.SourceSeq == nil || *edge.SourceSeq != stamp {
		t.Fatalf("the late index's mention = %+v, want the settlement's stamp %d", edge, stamp)
	}

	if _, err := refs.RebuildAll(t.Context(), database.Pool, deps.Origins); err != nil {
		t.Fatalf("rebuild refs: %v", err)
	}
	if blockIndexVersion(t, database, spec.PrimaryArtifactID) != nil {
		t.Fatal("rebuild did not mark the already indexed version owed")
	}
	runCreatedSpecIndexPass(t, service)
	requireIndexedAt(t, database, spec.PrimaryArtifactID, 1)
	if got := requireIndexSettlementStream(t, database, spec.PrimaryArtifactID, &spec.Key, nil); got != stamp {
		t.Fatalf("rebuild replaced the settlement event %d with %d", stamp, got)
	}
	if edge := mentionOf(t, handler, "dispatch://"+target.Key); edge.SourceSeq == nil || *edge.SourceSeq != stamp {
		t.Fatalf("rebuilt mention = %+v, want its original stamp %d", edge, stamp)
	}
}

// requireIndexSettlementStream fails unless artifactID has exactly one
// artifact.references_indexed, on the stream issueKey and streamArtifact name (an issue's, or a
// document's own where no issue owns it), and answers its id.
func requireIndexSettlementStream(t *testing.T, database *store.Store, artifactID string, issueKey, streamArtifact *string) int64 {
	t.Helper()
	var id int64
	var onVersionStream bool
	if err := database.Pool.QueryRow(t.Context(), `
		select id, issue_key is not distinct from $3 and artifact_id is not distinct from $4::uuid and project_key is null
		from events where type = $1 and payload->>'artifact_id' = $2
	`, docs.ReferencesIndexedEvent, artifactID, issueKey, streamArtifact).Scan(&id, &onVersionStream); err != nil {
		t.Fatalf("read settlement event for %s: %v", artifactID, err)
	}
	if !onVersionStream {
		t.Fatalf("the settlement event %d did not use the version's stream", id)
	}
	if n := countRows(t, database, `select count(*) from events where type = $1 and payload->>'artifact_id' = $2`, docs.ReferencesIndexedEvent, artifactID); n != 1 {
		t.Fatalf("%s has %d settlement events, want one", artifactID, n)
	}
	return id
}

// settlementReferencesChanged is the references_changed of artifactID's one
// artifact.references_indexed.
func settlementReferencesChanged(t *testing.T, database *store.Store, artifactID string) []model.ChangedReference {
	t.Helper()
	var payload []byte
	if err := database.Pool.QueryRow(t.Context(), `
		select payload from events where type = $1 and payload->>'artifact_id' = $2
	`, docs.ReferencesIndexedEvent, artifactID).Scan(&payload); err != nil {
		t.Fatalf("read the settlement event of %s: %v", artifactID, err)
	}
	var changes model.ReferenceChangesPayload
	if err := json.Unmarshal(payload, &changes); err != nil {
		t.Fatalf("decode the settlement event of %s: %v", artifactID, err)
	}
	return changes.ReferencesChanged
}

type mentionFeed struct {
	path   string
	cursor int64
	read   func(int64) []model.GraphEdge
}

// mentionFeeds records the highest position each endpoint actually returns, not an event id
// read from the database. The later comment must be visible and must advance both cursors.
func mentionFeeds(t *testing.T, handler http.Handler, target, comment string, older int64) []mentionFeed {
	t.Helper()
	feeds := make([]mentionFeed, 0, 2)
	for _, version := range []struct{ path, param string }{
		{"/api/v1/references", "since"}, {"/api/v2/references", "after"},
	} {
		read := func(cursor int64) []model.GraphEdge {
			query := url.Values{"to": {target}, version.param: {strconv.FormatInt(cursor, 10)}}
			request := version.path + "?" + query.Encode()
			response := dispatchRequest(t, underTheSharedWait(t, request, handler), http.MethodGet, request, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s", request, response.Code, response.Body.String())
			}
			if version.param == "since" {
				return decodeBody[model.GraphReferences](t, response).Edges
			}
			return decodeBody[page[model.GraphEdge]](t, response).Items
		}
		var cursor int64
		edges := read(0)
		for _, edge := range edges {
			if edge.SourceSeq != nil {
				cursor = max(cursor, *edge.SourceSeq)
			}
		}
		if cursor <= older || !slices.ContainsFunc(edges, func(edge model.GraphEdge) bool {
			return blockOf(edge.Node, "comment", comment) && edge.SourceSeq != nil && *edge.SourceSeq == cursor
		}) {
			t.Fatalf("%s returned %+v; want the later comment's mention advancing the cursor past %d", version.path, edges, older)
		}
		feeds = append(feeds, mentionFeed{version.path, cursor, read})
	}
	return feeds
}

// requireNewBlockMentions fails unless each feed, read past its cursor, answers exactly one block
// mention from document, stamped with the settlement event stamp. It answers the edges each feed
// read, in feeds' order.
func requireNewBlockMentions(t *testing.T, feeds []mentionFeed, document string, stamp int64) [][]model.GraphEdge {
	t.Helper()
	read := make([][]model.GraphEdge, len(feeds))
	for position, feed := range feeds {
		edges := feed.read(feed.cursor)
		read[position] = edges
		if len(edges) != 1 || edges[0].Kind != "mentions" || edges[0].Node.Kind != "block" || edges[0].Node.Document != document ||
			edges[0].SourceSeq == nil || *edges[0].SourceSeq != stamp || stamp <= feed.cursor {
			t.Errorf("%s after cursor %d = %+v; want one block mention from %s stamped with settlement event %d", feed.path, feed.cursor, edges, document, stamp)
		}
	}
	return read
}
