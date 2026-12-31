//go:build testhooks

package issues_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
	prof      *closeCountsProfiler
}

func newCloseWordsRig(t *testing.T) *closeWordsRig {
	t.Helper()
	return newProfiledCloseWordsRig(t, nil)
}

func newProfiledCloseWordsRig(t *testing.T, prof *closeCountsProfiler) *closeWordsRig {
	t.Helper()
	rig := &closeWordsRig{prof: prof}
	var (
		options testserver.TestServerOptions
		github  *apitest.AfterMergeGitHub
	)
	rig.step("rig.options", func() { options, github = testserver.AfterMergeGitHubOptions(t, nil) })
	options.Settle, options.BrowserPeers, options.DeferBlockIndexBlocks = time.Hour, true, 20
	options.CiRecord = apitest.NewCIRecordRig(t)
	if prof != nil {
		options.Logger = slog.New(closeCountsLog{Handler: apitest.TestServerLogger(t).Handler(), p: prof})
	}
	var deps core.Deps
	rig.step("rig.server", func() {
		handler, database, built, served := testserver.NewRegisteredTestServer(t, options)
		deps = built
		rig.AfterMergeRig = &testserver.AfterMergeRig{Handler: handler, Database: database, Github: github, Served: served}
	})
	if prof != nil {
		rig.Handler = closeCountsHandler{next: rig.Handler, p: prof}
	}
	rig.step("rig.ci_runs", func() {
		apitest.DeliverCIRuns(t, options.CiRecord, apitest.CloseRepo, apitest.HeadCommit,
			[]map[string]any{apitest.CompletedRun(14, apitest.CiCheckRun, "success")})
	})
	rig.documents = deps.Docs.(*docs.Service)
	return rig
}

func (rig *closeWordsRig) step(name string, f func()) {
	if rig.prof == nil {
		f()
		return
	}
	rig.prof.runStep(name, f)
}

func (rig *closeWordsRig) passedIssue(t *testing.T, number int, verification, written, respelled string, later ...string) (issue, document string) {
	t.Helper()
	return rig.issueWithResult(t, number, "pass", verification, written, respelled, later...)
}

func (rig *closeWordsRig) issueWithResult(t *testing.T, number int, verdict, verification, written, respelled string, later ...string) (issue, document string) {
	t.Helper()
	rig.step("setup.issue", func() { issue = rig.Issue(t, "Close with passed checks", verification) })
	rig.step("setup.known_merge", func() {
		apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseRepo, number, apitest.HeadCommit, issue, "main", apitest.AfterMergeM)
	})
	rig.step("setup.verify_pull", func() { apitest.VerifyFixturePullRepository(t, rig.Database, apitest.CloseRepo, number) })
	rig.step("setup.settle", func() { apitest.SettleIssue(t, rig.documents, issue) })
	rig.step("setup.read_results", func() { document = apitest.ReadResults(t, rig.Handler, issue).VerificationArtifactID })
	for _, markdown := range later {
		rig.step("setup.later_version", func() {
			number := rig.upload(t, issue, markdown)
			another := pmdoc.RendererVersion - 1
			apitest.StoreVersionAs(t, rig.Database, document, number,
				strings.ReplaceAll(apitest.VersionText(t, rig.Database, document, number), written, respelled), &another)
		})
	}
	if written != "" {
		rig.step("setup.respell", func() { apitest.RespellText(t, rig.Database, document, 1, written, respelled) })
	}
	if verdict != "" {
		rig.step("setup.record_k1", func() { rig.Record(t, issue, "k1", "tester", verdict, apitest.HeadCommit) })
	}
	rig.step("setup.record_k2", func() { rig.Record(t, issue, "k2", "tester", "pass", apitest.HeadCommit) })
	rig.step("setup.evict", func() { rig.evict(t, document) })
	return issue, document
}

func (rig *closeWordsRig) upload(t *testing.T, issue, markdown string) int {
	t.Helper()
	return apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "verification.md", markdown).Version.Number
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
	rig.step("room.edit", func() {
		peer.Edit(t, func(tree *pmdoc.Node) error {
			pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
				node.Text = strings.ReplaceAll(node.Text, find, with)
				return true
			})
			return nil
		})
	})
	rig.step("room.edit_wait", func() { apitest.WaitForLiveText(t, rig.documents, document, with) })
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

