package envoystore_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/workloadsession"
	"github.com/sjawhar/envoy/internal/workloadsession/envoystore"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/testpool"
)

const (
	owner      = "system:serviceaccount:watch:watch"
	issuer     = "https://actors.example"
	account    = "atespace"
	person     = "ada"
	podUID     = "0f7c1c0e-1111-4222-8333-444455556666"
	actorUID   = "actor-1"
	thumbprint = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	otherOwner = "system:serviceaccount:watch:other"
)

var sessions atomic.Int64

func fixture(t *testing.T) (*workloadsession.Store, ends.Store) {
	t.Helper()
	dsn := storetest.URL(t)
	parsed, err := url.Parse(dsn)
	require.NoError(t, err)
	pool, err := testpool.NewPool(t.Context(), dsn)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	schema := parsed.Query().Get("search_path")
	return envoystore.New(pool, schema), ends.Store{Pool: pool, Schema: schema}
}

func session() string { return fmt.Sprintf("ses_fence_%d_%d", time.Now().UnixNano(), sessions.Add(1)) }

func assignment(session, runtime string, generation int64) workloadsession.Assignment {
	next := workloadsession.Assignment{Session: session, Principal: workloadsession.PersonPrefix + person, Runtime: runtime,
		Issuer: issuer, Account: account, WorkloadUID: actorUID, Thumbprint: thumbprint, Generation: generation}
	if runtime == workloadsession.RuntimePod {
		next.WorkloadUID, next.Thumbprint = podUID, ""
	}
	return next
}

func claim(stored workloadsession.Assignment) workloadsession.Claim {
	if stored.Runtime == workloadsession.RuntimePod || stored.Version == 0 {
		return workloadsession.Claim{Session: stored.Session, PersonPod: true, SandboxUID: podUID, Person: person}
	}
	return workloadsession.Claim{Session: stored.Session, Record: stored.Record()}
}

func finishCuts(t *testing.T, cuts ends.Store) {
	t.Helper()
	rows, err := cuts.Open(t.Context())
	require.NoError(t, err)
	var numbers []int64
	for _, row := range rows {
		numbers = append(numbers, row.Number)
	}
	require.NoError(t, cuts.Finish(t.Context(), numbers))
}

func TestNoCheckAdmitsTheNewSessionWhileTheOldOnesLastAdmittedCheckStands(t *testing.T) {
	t.Parallel()
	const check = 150 * time.Millisecond
	envoy, cuts := fixture(t)
	envoy.Hold = 2 * check
	dispatch := &workloadsession.Store{DB: envoy.DB, Table: envoy.Table, Hold: 2 * check}
	unfenced := &workloadsession.Store{DB: envoy.DB, Table: envoy.Table}
	overlap := func(t *testing.T, store *workloadsession.Store, from, to string) string {
		t.Helper()
		ctx := t.Context()
		old := workloadsession.Assignment{Session: session()}
		if from == workloadsession.RuntimeActor {
			registered, _, err := store.Register(ctx, owner, assignment(old.Session, from, 1))
			require.NoError(t, err)
			old = registered
			testwait.Until(t, "the old assignment in force", func() (error, bool) {
				finishCuts(t, cuts)
				_, err := store.Holds(ctx, store.DB, claim(old), false)
				return err, err == nil
			})
		}
		_, err := store.Holds(ctx, store.DB, claim(old), false)
		require.NoError(t, err)
		oldStands := time.Now().Add(check)
		moved, _, err := store.Register(ctx, owner, assignment(old.Session, to, 2))
		require.NoError(t, err)
		_, err = store.Holds(ctx, store.DB, claim(old), false)
		require.Error(t, err, "the old session is admitted after the move's commit")
		for {
			asked := time.Now()
			_, err := store.Holds(ctx, store.DB, claim(moved), false)
			if err == nil {
				if asked.Before(oldStands) {
					return fmt.Sprintf("the new session was admitted by a check asked %s before the old session's last admitted check ran out", oldStands.Sub(asked))
				}
				return ""
			}
			require.ErrorIs(t, err, ciphertoken.ErrAssignmentFencing)
			finishCuts(t, cuts)
			select {
			case <-ctx.Done():
				t.Fatal("the new session was never admitted")
			case <-time.After(check / 10):
			}
		}
	}
	for _, move := range []struct{ from, to string }{{workloadsession.RuntimePod, workloadsession.RuntimeActor}, {workloadsession.RuntimeActor, workloadsession.RuntimePod}} {
		for name, store := range map[string]*workloadsession.Store{"Envoy": envoy, "Dispatch": dispatch} {
			t.Run(name+" "+move.from+" to "+move.to, func(t *testing.T) {
				t.Parallel()
				require.Empty(t, overlap(t, store, move.from, move.to))
			})
		}
		t.Run("control: a store with no hold "+move.from+" to "+move.to, func(t *testing.T) {
			t.Parallel()
			require.NotEmpty(t, overlap(t, unfenced, move.from, move.to))
		})
	}
}

