//go:build testhooks

package issuestate_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	closeWordsSentence        = "The server answers https://x.test/__init__.py to each call."
	closeWordsReworded        = "The server answers https://x.test/__init__.py at each call."
	closeWordsNote            = "What the checks run on."
	closeWordsAnotherSpelling = `each call\.`
	closeWordsAnotherReading  = `\_\_init\_\_`
)

var (
	closeWordsAnotherBlock = [][2]string{{"run on", "need"}}
	closeWordsUndone       = [][2]string{{"run on", "read first"}, {"read first", "run on"}}
	closeWordsTypedBack    = [][2]string{{"at each call", "to each call"}}
)

func closeWordsVerification(attributes, sentence string) string {
	return closeWordsNote + "\n\n" +
		":::check{#k1 " + attributes + "}\n" + sentence + "\n:::\n\n" +
		apitest.CiCheckBlock("k2", attributes)
}

func closeWordsQuoted() string {
	check := ":::check{#k1 " + apitest.CiCheckOrdinary + "}\n" + closeWordsSentence + "\n:::"
	return strings.Replace(closeWordsVerification(apitest.CiCheckOrdinary, closeWordsSentence), check,
		"> "+strings.ReplaceAll(check, "\n", "\n> "), 1)
}

func closeWordsCited() string {
	return closeWordsVerification(apitest.CiCheckOrdinary, closeWordsSentence+"[^1]") + "\n[^1]: The list of calls.\n"
}

type closeWordsRig struct {
	*testserver.AfterMergeRig
	documents *docs.Service
}

func newCloseWordsRig(t *testing.T) *closeWordsRig {
	t.Helper()
	options, github := testserver.AfterMergeGitHubOptions(t, nil)
	options.Settle, options.BrowserPeers, options.DeferBlockIndexBlocks = time.Hour, true, 20
	options.CiRecord = apitest.NewCIRecordRig(t)
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
	apitest.DeliverCIRuns(t, options.CiRecord, apitest.CloseRepo, apitest.HeadCommit,
		[]map[string]any{apitest.CompletedRun(14, apitest.CiCheckRun, "success")})
	return &closeWordsRig{
		AfterMergeRig: &testserver.AfterMergeRig{Handler: handler, Database: database, Github: github, Served: served},
		documents:     deps.Docs.(*docs.Service),
	}
}

func (rig *closeWordsRig) passedIssue(t *testing.T, number int, verification, written, respelled string, later ...string) (issue, document string) {
	t.Helper()
	return rig.issueWithResult(t, number, "pass", verification, written, respelled, later...)
}

func (rig *closeWordsRig) issueWithResult(t *testing.T, number int, verdict, verification, written, respelled string, later ...string) (issue, document string) {
	t.Helper()
	issue = rig.Issue(t, "Close with passed checks", verification)
	apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseRepo, number, apitest.HeadCommit, issue, "main", apitest.AfterMergeM)
	apitest.VerifyFixturePullRepository(t, rig.Database, apitest.CloseRepo, number)
	apitest.SettleIssue(t, rig.documents, issue)
	document = apitest.ReadResults(t, rig.Handler, issue).VerificationArtifactID
	for _, markdown := range later {
		number := rig.upload(t, issue, markdown)
		another := pmdoc.RendererVersion - 1
		apitest.StoreVersionAs(t, rig.Database, document, number,
			strings.ReplaceAll(apitest.VersionText(t, rig.Database, document, number), written, respelled), &another)
	}
	if written != "" {
		apitest.RespellText(t, rig.Database, document, 1, written, respelled)
	}
	if verdict != "" {
		rig.Record(t, issue, "k1", "tester", verdict, apitest.HeadCommit)
	}
	rig.Record(t, issue, "k2", "tester", "pass", apitest.HeadCommit)
	rig.evict(t, document)
	return issue, document
}

