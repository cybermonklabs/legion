//go:build testhooks

package graph_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type lensAdmissionRow struct {
	name, on, owner, refusedUnder string

	result bool
}

// newLensResultRig is a reasoning rig on a stub broker, so the result its rows record holds its
// role through the proven daemon: Dispatch takes a daemon's role holders from that credential alone.
func newLensResultRig(t *testing.T) (testserver.ReasoningRig, *testserver.DaemonStepHandler) {
	t.Helper()
	handler, database, deps, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{})
	return testserver.SeedReasoningRig(t, handler, database, deps), handler
}

func lensAdmissionRows(t *testing.T, rig testserver.ReasoningRig, daemon *testserver.DaemonStepHandler) []lensAdmissionRow {
	t.Helper()
	created := func(what string, code int, body string) {
		t.Helper()
		if code != http.StatusCreated {
			t.Fatalf("write %s: status=%d body=%s", what, code, body)
		}
	}
	ask := apitest.CreateReferenceAPIAsk(t, rig.Handler, rig.Issue, "Which region holds the store?")
	comment := apitest.CreateReferenceAPIComment(t, rig.Handler, rig.Issue, "One region holds the store.")
	posted := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/messages", map[string]any{
		"body": "The region is settled.", "actor": apitest.SessionActor(),
	})
	created("a message", posted.Code, posted.Body.String())
	message := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, posted)
	lens := rig.Invoke(rig.Spec, graphstore.LensKindPreMortem, "alice", map[string]any{"findings": []string{"A region can fail."}})
	risked := rig.Post("/risks", map[string]any{
		"lens": lens.Address, "heading": "The region fails.", "early_warning": "Errors climb.", "prevention": "Keep a replica.",
	}, "alice")
	created("a risk", risked.Code, risked.Body.String())
	risk := apitest.DecodeBody[issues.RiskWrittenForTest](t, risked)
	constrained := rig.Post("/constraints", map[string]any{"standard": "One store", "reference": "The design rule"}, "alice")
	created("a constraint", constrained.Code, constrained.Body.String())
	constraint := apitest.DecodeBody[issues.ConstraintReadForTest](t, constrained)
	childAnswer := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "RSN", "title": "A child of the reasoned work", "parent": rig.Issue, "force": true,
	}, "alice")
	created("the child issue", childAnswer.Code, childAnswer.Body.String())
	child := apitest.DecodeBody[model.Issue](t, childAnswer)
	other := apitest.CreateInteractionIssue(t, rig.Handler, "OTHER", "Other work", "Other words.")
	otherComment := apitest.CreateReferenceAPIComment(t, rig.Handler, other.Key, "A comment of another issue.")
	recorded := testserver.RecordResult(t, daemon, rig.Issue, apitest.ResultBody(rig.Check, "pass", apitest.HeadCommit, nil))
	created("a result", recorded.Code, recorded.Body.String())
	result := apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result
	return []lensAdmissionRow{
		{"a block of the issue's documents", rig.Paragraph, rig.Issue, other.Key, false},
		{"an ask", "dispatch://" + rig.Issue + "/ask/" + ask.ID, rig.Issue, other.Key, false},
		{"a comment", "dispatch://" + rig.Issue + "/comment/" + comment.ID, rig.Issue, other.Key, false},
		{"a message", "dispatch://" + rig.Issue + "/message/" + message.ID, rig.Issue, other.Key, false},
		{"a lens", lens.Address, rig.Issue, other.Key, false},
		{"a finding", lens.Findings[0].Address, rig.Issue, other.Key, false},
		{"a risk", risk.Address, rig.Issue, other.Key, false},
		{"a constraint", constraint.Address, rig.Issue, other.Key, false},
		{"a child issue", "dispatch://" + child.Key, child.Key, rig.Issue, false},
		{"a result", refs.StoreRef(refs.ResultNodeKind, result.ID), result.CheckIssueKey, other.Key, true},
		{"a node of another issue drawn here", "dispatch://" + other.Key + "/comment/" + otherComment.ID, other.Key, rig.Issue, false},
	}
}

