//go:build testhooks

package issues_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

func precursorCursorFields(t *testing.T, token string) map[string]any {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

func precursorCursorToken(t *testing.T, fields map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func requirePrecursorCursorShape(t *testing.T, token *string) map[string]any {
	t.Helper()
	if token == nil {
		t.Fatal("the page has no continuation cursor")
	}
	fields := precursorCursorFields(t, *token)
	for _, name := range []string{"BranchDigest", "SourceArtifact"} {
		if value, present := fields[name]; present {
			t.Errorf("a cursor within the bound carries the compact field %s=%v", name, value)
		}
	}
	for _, name := range []string{"Issue", "Branch", "Kind", "Reader", "Source", "Before"} {
		if _, ok := fields[name].(string); !ok {
			t.Errorf("preceding cursor field %s is missing or not a string: %v", name, fields[name])
		}
	}
	return fields
}

func requireDocumentCursor(t *testing.T, token *string, ref string) map[string]any {
	t.Helper()
	if token == nil {
		t.Fatal("the page has no continuation cursor")
	}
	fields := precursorCursorFields(t, *token)
	whole := maps.Clone(fields)
	whole["Branch"] = ref
	delete(whole, "BranchDigest")
	if len(precursorCursorToken(t, whole)) <= 4096 {
		requirePrecursorCursorShape(t, token)
		if fields["Branch"] != ref {
			t.Fatalf("document cursor branch=%v, want its whole reference", fields["Branch"])
		}
		return whole
	}
	digest := sha256.Sum256([]byte(ref))
	if fields["Branch"] != "" || fields["BranchDigest"] != hex.EncodeToString(digest[:]) || len(*token) > 4096 {
		t.Fatalf("document cursor of %d bytes has branch=%v digest=%v, want at most 4096 bytes and its reference's digest alone",
			len(*token), fields["Branch"], fields["BranchDigest"])
	}
	return whole
}

func precursorTreeRequest(t *testing.T, handler http.Handler, target, login string, trees bool) *httptest.ResponseRecorder {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, login)
	if trees {
		request.Header.Set("Dispatch-Trees", "1")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func requirePrecursorRefusal(t *testing.T, name string, response *httptest.ResponseRecorder) {
	t.Helper()
	code, _ := testserver.RefusalOf(t, response)
	if response.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
		t.Fatalf("%s returned %d %s, want 400 INVALID_QUERY", name, response.Code, response.Body.String())
	}
}

func precursorRootChildIDs(page displaymodel.IssueTreeRead, issue string) []string {
	var ids []string
	for _, node := range page.Nodes {
		if node.Parent != nil && node.Parent.ID == issue {
			ids = append(ids, node.ID)
		}
	}
	return ids
}

func TestTreePrecursorReadsCompactRootCheckpoint(t *testing.T) {
	t.Parallel()
	const lensA, lensB = "10000000-0000-4000-8000-000000000001", "10000000-0000-4000-8000-000000000002"
	for _, fixture := range []struct {
		name   string
		legacy bool
	}{
		{name: "current-bound"},
		{name: "legacy-5000-character-slug", legacy: true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			t.Parallel()
			handler, database := testserver.NewTestHandlerWithStore(t)
			apitest.CreateTestProject(t, handler, "TRPR")
			issue := apitest.CreateAtCutIssue(t, handler, "TRPR", "Reader-only root checkpoints", map[string]any{
				"spec": ":::requirement{#primary}\nThe primary requirement.\n:::\n",
			})
			verification := testserver.CreateIssueDocument(t, handler, issue, "verification.md", ":::check{#verify}\nVerify the release.\n:::\n")
			plan := testserver.CreateIssueDocument(t, handler, issue, "plan.md", ":::plan_task{#implement}\nImplement the release.\n:::\n")
			var specRef string
			if err := database.Pool.QueryRow(t.Context(), `select ref_key from artifacts where issue_key=$1 and is_primary`, issue).Scan(&specRef); err != nil {
				t.Fatal(err)
			}
			roleBlocks := []string{
				specRef + "#primary",
				apitest.QmArtifactRefKey(t, database, verification.ID) + "#verify",
				apitest.QmArtifactRefKey(t, database, plan.ID) + "#implement",
			}
			name := strings.Repeat("d", documentkit.MaxNewArtifactKeyBytesForTest-len(issue+"/-md")) + ".md"
			if fixture.legacy {
				name = strings.Repeat("d", 5000) + ".md"
				apitest.SeedExec(t, database, "store a legacy long checkpoint document", `
					insert into artifacts (issue_key,project_key,slug,name,kind,created_by)
					values ($1,'TRPR',$2,$3,'doc','{"kind":"user","id":"alice"}')`,
					issue, strings.Repeat("d", 5000)+"-md", name)
			}
			checkpoint := testserver.CreateIssueDocument(t, handler, issue, name, "The checkpoint document.\n")
			checkpointRef := apitest.QmArtifactRefKey(t, database, checkpoint.ID)
			if !fixture.legacy && len(checkpointRef) != documentkit.MaxNewArtifactKeyBytesForTest {
				t.Fatalf("current reference has %d bytes, want %d", len(checkpointRef), documentkit.MaxNewArtifactKeyBytesForTest)
			}
			var checkpointRole *string
			if err := database.Pool.QueryRow(t.Context(), `select role from artifacts where id=$1::uuid`, checkpoint.ID).Scan(&checkpointRole); err != nil {
				t.Fatal(err)
			}
			if checkpointRole != nil {
				t.Fatalf("checkpoint document role=%q, want NULL", *checkpointRole)
			}
			apitest.SeedExec(t, database, "populate tied root comment windows", `
				insert into comments (id,issue_key,author,body,created_at)
				select ('00000000-0000-4000-8000-'||lpad(n::text,12,'0'))::uuid,
					$1,'{"kind":"user","id":"alice"}','Comment '||n,'2025-01-01'::timestamptz
				from generate_series(1,255) n`, issue)
			apitest.SeedExec(t, database, "store two tied issue-owned lenses", `
				insert into graph_nodes (kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event,project_key)
				select 'lens',id,'lens','project','live','{"text":"Inspect the release"}','2026-01-03'::timestamptz,
					'{"kind":"user","id":"alice"}',0,'TRPR'
				from unnest($1::text[]) id`, []string{lensB, lensA})
			apitest.SeedExec(t, database, "place both lenses under the issue", `
				insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
				select 'lens',id,'part_of','issue',$2,now(),'{"kind":"user","id":"alice"}',0,true
				from unnest($1::text[]) id`, []string{lensB, lensA}, issue)
			other := apitest.CreateAtCutIssue(t, handler, "TRPR", "Another checkpoint owner", nil)
			foreign := apitest.EmptyDocument(t, handler, other, "foreign.md")
			root := "/api/v2/issues/" + issue + "/tree"
			commentID := func(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }
			window := func(first, last int, older bool) map[string]any {
				position := func(n int) map[string]any {
					return map[string]any{"MadeAt": "2025-01-01T00:00:00Z", "ID": commentID(n)}
				}
				return map[string]any{"Oldest": position(first), "Newest": position(last), "HasOlder": older}
			}
			for _, trees := range []bool{false, true} {
				t.Run(fmt.Sprintf("trees=%t", trees), func(t *testing.T) {
					first := apitest.DecodeBody[displaymodel.IssueTreeRead](t, apitest.TreesRequest(t, handler, root, trees))
					old := requirePrecursorCursorShape(t, first.Cursor)
					cutoff := "2025-01-01T00:00:00.000000Z," + commentID(56)
					if first.CommentsBefore == nil || *first.CommentsBefore != cutoff {
						t.Fatalf("root comment cutoff=%v, want %s", first.CommentsBefore, cutoff)
					}
					compact := map[string]any{
						"Issue": issue, "Branch": issue, "Kind": "", "Reader": old["Reader"],
						"Source": "", "Before": "", "SourceArtifact": checkpoint.ID, "Window": window(56, 255, true),
					}
					token := precursorCursorToken(t, compact)
					if len(token) > 4096 {
						t.Fatalf("independent compact root token has %d bytes, want at most 4096", len(token))
					}
					requireLensesOnly := func(t *testing.T, what string, answer displaymodel.IssueTreeRead) {
						t.Helper()
						var ids []string
						for _, node := range answer.Nodes {
							ids = append(ids, node.ID)
							if node.Kind != "lens" || node.Parent == nil || node.Parent.ID != issue {
								t.Errorf("%s returned a node other than an issue-owned lens: %+v", what, node)
							}
						}
						if !slices.Equal(ids, []string{lensA, lensB}) || answer.Cursor != nil || answer.Remaining != nil {
							t.Fatalf("%s replayed or skipped root children: IDs=%v cursor=%v remaining=%v, want only %s and %s",
								what, ids, answer.Cursor, answer.Remaining, lensA, lensB)
						}
						if answer.CommentsBefore == nil || *answer.CommentsBefore != cutoff {
							t.Fatalf("%s changed its comment window cutoff: %v", what, answer.CommentsBefore)
						}
					}
					t.Run("source-artifact-progress", func(t *testing.T) {
						params := url.Values{"cursor": {token}}
						answer := apitest.DecodeBody[displaymodel.IssueTreeRead](t, apitest.TreesRequest(t, handler, root+"?"+params.Encode(), trees))
						requireLensesOnly(t, "compact ordinary-document checkpoint", answer)
					})
					t.Run("source-artifact-spellings", func(t *testing.T) {
						var answers []*httptest.ResponseRecorder
						for _, spelling := range []string{checkpoint.ID, "urn:uuid:" + checkpoint.ID} {
							fields := maps.Clone(compact)
							fields["SourceArtifact"] = spelling
							params := url.Values{"cursor": {precursorCursorToken(t, fields)}}
							answers = append(answers, precursorTreeRequest(t, handler, root+"?"+params.Encode(), "alice", trees))
						}
						canonical, urn := answers[0], answers[1]
						if canonical.Code != http.StatusOK || urn.Code != canonical.Code || urn.Body.String() != canonical.Body.String() {
							t.Fatalf("canonical and urn:uuid SourceArtifact answered differently: canonical %d %s; urn:uuid %d %s",
								canonical.Code, canonical.Body.String(), urn.Code, urn.Body.String())
						}
						requireLensesOnly(t, "canonical and urn:uuid checkpoints", apitest.DecodeBody[displaymodel.IssueTreeRead](t, canonical))
					})
					t.Run("preceding-cursors-and-comment-windows", func(t *testing.T) {
						seen := make(map[string]bool)
						var got []string
						page := first
						ended := false
						for range 7 {
							for _, id := range precursorRootChildIDs(page, issue) {
								if seen[id] {
									t.Fatalf("root continuation repeats %s", id)
								}
								seen[id] = true
							}
							for _, node := range page.Nodes {
								if node.Parent != nil && node.Parent.ID == issue && node.Kind != "artifact" {
									got = append(got, node.ID)
								}
							}
							if page.Cursor == nil {
								ended = true
								break
							}
							requirePrecursorCursorShape(t, page.Cursor)
							if len(*page.Cursor) > 4096 {
								t.Fatalf("preceding root cursor has %d bytes, want at most 4096", len(*page.Cursor))
							}
							params := url.Values{"cursor": {*page.Cursor}}
							page = apitest.DecodeBody[displaymodel.IssueTreeRead](t, apitest.TreesRequest(t, handler, root+"?"+params.Encode(), trees))
						}
						var want []string
						for n := 56; n <= 255; n++ {
							want = append(want, commentID(n))
						}
						want = append(want, roleBlocks...)
						want = append(want, lensA, lensB)
						if !ended || !slices.Equal(got, want) {
							t.Fatalf("root cursors ended=%t IDs=%v, want current-window comments, role blocks and lenses once: %v", ended, got, want)
						}
						params := url.Values{"comments_before": {cutoff}}
						older := apitest.DecodeBody[displaymodel.IssueTreeRead](t, apitest.TreesRequest(t, handler, root+"?"+params.Encode(), trees))
						olderFields := requirePrecursorCursorShape(t, older.Cursor)
						olderFields["Branch"] = ""
						digest := sha256.Sum256([]byte(issue))
						olderFields["BranchDigest"] = hex.EncodeToString(digest[:])
						olderFields["Window"] = window(1, 55, false)
						params.Set("cursor", precursorCursorToken(t, olderFields))
						last := apitest.DecodeBody[displaymodel.IssueTreeRead](t, apitest.TreesRequest(t, handler, root+"?"+params.Encode(), trees))
						got = nil
						for _, page := range []displaymodel.IssueTreeRead{older, last} {
							for _, node := range page.Nodes {
								if node.Kind != "comment" || node.Parent == nil || node.Parent.ID != issue {
									t.Fatalf("older comment window returned another child: %+v", node)
								}
								got = append(got, node.ID)
							}
						}
						want = nil
						for n := 1; n <= 55; n++ {
							want = append(want, commentID(n))
						}
						if last.Cursor != nil || last.Remaining != nil || older.CommentsBefore != nil || last.CommentsBefore != nil || !slices.Equal(got, want) {
							t.Fatalf("compact branch checkpoint changed older comment membership: IDs=%v cursor=%v remaining=%v, want %v", got, last.Cursor, last.Remaining, want)
						}
					})
					t.Run("bindings-and-bound", func(t *testing.T) {
						for _, bad := range []struct {
							name  string
							set   map[string]any
							query url.Values
						}{
							{name: "foreign-artifact", set: map[string]any{"SourceArtifact": foreign.ID}},
							{name: "missing-artifact", set: map[string]any{"SourceArtifact": "ffffffff-ffff-4fff-8fff-ffffffffffff"}},
							{name: "malformed-artifact", set: map[string]any{"SourceArtifact": "not-a-uuid"}},
							{name: "two-source-forms", set: map[string]any{"Source": "1already-read"}},
							{name: "reader", set: map[string]any{"Reader": "another-reader"}},
							{name: "issue", set: map[string]any{"Issue": other}},
							{name: "kind", set: map[string]any{"Kind": "issue"}},
							{name: "view", set: map[string]any{"View": "plan"}},
							{name: "before", set: map[string]any{"Before": cutoff}},
							{name: "window", set: map[string]any{"Window": window(255, 56, true)}},
							{name: "child-issue-artifact", set: map[string]any{"Kind": "issue"}, query: url.Values{"kind": {"issue"}, "branch": {issue}}},
						} {
							t.Run(bad.name, func(t *testing.T) {
								fields := maps.Clone(compact)
								maps.Copy(fields, bad.set)
								params := url.Values{"cursor": {precursorCursorToken(t, fields)}}
								for key, values := range bad.query {
									params[key] = values
								}
								requirePrecursorRefusal(t, bad.name+" token", precursorTreeRequest(t, handler, root+"?"+params.Encode(), "alice", trees))
							})
						}
						params := url.Values{"cursor": {strings.Repeat("A", 4097)}}
						requirePrecursorRefusal(t, "4097-byte token", precursorTreeRequest(t, handler, root+"?"+params.Encode(), "alice", trees))
					})
				})
			}
		})
	}
}

func TestTreePrecursorReadsCompactDocumentBranch(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct {
		name   string
		legacy bool
	}{
		{name: "current-bound"},
		{name: "legacy-5000-character-slug", legacy: true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			t.Parallel()
			handler, database := testserver.NewTestHandlerWithStore(t)
			apitest.CreateTestProject(t, handler, "TRPD")
			issue := apitest.CreateAtCutIssue(t, handler, "TRPD", "Reader-only document checkpoints", nil)
			name := strings.Repeat("d", documentkit.MaxNewArtifactKeyBytesForTest-len(issue+"/-md")) + ".md"
			if fixture.legacy {
				name = strings.Repeat("d", 5000) + ".md"
				apitest.SeedExec(t, database, "store a legacy long branch document", `
					insert into artifacts (issue_key,project_key,slug,name,kind,created_by)
					values ($1,'TRPD',$2,$3,'doc','{"kind":"user","id":"alice"}')`,
					issue, strings.Repeat("d", 5000)+"-md", name)
			}
			document := testserver.CreateIssueDocument(t, handler, issue, name, "The document branch.\n")
			ref := apitest.QmArtifactRefKey(t, database, document.ID)
			other := apitest.EmptyDocument(t, handler, issue, "another.md")
			otherRef := apitest.QmArtifactRefKey(t, database, other.ID)
			var want []string
			for range 51 {
				created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/lenses", map[string]any{
					"on": "dispatch://" + issue + "/artifact/" + document.Slug, "kind": "trade-off",
				}, "alice")
				apitest.RequireTaken(t, "invoke a lens on the long document", created, http.StatusCreated)
				want = append(want, apitest.DecodeBody[issues.LensInvokedForTest](t, created).ID)
			}
			slices.Sort(want)
			apitest.SeedExec(t, database, "tie document child timestamps", `
				update graph_nodes set made_at='2026-01-03'::timestamptz
				where kind='lens' and id=any($1::text[])`, want)
			root := "/api/v2/issues/" + issue + "/tree"
			for _, trees := range []bool{false, true} {
				t.Run(fmt.Sprintf("trees=%t", trees), func(t *testing.T) {
					params := url.Values{"branch": {ref}}
					first := apitest.DecodeBody[displaymodel.IssueTreeRead](t, apitest.TreesRequest(t, handler, root+"?"+params.Encode(), trees))
					fields := requireDocumentCursor(t, first.Cursor, ref)
					if first.Remaining == nil || *first.Remaining != 1 {
						t.Fatalf("document checkpoint remaining=%v, want one remaining lens", first.Remaining)
					}
					var got []string
					for _, node := range first.Nodes {
						if node.Kind != "lens" || node.Parent == nil || node.Parent.ID != ref {
							t.Fatalf("document branch returned another child: %+v", node)
						}
						got = append(got, node.ID)
					}
					if !slices.Equal(got, want[:50]) {
						t.Fatalf("tied document children=%v, want first 50 IDs in order: %v", got, want[:50])
					}
					compact := maps.Clone(fields)
					compact["Branch"] = ""
					digest := sha256.Sum256([]byte(ref))
					compact["BranchDigest"] = hex.EncodeToString(digest[:])
					token := precursorCursorToken(t, compact)
					if len(token) > 4096 {
						t.Fatalf("independent compact document token has %d bytes, want at most 4096", len(token))
					}
					t.Run("branch-digest-progress", func(t *testing.T) {
						for _, cursor := range []string{*first.Cursor, token} {
							params := url.Values{"branch": {ref}, "cursor": {cursor}}
							last := apitest.DecodeBody[displaymodel.IssueTreeRead](t, apitest.TreesRequest(t, handler, root+"?"+params.Encode(), trees))
							if len(last.Nodes) != 1 || last.Nodes[0].ID != want[50] || last.Nodes[0].Kind != "lens" ||
								last.Nodes[0].Parent == nil || last.Nodes[0].Parent.ID != ref || last.Cursor != nil || last.Remaining != nil {
								t.Fatalf("document checkpoint %s did not return its last lens exactly once: %+v", cursor, last)
							}
							all := append(slices.Clone(got), last.Nodes[0].ID)
							if !slices.Equal(all, want) {
								t.Fatalf("document continuation IDs=%v, want %v", all, want)
							}
						}
					})
					t.Run("bindings", func(t *testing.T) {
						for _, bad := range []struct {
							name, branch, login string
							set                 map[string]any
						}{
							{name: "another-branch", branch: otherRef, login: "alice"},
							{name: "another-reader", branch: ref, login: "bob"},
							{name: "two-branch-forms", branch: ref, login: "alice", set: map[string]any{"Branch": ref}},
							{name: "wrong-digest", branch: ref, login: "alice", set: map[string]any{"BranchDigest": strings.Repeat("0", 64)}},
							{name: "source-artifact-on-document", branch: ref, login: "alice", set: map[string]any{"SourceArtifact": document.ID, "Source": ""}},
						} {
							t.Run(bad.name, func(t *testing.T) {
								fields := maps.Clone(compact)
								maps.Copy(fields, bad.set)
								params := url.Values{"branch": {bad.branch}, "cursor": {precursorCursorToken(t, fields)}}
								requirePrecursorRefusal(t, bad.name+" token", precursorTreeRequest(t, handler, root+"?"+params.Encode(), bad.login, trees))
							})
						}
					})
				})
			}
		})
	}
}

