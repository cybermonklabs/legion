//go:build testhooks

package issuestate_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	exactCloseLater      = "4e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e"
	exactCloseChildHead  = "4e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e"
	exactCloseChildMerge = "4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e"
)

type exactCloseRig struct {
	handler       http.Handler
	database      *store.Store
	served        *api.ServerForTest
	issue, child  string
	github        *githubtest.Counter
	head          *atomic.Pointer[string]
	moves, unread *atomic.Bool
	refUnread     *atomic.Bool
	holdFails     *atomic.Bool
	refAsks       *atomic.Int64
	runs          *apitest.CheckRunsFake
}

func newExactCloseRig(t *testing.T) exactCloseRig {
	t.Helper()
	return newExactCloseRigOf(t, false, nil)
}

func newExactCloseRigOf(t *testing.T, group bool, runs *apitest.CheckRunsFake) exactCloseRig {
	t.Helper()
	merge := apitest.MergeCommit
	rig := exactCloseRig{head: &atomic.Pointer[string]{}, moves: &atomic.Bool{}, unread: &atomic.Bool{}, refUnread: &atomic.Bool{}, holdFails: &atomic.Bool{}, refAsks: &atomic.Int64{}, runs: runs}
	rig.head.Store(&merge)
	options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
		func(base, head string) (int, string) {
			if base == exactCloseLater && head == apitest.MergeCommit && rig.holdFails.CompareAndSwap(true, false) {
				return http.StatusBadGateway, ""
			}
			if base == "main" || base == exactCloseLater && head == apitest.MergeCommit ||
				(base == exactCloseLater || base == apitest.MergeCommit) && head == exactCloseChildMerge {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		},
		apitest.GitHubRoute{Pattern: "GET /repos/" + apitest.CloseCheckRepo, Handler: func(w http.ResponseWriter, _ *http.Request) {
			if rig.unread.Load() {
				w.WriteHeader(http.StatusBadGateway)
				fmt.Fprint(w, `{"message":"Bad Gateway"}`)
				return
			}
			fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, apitest.TestRepositoryIDOf(apitest.CloseCheckRepo), apitest.CloseCheckRepo)
		}},
		apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/git/ref/heads/{branch}", Handler: func(w http.ResponseWriter, r *http.Request) {
			if rig.refUnread.Load() {
				w.WriteHeader(http.StatusBadGateway)
				fmt.Fprint(w, `{"message":"Bad Gateway"}`)
				return
			}
			if rig.refAsks.Add(1) == 2 && rig.moves.Load() {
				moved := apitest.NewHeadCommit
				rig.head.Store(&moved)
			}
			fmt.Fprintf(w, `{"ref":%q,"object":{"sha":%q}}`, "refs/heads/"+r.PathValue("branch"), *rig.head.Load())
		}}, apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", Handler: runs.Serve})
	options.StagedCI = runs != nil
	rig.github = github
	rig.handler, rig.database, _, rig.served = testserver.NewRegisteredTestServer(t, options)
	rig.issue = testserver.IssueInRepository(t, rig.handler, "CLOSE", apitest.CloseCheckRepo, "A merged issue whose recovery the exact branch proves").Key
	closeCheckRefuseWrites(t, rig.database, "commit_holds", "true")
	rig.prove(t, rig.issue, 31, apitest.HeadCommit, apitest.MergeCommit, "k1", "k9")
	if group {
		rig.child = closeGroupMember(t, rig.handler, rig.issue, "A child whose recovery the same exact branch proves")
		rig.prove(t, rig.child, 32, exactCloseChildHead, exactCloseChildMerge, "k2", "k8")
	}
	testserver.AwaitBackgroundWrites(t, rig.served)
	testserver.AwaitSettledDocuments(t, rig.database)
	apitest.SeedExec(t, rig.database, "forget the branch answers the reads before the close stored", `delete from branch_commits`)
	(*api.ServerBranchesForTest(rig.served)) = delivery.Branches{}
	testserver.ForgetCommitPullReads(t, rig.served)
	rig.refAsks.Store(0)
	return rig
}

