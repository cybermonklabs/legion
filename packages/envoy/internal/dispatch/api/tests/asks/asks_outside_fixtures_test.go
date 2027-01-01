//go:build testhooks

package asks_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type outsideRig struct {
	handler   http.Handler
	database  *store.Store
	deps      core.Deps
	documents *docs.Service
	settles   *clocktest.Fake
}

func newOutsideRig(t *testing.T, adjust ...func(*testserver.TestServerOptions)) outsideRig {
	t.Helper()
	settles := clocktest.New(time.Now())
	options := testserver.TestServerOptions{DocumentClock: settles, BrowserPeers: true}
	for _, change := range adjust {
		change(&options)
	}
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
	liftAdviceLimit(served)
	return outsideRig{handler: handler, database: database, deps: deps, documents: deps.Docs.(*docs.Service), settles: settles}
}

func serveOutside(t *testing.T, deps core.Deps) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	served := api.RegisterForTest(mux, t.Context(), deps)
	testcleanup.Add(t, api.ServerWaitBackgroundFuncForTest(served))
	liftAdviceLimit(served)
	return mux
}

func liftAdviceLimit(served *api.ServerForTest) {
	(*api.ServerAdviceQueryHookForTest(served)) = func(ctx context.Context, tx pgx.Tx, _ string) error {
		_, err := tx.Exec(ctx, `set local statement_timeout = 0`)
		return err
	}
}

func (rig outsideRig) Settle(t *testing.T, document string) {
	t.Helper()
	apitest.SettleNow(t, rig.documents, rig.database, document, rig.settles)
}

func outsideAskAt(t *testing.T, handler http.Handler, id string) apitest.OutsideAsk {
	t.Helper()
	return apitest.OutsideRead[apitest.OutsideAsk](t, handler, "/api/v2/asks/"+id+"?include=thread")
}

type outsideEvent struct {
	ID      int64                `json:"id"`
	Type    string               `json:"type"`
	Actor   apitest.OutsideActor `json:"actor"`
	Payload struct {
		ID           string               `json:"id"`
		BlockID      string               `json:"block_id"`
		Reason       string               `json:"reason"`
		AskID        string               `json:"ask_id"`
		AskState     string               `json:"ask_state"`
		AskWaitingOn string               `json:"ask_waiting_on"`
		Turn         string               `json:"turn"`
		SessionID    string               `json:"session_id"`
		By           apitest.OutsideActor `json:"by"`
		ThreadLogins []string             `json:"thread_logins"`
	} `json:"payload"`
}

func outsideEventsOf(t *testing.T, handler http.Handler, issue string) []outsideEvent {
	t.Helper()
	return apitest.OutsideRead[[]outsideEvent](t, handler, "/api/v1/issues/"+issue+"/events?limit=200")
}

func outsideEventsOfType(events []outsideEvent, eventType string) []outsideEvent {
	return slices.DeleteFunc(slices.Clone(events), func(event outsideEvent) bool { return event.Type != eventType })
}

func outsideEventLines(events []outsideEvent) []string {
	lines := make([]string, len(events))
	for index, event := range events {
		lines[index] = event.Type
		if event.Payload.BlockID != "" {
			lines[index] += " " + event.Payload.BlockID
		}
	}
	return lines
}

func outsideReferences(t *testing.T, handler http.Handler, ask apitest.OutsideAsk, kinds string) []string {
	t.Helper()
	read := apitest.GraphEdges(t, handler, url.Values{"from": {ask.Ref}, "kind": {kinds}})
	if len(read.UnknownKinds) > 0 {
		t.Fatalf("the references read knows no kind %v", read.UnknownKinds)
	}
	edges := make([]string, len(read.Edges))
	for index, edge := range read.Edges {
		edges[index] = edge.Kind + " " + edge.Node.Kind + " " + edge.Node.ID
	}
	slices.Sort(edges)
	return edges
}

type outsideRelated struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Href string `json:"href"`
}