func (rig *closeWordsRig) upload(t *testing.T, issue, markdown string) int {
	t.Helper()
	return apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "verification.md", markdown).Version.Number
}

func (rig *closeWordsRig) uploadRespelled(t *testing.T, issue, document, markdown string) {
	t.Helper()
	apitest.RespellText(t, rig.Database, document, rig.upload(t, issue, markdown), "each call.", closeWordsAnotherSpelling)
}

func (rig *closeWordsRig) uploadBackRespelled(t *testing.T, issue, document string) {
	t.Helper()
	rig.upload(t, issue, closeWordsVerification(apitest.CiCheckOrdinary, closeWordsReworded))
	rig.uploadRespelled(t, issue, document, closeWordsVerification(apitest.CiCheckOrdinary, closeWordsSentence))
}

func (rig *closeWordsRig) evict(t *testing.T, document string) {
	t.Helper()
	if err := rig.documents.Evict(t.Context(), document); err != nil {
		t.Fatal(err)
	}
}

type closeWordsRoute struct {
	name, method string
	path         func(issue string) string
	body         func(t *testing.T, database *store.Store, issue string) map[string]any
}

var closeWordsPut = closeWordsRoute{"PUT state", http.MethodPut, apitest.IssueStatePath, func(*testing.T, *store.Store, string) map[string]any {
	return map[string]any{"state": "done"}
}}

var closeWordsRoutes = []closeWordsRoute{
	closeWordsPut,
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

var (
	closeWordsEveryRoute = []string{"PUT state", "PUT state, a dry run", "PATCH", "POST close"}
	closeWordsReadsAsIs  = []string{"PUT state, a dry run", "PATCH"}
	closeWordsAllButPut  = []string{"PUT state, a dry run", "PATCH", "POST close"}
)

func (rig *closeWordsRig) close(t *testing.T, route closeWordsRoute, issue string) *httptest.ResponseRecorder {
	t.Helper()
	response := apitest.DispatchRequest(t, rig.Handler, route.method, route.path(issue), route.body(t, rig.Database, issue), "alice")
	if strings.Contains(response.Body.String(), "CLOSE_REVISION_STALE") {
		response = apitest.DispatchRequest(t, rig.Handler, route.method, route.path(issue), route.body(t, rig.Database, issue), "alice")
	}
	return response
}

func (rig *closeWordsRig) requireClose(t *testing.T, route closeWordsRoute, issue string, closes bool) {
	t.Helper()
	response := rig.close(t, route, issue)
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

func (rig *closeWordsRig) typeEach(t *testing.T, peer *apitest.SyncedPeer, document string, edits [][2]string) {
	t.Helper()
	for _, edit := range edits {
		rig.typeOver(t, peer, document, edit[0], edit[1])
	}
}

func (rig *closeWordsRig) setAttribute(t *testing.T, peer *apitest.SyncedPeer, document, name, value string, checks ...string) {
	t.Helper()
	peer.Edit(t, func(tree *pmdoc.Node) error {
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if slices.Contains(checks, node.ID()) {
				node.Attrs.Block[name] = value
			}
			return true
		})
		return nil
	})
	apitest.WaitForLiveText(t, rig.documents, document, name+`="`+value+`"`)
}

// The rows of TestACloseCountsAPassOnlyForTheWordsOfItsCheck run in four parts, each part the rows of
// one route of closeWordsRoutes on a rig of its own, beside the other parts: on one rig the 80 rows
// ran one after another, past the 60 s that a case may take.
func TestACloseCountsAPassOnlyForTheWordsOfItsCheckPart1(t *testing.T) {
	t.Parallel()
	requireCloseWordsOfItsCheckPart(t, 1)
}

func TestACloseCountsAPassOnlyForTheWordsOfItsCheckPart2(t *testing.T) {
	t.Parallel()
	requireCloseWordsOfItsCheckPart(t, 2)
}