func TestACloseCountsAPassOnlyForTheWordsOfItsCheck(t *testing.T) {
	t.Parallel()
	startCloseCountsCPUProfile(t, "close-counts-phases-cpu.pprof")
	prof := newCloseCountsProfiler(t)
	defer prof.report()
	rig := newProfiledCloseWordsRig(t, prof)
	rig.step("check.fragment_reads", func() {
		if !pmdoc.FragmentReadsAs(strings.Replace(closeWordsSentence, "each call.", closeWordsAnotherSpelling, 1), closeWordsSentence) ||
			pmdoc.FragmentReadsAs(strings.Replace(closeWordsSentence, "__init__", closeWordsAnotherReading, 1), closeWordsSentence) {
			t.Fatal("want one stored sentence that reads as this build's and one that does not")
		}
	})
	const spelling, reading = closeWordsAnotherSpelling, closeWordsAnotherReading
	recorded := closeWordsVerification(apitest.CiCheckOrdinary, closeWordsSentence)
	reworded := closeWordsVerification(apitest.CiCheckOrdinary, closeWordsReworded)
	branched := closeWordsVerification(apitest.CiCheckOrdinary+` branches="legion/work"`, closeWordsSentence)
	respelledUpload := func(markdown string) func(*testing.T, string, string) {
		return func(t *testing.T, issue, document string) {
			apitest.RespellText(t, rig.Database, document, rig.upload(t, issue, markdown), "each call.", spelling)
		}
	}
	uploadedBack := func(t *testing.T, issue, document string) {
		rig.upload(t, issue, reworded)
		respelledUpload(recorded)(t, issue, document)
	}
	number := 30
	for row, test := range []struct {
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
			change: respelledUpload(branched), open: true},
		{name: "other words since the pass, typed back", verification: recorded,
			change: func(t *testing.T, issue, _ string) { rig.upload(t, issue, reworded) }, open: true, edits: closeWordsTypedBack, refuses: closeWordsReadsAsIs},
		{name: "other words since the pass, uploaded back in another spelling, an edit of another block", verification: recorded,
			change: uploadedBack, open: true, edits: closeWordsAnotherBlock, refuses: closeWordsReadsAsIs},
		{name: "other words since the pass, uploaded back in another spelling, an open room", verification: recorded,
			change: uploadedBack, open: true, refuses: closeWordsAllButPut},
		{name: "other branches since the pass, in another spelling, an edit of another block", verification: recorded,
			change: respelledUpload(branched), open: true, edits: closeWordsAnotherBlock, refuses: closeWordsAllButPut},
	} {
		for _, route := range closeWordsRoutes {
			number++
			t.Run(test.name+"/"+route.name, func(t *testing.T) {
				defer prof.subtest(t, test.name+"/"+route.name, fmt.Sprintf("r%02d", row+1), route.name)()
				issue, document := rig.passedIssue(t, number, test.verification, test.written, test.respelled, test.later...)
				if test.change != nil {
					rig.step("setup.change", func() { test.change(t, issue, document) })
				}
				if test.open {
					var peer *apitest.SyncedPeer
					rig.step("room.connect", func() { peer = apitest.ConnectBrowserPeer(t, rig.documents, document) })
					defer rig.step("room.peer_close", func() { peer.CloseAndWait(t) })
					rig.typeEach(t, peer, document, test.edits)
					if test.settled {
						rig.step("room.settle", func() { apitest.SettleIssue(t, rig.documents, issue) })
						rig.step("room.settled_peer_close", func() { peer.CloseAndWait(t) })
						rig.step("room.evict", func() { rig.evict(t, document) })
						rig.step("check.versions", func() {
							if versions := apitest.DocumentVersions(t, rig.Handler, document); len(versions) != 1 {
								t.Fatalf("the document has %d versions after its settlement, want the one from before the edit", len(versions))
							}
						})
					}
				}
				rig.step("check.close", func() { rig.requireClose(t, route, issue, !slices.Contains(test.refuses, route.name)) })
			})
		}
	}
	for _, route := range closeWordsRoutes {
		for row, edit := range []string{"no edit", "an edit of another block"} {
			number++
			t.Run("another spelling, a failed result, "+edit+"/"+route.name, func(t *testing.T) {
				defer prof.subtest(t, "another spelling, a failed result, "+edit+"/"+route.name, fmt.Sprintf("f%d", row+1), route.name)()
				issue, document := rig.issueWithResult(t, number, "fail", recorded, "each call.", spelling)
				if edit != "no edit" {
					var peer *apitest.SyncedPeer
					rig.step("room.connect", func() { peer = apitest.ConnectBrowserPeer(t, rig.documents, document) })
					defer rig.step("room.peer_close", func() { peer.CloseAndWait(t) })
					rig.typeEach(t, peer, document, closeWordsAnotherBlock)
				}
				want := "k1 (no, fail)"
				if route.name == "POST close" {
					want = `"CLOSE_CHECK_FAILED"`
				}
				rig.step("check.close", func() {
					if response := rig.close(t, route, issue); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), want) {
						t.Fatalf("%s = %d %s, want a refusal with %s", route.name, response.Code, response.Body, want)
					}
				})
			})
		}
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

				indexed, err := core.LiveCheckBlocks(t.Context(), rig.Database.Pool, rig.documents, document, nil)
				if err != nil {
					t.Fatal(err)
				}
				if test.moves || respell && test.movesRespelled {
					indexed[0].Version, indexed[0].SHA256 = 0, ""
				}
				counted, err := core.LiveCloseChecksForTest(t.Context(), rig.Database.Pool, rig.documents, document)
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
				prepared, err := core.PreparedCloseChecksForTest(t.Context(), rig.Database.Pool, document, markdown, version)
				if err != nil {
					t.Fatal(err)
				}
				put := closeWordsRoutes[0]
				if response := rig.close(t, put, issue); response.Code != http.StatusOK {
					requireCloseWaitsForK1(t, put.name, response)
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
	checks, err := core.LiveCloseChecksForTest(t.Context(), reads, rig.documents, document)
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

const closeCountsPhasePrefix = "phase-profile "

func closeCountsMS(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func logCloseCountsPhase(t testing.TB, sub, phase string, fields map[string]any) {
	line := map[string]any{"case": "C", "sub": sub, "phase": phase}
	maps.Copy(line, fields)
	encoded, err := json.Marshal(line)
	if err != nil {
		t.Logf("%s{\"case\":\"C\",\"sub\":%q,\"phase\":%q,\"encode_error\":%q}", closeCountsPhasePrefix, sub, phase, err.Error())
		return
	}
	t.Logf("%s%s", closeCountsPhasePrefix, encoded)
}

func startCloseCountsCPUProfile(t *testing.T, name string) {
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		logCloseCountsPhase(t, "", "cpu_profile", map[string]any{"error": "TEST_UNDECLARED_OUTPUTS_DIR is not set"})
		return
	}
	path := filepath.Join(dir, name)
	file, err := os.Create(path)
	if err != nil {
		logCloseCountsPhase(t, "", "cpu_profile", map[string]any{"error": err.Error()})
		return
	}
	if err := pprof.StartCPUProfile(file); err != nil {
		_ = file.Close()
		logCloseCountsPhase(t, "", "cpu_profile", map[string]any{"error": err.Error()})
		return
	}
	began := time.Now()
	t.Cleanup(func() {
		pprof.StopCPUProfile()
		fields := map[string]any{"path": path, "ms": closeCountsMS(time.Since(began))}
		if err := file.Close(); err != nil {
			fields["close_error"] = err.Error()
		}
		logCloseCountsPhase(t, "", "cpu_profile", fields)
	})
}

type closeCountsTotal struct {
	Count    int                          `json:"count"`
	MS       float64                      `json:"ms"`
	MaxMS    float64                      `json:"max_ms"`
	Statuses map[int]int                  `json:"statuses,omitempty"`
	Lines    int                          `json:"lines,omitempty"`
	Line     map[string]int64             `json:"line,omitempty"`
	Kinds    map[string]*closeCountsTotal `json:"kinds,omitempty"`
}

func (c *closeCountsTotal) add(spent time.Duration) {
	c.Count++
	c.MS += closeCountsMS(spent)
	c.MaxMS = max(c.MaxMS, closeCountsMS(spent))
}

func (c *closeCountsTotal) kind(name string) *closeCountsTotal {
	if c.Kinds == nil {
		c.Kinds = map[string]*closeCountsTotal{}
	}
	kind := c.Kinds[name]
	if kind == nil {
		kind = &closeCountsTotal{}
		c.Kinds[name] = kind
	}
	return kind
}

func (c *closeCountsTotal) addRequest(name string, spent time.Duration, status int, line map[string]int64) {
	kind := c.kind(name)
	kind.add(spent)
	if status != 0 {
		if kind.Statuses == nil {
			kind.Statuses = map[int]int{}
		}
		kind.Statuses[status]++
	}
	if line != nil {
		kind.Lines++
		if kind.Line == nil {
			kind.Line = map[string]int64{}
		}
		for field, value := range line {
			kind.Line[field] += value
		}
	}
}

func (c *closeCountsTotal) merge(other *closeCountsTotal) {
	c.Count += other.Count
	c.MS += other.MS
	c.MaxMS = max(c.MaxMS, other.MaxMS)
	for status, n := range other.Statuses {
		if c.Statuses == nil {
			c.Statuses = map[int]int{}
		}
		c.Statuses[status] += n
	}
	c.Lines += other.Lines
	for field, value := range other.Line {
		if c.Line == nil {
			c.Line = map[string]int64{}
		}
		c.Line[field] += value
	}
	for name, kind := range other.Kinds {
		c.kind(name).merge(kind)
	}
}

type closeCountsSub struct {
	name, row, route string
	began            time.Time
	spent            time.Duration
	failed           bool
	order            []string
	steps            map[string]*closeCountsTotal
}

func (s *closeCountsSub) id() string {
	if s.row == "" {
		return ""
	}
	return s.row + "/" + s.route
}

func (s *closeCountsSub) stepTotal(name string) *closeCountsTotal {
	total := s.steps[name]
	if total == nil {
		total = &closeCountsTotal{}
		s.steps[name] = total
		s.order = append(s.order, name)
	}
	return total
}

type closeCountsRequest struct {
	kind  string
	lined bool
	line  map[string]int64
}

type closeCountsProfiler struct {
	t     *testing.T
	began time.Time
	base  context.Context

	mu              sync.Mutex
	ctx             context.Context
	outside, sub    *closeCountsSub
	step            string
	ended           time.Time
	subs            []*closeCountsSub
	inflight        map[string][]*closeCountsRequest
	lines           int
	unmatched       int
	unmatchedRoutes map[string]int
}

func newCloseCountsProfiler(t *testing.T) *closeCountsProfiler {
	base := pprof.WithLabels(context.Background(), pprof.Labels("case", "C"))
	outside := &closeCountsSub{began: time.Now(), steps: map[string]*closeCountsTotal{}}
	p := &closeCountsProfiler{t: t, began: outside.began, base: base, ctx: base, outside: outside, sub: outside,
		inflight: map[string][]*closeCountsRequest{}, unmatchedRoutes: map[string]int{}}
	pprof.SetGoroutineLabels(base)
	t.Cleanup(func() {
		p.mu.Lock()
		ended := p.ended
		p.mu.Unlock()
		fields := map[string]any{"case_ms": closeCountsMS(time.Since(p.began))}
		if !ended.IsZero() {
			fields["ms"] = closeCountsMS(time.Since(ended))
		}
		logCloseCountsPhase(t, "", "teardown", fields)
	})
	return p
}

func (p *closeCountsProfiler) runStep(name string, f func()) {
	p.mu.Lock()
	sub, parent, outer := p.sub, p.ctx, p.step
	total := sub.stepTotal(name)
	p.step = name
	p.mu.Unlock()
	began := time.Now()
	defer func() {
		spent := time.Since(began)
		p.mu.Lock()
		total.add(spent)
		p.ctx, p.step = parent, outer
		p.mu.Unlock()
	}()
	pprof.Do(parent, pprof.Labels("phase", "C."+name), func(ctx context.Context) {
		p.mu.Lock()
		p.ctx = ctx
		p.mu.Unlock()
		f()
	})
}

func closeCountsRouteID(route string) string {
	return strings.NewReplacer(", a ", "-", " ", "-").Replace(strings.ToLower(route))
}

func (p *closeCountsProfiler) subtest(t *testing.T, name, row, route string) func() {
	sub := &closeCountsSub{name: name, row: row, route: closeCountsRouteID(route), began: time.Now(), steps: map[string]*closeCountsTotal{}}
	ctx := pprof.WithLabels(p.base, pprof.Labels("row", sub.row, "route", sub.route))
	pprof.SetGoroutineLabels(ctx)
	p.mu.Lock()
	p.sub, p.ctx, p.step = sub, ctx, ""
	p.mu.Unlock()
	return func() {
		spent := time.Since(sub.began)
		p.mu.Lock()
		defer p.mu.Unlock()
		sub.spent, sub.failed = spent, t.Failed()
		p.subs = append(p.subs, sub)
		p.sub, p.ctx, p.step = p.outside, p.base, ""
		stepped, requests := 0.0, 0
		line := map[string]int64{}
		for _, total := range sub.steps {
			stepped += total.MS
			for _, kind := range total.Kinds {
				requests += kind.Count
				for field, value := range kind.Line {
					line[field] += value
				}
			}
		}
		logCloseCountsPhase(t, sub.id(), "subtest", map[string]any{
			"name": sub.name, "row": sub.row, "route": sub.route, "ms": closeCountsMS(spent), "stepped_ms": stepped,
			"unstepped_ms": closeCountsMS(spent) - stepped, "failed": sub.failed, "requests": requests, "line": line,
			"order": sub.order, "steps": sub.steps,
		})
		check := sub.steps["check.close"]
		if check == nil {
			check = &closeCountsTotal{}
		}
		checkRequests := 0
		for _, kind := range check.Kinds {
			checkRequests += kind.Count
		}
		logCloseCountsPhase(t, sub.id(), "check", map[string]any{
			"name": sub.name, "row": sub.row, "route": sub.route, "ms": check.MS, "runs": check.Count,
			"requests": checkRequests, "kinds": check.Kinds,
		})
		pprof.SetGoroutineLabels(p.base)
	}
}

func closeCountsRequestKind(r *http.Request) string {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	for i, part := range parts {
		if i >= 3 && strings.ContainsAny(part, "0123456789") {
			parts[i] = "{id}"
		}
	}
	return r.Method + " /" + strings.Join(parts, "/")
}

type closeCountsHandler struct {
	next http.Handler
	p    *closeCountsProfiler
}

func (h closeCountsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := h.p
	key := r.Method + " " + r.URL.EscapedPath()
	request := &closeCountsRequest{kind: closeCountsRequestKind(r)}
	p.mu.Lock()
	p.inflight[key] = append(p.inflight[key], request)
	ctx, sub, step := p.ctx, p.sub, cmp.Or(p.step, "-")
	p.mu.Unlock()
	began := time.Now()
	defer func() {
		spent := time.Since(began)
		status := 0
		if recorder, ok := w.(*httptest.ResponseRecorder); ok {
			status = recorder.Code
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		p.inflight[key] = slices.DeleteFunc(p.inflight[key], func(other *closeCountsRequest) bool { return other == request })
		if len(p.inflight[key]) == 0 {
			delete(p.inflight, key)
		}
		sub.stepTotal(step).addRequest(request.kind, spent, status, request.line)
	}()
	pprof.Do(ctx, pprof.Labels("kind", request.kind), func(context.Context) { h.next.ServeHTTP(w, r) })
}

type closeCountsLog struct {
	slog.Handler
	p *closeCountsProfiler
}

func (h closeCountsLog) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= slog.LevelInfo || h.Handler.Enabled(ctx, level)
}

func (h closeCountsLog) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == accesslog.Message {
		h.p.line(record)
	}
	if !h.Handler.Enabled(ctx, record.Level) {
		return nil
	}
	return h.Handler.Handle(ctx, record)
}