func (rig exactCloseRig) prove(t *testing.T, issue string, number int, head, merge, trunk, merged string) {
	t.Helper()
	checks := ":::check{#" + trunk + " when=\"default_branch\"}\nThe trunk builds.\n:::\n\n" + apitest.CiCheckBlock(merged, `when="after_merge"`)
	if rig.runs != nil {
		checks += "\n" + apitest.CiCheckBlock("k3", apitest.CiCheckKept)
		rig.runs.Set(head, apitest.CompletedRun(20, apitest.CiCheckRun, "success"))
	}
	apitest.CloseCheckDocument(t, rig.handler, issue, checks)
	apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, number, head, issue, "main", merge)
	apitest.VerifyFixturePullRepository(t, rig.database, apitest.CloseCheckRepo, number)
	fail := apitest.RecordBranchResultAsPerson(t, rig.handler, issue, "alice",
		apitest.ResultBody(trunk, "fail", apitest.MergeCommit, map[string]any{"failed": 1, "run_branch": "main"}))
	pass := apitest.RecordBranchResultAsPerson(t, rig.handler, issue, "bob",
		apitest.ResultBody(trunk, "pass", apitest.MergeCommit, map[string]any{"run_branch": "main"}))
	apitest.WantStatus(t, "say that the pass supersedes the fail", apitest.DispatchRequest(t, rig.handler, http.MethodPut,
		"/api/v2/results/"+pass.ID+"/supersession", apitest.SupersessionBody(fail.ID, "The repaired environment passed."), "alice"), http.StatusOK)
	testserver.RecordAfterMerge(t, rig.handler, issue, merged, "tester", "pass", exactCloseLater)
	results := apitest.ReadResults(t, rig.handler, issue)
	for _, check := range []string{trunk, merged} {
		if stands := apitest.CheckOf(t, results, check).PassStands; stands.Answer != model.PassStandsYes {
			t.Fatalf("before the close %s of %s stands %+v, want yes", check, issue, stands)
		}
	}
}