func TestTreeCheckpointAnswersAHiddenDocumentAsAnAbsentOne(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "TRCH")
	issue := apitest.CreateAtCutIssue(t, handler, "TRCH", "Checkpoints and hidden documents", nil)
	ids := map[string]string{"absent": "ffffffff-ffff-4fff-8fff-ffffffffffff"}
	for _, name := range []string{"reserved", "retired", "deleted"} {
		ids[name] = testserver.CreateIssueDocument(t, handler, issue, name+".md", "The "+name+" document.\n").ID
	}
	invoked := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/lenses",
		map[string]any{"on": "dispatch://" + issue, "kind": "trade-off"}, "alice")
	apitest.RequireTaken(t, "invoke a lens on the issue", invoked, http.StatusCreated)
	lens := apitest.DecodeBody[issues.LensInvokedForTest](t, invoked).ID
	apitest.SeedExec(t, database, "fill the first page with comments", `
		insert into comments (issue_key,author,body)
		select $1,'{"kind":"user","id":"alice"}','Comment '||n from generate_series(1,60) n`, issue)
	apitest.ReserveForItsAuthor(t, database, "artifact", apitest.QmArtifactRefKey(t, database, ids["reserved"]))
	apitest.RetireTestDocument(t, database, ids["retired"])
	apitest.MarkDeleted(t, database, ids["deleted"], 1)

	root := "/api/v2/issues/" + issue + "/tree"
	for _, trees := range []bool{false, true} {
		continued := func(login, document string) *httptest.ResponseRecorder {
			t.Helper()
			first := apitest.DecodeBody[displaymodel.IssueTreeRead](t, precursorTreeRequest(t, handler, root, login, trees))
			fields := requirePrecursorCursorShape(t, first.Cursor)
			fields["Source"], fields["SourceArtifact"] = "", ids[document]
			params := url.Values{"cursor": {precursorCursorToken(t, fields)}}
			return precursorTreeRequest(t, handler, root+"?"+params.Encode(), login, trees)
		}
		hidden, absent := continued("bob", "reserved"), continued("bob", "absent")
		requirePrecursorRefusal(t, "a checkpoint at an absent document", absent)
		if hidden.Code != absent.Code || hidden.Body.String() != absent.Body.String() {
			t.Errorf("trees=%t: a checkpoint at a document reserved for its author answers %d %s, want an absent document's %d %s",
				trees, hidden.Code, hidden.Body.String(), absent.Code, absent.Body.String())
		}
		for _, kept := range []struct{ login, document string }{{"alice", "reserved"}, {"bob", "retired"}, {"bob", "deleted"}} {
			response := continued(kept.login, kept.document)
			if response.Code != http.StatusOK {
				t.Errorf("trees=%t: %s continues from the %s document with %d %s, want 200", trees, kept.login, kept.document, response.Code, response.Body.String())
				continue
			}
			page := apitest.DecodeBody[displaymodel.IssueTreeRead](t, response)
			if got := precursorRootChildIDs(page, issue); !slices.Contains(got, lens) || slices.ContainsFunc(page.Nodes, func(node displaymodel.IssueTreeNode) bool {
				return node.Kind == "comment"
			}) {
				t.Errorf("trees=%t: %s continues from the %s document with %v, want the lens %s after it and no comment before it",
					trees, kept.login, kept.document, got, lens)
			}
		}
	}
}