func TestALensOnAResultAndOnAnotherIssuesNodeIsAdmittedOrRefusedByItsRule(t *testing.T) {
	t.Parallel()
	rig, daemon := newLensResultRig(t)
	ctx := context.Background()
	rows := lensAdmissionRows(t, rig, daemon)
	var resultLens issues.LensInvokedForTest
	var result lensAdmissionRow
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			body := map[string]any{"on": row.on, "kind": "botec"}
			written := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+row.owner+"/lenses", body, "alice")
			if written.Code != http.StatusCreated {
				t.Fatalf("invoke a lens on %s under %s: status=%d body=%s", row.on, row.owner, written.Code, written.Body.String())
			}
			lens := apitest.DecodeBody[issues.LensInvokedForTest](t, written)
			if lens.On != row.on {
				t.Errorf("the lens on %s answers it stands on %s", row.on, lens.On)
			}
			if row.result {
				result = row
				resultLens = lens
			}
			read := testserver.LensNamed(t, rig.Lenses(row.on, "alice").Lenses, lens.Address)
			if read.On == nil || *read.On != row.on {
				t.Errorf("the lens read of %s answers its lens standing on %v", row.on, read.On)
			}
			kind, id, ok := graphkit.DecodeNodeAddressForTest(row.on)
			if !ok {
				t.Fatalf("decode %s failed", row.on)
			}
			counts, err := refs.BacklinkCounts(refs.WithResultNodes(ctx), rig.Database.Pool, model.Actor{Kind: "user", ID: "alice"}, kind, []string{id}, nil)
			if err != nil || counts[id] < 1 {
				t.Errorf("the backlink count of %s is %v (%v), want the lens on it counted", row.on, counts, err)
			}
			refused := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+row.refusedUnder+"/lenses", body, "alice")
			apitest.RequireRefusedNaming(t, "a lens on "+row.on+" under "+row.refusedUnder, refused, http.StatusNotFound, "NOT_FOUND", row.on)
		})
	}

	_, resultID, _ := graphkit.DecodeNodeAddressForTest(result.on)
	apitest.OnEachNodeRoutes(t, func(t *testing.T, routes apitest.NodeRoutes) {
		added := apitest.DispatchRequest(t, rig.Handler, http.MethodPost,
			routes.Under(result.owner, apitest.NodePath(resultLens.Address, "findings")),
			map[string]any{"text": "The check passed on the expected commit."}, "alice")
		if added.Code != http.StatusCreated {
			t.Fatalf("add a finding to the lens on a result: status=%d body=%s", added.Code, added.Body.String())
		}
	})
	onResultLens := rig.Lenses(resultLens.Address, "alice")
	if onResultLens.Lens == nil || onResultLens.Lens.On == nil || *onResultLens.Lens.On != result.on {
		t.Fatalf("reading the lens on a result directly answered on=%v, want %s", onResultLens.Lens, result.on)
	}

	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, found, err := refs.Node(ctx, rig.Database.Pool, apitest.RecordedReader(t, rig.Database.Pool, alice), refs.ResultNodeKind, resultID, true); err != nil || found {
		t.Fatalf("default refs.Node without WithResultNodes returned found=%t err=%v, want false", found, err)
	}
	if node, found, err := refs.Node(refs.WithResultNodes(ctx), rig.Database.Pool, apitest.RecordedReader(t, rig.Database.Pool, alice), refs.ResultNodeKind, resultID, true); err != nil || !found || node.Ref != result.on {
		t.Fatalf("refs.Node with WithResultNodes returned %+v found=%t err=%v, want %s", node, found, err, result.on)
	}
	defaultRefs := apitest.ReferencesAt(t, rig.Handler, "from", resultLens.Address, "alice")
	if defaultRefs.Code != http.StatusOK {
		t.Fatalf("default ?from= of lens on result: status=%d body=%s", defaultRefs.Code, defaultRefs.Body.String())
	}
	for _, edge := range apitest.DecodeBody[model.GraphReferences](t, defaultRefs).Edges {
		if edge.Node.Kind == refs.ResultNodeKind {
			t.Errorf("default GET /api/v1/references?from=%s exposed kind %q to an unopted reader: %+v", resultLens.Address, edge.Node.Kind, edge)
		}
	}

	apitest.RequireRefusedNaming(t, "a lens on alice's person node", rig.Post("/lenses", map[string]any{"on": "person/alice", "kind": "botec"}, "alice"),
		http.StatusNotFound, "NOT_FOUND", "person/alice")

	beforeResult := apitest.ResultRead(t, apitest.ReadResults(t, rig.Handler, result.owner), "k1", resultID)
	apitest.OnEachNodeRoutes(t, func(t *testing.T, routes apitest.NodeRoutes) {
		for _, state := range []string{graphstore.StateGone, graphstore.StateOvertaken, graphstore.StateProposed} {
			apitest.RequireRefusedNaming(t, "a move of the result to "+state, routes.WriteStateAs(t, rig.Handler, result.owner, result.on, state, "alice"),
				http.StatusConflict, "NODE_STATE_NOT_WRITABLE", refs.ResultNodeKind, result.on, graphstore.StateLive, state)
		}
		apitest.RequireRefusedNaming(t, "settling a result", routes.SettleAs(t, rig.Handler, result.owner, result.on, "alice"),
			http.StatusConflict, "NODE_STATE_NOT_WRITABLE", refs.ResultNodeKind, result.on, graphstore.StateLive, graphstore.StateSettled)
	})

	afterResult := apitest.ResultRead(t, apitest.ReadResults(t, rig.Handler, result.owner), "k1", resultID)
	if !reflect.DeepEqual(afterResult, beforeResult) {
		t.Fatalf("recorded result changed after refused state writes:\n got %+v\nwant %+v", afterResult, beforeResult)
	}
	var resultNodes int
	if err := rig.Database.Pool.QueryRow(ctx, `select count(*) from graph_nodes where kind = $1 and id = $2`, refs.ResultNodeKind, resultID).Scan(&resultNodes); err != nil {
		t.Fatalf("count graph_nodes for result %s: %v", resultID, err)
	}
	if resultNodes != 0 {
		t.Fatalf("graph_nodes holds %d row(s) for result %s, want 0 (no second result store)", resultNodes, resultID)
	}
	if read := rig.Lenses(result.on, "alice"); len(read.Lenses) != 1 || read.Lenses[0].Address != resultLens.Address {
		t.Fatalf("lens read of result after refused state writes answered %+v, want %s", read.Lenses, resultLens.Address)
	}
}

