//go:build testhooks

package issues_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestIssueTreeReadsEachSourcesDisplayModeOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "TRTX")
	issue := apitest.CreateAtCutIssue(t, handler, "TRTX", "The **tree**", map[string]any{
		"spec": ":::requirement{#noted}\nRead the note[^tree].\n:::\n\n[^tree]: The shared definition.\n",
	})
	base := "/api/v1/issues/" + issue
	comment := apitest.CreateThreadComment(t, handler, issue, map[string]any{
		"body": apitest.FootedBody("The comment's **words**."),
	}, "alice")
	message := apitest.DecodeBody[model.Message](t, apitest.AsOfWrite(t, handler, http.MethodPost, base+"/messages",
		map[string]any{"body": apitest.FootedBody("The message's **words**.")}, "alice"))
	ask := apitest.DecodeBody[model.Ask](t, apitest.AsOfWrite(t, handler, http.MethodPost, base+"/asks",
		map[string]any{"question": "Which **tree**?\n\n" + apitest.BodyTreeFooter}, "alice"))
	notes := testserver.CreateIssueDocument(t, handler, issue, "tree-notes.md", ":::decision{#marked}\n\ufeffKeep the mark.\n:::\n")
	notesRef := apitest.QmArtifactRefKey(t, database, notes.ID)
	const lens = "cd48a101-2899-4871-9d60-895eb8e5c52f"
	apitest.SeedExec(t, database, "store the tree's lens", `
		insert into graph_nodes (kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event,project_key)
		values ('lens',$1,'lens','project','live','{"text":"Inspect the **tree**"}',now(),'{"kind":"user","id":"alice"}',0,'TRTX')`, lens)
	apitest.SeedExec(t, database, "place the lens under the issue", `
		insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
		values ('lens',$1,'part_of','issue',$2,now(),'{"kind":"user","id":"alice"}',0,true)`, lens, issue)
	child := apitest.CreateAtCutIssue(t, handler, "TRTX", "The **child**", map[string]any{"parent": issue})

	path := "/api/v2/issues/" + issue + "/tree"
	for _, target := range []string{path, path + "?kind=issue"} {
		t.Run(target, func(t *testing.T) {
			for _, trees := range []bool{false, true} {
				response := apitest.TreesRequest(t, handler, target, trees)
				answer := apitest.DecodeBody[displaymodel.IssueTreeRead](t, response)
				var got []string
				noted := false
				for _, node := range answer.Nodes {
					got = append(got, node.ID)
					noted = noted || node.BlockID == "noted"
					if !trees {
						if len(node.TextTree) != 0 || bytes.Contains(response.Body.Bytes(), []byte(`"text_tree"`)) {
							t.Errorf("%s carries a tree without the header", node.ID)
						}
						continue
					}
					if node.Text == "" {
						continue
					}
					if len(node.TextTree) == 0 {
						t.Errorf("%s %s answers %q with no tree", node.Kind, node.ID, node.Text)
						continue
					}
					if node.BlockID == "noted" {
						apitest.RequireFootnotedTree(t, "the tree's requirement", json.RawMessage(node.TextTree),
							&apitest.FootnotedReference{Label: "tree", Follows: "Read the note"}, "Read the note", ".")
						continue
					}
					markdown := node.Text
					if node.Kind == "block" {
						markdown = pmdoc.PieceMarkdown(markdown)
					}
					want := pmdoc.DisplayJSONWithout(markdown, texttrees.ModeOfKind(node.Kind), nil)
					if !bytes.Equal(apitest.SameShape(t, json.RawMessage(node.TextTree)), apitest.SameShape(t, want)) {
						t.Errorf("%s %s tree = %s, want %s", node.Kind, node.ID, node.TextTree, want)
					}
					if node.ID == comment.ID || node.ID == message.ID {
						apitest.RequireTreeWithoutTheFooter(t, node.ID, json.RawMessage(node.TextTree), "The comment's ", "The message's ")
					}
					if node.ID == ask.ID {
						apitest.RequireTreeKeepsTheFooter(t, node.ID, "the ask's source mode", json.RawMessage(node.TextTree))
					}
				}
				want := []string{issue, comment.ID, message.ID, ask.ID, notesRef, notesRef + "#marked", lens}
				if strings.Contains(target, "kind=issue") {
					want = []string{child}
				}
				for _, id := range want {
					if !slices.Contains(got, id) {
						t.Errorf("the tree omits seeded node %s; got %v", id, got)
					}
				}
				if target == path && !noted {
					t.Error("the tree omits the requirement with a document-level footnote")
				}
			}
		})
	}
}

