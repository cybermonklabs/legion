//go:build testhooks

package checks_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type readsAtOnce struct {
	handler       http.Handler
	target        string
	keepsWaiting  string
	refusedAlone  int64
	requireAnswer func(what string, response *httptest.ResponseRecorder)
}

func requireDatabaseBusy(t *testing.T) func(what string, response *httptest.ResponseRecorder) {
	return func(what string, response *httptest.ResponseRecorder) {
		t.Helper()
		apitest.RequireTryAgain(t, what, response.Result(), apicode.DatabaseBusy)
	}
}

func TestReadsAtOnceAreRefusedOnlyAtTheLaterBoundWhileOneKeepsTheirConnection(t *testing.T) {
	t.Parallel()
	for name, build := range map[string]func(t *testing.T, bounded *store.Store) readsAtOnce{
		"the Legion board": func(t *testing.T, bounded *store.Store) readsAtOnce {
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: bounded})
			apitest.SeedLegionProjects(t, handler, "BOARD")
			apitest.NameLegionDaemon(t, handler, "BOARD", "http://legion-board.internal:13370")
			return readsAtOnce{
				handler: handler, target: "/api/v2/projects/BOARD/legion/board",
				keepsWaiting: "lock table issues, legion_reads in access exclusive mode", requireAnswer: requireDatabaseBusy(t),
			}
		},
		"the comparison of results": func(t *testing.T, bounded *store.Store) readsAtOnce {
			standIn := testserver.NewReadThroughStandIn(t, parityRepo)
			handler, _, served := standIn.Process(t, bounded)
			issue := testserver.IssueInRepository(t, handler, "SIDE", parityRepo, "Results of several commits")
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", parityBeforeMergeCheck)
			latencyResults(t, handler, issue.Key, "k1", 3)
			testserver.AwaitBackgroundWrites(t, served)
			testserver.ForgetCommitPullReads(t, served)
			asked := standIn.Fake.Asks(parityRepo)
			return readsAtOnce{
				handler: handler, target: "/api/v1/issues/" + issue.Key + "/results",
				keepsWaiting: "alter sequence pull_request_unread_marks rename to locked_unread_marks",
				requireAnswer: func(what string, response *httptest.ResponseRecorder) {
					requireDatabaseBusy(t)(what, response)
					if more := standIn.Fake.Asks(parityRepo) - asked; more != 0 {
						t.Errorf("%s: asked GitHub for the pull requests of %d commits, want none", what, more)
					}
				},
			}
		},
		"the single reads of reference-reads": func(t *testing.T, bounded *store.Store) readsAtOnce {
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: bounded})
			apitest.CreateReferenceAPIProject(t, handler, "CORE")
			issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE").Key
			targets := make([]string, 3)
			for index := range targets {
				targets[index] = "/api/v2/comments/" + apitest.CreateReferenceAPIComment(t, handler, issue, "A comment to read.").ID
			}
			return readsAtOnce{
				handler: handler, target: apitest.ReferenceReadsOf("v2", targets...),
				keepsWaiting: "lock table comments in access exclusive mode", refusedAlone: int64(len(targets) - 1),
				requireAnswer: func(what string, response *httptest.ResponseRecorder) {
					apitest.WantStatus(t, what, response, http.StatusOK)
					answered := 0
					for _, member := range apitest.DecodeBody[core.Page[graph.ReferenceRead]](t, response).Items {
						if member.Status == http.StatusOK {
							answered++
							continue
						}
						refused := httptest.NewRecorder()
						refused.Header().Set("Retry-After", member.RetryAfter)
						refused.WriteHeader(member.Status)
						refused.Body.Write(member.Body)
						requireDatabaseBusy(t)("the single read "+member.Read, refused)
					}
					if answered != 1 {
						t.Errorf("%s: %d single reads were answered, want the one that kept the connection", what, answered)
					}
				},
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			bounded := storetest.WithConnectionWaits(t, database, connwait.DefaultBounds)
			reads := build(t, bounded)
			unlock := apitest.HoldLock(t, database, reads.keepsWaiting)
			storetest.HoldConnections(t, bounded.Pool, 1)
			refusedBefore := bounded.Pool.Stat().CanceledAcquireCount()

			start, answered := time.Now(), make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				reads.handler.ServeHTTP(response, apitest.NewDispatchRequest(t, http.MethodGet, reads.target, nil, "alice"))
				answered <- response
			}()
			if reads.refusedAlone > 0 {
				testwait.Eventually(t, "the reads beside the one that keeps the connection to be refused", func() bool {
					return bounded.Pool.Stat().CanceledAcquireCount()-refusedBefore >= reads.refusedAlone
				})
				unlock()
			}
			response := testwait.Receive(t, "the answer", answered)
			if waited := time.Since(start); waited < connwait.DefaultBounds.Later {
				t.Errorf("a read was refused after %s, want no refusal before %s", waited, connwait.DefaultBounds.Later)
			}
			reads.requireAnswer(name, response)
		})
	}
}