func TestEachV2LensRouteAnswersAsItsV1RouteForEveryAdmittedKind(t *testing.T) {
	t.Parallel()
	rig, daemon := newLensResultRig(t)
	for _, row := range lensAdmissionRows(t, rig, daemon) {
		t.Run(row.name, func(t *testing.T) {
			body := map[string]any{"on": row.on, "kind": "trade-off", "verdict": "v1 verdict", "findings": []string{"v1 finding"}}

			v1Write := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+row.owner+"/lenses", body, "alice")
			if v1Write.Code != http.StatusCreated {
				t.Fatalf("v1 POST on %s: status=%d body=%s", row.on, v1Write.Code, v1Write.Body.String())
			}
			if got, want := v1Write.Header().Get("Link"), apitest.SuccessorLinkOf("/api/v2/issues/"+row.owner+"/lenses"); got != want {
				t.Errorf("v1 POST Link = %q, want %q", got, want)
			}
			v2Write := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues/"+row.owner+"/lenses", body, "alice")
			if v2Write.Code != http.StatusCreated {
				t.Fatalf("v2 POST on %s: status=%d body=%s", row.on, v2Write.Code, v2Write.Body.String())
			}
			a, b := apitest.DecodeBody[issues.LensInvokedForTest](t, v1Write), apitest.DecodeBody[issues.LensInvokedForTest](t, v2Write)
			if a.Kind != b.Kind || a.On != b.On || a.State != b.State || a.Visibility != b.Visibility ||
				!reflect.DeepEqual(a.Verdict, b.Verdict) || !reflect.DeepEqual(a.Author, b.Author) ||
				len(a.Findings) != len(b.Findings) || a.Findings[0].Text != b.Findings[0].Text {
				t.Errorf("v2 POST record differs from v1:\n  v1: %+v\n  v2: %+v", a, b)
			}

			v1Read := rig.LensesResponse(row.on, "alice")
			v2Read := rig.LensesV2Response(url.Values{"on": {row.on}}, "alice")
			if v1Read.Code != http.StatusOK || v2Read.Code != http.StatusOK {
				t.Fatalf("GET lenses on %s: v1=%d %s; v2=%d %s", row.on, v1Read.Code, v1Read.Body.String(), v2Read.Code, v2Read.Body.String())
			}
			if got, want := v1Read.Header().Get("Link"), apitest.SuccessorLinkOf("/api/v2/lenses"); got != want {
				t.Errorf("v1 GET Link = %q, want %q", got, want)
			}
			if !apitest.JsonEqual(t, v2Read.Body.Bytes(), v1Read.Body.String()) {
				t.Errorf("GET /api/v2/lenses?on=%s differs from v1:\n  v1: %s\n  v2: %s", row.on, v1Read.Body.String(), v2Read.Body.String())
			}
		})
	}

	v1Refused := rig.LensesResponse("person/alice", "alice")
	v2Refused := rig.LensesV2Response(url.Values{"on": {"person/alice"}}, "alice")
	v1Code, v1Error := testserver.RefusalOf(t, v1Refused)
	v2Code, v2Error := testserver.RefusalOf(t, v2Refused)
	if v1Refused.Code != http.StatusNotFound || v2Refused.Code != http.StatusNotFound ||
		v1Code != v2Code || v1Error != v2Error {
		t.Fatalf("refused kind mismatch: v1=%d %s; v2=%d %s", v1Refused.Code, v1Refused.Body.String(), v2Refused.Code, v2Refused.Body.String())
	}

	unknownKey := rig.LensesV2Response(url.Values{"on": {rig.Spec}, "extra": {"1"}}, "alice")
	apitest.RequireRefusedNaming(t, "v2 lenses unknown query key", unknownKey, http.StatusBadRequest, "QUERY_KEY_UNKNOWN", "extra")
	badKind := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues/"+rig.Issue+"/lenses",
		map[string]any{"on": rig.Spec, "kind": "no-such-kind"}, "alice")
	apitest.RequireRefusedNaming(t, "v2 unknown kind names v2 kinds read", badKind, http.StatusBadRequest, "INVALID_POINTER", "/api/v2/lens-kinds")
}

