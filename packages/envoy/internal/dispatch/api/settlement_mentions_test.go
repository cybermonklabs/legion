package api

import (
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

// With the create's index deferral on, the mention feeds read a created spec's mentions once its
// settlement stamps them with its own event (Verification v19, c-index-after-commit part (2a)).
func TestTheMentionFeedsReadACreatedSpecsMentionsAfterTheSettlement(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, clock: clocktest.Held(), createIndexDeferral: true})
	createReferenceAPIProject(t, handler, "DEBT")
	target := createReferenceAPIIssue(t, handler, "DEBT")
	targetRef := "dispatch://" + target.Key
	spec := createSpecForIndex(t, handler, "A spec owing an index", "See "+targetRef+".\n")
	created := eventHead(t, database)
	later := createReferenceAPIComment(t, handler, target.Key, "A later mention of "+targetRef+".\n")
	feeds := mentionFeeds(t, handler, targetRef, later.ID, created)
	for _, feed := range feeds {
		if edges := feed.read(0); len(edges) != 1 || !blockOf(edges[0].Node, "comment", later.ID) {
			t.Fatalf("%s during the lag = %+v; want only the later comment's mention", feed.path, edges)
		}
	}

	runCreatedSpecIndexPass(t, deps.Docs.(*docs.Service))
	stamp := requireIndexSettlementStream(t, database, spec.PrimaryArtifactID, &spec.Key, nil)
	requireNewBlockMentions(t, feeds, "dispatch://"+spec.Key+"/spec", stamp)
}

// A deferred version's first index stamps its new block mentions with its own event: an upload
// past the inline bound, and an edit that supersedes a spec whose create, the create's index
// deferral on, left version 1 unindexed.
func TestDeferredEditsPublishTheirNewBlockMentionsOnTheVersionStream(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, clock: clocktest.Held(), createIndexDeferral: true})
	createReferenceAPIProject(t, handler, "DEBT")
	issue := createReferenceAPIIssue(t, handler, "DEBT")
	service := deps.Docs.(*docs.Service)

	for _, row := range []struct {
		name, owner     string
		issueKey        *string
		supersedeCreate bool
	}{
		{name: "issue document", owner: "/api/v1/issues/" + issue.Key, issueKey: &issue.Key},
		{name: "project document", owner: "/api/v1/projects/DEBT"},
		{name: "edit supersedes an unindexed spec", supersedeCreate: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			target := createSpecForIndex(t, handler, "Mention target for a "+row.name, "")
			targetRef := "dispatch://" + target.Key
			large := deferralList(itemsOverTheBlockBound, targetRef)
			var artifactID, documentRef string
			var version model.Version
			if row.supersedeCreate {
				created := createSpecForIndex(t, handler, "An unindexed spec with a deferred edit", "Initial text.\n")
				row.issueKey, artifactID = &created.Key, created.PrimaryArtifactID
				documentRef = "dispatch://" + created.Key + "/spec"
				if blockIndexVersion(t, database, artifactID) != nil {
					t.Fatal("create did not defer version 1")
				}
				edited := uploadDocument(t, handler, "/api/v1/issues/"+created.Key, "spec.md", large)
				version = edited.Version
				if edited.Artifact.ID != artifactID {
					t.Fatalf("upload wrote a new document %s, want the primary spec %s", edited.Artifact.ID, artifactID)
				}
			} else {
				original := uploadDocument(t, handler, row.owner, "heavy.md", "Start with a short document.\n")
				requireIndexedAt(t, database, original.Artifact.ID, 1)
				edited := uploadDocument(t, handler, row.owner, "heavy.md", large)
				artifactID, version = edited.Artifact.ID, edited.Version
				if artifactID != original.Artifact.ID {
					t.Fatalf("edit wrote a new document %s, want %s", artifactID, original.Artifact.ID)
				}
				documentRef = refs.ArtifactRef(row.issueKey, "DEBT", nil, edited.Artifact.Slug, "doc", false)
			}
			if version.Number != 2 || blockIndexVersion(t, database, artifactID) != nil {
				t.Fatalf("write = %s version %d; want deferred version 2", artifactID, version.Number)
			}
			var versionEvent int64
			var issueKey, eventArtifact *string
			if err := database.Pool.QueryRow(t.Context(), `
				select id, issue_key, artifact_id::text from events
				where type = 'artifact.version' and payload->>'artifact_id' = $1 and payload->'version'->>'number' = '2'
			`, artifactID).Scan(&versionEvent, &issueKey, &eventArtifact); err != nil {
				t.Fatalf("read the version event: %v", err)
			}
			if row.issueKey == nil && (issueKey != nil || eventArtifact == nil || *eventArtifact != artifactID) ||
				row.issueKey != nil && (issueKey == nil || *issueKey != *row.issueKey || eventArtifact != nil) {
				t.Fatalf("version event has issue %v and artifact %v; want %s's stream", issueKey, eventArtifact, row.name)
			}
			later := createReferenceAPIComment(t, handler, target.Key, "Later: see "+targetRef+".")
			feeds := mentionFeeds(t, handler, targetRef, later.ID, versionEvent)

			runCreatedSpecIndexPass(t, service)
			requireIndexedAt(t, database, artifactID, 2)
			stamp := requireIndexSettlementStream(t, database, artifactID, issueKey, eventArtifact)
			requireNewBlockMentions(t, feeds, documentRef, stamp)
			if row.supersedeCreate && countRows(t, database, `
				select count(*) from document_indexed_versions where artifact_id = $1 and version = 1
			`, artifactID) != 0 {
				t.Fatal("the settlement indexed the superseded version 1")
			}
			if n := countRows(t, database, `
				select count(*) from block_refs b join graph_tuples g
				  on g.from_kind = 'block' and g.from_id = b.from_node and g.kind = b.kind and g.to_kind = b.to_kind and g.to_id = b.to_id
				where b.artifact_id = $1 and b.to_id = $2 and b.source_seq = $3
				  and g.asserted and g.legacy_source_seq = $3 and g.source_event = $4
			`, artifactID, target.Key, stamp, versionEvent); n != 1 {
				t.Fatalf("found %d block mentions stamped %d and caused by %d, want one", n, stamp, versionEvent)
			}
		})
	}
}

// With the create's index deferral on, a rebuild of a created spec's settled index keeps the
// settlement's event and stamp, and appends no second one.
func TestRebuildingAnIndexedVersionAppendsNoReferencesIndexedEvent(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, createIndexDeferral: true})
	createReferenceAPIProject(t, handler, "DEBT")
	target := createReferenceAPIIssue(t, handler, "DEBT")
	spec := createSpecForIndex(t, handler, "Rebuild this index", "See dispatch://"+target.Key+".\n")
	service := deps.Docs.(*docs.Service)
	runCreatedSpecIndexPass(t, service)
	requireIndexedAt(t, database, spec.PrimaryArtifactID, 1)
	stamp := requireIndexSettlementStream(t, database, spec.PrimaryArtifactID, &spec.Key, nil)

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

func requireNewBlockMentions(t *testing.T, feeds []mentionFeed, document string, stamp int64) {
	t.Helper()
	for _, feed := range feeds {
		edges := feed.read(feed.cursor)
		if len(edges) != 1 || edges[0].Kind != "mentions" || edges[0].Node.Kind != "block" || edges[0].Node.Document != document ||
			edges[0].SourceSeq == nil || *edges[0].SourceSeq != stamp || stamp <= feed.cursor {
			t.Errorf("%s after cursor %d = %+v; want one block mention from %s stamped with settlement event %d", feed.path, feed.cursor, edges, document, stamp)
		}
	}
}
