//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	unheadedCommit       = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	secondUnheadedCommit = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
	linkedUnheadedCommit = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
)

const standInInstallation = 77

const (
	passAtHead     = "k1's pass at the head"
	failAtHead     = "k3's fail at the head"
	passAtUnheaded = "k1's pass at a commit no head names"
	passAtSecond   = "k1's pass at a second commit no head names"
	passAtLinked   = "k1's pass at a commit of the linked repository no head names"
	trunkAtLinked  = "k5's pass at a commit of the linked repository no head names"
)

var (
	notKnownResult = model.CommitUnknown + " (" + model.ReasonReadFailed + ")"
	notKnownPass   = model.PassStandsUnknown + " (" + model.PassStandsReasonReadFailed + ")"
)

func TestAFailedDiscoveryLeavesTheCheckNotKnown(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	for _, row := range []struct {
		name     string
		answer   discoveryAnswer
		attempts int
	}{
		{"gateway failure exhausts retries", discoveryBadGateway, pageAttempts},
		{"server failure is terminal", discoveryServerError, 1},
		{"a refusal in a readable repository is terminal", discoveryRefused, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig, head := newDiscoveryIssue(t, appKey, false)
				rig.Record(t, passAtSecond, "k1", "pass", secondUnheadedCommit)
				key := pullsKey(parityRepo, unheadedCommit)
				rig.github.Answer(key, row.answer)
				before := rig.github.Snapshot()
				rig.Record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				wantAsked(t, rig.github.Since(before), key, row.attempts)

				read := readWithoutGitHub(t, rig, caller, "the read after the writer's discovery failed")
				notKnown(t, rig, read, head)
			})
		})
	}

	t.Run("failure reading stored heads", func(t *testing.T) {
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.Record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			rig.Record(t, passAtSecond, "k1", "pass", secondUnheadedCommit)
			(*api.ServerStoredHeadsReadContextForTest(rig.served)) = func(ctx context.Context, _, sha string) context.Context {
				if sha != unheadedCommit {
					return ctx
				}
				failing, cancel := context.WithCancel(ctx)
				cancel()
				return failing
			}
			read := readWithoutGitHub(t, rig, caller, "the read whose stored-head lookup fails")
			notKnown(t, rig, read, head)
		})
	})
}

func TestAnUnreadDefaultBranchDoesNotHideAFailedLinkedMergeDiscovery(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiscoveryRig(t, appKey, "FDAU")
		rig.Upload(t, parityBeforeMergeCheck+"\n"+parityAfterMergeCheck)
		storeParityHead(t, rig.stack.rig.Database, 41, apitest.HeadCommit, rig.issue, rig.clock.Now().Add(-time.Hour))
		rig.linksTools(t)
		rig.github.Answer(pullsKey(parityLinkedRepo, linkedUnheadedCommit), discoveryBadGateway)
		rig.recordLinked(t)
		apitest.WriteKnownMergeOnBase(t, rig.stack.rig.Database, parityRepo, 51, apitest.HeadCommit, rig.issue, "slice/one", apitest.MergeCommit)
		apitest.SeedExec(t, rig.stack.rig.Database, "remove the default branch learned during project setup",
			`delete from repository_default_branches where repo = $1`, parityRepo)
		if err := delivery.RecordRepositoryRefused(t.Context(), rig.stack.rig.Database.Pool, parityRepo,
			"GitHub answered 404 for the repository", "repository_read"); err != nil {
			t.Fatal(err)
		}

		read, asked := rig.Read(t, caller, "the default branch is unread and discovery failed in a linked repository")
		if len(asked) != 0 {
			t.Errorf("the stored failures required GitHub calls %v, want none", asked)
		}
		apitest.ComparedNothing(t, read, "m1", model.ReasonReadFailed, model.PassStandsUnknown)
		wantPass(t, read, "m1", notKnownPass)
	})
}