func TestACloseCountsAPassOnlyForTheWordsOfItsCheckPart3(t *testing.T) {
	t.Parallel()
	requireCloseWordsOfItsCheckPart(t, 3)
}

func TestACloseCountsAPassOnlyForTheWordsOfItsCheckPart4(t *testing.T) {
	t.Parallel()
	requireCloseWordsOfItsCheckPart(t, 4)
}

// closeWordsParts is the count of the functions TestACloseCountsAPassOnlyForTheWordsOfItsCheckPartN
// above, one for each route of closeWordsRoutes. A route added there needs a part function added
// here and this count raised; requireCloseWordsOfItsCheckPart refuses a count that is not the
// routes', but it cannot see a part function that is missing.
const closeWordsParts = 4

// requireCloseWordsOfItsCheckPart runs every row of TestACloseCountsAPassOnlyForTheWordsOfItsCheck
// on closeWordsRoutes[part-1], the part's route.
func requireCloseWordsOfItsCheckPart(t *testing.T, part int) {
	if len(closeWordsRoutes) != closeWordsParts {
		t.Fatalf("closeWordsRoutes holds %d routes, want one for each of the %d parts", len(closeWordsRoutes), closeWordsParts)
	}
	rig := newCloseWordsRig(t)
	if !pmdoc.FragmentReadsAs(strings.Replace(closeWordsSentence, "each call.", closeWordsAnotherSpelling, 1), closeWordsSentence) ||
		pmdoc.FragmentReadsAs(strings.Replace(closeWordsSentence, "__init__", closeWordsAnotherReading, 1), closeWordsSentence) {
		t.Fatal("want one stored sentence that reads as this build's and one that does not")
	}
	const spelling, reading = closeWordsAnotherSpelling, closeWordsAnotherReading
	recorded := closeWordsVerification(apitest.CiCheckOrdinary, closeWordsSentence)
	reworded := closeWordsVerification(apitest.CiCheckOrdinary, closeWordsReworded)
	branched := closeWordsVerification(apitest.CiCheckOrdinary+` branches="legion/work"`, closeWordsSentence)
	otherBranches := func(t *testing.T, issue, document string) { rig.uploadRespelled(t, issue, document, branched) }
	// Each row keeps the pull request number it had when every route ran on one rig.
	number := 30
	for _, test := range []struct {
		name, verification string
		written, respelled string
		later              []string
		change             func(t *testing.T, issue, document string)
		open, settled      bool
		edits              [][2]string
		refuses            []string
	}{
		{name: "another spelling, no edit", verification: recorded, written: "each call.", respelled: spelling},
		{name: "another reading, no edit", verification: recorded, written: "__init__", respelled: reading},
		{name: "another spelling, an open room", verification: recorded, written: "each call.", respelled: spelling, open: true},
		{name: "another reading, an open room", verification: recorded, written: "__init__", respelled: reading, open: true},
		{name: "another spelling, an edit of another block", verification: recorded, written: "each call.", respelled: spelling, open: true, edits: closeWordsAnotherBlock},
		{name: "another reading, an edit of another block", verification: recorded, written: "__init__", respelled: reading, open: true, edits: closeWordsAnotherBlock, refuses: closeWordsEveryRoute},
		{name: "another spelling inside a quote, an edit of another block", verification: closeWordsQuoted(), written: "each call.", respelled: spelling, open: true, edits: closeWordsAnotherBlock, refuses: closeWordsEveryRoute},
		{name: "an edit of its words", verification: recorded, open: true, edits: [][2]string{{"each call", "some calls"}}, refuses: closeWordsEveryRoute},
		{name: "another spelling, an edit of its words", verification: recorded, written: "each call.", respelled: spelling, open: true, edits: [][2]string{{"each call", "some calls"}}, refuses: closeWordsEveryRoute},
		{name: "another spelling inside a quote, an undone edit", verification: closeWordsQuoted(), written: "each call.", respelled: spelling, open: true, edits: closeWordsUndone},
		{name: "another spelling inside a quote, an undone edit that is settled", verification: closeWordsQuoted(), written: "each call.", respelled: spelling, open: true, edits: closeWordsUndone, settled: true},
		{name: "another spelling citing a footnote, an undone edit", verification: closeWordsCited(), written: "each call.", respelled: spelling, open: true, edits: closeWordsUndone},
		{name: "another reading, a later version of another block, an open room", verification: recorded, written: "__init__", respelled: reading,
			later: []string{strings.Replace(recorded, closeWordsNote, "What the checks now need.", 1)}, open: true},
		{name: "another spelling, other branches since the pass, an open room", verification: recorded, written: "each call.", respelled: spelling,
			change: otherBranches, open: true},
		{name: "other words since the pass, typed back", verification: recorded,
			change: func(t *testing.T, issue, _ string) { rig.upload(t, issue, reworded) }, open: true, edits: closeWordsTypedBack, refuses: closeWordsReadsAsIs},
		{name: "other words since the pass, uploaded back in another spelling, an edit of another block", verification: recorded,
			change: rig.uploadBackRespelled, open: true, edits: closeWordsAnotherBlock, refuses: closeWordsReadsAsIs},
		{name: "other words since the pass, uploaded back in another spelling, an open room", verification: recorded,
			change: rig.uploadBackRespelled, open: true, refuses: closeWordsAllButPut},
		{name: "other branches since the pass, in another spelling, an edit of another block", verification: recorded,
			change: otherBranches, open: true, edits: closeWordsAnotherBlock, refuses: closeWordsAllButPut},
	} {
		for index, route := range closeWordsRoutes {
			number++
			if index != part-1 {
				continue
			}
			number := number
			t.Run(test.name+"/"+route.name, func(t *testing.T) {
				t.Parallel()
				issue, document := rig.passedIssue(t, number, test.verification, test.written, test.respelled, test.later...)
				if test.change != nil {
					test.change(t, issue, document)
				}
				if test.open {
					peer := apitest.ConnectBrowserPeer(t, rig.documents, document)
					defer peer.CloseAndWait(t)
					rig.typeEach(t, peer, document, test.edits)
					if test.settled {
						apitest.SettleIssue(t, rig.documents, issue)
						peer.CloseAndWait(t)
						rig.evict(t, document)
						if versions := apitest.DocumentVersions(t, rig.Handler, document); len(versions) != 1 {
							t.Fatalf("the document has %d versions after its settlement, want the one from before the edit", len(versions))
						}
					}
				}
				rig.requireClose(t, route, issue, !slices.Contains(test.refuses, route.name))
			})
		}
	}
	for index, route := range closeWordsRoutes {
		for _, edit := range []string{"no edit", "an edit of another block"} {
			number++
			if index != part-1 {
				continue
			}
			number := number
			t.Run("another spelling, a failed result, "+edit+"/"+route.name, func(t *testing.T) {
				t.Parallel()
				issue, document := rig.issueWithResult(t, number, "fail", recorded, "each call.", spelling)
				if edit != "no edit" {
					peer := apitest.ConnectBrowserPeer(t, rig.documents, document)
					defer peer.CloseAndWait(t)
					rig.typeEach(t, peer, document, closeWordsAnotherBlock)
				}
				want := "k1 (no, fail)"
				if route.name == "POST close" {
					want = `"CLOSE_CHECK_FAILED"`
				}
				if response := rig.close(t, route, issue); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), want) {
					t.Fatalf("%s = %d %s, want a refusal with %s", route.name, response.Code, response.Body, want)
				}
			})
		}
	}
}

