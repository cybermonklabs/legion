//go:build testhooks

package issuestate_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	read, err := f.served.ReadCloseChecks(t.Context(), issue, nil, false)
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
	_, err = f.served.ConfirmCloseCheckRead(t.Context(), tx, issue, read)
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
	apitest.CloseCheckRefusal(t, response, http.StatusConflict, apitest.CloseCheckNotPassing, check)
	for _, issue := range issues {
		apitest.CloseCheckStatus(t, database, issue, "triage", false)
	}
	if after := apitest.CountRows(t, database, stateEvents, issues); after != before {
		t.Errorf("the refused write stored %d issue events, want none", after-before)
	}
	if messages := apitest.CountRows(t, database, `select count(*) from messages where issue_key = any($1)`, issues); messages != 0 {
		t.Errorf("the refused write stored %d messages, want none", messages)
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
		handler, database, served := closeCheckRunsServed(t, func(w http.ResponseWriter, r *http.Request) {
			github.Serve(w, r)
			if !writing.CompareAndSwap(true, false) {
				return
			}
			github.Set(head, apitest.CompletedRun(13, apitest.CiCheckRun, "failure"))
			changed := apitest.CiCheckBlock("k1", apitest.CiCheckKept) + "\nA note beside the check, changed.\n"
			if response := apitest.UploadVerification(t, handler, issue, changed); response.Code >= http.StatusMultipleChoices {
				t.Errorf("change the document during the close: %d %s", response.Code, response.Body.String())
			}
		}, nil)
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

type putsOffADocument struct {
	docs.API
	document atomic.Pointer[string]
}

func (p *putsOffADocument) PrepareIssueClose(ctx context.Context, issueKey string, deferred []docs.CloseSnapshot) error {
	document := p.document.Load()
	switch {
	case document == nil:
		return p.API.PrepareIssueClose(ctx, issueKey, deferred)
	case len(deferred) == 0:
		return &docs.ClosePreparationError{Snapshot: docs.CloseSnapshotForTest(*document), Err: docs.ErrDocumentTooLarge}
	}
	return nil
}

type stateWriteUnderRead struct {
	handler   http.Handler
	database  *store.Store
	served    *api.ServerForTest
	documents *docs.Service
	putsOff   *putsOffADocument
	issue     string
	document  string
}

const checksOfTheStateWrite = "\nA note beside the checks.\n"

func (s *stateWriteUnderRead) upload(t *testing.T) {
	text := apitest.CiCheckBlock("k1", apitest.CiCheckKept) + "\n" + apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary)
	response := apitest.UploadVerification(t, s.handler, s.issue, text+checksOfTheStateWrite+"\nAnother note.\n")
	apitest.RequireTaken(t, "change the document", response, http.StatusCreated)
	s.requireOwed(t, true)
}

func (s *stateWriteUnderRead) typeWords(t *testing.T) {
	stored := apitest.StoredUpdateCount(t, s.database, s.document)
	typeBlocks(t, s.documents, s.document, "Typed beside the checks.", true)
	apitest.AwaitStoredUpdates(t, s.database, s.document, stored+1)
	s.requireOwed(t, true)
}

func (s *stateWriteUnderRead) typeWordsNotStoredYet(t *testing.T) {
	if err := s.documents.HoldRoomPersistence(s.document, time.Hour); err != nil {
		t.Errorf("hold what the document stores: %v", err)
	}
	typeUnstored(t, s.documents, s.document, "Typed and never stored.", "Typed and never stored.")
	s.requireOwed(t, false)
}

func (s *stateWriteUnderRead) loseTheWords(t *testing.T) {
	if _, err := s.database.Pool.Exec(context.Background(), `
		create function refuse_document_update() returns trigger language plpgsql as $$
		begin raise exception 'the document stores nothing' using errcode = 'check_violation'; end $$;
		create trigger refuse_document_update before insert on doc_updates for each row execute function refuse_document_update()`); err != nil {
		t.Errorf("refuse what the document stores: %v", err)
	}
	if err := s.documents.ReleaseRoomPersistenceHold(s.document); err != nil {
		t.Errorf("release what the document stores: %v", err)
	}
	testserver.AwaitSettledDocuments(t, s.database)
}

func (s *stateWriteUnderRead) settle(t *testing.T) { testserver.AwaitSettledDocuments(t, s.database) }

func (s *stateWriteUnderRead) settleAndRecord(t *testing.T) {
	s.settle(t)
	testserver.CloseCheckResult(t, s.handler, s.issue, "k2", "fail", strings.Repeat("c", 40))
}

