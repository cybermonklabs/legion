//go:build testhooks

package going_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// unendedIssueAnswerer reads the issue that the question ends with, says one text and works until somebody stops it.
type unendedIssueAnswerer struct{}

func (unendedIssueAnswerer) Run(ctx context.Context, request going.Request, emit func(going.Event) error) error {
	issue := request.Words[strings.LastIndex(request.Words, " ")+1:]
	if _, err := request.Bodies(ctx, []going.Hit{{Kind: "issue", ID: issue}}); err != nil {
		return err
	}
	if err := emit(going.Text(privateWords)); err != nil {
		return err
	}
	<-ctx.Done()
	return ctx.Err()
}

// storedAnswerSQL is every stored row of the question $1 and of its answer, without its id and its times.
const storedAnswerSQL = `select replace(jsonb_agg(stored.fields order by stored.place, stored.fields)::text, $1::text, 'the question') from (
	select 1 as place, to_jsonb(r) - '{created_at,ends_at,cancelled_at}'::text[] || jsonb_build_object('stopped', to_jsonb(r) -> 'cancelled_at' <> 'null') as fields
		from going_requests r where r.id = $1::text::uuid
	union all
	select 2, to_jsonb(e) - '{created_at}'::text[] from going_events e where e.request_id = $1::text::uuid
	union all
	select 3, to_jsonb(t) - '{seq,at}'::text[] from graph_tuples t where t.from_kind = 'interaction' and t.from_id = $1::text and t.kind = 'frame'
	union all
	select 4, to_jsonb(n) - '{made_at,attributes}'::text[] from graph_nodes n where n.kind = 'interaction' and n.id = $1::text) stored`

// TestAStopEndsTheSameAnswerOnTheRequestPool has each asker stop one answer on the request pool and one as the tables' owner, in each
// state of row security. Both give the same answer and store the same rows, also where the asker no longer sees what their answer was
// made from, and nobody else can stop it. The asker then reads the ending that they stored.
func TestAStopEndsTheSameAnswerOnTheRequestPool(t *testing.T) {
	t.Parallel()
	const stops, private = "PUT " + goingQuestions + "/{id}/cancellation", apitest.PrivateTestProject
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	tracer := &testserver.PoolTracer{}
	w := newGoingWorld(t, testserver.TestServerOptions{
		Answerer: unendedIssueAnswerer{}, Tracer: tracer,
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	leaver, kind := atSignIn("who leaves the private project", limitedLogin), "full"
	testserver.SeedMember(t, w.rig.Database, w.rig.Deps, limitedLogin, kind, apitest.BrokerTestProject)
	w.rig.MakePrivate(t)
	asOwner, onRequests := routesOffTheRequestPool(t, w, stops), tracer.HandlersOf(t, w.rig.Served, roles.Load, stops)

	ask := func(asker goingCaller, issue string) string {
		t.Helper()
		asked := asker.send(t, w.rig.Handler, http.MethodPost, goingQuestions, map[string]any{"words": "What is due on " + issue})
		apitest.RequireTaken(t, asker.name+" asks", asked, http.StatusCreated)
		id := apitest.DecodeBody[struct{ ID string }](t, asked).ID
		testwait.Until(t, "the first text of the answer", func() (int, bool) {
			said := w.count(t, `select count(*) from going_request_parts where request_id = $1`, id)
			return said, said == 1
		})
		return id
	}
	stop := func(handler http.Handler, asker goingCaller, id, key string) *httptest.ResponseRecorder {
		t.Helper()
		request := asker.request(t, http.MethodPut, questionPath(id)+"/cancellation", map[string]string{"reason": "stopped"})
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		return answer
	}
	leave := func() {
		t.Helper()
		apitest.AccessWrite(t, w.rig.Database, "take the asker off the project", func(tx pgx.Tx) error {
			_, _, err := access.RemovePrincipal(t.Context(), tx, w.rig.Deps.Events, private, access.PrincipalPerson, limitedLogin,
				model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
			return err
		})
	}
	limit := func() {
		kind = "restricted"
		testserver.SeedMember(t, w.rig.Database, w.rig.Deps, limitedLogin, kind, apitest.BrokerTestProject)
	}
	testserver.InEachRowSecurityState(t, w.rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		for _, turn := range []struct {
			asker, stranger goingCaller
			issue, reads    string
			leaves          bool
		}{
			{asker: w.member, stranger: w.outsider, issue: w.hiddenIssue, reads: going.AnswerStopped},
			{asker: w.outsider, stranger: w.member, issue: w.openIssue, reads: going.AnswerStopped},
			{asker: w.hidden, stranger: w.unlisted, issue: w.hiddenIssue, reads: going.AnswerStopped},
			{asker: w.agents[0], stranger: w.agents[1], issue: w.hiddenIssue, reads: going.AnswerStopped},
			{asker: leaver, stranger: w.outsider, issue: w.openIssue, reads: going.AnswerStopped},
			{asker: leaver, stranger: w.outsider, issue: w.hiddenIssue, reads: contracts.GoingErrorAnswerWithdrawn, leaves: true},
		} {
			what := turn.asker.name + " stops an answer from " + turn.issue + " while " + state.Name
			var stored [2]string
			for at, handler := range []http.Handler{asOwner, onRequests} {
				if turn.leaves {
					testserver.SeedMember(t, w.rig.Database, w.rig.Deps, limitedLogin, kind, private)
				}
				id, key := ask(turn.asker, turn.issue), uuid.NewString()
				if turn.leaves {
					leave()
				}
				apitest.WantAccess(t, turn.stranger.name+" stops the answer of "+turn.asker.name, stop(handler, turn.stranger, id, uuid.NewString()),
					http.StatusNotFound, apicode.GoingRequestNotFound)
				var first *httptest.ResponseRecorder
				send := func() { first = stop(handler, turn.asker, id, key) }
				if tracer.Take(); at == 0 {
					send()
				} else {
					state.RequireRole(t, what, send)
					tracer.RequireHandlersOnRequests(t, what)
				}
				apitest.RequireTaken(t, what, first, http.StatusOK)
				stopped := apitest.DecodeBody[apigoing.GoingCancellationForTest](t, first)
				if stopped.ID != id || stopped.CancelledAt.IsZero() {
					t.Errorf("%s: %s, want the id %s and a time", what, first.Body, id)
				}
				apitest.RequireAnswerAgain(t, what+", repeated under its key", first, stop(handler, turn.asker, id, key))
				again := stop(handler, turn.asker, id, uuid.NewString())
				apitest.RequireTaken(t, what+" again", again, http.StatusOK)
				if again.Body.String() != first.Body.String() {
					t.Errorf("%s again: %s, want the first stop's answer %s", what, again.Body, first.Body)
				}
				if err := w.rig.Database.Pool.QueryRow(t.Context(), storedAnswerSQL, id).Scan(&stored[at]); err != nil {
					t.Fatalf("%s, read what is stored: %v", what, err)
				}
				requireSaying(t, turn.asker.name+" reads the answer that they stopped while "+state.Name, turn.reads,
					turn.asker.send(t, w.rig.Handler, http.MethodGet, questionPath(id)+"/stream", nil))
			}
			if stored[0] != stored[1] || !strings.Contains(stored[1], going.AnswerStopped) {
				t.Errorf("%s, the request pool stores\n%s\nwant the ending %s and what the tables' owner stores\n%s", what, stored[1], going.AnswerStopped, stored[0])
			}
		}
	})
}