func TestAPutComparesTheWordsOfASettledOpenDocumentThroughTheIndex(t *testing.T) {
	t.Parallel()
	rig := newCloseWordsRig(t)
	recorded := closeWordsVerification(apitest.CiCheckOrdinary, closeWordsSentence)
	uploadedBackUnindexed := func(between string) func(t *testing.T, issue, document string) {
		return func(t *testing.T, issue, document string) {
			rig.upload(t, issue, between)
			rig.upload(t, issue, recorded+"\n"+strings.Repeat("- An item.\n", 20))
			if version := apitest.BlockIndexVersion(t, rig.Database, document); version != nil {
				t.Fatalf("the block index stands at version %d, want it owed", *version)
			}
		}
	}
	indexed := func(t *testing.T, _, document string) {
		if _, err := rig.documents.ReconcileBlockIndex(t.Context(), docs.BlockIndexCursors{}, nil); err != nil {
			t.Fatalf("index the documents that owe it: %v", err)
		}
		if apitest.BlockIndexVersion(t, rig.Database, document) == nil {
			t.Fatal("the document still owes its index after the pass")
		}
	}
	recordedAgain := func(t *testing.T, issue, _ string) {
		rig.Record(t, issue, "k1", "tester", "pass", apitest.HeadCommit)
	}
	for number, test := range []struct {
		name           string
		change, wayOut func(t *testing.T, issue, document string)
	}{
		{"other words since the pass, uploaded back and not indexed yet",
			uploadedBackUnindexed(closeWordsVerification(apitest.CiCheckOrdinary, closeWordsReworded)), indexed},
		{"a check removed since the pass, uploaded back and not indexed yet",
			uploadedBackUnindexed(closeWordsNote + "\n\n" + apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary)), indexed},
		{"other words since the pass, uploaded back in another spelling", rig.uploadBackRespelled, recordedAgain},
		{"other branches since the pass, in another spelling", func(t *testing.T, issue, document string) {
			rig.uploadRespelled(t, issue, document, closeWordsVerification(apitest.CiCheckOrdinary+` branches="legion/work"`, closeWordsSentence))
		}, recordedAgain},
	} {
		t.Run(test.name, func(t *testing.T) {
			issue, document := rig.passedIssue(t, 230+number, recorded, "", "")
			test.change(t, issue, document)
			peer := apitest.ConnectBrowserPeer(t, rig.documents, document)
			defer peer.CloseAndWait(t)
			apitest.SettleIssue(t, rig.documents, issue)
			rig.requireClose(t, closeWordsPut, issue, false)
			test.wayOut(t, issue, document)
			rig.requireClose(t, closeWordsPut, issue, true)
		})
	}
}

