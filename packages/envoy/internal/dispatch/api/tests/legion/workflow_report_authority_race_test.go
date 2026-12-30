//go:build testhooks

package legion_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTaskReportRechecksThePresentedCredentialAfterPullIdentityRead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		revoke bool
	}{
		{name: "live_credential"},
		{name: "revoked_credential", revoke: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const workerSession = "session-report-authority-worker"
			const otherSession = "session-report-authority-other"
			f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer", "merges": true})
			attempt := f.Take(t, "work", f.Team)
			binding := f.ConfirmAt(t, attempt, testserver.TourCaller{Token: workerSession}, apitest.TaskWorkflowHead)
			submission := report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{
				Summary: "Implemented the task", Body: "{}", Commit: apitest.TaskWorkflowHead,
				PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
			}}

			broker := ciphertest.NewRig(t)
			project := core.LegionProjectOfForTest(f.Issue.Key)
			brokerURL := broker.DelegationReplica(t, strings.Join([]string{
				ciphertest.ExchangeAccount + "=" + project + "=" + ciphertest.ExchangePerson + "=" + workerSession,
				ciphertest.OtherProjectAccount + "=" + project + "=" + ciphertest.ExchangePerson + "=" + otherSession,
			}, " "))
			worker := mintReportAuthorityWorker(t, broker, brokerURL, ciphertest.ExchangeAccount)
			other := mintReportAuthorityWorker(t, broker, brokerURL, ciphertest.OtherProjectAccount)
			verifierClock := clocktest.New(time.Now())
			var recheckArmed atomic.Bool
			var rechecks atomic.Int32
			brokerVerifier := apitest.StubBrokerTokens(t, f.BrokerTokens, func(options *ciphertoken.Options) {
				options.BrokerURL = brokerURL
				options.Account = ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", apitest.AccountTokenFile(t, broker.UIToken))
				options.Now = verifierClock.Now
				options.HTTP = &http.Client{Transport: apitest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
					if recheckArmed.Load() && r.URL.Path == ciphertoken.IntrospectPath {
						rechecks.Add(1)
						observer, cancel := context.WithTimeout(t.Context(), 2*time.Second)
						defer cancel()
						reportAuthorityBeforeXID(t, observer, f.Database, store.IssueOwner(f.Issue.Key))
					}
					return http.DefaultTransport.RoundTrip(r)
				})}
			})
			api.ServerDepsForTest(f.Served).BrokerTokens = brokerVerifier(f.Database)
			freshHandler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{BrokerTokens: brokerVerifier})

			pullPath := fmt.Sprintf("/repos/%s/pulls/%d", apitest.SettlementRepo, apitest.SettlementPull)
			f.Github.Mu.Lock()
			answerPull := f.Github.Answers[http.MethodGet+" "+pullPath]
			f.Github.Mu.Unlock()
			if answerPull == nil {
				t.Fatalf("no GitHub identity response for %s", pullPath)
			}
			pullStarted := make(chan struct{})
			pullAnswered := make(chan struct{})
			pullReleased := make(chan struct{})
			releasePull := sync.OnceFunc(func() { close(pullReleased) })
			defer releasePull()
			var pullReads atomic.Int32
			f.Github.Answer(http.MethodGet, pullPath, func(w http.ResponseWriter, r *http.Request) {
				if pullReads.Add(1) != 1 {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				close(pullStarted)
				select {
				case <-pullReleased:
					answerPull(w, r)
					close(pullAnswered)
				case <-r.Context().Done():
				}
			})

			wrongSession := f.Serve(f.ReportRequest(t, attempt, other, submission, uuid.NewString()))
			apitest.WantStatus(t, "the other proved session cannot submit the worker's report", wrongSession, http.StatusForbidden)
			apitest.RequireRefused(t, wrongSession, http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
			stale := submission
			stale.BindingID = uuid.NewString()
			wrongBinding := f.Serve(f.ReportRequest(t, attempt, worker, stale, uuid.NewString()))
			apitest.WantStatus(t, "the proved worker cannot submit under a stale launch binding", wrongBinding, http.StatusConflict)
			apitest.RequireRefused(t, wrongBinding, http.StatusConflict, "RUN_REPORT_CONFLICT")
			if calls := pullReads.Load(); calls != 0 {
				t.Fatalf("the wrong-session or stale-launch control made %d provider reads", calls)
			}

			before := f.Snapshot(t)
			beforeEvents := f.EventCount(t, f.Issue.Key, report.Event)
			key := uuid.NewString()
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			request := f.ReportRequest(t, attempt, worker, submission, key).WithContext(ctx)
			presented, ok := ciphertoken.Presented(request)
			if !ok || presented != worker.Token {
				t.Fatal("the held report did not present the minted worker credential")
			}
			response := make(chan *httptest.ResponseRecorder, 1)
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				response <- f.Serve(request)
			}()
			t.Cleanup(func() { testwait.Receive(t, "the held report handler to exit", finished) })
			select {
			case <-pullStarted:
			case early := <-response:
				t.Fatalf("the report returned before GitHub read the pull identity: %d %s", early.Code, early.Body.String())
			case <-ctx.Done():
				t.Fatalf("the report did not reach the GitHub pull identity read: %v", ctx.Err())
			}
			if err := pgx.BeginFunc(ctx, f.Database.Pool, func(tx pgx.Tx) error {
				owner := store.IssueOwner(f.Issue.Key)
				held, err := store.TryLockOwners(ctx, tx, owner)
				if err != nil {
					return err
				}
				if len(held) != 1 || held[0] != owner {
					return fmt.Errorf("could not acquire the owner lock for %s while GitHub held the response", f.Issue.Key)
				}
				return nil
			}); err != nil {
				t.Fatalf("check that the first report transaction released the issue lock: %v", err)
			}

			if tc.revoke {
				revokeReportAuthorityToken(t, ctx, brokerURL, broker.UIToken, presented)
			}
			freshRequest := worker.Broker.Presenting(t, http.MethodGet, "/api/v2/me", presented, nil).WithContext(ctx)
			fresh := httptest.NewRecorder()
			freshHandler.ServeHTTP(fresh, freshRequest)
			if tc.revoke {
				refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, fresh)
				if fresh.Code != http.StatusUnauthorized || refusal.Code != "BROKER_TOKEN_NOT_ACTIVE" {
					t.Fatalf("fresh request with the exact revoked worker credential: got %d %s, want 401 BROKER_TOKEN_NOT_ACTIVE", fresh.Code, fresh.Body.String())
				}
				cached, _, err := api.ServerDepsForTest(f.Served).BrokerTokens.LiveKeptUntil(ctx, freshRequest)
				if err != nil || cached.Session != workerSession {
					t.Fatalf("the report server's cached token must still name %s after revocation: session %q, err %v", workerSession, cached.Session, err)
				}
			} else {
				who := apitest.DecodeBody[apitest.WhoamiAnswer](t, apitest.WantStatus(t, "a fresh request with the live worker credential", fresh, http.StatusOK))
				if who.Session == nil || *who.Session != workerSession {
					t.Fatalf("the live credential proved session %+v, want %s", who.Session, workerSession)
				}
			}

			recheckArmed.Store(true)
			releasePull()
			select {
			case <-pullAnswered:
			case <-ctx.Done():
				t.Fatalf("GitHub did not answer with the fixture pull identity after release: %v", ctx.Err())
			}
			answer := testwait.Receive(t, "the report response after GitHub answered", response)
			if calls := rechecks.Load(); calls != 1 {
				t.Fatalf("the resumed report made %d fresh broker introspections, want one", calls)
			}
			if calls := pullReads.Load(); calls != 1 {
				t.Fatalf("GitHub received %d pull identity reads, want one", calls)
			}
			receipts := apitest.CountRows(t, f.Database, `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2::uuid`, f.Issue.Key, attempt)
			acceptances := apitest.CountRows(t, f.Database, `select count(*) from workflow_run_report_acceptances where request_key = $1`, key)
			newEvents := f.EventCount(t, f.Issue.Key, report.Event) - beforeEvents
			if tc.revoke {
				refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, answer)
				if answer.Code != http.StatusUnauthorized || refusal.Code != "BROKER_TOKEN_NOT_ACTIVE" {
					t.Errorf("in-flight report must refuse the revoked worker credential: got %d %s, want 401 BROKER_TOKEN_NOT_ACTIVE", answer.Code, answer.Body.String())
				}
				if receipts != 0 || acceptances != 0 || newEvents != 0 {
					t.Errorf("revoked report left %d receipts, %d keyed acceptances and %d acceptance events, want zero of each", receipts, acceptances, newEvents)
				}
				if after := f.Snapshot(t); !reflect.DeepEqual(before, after) {
					t.Errorf("revoked report changed the workflow: before %+v, after %+v", before, after)
				}
				return
			}

			receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "the live worker's report after the same GitHub read", answer, http.StatusOK))
			if receipt.ID == "" || receipt.Run != attempt || receipt.Session != workerSession || receipt.Status != report.Accepted {
				t.Fatalf("live worker receipt = %+v, want an accepted receipt for %s from %s", receipt, attempt, workerSession)
			}
			if receipts != 1 || acceptances != 1 || newEvents != 1 {
				t.Errorf("live report left %d receipts, %d keyed acceptances and %d acceptance events, want one of each", receipts, acceptances, newEvents)
			}
		})
	}
}