func TestAV2LensWriteAppendsNoEvent(t *testing.T) {
	t.Parallel()
	rig, daemon := newLensResultRig(t)
	ctx := context.Background()
	recorded := testserver.RecordResult(t, daemon, rig.Issue, apitest.ResultBody(rig.Check, "pass", apitest.HeadCommit, nil))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record result: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	result := apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result

	countEvents := func() (issueEvents, totalEvents int) {
		t.Helper()
		if err := rig.Database.Pool.QueryRow(ctx, `
			select (select count(*) from events where issue_key = $1), (select count(*) from events)
		`, rig.Issue).Scan(&issueEvents, &totalEvents); err != nil {
			t.Fatalf("count events: %v", err)
		}
		return issueEvents, totalEvents
	}

	issueBefore, totalBefore := countEvents()
	for _, on := range []string{rig.Spec, rig.Paragraph, refs.StoreRef(refs.ResultNodeKind, result.ID)} {
		written := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues/"+rig.Issue+"/lenses",
			map[string]any{"on": on, "kind": "botec", "findings": []string{"No event is written."}}, "alice")
		if written.Code != http.StatusCreated {
			t.Fatalf("v2 lens on %s: status=%d body=%s", on, written.Code, written.Body.String())
		}
	}
	issueAfter, totalAfter := countEvents()
	if issueAfter != issueBefore || totalAfter != totalBefore {
		t.Fatalf("v2 lens writes appended events: issue %d->%d, total %d->%d", issueBefore, issueAfter, totalBefore, totalAfter)
	}
}

type lensReadQueryer struct {
	inner      store.Queryer
	statements []string
	overBound  []int
}

func (q *lensReadQueryer) Record(sql string, args []any) {
	q.statements = append(q.statements, sql)
	for _, arg := range args {
		if ids, ok := arg.([]string); ok && len(ids) > graph.LensReadBatchForTest {
			q.overBound = append(q.overBound, len(ids))
		}
	}
}

func (q *lensReadQueryer) Sent(sql string) int {
	count := 0
	for _, statement := range q.statements {
		if statement == sql {
			count++
		}
	}
	return count
}

func (q *lensReadQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.Record(sql, args)
	return q.inner.Query(ctx, sql, args...)
}

