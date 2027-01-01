//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func requireObjectNode(t *testing.T, database *store.Store, kind, id, supertag, project string, parties []string, event int64) {
	t.Helper()
	ctx := context.Background()
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, kind, id)
	if err != nil || !held {
		t.Fatalf("the store holds no node %s/%s (held %t, err %v)", kind, id, held, err)
	}
	if node.Supertag != supertag || node.State != graphstore.StateLive || node.Visibility != graphstore.VisibilityProject ||
		node.Project != project || !slices.Equal(node.Parties, parties) || node.SourceEvent != event {
		t.Errorf("node %s/%s is %+v, want supertag %s, live, project-visible, project %q, parties %v, caused by event %d",
			kind, id, node, supertag, project, parties, event)
	}
	wantParties, err := graphstore.PartiesValue(parties)
	if err != nil {
		t.Fatalf("join the parties %v: %v", parties, err)
	}
	stated := map[string]string{
		"visibility": graphstore.VisibilityProject, "state": graphstore.StateLive,
		"project": project, "parties": wantParties,
	}
	for attribute, value := range stated {
		history, err := graphstore.History(ctx, database.Pool, kind, id, attribute)
		if err != nil {
			t.Fatalf("read the %s of %s/%s: %v", attribute, kind, id, err)
		}
		if value == "" {
			if len(history) != 0 {
				t.Errorf("node %s/%s states %s %+v, want nothing: it carries none", kind, id, attribute, history)
			}
			continue
		}
		if len(history) != 1 || history[0].ToID != value || history[0].SourceEvent != event {
			t.Errorf("node %s/%s states %s %+v, want %q once, caused by event %d", kind, id, attribute, history, value, event)
		}
	}
}

func eventOf(t *testing.T, database *store.Store, eventType, ownerColumn, owner string) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(), `
		select id from events where type = $1 and `+ownerColumn+` = $2 order by id desc limit 1
	`, eventType, owner).Scan(&id); err != nil {
		t.Fatalf("read the %s event of %s: %v", eventType, owner, err)
	}
	return id
}

func TestAnIssueCreateStoresItsNodeBeforeItsRow(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "NODE", "An issue that names its project", "The spec.\n")
	created := eventOf(t, database, "issue.created", "issue_key", issue.Key)
	requireObjectNode(t, database, graphstore.KindIssue, issue.Key, graphstore.SupertagIssue, "NODE", nil, created)
	requireObjectNode(t, database, graphstore.KindArtifact, issue.Key+"/spec", graphstore.SupertagDocument, "NODE", nil, created)
}