// If this test fails because it is brittle, delete it.
func TestAFailedDiscoveryReadsTheChecksThatNameTheirCIRepo(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)

	t.Run("a check CI proves whose heads the failed discovery could add to reads unknown for read_failed, its subject keeping its runs' answer, and a check whose ci_repo names another repository keeps its answer", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := newDiscoveryRig(t, appKey, "FDC")
			rig.Upload(t, apitest.CiCheckBlock("c1", apitest.CiCheckKept)+"\n"+
				apitest.CiCheckBlock("c2", apitest.CiCheckOrdinary+` ci_check="go-vet" ci_repo="`+parityRepo+`"`)+"\n"+parityBeforeMergeCheck)
			storeParityHead(t, rig.stack.rig.Database, 41, apitest.HeadCommit, rig.issue, rig.clock.Now().Add(-time.Hour))
			head := fmt.Sprintf("pull request 41 at %.7s", apitest.HeadCommit)
			rig.stack.deliversRuns(apitest.HeadCommit, apitest.CompletedRun(11, apitest.CiCheckRun, "success"), apitest.CompletedRun(12, "go-vet", "success"))
			rig.linksTools(t)
			rig.github.Answer(pullsKey(parityLinkedRepo, linkedUnheadedCommit), discoveryServerError)
			rig.recordLinked(t)

			read, asked := rig.Read(t, caller, "the read whose discovery of the linked commit fails")
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), 0)
			rig.wantStands(t, read, "k1", passAtLinked, notKnownResult+" of "+parityLinkedRepo)
			wantPass(t, read, "k1", notKnownPass, head+": no (no_result)")
			wantPass(t, read, "c1", notKnownPass, head+": yes")
			wantPass(t, read, "c2", model.PassStandsYes, head+": yes")
		})
	})

	t.Run("a branch check scoped by ci_repo with no known merge reads unknown for read_failed when commit-pulls exhausts its 502 retries", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name, check, scope string
			recorded           bool
			bases              []string
			nothing            string
		}{
			{"default_branch scoped to the issue's own repository", "d1", `when="default_branch" ci_repo="` + parityRepo + `"`, true, []string{"branch main"}, ""},
			{"after_merge scoped to the issue's own repository", "m1", `when="after_merge" ci_repo="` + parityRepo + `"`, true, nil, model.ReasonReadFailed},
			{"after_merge scoped to a linked repository", "m1", `when="after_merge" ci_repo="` + parityLinkedRepo + `"`, false, nil, model.ReasonNotMerged},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
					rig := newDiscoveryRig(t, appKey, "FDS")
					rig.linksTools(t)
					rig.Upload(t, parityBeforeMergeCheck+"\n"+apitest.CiCheckBlock(row.check, apitest.CiCheckOrdinary+" "+row.scope))
					const branchPass = "the scoped branch check's pass before the missed merge"
					if row.recorded {
						if row.check == "d1" {
							storeParityBranch(t, rig.stack.rig.Database, parityRepo, secondUnheadedCommit, true, rig.clock.Now())
						}
						rig.Record(t, branchPass, row.check, "pass", secondUnheadedCommit)
					}
					rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
					rig.Record(t, passAtUnheaded, "k1", "pass", unheadedCommit)

					read, asked := rig.Read(t, caller, "the read whose failed discovery hides the issue's merge from a scoped check")
					wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
					wantComparedWith(t, read, row.check, row.bases...)
					if nothing := apitest.CheckOf(t, read, row.check).ComparedNothing; nothing != row.nothing {
						t.Errorf("%s compares with nothing for %q, want %q", row.check, nothing, row.nothing)
					}
					if row.recorded {
						rig.wantStands(t, read, row.check, branchPass, notKnownResult)
					}
					if row.nothing == model.ReasonNotMerged {
						wantPass(t, read, row.check, "no (no_result)")
					} else {
						wantPass(t, read, row.check, notKnownPass)
					}
				})
			})
		}
	})

	t.Run("default_branch scoped to a linked repository with no known merge reads its result there unknown for read_failed naming that repository when that repository's discovery exhausts its 502 retries", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := newDiscoveryRig(t, appKey, "FDLB")
			rig.Upload(t, parityBeforeMergeCheck+"\n"+apitest.CiCheckBlock("d1", apitest.CiCheckOrdinary+` when="default_branch" ci_repo="`+parityLinkedRepo+`"`))
			rig.linksTools(t)
			storeParityBranch(t, rig.stack.rig.Database, parityLinkedRepo, linkedUnheadedCommit, true, rig.clock.Now())
			rig.github.Answer(pullsKey(parityLinkedRepo, linkedUnheadedCommit), discoveryBadGateway)
			rig.recordOfLinked(t, linkedTrunkPass, "d1", linkedUnheadedCommit)
			rig.recordLinked(t)

			read, asked := rig.Read(t, caller, "the read whose failed linked discovery may hide the issue's first merge from a check scoped to that repository")
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), 0)
			wantComparedWith(t, read, "d1", "branch main of "+parityLinkedRepo)
			rig.wantStands(t, read, "d1", linkedTrunkPass, notKnownResult+" of "+parityLinkedRepo)
			wantPass(t, read, "d1", notKnownPass)
		})
	})

	t.Run("default_branch scoped to the issue's own repository keeps its answer when only a linked discovery exhausts its 502 retries", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := newDiscoveryRig(t, appKey, "FDO")
			rig.Upload(t, parityBeforeMergeCheck+"\n"+apitest.CiCheckBlock("d1", apitest.CiCheckOrdinary+` when="default_branch" ci_repo="`+parityRepo+`"`))
			rig.linksTools(t)
			storeParityBranch(t, rig.stack.rig.Database, parityRepo, secondUnheadedCommit, true, rig.clock.Now())
			rig.Record(t, trunkPass, "d1", "pass", secondUnheadedCommit)
			rig.github.Answer(pullsKey(parityLinkedRepo, linkedUnheadedCommit), discoveryBadGateway)
			rig.recordLinked(t)

			read, asked := rig.Read(t, caller, "the read whose only failed discovery is of the linked repository")
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), 0)
			wantComparedWith(t, read, "d1", "branch main")
			rig.wantStands(t, read, "d1", trunkPass, model.CommitAtBasis+" branch main")
			wantPass(t, read, "d1", model.PassStandsYes)
		})
	})

	t.Run("default_branch scoped to a linked repository keeps the check's basis spelling when the result row uses another case", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := newDiscoveryRig(t, appKey, "FDSPELL")
			rig.Upload(t, apitest.CiCheckBlock("d1", apitest.CiCheckOrdinary+` when="default_branch" ci_repo="`+parityLinkedRepo+`"`))
			rig.linksTools(t)
			const branchPass = "the scoped linked branch's pass"
			storeParityBranch(t, rig.stack.rig.Database, parityLinkedRepo, linkedUnheadedCommit, true, rig.clock.Now())
			rig.recordOfLinked(t, branchPass, "d1", linkedUnheadedCommit)
			rig.spellCommitRepo(t, branchPass, "Acme/Tools")

			read, _ := rig.Read(t, caller, "the scoped linked branch read with a differently cased result repository")
			compared := apitest.CheckOf(t, read, "d1").ComparedWith
			if len(compared) != 1 || compared[0].Repo != parityLinkedRepo {
				t.Fatalf("the scoped check's basis is %+v, want repository %s", compared, parityLinkedRepo)
			}
			rig.wantStands(t, read, "d1", branchPass, model.CommitAtBasis+" branch main of "+parityLinkedRepo)
			wantPass(t, read, "d1", model.PassStandsYes)
		})
	})
}