func (q *lensReadQueryer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q.Record(sql, args)
	return q.inner.QueryRow(ctx, sql, args...)
}

func TestTheV2ChainReadAnswersAWholeChainOfSixtyInOneRequest(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)

	for _, shape := range []struct {
		name, on string
		stacked  bool
		picks    []int
	}{
		{"stacked", rig.Requirement, true, []int{0, 59}},
		{"flat", rig.Paragraph, false, []int{29}},
	} {
		t.Run(shape.name, func(t *testing.T) {
			chain := rig.InvokeChain(shape.on, 60, shape.stacked)
			want := invokedAddresses(chain)

			for _, pick := range shape.picks {
				read := rig.LensesV2(url.Values{"chain": {chain[pick].Address}}, "alice")
				if read.Lens == nil || read.Lens.Address != chain[pick].Address {
					t.Fatalf("pick %d: lens = %+v, want %s", pick, read.Lens, chain[pick].Address)
				}
				if len(read.Lenses) != 0 {
					t.Errorf("pick %d: chain read returned %d node lenses, want 0", pick, len(read.Lenses))
				}
				if len(read.Chains) != 1 {
					t.Fatalf("pick %d: got %d chains, want 1", pick, len(read.Chains))
				}
				got := read.Chains[0]
				if got.StoppedAt != nil {
					t.Errorf("pick %d: stopped_at = %v, want nil", pick, *got.StoppedAt)
				}
				if addresses := testserver.ReadAddresses(got.Lenses); !slices.Equal(addresses, want) {
					t.Fatalf("pick %d: got %d lenses, want all 60 in invocation order", pick, len(addresses))
				}
				for index, lens := range got.Lenses {
					if index > 0 && !slices.Equal(lens.TriggeredBy, []string{want[index-1]}) {
						t.Errorf("lens %d triggered_by = %v, want [%s]", index+1, lens.TriggeredBy, want[index-1])
					}
					if index < len(want)-1 && !slices.Equal(lens.Triggered, []string{want[index+1]}) {
						t.Errorf("lens %d triggered = %v, want [%s]", index+1, lens.Triggered, want[index+1])
					}
				}
				requireEveryLensOn(t, shape.name+" whole chain", read)
			}

			if shape.stacked {
				spy := &lensReadQueryer{inner: rig.Database.Pool}
				whole, err := graph.ReadLensesForTest(context.Background(), spy, apitest.RecordedReader(t, rig.Database.Pool, model.Actor{Kind: "user", ID: "alice"}), chain[0].Address, true)
				if err != nil {
					t.Fatalf("readLenses whole chain: %v", err)
				}
				if len(whole.Chains) != 1 || len(whole.Chains[0].Lenses) != 60 || whole.Chains[0].StoppedAt != nil {
					t.Fatalf("spy read answered %d chains (%d lenses, stopped_at=%v)", len(whole.Chains), len(whole.Chains[0].Lenses), whole.Chains[0].StoppedAt)
				}
				if len(spy.overBound) > 0 {
					t.Errorf("whole-chain read sent batches over %d: %v", graph.LensReadBatchForTest, spy.overBound)
				}
			}

			read := rig.LensesV2(url.Values{"on": {shape.on}}, "alice")
			if len(read.Chains) != 1 || len(read.Chains[0].Lenses) != graph.LensChainDepthForTest ||
				read.Chains[0].StoppedAt == nil || *read.Chains[0].StoppedAt != want[graph.LensChainDepthForTest] {
				t.Errorf("read without chain answered %d chains (%d lenses, stopped_at=%v), want 50 stopped at %s",
					len(read.Chains), len(read.Chains[0].Lenses), read.Chains[0].StoppedAt, want[graph.LensChainDepthForTest])
			}
		})
	}

	standalone := rig.Invoke(rig.Spec, "botec", "alice", nil)
	apitest.RequireRefusedNaming(t, "standalone lens chain", rig.LensesV2Response(url.Values{"chain": {standalone.Address}}, "alice"),
		http.StatusNotFound, "NOT_FOUND", standalone.Address)
	apitest.RequireRefusedNaming(t, "non-lens chain", rig.LensesV2Response(url.Values{"chain": {rig.Spec}}, "alice"),
		http.StatusNotFound, "NOT_FOUND", rig.Spec)
	apitest.RequireRefusedNaming(t, "both on and chain", rig.LensesV2Response(url.Values{"on": {rig.Spec}, "chain": {standalone.Address}}, "alice"),
		http.StatusBadRequest, "INVALID_QUERY", "on", "chain")
	apitest.RequireRefusedNaming(t, "neither on nor chain", rig.LensesV2Response(url.Values{}, "alice"),
		http.StatusBadRequest, "INVALID_QUERY", "on", "chain")
}

