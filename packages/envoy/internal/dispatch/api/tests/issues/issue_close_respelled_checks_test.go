//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	closeWordsSentence = "The server answers https://x.test/__init__.py to each call."
	closeWordsNote     = "What the checks run on."
)

type closeWordsRig struct {
	*testserver.AfterMergeRig
	documents *docs.Service
}

func newCloseWordsRig(t *testing.T) *closeWordsRig {
	t.Helper()
	options, github := testserver.AfterMergeGitHubOptions(t, nil)
	options.Settle, options.BrowserPeers, options.DeferBlockIndexBlocks = time.Hour, true, 20
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
	return &closeWordsRig{
		AfterMergeRig: &testserver.AfterMergeRig{Handler: handler, Database: database, Github: github, Served: served},
		documents:     deps.Docs.(*docs.Service),
	}
}

func closeWordsVerification(attributes, sentence string) string {
	return closeWordsNote + "\n\n" +
		":::check{#k1 " + attributes + "}\n" + sentence + "\n:::\n\n" +
		apitest.CiCheckBlock("k2", attributes)
}

func (rig *closeWordsRig) passedIssue(t *testing.T, number int, verification, written, respelled string, later ...string) (issue, document string) {
	t.Helper()
	issue = rig.Issue(t, "Close with passed checks", verification)
	apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseRepo, number, apitest.HeadCommit, issue, "main", apitest.AfterMergeM)
	apitest.VerifyFixturePullRepository(t, rig.Database, apitest.CloseRepo, number)
	apitest.SettleIssue(t, rig.documents, issue)
	document = apitest.ReadResults(t, rig.Handler, issue).VerificationArtifactID
	for _, markdown := range later {
		number := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "verification.md", markdown).Version.Number
		another := pmdoc.RendererVersion - 1
		apitest.StoreVersionAs(t, rig.Database, document, number,
			strings.ReplaceAll(apitest.VersionText(t, rig.Database, document, number), written, respelled), &another)
	}
	if written != "" {
		apitest.RespellText(t, rig.Database, document, 1, written, respelled)
	}
	for _, check := range []string{"k1", "k2"} {
		rig.Record(t, issue, check, "tester", "pass", apitest.HeadCommit)
	}
	if err := rig.documents.Evict(t.Context(), document); err != nil {
		t.Fatal(err)
	}
	return issue, document
}

type closeWordsRoute struct {
	name, method string
	path         func(issue string) string
	body         func(t *testing.T, database *store.Store, issue string) map[string]any
}

var closeWordsRoutes = []closeWordsRoute{
	{"PUT state", http.MethodPut, apitest.IssueStatePath, func(*testing.T, *store.Store, string) map[string]any {
		return map[string]any{"state": "done"}
	}},
	{"PUT state, a dry run", http.MethodPut, apitest.IssueStatePath, func(*testing.T, *store.Store, string) map[string]any {
		return map[string]any{"state": "done", "dry_run": true}
	}},
	{"PATCH", http.MethodPatch, func(issue string) string { return "/api/v1/issues/" + issue }, func(*testing.T, *store.Store, string) map[string]any {
		return map[string]any{"status": "done"}
	}},
	{"POST close", http.MethodPost, func(issue string) string { return "/api/v2/issues/" + issue + "/close" }, func(t *testing.T, database *store.Store, issue string) map[string]any {
		return map[string]any{"request_id": uuid.NewString(), "expected_revision": apitest.ReadMarkedIssueState(t, database, issue).LastSeq}
	}},
}

func (rig *closeWordsRig) close(t *testing.T, route closeWordsRoute, issue string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, rig.Handler, route.method, route.path(issue), route.body(t, rig.Database, issue), "alice")
}

