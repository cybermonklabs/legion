//go:build testhooks

package graph_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type readCountingDocs struct {
	docs.API
	reads atomic.Int64
}

func (d *readCountingDocs) Text(ctx context.Context, artifactID string) (string, error) {
	d.reads.Add(1)
	return d.API.Text(ctx, artifactID)
}

func (d *readCountingDocs) TextWithToken(ctx context.Context, artifactID string) (string, string, error) {
	d.reads.Add(1)
	return d.API.TextWithToken(ctx, artifactID)
}

func (d *readCountingDocs) TextWithSchemaVersion(ctx context.Context, artifactID string) (versions.Stored, error) {
	d.reads.Add(1)
	return d.API.TextWithSchemaVersion(ctx, artifactID)
}

func (d *readCountingDocs) Blocks(ctx context.Context, artifactID string) ([]model.ArtifactBlock, error) {
	d.reads.Add(1)
	return d.API.Blocks(ctx, artifactID)
}

func (d *readCountingDocs) TextWithBlocks(ctx context.Context, artifactID string) (string, []model.ArtifactBlock, error) {
	d.reads.Add(1)
	return d.API.TextWithBlocks(ctx, artifactID)
}

func referenceExcerptHandler(t *testing.T) (http.Handler, *store.Store, *docs.Service, *readCountingDocs) {
	t.Helper()
	var service *docs.Service
	var counted *readCountingDocs
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		service = docs.New(docs.Deps{Store: database, Origins: apitest.TestOrigins, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })
		counted = &readCountingDocs{API: service}
		return counted
	})
	return handler, database, service, counted
}

func renderedMentionExcerpt(t *testing.T, service *docs.Service, artifactID, reference string) model.GraphExcerpt {
	t.Helper()
	markdown, blocks, err := service.TextWithBlocks(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("render %s: %v", artifactID, err)
	}
	offset := strings.Index(markdown, reference)
	if offset < 0 {
		t.Fatalf("%s does not hold %s:\n%s", artifactID, reference, markdown)
	}
	holder := -1
	for index, block := range blocks {
		if block.From <= offset && offset < block.To && (holder < 0 || block.To-block.From <= blocks[holder].To-blocks[holder].From) {
			holder = index
		}
	}
	if holder < 0 {
		t.Fatalf("no block of %s holds %s at %d: %#v", artifactID, reference, offset, blocks)
	}
	block := blocks[holder]
	return model.GraphExcerpt{BlockID: block.ID, Text: refs.BlockExcerpt(markdown[block.From:block.To], apitest.TestOrigins)}
}

func documentMention(t *testing.T, handler http.Handler, reference, artifactID, refKey string) model.GraphEdge {
	t.Helper()
	for _, edge := range apitest.GraphEdges(t, handler, url.Values{"to": {reference}, "kind": {"mentions"}}).Edges {
		if edge.Node.Kind == "artifact" && edge.Node.ID == artifactID || edge.Node.Kind == "block" && strings.HasPrefix(edge.Node.ID, refKey+"#") {
			return edge
		}
	}
	t.Fatalf("no mention of %s from %s", reference, artifactID)
	return model.GraphEdge{}
}