const (
	trunkPass       = "d1's pass at a commit of the own default branch"
	linkedTrunkPass = "d1's pass at a commit of the linked repository"
)

func TestACommitPullWriterRetainsAnEarlierHeadWhenTheNextWriteFails(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	for _, failure := range []struct {
		name    string
		pulls   func(issue string) string
		written string
	}{
		{
			name: "the store fails before it writes a head",
			pulls: func(issue string) string {
				return "[" + parityOpenPullTitled(61, unheadedCommit, issue+" the work") + "]"
			},
		},
		{
			name: "the store fails after it wrote an earlier head of the same answer",
			pulls: func(issue string) string {
				return "[" + parityOpenPullTitled(60, secondUnheadedCommit, issue+" the first half") + "," +
					parityOpenPullTitled(61, unheadedCommit, issue+" the work") + "]"
			},
			written: fmt.Sprintf("pull request head %s#60 at %s, base main, open, issue ", parityRepo, secondUnheadedCommit),
		},
	} {
		t.Run(failure.name, func(t *testing.T) {
			t.Parallel()
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig := newStoreFailureRig(t, appKey, failure.pulls)
				database := rig.stack.rig.Database
				reads := testResultsFactReads(rig.stack.rig.Deps)
				fact := delivery.MissingFact{Kind: delivery.FactCommitPulls, Repo: parityRepo, Commit: unheadedCommit}
				refuseHeadWrites(t, database, 61)
				before := rig.github.Snapshot()
				if err := reads.Resolve(t.Context(), fact); err == nil || !strings.Contains(err.Error(), "this test refuses the write of pull request 61") {
					t.Fatalf("commit-pull writer answered %v, want the store refusal for #61", err)
				}
				wantAsked(t, rig.github.Since(before), pullsKey(parityRepo, unheadedCommit), 1)
				rows := parityRows(t, database)
				if failure.written != "" && !rows[failure.written+rig.issue] {
					t.Errorf("the stored rows are %v, want the earlier successful write %s", slices.Sorted(maps.Keys(rows)), failure.written+rig.issue)
				}
				if coverage, err := delivery.StoredCommitPullCoverage(t.Context(), database.Pool, parityRepo, []string{unheadedCommit}); err != nil || len(coverage) != 0 {
					t.Fatalf("coverage after the store rejected #61 = %v, %v, want no row", coverage, err)
				}
				read := readWithoutGitHub(t, rig, caller, "the read after the failed writer")
				stands := apitest.ResultRead(t, read, "k1", rig.ids[passAtUnheaded]).CommitStands
				if stands == nil || stands.Answer != model.CommitUnknown {
					t.Fatalf("the store did not keep #61, but the result stands at %+v", stands)
				}

				allowHeadWrites(t, database)
				before = rig.github.Snapshot()
				if err := reads.Resolve(t.Context(), fact); err != nil {
					t.Fatalf("retry the commit-pull writer: %v", err)
				}
				wantAsked(t, rig.github.Since(before), pullsKey(parityRepo, unheadedCommit), 1)
				read = readWithoutGitHub(t, rig, caller, "the read after the successful writer retry")
				rig.wantStands(t, read, "k1", passAtUnheaded, fmt.Sprintf("%s pull request 61 at %.7s", model.CommitAtBasis, unheadedCommit))
			})
		})
	}
}