func TestEnvoyAdmitsAMovedSessionOnlyOnceTheOldAssignmentsCutIsFinished(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, cuts := fixture(t)
	store.Hold = 0
	name := session()
	moved, applied, err := store.Register(ctx, owner, assignment(name, workloadsession.RuntimeActor, 1))
	require.NoError(t, err)
	require.True(t, applied)
	rows, err := cuts.Open(ctx)
	require.NoError(t, err)
	var records []string
	for _, row := range rows {
		if row.Kind == ends.KindAssignment && strings.HasPrefix(row.Record, name+"/") {
			records = append(records, row.Record)
		}
	}
	require.Equal(t, []string{workloadsession.RecordOf(name, 0)}, records)
	_, err = store.Holds(ctx, store.DB, claim(moved), false)
	require.ErrorIs(t, err, ciphertoken.ErrAssignmentFencing)
	finishCuts(t, cuts)
	record, err := store.Holds(ctx, store.DB, claim(moved), false)
	require.NoError(t, err)
	require.Equal(t, moved.Record(), record)
}

func TestTheOrderOfWritesOfOneSession(t *testing.T) {
	t.Parallel()
	store, _ := fixture(t)
	store.Hold = 0
	type write struct {
		next    func(session string) workloadsession.Assignment
		applied bool
		err     error
	}
	actor := func(generation int64) func(string) workloadsession.Assignment {
		return func(session string) workloadsession.Assignment {
			return assignment(session, workloadsession.RuntimeActor, generation)
		}
	}
	pod := func(generation int64) func(string) workloadsession.Assignment {
		return func(session string) workloadsession.Assignment {
			return assignment(session, workloadsession.RuntimePod, generation)
		}
	}
	otherAccount := func(session string) workloadsession.Assignment {
		next := assignment(session, workloadsession.RuntimeActor, 9)
		next.Account = "another"
		return next
	}
	for _, row := range []struct {
		name    string
		writes  []write
		release bool
		late    write
		version int64
	}{
		{"a lower generation changes nothing", []write{{actor(2), true, nil}}, false, write{pod(1), false, nil}, 1},
		{"the same generation and members change nothing", []write{{actor(2), true, nil}}, false, write{actor(2), false, nil}, 1},
		{"the same generation with other members is refused", []write{{actor(2), true, nil}}, false, write{pod(2), false, workloadsession.ErrGenerationReused}, 1},
		{"a higher generation with other members is a move", []write{{actor(2), true, nil}}, false, write{pod(3), true, nil}, 2},
		{"a higher generation with the same members is no move", []write{{actor(2), true, nil}}, false, write{actor(3), true, nil}, 1},
		{"another account is refused", []write{{actor(2), true, nil}}, false, write{otherAccount, false, workloadsession.ErrHeldByAnotherAccount}, 1},
		{"a write of the released generation leaves the session released", []write{{actor(2), true, nil}}, true, write{actor(2), false, nil}, 2},
		{"a higher generation over a released row is a move", []write{{actor(2), true, nil}}, true, write{actor(3), true, nil}, 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			name := session()
			for _, w := range row.writes {
				_, applied, err := store.Register(ctx, owner, w.next(name))
				require.NoError(t, err)
				require.Equal(t, w.applied, applied)
			}
			if row.release {
				released, err := store.Release(ctx, owner, func(workloadsession.Assignment) bool { return true }, []string{name})
				require.NoError(t, err)
				require.Equal(t, 1, released)
			}
			_, applied, err := store.Register(ctx, owner, row.late.next(name))
			if row.late.err != nil {
				require.ErrorIs(t, err, row.late.err)
			} else {
				require.NoError(t, err)
				require.Equal(t, row.late.applied, applied)
			}
			stored, found, err := store.Read(ctx, store.DB, name, false)
			require.NoError(t, err)
			require.True(t, found)
			require.Equal(t, row.version, stored.Version)
			if row.release && !row.late.applied {
				_, err := store.Holds(ctx, store.DB, workloadsession.Claim{Session: name, Record: stored.Record()}, false)
				require.ErrorIs(t, err, ciphertoken.ErrAssignmentMissing)
			}
		})
	}
}