func TestTheRefusalOfAResultsReadWaitsForNoRecordOfIt(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		commits int
		meets   func(t *testing.T, database *store.Store, hold func()) (meet http.HandlerFunc, kept func() bool)
	}{
		"the give-back of a permit that it did not use": {commits: 1, meets: func(t *testing.T, database *store.Store, hold func()) (http.HandlerFunc, func() bool) {
			before := permitsTaken(t, database)
			return func(_ http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/access_tokens") && permitsTaken(t, database) > before {
					hold()
				}
			}, func() bool { return permitsTaken(t, database) == before }
		}},
		"the limit that GitHub answered to another read of it": {commits: 2, meets: func(t *testing.T, database *store.Store, hold func()) (http.HandlerFunc, func() bool) {
			var limited atomic.Bool
			held := make(chan struct{})
			return func(w http.ResponseWriter, r *http.Request) {
					switch {
					case !strings.HasSuffix(r.URL.Path, "/pulls"):
					case limited.Swap(true):
						<-held
					default:
						hold()
						close(held)
						w.Header().Set("X-RateLimit-Remaining", "0")
						w.Header().Set("Retry-After", "3600")
						w.WriteHeader(http.StatusForbidden)
						fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
					}
				}, func() (recorded bool) {
					if err := database.Pool.QueryRow(t.Context(), "select exists (select from github_rate_limits)").Scan(&recorded); err != nil {
						t.Fatalf("read the recorded limits: %v", err)
					}
					return recorded
				}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			bounded := storetest.WithConnectionWaits(t, database, connwait.DefaultBounds)
			standIn := testserver.NewReadThroughStandIn(t, parityRepo)
			github, meets := githubThatMeets(t, standIn.Upstream)
			standIn.Upstream = github
			handler, _, served := standIn.Process(t, bounded)
			issue := testserver.IssueInRepository(t, handler, "KEPT", parityRepo, "Records of a refused read").Key
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", parityBeforeMergeCheck)
			latencyResults(t, handler, issue, "k1", row.commits)
			testserver.AwaitBackgroundWrites(t, served)
			testserver.ForgetCommitPullReads(t, served)
			standIn.Fake.Answers(apitest.OpenPullAt(97, issue))

			held := make(chan func(), 1)
			meet, kept := row.meets(t, database, sync.OnceFunc(func() { held <- storetest.HoldConnections(t, bounded.Pool, 0) }))
			meets.Store(&meet)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice"))
			release := testwait.Receive(t, "the connections that GitHub's answer found held", held)
			requireDatabaseBusy(t)("the read while every connection is held", response)
			if kept() {
				t.Error("the record was made while every connection was held")
			}
			release()
			testwait.Eventually(t, "the record of the refused read", kept)
		})
	}
}

func githubThatMeets(t *testing.T, upstream string) (string, *atomic.Pointer[http.HandlerFunc]) {
	t.Helper()
	target, err := url.Parse(upstream)
	if err != nil {
		t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	forward.Transport = &http.Transport{DisableKeepAlives: true}
	meets := new(atomic.Pointer[http.HandlerFunc])
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		answer := &answerBegun{ResponseWriter: w}
		if meet := meets.Load(); meet != nil {
			(*meet)(answer, r)
		}
		switch {
		case answer.begun:
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Format(time.RFC3339))
		default:
			forward.ServeHTTP(w, r)
		}
	}}), meets
}

type answerBegun struct {
	http.ResponseWriter
	begun bool
}

func (a *answerBegun) WriteHeader(status int) {
	a.begun = true
	a.ResponseWriter.WriteHeader(status)
}
