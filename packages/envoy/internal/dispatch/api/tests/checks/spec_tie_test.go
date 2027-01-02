//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type tieTime struct {
	event int64
	at    time.Time
}

func (t tieTime) String() string {
	if t.event != graphstore.NoEvent {
		return "event " + strconv.FormatInt(t.event, 10)
	}
	return "no event, the database's clock at " + t.at.Format(time.RFC3339Nano)
}

func laterThan(t *testing.T, later, earlier tieTime) bool {
	t.Helper()
	if later.event == graphstore.NoEvent || earlier.event == graphstore.NoEvent {
		t.Fatalf("%s and %s are ordered by the event that wrote each, and one carries none", later, earlier)
	}
	return later.event > earlier.event
}

func versionWrittenBy(t *testing.T, database *store.Store, artifactID string, number int) tieTime {
	t.Helper()
	var written tieTime
	err := database.Pool.QueryRow(context.Background(), `
		select coalesce((
			select e.id from events e
			join artifacts a on a.id = $1::text::uuid
			where (e.issue_key = a.issue_key or e.artifact_id = a.id)
			  and (e.type = 'artifact.version' and e.payload->>'artifact_id' = $1::text and e.payload->'version'->>'number' = $2::int::text
			       or $2::int = 1 and e.type = 'artifact.created' and e.payload->'artifact'->>'id' = $1::text
			       or $2::int = 1 and e.type = 'issue.created' and e.issue_key = a.issue_key and a.is_primary)
			order by e.id desc limit 1), 0),
		       v.created_at
		from artifact_versions v where v.artifact_id = $1::text::uuid and v.number = $2::int
	`, artifactID, number).Scan(&written.event, &written.at)
	if err != nil {
		t.Fatalf("read what wrote version %d of %s: %v", number, artifactID, err)
	}
	return written
}

func textChangedAt(t *testing.T, database *store.Store, document apitest.DecisionDocument, block string) tieTime {
	t.Helper()
	var changed int
	if err := database.Pool.QueryRow(context.Background(), `
		select changed_version from document_blocks where artifact_id = $1::uuid and block_id = $2
	`, document.Id, block).Scan(&changed); err != nil {
		t.Fatalf("read the version %s's text last changed in: %v", document.Address(block), err)
	}
	return versionWrittenBy(t, database, document.Id, changed)
}

func shapedTime(tuple graphstore.Tuple) tieTime {
	return tieTime{event: tuple.SourceEvent, at: tuple.At}
}

func requireShapedBacklinks(t *testing.T, handler http.Handler, what, reference string, want ...string) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/references?limit=200&to="+url.QueryEscape(reference), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("%s: read the backlinks of %s: status=%d body=%s", what, reference, response.Code, response.Body.String())
	}
	page := apitest.DecodeBody[core.PageForTest[model.GraphEdge]](t, response)
	if page.Total != len(page.Items) {
		t.Fatalf("%s: the page of %s's backlinks holds %d of %d, want them all", what, reference, len(page.Items), page.Total)
	}
	var shaped []string
	for _, edge := range page.Items {
		if edge.Kind != graphstore.TupleShaped {
			continue
		}
		near := edge.Node.Kind + ":" + edge.Node.ID
		if edge.Block != nil {
			near = edge.Block.Kind + ":" + edge.Block.ID
		}
		shaped = append(shaped, near)
	}
	matched := len(shaped) == len(want)
	for _, near := range want {
		found := false
		for _, read := range shaped {
			found = found || read == near
		}
		matched = matched && found
	}
	if !matched {
		t.Fatalf("%s: the backlink read of %s answers %v under shaped, want %v: %s", what, reference, shaped, want, response.Body.String())
	}
	t.Logf("%s: the backlink read of %s answers %v under shaped", what, reference, shaped)
}

