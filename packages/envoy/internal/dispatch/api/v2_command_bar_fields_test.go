package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

func TestV1ReferencesRefuseBeforeReadingIssueDetails(t *testing.T) {
	t.Parallel()
	trace := &speedTrace{}
	handler, db, _ := newTestServer(t, testServerOptions{tracer: trace})
	issue := createInteractionIssue(t, handler, "VAULT", "Private issue", "Private notes")
	seedExec(t, db, "restrict VAULT", `update projects set owner='alice', visibility='private' where key='VAULT'`)
	read := func(key, login string, status int) []speedStatement {
		t.Helper()
		ctx := context.WithValue(t.Context(), countedRead{}, true)
		request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/issues/"+key+"/references", nil)
		request.Header.Set("X-Dispatch-User", login)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("%s reading %s returned %d: %s", login, key, response.Code, response.Body.String())
		}
		statements, _ := trace.take()
		return statements
	}
	details := func(s speedStatement) bool { return s.sql == issueExternalLinksStatement }
	if owner := read(issue.Key, "alice", http.StatusOK); !slices.ContainsFunc(owner, details) {
		t.Fatal("owner control did not read external links")
	}
	hidden := read(issue.Key, "bob", http.StatusNotFound)
	missing := read("VAULT-999", "bob", http.StatusNotFound)
	if len(hidden) == 0 || len(hidden) != len(missing) || slices.ContainsFunc(hidden, details) || slices.ContainsFunc(missing, details) {
		t.Errorf("hidden/missing queries: %d/%d, want equal work and no detail reads", len(hidden), len(missing))
	}
}

func TestV1IssueListAppliesProjectSightBeforePaging(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	const privateTitle, publicTitle = "Private issue title", "Public issue title"
	createInteractionIssue(t, handler, "VAULT", privateTitle, "Private notes")
	createInteractionIssue(t, handler, "OPEN", publicTitle, "Public notes")
	seedExec(t, database, "make issue project private", `update projects set owner='alice', visibility='private' where key='VAULT'`)
	for _, query := range []string{"", "?limit=1", "?order=rank&limit=1"} {
		path := "/api/v1/issues" + query
		alice := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		bob := dispatchRequest(t, handler, http.MethodGet, path, nil, "bob")
		if alice.Code != http.StatusOK || bob.Code != http.StatusOK ||
			strings.Contains(bob.Body.String(), privateTitle) || !strings.Contains(bob.Body.String(), publicTitle) {
			t.Errorf("%s: owner=%d %s, nonmember=%d %s", path, alice.Code, alice.Body.String(), bob.Code, bob.Body.String())
		}
		if query == "" {
			if !strings.Contains(alice.Body.String(), privateTitle) {
				t.Errorf("owner control lacks the private title: %s", alice.Body.String())
			}
		} else {
			owner := decodeBody[model.IssueSummaryPage](t, alice)
			other := decodeBody[model.IssueSummaryPage](t, bob)
			if owner.Total != 2 || other.Total != 1 {
				t.Errorf("%s counted owner=%d nonmember=%d, want 2 and 1", path, owner.Total, other.Total)
			}
		}
	}
}

func TestProjectIssueListHidesPrivateProjectBeforeValidatingFilters(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, "VAULT", "Private work", "Private issue notes")
	seedExec(t, database, "make VAULT private", `update projects set owner='alice', visibility='private' where key='VAULT'`)
	for _, query := range []string{
		"?updated_from=2026-12-21T00:00:00Z&updated_to=2026-12-20T00:00:00Z",
		"?priority=invalid",
		"?limit=invalid",
		"?unknown_filter=true",
	} {
		const path = "/api/v2/projects/"
		owner := dispatchRequest(t, handler, http.MethodGet, path+"VAULT/issues"+query, nil, "alice")
		hidden := dispatchRequest(t, handler, http.MethodGet, path+"VAULT/issues"+query, nil, "bob")
		missing := dispatchRequest(t, handler, http.MethodGet, path+"MISSING/issues"+query, nil, "bob")
		if owner.Code != http.StatusBadRequest || hidden.Code != http.StatusNotFound ||
			hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
			t.Errorf("%s: owner=%d %s, hidden=%d %s, missing=%d %s",
				query, owner.Code, owner.Body.String(), hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
		}
	}
}

