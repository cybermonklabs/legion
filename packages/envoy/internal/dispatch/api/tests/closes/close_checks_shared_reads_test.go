//go:build testhooks

package closes_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type branchCommitConfirmations struct {
	mu        sync.Mutex
	confirmed []string
}

func (c *branchCommitConfirmations) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if conn.PgConn().TxStatus() == 'T' && strings.Contains(data.SQL, "select on_branch, checked_at from branch_commits") {
		c.mu.Lock()
		c.confirmed = append(c.confirmed, data.Args[2].(string))
		c.mu.Unlock()
	}
	return ctx
}

func (c *branchCommitConfirmations) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}

func (c *branchCommitConfirmations) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	taken := c.confirmed
	c.confirmed = nil
	slices.Sort(taken)
	return taken
}

type mergedFamily struct {
	handler   http.Handler
	database  *store.Store
	served    *api.ServerForTest
	confirms  *branchCommitConfirmations
	issues    []string
	checks    []string
	passes    []string
	childRepo string
}

func childInRepository(t *testing.T, handler http.Handler, parent, repo, title string) string {
	t.Helper()
	project, _, _ := strings.Cut(parent, "-")
	response := apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": project, "title": title, "spec": "A spec.\n", "parent": parent, "repo": repo, "force": true,
	})
	apitest.RequireTaken(t, "create a child", response, http.StatusCreated)
	return apitest.DecodeBody[model.Issue](t, response).Key
}

func newMergedFamily(t *testing.T, passes string) *mergedFamily {
	t.Helper()
	family := &mergedFamily{
		confirms: &branchCommitConfirmations{}, childRepo: apitest.CloseCheckRepo + "-second", checks: []string{"k7", "k8", "k9"},
	}
	holds := map[string]bool{}
	options := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true, family.childRepo: true}, nil, "main",
		func(base, head string) (int, string) {
			if base == "main" || holds[base+head] {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
	merges := []string{strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 40)}
	for index, letter := range passes {
		pass := strings.Repeat(string(letter), 40)
		holds[pass+merges[index]] = true
		family.passes = append(family.passes, pass)
	}
	options.Tracer = family.confirms
	family.handler, family.database, _, family.served = testserver.NewRegisteredTestServer(t, options)

	parent := testserver.IssueInRepository(t, family.handler, "CLOSE", apitest.CloseCheckRepo, "The parent of two merged children").Key
	family.issues = []string{parent}
	for index, repo := range []string{apitest.CloseCheckRepo, family.childRepo} {
		family.issues = append(family.issues, childInRepository(t, family.handler, parent, repo, []string{"The first child", "The second child"}[index]))
	}
	for index, issue := range family.issues {
		repo := apitest.CloseCheckRepo
		if index == 2 {
			repo = family.childRepo
		}
		check, pass := family.checks[index], family.passes[index]
		apitest.CloseCheckDocument(t, family.handler, issue, apitest.CiCheckBlock(check, `when="after_merge"`))
		apitest.WriteKnownMergeOnBase(t, family.database, repo, 12+index, merges[index], issue, "main", merges[index])
		testserver.RecordAfterMerge(t, family.handler, issue, check, "tester", "pass", pass)
		if stands := apitest.ReadAfterMerge(t, family.handler, issue)[check].PassStands; stands.Answer != "yes" {
			t.Fatalf("before the close the check of %s stands %+v, want yes", issue, stands)
		}
	}
	return family
}

func (f *mergedFamily) read(t *testing.T, issue string) *core.CloseCheckRead {
	t.Helper()
	read, err := issuekit.Of(f.served.Server).ReadCloseChecks(t.Context(), issue, nil, false)
	if err != nil {
		t.Fatalf("read the checks of %s: %v", issue, err)
	}
	return read
}

func (f *mergedFamily) confirm(t *testing.T, issue string, read *core.CloseCheckRead) error {
	t.Helper()
	tx, err := f.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	_, err = issuekit.Of(f.served.Server).ConfirmCloseCheckRead(t.Context(), tx, issue, read)
	return err
}

func (f *mergedFamily) takeOffBranch(t *testing.T, commit string) {
	t.Helper()
	apitest.SeedExec(t, f.database, "a passed commit off the branch",
		`update branch_commits set on_branch = false, checked_at = now() where sha = $1`, commit)
}