func textAtTheTie(t *testing.T, database *store.Store, document apitest.DecisionDocument, block string, tuple graphstore.Tuple) string {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `select number from artifact_versions where artifact_id = $1::uuid order by number`, document.Id)
	if err != nil {
		t.Fatalf("read the versions of %s: %v", document.RefKey, err)
	}
	numbers, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatalf("read the versions of %s: %v", document.RefKey, err)
	}
	held := 0
	for _, number := range numbers {
		if !laterThan(t, versionWrittenBy(t, database, document.Id, number), shapedTime(tuple)) {
			held = number
		}
	}
	if held == 0 {
		t.Fatalf("no version of %s was written by an event at or before the tuple's %d", document.RefKey, tuple.SourceEvent)
	}
	var text *string
	err = database.Pool.QueryRow(ctx, `
		select text from document_block_history
		where artifact_id = $1::uuid and block_id = $2 and version <= $3
		order by version desc limit 1
	`, document.Id, block, held).Scan(&text)
	if errors.Is(err, pgx.ErrNoRows) || text == nil {
		t.Fatalf("the store holds no text of %s at version %d, the version the tuple %d was written at", document.Address(block), held, tuple.SourceEvent)
	}
	if err != nil {
		t.Fatalf("read the text of %s at version %d: %v", document.Address(block), held, err)
	}
	return *text
}

func shapedHistory(t *testing.T, database *store.Store, address string) []graphstore.Tuple {
	t.Helper()
	history, err := graphstore.History(context.Background(), database.Pool, refs.BlockNodeKind, address, graphstore.TupleShaped)
	if err != nil {
		t.Fatalf("read the shaped history of %s: %v", address, err)
	}
	return history
}