func TestACloseCountsAPassOnlyForTheApprovedWordsOfItsCheck(t *testing.T) {
	t.Parallel()
	rig := newCloseWordsRig(t)
	for number, route := range closeWordsRoutes {
		t.Run(route.name, func(t *testing.T) {
			issue, document := rig.passedIssue(t, 1+number, closeWordsVerification(apitest.CiCheckOrdinary, closeWordsSentence), "", "")
			if _, err := rig.Database.Pool.Exec(t.Context(), `update projects set gated_steps = '{spec}' where key = $1`, apitest.AfterMergeProject); err != nil {
				t.Fatal(err)
			}
			approved := rig.upload(t, issue, closeWordsVerification(apitest.CiCheckOrdinary, closeWordsReworded))
			apitest.ApproveVersion(t, rig.Handler, document, "alice", approved)
			peer := apitest.ConnectBrowserPeer(t, rig.documents, document)
			defer peer.CloseAndWait(t)
			rig.typeEach(t, peer, document, closeWordsTypedBack)
			rig.requireClose(t, route, issue, false)
		})
	}
}

func TestACloseReadsTheJobOfACheckThatAnEditChanged(t *testing.T) {
	t.Parallel()
	rig := newCloseWordsRig(t)
	number := 130
	for _, test := range []struct {
		name, attributes, verdict string
		edit                      func(t *testing.T, peer *apitest.SyncedPeer, document string)
		closes                    bool
	}{
		{"a job that passes, no recorded result", apitest.CiCheckKept, "", func(t *testing.T, peer *apitest.SyncedPeer, document string) {
			rig.typeOver(t, peer, document, "each call", "some calls")
		}, true},
		{"a job that passes, named after a recorded fail", apitest.CiCheckOrdinary, "fail", func(t *testing.T, peer *apitest.SyncedPeer, document string) {
			rig.setAttribute(t, peer, document, "ci_check", apitest.CiCheckRun, "k1")
		}, false},
	} {
		for _, route := range closeWordsRoutes {
			number++
			t.Run(test.name+"/"+route.name, func(t *testing.T) {
				verification := strings.Replace(closeWordsVerification(apitest.CiCheckOrdinary, closeWordsSentence),
					"#k1 "+apitest.CiCheckOrdinary, "#k1 "+test.attributes, 1)
				issue, document := rig.issueWithResult(t, number, test.verdict, verification, "", "")
				peer := apitest.ConnectBrowserPeer(t, rig.documents, document)
				defer peer.CloseAndWait(t)
				test.edit(t, peer, document)
				rig.requireClose(t, route, issue, test.closes)
			})
		}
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
			rig.upload(t, issue, closeWordsVerification(apitest.CiCheckOrdinary, edited)+"\n"+strings.Repeat("- An item.\n", 20))
			if indexed := apitest.BlockIndexVersion(t, rig.Database, document); indexed != nil {
				t.Fatalf("the block index stands at version %d, want it owed", *indexed)
			}
			rig.requireClose(t, route, issue, false)
		})
	}
	waitsForK1 := []string{"k1"}
	for number, test := range []struct {
		name         string
		verification string
		respelled    bool
		reworded     string
		edits        [][2]string
		held         bool
		waits        []string
	}{
		{name: "an edit that only the open room holds", verification: recorded, edits: [][2]string{{"each call", "some calls"}}, held: true, waits: waitsForK1},
		{name: "a stored edit that no version holds", verification: recorded, edits: [][2]string{{"each call", "some calls"}}, waits: waitsForK1},
		{name: "an undone edit that only the open room holds", verification: closeWordsQuoted(), respelled: true, edits: closeWordsUndone, held: true},
		{name: "words typed back that only the open room holds", verification: recorded,
			reworded: closeWordsVerification(apitest.CiCheckOrdinary, closeWordsReworded), edits: closeWordsTypedBack, held: true, waits: waitsForK1},
	} {
		t.Run(test.name, func(t *testing.T) {
			written, respelled := "", ""
			if test.respelled {
				written, respelled = "each call.", closeWordsAnotherSpelling
			}
			issue, document := rig.passedIssue(t, 90+number, test.verification, written, respelled)
			if test.reworded != "" {
				rig.upload(t, issue, test.reworded)
			}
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
			rig.typeEach(t, peer, document, test.edits)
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
			if !slices.Equal(keys, test.waits) {
				t.Fatalf("the close waits for %v, want %v", keys, test.waits)
			}
			if test.waits == nil {
				return
			}
			for _, route := range closeWordsRoutes {
				if route.name != "PUT state" {
					requireCloseWaitsForK1(t, route.name, rig.close(t, route, issue))
				}
			}
		})
	}
}