// If this test fails because it is brittle, delete it.
func TestTheWholeChainReadSendsAFixedNumberOfStatements(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	chain := rig.InvokeChain(rig.Paragraph, 60, false)
	want := invokedAddresses(chain)
	alice := model.Actor{Kind: "user", ID: "alice"}
	batches := (len(chain) + graph.LensReadBatchForTest - 1) / graph.LensReadBatchForTest

	spy := &lensReadQueryer{inner: rig.Database.Pool}
	whole, err := graph.ReadLensesForTest(context.Background(), spy, apitest.RecordedReader(t, rig.Database.Pool, alice), chain[0].Address, true)
	if err != nil {
		t.Fatalf("read the whole chain: %v", err)
	}
	if len(whole.Chains) != 1 || whole.Chains[0].StoppedAt != nil || !slices.Equal(testserver.ReadAddresses(whole.Chains[0].Lenses), want) {
		t.Fatalf("the whole-chain read answered %d chains, want one of all 60 lenses in invocation order with stopped_at null", len(whole.Chains))
	}
	for _, family := range []struct {
		name, sql string
		want      int
	}{
		{"recursive reads of the chain's ids", graph.LensChainQueryForTest, 1},
		{"reads of the lens rows", graph.LensesByIDQueryForTest, batches},
		{"reads of the findings", graph.LensFindingsQueryForTest, batches},
		{"reads of the risks", graph.LensRisksQueryForTest, batches},
	} {
		if got := spy.Sent(family.sql); got != family.want {
			t.Errorf("the whole-chain read of %d lenses sent %d %s, want %d", len(chain), got, family.name, family.want)
		}
	}
	if bound := 3 + 5*batches; len(spy.statements) > bound {
		t.Errorf("the whole-chain read of %d lenses sent %d statements, want at most %d:\n%s",
			len(chain), len(spy.statements), bound, strings.Join(spy.statements, "\n----\n"))
	}
	if len(spy.overBound) > 0 {
		t.Errorf("the whole-chain read bound lists of %v ids, past %d", spy.overBound, graph.LensReadBatchForTest)
	}

	control := &lensReadQueryer{inner: rig.Database.Pool}
	walk := *graph.NewLensWalkForTest(graph.LensWalkFieldsForTest{Ctx: context.Background(), Q: control, Viewer: refs.VisibilityArg(alice), Rows: map[string]*graph.LensRowForTest{}, WholeChain: true})
	if err := graph.LensWalkLoadForTest(&walk, []string{chain[0].ID}); err != nil {
		t.Fatalf("load the named lens: %v", err)
	}
	walked, err := graph.LensWalkChainsForTest(&walk, []string{chain[0].ID})
	if err != nil {
		t.Fatalf("walk the chain one depth at a time: %v", err)
	}
	if got := control.Sent(graph.LensesByIDQueryForTest); got != len(chain) {
		t.Errorf("the depth-by-depth walk of %d lenses sent %d reads of the lens rows, want %d, one for each depth", len(chain), got, len(chain))
	}
	if len(walked) != 1 || !slices.Equal(graph.LensAddressesForTest(graph.WalkedChainIdsForTest(&walked[0])), want) {
		t.Errorf("the depth-by-depth walk found %d chains, want the one chain the recursive read answered", len(walked))
	}
}