type discoveryCaller struct {
	who, token string
}

var (
	discoveryWriter   = discoveryCaller{who: "a writer", token: parityWriterToken}
	discoveryReadOnly = discoveryCaller{who: "a read-only caller", token: parityReadOnlyToken}
	discoveryCallers  = []discoveryCaller{discoveryWriter, discoveryReadOnly}
)

func forEachCaller(t *testing.T, row func(t *testing.T, caller discoveryCaller)) {
	t.Helper()
	for _, caller := range discoveryCallers {
		t.Run(caller.who, func(t *testing.T) {
			t.Parallel()
			row(t, caller)
		})
	}
}

type discoveryAnswer struct {
	status int
	header map[string]string
	body   string
}

func (a discoveryAnswer) Write(w http.ResponseWriter) {
	for name, value := range a.header {
		w.Header().Set(name, value)
	}
	w.WriteHeader(a.status)
	fmt.Fprint(w, a.body)
}

var (
	discoveryBadGateway  = discoveryAnswer{status: http.StatusBadGateway, body: `{"message":"Bad Gateway"}`}
	discoveryServerError = discoveryAnswer{status: http.StatusInternalServerError, body: `{"message":"Internal Server Error"}`}
	discoveryRefused     = discoveryAnswer{status: http.StatusForbidden, body: `{"message":"Resource not accessible by integration"}`}
	discoveryRateLimited = discoveryAnswer{
		status: http.StatusForbidden,
		header: map[string]string{"X-RateLimit-Remaining": "0", "Retry-After": "60"},
		body:   fmt.Sprintf(`{"message":"API rate limit exceeded for installation ID %d."}`, standInInstallation),
	}
)

func discoveryAnswered(body string) discoveryAnswer {
	return discoveryAnswer{status: http.StatusOK, body: body}
}

type discoveryGitHub struct {
	mu      sync.Mutex
	asked   map[string]int
	answers map[string]discoveryAnswer
	hold    func(w http.ResponseWriter, r *http.Request, key string) bool
}

func pullsKey(repo, sha string) string {
	return "the pull requests of " + repo + " at " + sha
}

func messagesKey(repo string, number int) string {
	return fmt.Sprintf("the commit messages of %s#%d", repo, number)
}

func discoveryKey(r *http.Request, route string) string {
	repo := standInRepo(r)
	switch route {
	case parityPulls:
		return pullsKey(repo, r.PathValue("sha"))
	case parityPullCommits:
		number, _ := strconv.Atoi(r.PathValue("number"))
		return messagesKey(repo, number)
	}
	return route + " of " + repo
}

func (g *discoveryGitHub) intercept(w http.ResponseWriter, r *http.Request, route string) bool {
	for _, name := range []string{"owner", "repo"} {
		if value := r.PathValue(name); value != "" {
			r.SetPathValue(name, strings.ToLower(value))
		}
	}
	key := discoveryKey(r, route)
	g.mu.Lock()
	g.asked[key]++
	hold := g.hold
	g.mu.Unlock()
	if hold != nil && hold(w, r, key) {
		return true
	}
	g.mu.Lock()
	answer, given := g.answers[key]
	g.mu.Unlock()
	if !given {
		return false
	}
	answer.Write(w)
	return true
}

func (g *discoveryGitHub) Answer(key string, answer discoveryAnswer) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answers[key] = answer
}