func TestIssueReadsKeepPrivateProjectTitlesFromNonmembers(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	seedMember(t, database, deps, "bob", "full", "")
	const title = "Vault sextant calibration"
	issue := createInteractionIssue(t, handler, "VAULT", title, "Private issue notes")
	public := createInteractionIssue(t, handler, "OPEN", "Public parent", "Public issue notes")
	seedExec(t, database, "attach private child", `update issues set parent_key=$1 where key=$2`, public.Key, issue.Key)
	createReferenceAPIComment(t, handler, public.Key, "See dispatch://"+issue.Key)
	seedExec(t, database, "make VAULT private", `update projects set owner='alice', visibility='private' where key='VAULT'`)
	issuePath := "/api/v2/issues/" + issue.Key
	publicPath := "/api/v2/issues/" + public.Key

	for _, row := range []struct {
		name, path string
		direct     bool
	}{
		{"v1 direct", "/api/v1/issues/" + issue.Key, true},
		{"v1 summary", "/api/v1/issues/" + issue.Key + "/summary", true},
		{"v2 direct", issuePath, true},
		{"v2 direct without artifacts", issuePath + "?exclude=artifacts", true},
		{"v2 event log", issuePath + "/events", true},
		{"v1 event log", "/api/v1/issues/" + issue.Key + "/events", false},
		{"v2 issue list", "/api/v2/issues", false},
		{"v2 list by project", "/api/v2/issues?project=VAULT", false},
		{"v2 list by key", "/api/v2/issues?ref=" + issue.Key, false},
		{"v2 project issue list", "/api/v2/projects/VAULT/issues", false},
		{"v2 child list", "/api/v2/issues?parent=" + public.Key, false},
		{"v2 included children", publicPath + "?exclude=artifacts&include=children", false},
		{"v2 issue map", publicPath + "/map", false},
		{"v2 reference targets", "/api/v2/reference-targets?ref=" + url.QueryEscape("dispatch://"+issue.Key), false},
		{"v2 issue references", publicPath + "/references?relation=links", false},
		{"v2 search", "/api/v2/search-results?q=sextant&kind=issue", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			alice := dispatchRequest(t, handler, http.MethodGet, row.path, nil, "alice")
			bob := dispatchRequest(t, handler, http.MethodGet, row.path, nil, "bob")
			aliceHasTitle := strings.Contains(alice.Body.String(), title)
			bobHasTitle := strings.Contains(bob.Body.String(), title)
			t.Logf("GET %s: Alice HTTP %d title=%t; Bob HTTP %d title=%t",
				row.path, alice.Code, aliceHasTitle, bob.Code, bobHasTitle)
			if alice.Code != http.StatusOK || !aliceHasTitle {
				t.Errorf("positive control did not read the issue title: %s", alice.Body.String())
			}
			if row.path == "/api/v2/issues" && !strings.Contains(bob.Body.String(), "Public parent") {
				t.Errorf("nonmember list also dropped the public issue: %s", bob.Body.String())
			}
			if bobHasTitle || row.direct && bob.Code != http.StatusNotFound ||
				!row.direct && bob.Code != http.StatusOK && bob.Code != http.StatusNotFound {
				t.Errorf("nonmember response did not hide the private issue: HTTP %d, title=%t", bob.Code, bobHasTitle)
			}
			if row.direct {
				if bob.Code == http.StatusNotFound {
					missing := dispatchRequest(t, handler, http.MethodGet, strings.Replace(row.path, issue.Key, "VAULT-999", 1), nil, "bob")
					code, _ := refusalOf(t, bob)
					missingCode, _ := refusalOf(t, missing)
					if missing.Code != bob.Code || missingCode != code {
						t.Errorf("nonmember read answers %d %s; missing issue answers %d %s", bob.Code, code, missing.Code, missingCode)
					}
				}
				anon := dispatchRequest(t, handler, http.MethodGet, row.path, nil, "")
				anonHasTitle := strings.Contains(anon.Body.String(), title)
				t.Logf("GET %s: anonymous HTTP %d title=%t", row.path, anon.Code, anonHasTitle)
				if anon.Code != http.StatusUnauthorized || anonHasTitle {
					t.Errorf("anonymous read was not refused: HTTP %d, title=%t", anon.Code, anonHasTitle)
				}
			}
		})
	}

	t.Run("v1 references hide issue existence", func(t *testing.T) {
		path := "/api/v1/issues/" + issue.Key + "/references"
		alice := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		hidden := dispatchRequest(t, handler, http.MethodGet, path, nil, "bob")
		missing := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/VAULT-999/references", nil, "bob")
		if alice.Code != http.StatusOK || hidden.Code != http.StatusNotFound ||
			hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
			t.Errorf("references: owner=%d, hidden=%d %s, missing=%d %s",
				alice.Code, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
		}
	})

	t.Run("v1 read after access is revoked", func(t *testing.T) {
		const bob, carol = "bob@example.test", "carol@example.test"
		seedMember(t, database, deps, bob, "full", "VAULT")
		seedMember(t, database, deps, carol, "full", "VAULT")
		path := "/api/v1/issues/" + issue.Key
		before := dispatchRequest(t, handler, http.MethodGet, path, nil, bob)
		if before.Code != http.StatusOK || !strings.Contains(before.Body.String(), title) {
			t.Fatalf("Bob could not read before revocation: %d %s", before.Code, before.Body.String())
		}
		accessWrite(t, database, "remove Bob from VAULT's access list", func(tx pgx.Tx) error {
			_, _, err := access.RemovePrincipal(t.Context(), tx, deps.Events, "VAULT", access.PrincipalPerson, bob, model.BrowserActor("alice").Recorded())
			return err
		})
		after := dispatchRequest(t, handler, http.MethodGet, path, nil, bob)
		code, _ := refusalOf(t, after)
		if after.Code != http.StatusNotFound || code != "ISSUE_NOT_FOUND" || strings.Contains(after.Body.String(), title) {
			t.Errorf("Bob after revocation: %d %s", after.Code, after.Body.String())
		}
		remaining := dispatchRequest(t, handler, http.MethodGet, path, nil, carol)
		if remaining.Code != http.StatusOK || !strings.Contains(remaining.Body.String(), title) {
			t.Errorf("Carol after Bob's revocation: %d %s", remaining.Code, remaining.Body.String())
		}
	})
}