func TestAReferenceToARecordedResultResolvesItLive(t *testing.T) {
	t.Parallel()
	rig, daemon := newLensResultRig(t)
	recorded := testserver.RecordResult(t, daemon, rig.Issue, apitest.ResultBody(rig.Check, "pass", apitest.HeadCommit, nil))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	result := refs.StoreRef(refs.ResultNodeKind, apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result.ID)
	nobodysID := uuid.NewString()
	nobodys := refs.StoreRef(refs.ResultNodeKind, nobodysID)

	resolved := apitest.DispatchRequest(t, rig.Handler, http.MethodGet,
		"/api/v1/reference-targets?"+url.Values{"ref": {result, nobodys}}.Encode(), nil, "alice")
	if resolved.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/reference-targets of %s and %s: status=%d body=%s", result, nobodys, resolved.Code, resolved.Body.String())
	}
	targets := apitest.DecodeBody[displaymodel.ReferenceTargets](t, resolved).Targets
	if len(targets) != 2 {
		t.Fatalf("GET /api/v1/reference-targets answered %d members for 2 references: %+v", len(targets), targets)
	}
	if got := targets[0]; got.Ref != result || got.Kind != refs.ResultNodeKind || got.Gone {
		t.Errorf("GET /api/v1/reference-targets answered the recorded result %s as %+v, want kind %s and not gone", result, got, refs.ResultNodeKind)
	}
	if got := targets[1]; got.Ref != nobodys || !got.Gone {
		t.Errorf("GET /api/v1/reference-targets answered a result nobody recorded, %s, as %+v, want it gone", nobodys, got)
	}

	read := apitest.ReferencesAt(t, rig.Handler, "to", result, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/references?to=%s: status=%d body=%s", result, read.Code, read.Body.String())
	}
	if node := apitest.DecodeBody[model.GraphReferences](t, read).Node; node.Kind != refs.ResultNodeKind || node.Ref != result || node.State != graphstore.StateLive {
		t.Errorf("GET /api/v1/references?to=%s answered the node %+v, want the live result", result, node)
	}
	apitest.RequireRefusedNaming(t, "references to a result nobody recorded", apitest.ReferencesAt(t, rig.Handler, "to", nobodys, "alice"),
		http.StatusNotFound, "NOT_FOUND", nobodysID)
}

func TestTheV2ChainReadKeepsTheReadersVisibility(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	a := rig.Invoke(rig.Spec, "trade-off", "alice", nil)
	h := rig.Invoke(rig.Spec, "inversion", "alice", map[string]any{"triggered_by": a.Address, "visibility": graphstore.VisibilityAuthor})
	c := rig.Invoke(rig.Spec, "botec", "alice", map[string]any{"triggered_by": h.Address})
	d := rig.Invoke(rig.Requirement, "botec", "alice", map[string]any{"triggered_by": h.Address})
	e := rig.Invoke(rig.Spec, "reversibility", "alice", map[string]any{"triggered_by": c.Address})

	alices := rig.LensesV2(url.Values{"chain": {a.Address}}, "alice")
	if len(alices.Chains) != 1 || alices.Chains[0].StoppedAt != nil ||
		!slices.Equal(testserver.ReadAddresses(alices.Chains[0].Lenses), invokedAddresses([]issues.LensInvokedForTest{a, h, c, d, e})) {
		t.Fatalf("alice's whole chain = %+v, want [A H C D E] with stopped_at nil", alices.Chains)
	}

	nobodysID := uuid.NewString()
	nobodys := "dispatch://lens/" + nobodysID
	apitest.RequireNobodysAnswer(t, "bob's chain read on hidden lens H",
		rig.LensesV2Response(url.Values{"chain": {h.Address}}, "bob"),
		rig.LensesV2Response(url.Values{"chain": {nobodys}}, "bob"),
		h.ID, nobodysID)

	apitest.RequireRefusedNaming(t, "bob's chain read on A isolated by hidden H",
		rig.LensesV2Response(url.Values{"chain": {a.Address}}, "bob"),
		http.StatusNotFound, "NOT_FOUND", a.Address)

	bobs := rig.LensesV2(url.Values{"chain": {c.Address}}, "bob")
	if len(bobs.Chains) != 1 || bobs.Chains[0].StoppedAt != nil ||
		!slices.Equal(testserver.ReadAddresses(bobs.Chains[0].Lenses), []string{c.Address, e.Address}) {
		t.Fatalf("bob's chain from C = %+v, want [C E] with stopped_at nil", bobs.Chains)
	}
	if len(bobs.Chains[0].Lenses[0].TriggeredBy) != 0 {
		t.Errorf("bob sees C.triggered_by = %v, want empty (H is hidden)", bobs.Chains[0].Lenses[0].TriggeredBy)
	}
}