func TestIssueTreeByteBoundIncludesDisplayTreesAndKeepsTheContinuation(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "TRBT")
	issue := apitest.CreateAtCutIssue(t, handler, "TRBT", "A byte-bounded tree", nil)
	var want []string
	for n := range 16 {
		comment := apitest.CreateThreadComment(t, handler, issue, map[string]any{
			"body": fmt.Sprintf("Comment %d\n\n", n) + strings.Repeat("A paragraph.\n\n", 900),
		}, "alice")
		want = append(want, comment.ID)
	}
	path := "/api/v2/issues/" + issue + "/tree"
	var got []string
	pages := 0
	for target := path; target != ""; pages++ {
		if pages >= len(want) {
			t.Fatal("the byte-bounded continuation did not finish")
		}
		response := apitest.TreesRequest(t, handler, target, true)
		if response.Body.Len() > issuetree.MaxBytes {
			t.Fatalf("tree page has %d bytes, above %d", response.Body.Len(), issuetree.MaxBytes)
		}
		answer := apitest.DecodeBody[displaymodel.IssueTreeRead](t, response)
		for _, node := range answer.Nodes {
			if node.Kind != "comment" {
				continue
			}
			if len(node.TextTree) == 0 {
				t.Errorf("comment %s has no tree", node.ID)
			}
			got = append(got, node.ID)
		}
		target = ""
		if answer.Cursor != nil {
			target = path + "?" + url.Values{"branch": {issue}, "cursor": {*answer.Cursor}}.Encode()
		}
	}
	if pages < 2 || !slices.Equal(got, want) {
		t.Fatalf("%d pages answered comment IDs %v, want each once in order: %v", pages, got, want)
	}
}

type issueTreeAttributeTestNode struct {
	displaymodel.IssueTreeNode
	AttributeTrees map[string]json.RawMessage `json:"attribute_trees"`
}