func (f *mergedFamily) forgetDefaultBranch(t *testing.T, repo string) {
	t.Helper()
	f.served.Branches.DefaultBranchOf(t.Context(), nil, nil, repo, time.Now().Add(delivery.BranchCommitStaleAfter))
}

func TestAStateWriteConfirmsEachClosedIssuesOwnCommitsOnce(t *testing.T) {
	t.Parallel()
	f := newMergedFamily(t, "abc")
	f.confirms.take()
	var want []string
	for index, issue := range f.issues {
		if err := f.confirm(t, issue, f.read(t, issue)); err != nil {
			t.Fatalf("confirm the checks of %s alone: %v", issue, err)
		}
		own := f.confirms.take()
		if !slices.Contains(own, f.passes[index]) {
			t.Fatalf("%s alone confirms the commits %v, want its pass %s among them", issue, own, f.passes[index])
		}
		want = append(want, own...)
	}
	slices.Sort(want)

	response := apitest.DispatchRequest(t, f.handler, http.MethodPut, apitest.IssueStatePath(f.issues[0]),
		map[string]any{"state": "done", "include_children": true}, "alice")
	apitest.RequireTaken(t, "close the parent and its children", response, http.StatusOK)
	if got := f.confirms.take(); !slices.Equal(got, want) {
		t.Errorf("the write confirmed the commits %v, want each issue's own once: %v", got, want)
	}
	for _, issue := range f.issues {
		apitest.CloseCheckStatus(t, f.database, issue, "done", true)
	}
}

func TestAChangedBranchAnswerStalesOnlyTheIssueThatReadIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *mergedFamily)
	}{
		{"a commit left the branch", func(t *testing.T, f *mergedFamily) { f.takeOffBranch(t, f.passes[2]) }},
		{"a repository's default branch is not read any more", func(t *testing.T, f *mergedFamily) { f.forgetDefaultBranch(t, f.childRepo) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newMergedFamily(t, "abc")
			reads := map[string]*core.CloseCheckRead{}
			for _, issue := range f.issues[1:] {
				reads[issue] = f.read(t, issue)
			}
			tc.change(t, f)
			if err := f.confirm(t, f.issues[1], reads[f.issues[1]]); err != nil {
				t.Errorf("the first child, which read nothing that changed: %v", err)
			}
			if err := f.confirm(t, f.issues[2], reads[f.issues[2]]); !errors.Is(err, core.ErrStaleCloseChecks) {
				t.Errorf("the second child, whose answer changed: %v, want %v", err, core.ErrStaleCloseChecks)
			}
		})
	}
}

func TestABranchAnswerThatTwoIssuesReadIsConfirmedForEach(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *mergedFamily)
	}{
		{"their commit left the branch", func(t *testing.T, f *mergedFamily) { f.takeOffBranch(t, f.passes[0]) }},
		{"their repository's default branch is not read any more", func(t *testing.T, f *mergedFamily) { f.forgetDefaultBranch(t, apitest.CloseCheckRepo) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newMergedFamily(t, "aac")
			parent, child := f.read(t, f.issues[0]), f.read(t, f.issues[1])
			if err := f.confirm(t, f.issues[0], parent); err != nil {
				t.Fatalf("the parent, before the answer changes: %v", err)
			}
			tc.change(t, f)
			if err := f.confirm(t, f.issues[1], child); !errors.Is(err, core.ErrStaleCloseChecks) {
				t.Errorf("the child, whose answer changed after the parent confirmed it: %v, want %v", err, core.ErrStaleCloseChecks)
			}
		})
	}
}

func requireTheStateWriteRefused(t *testing.T, handler http.Handler, database *store.Store, issues []string, check string) {
	t.Helper()
	const stateEvents = `select count(*) from events where issue_key = any($1) and type like 'issue.%'`
	before := apitest.CountRows(t, database, stateEvents, issues)
	response := apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issues[0]),
		map[string]any{"state": "done", "reason": "Delivered.", "include_children": true}, "alice")
	apitest.RequireRefused(t, response, http.StatusConflict, apitest.CloseCheckNotPassing, check)
	for _, issue := range issues {
		apitest.CloseCheckStatus(t, database, issue, "triage", false)
	}
	if after := apitest.CountRows(t, database, stateEvents, issues); after != before {
		t.Errorf("the refused write stored %d issue events, want none", after-before)
	}
	if posts := apitest.CountRows(t, database, `select count(*) from comments where issue_key = any($1)`, issues); posts != 0 {
		t.Errorf("the refused write stored %d posts, want none", posts)
	}
}