func TestEachRefusalOfACheckAgainstTheRecord(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, cuts := fixture(t)
	store.Hold = 0
	held := func(t *testing.T, runtime string) workloadsession.Assignment {
		t.Helper()
		stored, _, err := store.Register(ctx, owner, assignment(session(), runtime, 1))
		require.NoError(t, err)
		finishCuts(t, cuts)
		return stored
	}
	for _, row := range []struct {
		name  string
		claim func(t *testing.T) workloadsession.Claim
		want  error
	}{
		{"a workload session with no row", func(*testing.T) workloadsession.Claim {
			name := session()
			return workloadsession.Claim{Session: name, Record: workloadsession.RecordOf(name, 1)}
		}, ciphertoken.ErrAssignmentMissing},
		{"a released row", func(t *testing.T) workloadsession.Claim {
			stored := held(t, workloadsession.RuntimeActor)
			_, err := store.Release(ctx, owner, func(workloadsession.Assignment) bool { return true }, []string{stored.Session})
			require.NoError(t, err)
			return claim(stored)
		}, ciphertoken.ErrAssignmentMissing},
		{"an earlier version", func(t *testing.T) workloadsession.Claim {
			stored := held(t, workloadsession.RuntimeActor)
			return workloadsession.Claim{Session: stored.Session, Record: workloadsession.RecordOf(stored.Session, stored.Version-1)}
		}, ciphertoken.ErrAssignmentMismatch},
		{"another session's record", func(t *testing.T) workloadsession.Claim {
			stored := held(t, workloadsession.RuntimeActor)
			return workloadsession.Claim{Session: stored.Session, Record: workloadsession.RecordOf(session(), stored.Version)}
		}, ciphertoken.ErrAssignmentMismatch},
		{"a pod's token of an actor's session", func(t *testing.T) workloadsession.Claim {
			return workloadsession.Claim{Session: held(t, workloadsession.RuntimeActor).Session, PersonPod: true, SandboxUID: podUID, Person: person}
		}, ciphertoken.ErrAssignmentMismatch},
		{"a pod's token of another Sandbox", func(t *testing.T) workloadsession.Claim {
			return workloadsession.Claim{Session: held(t, workloadsession.RuntimePod).Session, PersonPod: true, SandboxUID: actorUID, Person: person}
		}, ciphertoken.ErrAssignmentMismatch},
		{"a pod's token of another person", func(t *testing.T) workloadsession.Claim {
			return workloadsession.Claim{Session: held(t, workloadsession.RuntimePod).Session, PersonPod: true, SandboxUID: podUID, Person: "bob"}
		}, ciphertoken.ErrAssignmentMismatch},
		{"a box's token of a pod's session", func(t *testing.T) workloadsession.Claim {
			return workloadsession.Claim{Session: held(t, workloadsession.RuntimePod).Session, Person: person}
		}, ciphertoken.ErrAssignmentMismatch},
		{"an assignment whose old cut is open", func(*testing.T) workloadsession.Claim {
			stored, _, err := store.Register(ctx, owner, assignment(session(), workloadsession.RuntimeActor, 1))
			require.NoError(t, err)
			return claim(stored)
		}, ciphertoken.ErrAssignmentFencing},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := store.Holds(ctx, store.DB, row.claim(t), false)
			require.ErrorIs(t, err, row.want)
		})
	}
	t.Run("a broker token's session that no row names stands as version 0", func(t *testing.T) {
		name := session()
		record, err := store.Holds(ctx, store.DB, workloadsession.Claim{Session: name, PersonPod: true, SandboxUID: podUID, Person: person}, false)
		require.NoError(t, err)
		require.Equal(t, workloadsession.RecordOf(name, 0), record)
	})
	t.Run("a read that fails", func(t *testing.T) {
		broken := &workloadsession.Store{DB: store.DB, Table: `"no_such_table"`}
		_, err := broken.Holds(ctx, broken.DB, workloadsession.Claim{Session: session(), PersonPod: true, SandboxUID: podUID, Person: person}, false)
		require.ErrorIs(t, err, ciphertoken.ErrAssignmentsUnread)
	})
}