func TestIssueTreeAttributeProseCarriesOnlyItsKnownTreesUnderTheHeader(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	standardFields := map[string]any{
		"standard":  "RFC **9110**\n\n" + apitest.BodyTreeFooter,
		"reference": "section *9.2.2*\n\n" + apitest.BodyTreeFooter,
	}
	measurementFields := map[string]any{
		"measurement": "p99 *write* latency\n\n" + apitest.BodyTreeFooter,
		"value":       "**41** ms\n\n" + apitest.BodyTreeFooter,
		"taken_where": "The *staging* run\n\n" + apitest.BodyTreeFooter,
	}
	standard := apitest.DecodeBody[issues.ConstraintReadForTest](t, apitest.PostTrees(t, rig.Handler, "/api/v1/issues/"+rig.Issue+"/constraints",
		standardFields, false, http.StatusCreated))
	measurement := apitest.DecodeBody[issues.ConstraintReadForTest](t, apitest.PostTrees(t, rig.Handler, "/api/v1/issues/"+rig.Issue+"/constraints",
		measurementFields, false, http.StatusCreated))
	verdict := "Keep **one** region.\n\n" + apitest.BodyTreeFooter
	lens := rig.Invoke("dispatch://"+rig.Issue, "pre-mortem", "alice", map[string]any{"verdict": verdict})
	riskFields := map[string]any{
		"lens":          lens.Address,
		"heading":       "The **migration** locks the table.\n\n" + apitest.BodyTreeFooter,
		"early_warning": "Writes *queue*.\n\n" + apitest.BodyTreeFooter,
		"prevention":    "Build the index *concurrently*.\n\n" + apitest.BodyTreeFooter,
	}
	risk := apitest.DecodeBody[issues.RiskWrittenForTest](t, apitest.PostTrees(t, rig.Handler, "/api/v1/issues/"+rig.Issue+"/risks",
		riskFields, false, http.StatusCreated))
	want := map[string]map[string]string{
		standard.ID: {
			"standard": standardFields["standard"].(string), "reference": standardFields["reference"].(string),
		},
		measurement.ID: {
			"measurement": measurementFields["measurement"].(string), "value": measurementFields["value"].(string),
			"taken_where": measurementFields["taken_where"].(string),
		},
		lens.ID: {"verdict": verdict},
		risk.ID: {
			"heading": riskFields["heading"].(string), "early_warning": riskFields["early_warning"].(string),
			"prevention": riskFields["prevention"].(string),
		},
	}
	for _, node := range []struct{ kind, id, words string }{
		{"lens_kind", "14c2d971-5f44-42e8-bb4c-e4e68c2d7f71", "Inspect the **rollout**.\n\n" + apitest.BodyTreeFooter},
		{"interaction", "4a778a58-2e3f-489d-aef0-a6c30cbca398", "Which **risk** comes first?\n\n" + apitest.BodyTreeFooter},
	} {
		attributes, err := json.Marshal(map[string]string{
			"words": node.words, "source": "going_requests", "ends_at": "2026-12-25T01:00:00Z",
		})
		if err != nil {
			t.Fatal(err)
		}
		apitest.SeedExec(t, rig.Database, "store the tree's "+node.kind, `
			insert into graph_nodes (kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event,project_key)
			values ($1,$2,$1,'project','live',$3::jsonb,now(),'{"kind":"user","id":"alice"}',0,'RSN')`,
			node.kind, node.id, attributes)
		apitest.SeedExec(t, rig.Database, "place the tree's "+node.kind, `
			insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
			values ($1,$2,'part_of','issue',$3,now(),'{"kind":"user","id":"alice"}',0,true)`,
			node.kind, node.id, rig.Issue)
		want[node.id] = map[string]string{"words": node.words}
	}
	path := "/api/v2/issues/" + rig.Issue + "/tree"
	for _, trees := range []bool{false, true} {
		t.Run(fmt.Sprintf("trees=%v", trees), func(t *testing.T) {
			response := apitest.TreesRequest(t, rig.Handler, path, trees)
			var answer struct {
				Nodes []issueTreeAttributeTestNode `json:"nodes"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
				t.Fatal(err)
			}
			seen := map[string]bool{}
			for _, node := range answer.Nodes {
				fields, held := want[node.ID]
				if !held {
					if len(node.AttributeTrees) != 0 {
						t.Errorf("%s %s has unexpected attribute trees: %v", node.Kind, node.ID, node.AttributeTrees)
					}
					continue
				}
				seen[node.ID] = true
				if node.ID == standard.ID && node.Text != "" {
					t.Errorf("the standard constraint's text is %q, want its prose in attributes only", node.Text)
				}
				for field, text := range fields {
					if got := node.Attributes[field]; got != text {
						t.Errorf("%s attribute %s = %q, want %q", node.ID, field, got, text)
					}
					if trees {
						apitest.RequireTreeOf(t, node.Kind+" "+node.ID+" attribute "+field, node.AttributeTrees[field], text, pmdoc.DisplayLatest)
					}
				}
				if trees && len(node.AttributeTrees) != len(fields) {
					t.Errorf("%s attribute trees have %d fields, want only %v", node.ID, len(node.AttributeTrees), fields)
				}
				if !trees && len(node.AttributeTrees) != 0 {
					t.Errorf("%s carries attribute trees without the header: %v", node.ID, node.AttributeTrees)
				}
			}
			for id := range want {
				if !seen[id] {
					t.Errorf("tree omits the seeded attribute prose of %s", id)
				}
			}
			if !trees && bytes.Contains(response.Body.Bytes(), []byte(`"attribute_trees"`)) {
				t.Error("the answer without the header carries attribute_trees")
			}
		})
	}
}

func TestIssueTreeByteBoundIncludesAttributeTreesAndKeepsTheContinuation(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "TRAB")
	issue := apitest.CreateAtCutIssue(t, handler, "TRAB", "Attribute tree byte bounds", nil)
	var want []string
	for n := range 16 {
		constraint := apitest.DecodeBody[issues.ConstraintReadForTest](t, apitest.PostTrees(t, handler, "/api/v1/issues/"+issue+"/constraints",
			map[string]any{
				"measurement": fmt.Sprintf("Measurement %d\n\n", n) + strings.Repeat("A paragraph.\n\n", 900),
				"value":       "**41** ms", "taken_where": "The *staging* run",
			}, false, http.StatusCreated))
		want = append(want, constraint.ID)
	}
	path := "/api/v2/issues/" + issue + "/tree"
	for _, trees := range []bool{false, true} {
		t.Run(fmt.Sprintf("trees=%v", trees), func(t *testing.T) {
			var got []string
			pages := 0
			for target := path; target != ""; pages++ {
				if pages >= len(want) {
					t.Fatal("the attribute-tree continuation did not finish")
				}
				response := apitest.TreesRequest(t, handler, target, trees)
				if response.Body.Len() > issuetree.MaxBytes {
					t.Fatalf("tree page has %d bytes, above %d", response.Body.Len(), issuetree.MaxBytes)
				}
				var answer struct {
					Nodes  []issueTreeAttributeTestNode `json:"nodes"`
					Cursor *string                      `json:"cursor"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
					t.Fatal(err)
				}
				for _, node := range answer.Nodes {
					if node.Kind != "constraint" {
						continue
					}
					if trees {
						for _, field := range []string{"measurement", "value", "taken_where"} {
							if len(node.AttributeTrees[field]) == 0 {
								t.Errorf("constraint %s has no %s tree", node.ID, field)
							}
						}
					} else if len(node.AttributeTrees) != 0 {
						t.Errorf("constraint %s carries attribute trees without the header", node.ID)
					}
					got = append(got, node.ID)
				}
				target = ""
				if answer.Cursor != nil {
					target = path + "?" + url.Values{"branch": {issue}, "cursor": {*answer.Cursor}}.Encode()
				}
			}
			if trees && pages < 2 {
				t.Errorf("the attribute trees fit on %d page, want byte-bounded continuation", pages)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("%d pages answer constraint IDs %v, want each once in order: %v", pages, got, want)
			}
		})
	}
}