func TestAStateWriteAsksGitHubForEachReadOfAnIssueItCloses(t *testing.T) {
	t.Parallel()
	t.Run("a branch loses the commit after the first issue's read", func(t *testing.T) {
		t.Parallel()
		const passed, tip, moved = "1d0adea3bdada61b2c393bfd3bff5888093cbe8d", "7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a", "7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b"
		const repo = "acme/widgets"
		rig := testserver.NewAfterMergeRig(t)
		parent := testserver.IssueInRepository(t, rig.Handler, apitest.AfterMergeProject, repo, "The parent").Key
		issues := []string{parent, childInRepository(t, rig.Handler, parent, repo, "The child")}
		checks := []string{"k8", "k9"}
		rig.Github.Carry("main", passed, tip)
		rig.Github.Hold(passed, tip)
		for index, issue := range issues {
			number := 31 + index
			head := strings.Repeat(string(rune('a'+index)), 40)
			apitest.CloseCheckDocument(t, rig.Handler, issue, apitest.CiCheckBlock(checks[index], `when="after_merge"`))
			rig.Github.SetPull(number, apitest.AfterMergePull(issue, number, head, "legion/"+issue, "main", passed, "2026-11-20T12:00:00Z"), 0)
			apitest.WriteKnownMergeOnBase(t, rig.Database, repo, number, head, issue, "main", passed)
			fail := apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, "bob",
				apitest.ResultBody(checks[index], "fail", passed, map[string]any{"failed": 1, "run_branch": "main"}))
			pass := apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, "bob",
				apitest.ResultBody(checks[index], "pass", passed, map[string]any{"run_branch": "main"}))
			apitest.RequireTaken(t, "say that the pass supersedes the fail", apitest.DispatchRequest(t, rig.Handler, http.MethodPut,
				"/api/v2/results/"+pass.ID+"/supersession", apitest.SupersessionBody(fail.ID, "The gateway was repaired."), "alice"), http.StatusOK)
			if stands := apitest.ReadAfterMerge(t, rig.Handler, issue)[checks[index]].PassStands; stands.Answer != "yes" {
				t.Fatalf("before the close the check of %s stands %+v, want yes", issue, stands)
			}
		}
		testserver.AwaitSettledDocuments(t, rig.Database)
		asked := 0
		rig.Github.Mu.Lock()
		rig.Github.BeforeExactBranch = func() {
			rig.Github.Mu.Lock()
			defer rig.Github.Mu.Unlock()
			asked++
			rig.Github.Heads["main"], rig.Github.Carries["main"] = moved, []string{moved}
		}
		rig.Github.Mu.Unlock()

		requireTheStateWriteRefused(t, rig.Handler, rig.Database, issues, checks[0])
		rig.Github.Mu.Lock()
		defer rig.Github.Mu.Unlock()
		if asked != len(issues) {
			t.Errorf("the write asked GitHub for the branch %d times, want once for each issue", asked)
		}
	})
	t.Run("a run of the head turns red after the first issue's read", func(t *testing.T) {
		t.Parallel()
		github := apitest.NewCheckRunsFake()
		head := strings.Repeat("c", 40)
		var writing atomic.Bool
		handler, database, served := closeCheckRunsServed(t, func(w http.ResponseWriter, r *http.Request) {
			github.Serve(w, r)
			if writing.Load() {
				github.Set(head, apitest.CompletedRun(13, apitest.CiCheckRun, "failure"))
			}
		}, nil)
		issues := mergedAtOneHead(t, handler, database, head)
		github.Set(head, apitest.CompletedRun(12, apitest.CiCheckRun, "success"))
		testserver.AwaitBackgroundWrites(t, served)
		testserver.AwaitSettledDocuments(t, database)
		before := github.Reads(head)
		writing.Store(true)
		requireTheStateWriteRefused(t, handler, database, issues, "k1")
		if reads := github.Reads(head) - before; reads != len(issues) {
			t.Errorf("the write listed the head's runs %d times, want once for each issue", reads)
		}
	})
	t.Run("a run of the head turns red and the document changes after the issue's read", func(t *testing.T) {
		t.Parallel()
		github := apitest.NewCheckRunsFake()
		head := strings.Repeat("c", 40)
		var handler http.Handler
		var issue string
		var writing atomic.Bool
		options := closeCheckRunsOptions(t, func(w http.ResponseWriter, r *http.Request) {
			github.Serve(w, r)
			if !writing.CompareAndSwap(true, false) {
				return
			}
			github.Set(head, apitest.CompletedRun(13, apitest.CiCheckRun, "failure"))
			changed := apitest.CiCheckBlock("k1", apitest.CiCheckKept) + "\nA note beside the check, changed.\n"
			if response := apitest.UploadVerification(t, handler, issue, changed); response.Code >= http.StatusMultipleChoices {
				t.Errorf("change the document during the close: %d %s", response.Code, response.Body.String())
			}
		})
		options.DocumentClock = clocktest.Held()
		handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
		issue = testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Read twice by one write").Key
		apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckKept)+"\nA note beside the check.\n")
		apitest.WriteHeadOnBase(t, database, apitest.CloseCheckRepo, 12, head, "merged", issue, "main")
		github.Set(head, apitest.CompletedRun(12, apitest.CiCheckRun, "success"))
		testserver.AwaitBackgroundWrites(t, served)
		testserver.AwaitSettledDocuments(t, database)
		before := github.Reads(head)
		writing.Store(true)
		requireTheStateWriteRefused(t, handler, database, []string{issue}, "k1")
		if reads := github.Reads(head) - before; reads != 2 {
			t.Errorf("the write listed the head's runs %d times, want again for its second read of the issue", reads)
		}
	})
}