func TestTreePrecursorKeepsShortCursorOrder(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "TRPS")
	issue := apitest.CreateAtCutIssue(t, handler, "TRPS", "Preceding graph cursor order", nil)
	var want []string
	for n := range 51 {
		want = append(want, fmt.Sprintf("20000000-0000-4000-8000-%012d", n))
	}
	stored := slices.Clone(want)
	slices.Reverse(stored)
	apitest.SeedExec(t, database, "store same-time issue-owned lenses in reverse ID order", `
		insert into graph_nodes (kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event,project_key)
		select 'lens',id,'lens','project','live','{"text":"Inspect the order"}','2026-01-01'::timestamptz,
			'{"kind":"user","id":"alice"}',0,'TRPS'
		from unnest($1::text[]) id`, stored)
	apitest.SeedExec(t, database, "place each lens under the issue", `
		insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
		select 'lens',id,'part_of','issue',$2,now(),'{"kind":"user","id":"alice"}',0,true
		from unnest($1::text[]) id`, stored, issue)
	root := "/api/v2/issues/" + issue + "/tree"
	for _, trees := range []bool{false, true} {
		t.Run(fmt.Sprintf("trees=%t", trees), func(t *testing.T) {
			first := apitest.DecodeBody[displaymodel.IssueTreeRead](t, apitest.TreesRequest(t, handler, root, trees))
			if got := precursorRootChildIDs(first, issue); !slices.Equal(got, want[:50]) || first.Remaining == nil || *first.Remaining != 1 {
				t.Fatalf("same-time root IDs=%v remaining=%v, want first 50 lens IDs and one remaining", got, first.Remaining)
			}
			fields := requirePrecursorCursorShape(t, first.Cursor)
			var stamp string
			if err := database.Pool.QueryRow(t.Context(), `select made_at::text from graph_nodes where kind='lens' and id=$1`, want[49]).Scan(&stamp); err != nil {
				t.Fatal(err)
			}
			if fields["Branch"] != issue || fields["Source"] != "4"+stamp+"/lens/"+want[49] {
				t.Fatalf("short cursor branch=%v source=%v, want preceding graph-node order", fields["Branch"], fields["Source"])
			}
			for _, token := range []string{*first.Cursor, precursorCursorToken(t, fields)} {
				params := url.Values{"cursor": {token}}
				last := apitest.DecodeBody[displaymodel.IssueTreeRead](t, apitest.TreesRequest(t, handler, root+"?"+params.Encode(), trees))
				if got := precursorRootChildIDs(last, issue); !slices.Equal(got, want[50:]) || len(last.Nodes) != 1 || last.Cursor != nil || last.Remaining != nil {
					t.Fatalf("preceding short cursor returned %+v, want only %s", last, want[50])
				}
			}
		})
	}
}