const issueTreeFootnoteBlocks = ":::requirement{#old-note}\nRead the old note[^old].\n:::\n\n" +
	":::requirement{#new-note}\nRead the new note[^new].\n:::\n"

func requireIssueTreeFootnoteRevision(t *testing.T, handler http.Handler, issue string, old bool) {
	t.Helper()
	response := apitest.TreesRequest(t, handler, "/api/v2/issues/"+issue+"/tree", true)
	answer := apitest.DecodeBody[displaymodel.IssueTreeRead](t, response)
	seen := map[string]bool{}
	for _, node := range answer.Nodes {
		if node.BlockID != "old-note" && node.BlockID != "new-note" {
			continue
		}
		seen[node.BlockID] = true
		label, words := "new", "Read the new note"
		defined := !old
		if node.BlockID == "old-note" {
			label, words, defined = "old", "Read the old note", old
		}
		var reference *apitest.FootnotedReference
		if defined {
			reference = &apitest.FootnotedReference{Label: label, Follows: words}
			apitest.RequireFootnotedTree(t, node.BlockID, json.RawMessage(node.TextTree), reference, words, ".")
		} else {
			apitest.RequireFootnotedTree(t, node.BlockID, json.RawMessage(node.TextTree), nil, words+"[^"+label+"].")
		}
	}
	for _, id := range []string{"old-note", "new-note"} {
		if !seen[id] {
			t.Errorf("the tree omits %s", id)
		}
	}
}

func TestIssueTreeReadsADeferredDocumentAtItsLastIndexedVersionAndRefusesOneWithNoIndex(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, handler, "TRFN", "Deferred footnote definitions",
		issueTreeFootnoteBlocks+"\n[^old]: The old definition.\n")
	requireIssueTreeFootnoteRevision(t, handler, issue.Key, true)
	uploaded := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "spec.md",
		strings.Repeat("- x\n", apitest.ItemsOverTheBlockBound)+"\n"+issueTreeFootnoteBlocks+"\n[^new]: The new definition.\n")
	if uploaded.Artifact.ID != issue.PrimaryArtifactID {
		t.Fatalf("upload replaced document %s, want the spec %s", uploaded.Artifact.ID, issue.PrimaryArtifactID)
	}
	if indexed := apitest.BlockIndexVersion(t, database, issue.PrimaryArtifactID); indexed != nil {
		t.Fatalf("the upload indexed version %d, want an ordinary deferred upload", *indexed)
	}
	if text := apitest.StoredBlockText(t, database, issue.PrimaryArtifactID, "old-note"); !strings.Contains(text, "[^old]") {
		t.Fatalf("deferred upload left old block text %q, want the indexed footnote call", text)
	}
	path := "/api/v2/issues/" + issue.Key + "/tree"
	if plain := apitest.TreesRequest(t, handler, path, false); bytes.Contains(plain.Body.Bytes(), []byte(`"text_tree"`)) {
		t.Error("the read of a deferred document carries trees without the header")
	}
	requireIssueTreeFootnoteRevision(t, handler, issue.Key, true)
	testserver.ReconcileBlockIndexPass(t, deps)
	apitest.RequireIndexedAt(t, database, issue.PrimaryArtifactID, uploaded.Version.Number)
	requireIssueTreeFootnoteRevision(t, handler, issue.Key, false)

	apitest.SeedExec(t, database, "take the document out of the block index",
		`delete from document_block_versions where artifact_id=$1::uuid`, issue.PrimaryArtifactID)
	for _, trees := range []bool{false, true} {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("X-Dispatch-User", "alice")
		if trees {
			request.Header.Set("Dispatch-Trees", "1")
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		apitest.RequireRefusedNaming(t, fmt.Sprintf("a document with no index, trees=%v", trees), response,
			http.StatusConflict, "BLOCK_INDEX_OWED")
		if got, want := response.Header().Get("Retry-After"), strconv.Itoa(core.BlockIndexOwedRetryAfter); got != want {
			t.Errorf("a document with no index, trees=%v: Retry-After = %q, want %q", trees, got, want)
		}
	}
}

