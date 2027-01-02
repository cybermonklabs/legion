//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type openedAs struct{ role, project string }

// TestAWriteThatWaitsForItsTurnAsksAsItsCaller opens a transaction in each way that gives a write its turn, in a request on
// the request pool and in one beside it. On the request pool the transaction has the request role and the project that the
// caller's token writes to, from its opening on. Beside it, it has the tables' owner.
func TestAWriteThatWaitsForItsTurnAsksAsItsCaller(t *testing.T) {
	t.Parallel()
	var roles storetest.RequestRoles
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, func() *storetest.RequestRoles { return &roles }, storetest.Request, api.RegisterForTest),
	})
	served, project := rig.Served, store.ProjectOwner(apitest.BrokerTestProject)
	openers := map[string]func(context.Context, func(context.Context, pgx.Tx) error) (pgx.Tx, error){
		"in its turn": served.BeginInTurn,
		"in its turn, under a bound": func(ctx context.Context, opening func(context.Context, pgx.Tx) error) (pgx.Tx, error) {
			bounded, _ := core.WithTransactionBound(ctx)
			return served.BeginInTurn(bounded, opening)
		},
		"in its turn, after a load": func(ctx context.Context, opening func(context.Context, pgx.Tx) error) (pgx.Tx, error) {
			return served.BeginInTurnLoading(ctx, store.TurnLoad{Owner: project, Key: "a document", Load: func(context.Context) error { return nil }}, opening)
		},
		"in its turn, at an isolation level": func(ctx context.Context, opening func(context.Context, pgx.Tx) error) (pgx.Tx, error) {
			return served.BeginInTurnAt(ctx, pgx.ReadCommitted, opening)
		},
	}
	open := func(ctx context.Context, name string) (opening, after openedAs) {
		ask := func(ctx context.Context, tx pgx.Tx) (as openedAs, err error) {
			err = tx.QueryRow(ctx, `select current_user::text, coalesce(current_setting('dispatch.viewer_project', true), '')`).Scan(&as.role, &as.project)
			return as, err
		}
		tx, err := openers[name](ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
			if err := store.LockOwner(ctx, tx, project); err != nil {
				return err
			}
			opening, err = ask(ctx, tx)
			return err
		})
		if err != nil {
			t.Errorf("open a transaction %s: %v", name, err)
			return opening, after
		}
		defer tx.Rollback(ctx)
		if after, err = ask(ctx, tx); err != nil {
			t.Errorf("ask the transaction opened %s: %v", name, err)
		}
		return opening, after
	}
	require := func(where string, want openedAs) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			for name := range openers {
				if opening, after := open(r.Context(), name); opening != want || after != want {
					t.Errorf("%s, a write opened %s works as %+v in its opening and as %+v after it, want %+v", where, name, opening, after, want)
				}
			}
			w.WriteHeader(http.StatusNoContent)
		}
	}
	request := func() *http.Request {
		return testserver.WithAdmittedCaller(t, served, rig.Caller.Presenting(t, http.MethodGet, "/api/v2/projects", apitest.ScopedToken, nil))
	}
	for where, handler := range map[string]http.Handler{
		"on the request pool": served.OnRequestPool(require("on the request pool", openedAs{store.RequestRole, apitest.BrokerTestProject})),
		"beside it":           require("beside it", openedAs{role: storetest.Login(t, rig.Database)}),
	} {
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request())
		apitest.WantStatus(t, "open transactions "+where, answer, http.StatusNoContent)
	}
}