func (rig *closeWordsRig) requireClose(t *testing.T, route closeWordsRoute, issue string, closes bool) {
	t.Helper()
	response := rig.close(t, route, issue)
	if strings.Contains(response.Body.String(), "CLOSE_REVISION_STALE") {
		response = rig.close(t, route, issue)
	}
	if closes {
		apitest.RequireTaken(t, route.name+" closes the issue", response, http.StatusOK)
		return
	}
	requireCloseWaitsForK1(t, route.name, response)
}

func requireCloseWaitsForK1(t *testing.T, route string, response *httptest.ResponseRecorder) {
	t.Helper()
	if text := response.Body.String(); response.Code != http.StatusConflict || !strings.Contains(text, "k1 (") || strings.Contains(text, "k2 (") {
		t.Fatalf("%s = %d %s, want a refusal for the check k1 alone", route, response.Code, text)
	}
}

func (rig *closeWordsRig) typeOver(t *testing.T, peer *apitest.SyncedPeer, document, find, with string) {
	t.Helper()
	peer.Edit(t, func(tree *pmdoc.Node) error {
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			node.Text = strings.ReplaceAll(node.Text, find, with)
			return true
		})
		return nil
	})
	apitest.WaitForLiveText(t, rig.documents, document, with)
}

func TestACloseCountsAPassAsTheNextSettlementOfTheVerificationDoes(t *testing.T) {
	t.Parallel()
	rig := newCloseWordsRig(t)
	const (
		anotherSpelling = `each call\.`
		anotherReading  = `\_\_init\_\_`
	)
	if !pmdoc.FragmentReadsAs(strings.Replace(closeWordsSentence, "each call.", anotherSpelling, 1), closeWordsSentence) ||
		pmdoc.FragmentReadsAs(strings.Replace(closeWordsSentence, "__init__", anotherReading, 1), closeWordsSentence) {
		t.Fatal("want one stored sentence that reads as this build's and one that does not")
	}
	recorded := closeWordsVerification(apitest.CiCheckOrdinary, closeWordsSentence)
	quoted := strings.Replace(recorded, ":::check{#k1 "+apitest.CiCheckOrdinary+"}\n"+closeWordsSentence+"\n:::",
		"> :::check{#k1 "+apitest.CiCheckOrdinary+"}\n> "+closeWordsSentence+"\n> :::", 1)
	number := 30
	for _, test := range []struct {
		name, verification string
		written, respelled string
		open               bool
		find, with         string
		closes             bool
	}{
		{name: "another spelling, no edit", verification: recorded, written: "each call.", respelled: anotherSpelling, closes: true},
		{name: "another reading, no edit", verification: recorded, written: "__init__", respelled: anotherReading, closes: true},
		{name: "another spelling, an open room", verification: recorded, written: "each call.", respelled: anotherSpelling, open: true, closes: true},
		{name: "another reading, an open room", verification: recorded, written: "__init__", respelled: anotherReading, open: true, closes: true},
		{name: "another spelling, an edit of another block", verification: recorded, written: "each call.", respelled: anotherSpelling, open: true, find: "run on", with: "need", closes: true},
		{name: "another reading, an edit of another block", verification: recorded, written: "__init__", respelled: anotherReading, open: true, find: "run on", with: "need"},
		{name: "another spelling inside a quote, an edit of another block", verification: quoted, written: "each call.", respelled: anotherSpelling, open: true, find: "run on", with: "need"},
		{name: "another spelling, an edit of its words", verification: recorded, written: "each call.", respelled: anotherSpelling, open: true, find: "each call", with: "some calls"},
	} {
		for _, route := range closeWordsRoutes {
			number++
			t.Run(test.name+"/"+route.name, func(t *testing.T) {
				issue, document := rig.passedIssue(t, number, test.verification, test.written, test.respelled)
				if test.open {
					peer := apitest.ConnectBrowserPeer(t, rig.documents, document)
					defer peer.CloseAndWait(t)
					if test.find != "" {
						rig.typeOver(t, peer, document, test.find, test.with)
					}
				}
				rig.requireClose(t, route, issue, test.closes)
			})
		}
	}
	for _, route := range closeWordsRoutes {
		number++
		t.Run("another reading, a later version of another block, an open room/"+route.name, func(t *testing.T) {
			issue, document := rig.passedIssue(t, number, recorded, "__init__", anotherReading,
				strings.Replace(recorded, closeWordsNote, "What the checks now need.", 1))
			peer := apitest.ConnectBrowserPeer(t, rig.documents, document)
			defer peer.CloseAndWait(t)
			rig.requireClose(t, route, issue, true)
		})
		number++
		t.Run("another spelling, other branches since the pass, an open room/"+route.name, func(t *testing.T) {
			issue, document := rig.passedIssue(t, number, recorded, "each call.", anotherSpelling)
			branches := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "verification.md",
				closeWordsVerification(apitest.CiCheckOrdinary+` branches="legion/work"`, closeWordsSentence))
			apitest.RespellText(t, rig.Database, document, branches.Version.Number, "each call.", anotherSpelling)
			peer := apitest.ConnectBrowserPeer(t, rig.documents, document)
			defer peer.CloseAndWait(t)
			rig.requireClose(t, route, issue, true)
		})
	}
}