// The page parses the document of a block that calls a footnote between two schema checks and calls
// nothing a test can pause, so the installs run beside it over a text whose parse outlasts them.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process (pmdoctest.UseBlockSchema).
func TestAnIssueTreeReadTwoInstallsOvertakeAnswers503(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	handler, _ := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TRSI", "An install beside a tree read",
		issueTreeFootnoteBlocks+"\n"+strings.Repeat("A sentence of a long paragraph. ", 5000)+"\n\n[^old]: The old definition.\n")
	read := func() *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "/api/v2/issues/"+issue.Key+"/tree", nil)
		request.Header.Set("X-Dispatch-User", "alice")
		request.Header.Set("Dispatch-Trees", "1")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	overtaken := testwait.Until(t, "a tree read that two installs overtook", func() (*httptest.ResponseRecorder, bool) {
		response := apitest.WhileSchemasInstall(t, read)
		return response, response.Code != http.StatusOK
	})
	apitest.RequireSchemaOvertook(t, "the tree read", overtaken, docs.ErrSchemaChangedDuringRead)
	requireIssueTreeFootnoteRevision(t, handler, issue.Key, true)
}

func TestIssueTreeFootnotesUseTheIndexedDocumentRevision(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, handler, "TRFV", "Indexed footnote definitions",
		issueTreeFootnoteBlocks+"\n[^old]: The old definition.\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "spec.md",
		issueTreeFootnoteBlocks+"\n[^new]: The new definition.\n")
	apitest.SeedExec(t, database, "keep the tree's indexed revision at its first version", `
		update document_block_versions set version=1,store_version=1 where artifact_id=$1::uuid`,
		issue.PrimaryArtifactID)
	for _, trees := range []bool{false, true} {
		response := apitest.TreesRequest(t, handler, "/api/v2/issues/"+issue.Key+"/tree", trees)
		if !trees && bytes.Contains(response.Body.Bytes(), []byte(`"text_tree"`)) {
			t.Error("the indexed revision read carries trees without the header")
		}
	}
	requireIssueTreeFootnoteRevision(t, handler, issue.Key, true)
}