// If this test fails because it is brittle, delete it.
func TestReferencesServeTheStoredExcerptWithoutReadingTheDocument(t *testing.T) {
	t.Parallel()
	handler, _, service, counted := referenceExcerptHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	target := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	reference := "dispatch://" + target.Key
	design := testserver.CreateProjectDocument(t, handler, "OPS", "Design notes",
		"# Design\n\nIntroduction paragraph.\n\nThe plan lives in "+reference+" and nowhere else.\n")
	want := renderedMentionExcerpt(t, service, design.ID, reference)
	if want.BlockID == "" || want.Text != "The plan lives in "+reference+" and nowhere else." {
		t.Fatalf("rendered excerpt = %#v; want the paragraph holding the mention", want)
	}

	counted.reads.Store(0)
	mention := documentMention(t, handler, reference, design.ID, design.RefKey)
	if reads := counted.reads.Load(); reads != 0 {
		t.Fatalf("the references route read a document %d times; want none, the excerpt is stored", reads)
	}
	if mention.Excerpt == nil || *mention.Excerpt != want {
		t.Fatalf("mention excerpt = %#v; want %#v", mention.Excerpt, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnIndexedExcerptIsTheBlockTheRouteServedForEachBlockKind(t *testing.T) {
	t.Parallel()
	handler, _, service, counted := referenceExcerptHandler(t)
	for _, project := range []string{"CORE", "OPS", "ACME", "LEGION"} {
		apitest.CreateReferenceAPIProject(t, handler, project)
	}
	heading := "dispatch://" + apitest.CreateReferenceAPIIssue(t, handler, "CORE").Key
	item := "dispatch://" + apitest.CreateReferenceAPIIssue(t, handler, "OPS").Key
	paragraph := "dispatch://" + apitest.CreateReferenceAPIIssue(t, handler, "ACME").Key
	response := apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "LEGION", "title": "Excerpts",
		"spec": "# Plan for " + heading + "\n\n- Track " + item + " first\n- Then the rest\n\nWe close with " + paragraph + " today.\n",
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue with spec: status=%d body=%s", response.Code, response.Body.String())
	}
	issue := apitest.DecodeBody[model.Issue](t, response)
	citing, citingKey := issue.PrimaryArtifactID, issue.Key+"/spec"
	assertExcerpts := func(stage string) {
		t.Helper()
		for _, reference := range []string{heading, item, paragraph} {
			want := renderedMentionExcerpt(t, service, citing, reference)
			counted.reads.Store(0)
			got := documentMention(t, handler, reference, citing, citingKey).Excerpt
			if counted.reads.Load() != 0 {
				t.Fatalf("%s: the references route read a document for %s", stage, reference)
			}
			if got == nil || *got != want {
				t.Fatalf("%s: excerpt of %s = %#v; want %#v", stage, reference, got, want)
			}
		}
	}
	assertExcerpts("seeded spec")

	edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+citing+"/edits", map[string]any{
		"ops":     []map[string]string{{"op": "replace", "find": "today", "with": "tomorrow"}},
		"summary": "Reword the close",
		"actor":   apitest.SessionActor(),
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("edit the spec: status=%d body=%s", edited.Code, edited.Body.String())
	}
	assertExcerpts("edited version")
	if got := documentMention(t, handler, paragraph, citing, citingKey).Excerpt; got == nil || !strings.Contains(got.Text, "tomorrow") {
		t.Fatalf("excerpt after the edit = %#v; want the edited paragraph", got)
	}
}
<<<<<<< 8070ef8d88344ac37717fec3ff8ef5c2ddf6e889

// If this test fails because it is brittle, delete it.
func TestTheReconciliationStoresTheExcerptOfAMentionIndexedWithout(t *testing.T) {
	t.Parallel()
	handler, database, service, _ := referenceExcerptHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	reference := "dispatch://" + apitest.CreateReferenceAPIIssue(t, handler, "CORE").Key
	design := testserver.CreateProjectDocument(t, handler, "OPS", "Design notes", "# Design\n\n- See "+reference+" for the plan\n")
	want := renderedMentionExcerpt(t, service, design.ID, reference)
	if _, err := database.Pool.Exec(context.Background(), `delete from block_refs where artifact_id = $1`, design.ID); err != nil {
		t.Fatalf("leave the document's blocks unindexed: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(),
		`update refs set excerpt_block_id = null, excerpt_text = null, excerpt_version = null where from_id = $1`, design.ID); err != nil {
		t.Fatalf("clear the stored excerpts: %v", err)
	}
	if got := documentMention(t, handler, reference, design.ID, design.RefKey).Excerpt; got == nil || got.BlockID != "" || got.Text != "Design notes" {
		t.Fatalf("excerpt with none stored = %#v; want the document's name", got)
	}
	documents, full, err := service.ReconcileReferenceExcerpts(context.Background())
	if err != nil || documents < 1 || full {
		t.Fatalf("reconcile = %d documents, full %v, err %v; want the document reconciled", documents, full, err)
	}
	if got := documentMention(t, handler, reference, design.ID, design.RefKey).Excerpt; got == nil || *got != want {
		t.Fatalf("excerpt after the reconciliation = %#v; want %#v", got, want)
	}
	if documents, _, err := service.ReconcileReferenceExcerpts(context.Background()); err != nil || documents != 0 {
		t.Fatalf("idle tick = %d documents, err %v; want none", documents, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnOwedEditedExcerptFallsBackToTheDocumentNameUntilReconciled(t *testing.T) {
	t.Parallel()
	handler, database, service, _ := referenceExcerptHandler(t)
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	reference := "dispatch://" + apitest.CreateReferenceAPIIssue(t, handler, "CORE").Key
	design := testserver.CreateProjectDocument(t, handler, "OPS", "Design notes",
		"# Design\n\nThe old plan is "+reference+".\n")
	previous := documentMention(t, handler, reference, design.ID, design.RefKey).Excerpt
	if previous == nil || !strings.Contains(previous.Text, "old plan") {
		t.Fatalf("excerpt before the edit = %#v; want the old plan", previous)
	}
	edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+design.ID+"/edits", map[string]any{
		"ops":     []map[string]string{{"op": "replace", "find": "old", "with": "new"}},
		"summary": "Refresh the plan",
		"actor":   apitest.SessionActor(),
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("edit the document: status=%d body=%s", edited.Code, edited.Body.String())
	}
	want := renderedMentionExcerpt(t, service, design.ID, reference)
	if !strings.Contains(want.Text, "new plan") {
		t.Fatalf("rendered edited excerpt = %#v; want the new plan", want)
	}
	if _, err := database.Pool.Exec(ctx, `delete from block_refs where artifact_id = $1`, design.ID); err != nil {
		t.Fatalf("leave the edited document's blocks unindexed: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		with lowered as (
			update refs set excerpt_block_id = $2, excerpt_text = $3, excerpt_version = excerpt_version - 1
			where from_kind = 'artifact' and from_id = $1
			returning excerpt_version
		)
		insert into reference_excerpt_freshness (artifact_id, version)
		select $1::uuid, min(excerpt_version) from lowered
		on conflict (artifact_id) do update set version = excluded.version
	`, design.ID, previous.BlockID, previous.Text); err != nil {
		t.Fatalf("leave the previous version's excerpt and freshness behind: %v", err)
	}
	if marked, err := refs.MarkStaleExcerpts(ctx, database.Pool); err != nil || marked != 1 {
		t.Fatalf("mark stale excerpts = %d, %v; want the edited document's mention", marked, err)
	}
	if got := documentMention(t, handler, reference, design.ID, design.RefKey).Excerpt; got == nil || got.BlockID != "" || got.Text != "Design notes" {
		t.Fatalf("excerpt while owed = %#v; want the document's name", got)
	}
	documents, full, err := service.ReconcileReferenceExcerpts(ctx)
	if err != nil || documents < 1 || full {
		t.Fatalf("reconcile = %d documents, full %v, err %v; want the edited document reconciled", documents, full, err)
	}
	if got := documentMention(t, handler, reference, design.ID, design.RefKey).Excerpt; got == nil || *got != want {
		t.Fatalf("excerpt after reconciliation = %#v; want %#v", got, want)
	}
}
||||||| f9254d1281db75fc7a68718569b4eb9b6cb87b37

// If this test fails because it is brittle, delete it.
func TestTheReconciliationStoresTheExcerptOfAMentionIndexedWithout(t *testing.T) {
	t.Parallel()
	handler, database, service, _ := referenceExcerptHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	reference := "dispatch://" + apitest.CreateReferenceAPIIssue(t, handler, "CORE").Key
	design := testserver.CreateProjectDocument(t, handler, "OPS", "Design notes", "# Design\n\n- See "+reference+" for the plan\n")
	want := renderedMentionExcerpt(t, service, design.ID, reference)
	if _, err := database.Pool.Exec(context.Background(), `delete from block_refs where artifact_id = $1`, design.ID); err != nil {
		t.Fatalf("leave the document's blocks unindexed: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(),
		`update refs set excerpt_block_id = null, excerpt_text = null, excerpt_version = null where from_id = $1`, design.ID); err != nil {
		t.Fatalf("clear the stored excerpts: %v", err)
	}
	if got := documentMention(t, handler, reference, design.ID, design.RefKey).Excerpt; got == nil || got.BlockID != "" || got.Text != "Design notes" {
		t.Fatalf("excerpt with none stored = %#v; want the document's name", got)
	}
	documents, full, err := service.ReconcileReferenceExcerpts(context.Background())
	if err != nil || documents < 1 || full {
		t.Fatalf("reconcile = %d documents, full %v, err %v; want the document reconciled", documents, full, err)
	}
	if got := documentMention(t, handler, reference, design.ID, design.RefKey).Excerpt; got == nil || *got != want {
		t.Fatalf("excerpt after the reconciliation = %#v; want %#v", got, want)
	}
	if documents, _, err := service.ReconcileReferenceExcerpts(context.Background()); err != nil || documents != 0 {
		t.Fatalf("idle tick = %d documents, err %v; want none", documents, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnOwedEditedExcerptFallsBackToTheDocumentNameUntilReconciled(t *testing.T) {
	t.Parallel()
	handler, database, service, _ := referenceExcerptHandler(t)
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	reference := "dispatch://" + apitest.CreateReferenceAPIIssue(t, handler, "CORE").Key
	design := testserver.CreateProjectDocument(t, handler, "OPS", "Design notes",
		"# Design\n\nThe old plan is "+reference+".\n")
	previous := documentMention(t, handler, reference, design.ID, design.RefKey).Excerpt
	if previous == nil || !strings.Contains(previous.Text, "old plan") {
		t.Fatalf("excerpt before the edit = %#v; want the old plan", previous)
	}
	edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+design.ID+"/edits", map[string]any{
		"ops":     []map[string]string{{"op": "replace", "find": "old", "with": "new"}},
		"summary": "Refresh the plan",
		"actor":   apitest.SessionActor(),
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("edit the document: status=%d body=%s", edited.Code, edited.Body.String())
	}
	want := renderedMentionExcerpt(t, service, design.ID, reference)
	if !strings.Contains(want.Text, "new plan") {
		t.Fatalf("rendered edited excerpt = %#v; want the new plan", want)
	}
	if _, err := database.Pool.Exec(ctx, `delete from block_refs where artifact_id = $1`, design.ID); err != nil {
		t.Fatalf("leave the edited document's blocks unindexed: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		with lowered as (
			update refs set excerpt_block_id = $2, excerpt_text = $3, excerpt_version = excerpt_version - 1
			where from_kind = 'artifact' and from_id = $1
			returning excerpt_version
		)
		insert into reference_excerpt_freshness (artifact_id, version)
		select $1::uuid, min(excerpt_version) from lowered
		on conflict (artifact_id) do update set version = excluded.version
	`, design.ID, previous.BlockID, previous.Text); err != nil {
		t.Fatalf("leave the previous version's excerpt and freshness behind: %v", err)
	}
	if marked, err := refs.MarkStaleExcerpts(ctx, database.Pool); err != nil || marked != 1 {
		t.Fatalf("mark stale excerpts = %d, %v; want the edited document's mention", marked, err)
	}
	if got := documentMention(t, handler, reference, design.ID, design.RefKey).Excerpt; got == nil || got.BlockID != "" || got.Text != "Design notes" {
		t.Fatalf("excerpt while owed = %#v; want the document's name", got)
	}
	documents, full, err := service.ReconcileReferenceExcerpts(ctx)
	if err != nil || documents < 1 || full {
		t.Fatalf("reconcile = %d documents, full %v, err %v; want the edited document reconciled", documents, full, err)
	}
	if got := documentMention(t, handler, reference, design.ID, design.RefKey).Excerpt; got == nil || *got != want {
		t.Fatalf("excerpt after reconciliation = %#v; want %#v", got, want)
	}
}
=======
>>>>>>> abac30f31911fe080cf79f8e00c72be0b2c83342