// GET /api/v2/issues/{key} answers blocks, the keys of the issues whose blocked_by names the
// issue, and comment_count, how many comments GET /api/v2/issues/{key}/comments lists, each
// where include= names it and never where it does not, with the values GET /api/v1/issues/{key}
// answers. An issue that blocks nothing and holds no comment answers blocks [] and comment_count
// 0 when they are named, where /api/v1 leaves the count out.
func TestTheV2IssueReadNamesWhatItBlocksAndCountsItsComments(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createReferenceAPIProject(t, handler, "BARV")
	blocker := createOutcomeIssue(t, handler, "BARV", "API: rate limit headers")
	waiting := createOutcomeIssue(t, handler, "BARV", "API: client retries on 429")
	if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+waiting, map[string]any{
		"blocked_by": []string{blocker},
	}, "alice"); patched.Code != http.StatusOK {
		t.Fatalf("block %s on %s: status=%d body=%s", waiting, blocker, patched.Code, patched.Body.String())
	}
	for _, body := range []string{"Which headers does the limit send?", "Retry-After and X-RateLimit-Remaining."} {
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+blocker+"/comments",
			map[string]any{"body": body}, "chen"); response.Code != http.StatusCreated {
			t.Fatalf("comment on %s: status=%d body=%s", blocker, response.Code, response.Body.String())
		}
	}
	read := func(path string) map[string]json.RawMessage {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		return decodeBody[map[string]json.RawMessage](t, response)
	}
	members := func(key string) (blocks []string, comments int) {
		t.Helper()
		answer := read("/api/v2/issues/" + key + "?" + url.Values{"include": {"blocks,comment_count"}}.Encode())
		raw, held := answer["blocks"]
		if !held {
			t.Fatalf("the /api/v2 read of %s with include=blocks carries no blocks: %v", key, answer)
		}
		if err := json.Unmarshal(raw, &blocks); err != nil || blocks == nil {
			t.Fatalf("the /api/v2 read of %s carries blocks %s, want a list: %v", key, raw, err)
		}
		raw, held = answer["comment_count"]
		if !held {
			t.Fatalf("the /api/v2 read of %s with include=comment_count carries no comment_count: %v", key, answer)
		}
		if err := json.Unmarshal(raw, &comments); err != nil {
			t.Fatalf("the /api/v2 read of %s carries comment_count %s: %v", key, raw, err)
		}
		return blocks, comments
	}

	blocks, comments := members(blocker)
	if !slices.Equal(blocks, []string{waiting}) || comments != 2 {
		t.Errorf("the /api/v2 read of %s answers blocks %v and comment_count %d, want [%s] and 2", blocker, blocks, comments, waiting)
	}
	v1 := decodeBody[struct {
		Blocks       []string `json:"blocks"`
		CommentCount int      `json:"comment_count"`
	}](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+blocker, nil, "alice"))
	if !slices.Equal(blocks, v1.Blocks) || comments != v1.CommentCount {
		t.Errorf("the /api/v2 read of %s answers blocks %v and comment_count %d, where /api/v1 answers %v and %d",
			blocker, blocks, comments, v1.Blocks, v1.CommentCount)
	}
	if blocks, comments := members(waiting); len(blocks) != 0 || comments != 0 {
		t.Errorf("the /api/v2 read of %s, which blocks nothing and holds no comment, answers blocks %v and comment_count %d, want [] and 0",
			waiting, blocks, comments)
	}
	for _, member := range []string{"blocks", "comment_count"} {
		if value, held := read("/api/v2/issues/" + blocker)[member]; held {
			t.Errorf("the /api/v2 read of %s with no include= carries %s %s, want none", blocker, member, value)
		}
	}
}