func TestAStateWriteReadsGitHubAgainOnceItsDocumentHasSettled(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, typed string
		turnsRed    bool
		refusedBy   string
	}{
		{name: "the words that were judged are stored"},
		{name: "the words that were judged are stored and a run turns red", turnsRed: true, refusedBy: "k1"},
		{name: "another check is stored under the version that was judged", typed: apitest.CiCheckBlock("k3", apitest.CiCheckOrdinary), refusedBy: "k3"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			github := apitest.NewCheckRunsFake()
			parentHead, childHead := strings.Repeat("a", 40), strings.Repeat("c", 40)
			var writing atomic.Bool
			var documentSettles func()
			options := closeCheckRunsOptions(t, func(w http.ResponseWriter, r *http.Request) {
				github.Serve(w, r)
				if r.PathValue("sha") != parentHead || !writing.CompareAndSwap(true, false) {
					return
				}
				documentSettles()
				if row.turnsRed {
					github.Set(parentHead, apitest.CompletedRun(13, apitest.CiCheckRun, "failure"))
				}
			})
			options.BrowserPeers, options.DocumentClock = true, clocktest.Held()
			handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
			documents := deps.Docs.(*docs.Service)
			parent := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "The parent").Key
			issues := []string{parent, childInRepository(t, handler, parent, apitest.CloseCheckRepo, "The child")}
			for index, head := range []string{parentHead, childHead} {
				apitest.CloseCheckDocument(t, handler, issues[index], apitest.CiCheckBlock("k1", apitest.CiCheckKept))
				apitest.WriteHeadOnBase(t, database, apitest.CloseCheckRepo, 12+index, head, "merged", issues[index], "main")
				github.Set(head, apitest.CompletedRun(12, apitest.CiCheckRun, "success"))
			}
			testserver.AwaitBackgroundWrites(t, served)
			testserver.AwaitSettledDocuments(t, database)
			var document string
			if err := database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and slug = 'verification-md'`, parent).Scan(&document); err != nil {
				t.Fatalf("read the parent's Verification document: %v", err)
			}
			const versionsOf = `select count(*) from artifact_versions where artifact_id = $1`
			judged := apitest.CountRows(t, database, versionsOf, document) + 1
			typeAndStore := func(markdown string) {
				stored := apitest.StoredUpdateCount(t, database, document)
				typeBlocks(t, documents, document, markdown, true)
				apitest.AwaitStoredUpdates(t, database, document, stored+1)
			}
			served.Hooks.AfterCloseSettlement = func(_ context.Context, settled string) {
				if settled != parent {
					return
				}
				typeAndStore("Typed beside the check.")
				if !apitest.DocumentOwesSettlement(t, database, document) {
					t.Error("the parent's Verification document owes no settlement when the write judges it")
				}
			}
			documentSettles = func() {
				if row.typed != "" {
					typeAndStore(row.typed)
				}
				testserver.AwaitSettledDocuments(t, database)
				if newest := apitest.CountRows(t, database, versionsOf, document); newest != judged {
					t.Errorf("the document settled as version %d, want version %d, which the write had judged", newest, judged)
				}
			}
			parentReads, childReads := github.Reads(parentHead), github.Reads(childHead)
			writing.Store(true)
			if row.refusedBy != "" {
				requireTheStateWriteRefused(t, handler, database, issues, row.refusedBy)
			} else {
				apitest.RequireTaken(t, "close the parent and its child", apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(parent),
					map[string]any{"state": "done", "reason": "Delivered.", "include_children": true}, "alice"), http.StatusOK)
				for _, issue := range issues {
					apitest.CloseCheckStatus(t, database, issue, "done", true)
				}
			}
			if parentReads, childReads = github.Reads(parentHead)-parentReads, github.Reads(childHead)-childReads; parentReads != 2 || childReads != 2 {
				t.Errorf("the write listed the runs of the parent's head %d times and of the child's head %d times, want each again once the document had settled", parentReads, childReads)
			}
		})
	}
}

func TestACloseReadsACheckThatIsStoredAndNotYetInTheOpenDocument(t *testing.T) {
	t.Parallel()
	const unpassed = "d1 (no, no_result)"
	type refusedClose struct {
		send    func(*testing.T, testserver.CloseRig) *httptest.ResponseRecorder
		refused func(*testing.T, *httptest.ResponseRecorder)
	}
	byStatus := func(route closeRoute) refusedClose {
		return refusedClose{
			send: func(t *testing.T, rig testserver.CloseRig) *httptest.ResponseRecorder {
				return route.send(t, rig.Handler, rig.Issue, "done")
			},
			refused: func(t *testing.T, response *httptest.ResponseRecorder) {
				apitest.RequireRefused(t, response, http.StatusConflict, apitest.CloseCheckNotPassing, unpassed)
			},
		}
	}
	for name, route := range map[string]refusedClose{
		"PATCH":           byStatus(patchRoute),
		"the state route": byStatus(stateRoute),
		"the close route": {
			send: func(t *testing.T, rig testserver.CloseRig) *httptest.ResponseRecorder {
				return rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
			},
			refused: func(t *testing.T, response *httptest.ResponseRecorder) {
				testserver.WantCloseRefused(t, response, apicode.CloseCheckPending, unpassed)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, documents := testserver.NewParkingCloseRig(t, "VCLP")
			apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{})
			verification := rig.Verification(t, "Nothing to check.\n")
			rig.ProtectedMerge(t, 70)
			testserver.AwaitBackgroundWrites(t, rig.Served)
			apitest.ConnectBrowserPeer(t, documents, verification)
			before := rig.Status(t)
			parked := &closeRig{
				database: rig.Database, handler: rig.Handler, closing: documents, cases: map[string]string{"verification.md": verification},
			}
			publish := parked.parkAWrite(t, "verification.md", apitest.CloseDocumentCheck)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- route.send(t, rig) }()
			testwait.Eventually(t, "the close to answer, or to wait for the write", func() bool {
				return len(answered) == 1 || rig.Database.Pool.WritersInMemoryForTest() == 1
			})
			publish()
			route.refused(t, testwait.Receive(t, "the close to answer", answered))
			if now := rig.Status(t); now != before {
				t.Errorf("the issue is %s after the close, want %s", now, before)
			}
		})
	}
}

func mergedAtOneHead(t *testing.T, handler http.Handler, database *store.Store, head string) []string {
	t.Helper()
	parent := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "The parent").Key
	issues := []string{parent, childInRepository(t, handler, parent, apitest.CloseCheckRepo, "The child")}
	for index, issue := range issues {
		apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckKept))
		apitest.WriteHeadOnBase(t, database, apitest.CloseCheckRepo, 12+index, head, "merged", issue, "main")
	}
	return issues
}
