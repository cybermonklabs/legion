//go:build testhooks

package access_test

import (
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAPausedPersonalTokenMintRechecksExpiry(t *testing.T) {
	checkPausedPersonalTokenMintExpiry(t, false)
}

func TestAPausedPersonalTokenMintAnswersExpiryBeforeAHold(t *testing.T) {
	checkPausedPersonalTokenMintExpiry(t, true)
}

func checkPausedPersonalTokenMintExpiry(t *testing.T, holdPerson bool) {
	t.Helper()
	testserver.RequireHoldDatabase(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Standing: testserver.HoldStandingAnswers{}})
	const person = "alice"
	token := testserver.PersonalTokenOwnedBy(t, database, person, model.ScopePerson, model.ScopeApprove)
	if _, err := database.Pool.Exec(t.Context(), `insert into people (email) values ($1) on conflict do nothing`, person); err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	lock, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	if _, err := lock.Exec(ctx, `select email from people where email = $1 for update`, person); err != nil {
		t.Fatal(err)
	}
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answers <- apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "paused mint"}, token)
	}()
	blocker := int32(store.BackendPID(lock))
	early := testwait.Until(t, "personal mint to wait behind its person's lock", func() (*httptest.ResponseRecorder, bool) {
		select {
		case w := <-answers:
			return w, true
		default:
		}
		var waiting bool
		if err := database.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where datname = current_database() and $1 = any(pg_blocking_pids(pid)))`, blocker).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return nil, waiting
	})
	if early != nil {
		t.Fatalf("mint returned before waiting on the person row: %d %s", early.Code, early.Body)
	}
	if holdPerson {
		if _, err := lock.Exec(ctx, `update people
			set held_since = clock_timestamp(), signed_in_at = clock_timestamp() - interval '1 hour'
			where email = $1`, person); err != nil {
			t.Fatal(err)
		}
	}
	hash := sha256.Sum256([]byte(token))
	var expiry time.Time
	if err := lock.QueryRow(ctx, `update agent_tokens set expires_at = clock_timestamp() + interval '1 second'
		where token_hash = $1 returning expires_at`, hash[:]).Scan(&expiry); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "database clock to pass the credential's expiry", func() (time.Time, bool) {
		var now time.Time
		if err := lock.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
			t.Fatal(err)
		}
		return now, !now.Before(expiry)
	})
	if err := lock.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "mint after expiry", answers); got.Code != 401 || apitest.GateRefusalOf(got).Code != "TOKEN_EXPIRED" {
		t.Fatalf("mint admitted before expiry (hold set while waiting: %t): %d %s, want 401 TOKEN_EXPIRED", holdPerson, got.Code, got.Body)
	}
	var stored int
	if err := database.Pool.QueryRow(ctx, `select count(*) from agent_tokens where owner = $1 and name = 'paused mint'`, person).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("paused mint stored %d tokens (%v), want none", stored, err)
	}
}

func TestLockedPersonalMintRechecksMembershipGrace(t *testing.T) {
	t.Parallel()
	checkLockedCredentialWriteGrace(t, "personal mint")
}

func TestLockedPersonalScopeWideningRechecksMembershipGrace(t *testing.T) {
	t.Parallel()
	checkLockedCredentialWriteGrace(t, "scope widening")
}

func TestLockedBrokerDecisionRechecksMembershipGrace(t *testing.T) {
	t.Parallel()
	checkLockedCredentialWriteGrace(t, "broker approve", "broker deny")
}

func checkLockedCredentialWriteGrace(t *testing.T, operations ...string) {
	t.Helper()
	for _, operation := range operations {
		t.Run(operation, func(t *testing.T) {
			for _, window := range []struct {
				name string
				age  time.Duration
				held bool
			}{
				{name: "before grace ends", age: 24*time.Hour - time.Minute},
				{name: "after grace ends", age: 24*time.Hour + time.Second, held: true},
			} {
				t.Run(window.name, func(t *testing.T) {
					ctx := testwait.Context(t)
					hold := testserver.NewGoogleHold(t)
					const person = "ada@" + testserver.HoldTestDomain
					hold.SignIn(person, "g-ada")
					hold.Google.FailToken(http.StatusServiceUnavailable, "")
					hold.ConfirmedAgo(person, 24*time.Hour-time.Minute)
					broker := apitest.NewFakeBrokerRig(t)
					broker.BodyByRoute["POST /v1/machine-logins/lookup"] = `{"record_id":"rec1","kind":"launcher_credential","state":"pending"}`
					stub := ciphertokentest.NewStubBroker(t)
					handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
						Store: hold.Database, Standing: hold.Membership,
						IdentityTestOptions: testserver.IdentityTestOptions{AgentSecretsURL: broker.Server.URL, BrokerTokens: apitest.StubBrokerTokens(t, stub)},
					})
					var request func() *httptest.ResponseRecorder
					var relay, scopeTarget string
					control := http.StatusCreated
					switch operation {
					case "personal mint":
						token := testserver.PersonalTokenOwnedBy(t, database, person, model.ScopePerson, model.ScopeApprove)
						request = func() *httptest.ResponseRecorder {
							return apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]string{"name": "grace probe"}, token)
						}
					case "scope widening":
						control = http.StatusOK
						presenting := testserver.PersonalTokenOwnedBy(t, database, person, model.ScopePerson, model.ScopeApprove)
						target := testserver.PersonalTokenOwnedBy(t, database, person, model.ScopePerson)
						hash := sha256.Sum256([]byte(target))
						var alreadyWidened bool
						if err := database.Pool.QueryRow(ctx, `select id, 'approve' = any(scopes)
							from agent_tokens where token_hash = $1`, hash[:]).Scan(&scopeTarget, &alreadyWidened); err != nil {
							t.Fatal(err)
						}
						if alreadyWidened {
							t.Fatal("the target token already has the approve scope")
						}
						request = func() *httptest.ResponseRecorder {
							body := map[string][]string{"scopes": {model.ScopePerson, model.ScopeApprove}}
							return apitest.AgentRequest(t, handler, http.MethodPatch, "/api/v1/me/agent-tokens/"+scopeTarget, body, presenting)
						}
					default:
						control = http.StatusOK
						action := operation[len("broker "):]
						path := "/v1/credential-requests/rec1/" + action
						relay = "POST " + path
						caller := testserver.NewBrokerCaller(t)
						const token = "a-live-approve-only-token"
						answer := apitest.ApproveOnlyAnswer(caller.Jkt)
						answer.Person = person
						stub.Says(token, answer)
						if got := serveHeldRequest(handler, caller.Presenting(t, http.MethodPost, "/api/v1/credential-requests/machine-lookup", token, map[string]string{"code": "ABCD-1234"})); got.Code != http.StatusOK {
							t.Fatalf("warm the broker's not-held answer: HTTP %d", got.Code)
						}
						request = func() *httptest.ResponseRecorder {
							return serveHeldRequest(handler, caller.Presenting(t, http.MethodPost, "/api"+path, token, map[string]string{"code": "ABCD-1234"}))
						}
					}
					asks := stub.Count()
					lock, err := database.Pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer lock.Rollback(ctx)
					if _, err := lock.Exec(ctx, `select email from people where email = $1 for update`, person); err != nil {
						t.Fatal(err)
					}
					answers := make(chan *httptest.ResponseRecorder, 1)
					go func() { answers <- request() }()
					apitest.WaitForDatabaseLocks(t, lock, 1)
					if relay != "" && stub.Count() <= asks {
						t.Fatal("broker decision did not refresh its live answer before the row lock")
					}
					refreshes, asks := hold.Google.Refreshes(), stub.Count()
					tag, err := lock.Exec(ctx, `update people set confirmed_at = clock_timestamp() - make_interval(secs => $2) where email = $1`, person, window.age.Seconds())
					if err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("set the row's confirmation age to %s: %v (%v)", window.age, err, tag)
					}
					if err := lock.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					got := testwait.Receive(t, "credential write after the people row unlocks", answers)
					if window.held {
						if got.Code != http.StatusUnauthorized || apitest.GateRefusalOf(got).Code != "MEMBERSHIP_HELD" {
							t.Errorf("admitted credential write after grace: HTTP %d (%s); want 401 MEMBERSHIP_HELD", got.Code, apitest.GateRefusalOf(got).Code)
						}
					} else if got.Code != control {
						t.Errorf("refused credential write before grace: HTTP %d (%s); want %d", got.Code, apitest.GateRefusalOf(got).Code, control)
					}
					if hold.Google.Refreshes() != refreshes || stub.Count() != asks {
						t.Error("the locked write fence called the issuer or re-introspected the broker token")
					}
					var writes int
					switch {
					case scopeTarget != "":
						if err := database.Pool.QueryRow(ctx, `select count(*) from agent_tokens
							where id = $1 and 'approve' = any(scopes)`, scopeTarget).Scan(&writes); err != nil {
							t.Fatal(err)
						}
					case relay == "":
						if err := database.Pool.QueryRow(ctx, `select count(*) from agent_tokens where owner = $1 and name = 'grace probe'`, person).Scan(&writes); err != nil {
							t.Fatal(err)
						}
					default:
						for _, call := range broker.RelaysSince(0) {
							if call.Route == relay {
								writes++
							}
						}
					}
					want := 1
					if window.held {
						want = 0
					}
					if writes != want || hold.RecordsAHold(person) {
						t.Errorf("credential writes or relays = %d; want %d and no recorded hold", writes, want)
					}
				})
			}
		})
	}
}