func (g *discoveryGitHub) Holds(hold func(w http.ResponseWriter, r *http.Request, key string) bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hold = hold
}

func (g *discoveryGitHub) Snapshot() map[string]int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return maps.Clone(g.asked)
}

func (g *discoveryGitHub) Since(before map[string]int) map[string]int {
	made := map[string]int{}
	for key, count := range g.Snapshot() {
		if count > before[key] {
			made[key] = count - before[key]
		}
	}
	return made
}

type pullsGate struct {
	mu      sync.Mutex
	arrived chan string
	waiting map[string]chan *discoveryAnswer
	open    bool
}

func newPullsGate() *pullsGate {
	return &pullsGate{arrived: make(chan string, 64), waiting: map[string]chan *discoveryAnswer{}}
}

func (g *pullsGate) Hold(w http.ResponseWriter, r *http.Request, key string) bool {
	sha := r.PathValue("sha")
	if key != pullsKey(parityRepo, sha) {
		return false
	}
	answer := make(chan *discoveryAnswer, 1)
	g.mu.Lock()
	if g.open {
		g.mu.Unlock()
		return false
	}
	g.waiting[sha] = answer
	g.mu.Unlock()
	g.arrived <- sha
	select {
	case given := <-answer:
		if given == nil {
			return false
		}
		given.Write(w)
		return true
	case <-r.Context().Done():
		return true
	}
}

func (g *pullsGate) Answer(sha string, given *discoveryAnswer) {
	g.mu.Lock()
	waiting := g.waiting[sha]
	delete(g.waiting, sha)
	g.mu.Unlock()
	waiting <- given
}

func (g *pullsGate) Release() {
	g.mu.Lock()
	g.open = true
	waiting := g.waiting
	g.waiting = map[string]chan *discoveryAnswer{}
	g.mu.Unlock()
	for _, held := range waiting {
		held <- nil
	}
}

type discoveryRig struct {
	stack    *parityStack
	identity *parityPair
	served   *api.ServerForTest
	caller   *testserver.BrokerCaller
	clock    *parityClock
	github   *discoveryGitHub
	issue    string
	ids      map[string]string
	names    map[string]string
}

func newDiscoveryRig(t *testing.T, appKey, project string) *discoveryRig {
	t.Helper()
	return newDiscoveryRigWith(t, appKey, project, nil)
}

func newDiscoveryRigWith(t *testing.T, appKey, project string, configure func(*testserver.TestServerOptions)) *discoveryRig {
	t.Helper()
	identity := newParityIdentity(t, appKey)
	stack := identity.stackWith(t, "the row's Dispatch", parityWriterToken, configure)
	github := &discoveryGitHub{asked: map[string]int{}, answers: map[string]discoveryAnswer{}}
	stack.github.intercepts(github.intercept)
	issue := testserver.IssueInRepository(t, stack.rig.Handler, project, parityRepo, "Work whose commits GitHub is asked about")
	return &discoveryRig{
		stack: stack, identity: identity, served: stack.rig.Served, caller: identity.caller, clock: identity.clock,
		github: github, issue: issue.Key, ids: map[string]string{}, names: map[string]string{},
	}
}

func newDiscoveryIssue(t *testing.T, appKey string, merged bool) (*discoveryRig, string) {
	t.Helper()
	rig := newDiscoveryRig(t, appKey, "FDQ")
	rig.Upload(t, siblingChecks)
	head := fmt.Sprintf("pull request 41 at %.7s", apitest.HeadCommit)
	if merged {
		apitest.WriteKnownMergeOnBase(t, rig.stack.rig.Database, parityRepo, 51, apitest.HeadCommit, rig.issue, "main", apitest.MergeCommit)
		head = fmt.Sprintf("pull request 51 at %.7s", apitest.HeadCommit)
	} else {
		storeParityHead(t, rig.stack.rig.Database, 41, apitest.HeadCommit, rig.issue, rig.clock.Now().Add(-time.Hour))
	}
	rig.Record(t, passAtHead, "k1", "pass", apitest.HeadCommit)
	rig.Record(t, failAtHead, "k3", "fail", apitest.HeadCommit)
	return rig, head
}

func newStoreFailureRig(t *testing.T, appKey string, pulls func(issue string) string) *discoveryRig {
	t.Helper()
	rig := newDiscoveryRig(t, appKey, "FDS")
	rig.Upload(t, parityBeforeMergeCheck)
	keyless, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: rig.stack.rig.Database})
	result := testserver.RecordStored(t, keyless, rig.issue, "k1", unheadedCommit)
	rig.ids[passAtUnheaded], rig.names[result.ID] = result.ID, passAtUnheaded
	rig.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered(pulls(rig.issue)))
	return rig
}