type outsideAdvice struct {
	IssueStatus             string `json:"issue_status"`
	SessionWritesSinceHuman int    `json:"session_writes_since_human"`
	YourOpenAsks            []struct {
		ID       string `json:"id"`
		Question string `json:"question"`
	} `json:"your_open_asks"`
	DeclinedAsks []struct {
		ID       string `json:"id"`
		Question string `json:"question"`
		Note     string `json:"note"`
	} `json:"declined_asks"`
	Suggestions *struct {
		Outcome string           `json:"outcome"`
		Related []outsideRelated `json:"related"`
	} `json:"suggestions"`
}

type outsideTextAsk struct {
	BlockID    string `json:"block_id"`
	State      string `json:"state"`
	AnsweredBy string `json:"answered_by"`
	Answer     string `json:"answer"`
}

type outsideText struct {
	Markdown string           `json:"markdown"`
	Asks     []outsideTextAsk `json:"asks"`
}

func outsideTextOf(t *testing.T, handler http.Handler, document string) outsideText {
	t.Helper()
	return apitest.OutsideRead[outsideText](t, handler, "/api/v1/artifacts/"+document+"/text")
}

type outsideRelation struct{ Kind, ToKind, To, Event string }

func outsideRelationsOf(t *testing.T, database *store.Store, ask string) []outsideRelation {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select kind, to_kind, to_id, coalesce((select type from events where id = source_event), 'no event')
		from (
			select distinct on (kind, to_kind, case when to_kind <> 'value' then to_id end) kind, to_kind, to_id, source_event, asserted
			from graph_tuples where from_kind = 'ask' and from_id = $1
			order by kind, to_kind, case when to_kind <> 'value' then to_id end, seq desc
		) newest
		where asserted
		order by kind, to_kind, to_id
	`, ask)
	if err != nil {
		t.Fatalf("read the relations of the ask %s: %v", ask, err)
	}
	relations, err := pgx.CollectRows(rows, pgx.RowToStructByPos[outsideRelation])
	if err != nil {
		t.Fatalf("read the relations of the ask %s: %v", ask, err)
	}
	return relations
}

type outsideBackend struct {
	handler http.Handler
	pid     storetest.CurrentPID
}

func (rig outsideRig) backends(t *testing.T) (first, second outsideBackend) {
	t.Helper()
	first.handler, first.pid = testserver.OneConnectionHandler(t, rig.deps)
	second.handler, second.pid = testserver.OneConnectionHandler(t, rig.deps)
	return first, second
}

type outsideWriter struct {
	backend outsideBackend
	send    func(http.Handler) *httptest.ResponseRecorder
	settles string
}

func (rig outsideRig) queue(t *testing.T, issue string, writers ...outsideWriter) []*httptest.ResponseRecorder {
	t.Helper()
	holder, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that holds %s: %v", issue, err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := store.LockOwner(t.Context(), holder, store.IssueOwner(issue)); err != nil {
		t.Fatalf("hold the owner lock of %s: %v", issue, err)
	}
	answered := make([]chan *httptest.ResponseRecorder, len(writers))
	for index, writer := range writers {
		if writer.settles != "" {
			rig.documents.SettleNow(writer.settles)
			storetest.WaitForLockWaiters(t, holder, index+1)
			continue
		}
		answered[index] = make(chan *httptest.ResponseRecorder, 1)
		go func() { answered[index] <- writer.send(writer.backend.handler) }()
		if answer, early := storetest.WaitForQueuedBehind(t, holder, writer.backend.pid, answered[index]); early {
			t.Fatalf("writer %d answered %d %s and did not wait for the owner lock of %s", index+1, answer.Code, answer.Body.String(), issue)
		}
	}
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatalf("release the owner lock of %s: %v", issue, err)
	}
	answers := make([]*httptest.ResponseRecorder, len(writers))
	for index := range writers {
		if answered[index] != nil {
			answers[index] = testwait.Receive(t, fmt.Sprintf("the answer to writer %d of %s", index+1, issue), answered[index])
		}
	}
	return answers
}