func TestAWorkloadSignsInByItsOwnTokenFromTheRecord(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const audience = "https://envoy.example"
	iss := oidctest.New(t)
	key := oidctest.NewES256Key(t, "actors-key")
	iss.Publish(key)
	values := map[string]string{
		"ISSUERS":  "actors=" + iss.URL() + "=" + audience + "=/actor.example/space=/actor.example/uid",
		"ACCOUNTS": "oidc:actors:team-a=person:" + person + "=" + owner + " oidc:actors:team-b=project:EXAMPLE=" + owner,
	}
	config, err := workloadsession.LoadConfig(func(name string) string { return values[name] }, workloadsession.Settings{
		Issuers: "ISSUERS", Accounts: "ACCOUNTS", Owner: workloadsession.KubernetesOwner, OwnerForm: workloadsession.KubernetesOwnerForm,
	})
	require.NoError(t, err)
	store, cuts := fixture(t)
	store.Hold = 0
	sessions := workloadsession.New(config, store, testwait.BoundArm(t), nil)
	mint := func(space, uid, aud string) string {
		claims := iss.Claims("actor/"+space+"/one", aud)
		claims["actor.example"] = map[string]any{"space": space, "uid": uid}
		return iss.Mint(t, key, claims)
	}
	register := func(space, principal string) workloadsession.Assignment {
		next := assignment(session(), workloadsession.RuntimeActor, 1)
		next.Issuer, next.Account, next.Principal = iss.URL(), space, principal
		stored, _, err := store.Register(ctx, owner, next)
		require.NoError(t, err)
		return stored
	}
	personal := register("team-a", workloadsession.PersonPrefix+person)
	project := register("team-b", "project:EXAMPLE")
	finishCuts(t, cuts)
	fenced := register("team-a", workloadsession.PersonPrefix+person)
	require.True(t, sessions.Takes(mint("team-a", actorUID, audience)))
	require.False(t, sessions.Takes("an-opaque-broker-token"))
	for _, row := range []struct {
		name    string
		token   string
		session string
		want    error
	}{
		{"a person's actor", mint("team-a", actorUID, audience), personal.Session, nil},
		{"a project's actor", mint("team-b", actorUID, audience), project.Session, nil},
		{"a token for another audience", mint("team-a", actorUID, "https://elsewhere.example"), personal.Session, ciphertoken.ErrWorkloadToken},
		{"an account no entry lists", mint("team-c", actorUID, audience), personal.Session, ciphertoken.ErrWorkloadAccount},
		{"no session named", mint("team-a", actorUID, audience), "", ciphertoken.ErrWorkloadSession},
		{"a session with no assignment", mint("team-a", actorUID, audience), session(), ciphertoken.ErrAssignmentMissing},
		{"another workload", mint("team-a", "actor-2", audience), personal.Session, ciphertoken.ErrAssignmentMismatch},
		{"another account's session", mint("team-b", actorUID, audience), personal.Session, ciphertoken.ErrAssignmentMismatch},
		{"an assignment not yet in force", mint("team-a", actorUID, audience), fenced.Session, ciphertoken.ErrAssignmentFencing},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer, err := sessions.Introspect(ctx, row.token, row.session)
			if row.want != nil {
				require.ErrorIs(t, err, row.want)
				return
			}
			require.NoError(t, err)
			require.True(t, answer.Active)
			require.Equal(t, thumbprint, answer.Thumbprint)
			require.NotNil(t, answer.Workload)
			record, err := sessions.Admits(ctx, answer)
			require.NoError(t, err)
			require.Equal(t, answer.Workload.Record, record)
			stated, err := native.DecodeTokenAnswer(answer.Authority)
			require.NoError(t, err)
			_, err = stated.ContextID(row.session)
			require.NoError(t, err)
			if row.session == personal.Session {
				require.Equal(t, person, answer.Person)
				require.True(t, answer.PersonPod, "a person's actor is marked as the person's pod is")
				pod, err := oauthwire.Authority(oauthwire.Claims{Person: person, ProjectScope: oauthwire.ProjectScopePerson, PersonPod: true}, nil)
				require.NoError(t, err)
				require.Equal(t, string(pod), string(answer.Authority))
			} else {
				require.Equal(t, []string{"EXAMPLE"}, answer.Projects)
				require.Empty(t, answer.Person)
				require.False(t, answer.PersonPod)
				require.Equal(t, []string{"EXAMPLE"}, stated.Projects)
				require.Equal(t, project.Principal, stated.OnBehalfOf)
			}
		})
	}
}