func (s *stateWriteUnderRead) putOff(*testing.T) { s.putsOff.document.Store(&s.document) }

func nothingChanges(*stateWriteUnderRead, *testing.T) {}

func (s *stateWriteUnderRead) requireOwed(t *testing.T, want bool) {
	if owed := apitest.DocumentOwesSettlement(t, s.database, s.document); owed != want {
		t.Errorf("the Verification document owes its settlement: %t, want %t", owed, want)
	}
}

func (s *stateWriteUnderRead) versions(t *testing.T) int64 {
	return apitest.CountRows(t, s.database, `select count(*) from artifact_versions where artifact_id = $1`, s.document)
}

func TestAStateWriteKeepsAReadingOnlyWhileItsDocumentHoldsWhatWasRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                  string
		before, first, second func(*stateWriteUnderRead, *testing.T)
		versions              int64
		reads                 int
		refusedBy             string
	}{
		{"it changed before the write and its settlement stores nothing", (*stateWriteUnderRead).upload, (*stateWriteUnderRead).settle, nothingChanges, 2, 1, "k2"},
		{"its settlement stores nothing", nothingChanges, (*stateWriteUnderRead).upload, (*stateWriteUnderRead).settle, 2, 2, "k1"},
		{"its settlement stores a version", nothingChanges, (*stateWriteUnderRead).typeWords, (*stateWriteUnderRead).settle, 2, 3, "k1"},
		{"its settlement stores nothing and a result arrives", nothingChanges, (*stateWriteUnderRead).upload, (*stateWriteUnderRead).settleAndRecord, 2, 3, "k1"},
		{"the close puts it off", nothingChanges, (*stateWriteUnderRead).upload, (*stateWriteUnderRead).putOff, 2, 3, "k1"},
		{"the words that were read are never stored", nothingChanges, (*stateWriteUnderRead).typeWordsNotStoredYet, (*stateWriteUnderRead).loseTheWords, 1, 3, "k1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			github := apitest.NewCheckRunsFake()
			head := strings.Repeat("c", 40)
			state := &stateWriteUnderRead{}
			var writing atomic.Bool
			var reads atomic.Int32
			options := closeCheckRunsOptions(t, func(w http.ResponseWriter, r *http.Request) {
				github.Serve(w, r)
				if !writing.Load() {
					return
				}
				switch reads.Add(1) {
				case 1:
					github.Set(head, apitest.CompletedRun(13, apitest.CiCheckRun, "failure"))
					row.first(state, t)
				case 2:
					row.second(state, t)
				}
			})
			options.DocumentTestHooks, options.BrowserPeers, options.DocumentClock = true, true, clocktest.Held()
			var deps core.Deps
			state.handler, state.database, deps, state.served = testserver.NewRegisteredTestServer(t, options)
			state.documents = deps.Docs.(*docs.Service)
			state.putsOff = &putsOffADocument{API: state.documents}
			api.ServerDepsForTest(state.served).Docs = state.putsOff
			state.issue = testserver.IssueInRepository(t, state.handler, "CLOSE", apitest.CloseCheckRepo, "Read under a changing document").Key
			apitest.CloseCheckDocument(t, state.handler, state.issue,
				apitest.CiCheckBlock("k1", apitest.CiCheckKept)+"\n"+apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary)+checksOfTheStateWrite)
			if err := state.database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and slug = 'verification-md'`, state.issue).Scan(&state.document); err != nil {
				t.Fatalf("read the Verification document: %v", err)
			}
			apitest.WriteHeadOnBase(t, state.database, apitest.CloseCheckRepo, 12, head, "merged", state.issue, "main")
			github.Set(head, apitest.CompletedRun(12, apitest.CiCheckRun, "success"))
			testserver.AwaitBackgroundWrites(t, state.served)
			state.settle(t)
			row.before(state, t)

			writing.Store(true)
			response := apitest.DispatchRequest(t, state.handler, http.MethodPut, apitest.IssueStatePath(state.issue),
				map[string]any{"state": "done", "reason": "Delivered."}, "alice")
			writing.Store(false)
			apitest.CloseCheckRefusal(t, response, http.StatusConflict, apitest.CloseCheckNotPassing, row.refusedBy)
			apitest.CloseCheckStatus(t, state.database, state.issue, "triage", false)

			if got := int(reads.Load()); got != row.reads {
				t.Errorf("the write listed the head's runs %d times, want %d", got, row.reads)
			}
			if got := state.versions(t); got != row.versions {
				t.Errorf("the document holds %d versions after the write, want %d", got, row.versions)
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