func TestACloseTakesACheckFromTheIndexOrCountsNoResultForIt(t *testing.T) {
	t.Parallel()
	rig := newCloseWordsRig(t)
	recorded := closeWordsVerification(apitest.CiCheckOrdinary, closeWordsSentence)
	reworded := closeWordsVerification(apitest.CiCheckOrdinary, closeWordsReworded)
	quoted, cited, items := closeWordsQuoted(), closeWordsCited(), "\n"+strings.Repeat("- An item.\n", 20)
	number := 0
	for _, test := range []struct {
		name, verification string
		anotherReading     bool
		uploads            []string
		owed               bool
		edits              [][2]string
		branches           string
		writes             bool
		moves              bool
		movesRespelled     bool
	}{
		{name: "no edit", verification: recorded},
		{name: "an edit of another block", verification: recorded, edits: closeWordsAnotherBlock, writes: true},
		{name: "an undone edit", verification: recorded, edits: closeWordsUndone},
		{name: "a quoted check, no edit", verification: quoted},
		{name: "a quoted check, an edit of another block", verification: quoted, edits: closeWordsAnotherBlock, writes: true, movesRespelled: true},
		{name: "a quoted check, an undone edit", verification: quoted, edits: closeWordsUndone},
		{name: "a check citing a footnote, no edit", verification: cited},
		{name: "a check citing a footnote, an edit of another block", verification: cited, edits: closeWordsAnotherBlock, writes: true, movesRespelled: true},
		{name: "a check citing a footnote, an undone edit", verification: cited, edits: closeWordsUndone},
		{name: "a typed address, no edit", verification: recorded, anotherReading: true},
		{name: "a typed address, an edit of another block", verification: recorded, anotherReading: true, edits: closeWordsAnotherBlock, writes: true, movesRespelled: true},
		{name: "a typed address, an undone edit", verification: recorded, anotherReading: true, edits: closeWordsUndone, movesRespelled: true},
		{name: "an edited check", verification: recorded, edits: [][2]string{{"each call", "some calls"}}, writes: true, moves: true, movesRespelled: true},
		{name: "a check whose branches are edited", verification: recorded, branches: "legion/work", writes: true, movesRespelled: true},
		{name: "words uploaded back, no edit", verification: recorded, uploads: []string{reworded, recorded}},
		{name: "words uploaded back, an edit of another block", verification: recorded, uploads: []string{reworded, recorded}, edits: closeWordsAnotherBlock, writes: true},
		{name: "words typed back", verification: recorded, uploads: []string{reworded}, edits: closeWordsTypedBack, writes: true, moves: true, movesRespelled: true},
		{name: "a version not indexed yet", verification: recorded, uploads: []string{recorded + items}, owed: true},
		{name: "a version not indexed yet with other words", verification: recorded, uploads: []string{reworded + items}, owed: true, moves: true, movesRespelled: true},
	} {
		for _, respell := range []bool{false, true} {
			number++
			spelling := "this build's spelling"
			if respell {
				spelling = "another spelling"
			}
			t.Run(test.name+"/"+spelling, func(t *testing.T) {
				written, respelled := "each call.", closeWordsAnotherSpelling
				if test.anotherReading {
					written, respelled = "__init__", closeWordsAnotherReading
				}
				if !respell {
					written, respelled = "", ""
				}
				issue, document := rig.passedIssue(t, number, test.verification, written, respelled)
				version := 1
				for _, markdown := range test.uploads {
					version = rig.upload(t, issue, markdown)
					if respell && !test.owed {
						apitest.RespellText(t, rig.Database, document, version, written, respelled)
					}
				}
				if test.edits != nil || test.branches != "" {
					peer := apitest.ConnectBrowserPeer(t, rig.documents, document)
					defer peer.CloseAndWait(t)
					rig.typeEach(t, peer, document, test.edits)
					if test.branches != "" {
						rig.setAttribute(t, peer, document, "branches", test.branches, "k1", "k2")
					}
				}

				indexed, err := checkkit.LiveCheckBlocks(t.Context(), rig.Database.Pool, rig.documents, document, nil)
				if err != nil {
					t.Fatal(err)
				}
				if test.moves || respell && test.movesRespelled {
					indexed[0].Version, indexed[0].SHA256 = 0, ""
				}
				counted, err := issuekit.LiveCloseChecksForTest(t.Context(), rig.Database.Pool, rig.documents, document)
				if err != nil {
					t.Fatal(err)
				}
				if got, want := closeWordsStamps(counted), closeWordsStamps(indexed); !slices.Equal(got, want) {
					t.Errorf("a close reads the checks at %v, want %v", got, want)
				}
				if test.owed {
					return
				}

				markdown, err := rig.documents.Text(t.Context(), document)
				if err != nil {
					t.Fatal(err)
				}
				writes := test.writes || respell && test.movesRespelled
				if writes {
					version++
				}
				prepared, err := checkkit.PreparedCloseChecksForTest(t.Context(), rig.Database.Pool, document, markdown, version)
				if err != nil {
					t.Fatal(err)
				}
				if response := rig.close(t, closeWordsPut, issue); response.Code != http.StatusOK {
					requireCloseWaitsForK1(t, closeWordsPut.name, response)
					apitest.SettleIssue(t, rig.documents, issue)
				}
				if versions := apitest.DocumentVersions(t, rig.Handler, document); len(versions) != version {
					t.Fatalf("the document has %d versions after the close, want %d", len(versions), version)
				}
				rows, err := rig.Database.Pool.Query(t.Context(), `
					select block_id || '@' || changed_version || ' ' || text_sha256 from document_blocks
					where artifact_id = $1 and type = 'check' order by block_id`, document)
				if err != nil {
					t.Fatal(err)
				}
				stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				got := closeWordsStamps(prepared)
				if !writes {
					for i := range got {
						got[i], _, _ = strings.Cut(got[i], " ")
						stored[i], _, _ = strings.Cut(stored[i], " ")
					}
				}
				if !slices.Equal(got, stored) {
					t.Errorf("a close that prepares the document reads its checks at %v, want %v, as the index then holds them", got, stored)
				}
			})
		}
	}
}