func registrationRoutes(t *testing.T) (*workloadsession.Store, func(on *workloadsession.Store, caller string) *workloadsession.Routes) {
	t.Helper()
	store, _ := fixture(t)
	values := map[string]string{
		"ISSUERS": "actors=" + issuer + "=https://envoy.example=/actor.example/space=/actor.example/uid",
		"ACCOUNTS": "oidc:actors:" + account + "=" + workloadsession.PersonPrefix + person + "=" + owner +
			" oidc:actors:team-b=" + workloadsession.ProjectPrefix + "EXAMPLE=" + otherOwner,
	}
	config, err := workloadsession.LoadConfig(func(name string) string { return values[name] }, workloadsession.Settings{
		Issuers: "ISSUERS", Accounts: "ACCOUNTS", Owner: workloadsession.KubernetesOwner, OwnerForm: workloadsession.KubernetesOwnerForm,
	})
	require.NoError(t, err)
	return store, func(on *workloadsession.Store, caller string) *workloadsession.Routes {
		return &workloadsession.Routes{Config: config, Store: on, Caller: func(http.ResponseWriter, *http.Request) (string, bool) { return caller, true },
			TiedElsewhere: func(_ context.Context, session string, account workloadsession.Account) (bool, error) {
				if session == tiesUnread {
					return false, errors.New("the record of the sessions' ties cannot be read")
				}
				tie, tied := ties[session]
				return tied && tie != account.Principal, nil
			}}
	}
}

// The sessions the registration routes' record of ties (Routes.TiedElsewhere) names: one of
// another person, one of the person of the account that the routes' owner owns, and a name whose
// tie cannot be read.
const (
	tiedToBob    = "ses_tied_to_bob"
	tiedToPerson = "ses_tied_to_the_person"
	tiesUnread   = "ses_ties_unread"
)

var ties = map[string]string{tiedToBob: workloadsession.PersonPrefix + "bob", tiedToPerson: workloadsession.PersonPrefix + person}

func send(t *testing.T, handler http.HandlerFunc, method string, body any) (*httptest.ResponseRecorder, string) {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	recorder := httptest.NewRecorder()
	handler(recorder, httptest.NewRequest(method, "/", bytes.NewReader(raw)))
	var answer struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(recorder.Body.Bytes(), &answer)
	return recorder, answer.Code
}