func (r *discoveryRig) Upload(t *testing.T, verification string) {
	t.Helper()
	apitest.UploadDocument(t, r.stack.rig.Handler, "/api/v1/issues/"+r.issue, "verification.md", verification)
}

func (r *discoveryRig) Record(t *testing.T, name, check, verdict, commit string) {
	t.Helper()
	var fields map[string]any
	if verdict == "fail" {
		fields = map[string]any{"failed": 1}
	}
	response := testserver.RecordResult(t, r.stack.rig.Handler, r.issue, apitest.ResultBody(check, verdict, commit, fields))
	if response.Code != http.StatusCreated {
		t.Fatalf("record %s: status=%d body=%s", name, response.Code, response.Body.String())
	}
	id := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
	r.ids[name], r.names[id] = id, name
}

func (r *discoveryRig) linksTools(t *testing.T) {
	t.Helper()
	r.stack.github.linksTo(parityLinked{held: []string{linkedUnheadedCommit}, states: map[int]string{7: "open"}})
	apitest.LinkPullRequests(t, r.stack.rig.Handler, r.issue, "https://github.com/"+parityLinkedRepo+"/pull/7")
}

func (r *discoveryRig) recordLinked(t *testing.T) {
	t.Helper()
	r.recordOfLinked(t, passAtLinked, "k1", linkedUnheadedCommit)
}

func (r *discoveryRig) recordOfLinked(t *testing.T, name, check, commit string) {
	t.Helper()
	r.Record(t, name, check, "pass", commit)
	if repo := apitest.StoredCommitRepo(t, r.stack.rig.Database, displaymodel.CheckResult{ID: r.ids[name]}); repo == nil || *repo != parityLinkedRepo {
		t.Fatalf("%s is stored as of %v, want %s", name, repo, parityLinkedRepo)
	}
}

func (r *discoveryRig) spellCommitRepo(t *testing.T, name, repo string) {
	t.Helper()
	if _, err := r.stack.rig.Database.Pool.Exec(context.Background(),
		`update check_results set commit_repo = $2 where id = $1::uuid`, r.ids[name], repo); err != nil {
		t.Fatalf("store %s as the repository of %s: %v", repo, name, err)
	}
}

func (r *discoveryRig) namesUnattributedPull() {
	r.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered("["+parityOpenPullTitled(62, unheadedCommit, "Tidy the build")+"]"))
}

const pastHeadCommit = "c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4"

func (r *discoveryRig) namesPullPast() {
	r.github.Answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered("["+parityOpenPullTitled(62, pastHeadCommit, "Tidy the build")+"]"))
}

func (r *discoveryRig) Read(t *testing.T, caller discoveryCaller, what string) (apitest.IssueResults, map[string]int) {
	t.Helper()
	return r.ReadAt(t, caller, core.NoCommitNamedForTest, what)
}

func (r *discoveryRig) ReadAt(t *testing.T, caller discoveryCaller, at, what string) (apitest.IssueResults, map[string]int) {
	t.Helper()
	before := r.github.Snapshot()
	response := testwait.Receive(t, what, r.startAt(t, t.Context(), caller, at))
	read := r.Finish(t, response, caller, what)
	asked := r.github.Since(before)
	t.Logf("%s, by %s, asked GitHub %v", what, caller.who, asked)
	return read, asked
}

func (r *discoveryRig) start(t *testing.T, ctx context.Context, caller discoveryCaller) <-chan *httptest.ResponseRecorder {
	t.Helper()
	return r.startAt(t, ctx, caller, core.NoCommitNamedForTest)
}

func (r *discoveryRig) startAt(t *testing.T, ctx context.Context, caller discoveryCaller, at string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	settleAndQuiesce(t, r.stack.rig, r.stack.documentClock)
	path := "/api/v1/issues/" + r.issue + "/results"
	if at != core.NoCommitNamedForTest {
		path += "?at=" + at
	}
	request := r.caller.Presenting(t, http.MethodGet, path, caller.token, nil).WithContext(ctx)
	response := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answer := httptest.NewRecorder()
		r.stack.rig.Handler.ServeHTTP(answer, request)
		response <- answer
	}()
	return response
}

