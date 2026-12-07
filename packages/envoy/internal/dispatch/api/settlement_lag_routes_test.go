package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// With the create's index deferral on, the readers of a new spec answer cleanly while its index is
// owed and once it settles (spec, "The lag").
func TestCreatedSpecReadersAnswerCleanlyBeforeAndAfterIndexSettlement(t *testing.T) {
	t.Parallel()
	const query, passage, question = "wibbleflorp", "Calibrate the vernier scales", "Deploy the astrolabe?"
	embedder := &fakeEmbedder{vectors: map[string][]float32{query: queryVector()}}
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, embedder: embedder, documentSocket: true, createIndexDeferral: true})
	service := deps.Docs.(*docs.Service)
	createReferenceAPIProject(t, handler, "DEBT")
	target := createReferenceAPIIssue(t, handler, "DEBT")
	targetDoc := uploadIssueDocument(t, handler, target.Key, "notes.md", ":::callout{#destination kind=\"note\" title=\"\"}\nThis is the destination.\n:::\n")
	targetRef := "dispatch://" + target.Key
	targetDocRef := targetRef + "/artifact/" + targetDoc.Slug
	mention := passage + " with " + targetRef + " and " + targetDocRef + "#b-destination."
	issue := createSpecForIndex(t, handler, "A committed spec without its index",
		":::requirement{#r1}\n"+mention+"\n:::\n\n:::ask{#launch urgency=\"med\" multiple=\"false\"}\n"+question+"\n:::\n")
	spec := "dispatch://" + issue.Key + "/spec"
	block := spec + "#b-r1"
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "Verification is being drafted.\n")
	// The browser can write a pointer to a live block before that target enters the index.
	writeBrowserDocument(t, service, verification.Artifact.ID, checkServing("k1", block))
	service.SettleNow(verification.Artifact.ID)
	testwait.Eventually(t, "the verification document's check to be indexed", func() bool {
		return countRows(t, database, `select count(*) from block_refs where artifact_id = $1 and kind = 'serves'`, verification.Artifact.ID) == 1
	})
	if blockIndexVersion(t, database, issue.PrimaryArtifactID) != nil {
		t.Fatal("the create did not leave its block index owed")
	}
	get := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		return response
	}
	check := func(indexed bool) {
		t.Helper()
		for _, direction := range []string{"to", "from"} {
			blockQuery := url.Values{direction: {block}}
			if !indexed {
				requireReferenceNotFound(t, handler, blockQuery, `no block "r1" in `+spec)
			} else if node := graphEdges(t, handler, blockQuery).Node; node.Ref != block || !strings.Contains(node.Text, passage) {
				t.Errorf("references?%s returned %+v; want the requirement's text", blockQuery.Encode(), node)
			}
		}
		pinned := url.Values{"to": {block + "@v1"}}
		if !indexed {
			requireReferenceNotFound(t, handler, pinned, "version 1 of "+spec+" has no record of its blocks; no version of it has one yet")
		} else if pin := graphEdges(t, handler, pinned).Node.Pin; pin == nil || pin.Version != 1 {
			t.Errorf("pinned requirement = %+v; want its version 1 text", pin)
		}

		out := graphEdges(t, handler, url.Values{"from": {spec}, "kind": {"mentions"}}).Edges
		in := graphEdges(t, handler, url.Values{"to": {targetRef}, "kind": {"mentions"}}).Edges
		want := 0
		if indexed {
			want = 1
		}
		if len(in) != want || indexed && (in[0].Node.Document != spec || in[0].Excerpt == nil || !strings.Contains(in[0].Excerpt.Text, passage)) {
			t.Errorf("references to the issue (indexed=%t) = %+v; want %d spec mention with its excerpt", indexed, in, want)
		}
		if len(out) != 2*want || indexed && !slices.ContainsFunc(out, func(edge model.GraphEdge) bool { return edge.Node.Ref == targetRef }) {
			t.Errorf("references from the spec (indexed=%t) = %+v; want %d mentions", indexed, out, 2*want)
		}

		targets := decodeBody[model.ReferenceTargets](t, get("/api/v1/reference-targets?"+url.Values{"ref": {block}}.Encode())).Targets
		if len(targets) != 1 || targets[0].Gone == indexed || indexed && !strings.Contains(targets[0].Name, passage) {
			t.Errorf("reference-targets (indexed=%t) = %+v; want the requirement visible only once indexed", indexed, targets)
		}
		artifactRefs := decodeBody[model.ArtifactReferences](t, get("/api/v1/artifacts/"+targetDoc.ID+"/references")).ReferencedBy
		if len(artifactRefs) != want || indexed && (artifactRefs[0].ID != issue.PrimaryArtifactID || artifactRefs[0].Excerpt != "spec.md") {
			t.Errorf("artifact backlinks (indexed=%t) = %+v; want %d spec mention with the document name", indexed, artifactRefs, want)
		}
		artifactRefsV2 := decodeBody[page[artifactReferenceV2]](t, get("/api/v2/artifacts/"+targetDoc.ID+"/references")).Items
		if len(artifactRefsV2) != want || indexed && (artifactRefsV2[0].ID != issue.PrimaryArtifactID || artifactRefsV2[0].Excerpt != "spec.md") {
			t.Errorf("v2 artifact backlinks (indexed=%t) = %+v; want %d spec mention with the document name", indexed, artifactRefsV2, want)
		}
		issueRefs := decodeBody[model.IssueReferences](t, get("/api/v1/issues/"+target.Key+"/references")).LinkedFrom
		fromSpec := func(link model.ReferenceLink) bool { return link.Node.ID == issue.PrimaryArtifactID }
		if slices.ContainsFunc(issueRefs, fromSpec) != indexed {
			t.Errorf("issue backlinks (indexed=%t) = %+v; want the spec only once indexed", indexed, issueRefs)
		}
		issueRefsV2 := decodeBody[page[referenceRowV2]](t, get("/api/v2/issues/"+target.Key+"/references?relation=linked_from")).Items
		if slices.ContainsFunc(issueRefsV2, func(link referenceRowV2) bool { return fromSpec(link.ReferenceLink) }) != indexed {
			t.Errorf("v2 issue backlinks (indexed=%t) = %+v; want the spec only once indexed", indexed, issueRefsV2)
		}
		links := readBlockLinks(t, handler, spec, targetDocRef).Links
		if len(links) != want || indexed && links[0].To.BlockID != "destination" {
			t.Errorf("block-links (indexed=%t) = %+v; want %d links to destination", indexed, links, want)
		}
		coverage := readCoverage(t, handler, issue.Key)
		// Coverage reads the requirement from the live document, but joins the indexed
		// blocks at both ends of serves before counting the check.
		requirement := requirementOf(t, coverage, "r1")
		if !strings.Contains(requirement.Text, passage) || requirement.Checks != want {
			t.Errorf("coverage (indexed=%t) = %+v; want the live requirement with %d indexed checks", indexed, requirement, want)
		}
		results := decodeBody[issueCheckResults](t, get("/api/v1/issues/"+issue.Key+"/results"))
		if len(results.Checks) != 1 || results.Checks[0].BlockID != "k1" {
			t.Errorf("check results (indexed=%t) = %+v; want the verification document's check", indexed, results)
		}
	}
	check(false)
	// The create opened the spec's ask in its own transaction (R1a): it is listed before any
	// settlement runs.
	var askID string
	for id, ask := range issueAsks(t, handler, issue.Key) {
		if ask.BlockID != nil && *ask.BlockID == "launch" {
			askID = id
		}
	}
	if askID == "" {
		t.Fatal("the create opened no ask for the spec's launch block")
	}
	// So search finds that ask while the spec is owed, but its block is not in the index yet:
	// the hit links the ask itself, not the launch block.
	askQuery := "q=astrolabe&keywords_only=true"
	if hits := askHits(searchResponse(t, handler, askQuery)); len(hits) != 1 || hits[askID].BlockID != nil ||
		hits[askID].Href != "/issues/"+issue.Key+"/spec?ask="+askID {
		t.Fatalf("ask search while the spec is owed = %+v; want only the create's ask %s, linking itself and not its unindexed block", hits, askID)
	}
	if got := searchResponse(t, handler, "q="+query).Results; len(got) != 0 {
		t.Fatalf("covered-text search while the spec is owed = %+v; want no hit", got)
	}

	runCreatedSpecIndexPass(t, service)
	requireIndexedAt(t, database, issue.PrimaryArtifactID, 1)
	check(true)

	// The block index gives the create's ask hit its block address.
	ask := searchHit(t, searchResponse(t, handler, askQuery), "ask", askID)
	if !strings.HasSuffix(ask.Href, "#b-launch") {
		t.Errorf("ask search hit links to %s; want the launch block", ask.Href)
	}

	// Meaning search needs an embedded window, independently of the stored block's index.
	windowOwedOwners(t, deps)
	for _, text := range windowTexts(t, database, "document_block", issue.PrimaryArtifactID) {
		if strings.Contains(text, passage) {
			embedder.vectors[text] = angledVector(0.9, 2)
		}
	}
	processAllPending(t, database, embedder)
	hit := searchHit(t, searchResponse(t, handler, "q="+query), "document", issue.PrimaryArtifactID)
	if hit.BlockID == nil || !strings.Contains(hit.Snippet, passage) {
		t.Errorf("covered-text search hit = %+v; want a block and its text", hit)
	}
}