func TestACloseReadsTheWordsOfACheckThatNoIndexedVersionHolds(t *testing.T) {
	t.Parallel()
	rig := newCloseWordsRig(t)
	const edited = "The server answers some calls."
	recorded := closeWordsVerification(apitest.CiCheckOrdinary, closeWordsSentence)
	for number, route := range closeWordsRoutes {
		t.Run("a version not indexed yet/"+route.name, func(t *testing.T) {
			issue, document := rig.passedIssue(t, 80+number, recorded, "", "")
			apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "verification.md",
				closeWordsVerification(apitest.CiCheckOrdinary, edited)+"\n"+strings.Repeat("- An item.\n", 20))
			if indexed := apitest.BlockIndexVersion(t, rig.Database, document); indexed != nil {
				t.Fatalf("the block index stands at version %d, want it owed", *indexed)
			}
			rig.requireClose(t, route, issue, false)
		})
	}
	for number, test := range []struct {
		name string
		held bool
	}{
		{"an edit that only the open room holds", true},
		{"a stored edit that no version holds", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			issue, document := rig.passedIssue(t, 90+number, recorded, "", "")
			peer := apitest.ConnectBrowserPeer(t, rig.documents, document)
			defer peer.CloseAndWait(t)
			stored := func() int64 {
				return apitest.CountRows(t, rig.Database, `select count(*) from doc_updates where artifact_id = $1`, document)
			}
			before := stored()
			if test.held {
				appends, err := rig.Database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = appends.Rollback(context.Background()) }()
				if _, err := appends.Exec(t.Context(), `select pg_advisory_xact_lock(hashtext($1))`, document); err != nil {
					t.Fatalf("hold the appends of the document: %v", err)
				}
			}
			rig.typeOver(t, peer, document, "each call", "some calls")
			if !test.held {
				testwait.Eventually(t, "the edit to be stored", func() bool { return stored() > before })
			} else if now := stored(); now != before {
				t.Fatalf("the document has %d stored updates, want the %d from before the edit", now, before)
			}
			blockers := apitest.DecodeBody[struct {
				Blockers []struct {
					Keys []string `json:"keys"`
				} `json:"blockers"`
			}](t, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues/"+issue+"/close", nil, "alice")).Blockers
			var keys []string
			for _, blocker := range blockers {
				keys = append(keys, blocker.Keys...)
			}
			if !slices.Equal(keys, []string{"k1"}) {
				t.Fatalf("the close waits for %v, want the check k1 alone", keys)
			}
			for _, route := range closeWordsRoutes {
				if route.name == "PATCH" {
					requireCloseWaitsForK1(t, route.name, rig.close(t, route, issue))
				}
			}
		})
	}
}