func (r *discoveryRig) Finish(t *testing.T, response *httptest.ResponseRecorder, caller discoveryCaller, what string) apitest.IssueResults {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s, by %s: status=%d body=%s", what, caller.who, response.Code, response.Body.String())
	}
	read := apitest.DecodeBody[apitest.IssueResults](t, response)
	t.Logf("%s, by %s, answered %s", what, caller.who, r.summary(read))
	return read
}

func (r *discoveryRig) summary(read apitest.IssueResults) string {
	var checks []string
	for _, check := range read.Checks {
		bases := parityBases(check)
		slices.Sort(bases)
		results := make([]string, 0, len(check.Results))
		for _, result := range check.Results {
			name := r.names[result.ID]
			if name == "" {
				name = "a result Dispatch derived"
			}
			results = append(results, name+" "+standsText(result.CommitStands))
		}
		compared := fmt.Sprint(bases)
		if check.ComparedNothing != "" {
			compared = "nothing (" + check.ComparedNothing + ")"
		}
		checks = append(checks, fmt.Sprintf("%s compared with %s, pass_stands %s at %v: %s",
			check.BlockID, compared, passText(check.PassStands), subjectTexts(check.PassStands), strings.Join(results, "; ")))
	}
	return strings.Join(checks, " | ")
}

func (r *discoveryRig) wantStands(t *testing.T, read apitest.IssueResults, check, result, want string) {
	t.Helper()
	if got := standsText(apitest.ResultRead(t, read, check, r.ids[result]).CommitStands); got != want {
		t.Errorf("%s stands %q, want %q", result, got, want)
	}
}

func wantPass(t *testing.T, read apitest.IssueResults, check, want string, subjects ...string) {
	t.Helper()
	stands := apitest.CheckOf(t, read, check).PassStands
	if got := passText(stands); got != want {
		t.Errorf("%s answers pass_stands %q, want %q", check, got, want)
	}
	slices.Sort(subjects)
	if got := subjectTexts(stands); !slices.Equal(got, subjects) {
		t.Errorf("%s names the subjects %q, want %q", check, got, subjects)
	}
}

func wantComparedWith(t *testing.T, read apitest.IssueResults, check string, want ...string) {
	t.Helper()
	if got := parityBases(apitest.CheckOf(t, read, check)); !slices.Equal(got, want) {
		t.Errorf("%s compares with %q, want %q", check, got, want)
	}
}

func wantAsked(t *testing.T, asked map[string]int, key string, count int) {
	t.Helper()
	if asked[key] != count {
		t.Errorf("the read asked GitHub for %s %d times, want %d (all it asked: %v)", key, asked[key], count, asked)
	}
}

func standsText(stands *model.ResultCommitStands) string {
	if stands == nil {
		return "no answer"
	}
	text := stands.Answer
	if stands.Basis != nil {
		text += " " + parityBasisName(stands.Basis)
	}
	if stands.Reason != "" {
		text += " (" + stands.Reason + ")"
	}
	if stands.Repo != "" {
		text += " of " + stands.Repo
	}
	return text
}

func passText(stands displaymodel.CheckPassStands) string {
	if stands.Reason == "" {
		return stands.Answer
	}
	return stands.Answer + " (" + stands.Reason + ")"
}

func subjectTexts(stands displaymodel.CheckPassStands) []string {
	each := make([]string, 0, len(stands.Subjects))
	for _, subject := range stands.Subjects {
		text := parityBasisName(&subject.Basis) + ": " + subject.Answer
		if subject.Reason != "" {
			text += " (" + subject.Reason + ")"
		}
		each = append(each, text)
	}
	slices.Sort(each)
	return each
}

func notKnown(t *testing.T, rig *discoveryRig, read apitest.IssueResults, head string) {
	t.Helper()
	rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
	rig.wantStands(t, read, "k1", passAtSecond, notKnownResult)
	rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
	rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
	wantPass(t, read, "k1", notKnownPass, head+": yes")
	wantPass(t, read, "k3", notKnownPass, head+": no (fail)")
}

func historicalPass(index int) string {
	return fmt.Sprintf("k1's pass at historical commit %d", index)
}

func (r *discoveryRig) storeHead(t *testing.T, repo string, number int, issue string, complete bool) {
	t.Helper()
	eventAt := r.clock.Now()
	head := delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: unheadedCommit, HeadRef: "legion/x", BaseRef: "main",
		State: "open", AttributionSource: "none", AttributionComplete: complete, Title: "Tidy the build",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), EventAt: &eventAt,
	}
	if issue != "" {
		head.IssueKey, head.AttributionSource = &issue, "commit_message"
	}
	if err := delivery.UpsertPullRequestHead(context.Background(), r.stack.rig.Database.Pool, nil, head); err != nil {
		t.Fatalf("write the head of %s#%d: %v", repo, number, err)
	}
}

