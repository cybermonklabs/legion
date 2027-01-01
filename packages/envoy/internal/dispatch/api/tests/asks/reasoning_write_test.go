//go:build testhooks

package asks_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// If this test fails because it is brittle, delete it.
func TestTheReasoningWriteStatesTheWriterItsRecordNames(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "RSN", "Reasoned work", "# Spec\n\nA passage.")
	var project string
	if err := database.Pool.QueryRow(ctx, `select project_key from issues where key = $1`, issue.Key).Scan(&project); err != nil {
		t.Fatalf("read the issue's project: %v", err)
	}
	bobsToken := testserver.PersonalTokenOwnedBy(t, database, "bob")
	eventsBefore := apitest.CountRows(t, database, `select count(*) from events`)

	actorsOf := func(t *testing.T, header, value, session string) (proving, recorded model.Actor) {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+issue.Key+"/lenses", nil)
		request.Header.Set(header, value)
		proving, human, err := api.ServerOptionalActorForTest(served, request)
		if err != nil {
			t.Fatalf("resolve the caller: %v", err)
		}
		var supplied *model.Actor
		if session != "" {
			supplied = &model.Actor{Kind: "session", ID: session}
		}
		recorded, err = api.ServerRecordedActorForTest(served, request, proving, human, supplied)
		if err != nil {
			t.Fatalf("resolve the recorded actor: %v", err)
		}
		return proving, recorded
	}
	write := func(t *testing.T, proving, recorded model.Actor, nodes ...issuekit.ReasoningNodeForTest) ([]graphstore.Node, error) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the write: %v", err)
		}
		defer tx.Rollback(ctx)
		written, err := issuekit.WriteReasoningNodesForTest(ctx, tx, *issuekit.NewReasoningWriteForTest(issuekit.ReasoningWriteFieldsForTest{
			ReasoningCaller: *issuekit.NewReasoningCallerForTest(core.ReasoningCallerFieldsForTest{Proving: proving, Recorded: recorded}), Issue: issue.Key, At: time.Now().UTC(), Nodes: nodes,
		}))
		if err != nil {
			return nil, err
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the write: %v", err)
		}
		return written, nil
	}
	lens := func(visibility string, kinds ...string) issuekit.ReasoningNodeForTest {
		id := uuid.NewString()
		node := *issuekit.NewReasoningNodeForTest(core.ReasoningNodeFieldsForTest{
			Kind: graphstore.KindLens, Id: id, Visibility: visibility,
			ParentKind: graphstore.KindIssue, ParentID: issue.Key,
		})
		for _, kind := range kinds {
			(*issuekit.ReasoningNodeTuplesForTest(&node)) = append((*issuekit.ReasoningNodeTuplesForTest(&node)), graphstore.Tuple{
				FromKind: graphstore.KindLens, FromID: id, Kind: graphstore.TupleHasKind, ToKind: graphstore.KindLensKind, ToID: kind,
			})
		}
		return node
	}
	requireNode := func(t *testing.T, kind, id, visibility string, madeBy model.Actor) graphstore.Node {
		t.Helper()
		node, found, err := graphstore.ReadAnyNode(ctx, database.Pool, kind, id)
		if err != nil || !found {
			t.Fatalf("read %s/%s: found %t, %v", kind, id, found, err)
		}
		if node.Project != project || node.Parties != nil || node.State != graphstore.StateLive || node.Visibility != visibility {
			t.Errorf("%s/%s is %s, %s, in project %q between %v; want live, %s, in %q between none",
				kind, id, node.State, node.Visibility, node.Project, node.Parties, visibility, project)
		}
		if !node.MadeBy.SameCredential(madeBy) {
			t.Errorf("%s/%s is made by %+v, want %+v", kind, id, node.MadeBy, madeBy)
		}
		return node
	}
	requireNothingStored := func(t *testing.T, kind, id string) {
		t.Helper()
		if stored := apitest.CountRows(t, database, `
			select (select count(*) from graph_nodes where kind = $1 and id = $2)
			     + (select count(*) from graph_tuples where (from_kind = $1 and from_id = $2) or (to_kind = $1 and to_id = $2))`,
			kind, id); stored != 0 {
			t.Errorf("the store holds %d rows and tuples of the refused %s/%s, want none", stored, kind, id)
		}
	}
	requireRefusal := func(t *testing.T, err error, status int, code string, names ...string) {
		t.Helper()
		if err == nil {
			t.Fatalf("the write was taken, want %d %s", status, code)
		}
		recorder := httptest.NewRecorder()
		api.ServerWriteHandlerErrorForTest(served, recorder, nil, err)
		body := apitest.DecodeBody[core.ErrorBodyForTest](t, recorder)
		if recorder.Code != status || body.Code != code || !graphstoretest.NamesAsAWord(body.Error, names...) {
			t.Errorf("the refusal answers %d %s %q, want %d %s naming %q", recorder.Code, body.Code, body.Error, status, code, names)
		}
	}

	t.Run("a project lens and its finding on a cookie", func(t *testing.T) {
		proving, recorded := actorsOf(t, "X-Dispatch-User", "alice", "")
		node := lens("", "trade-off")
		findingID := graphstore.KindLens + "/" + issuekit.ReasoningNodeIdForTest(&node) + "#first"
		finding := *issuekit.NewReasoningNodeForTest(core.ReasoningNodeFieldsForTest{
			Kind: "block", Id: findingID, ParentKind: graphstore.KindLens, ParentID: issuekit.ReasoningNodeIdForTest(&node),
			Tuples: []graphstore.Tuple{{FromKind: "block", FromID: findingID,
				Kind: "text", ToKind: graphstore.KindValue, ToID: "The first finding."}},
		})
		written, err := write(t, proving, recorded, node, finding)
		if err != nil {
			t.Fatalf("write the lens: %v", err)
		}
		if len(written) != 2 || written[0].ID != issuekit.ReasoningNodeIdForTest(&node) || written[1].ID != issuekit.ReasoningNodeIdForTest(&finding) {
			t.Fatalf("the write answers %+v, want the lens and its finding", written)
		}
		requireNode(t, graphstore.KindLens, issuekit.ReasoningNodeIdForTest(&node), graphstore.VisibilityProject, recorded)
		requireNode(t, "block", issuekit.ReasoningNodeIdForTest(&finding), graphstore.VisibilityProject, recorded)
		requireFarEnds(t, database, graphstore.KindLens, issuekit.ReasoningNodeIdForTest(&node), graphstore.TuplePartOf, "issue/"+issue.Key)
		requireFarEnds(t, database, graphstore.KindLens, issuekit.ReasoningNodeIdForTest(&node), graphstore.TupleHasKind, "lens_kind/trade-off")
		requireFarEnds(t, database, "block", issuekit.ReasoningNodeIdForTest(&finding), graphstore.TuplePartOf, "lens/"+issuekit.ReasoningNodeIdForTest(&node))
		requireFarEnds(t, database, graphstore.KindLens, issuekit.ReasoningNodeIdForTest(&node), graphstore.TupleAuthoredBy, "person/alice")
		requireFarEnds(t, database, "block", issuekit.ReasoningNodeIdForTest(&finding), graphstore.TupleAuthoredBy, "person/alice")
		if !nodeHeld(t, database, graphstore.KindPerson, "alice") {
			t.Error("the write states alice's authored_by and holds no node of her")
		}
	})

	t.Run("a project lens on a personal token", func(t *testing.T) {
		const session = "session-bob-0001"
		proving, recorded := actorsOf(t, "Authorization", "Bearer "+bobsToken, session)
		if nodeHeld(t, database, graphstore.KindSession, session) {
			t.Fatalf("the store holds the session %s before any write of it", session)
		}
		node := lens("", "trade-off")
		if _, err := write(t, proving, recorded, node); err != nil {
			t.Fatalf("write the lens: %v", err)
		}
		made := requireNode(t, graphstore.KindLens, issuekit.ReasoningNodeIdForTest(&node), graphstore.VisibilityProject, recorded)
		if made.MadeBy.ID != session || made.MadeBy.Owner == nil || *made.MadeBy.Owner != "bob" {
			t.Errorf("the lens is made by %+v, want session %s of bob's token", made.MadeBy, session)
		}
		requireFarEnds(t, database, graphstore.KindLens, issuekit.ReasoningNodeIdForTest(&node), graphstore.TupleAuthoredBy, "session/"+session)
		if !nodeHeld(t, database, graphstore.KindSession, session) {
			t.Errorf("the write states the lens's authored_by to %s and holds no node of it", session)
		}
	})

	t.Run("an author-only lens on a personal token", func(t *testing.T) {
		proving, recorded := actorsOf(t, "Authorization", "Bearer "+bobsToken, "session-bob-0002")
		if nodeHeld(t, database, graphstore.KindPerson, "bob") {
			t.Fatal("the store holds bob's node before any write of his")
		}
		node := lens(graphstore.VisibilityAuthor, "trade-off")
		if _, err := write(t, proving, recorded, node); err != nil {
			t.Fatalf("write the lens: %v", err)
		}
		made := requireNode(t, graphstore.KindLens, issuekit.ReasoningNodeIdForTest(&node), graphstore.VisibilityAuthor, proving)
		if made.MadeBy.ID != "" || made.MadeBy.Owner == nil || *made.MadeBy.Owner != "bob" {
			t.Errorf("the author-only lens is made by %+v, want bob's token", made.MadeBy)
		}
		requireFarEnds(t, database, graphstore.KindLens, issuekit.ReasoningNodeIdForTest(&node), graphstore.TupleAuthoredBy, "person/bob")
		if !nodeHeld(t, database, graphstore.KindPerson, "bob") {
			t.Error("the write states the lens's authored_by to bob and holds no node of him")
		}
	})

	t.Run("author on the shared bearer", func(t *testing.T) {
		proving, recorded := actorsOf(t, "Authorization", "Bearer agent-token", "session-shared-0001")
		node := lens(graphstore.VisibilityAuthor, "trade-off")
		_, err := write(t, proving, recorded, node)
		requireRefusal(t, err, http.StatusForbidden, "AUTHOR_NAMES_NOBODY")
		requireNothingStored(t, graphstore.KindLens, issuekit.ReasoningNodeIdForTest(&node))
	})

	t.Run("a project lens on the shared bearer", func(t *testing.T) {
		const session = "session-shared-0002"
		proving, recorded := actorsOf(t, "Authorization", "Bearer agent-token", session)
		if nodeHeld(t, database, graphstore.KindSession, session) {
			t.Fatalf("the store holds the session %s before any write of it", session)
		}
		node := lens("", "trade-off")
		if _, err := write(t, proving, recorded, node); err != nil {
			t.Fatalf("write the lens: %v", err)
		}
		made := requireNode(t, graphstore.KindLens, issuekit.ReasoningNodeIdForTest(&node), graphstore.VisibilityProject, recorded)
		if made.MadeBy.Kind != "session" || made.MadeBy.ID != session {
			t.Errorf("the lens is made by %+v, want the session %s its body names", made.MadeBy, session)
		}
		requireFarEnds(t, database, graphstore.KindLens, issuekit.ReasoningNodeIdForTest(&node), graphstore.TupleAuthoredBy, "session/"+session)
		if !nodeHeld(t, database, graphstore.KindSession, session) {
			t.Errorf("the write states the lens's authored_by to %s and holds no node of it", session)
		}
		if graphstore.ProvesAuthor(made.MadeBy) {
			t.Errorf("the shared bearer's lens, made by %+v, proves an author", made.MadeBy)
		}
	})

	t.Run("the pointers a request states", func(t *testing.T) {
		proving, recorded := actorsOf(t, "X-Dispatch-User", "alice", "")
		strayKind := lens("")
		(*issuekit.ReasoningNodeTuplesForTest(&strayKind)) = []graphstore.Tuple{{
			FromKind: graphstore.KindLens, FromID: issuekit.ReasoningNodeIdForTest(&strayKind), Kind: graphstore.TupleHasKind,
			ToKind: graphstore.KindConstraint, ToID: uuid.NewString(),
		}}
		_, err := write(t, proving, recorded, strayKind)
		requireRefusal(t, err, http.StatusBadRequest, "INVALID_POINTER",
			graphstore.TupleHasKind, graphstore.KindLens, graphstore.KindConstraint, graphstore.KindLensKind)
		requireNothingStored(t, graphstore.KindLens, issuekit.ReasoningNodeIdForTest(&strayKind))

		twoKinds := lens("", "trade-off", "inversion")
		_, err = write(t, proving, recorded, twoKinds)
		requireRefusal(t, err, http.StatusConflict, "POINTER_ALREADY_ASSERTED")
		if !errors.Is(err, graphstore.ErrLensKindAsserted) {
			t.Errorf("a lens of two kinds is refused %v, want graphstore.ErrLensKindAsserted and not the 409 of a pre-mortem's kept kind", err)
		}
		requireNothingStored(t, graphstore.KindLens, issuekit.ReasoningNodeIdForTest(&twoKinds))
	})

	t.Run("each attribute a row carries is a value tuple of its node", func(t *testing.T) {
		proving, recorded := actorsOf(t, "X-Dispatch-User", "alice", "")
		premortem := lens("", graphstore.LensKindPreMortem)
		(*issuekit.ReasoningNodeAttributesForTest(&premortem)) = graphstore.LensAttributes{Verdict: "Ship it with the index built first."}
		risk := *issuekit.NewReasoningNodeForTest(core.ReasoningNodeFieldsForTest{
			Kind: graphstore.KindRisk, Id: uuid.NewString(), ParentKind: graphstore.KindLens, ParentID: issuekit.ReasoningNodeIdForTest(&premortem),
			Attributes: graphstore.RiskAttributes{
				Heading:      "The migration locks the table.",
				EarlyWarning: "Writes queue behind the build.",
				Prevention:   "Build the index concurrently.",
			},
		})
		standard := *issuekit.NewReasoningNodeForTest(core.ReasoningNodeFieldsForTest{
			Kind: graphstore.KindConstraint, Id: uuid.NewString(), ParentKind: graphstore.KindIssue, ParentID: issue.Key,
			Attributes: graphstore.ConstraintAttributes{Standard: "RFC 9110", Reference: "section 15.5.20"},
		})
		measured := *issuekit.NewReasoningNodeForTest(core.ReasoningNodeFieldsForTest{
			Kind: graphstore.KindConstraint, Id: uuid.NewString(), ParentKind: graphstore.KindIssue, ParentID: issue.Key,
			Attributes: graphstore.ConstraintAttributes{
				Measurement: "p95 read latency", Value: "120 ms", TakenWhere: "the staging pod",
			},
		})
		findingID := graphstore.KindLens + "/" + issuekit.ReasoningNodeIdForTest(&premortem) + "#held"
		finding := *issuekit.NewReasoningNodeForTest(core.ReasoningNodeFieldsForTest{
			Kind: "block", Id: findingID, ParentKind: graphstore.KindLens, ParentID: issuekit.ReasoningNodeIdForTest(&premortem),
			Tuples: []graphstore.Tuple{{FromKind: "block", FromID: findingID,
				Kind: graphstore.AttributeText, ToKind: graphstore.KindValue, ToID: "The index is the risk."}},
		})
		if _, err := write(t, proving, recorded, premortem, risk, standard, measured, finding); err != nil {
			t.Fatalf("write the reasoning nodes: %v", err)
		}
		for _, written := range []struct {
			node   issuekit.ReasoningNodeForTest
			values map[string]string
		}{
			{premortem, map[string]string{graphstore.AttributeVerdict: "Ship it with the index built first."}},
			{risk, map[string]string{
				graphstore.AttributeHeading:      "The migration locks the table.",
				graphstore.AttributeEarlyWarning: "Writes queue behind the build.",
				graphstore.AttributePrevention:   "Build the index concurrently.",
			}},
			{standard, map[string]string{graphstore.AttributeStandard: "RFC 9110", graphstore.AttributeReference: "section 15.5.20"}},
			{measured, map[string]string{
				graphstore.AttributeMeasurement: "p95 read latency", graphstore.AttributeValue: "120 ms",
				graphstore.AttributeTakenWhere: "the staging pod",
			}},
			{finding, map[string]string{graphstore.AttributeText: "The index is the risk."}},
		} {
			node := written.node
			stored, found, err := graphstore.ReadAnyNode(ctx, database.Pool, issuekit.ReasoningNodeKindForTest(&node), issuekit.ReasoningNodeIdForTest(&node))
			if err != nil || !found {
				t.Fatalf("read %s/%s: found %t, %v", issuekit.ReasoningNodeKindForTest(&node), issuekit.ReasoningNodeIdForTest(&node), found, err)
			}
			if issuekit.ReasoningNodeKindForTest(&node) != "block" && stored.Attributes != (*issuekit.ReasoningNodeAttributesForTest(&node)) {
				t.Errorf("%s/%s's row carries %+v, want %+v", issuekit.ReasoningNodeKindForTest(&node), issuekit.ReasoningNodeIdForTest(&node), stored.Attributes, (*issuekit.ReasoningNodeAttributesForTest(&node)))
			}
			for attribute, value := range written.values {
				history, err := graphstore.History(ctx, database.Pool, issuekit.ReasoningNodeKindForTest(&node), issuekit.ReasoningNodeIdForTest(&node), attribute)
				if err != nil {
					t.Fatalf("read the history of %s on %s/%s: %v", attribute, issuekit.ReasoningNodeKindForTest(&node), issuekit.ReasoningNodeIdForTest(&node), err)
				}
				if len(history) != 1 || history[0].ToKind != graphstore.KindValue || history[0].ToID != value ||
					!history[0].Asserted || !history[0].Who.SameCredential(recorded) || history[0].SourceEvent != graphstore.NoEvent {
					t.Errorf("the history of %s on %s/%s is %+v, want one asserted value %q by the node's writer at the sentinel",
						attribute, issuekit.ReasoningNodeKindForTest(&node), issuekit.ReasoningNodeIdForTest(&node), history, value)
				}
			}
		}
	})

	t.Run("an append of a pointer the node holds writes nothing", func(t *testing.T) {
		proving, recorded := actorsOf(t, "X-Dispatch-User", "alice", "")
		trigger, triggered := lens("", "trade-off"), lens("", "inversion")
		if _, err := write(t, proving, recorded, trigger, triggered); err != nil {
			t.Fatalf("write the two lenses: %v", err)
		}
		pointer := graphstore.Tuple{
			FromKind: graphstore.KindLens, FromID: issuekit.ReasoningNodeIdForTest(&triggered), Kind: graphstore.TupleTriggeredBy,
			ToKind: graphstore.KindLens, ToID: issuekit.ReasoningNodeIdForTest(&trigger), At: time.Now().UTC(), Who: recorded, SourceEvent: graphstore.NoEvent, Asserted: true,
		}
		for attempt := range 2 {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin append %d: %v", attempt+1, err)
			}
			if err := issuekit.WriteReasoningPointerForTest(store.WithRun(ctx, uuid.NewString()), tx, *issuekit.NewReasoningPointerForTest(core.ReasoningPointerFieldsForTest{Issue: issue.Key, Action: issuekit.PointerAppendForTest, Pointer: pointer})); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("append %d of the triggered_by: %v", attempt+1, err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit append %d: %v", attempt+1, err)
			}
		}
		history, err := graphstore.History(ctx, database.Pool, graphstore.KindLens, issuekit.ReasoningNodeIdForTest(&triggered), graphstore.TupleTriggeredBy)
		if err != nil {
			t.Fatalf("read the triggered_by history: %v", err)
		}
		changed, err := graphstore.History(ctx, database.Pool, graphstore.KindLens, issuekit.ReasoningNodeIdForTest(&triggered), graphstore.TupleChangedByRun)
		if err != nil {
			t.Fatalf("read the changed_by_run history: %v", err)
		}
		if len(history) != 1 || len(changed) != 1 {
			t.Errorf("two appends of one triggered_by left %d triggered_by and %d changed_by_run tuples, want one of each: %+v %+v",
				len(history), len(changed), history, changed)
		}
		requireFarEnds(t, database, graphstore.KindLens, issuekit.ReasoningNodeIdForTest(&triggered), graphstore.TupleTriggeredBy, "lens/"+issuekit.ReasoningNodeIdForTest(&trigger))
	})

	if eventsAfter := apitest.CountRows(t, database, `select count(*) from events`); eventsAfter != eventsBefore {
		t.Errorf("the reasoning writes appended %d events, want none", eventsAfter-eventsBefore)
	}
}

func requireFarEnds(t *testing.T, database *store.Store, kind, id, tupleKind string, want ...string) {
	t.Helper()
	if ends := apitest.FarEnds(t, database, kind, id, tupleKind); strings.Join(ends, " ") != strings.Join(want, " ") {
		t.Errorf("%s/%s holds %s %v, want %v", kind, id, tupleKind, ends, want)
	}
}

func nodeHeld(t *testing.T, database *store.Store, kind, id string) bool {
	t.Helper()
	_, found, err := graphstore.ReadAnyNode(context.Background(), database.Pool, kind, id)
	if err != nil {
		t.Fatalf("read %s/%s: %v", kind, id, err)
	}
	return found
}