func (h closeCountsLog) WithAttrs(attrs []slog.Attr) slog.Handler {
	return closeCountsLog{Handler: h.Handler.WithAttrs(attrs), p: h.p}
}

func (h closeCountsLog) WithGroup(name string) slog.Handler {
	return closeCountsLog{Handler: h.Handler.WithGroup(name), p: h.p}
}

func (p *closeCountsProfiler) line(record slog.Record) {
	var method, path, route string
	fields := map[string]int64{}
	record.Attrs(func(attr slog.Attr) bool {
		value := attr.Value.Resolve()
		switch {
		case attr.Key == "method":
			method = value.String()
		case attr.Key == "path":
			path = value.String()
		case attr.Key == "route":
			route = value.String()
		case (strings.HasSuffix(attr.Key, "_ms") || strings.HasSuffix(attr.Key, "_calls")) && value.Kind() == slog.KindInt64:
			fields[attr.Key] = value.Int64()
		}
		return true
	})
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lines++
	for _, request := range p.inflight[method+" "+path] {
		if !request.lined {
			request.lined, request.line = true, fields
			return
		}
	}
	p.unmatched++
	p.unmatchedRoutes[method+" "+route]++
}

func (p *closeCountsProfiler) log(phase string, fields map[string]any) {
	logCloseCountsPhase(p.t, "", phase, fields)
}