// refuseHeadWrites makes the test's own database refuse every write of a pull_request_heads row of
func refuseHeadWrites(t *testing.T, database *store.Store, number int) {
	t.Helper()
	for _, statement := range []string{
		`create function refuse_head_write() returns trigger language plpgsql as $$
		begin
			raise exception 'this test refuses the write of pull request %', new.number;
		end $$`,
		fmt.Sprintf(`create trigger refuse_head_write before insert or update on pull_request_heads
			for each row when (new.number = %d) execute function refuse_head_write()`, number),
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("refuse the writes of pull request %d: %v", number, err)
		}
	}
}

// allowHeadWrites drops refuseHeadWrites' refusal.
func allowHeadWrites(t *testing.T, database *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`drop trigger refuse_head_write on pull_request_heads`,
		`drop function refuse_head_write()`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("allow the writes of pull request heads again: %v", err)
		}
	}
}

func discoveryAnsweredJSON(body any) discoveryAnswer {
	text, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	return discoveryAnswered(string(text))
}

func (r *discoveryRig) answersLongHistory(message func(i int) string, compared *discoveryAnswer) {
	answersHistoryAt(r, unheadedCommit, "", message, compared)
}

func (r *discoveryRig) answersOneCommit(message string, updated time.Time) {
	repositoryID, pullID := apitest.TestPullIDs(parityRepo, 62)
	r.github.Answer(messagesKey(parityRepo, 62), discoveryAnsweredJSON([]map[string]any{{"sha": unheadedCommit, "commit": map[string]any{"message": message}}}))
	r.github.Answer(parityPull+" of "+parityRepo, discoveryAnsweredJSON(map[string]any{
		"id": pullID, "number": 62, "title": "Tidy the build", "body": "", "html_url": "https://github.com/" + parityRepo + "/pull/62",
		"state": "open", "merged": false, "updated_at": updated.UTC().Format(time.RFC3339), "commits": 1,
		"head": map[string]any{"ref": "legion/x", "sha": unheadedCommit, "repo": map[string]any{"id": repositoryID, "full_name": parityRepo}},
		"base": map[string]any{"ref": "main", "sha": longHistoryBase, "repo": map[string]any{"id": repositoryID, "full_name": parityRepo}},
	}))
}

func TestARecheckFailureLeavesTheSecondCheckNotKnown(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	const failAtUnheaded = "k3's fail at a commit no head names"
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiagnosticsRig(t, appKey, "RCK", nil)
		rig.Upload(t, siblingChecks)
		recordDiagnosticKeyless(t, rig, passAtUnheaded, "k1", unheadedCommit)
		handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: rig.stack.rig.Database})
		response := testserver.RecordResult(t, handler, rig.issue, apitest.ResultBody("k3", "fail", unheadedCommit, map[string]any{"failed": 1}))
		if response.Code != http.StatusCreated {
			t.Fatalf("record k3's fail: status=%d body=%s", response.Code, response.Body)
		}
		rig.ids[failAtUnheaded] = apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
		rig.namesUnattributedPull()
		rig.github.Answer(messagesKey(parityRepo, 62), discoveryServerError)
		const writer = "the-commit-discovery-writer"
		at := rig.clock.Now()
		if _, _, err := rig.served.Deps.Attributor.ReadThroughCommitPulls(delivery.WithReadID(t.Context(), writer),
			rig.stack.rig.Database.Pool, rig.served.Deps.ResultsGitHubForAPI(), rig.served.Deps.Events,
			parityRepo, unheadedCommit, at); err != nil {
			t.Fatalf("store the incomplete attribution: %v", err)
		}
		read, logID, lines := rig.readLogged(t, caller, "the read of the attribution the writer left incomplete")
		rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
		rig.wantStands(t, read, "k3", failAtUnheaded, notKnownResult)
		history := causeWant{dependencyStoredHeads, map[string]any{"repo": parityRepo, "number": float64(62), "commit": unheadedCommit}, "incomplete"}
		wantEarlier(t, lines, logID, history, earlierAt(writer, at, "500"))
		for _, line := range causeLines(lines, logID, history) {
			if checks, _ := line["checks"].([]any); !slices.Contains(checks, any("k1")) || !slices.Contains(checks, any("k3")) {
				t.Errorf("the line of 62's history read serves the checks %v, want k1 and k3", line["checks"])
			}
		}
	})
}

const longHistoryBase = "c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5"