func TestTheV2LensKindsReadAnswersTheStoresCatalogue(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()

	read := func(query string, trees bool) graph.LensKindsReadForTest {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/api/v2/lens-kinds"+query, nil)
		if trees {
			request.Header.Set("Dispatch-Trees", "1")
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v2/lens-kinds%s: status=%d body=%s", query, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[graph.LensKindsReadForTest](t, response)
	}

	requireStoresCatalogue := func(when string, answer graph.LensKindsReadForTest) {
		t.Helper()
		stored := storedLensKinds(t, ctx, database)
		if len(stored) == 0 || answer.Total != len(stored) || answer.Limit != answer.Total || answer.Offset != 0 {
			t.Fatalf("%s, the catalogue envelope = total:%d limit:%d offset:%d items:%d; the store holds %d kinds",
				when, answer.Total, answer.Limit, answer.Offset, len(answer.Items), len(stored))
		}
		if !reflect.DeepEqual(answer.Items, stored) {
			t.Fatalf("%s, the lens kinds differ from the store's:\n  read:   %+v\n  stored: %+v", when, answer.Items, stored)
		}
	}
	whole := read("", false)
	requireStoresCatalogue("at the start", whole)

	paged := read("?limit=3&offset=2", false)
	if paged.Total != whole.Total || paged.Limit != 3 || paged.Offset != 2 || !reflect.DeepEqual(paged.Items, whole.Items[2:5]) {
		t.Fatalf("paged lens-kinds = %+v, want slice [2:5]", paged)
	}
	empty := read("?limit=3&offset=1000", true)
	if empty.Total != whole.Total || empty.Limit != 3 || empty.Offset != 1000 || empty.Items == nil || len(empty.Items) != 0 {
		t.Fatalf("empty lens-kinds page = %+v, want the same total and a non-nil empty items slice", empty)
	}

	added := graphstore.LensKind{
		ID: "v2-kinds-test", Words: "a lens kind written after start",
		Source: "A source after start", Reference: "Section 1",
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin add lens kind: %v", err)
	}
	sourceID, err := graphstore.AddLensKind(ctx, tx, added, time.Now().UTC())
	if err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("add lens kind: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit add lens kind: %v", err)
	}

	after := read("", false)
	requireStoresCatalogue("after the add", after)
	found := false
	for _, kind := range after.Items {
		if kind.ID == added.ID {
			found = true
			if kind.Ref != "dispatch://lens_kind/"+added.ID || kind.Words != added.Words ||
				len(kind.Sources) != 1 || kind.Sources[0].ID != sourceID ||
				kind.Sources[0].Standard != added.Source || kind.Sources[0].Reference != added.Reference {
				t.Errorf("added kind read back as %+v", kind)
			}
		}
	}
	if !found {
		t.Fatalf("added lens kind %q missing from next GET /api/v2/lens-kinds", added.ID)
	}
}

func storedLensKinds(t *testing.T, ctx context.Context, database *store.Store) []graphkit.LensKindReadForTest {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select kind.id, kind.attributes->>'words', source.id, source.attributes->>'standard', source.attributes->>'reference'
		from graph_nodes kind
		join graph_edges tie on tie.from_kind = kind.kind and tie.from_id = kind.id and tie.kind = 'constrained_by'
		join graph_nodes source on source.kind = tie.to_kind and source.id = tie.to_id
		where kind.kind = $1 and kind.state = 'live'
		order by kind.id collate "C"`, graphstore.KindLensKind)
	if err != nil {
		t.Fatalf("read the stored lens kinds: %v", err)
	}
	kinds, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (graphkit.LensKindReadForTest, error) {
		var kind graphkit.LensKindReadForTest
		var source graphkit.LensKindSourceReadForTest
		err := row.Scan(&kind.ID, &kind.Words, &source.ID, &source.Standard, &source.Reference)
		kind.Ref, source.Ref = "dispatch://lens_kind/"+kind.ID, "dispatch://constraint/"+source.ID
		kind.Sources = []graphkit.LensKindSourceReadForTest{source}
		return kind, err
	})
	if err != nil {
		t.Fatalf("collect the stored lens kinds: %v", err)
	}
	return kinds
}