func (p *closeCountsProfiler) report() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ended = time.Now()
	outsideMS := 0.0
	for _, total := range p.outside.steps {
		outsideMS += total.MS
	}
	p.log("rig", map[string]any{"ms": outsideMS, "order": p.outside.order, "steps": p.outside.steps})
	steps, groups := map[string]*closeCountsTotal{}, map[string]*closeCountsTotal{}
	var stepOrder, groupOrder []string
	ranIn := map[string]int{}
	kinds := &closeCountsTotal{}
	for _, sub := range append([]*closeCountsSub{p.outside}, p.subs...) {
		for _, name := range sub.order {
			total := sub.steps[name]
			if steps[name] == nil {
				steps[name] = &closeCountsTotal{}
				stepOrder = append(stepOrder, name)
			}
			steps[name].merge(total)
			ranIn[name]++
			group, _, _ := strings.Cut(name, ".")
			if groups[group] == nil {
				groups[group] = &closeCountsTotal{}
				groupOrder = append(groupOrder, group)
			}
			groups[group].merge(total)
			kinds.merge(&closeCountsTotal{Kinds: total.Kinds})
		}
	}
	for _, name := range stepOrder {
		total := steps[name]
		p.log("step", map[string]any{"step": name, "subtests": ranIn[name], "count": total.Count, "ms": total.MS,
			"max_ms": total.MaxMS, "kinds": total.Kinds})
	}
	for _, name := range groupOrder {
		total := groups[name]
		p.log("group", map[string]any{"group": name, "count": total.Count, "ms": total.MS, "max_ms": total.MaxMS, "kinds": total.Kinds})
	}
	p.log("kinds", map[string]any{"kinds": kinds.Kinds})
	subtestsMS := 0.0
	if len(p.subs) > 0 {
		times := make([]float64, len(p.subs))
		byRow, byRoute := map[string]float64{}, map[string]float64{}
		for i, sub := range p.subs {
			times[i] = closeCountsMS(sub.spent)
			subtestsMS += times[i]
			byRow[sub.row] += times[i]
			byRoute[sub.route] += times[i]
		}
		sorted := slices.Sorted(slices.Values(times))
		quantile := func(q float64) float64 { return sorted[min(len(sorted)-1, int(float64(len(sorted))*q))] }
		slowest := slices.Clone(p.subs)
		slices.SortFunc(slowest, func(a, b *closeCountsSub) int { return cmp.Compare(b.spent, a.spent) })
		top := make([]map[string]any, 0, 10)
		for _, sub := range slowest[:min(10, len(slowest))] {
			top = append(top, map[string]any{"sub": sub.id(), "name": sub.name, "ms": closeCountsMS(sub.spent)})
		}
		p.log("subtests", map[string]any{"count": len(p.subs), "sum_ms": subtestsMS, "p50_ms": quantile(0.5),
			"p90_ms": quantile(0.9), "max_ms": sorted[len(sorted)-1], "by_row_ms": byRow, "by_route_ms": byRoute, "slowest": top})
	}
	p.log("total", map[string]any{
		"ms": closeCountsMS(p.ended.Sub(p.began)), "rig_ms": outsideMS, "subtests_ms": subtestsMS,
		"access_lines": p.lines, "unmatched_lines": p.unmatched, "unmatched_routes": p.unmatchedRoutes,
		"inflight": len(p.inflight), "gomaxprocs": runtime.GOMAXPROCS(0), "numcpu": runtime.NumCPU(),
	})
}