func (rig exactCloseRig) verifiedClose(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+rig.issue+"/close",
		map[string]any{"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, rig.database, rig.issue)}, "alice")
}

// A close that a schema install overtakes at its confirmation sends GitHub the requests of the same
// close undisturbed, no more and no fewer. A lookup that failed before the install is asked again,
// so the overtaken close closes the issue once GitHub answers it.
// A verified close that its first read refuses confirms nothing again, so no install meets it there.
//
//nolint:paralleltest // it installs a process-wide block schema.
func TestACloseAnInstallOvertakesAsksGitHubNothingTwice(t *testing.T) {
	const (
		repository = "GET /repos/" + apitest.CloseCheckRepo
		exact      = repository + "/git/ref/heads/main"
		hold       = repository + "/compare/" + exactCloseLater + "..." + apitest.MergeCommit
	)
	closes := map[string]func(*testing.T, exactCloseRig) *httptest.ResponseRecorder{
		"verified": func(t *testing.T, rig exactCloseRig) *httptest.ResponseRecorder { return rig.verifiedClose(t) },
	}
	for _, path := range closeRequestPaths {
		closes[path.name] = func(t *testing.T, rig exactCloseRig) *httptest.ResponseRecorder {
			return closeRequestClose(t, rig.handler, rig.issue, path)
		}
	}
	closeAsking := func(t *testing.T, request func(*testing.T, exactCloseRig) *httptest.ResponseRecorder, unread bool, installs ...pmdoc.BlockSchema) (status int, asked []string) {
		t.Helper()
		pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
		rig := newExactCloseRig(t)
		rig.unread.Store(unread)
		var confirmations atomic.Int64
		(*api.ServerCloseConfirmingForTest(rig.served)) = func(context.Context, string) func() {
			if at := int(confirmations.Add(1)); at <= len(installs) {
				if err := pmdoc.Install(installs[at-1]); err != nil {
					t.Errorf("install a schema while the close confirms its read: %v", err)
				}
				rig.unread.Store(false)
			}
			return nil
		}
		before := len(rig.github.Requests())
		response := request(t, rig)
		testserver.AwaitBackgroundWrites(t, rig.served)
		for _, request := range rig.github.Requests()[before:] {
			asked = append(asked, request.Method+" "+request.Path)
		}
		slices.Sort(asked)
		if got := int(confirmations.Load()); got <= len(installs) {
			t.Fatalf("the close confirmed %d reads, want one more after its %d installs: %d %s", got, len(installs), response.Code, response.Body)
		}
		return response.Code, asked
	}
	for name, request := range closes {
		for _, lookups := range []struct {
			name   string
			unread bool
			asks   []string
		}{
			{name: "every lookup answers", asks: []string{repository, exact, hold}},
			{name: "the repository's lookup fails until the install", unread: true, asks: []string{repository}},
		} {
			if name == "verified" && lookups.unread {
				continue
			}
			t.Run(name+", "+lookups.name, func(t *testing.T) {
				var want, got int
				var once, repeated []string
				t.Run("no install", func(t *testing.T) { want, once = closeAsking(t, request, lookups.unread) })
				t.Run("an install at its confirmation", func(t *testing.T) {
					got, repeated = closeAsking(t, request, lookups.unread, pmdoctest.CalloutKindCreatableSince(t, 1))
				})
				for _, ask := range lookups.asks {
					if !slices.Contains(once, ask) {
						t.Fatalf("the undisturbed close asked GitHub for %v, want %s among them", once, ask)
					}
				}
				if closed := want == http.StatusOK; closed == lookups.unread || got != http.StatusOK {
					t.Errorf("the undisturbed close answered %d and the overtaken one %d, want a refusal only from the undisturbed one whose lookup fails", want, got)
				}
				if !lookups.unread && !slices.Equal(repeated, once) {
					t.Errorf("the overtaken close asked GitHub for\n%s\nand the undisturbed one for\n%s", strings.Join(repeated, "\n"), strings.Join(once, "\n"))
				}
			})
		}
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAVerifiedCloseAnInstallOvertakesAsksAgainForALookupThatFailed(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := newExactCloseRig(t)
	rig.unread.Store(true)
	docs.OnTransactionSchemaCheckForTest(func() {
		if rig.unread.CompareAndSwap(true, false) {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				t.Errorf("install a schema while the close commits its refusal: %v", err)
			}
		}
	})
	defer docs.OnTransactionSchemaCheckForTest(nil)
	response := rig.verifiedClose(t)
	if rig.unread.Load() {
		t.Fatalf("the close answered %d %s and reached no commit, so no install overtook it", response.Code, response.Body)
	}
	testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAVerifiedCloseConfirmsAnExactBranchThatItReadsOnlyAfterAnInstall(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := newExactCloseRig(t)
	rig.refUnread.Store(true)
	rig.moves.Store(true)
	docs.OnTransactionSchemaCheckForTest(func() {
		if rig.refUnread.CompareAndSwap(true, false) {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				t.Errorf("install a schema while the close commits its refusal: %v", err)
			}
		}
	})
	defer docs.OnTransactionSchemaCheckForTest(nil)
	response := rig.verifiedClose(t)
	if rig.refUnread.Load() {
		t.Fatalf("the close answered %d %s and reached no commit, so no install overtook it", response.Code, response.Body)
	}
	testserver.WantCloseRefused(t, response, apicode.CloseCheckPending, "k1")
	apitest.CloseCheckStatus(t, rig.database, rig.issue, "triage", false)
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestACloseThatInstallsMeetAtItsConfirmationsCloses(t *testing.T) {
	const installs = 8
	schemas := [2]pmdoc.BlockSchema{pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1), pmdoctest.CalloutKindCreatableSince(t, 1)}
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, schemas[0])
			rig := newExactCloseRig(t)
			var confirmations atomic.Int64
			(*api.ServerCloseConfirmingForTest(rig.served)) = func(context.Context, string) func() {
				if at := confirmations.Add(1); at <= installs {
					if err := pmdoc.Install(schemas[at%2]); err != nil {
						t.Errorf("install a schema while the close confirms its read: %v", err)
					}
				}
				return nil
			}
			apitest.RequireTaken(t, "the close", closeRequestClose(t, rig.handler, rig.issue, path), http.StatusOK)
			if got := confirmations.Load(); got <= installs {
				t.Errorf("the close confirmed %d reads, want one after each of its %d installs", got, installs)
			}
			apitest.CloseCheckStatus(t, rig.database, rig.issue, "done", true)
		})
	}
}