// TestAWriteThatWaitedReadsItsCallerAgain writes a constraint on an issue of a private project at once, after a wait for the
// issue's turn, and after a wait in which the caller lost the project. A write that waited reads its caller once more, and its
// token keeps the project that it writes to. The caller who lost the project gets the status and the code of an issue that does not exist,
// and nothing is stored.
func TestAWriteThatWaitedReadsItsCallerAgain(t *testing.T) {
	t.Parallel()
	var roles storetest.RequestRoles
	counter := &apitest.StatementCounter{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Tracer:   counter,
		Register: testserver.BesideRequests(t, func() *storetest.RequestRoles { return &roles }, storetest.Request, api.RegisterForTest),
	})
	issue := rig.Issue(t, apitest.PrivateTestProject, "An issue of the private project", nil)
	const owner = "erin@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, owner, "full", "")
	testserver.MakeProjectPrivateFor(t, rig.Database, rig.Deps, apitest.PrivateTestProject, owner)
	apitest.SeedExec(t, rig.Database, "the caller has the project", `insert into project_access (project_key, principal_kind, principal, added_by)
		values ($1, 'person', $2, '{"kind":"user","id":"erin@example.com"}') on conflict do nothing`, apitest.PrivateTestProject, apitest.BrokerTestPerson)
	constraint := map[string]any{"standard": "RFC 9110", "reference": "https://www.rfc-editor.org/rfc/rfc9110"}
	write := func() func() *httptest.ResponseRecorder {
		request := rig.Caller.Presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/constraints", apitest.NamingToken, constraint)
		return func() *httptest.ResponseRecorder {
			answer := httptest.NewRecorder()
			rig.Handler.ServeHTTP(answer, request)
			return answer
		}
	}
	afterWait := func(change func(other *store.Store) error) *httptest.ResponseRecorder {
		t.Helper()
		return storetest.AnswerAfterWait(t, rig.Database, holdIssue(issue), write(), change)
	}
	stored := func() int64 {
		t.Helper()
		return apitest.CountRows(t, rig.Database, `select count(*) from graph_nodes where kind = 'constraint'`)
	}
	requireReads := func(what string, since, want int) {
		t.Helper()
		if reads := counter.CountResolves(since); reads != want {
			t.Errorf("%s reads its caller %d times, want %d", what, reads, want)
		}
	}

	// After its answer to the new issue the server still settles its document and counts its tasks, and each of these writes
	// holds the issue's lock, which another write waits for.
	testserver.AwaitSettledDocuments(t, rig.Database)
	testwait.Until(t, "the server to have counted the tasks of the new issue", func() (int64, bool) {
		owed := apitest.CountRows(t, rig.Database, `select count(*) from task_progress_owed`)
		return owed, owed == 0
	})
	since := counter.Mark()
	apitest.RequireTaken(t, "a write that does not wait", write()(), http.StatusCreated)
	requireReads("a write that does not wait", since, 1)
	since = counter.Mark()
	apitest.RequireTaken(t, "a write that waited", afterWait(func(*store.Store) error { return nil }), http.StatusCreated)
	requireReads("a write that waited", since, 2)

	before := stored()
	lost := afterWait(func(other *store.Store) error {
		_, err := other.Pool.Exec(context.Background(), `delete from project_access where project_key = $1 and principal = $2`,
			apitest.PrivateTestProject, apitest.BrokerTestPerson)
		return err
	})
	// The token is refused on an issue that is in none of its projects, so a person asks for the one that does not exist.
	missing := rig.AsPerson(t, http.MethodPost, "/api/v2/issues/"+apitest.PrivateTestProject+"-404/constraints", constraint)
	for what, answer := range map[string]*httptest.ResponseRecorder{
		"a write whose caller lost the project in the wait": lost,
		"a write on an issue that does not exist":           missing,
	} {
		if answer.Code != http.StatusNotFound || !strings.Contains(answer.Body.String(), `"code":"ISSUE_NOT_FOUND"`) {
			t.Errorf("%s: %d %s, want 404 ISSUE_NOT_FOUND", what, answer.Code, answer.Body)
		}
	}
	if after := stored(); after != before {
		t.Errorf("a write whose caller lost the project in the wait stored %d constraints, want none", after-before)
	}
}

// TestTheServersOwnWriteGoesOnAfterAWait lets two writes of the server wait for an issue's turn: one without a caller, and the one
// that settles a delivery inside its sender's request. The route takes full members alone, and the sender becomes a limited member
// while the delivery waits. Both writes go on, and the delivery ends as sent.
func TestTheServersOwnWriteGoesOnAfterAWait(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "An issue with a delivery", nil)
	if err := storetest.AnswerAfterWait(t, rig.Database, holdIssue(issue), func() error {
		tx, err := rig.Served.BeginInTurn(store.WithTurnRequest(context.Background()), holdIssue(issue))
		if err != nil {
			return err
		}
		return tx.Rollback(context.Background())
	}, func(*store.Store) error { return nil }); err != nil {
		t.Errorf("a write without a caller, after its wait: %v", err)
	}

	attempt := testserver.SeedKeptAttempt(t, rig.Served, rig.Database, issue, listenerwire.DispatchPostComment, "session:s1")
	type settled struct {
		state string
		err   error
	}
	sending := rig.Served.HoldOpenViewer("Only a full member sends this.", func(w http.ResponseWriter, r *http.Request) {
		ctx := store.WithTurnRequest(r.Context())
		ended := storetest.AnswerAfterWait(t, rig.Database, holdIssue(issue), func() settled {
			state, err := attempt.SettleUnder(ctx, conversations.SendOutcomeForTest{})
			return settled{state, err}
		}, func(other *store.Store) error {
			_, err := other.Pool.Exec(context.Background(), `insert into people (email, member_kind) values ($1, 'restricted')
				on conflict (email) do update set member_kind = excluded.member_kind`, apitest.BrokerTestPerson)
			return err
		})
		if ended.err != nil || ended.state != model.IntentSent {
			t.Errorf("the delivery ends as %q after its wait (%v), want %q", ended.state, ended.err, model.IntentSent)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	answer := httptest.NewRecorder()
	sending.ServeHTTP(answer, testserver.WithAdmittedCaller(t, rig.Served,
		rig.Caller.Presenting(t, http.MethodGet, "/api/v2/projects", apitest.ScopedToken, nil)))
	apitest.WantStatus(t, "settle a delivery inside its sender's request", answer, http.StatusNoContent)
}

func holdIssue(key string) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error { return store.LockOwner(ctx, tx, store.IssueOwner(key)) }
}