// GET /api/v2/search-results names the author of a comment's, a message's and an ask's hit, the
// actor that wrote it, as GET /api/v1/search does, and an issue's hit and a document's carry none.
func TestTheV2SearchNamesWhoWroteACommentAMessageAndAnAsk(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "SRCV", "Navigation instruments", "# Instruments\n\nThe astrolabe measures altitude.\n")
	written := func(path string, body map[string]any) string {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+path, body, "bob")
		if response.Code != http.StatusCreated {
			t.Fatalf("POST %s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
	}
	comment := written("/comments", map[string]any{"body": "Replace the sextant diagram."})
	message := written("/messages", map[string]any{"body": "Compass calibration done."})
	ask := written("/asks", map[string]any{"question": "Keep the quadrant?", "options": []map[string]string{{"label": "Yes"}}})
	for _, row := range []struct{ query, kind, id, author string }{
		{"sextant", "comment", comment, "bob"},
		{"compass", "message", message, "bob"},
		{"quadrant", "ask", ask, "bob"},
		{"instruments", "issue", issue.Key, ""},
		{"astrolabe", "document", issue.PrimaryArtifactID, ""},
	} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/search-results?"+url.Values{"q": {row.query}}.Encode(), nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("search %q: status=%d body=%s", row.query, response.Code, response.Body.String())
		}
		var hit *displaymodel.SearchResult
		for _, result := range decodeBody[searchResultsV2](t, response).Items {
			if result.Kind == row.kind && result.ID == row.id {
				hit = &result
			}
		}
		switch {
		case hit == nil:
			t.Errorf("search %q answered no %s %s: %s", row.query, row.kind, row.id, response.Body.String())
		case row.author == "" && hit.Author != nil:
			t.Errorf("the %s hit names the author %+v, want none", row.kind, *hit.Author)
		case row.author != "" && (hit.Author == nil || hit.Author.ID != row.author):
			t.Errorf("the %s hit names the author %+v, want %s, who wrote it", row.kind, hit.Author, row.author)
		}
	}
}