type indexReads struct {
	core.Queryer
	read         int
	beforeSecond func()
}

func (reads *indexReads) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "from document_blocks ") {
		if reads.read++; reads.read == 2 {
			reads.beforeSecond()
		}
	}
	return reads.Queryer.Query(ctx, sql, args...)
}

func TestACloseTakesACheckFromOneReadingOfTheIndex(t *testing.T) {
	t.Parallel()
	rig := newCloseWordsRig(t)
	issue, document := rig.passedIssue(t, 1, closeWordsVerification(apitest.CiCheckOrdinary, closeWordsSentence), "", "")
	version := rig.upload(t, issue, closeWordsVerification(apitest.CiCheckOrdinary, closeWordsReworded)+"\n"+strings.Repeat("- An item.\n", 20))
	another := pmdoc.RendererVersion - 1
	apitest.StoreVersionAs(t, rig.Database, document, version, apitest.VersionText(t, rig.Database, document, version), &another)
	if indexed := apitest.BlockIndexVersion(t, rig.Database, document); indexed != nil {
		t.Fatalf("the block index stands at version %d, want it owed", *indexed)
	}
	reads := &indexReads{Queryer: rig.Database.Pool, beforeSecond: func() {
		testserver.ReconcileBlockIndexPass(t, core.Deps{Docs: rig.documents})
		apitest.RequireIndexedAt(t, rig.Database, document, version)
	}}
	checks, err := issuekit.LiveCloseChecksForTest(t.Context(), reads, rig.documents, document)
	if err != nil {
		t.Fatal(err)
	}
	if reads.read < 2 {
		t.Fatalf("the close read the block index %d times, want the owed index to land before a second read", reads.read)
	}
	if got, want := closeWordsStamps(checks)[0], "k1@0 "; got != want {
		t.Errorf("a close reads the reworded check at %q, want %q: its pass is for the words of version 1", got, want)
	}
}

func closeWordsStamps(checks []displaymodel.CheckBlock) []string {
	stamps := make([]string, len(checks))
	for i, check := range checks {
		stamps[i] = fmt.Sprintf("%s@%d %s", check.BlockID, check.Version, check.SHA256)
	}
	return stamps
}