func reportAuthorityBeforeXID(t *testing.T, ctx context.Context, database *store.Store, owner store.Owner) {
	t.Helper()
	var holders, withXID int
	err := database.Pool.QueryRow(ctx, `
		select count(*), count(*) filter (where activity.backend_xid is not null)
		from pg_locks lock join pg_stat_activity activity using (pid)
		where activity.datname = current_database() and lock.locktype = 'advisory'
		  and lock.classid::bigint = $1
		  and lock.objid::bigint = (hashtext($2)::bigint & 4294967295::bigint)
		  and lock.objsubid = 2 and lock.granted
	`, store.OwnerLockNamespace, owner.LockKey()).Scan(&holders, &withXID)
	if err != nil || holders != 1 || withXID != 0 {
		t.Errorf("fresh report authority: issue owner has %d backend holders, %d with an assigned transaction ID before introspection; want one holder without an ID: %v",
			holders, withXID, err)
	}
}

func mintReportAuthorityWorker(t *testing.T, broker *ciphertest.Rig, brokerURL, account string) testserver.TourCaller {
	t.Helper()
	key := ciphertest.NewSigningKey(t)
	projected := broker.MintSubjectToken(t, account, uuid.NewString())
	answer := ciphertest.TokenForm(t, brokerURL, key, ciphertest.PodExchangeForm(projected, ""))
	if answer.Status != http.StatusOK || answer.AccessToken == "" {
		t.Fatalf("exchange the test worker's pod credential: HTTP %d, access token present = %t", answer.Status, answer.AccessToken != "")
	}
	caller := ciphertokentest.NewCallerWith(t, key)
	return testserver.TourCaller{Token: answer.AccessToken, Broker: &testserver.BrokerCaller{Caller: caller, Jkt: caller.JKT()}}
}