// GET /api/v2/going-actions serves an argument's bounds as its tool's spec states them, min
// and max, the ones GET /api/v1/going/catalogue serves: dispatch_issue_update's labels_add holds
// at most contracts.MaxIssueLabels labels, each 1 to contracts.IssueLabelMax characters, the
// bounds PATCH /api/v2/issues/{key} enforces, and its route argument, which states none, carries
// neither.
func TestTheV2CatalogueServesEachArgumentsBounds(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	argument := func(fields []toolspec.ToolField, name string) toolspec.ToolField {
		t.Helper()
		at := slices.IndexFunc(fields, func(field toolspec.ToolField) bool { return field.Name == name })
		if at < 0 {
			t.Fatalf("dispatch_issue_update takes no %s: %+v", name, fields)
		}
		return fields[at]
	}
	response := dispatchRequest(t, handler, http.MethodGet, goingActionsPath, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", goingActionsPath, response.Code, response.Body.String())
	}
	actions := decodeBody[page[goingActionV2]](t, response).Items
	at := slices.IndexFunc(actions, func(action goingActionV2) bool { return action.Action == "dispatch_issue_update" })
	if at < 0 {
		t.Fatalf("GET %s holds no dispatch_issue_update: %s", goingActionsPath, response.Body.String())
	}
	request := actions[at].Request
	bound := func(value *float64) float64 {
		if value == nil {
			return -1
		}
		return *value
	}
	labels := argument(request, "labels_add")
	if bound(labels.Min) != -1 || bound(labels.Max) != contracts.MaxIssueLabels || labels.Item == nil ||
		bound(labels.Item.Min) != 1 || bound(labels.Item.Max) != contracts.IssueLabelMax {
		t.Fatalf("labels_add carries min %v and max %v, each label %+v; want max %d, each label 1 to %d",
			labels.Min, labels.Max, labels.Item, contracts.MaxIssueLabels, contracts.IssueLabelMax)
	}
	if route := argument(request, "route"); route.Min != nil || route.Max != nil {
		t.Errorf("route, which states no bound, carries min %v and max %v, want neither", route.Min, route.Max)
	}

	v1 := dispatchRequest(t, handler, http.MethodGet, "/api/v1/going/catalogue", nil, "alice")
	if v1.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/going/catalogue: status=%d body=%s", v1.Code, v1.Body.String())
	}
	for _, action := range decodeBody[goingCatalogueBody](t, v1).Actions {
		if action.Action != "dispatch_issue_update" {
			continue
		}
		if served, want := argument(action.Request, "labels_add"), labels; bound(served.Max) != bound(want.Max) ||
			served.Item == nil || bound(served.Item.Max) != bound(want.Item.Max) || bound(served.Item.Min) != bound(want.Item.Min) {
			t.Errorf("/api/v1 serves labels_add %+v, /api/v2 %+v: want the same bounds", served, want)
		}
		return
	}
	t.Fatalf("GET /api/v1/going/catalogue holds no dispatch_issue_update")
}