func TestIssueTreeContainerPlacementUsesTheIndexedDocumentRevision(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, handler, "TRCP", "Indexed container placement",
		"> :::requirement{#quoted}\n> A **quoted** requirement.\n> :::\n")
	var holder string
	if err := database.Pool.QueryRow(t.Context(), `
		select parent_block_id from document_blocks where artifact_id=$1::uuid and block_id='quoted'`,
		issue.PrimaryArtifactID).Scan(&holder); err != nil || holder == "" {
		t.Fatalf("read the quoted requirement's indexed container: %q (%v)", holder, err)
	}
	whole := apitest.StoredBlockText(t, database, issue.PrimaryArtifactID, "quoted")
	apitest.SeedExec(t, database, "store a container revision beyond the tree's indexed stamp", `
		insert into document_block_texts (artifact_id,block_id,version,text) values ($1::uuid,$2,2,$3)`,
		issue.PrimaryArtifactID, holder, "````\n  "+whole+"\n````")
	apitest.RequireIndexedAt(t, database, issue.PrimaryArtifactID, 1)
	documentRef := apitest.QmArtifactRefKey(t, database, issue.PrimaryArtifactID)
	invoked := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/lenses", map[string]any{
		"on": "dispatch://" + documentRef + "#b-quoted", "kind": "pre-mortem",
	}, "alice")
	apitest.RequireTaken(t, "invoke a lens under the quoted requirement", invoked, http.StatusCreated)
	lens := apitest.DecodeBody[issues.LensInvokedForTest](t, invoked)
	var wantRisks []string
	for n := range 51 {
		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/risks", map[string]any{
			"lens": lens.Address, "heading": fmt.Sprintf("Risk **%02d**.", n),
			"early_warning": "The *queue* grows.", "prevention": "Keep a **replica**.",
		}, "alice")
		apitest.RequireTaken(t, "write a risk below the quoted requirement's lens", created, http.StatusCreated)
		wantRisks = append(wantRisks, apitest.DecodeBody[issues.RiskWrittenForTest](t, created).ID)
	}
	path := "/api/v2/issues/" + issue.Key + "/tree?" + url.Values{
		"branch": {documentRef + "#" + holder},
	}.Encode()
	for _, read := range []struct{ owed, trees bool }{{false, false}, {false, true}, {true, false}, {true, true}} {
		trees := read.trees
		if read.owed {
			apitest.SeedExec(t, database, "owe the index to a pass that wrote the container alone", `
				with written as (update document_blocks set changed_version=2 where artifact_id=$1::uuid and block_id=$2)
				update document_block_versions set version=null where artifact_id=$1::uuid`,
				issue.PrimaryArtifactID, holder)
		}
		response := apitest.TreesRequest(t, handler, path, trees)
		answer := apitest.DecodeBody[displaymodel.IssueTreeRead](t, response)
		seen := false
		var gotRisks []string
		var continuation *string
		for _, node := range answer.Nodes {
			if node.ID == lens.ID {
				if node.ChildCount != 51 || node.ChildrenCursor == nil {
					t.Fatalf("%+v: quoted requirement's lens has count=%d cursor=%v, want 51 risks and continuation",
						read, node.ChildCount, node.ChildrenCursor)
				}
				continuation = node.ChildrenCursor
			}
			if node.Kind == "risk" && node.Parent != nil && node.Parent.ID == lens.ID {
				gotRisks = append(gotRisks, node.ID)
			}
			if node.BlockID != "quoted" {
				continue
			}
			seen = true
			if node.ChildCount != 1 {
				t.Errorf("%+v: quoted requirement has %d children, want its lens", read, node.ChildCount)
			}
			if node.Text != whole {
				t.Errorf("%+v: quoted requirement text = %q, want indexed text %q", read, node.Text, whole)
			}
			if trees {
				apitest.RequireTreeOf(t, "the quoted requirement at its indexed placement", json.RawMessage(node.TextTree),
					":::requirement{#quoted}\nA **quoted** requirement.\n:::", pmdoc.DisplayLatest)
			} else if len(node.TextTree) != 0 {
				t.Error("quoted requirement carries a tree without the header")
			}
		}
		if !seen {
			t.Errorf("%+v: tree omits the quoted requirement", read)
		}
		if !slices.Equal(gotRisks, wantRisks[:50]) || continuation == nil {
			t.Fatalf("%+v: container branch risks=%v cursor=%v, want first 50 risks and continuation", read, gotRisks, continuation)
		}
		tailPath := "/api/v2/issues/" + issue.Key + "/tree?" + url.Values{
			"branch": {lens.ID}, "cursor": {*continuation},
		}.Encode()
		tail := apitest.DecodeBody[displaymodel.IssueTreeRead](t, apitest.TreesRequest(t, handler, tailPath, trees))
		if len(tail.Nodes) != 1 || tail.Nodes[0].ID != wantRisks[50] || tail.Nodes[0].Kind != "risk" ||
			tail.Nodes[0].Parent == nil || tail.Nodes[0].Parent.ID != lens.ID || tail.Cursor != nil || tail.Remaining != nil {
			t.Fatalf("%+v: container descendant cursor returns %+v, want only the last risk", read, tail)
		}
		if trees {
			for field, words := range map[string]string{
				"heading": "Risk **50**.", "early_warning": "The *queue* grows.", "prevention": "Keep a **replica**.",
			} {
				if got := tail.Nodes[0].Attributes[field]; got != words {
					t.Errorf("continued container risk %s=%q, want %q", field, got, words)
				}
				apitest.RequireTreeOf(t, "the continued container risk "+field,
					json.RawMessage(tail.Nodes[0].AttributeTrees[field]), words, pmdoc.DisplayLatest)
			}
		} else if len(tail.Nodes[0].TextTree) != 0 || len(tail.Nodes[0].AttributeTrees) != 0 {
			t.Errorf("container descendant returns trees without the header: %+v", tail.Nodes[0])
		}
	}
}