func revokeReportAuthorityToken(t *testing.T, ctx context.Context, brokerURL, accountToken, presented string) {
	t.Helper()
	form := url.Values{
		"client_id":       {oauthwire.ExchangeClientID},
		"token_type_hint": {"access_token"},
		"token":           {presented},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, brokerURL+"/v1/oauth/revoke", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("build the worker credential revocation request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+accountToken)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("revoke the exact presented worker credential: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("revoke the exact presented worker credential: got HTTP %d, want 200 after commit", response.StatusCode)
	}
	if _, err := io.Copy(io.Discard, response.Body); err != nil {
		t.Fatalf("read the credential revocation response: %v", err)
	}
}

func TestTaskReportKeepsItsWriterWhenTheBrokerStartsOrStopsNamingAMarkOwner(t *testing.T) {
	for _, change := range []string{"unchanged", "authority_appears", "authority_disappears"} {
		t.Run(change, func(t *testing.T) {
			const session = "session-report-mark-owner"
			f := newTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer", "merges": true})
			attempt := f.take(t, "work", f.team)
			worker := f.worker(t, session)
			binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
			before := liveNamedToken(worker.Broker.jkt)
			before.Projects, before.Session = []string{legionProjectOf(f.issue.Key)}, session
			after := before
			if change == "authority_appears" {
				after.Authority = issueClaimAuthority(t, after, "theorem-session")
			}
			if change == "authority_disappears" {
				before.Authority = issueClaimAuthority(t, before, "theorem-session")
			}
			f.brokerSays(worker.Token, before)
			var pullReads, rechecks atomic.Int32
			f.served.deps.BrokerTokens = stubBrokerTokens(t, f.brokerTokens, func(options *ciphertoken.Options) {
				options.HTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if pullReads.Load() != 0 && r.URL.Path == ciphertoken.IntrospectPath {
						rechecks.Add(1)
					}
					return http.DefaultTransport.RoundTrip(r)
				})}
			})(f.database)
			path := fmt.Sprintf("/repos/%s/pulls/%d", settlementRepo, settlementPull)
			f.github.mu.Lock()
			answerPull := f.github.answers[http.MethodGet+" "+path]
			f.github.mu.Unlock()
			if answerPull == nil {
				t.Fatalf("missing pull identity fixture for %s", path)
			}
			f.github.answer(http.MethodGet, path, func(w http.ResponseWriter, r *http.Request) {
				f.brokerSays(worker.Token, after)
				pullReads.Add(1)
				answerPull(w, r)
			})
			key := uuid.NewString()
			res := f.serve(f.reportRequest(t, attempt, worker, report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{
				Summary: "Run finished", Body: "{}", Commit: taskWorkflowHead,
				PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
			}}, key))
			if pulls, checks := pullReads.Load(), rechecks.Load(); pulls != 1 || checks != 1 {
				t.Fatalf("pull reads=%d, fresh introspections=%d, want one each; HTTP %d %s", pulls, checks, res.Code, res.Body)
			}
			receipts := countRows(t, f.database, `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2::uuid`, f.issue.Key, attempt)
			t.Logf("HTTP=%d pull_reads=%d fresh_introspections=%d receipts=%d", res.Code, pullReads.Load(), rechecks.Load(), receipts)
			if res.Code != http.StatusOK || receipts != 1 {
				t.Fatalf("work report with still-active credential: HTTP %d %s; receipts=%d, want HTTP 200 and one receipt", res.Code, res.Body, receipts)
			}
		})
	}
}