func TestEveryUploadStoresItsDocumentsNode(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "UPL", "Uploads name their project", "The spec.\n")

	refKeyOf := func(artifactID string) string {
		var refKey string
		if err := database.Pool.QueryRow(context.Background(),
			`select ref_key from artifacts where id = $1::uuid`, artifactID).Scan(&refKey); err != nil {
			t.Fatalf("read the ref_key of %s: %v", artifactID, err)
		}
		return refKey
	}
	createdEvent := func(artifactID string) int64 {
		var id int64
		if err := database.Pool.QueryRow(context.Background(), `
			select id from events where type = 'artifact.created' and payload->'artifact'->>'id' = $1
		`, artifactID).Scan(&id); err != nil {
			t.Fatalf("read the artifact.created event of %s: %v", artifactID, err)
		}
		return id
	}

	document := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "notes.md", "content": "# Notes\n\nThe plan stands.\n",
	}, "alice")
	if document.Code != http.StatusCreated {
		t.Fatalf("upload an issue document: status=%d body=%s", document.Code, document.Body.String())
	}
	issueDocument := apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, document).Artifact
	requireObjectNode(t, database, graphstore.KindArtifact, refKeyOf(issueDocument.ID), graphstore.SupertagDocument,
		"UPL", nil, createdEvent(issueDocument.ID))

	file := apitest.MultipartRequest(t, handler, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]string{"name": "shot.png"},
		"shot.png", "image/png", apitest.PngBytes("pixels"), "alice")
	if file.Code != http.StatusCreated {
		t.Fatalf("upload an issue file: status=%d body=%s", file.Code, file.Body.String())
	}
	issueFile := apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, file).Artifact
	requireObjectNode(t, database, graphstore.KindArtifact, refKeyOf(issueFile.ID), graphstore.SupertagDocument,
		"UPL", nil, createdEvent(issueFile.ID))

	runbook := testserver.CreateProjectDocument(t, handler, "UPL", "Runbook.md", "# Runbook\n")
	requireObjectNode(t, database, graphstore.KindArtifact, refKeyOf(runbook.ID), graphstore.SupertagDocument,
		"UPL", nil, createdEvent(runbook.ID))

	const session = "01a1e0fe-90a3-76fa-b47a-7d62f39b4521"
	for _, upload := range []struct{ name, contentType, content string }{
		{"photo.png", "image/png", string(apitest.PngBytes("conversation"))},
		{"trace.bin", "application/octet-stream", "\x00\x01 a trace sent in the conversation"},
	} {
		sent := apitest.MultipartRequest(t, handler, "/api/v2/agents/"+session+"/artifacts", map[string]string{"name": upload.name},
			upload.name, upload.contentType, []byte(upload.content), "alice")
		if sent.Code != http.StatusCreated {
			t.Fatalf("upload %s to a conversation: status=%d body=%s", upload.name, sent.Code, sent.Body.String())
		}
		conversationFile := apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, sent).Artifact
		requireObjectNode(t, database, graphstore.KindArtifact, refKeyOf(conversationFile.ID), graphstore.SupertagDocument,
			"", []string{graphstore.PartySession(session)}, graphstore.NoEvent)
	}
}

func TestABlockNodeCarriesItsDocumentsProject(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "BLK", "Blocks name their project", "First paragraph.\n\nSecond paragraph.\n")
	runbook := testserver.CreateProjectDocument(t, handler, "BLK", "Runbook.md", "# Runbook\n\nStep one.\n")

	revised := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "spec.md", "content": "First paragraph, revised.\n\nA third paragraph.\n",
		"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
	}, "alice")
	if revised.Code != http.StatusCreated {
		t.Fatalf("upload a revised spec: status=%d body=%s", revised.Code, revised.Body.String())
	}

	for _, document := range []struct{ name, artifactID string }{
		{"the issue's spec", issue.PrimaryArtifactID},
		{"the project's runbook", runbook.ID},
	} {
		blocks := blockNodesOfDocument(t, database, document.artifactID)
		if len(blocks) == 0 {
			t.Fatalf("%s has no block node, so its blocks prove nothing", document.name)
		}
		for _, block := range blocks {
			if block.Project != "BLK" || block.Parties != nil {
				t.Errorf("block %s of %s carries project %q and parties %v, want BLK and none",
					block.ID, document.name, block.Project, block.Parties)
			}
		}
	}
	states := map[string]int{}
	for _, block := range blockNodesOfDocument(t, database, issue.PrimaryArtifactID) {
		states[block.State]++
	}
	if states[graphstore.StateGone] == 0 || states[graphstore.StateLive] < 2 {
		t.Fatalf("the revised spec's blocks are %v, want a gone block and at least two live ones: the revision proves nothing", states)
	}
}

func blockNodesOfDocument(t *testing.T, database *store.Store, artifactID string) []graphstore.Node {
	t.Helper()
	ctx := context.Background()
	var refKey string
	if err := database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1::uuid`, artifactID).Scan(&refKey); err != nil {
		t.Fatalf("read the ref_key of %s: %v", artifactID, err)
	}
	nodes, err := graphstore.NodesOfKind[graphstore.NoAttributes](ctx, database.Pool, "block")
	if err != nil {
		t.Fatalf("read the block nodes: %v", err)
	}
	var held []graphstore.Node
	for _, node := range nodes {
		if strings.HasPrefix(node.ID, refKey+"#") {
			held = append(held, node)
		}
	}
	return held
}