func TestEachRefusalOfARegistration(t *testing.T) {
	t.Parallel()
	store, routes := registrationRoutes(t)
	broken := &workloadsession.Store{DB: store.DB, Table: `"no_such_table"`}
	registration := func(name string, change func(map[string]any)) map[string]any {
		body := map[string]any{"session": name, "principal": workloadsession.PersonPrefix + person, "runtime": workloadsession.RuntimeActor,
			"issuer": issuer, "account": account, "workload_uid": actorUID, "thumbprint": thumbprint, "generation": 1}
		if change != nil {
			change(body)
		}
		return body
	}
	projectPod := func(body map[string]any) {
		body["account"], body["principal"], body["runtime"], body["workload_uid"], body["thumbprint"] = "team-b", workloadsession.ProjectPrefix+"EXAMPLE", workloadsession.RuntimePod, podUID, ""
	}
	for _, row := range []struct {
		name       string
		caller     string
		on         *workloadsession.Store
		method     string
		registered bool
		change     func(map[string]any)
		status     int
		code       string
	}{
		{"a GET", owner, store, http.MethodGet, false, nil, http.StatusMethodNotAllowed, "INVALID_REQUEST"},
		{"an unknown member", owner, store, http.MethodPost, false, func(b map[string]any) { b["extra"] = 1 }, http.StatusBadRequest, "INVALID_REQUEST"},
		{"a session name with white space", owner, store, http.MethodPost, false, func(b map[string]any) { b["session"] = "ses one" }, http.StatusBadRequest, "SESSION_INVALID"},
		{"a runtime of neither form", owner, store, http.MethodPost, false, func(b map[string]any) { b["runtime"] = "box" }, http.StatusBadRequest, "RUNTIME_INVALID"},
		{"no workload", owner, store, http.MethodPost, false, func(b map[string]any) { b["workload_uid"] = "" }, http.StatusBadRequest, "WORKLOAD_UID_INVALID"},
		{"a thumbprint of another shape", owner, store, http.MethodPost, false, func(b map[string]any) { b["thumbprint"] = "short" }, http.StatusBadRequest, "THUMBPRINT_INVALID"},
		{"an actor with no thumbprint", owner, store, http.MethodPost, false, func(b map[string]any) { b["thumbprint"] = "" }, http.StatusBadRequest, "THUMBPRINT_REQUIRED"},
		{"a negative generation", owner, store, http.MethodPost, false, func(b map[string]any) { b["generation"] = -1 }, http.StatusBadRequest, "GENERATION_INVALID"},
		{"no generation", owner, store, http.MethodPost, false, func(b map[string]any) { delete(b, "generation") }, http.StatusBadRequest, "GENERATION_INVALID"},
		{"an unlisted issuer", owner, store, http.MethodPost, false, func(b map[string]any) { b["issuer"] = "https://elsewhere.example" }, http.StatusForbidden, "ISSUER_NOT_LISTED"},
		{"an unlisted account", owner, store, http.MethodPost, false, func(b map[string]any) { b["account"] = "team-c" }, http.StatusForbidden, "ACCOUNT_NOT_LISTED"},
		{"a caller that does not own the account", otherOwner, store, http.MethodPost, false, nil, http.StatusForbidden, "OWNER_NOT_LISTED"},
		{"another principal", owner, store, http.MethodPost, false, func(b map[string]any) { b["principal"] = workloadsession.PersonPrefix + "bob" }, http.StatusForbidden, "PRINCIPAL_NOT_LISTED"},
		{"a pod under a project's account", otherOwner, store, http.MethodPost, false, projectPod, http.StatusBadRequest, "RUNTIME_INVALID"},
		{"a Legion daemon's session", owner, store, http.MethodPost, false, func(b map[string]any) {
			b["session"] = oauthwire.LegionDaemonSessionPrefix + "EXAMPLE"
		}, http.StatusBadRequest, "SESSION_RESERVED"},
		{"a Legion daemon's session for a pod", owner, store, http.MethodPost, false, func(b map[string]any) {
			b["session"], b["runtime"], b["workload_uid"], b["thumbprint"] = oauthwire.LegionDaemonSessionPrefix+"EXAMPLE", workloadsession.RuntimePod, podUID, ""
		}, http.StatusBadRequest, "SESSION_RESERVED"},
		{"a person's pod's name", owner, store, http.MethodPost, false, func(b map[string]any) {
			b["session"] = oauthwire.PersonPodSessionPrefix + podUID
		}, http.StatusBadRequest, "SESSION_RESERVED"},
		{"a person's pod's name for the pod it names", owner, store, http.MethodPost, false, func(b map[string]any) {
			b["session"], b["runtime"], b["workload_uid"], b["thumbprint"] = oauthwire.PersonPodSessionPrefix+podUID, workloadsession.RuntimePod, podUID, ""
		}, http.StatusBadRequest, "SESSION_RESERVED"},
		{"a session the service's record ties to another person", owner, store, http.MethodPost, false, func(b map[string]any) {
			b["session"] = tiedToBob
		}, http.StatusConflict, "SESSION_OF_ANOTHER_OWNER"},
		{"a session the service's record ties to the person, under a project's account", otherOwner, store, http.MethodPost, false, func(b map[string]any) {
			b["session"], b["account"], b["principal"] = tiedToPerson, "team-b", workloadsession.ProjectPrefix+"EXAMPLE"
		}, http.StatusConflict, "SESSION_OF_ANOTHER_OWNER"},
		{"a record of the sessions' ties that cannot be read", owner, store, http.MethodPost, false, func(b map[string]any) {
			b["session"] = tiesUnread
		}, http.StatusServiceUnavailable, "ASSIGNMENTS_UNAVAILABLE"},
		{"a session another account holds", otherOwner, store, http.MethodPost, true, func(b map[string]any) {
			b["account"], b["principal"] = "team-b", workloadsession.ProjectPrefix+"EXAMPLE"
		}, http.StatusConflict, "SESSION_HELD_BY_ANOTHER_ACCOUNT"},
		{"the stored generation with other members", owner, store, http.MethodPost, true, func(b map[string]any) { b["workload_uid"] = "actor-2" }, http.StatusConflict, "GENERATION_REUSED"},
		{"a store that fails", owner, broken, http.MethodPost, false, nil, http.StatusServiceUnavailable, "ASSIGNMENTS_UNAVAILABLE"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			name := session()
			if row.registered {
				first, _ := send(t, routes(store, owner).Register, http.MethodPost, registration(name, nil))
				require.Equal(t, http.StatusOK, first.Code, first.Body.String())
			}
			answer, code := send(t, routes(row.on, row.caller).Register, row.method, registration(name, row.change))
			require.Equal(t, row.status, answer.Code, answer.Body.String())
			require.Equal(t, row.code, code)
			if row.status == http.StatusServiceUnavailable {
				require.Equal(t, "1", answer.Header().Get("Retry-After"))
			}
			if !row.registered {
				_, found, err := store.Read(t.Context(), store.DB, name, false)
				require.NoError(t, err)
				require.False(t, found, "a refused registration wrote its session")
			}
		})
	}
}