func TestAShapedTupleTiesADecisionToEachSpecNodeItShaped(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", ":::requirement{#r1}\nOne.\n:::\n\n:::requirement{#r2}\nTwo.\n:::\n\n"+
		":::requirement{#r3}\nThree.\n:::\n\n:::requirement{#r4}\nFour.\n:::\n\n:::requirement{#r5}\nFive.\n:::\n")
	spec := apitest.ReadDecisionDocument(t, database, issue.Key, "spec")
	pointer := func(block string) string { return "dispatch://" + issue.Key + "/spec#b-" + block }

	apitest.UploadAs(t, handler, issue.Key, "asks.md", ":::ask{#a1 urgency=\"med\" multiple=\"false\" shaped=\""+pointer("r1")+" "+pointer("r4")+"\"}\n"+
		"Which transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n", "alice")
	apitest.SettleIssue(t, documents, issue.Key)
	askID := apitest.BlockAskID(t, handler, issue.Key, "a1")
	apitest.AnswerDecisionBlock(t, handler, askID, "bob", []string{"REST"}, "Plain HTTP until a client streams.", nil)
	ask := graphstore.KindAsk + ":" + askID

	agentUpload := func(what, content string) {
		t.Helper()
		path := "/api/v1/issues/" + issue.Key + "/artifacts"
		apitest.RequireAgentWrite(t, what, apitest.SessionRequest(t, handler, http.MethodPost, path, map[string]any{
			"name": "choices.md", "content": content, "actor": apitest.SessionActor(),
			"precondition": apitest.UploadBaseNamed(t, handler, path, "choices.md"),
		}), http.StatusCreated)
	}
	decision := func(id, shaped, text string) string {
		return ":::decision{#" + id + " shaped=\"" + shaped + "\"}\n" + text + "\n:::\n"
	}
	const d1Text = "REST for every service this quarter."
	agentUpload("the agent's decision", decision("d1", pointer("r1")+" "+pointer("r2")+" "+pointer("r3"), d1Text))
	choices := apitest.ReadDecisionDocument(t, database, issue.Key, "choices-md")
	d1 := refs.BlockNodeKind + ":" + choices.Address("d1")

	fourth := apitest.RequireShapedFrom(t, database, "the fourth requirement", spec.Address("r4"), ask)[ask]
	var question string
	if err := database.Pool.QueryRow(ctx, `select question from asks where id = $1::uuid`, askID).Scan(&question); err != nil {
		t.Fatalf("read the question of the ask at the tie's near end: %v", err)
	}
	answer, stated, err := graphstoretest.CurrentValue(ctx, database.Pool, graphstore.KindAsk, askID, graphstore.TupleAnswer)
	if err != nil || !stated || question != "Which transport?" || answer != "Plain HTTP until a client streams." {
		t.Fatalf("the ask at the tie's near end holds the question %q and the answer %q (stated %t, %v), want the question and bob's answer",
			question, answer, stated, err)
	}
	selection, stated, err := graphstoretest.CurrentValue(ctx, database.Pool, graphstore.KindAsk, askID, graphstore.TupleSelected)
	var selected []string
	if err == nil && stated {
		err = json.Unmarshal([]byte(selection), &selected)
	}
	if err != nil || !stated || len(selected) != 1 || selected[0] != "REST" {
		t.Fatalf("the ask at the tie's near end holds the selection %q (stated %t, %v), want bob's, [\"REST\"]", selection, stated, err)
	}
	requireShapedBacklinks(t, handler, "the fourth requirement", pointer("r4"), ask)

	first := apitest.RequireShapedFrom(t, database, "the first requirement", spec.Address("r1"), ask, d1)
	requireShapedBacklinks(t, handler, "the first requirement", pointer("r1"), ask, d1)
	tie := first[d1]

	changedBefore := textChangedAt(t, database, spec, "r1")
	if !laterThan(t, shapedTime(tie), changedBefore) {
		t.Fatalf("the tie's own time %s is not later than the text-change time %s of the requirement it shaped", shapedTime(tie), changedBefore)
	}
	untouched := testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "replace", "find": "Five.", "with": "Five, reworded."}})
	if held := apitest.RequireShapedFrom(t, database, "after a version that left the first requirement alone", spec.Address("r1"), ask, d1); held[d1].Seq != tie.Seq || held[ask].Seq != first[ask].Seq {
		t.Fatalf("after a version that left the first requirement alone the store states %s into it, want the tuples %s it held before",
			apitest.TuplesText([]graphstore.Tuple{held[ask], held[d1]}), apitest.TuplesText([]graphstore.Tuple{first[ask], tie}))
	}
	if changed := textChangedAt(t, database, spec, "r1"); changed != changedBefore {
		t.Fatalf("version %d left the first requirement's text alone and moved its text-change time from %s to %s", untouched.Number, changedBefore, changed)
	}
	rewritten := testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "replace", "find": "One.", "with": "One, rewritten."}})
	if held := apitest.RequireShapedFrom(t, database, "after a version that rewrote the first requirement", spec.Address("r1"), ask, d1); held[d1].Seq != tie.Seq || held[ask].Seq != first[ask].Seq {
		t.Fatalf("after a version that rewrote the first requirement the store states %s into it, want the tuples %s it held before",
			apitest.TuplesText([]graphstore.Tuple{held[ask], held[d1]}), apitest.TuplesText([]graphstore.Tuple{first[ask], tie}))
	}
	changedAfter := textChangedAt(t, database, spec, "r1")
	if want := versionWrittenBy(t, database, spec.Id, rewritten.Number); changedAfter != want || !laterThan(t, changedAfter, shapedTime(tie)) {
		t.Fatalf("version %d rewrote the first requirement, and its text-change time reads %s against the tie's own %s, want %s, the version's own and later than the tie",
			rewritten.Number, changedAfter, shapedTime(tie), want)
	}
	t.Logf("the first requirement's text changed at %s, after the tie's %s: the shaped text changed since the decision", changedAfter, shapedTime(tie))

	covered := versionWrittenBy(t, database, spec.Id, untouched.Number)
	if laterThan(t, shapedTime(tie), covered) {
		t.Fatalf("the tie's own time %s is later than %s, which wrote version %d the decision covers", shapedTime(tie), covered, untouched.Number)
	}
	agentUpload("the agent's later decision", decision("d1", pointer("r1")+" "+pointer("r2")+" "+pointer("r3"), d1Text)+"\n"+
		decision("d2", pointer("r1"), "gRPC for the streaming service."))
	d2 := refs.BlockNodeKind + ":" + choices.Address("d2")
	later := apitest.RequireShapedFrom(t, database, "the first requirement after a later decision", spec.Address("r1"), ask, d1, d2)[d2]
	if !laterThan(t, shapedTime(later), covered) {
		t.Fatalf("the later decision's tie carries %s, no later than %s, which wrote version %d: that version would hold a tie written after it",
			shapedTime(later), covered, untouched.Number)
	}

	testserver.EditSpec(t, handler, issue.Key, []map[string]any{{"op": "delete", "block": "r4"}})
	if changed := textChangedAt(t, database, spec, "r1"); changed != changedAfter {
		t.Fatalf("the version that deleted the fourth requirement left the first one's text alone and moved its text-change time from %s to %s",
			changedAfter, changed)
	}
	if held := apitest.RequireShapedFrom(t, database, "after the fourth requirement went", spec.Address("r4"), ask)[ask]; held.Seq != fourth.Seq {
		t.Fatalf("after the fourth requirement went the store states %s into it, want the ask's tie %s still asserted", apitest.TuplesText([]graphstore.Tuple{held}), apitest.TuplesText([]graphstore.Tuple{fourth}))
	}
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, refs.BlockNodeKind, spec.Address("r4"))
	if err != nil || !held || node.State != graphstore.StateGone {
		t.Fatalf("the fourth requirement's node is held %t in the state %q (%v), want it gone", held, node.State, err)
	}
	if text := textAtTheTie(t, database, spec, "r4", fourth); !strings.Contains(text, "Four.") {
		t.Fatalf("the store holds the fourth requirement's text %q at the version its tie was written at, want the words it had then, Four.", text)
	}

	for _, requirement := range []string{"r1", "r2", "r3"} {
		requireShapedFromIncluding(t, database, "before the move", spec.Address(requirement), d1)
	}
	shapedBefore := shapedHistory(t, database, choices.Address("d1"))
	agentUpload("the move of the agent's decision", "::::callout{#c1 kind=\"note\"}\n"+
		decision("d1", pointer("r1")+" "+pointer("r2")+" "+pointer("r3"), d1Text)+"::::\n\n"+decision("d2", pointer("r1"), "gRPC for the streaming service."))
	parents := apitest.CurrentTies(t, database, choices.Address("d1"), graphstore.TuplePartOf)
	if len(parents) != 1 || parents[0].ToKind != refs.BlockNodeKind || parents[0].ToID != choices.Address("c1") {
		t.Fatalf("after the move d1 states the part_of %s, want one, to the callout %s", apitest.TuplesText(parents), choices.Address("c1"))
	}
	for _, requirement := range []string{"r1", "r2", "r3"} {
		requireShapedFromIncluding(t, database, "after the move", spec.Address(requirement), d1)
	}
	if moved := shapedHistory(t, database, choices.Address("d1")); len(moved) != len(shapedBefore) {
		t.Fatalf("the move wrote shaped tuples: d1's shaped history is %s, and was %s before it", apitest.TuplesText(moved), apitest.TuplesText(shapedBefore))
	}
	partOfBefore, err := graphstore.History(ctx, database.Pool, refs.BlockNodeKind, choices.Address("d1"), graphstore.TuplePartOf)
	if err != nil {
		t.Fatalf("read d1's part_of history: %v", err)
	}
	agentUpload("the retarget of the agent's decision", "::::callout{#c1 kind=\"note\"}\n"+
		decision("d1", pointer("r1")+" "+pointer("r5")+" "+pointer("r3"), d1Text)+"::::\n\n"+decision("d2", pointer("r1"), "gRPC for the streaming service."))
	if into := apitest.ShapedInto(t, database, spec.Address("r2")); len(into) != 0 {
		t.Fatalf("after the retarget the store states %s into the second requirement, want d1's tie to it retracted", apitest.TuplesText(into))
	}
	apitest.RequireShapedFrom(t, database, "the fifth requirement after the retarget", spec.Address("r5"), d1)
	partOfAfter, err := graphstore.History(ctx, database.Pool, refs.BlockNodeKind, choices.Address("d1"), graphstore.TuplePartOf)
	if err != nil {
		t.Fatalf("read d1's part_of history: %v", err)
	}
	if parents := apitest.CurrentTies(t, database, choices.Address("d1"), graphstore.TuplePartOf); len(partOfAfter) != len(partOfBefore) ||
		len(parents) != 1 || parents[0].ToID != choices.Address("c1") {
		t.Fatalf("the retarget wrote part_of tuples: d1's part_of history is %s and was %s, and it states the part_of %s, want the callout %s its move gave it",
			apitest.TuplesText(partOfAfter), apitest.TuplesText(partOfBefore), apitest.TuplesText(parents), choices.Address("c1"))
	}
}

func requireShapedFromIncluding(t *testing.T, database *store.Store, what, address, near string) {
	t.Helper()
	held := apitest.ShapedInto(t, database, address)
	count := 0
	for _, tuple := range held {
		if tuple.FromKind+":"+tuple.FromID == near {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("%s: the store states the shaped tuples %s into %s, want one from %s", what, apitest.TuplesText(held), address, near)
	}
}