// A stale attempt of a state write ends the answers that GitHub gave it, also where a schema install
// comes before the next attempt.
//
//nolint:paralleltest // it installs a process-wide block schema.
func TestAStateWriteAnInstallMeetsAfterAStaleAttemptReadsItsCIAgain(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := newExactCloseRigOf(t, false, apitest.NewCheckRunsFake())
	confirmations := closeRequestStaleOnce(t, rig.served, rig.database, rig.issue, 31)
	confirming := (*api.ServerCloseConfirmingForTest(rig.served))
	(*api.ServerCloseConfirmingForTest(rig.served)) = func(ctx context.Context, key string) func() {
		stale := confirming(ctx, key)
		if stale == nil {
			return nil
		}
		return func() {
			stale()
			rig.runs.Set(apitest.HeadCommit, apitest.CompletedRun(21, apitest.CiCheckRun, "failure"))
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				t.Errorf("install a schema after the stale attempt: %v", err)
			}
		}
	}
	answer := apitest.DispatchRequest(t, rig.handler, http.MethodPut, apitest.IssueStatePath(rig.issue), map[string]any{"state": "done"}, "alice")
	apitest.CloseCheckRefusal(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "k3 (no, fail)")
	if got := confirmations.Load(); got < 2 {
		t.Errorf("the close confirmed %d reads, want one more after its stale attempt", got)
	}
	apitest.CloseCheckStatus(t, rig.database, rig.issue, "triage", false)
}

func TestAGroupCloseAsksForTheExactBranchOfEachMember(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths[1:] {
		for _, moves := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, the branch loses the commit between the members: %t", path.name, moves), func(t *testing.T) {
				t.Parallel()
				rig := newExactCloseRigOf(t, true, nil)
				rig.moves.Store(moves)
				answer := apitest.DispatchRequest(t, rig.handler, path.method, path.path(rig.issue),
					map[string]any{path.field: "done", "include_children": true}, "alice")
				status, closed := "done", true
				if moves {
					status, closed = "triage", false
					apitest.CloseCheckRefusal(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "k1")
				} else {
					apitest.RequireTaken(t, "the group close", answer, http.StatusOK)
				}
				for _, issue := range []string{rig.issue, rig.child} {
					apitest.CloseCheckStatus(t, rig.database, issue, status, closed)
				}
			})
		}
	}
}

func TestAVerifiedCloseDecidesAgainAfterItsExactBranchMovedAtTheConfirmation(t *testing.T) {
	t.Parallel()
	rig := newExactCloseRig(t)
	rig.moves.Store(true)
	response := rig.verifiedClose(t)
	testserver.WantCloseRefused(t, response, apicode.CloseCheckPending, "k1")
	if asks := rig.refAsks.Load(); asks < 3 {
		t.Errorf("the close asked GitHub for the head of main %d times, want its read, its confirmation and a read again", asks)
	}
	apitest.CloseCheckStatus(t, rig.database, rig.issue, "triage", false)
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAGroupCloseConfirmsEveryIssueAgainAfterAnInstallReplacedTheReadThatStored(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	closeGroupReadsAgain(t, 2, 1, 2)
}