func TestARegistrationTakesASessionOfTheAccountsOwnPrincipal(t *testing.T) {
	t.Parallel()
	store, routes := registrationRoutes(t)
	answer, code := send(t, routes(store, owner).Register, http.MethodPost, map[string]any{"session": tiedToPerson, "principal": workloadsession.PersonPrefix + person,
		"runtime": workloadsession.RuntimeActor, "issuer": issuer, "account": account, "workload_uid": actorUID, "thumbprint": thumbprint, "generation": 1})
	require.Equal(t, http.StatusOK, answer.Code, answer.Body.String())
	require.Empty(t, code)
	_, found, err := store.Read(t.Context(), store.DB, tiedToPerson, false)
	require.NoError(t, err)
	require.True(t, found, "the registration of a session of the account's own person wrote nothing")
}

func TestEachRefusalOfARelease(t *testing.T) {
	t.Parallel()
	store, routes := registrationRoutes(t)
	held := session()
	registered, _ := send(t, routes(store, owner).Register, http.MethodPost, map[string]any{"session": held, "principal": workloadsession.PersonPrefix + person,
		"runtime": workloadsession.RuntimeActor, "issuer": issuer, "account": account, "workload_uid": actorUID, "thumbprint": thumbprint, "generation": 1})
	require.Equal(t, http.StatusOK, registered.Code, registered.Body.String())
	for _, row := range []struct {
		name     string
		caller   string
		on       *workloadsession.Store
		method   string
		sessions []string
		status   int
		code     string
	}{
		{"a GET", owner, store, http.MethodGet, []string{held}, http.StatusMethodNotAllowed, "INVALID_REQUEST"},
		{"no session", owner, store, http.MethodPost, []string{}, http.StatusBadRequest, "SESSIONS_INVALID"},
		{"more sessions than one release takes", owner, store, http.MethodPost, make([]string, workloadsession.MaxReleaseSessions+1), http.StatusBadRequest, "SESSIONS_INVALID"},
		{"a store that fails", owner, &workloadsession.Store{DB: store.DB, Table: `"no_such_table"`}, http.MethodPost, []string{held}, http.StatusServiceUnavailable, "ASSIGNMENTS_UNAVAILABLE"},
		{"a caller that owns no account of the session", otherOwner, store, http.MethodPost, []string{held}, http.StatusOK, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer, code := send(t, routes(row.on, row.caller).Release, row.method, map[string]any{"sessions": row.sessions})
			require.Equal(t, row.status, answer.Code, answer.Body.String())
			require.Equal(t, row.code, code)
			stored, found, err := store.Read(t.Context(), store.DB, held, false)
			require.NoError(t, err)
			require.True(t, found)
			require.False(t, stored.Released, "a refused release released the session")
		})
	}
}
