//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type closeRoute int

const (
	patchRoute closeRoute = iota
	stateRoute
)

func (r closeRoute) send(t *testing.T, handler http.Handler, issue, status string) *httptest.ResponseRecorder {
	t.Helper()
	if r == stateRoute {
		return apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issue), map[string]string{"state": status}, "alice")
	}
	return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"status": status}, "alice")
}

const (
	questionBlock          = "block"
	copyBlock              = "copy"
	copyBehindIndex        = "copy behind the index"
	copyIndexedUnreadable  = "copy indexed while unreadable"
	copyDuringClose        = "copy written during the close"
	copyAfterFirstPass     = "copy stored after the first pass"
	copyOwed               = "copy that the close settles"
	copyBeforeLostSource   = "copy before the source that lost its block"
	lostSource             = "source that lost its block"
	copyAfterLostSource    = "copy after the source that lost its block"
	answeredSource         = "question answered just before the close"
	copyOfAnswered         = "copy of a question answered just before the close"
	newQuestionElsewhere   = "new question stored by the second process"
	retiredOwed            = "retired with work owed"
	owesNothing            = "owes nothing"
	newQuestionHeld        = "new question held here"
	newQuestionPastTheEnd  = "new question reached after the limit"
	failsToOpen            = "fails to open"
	closeSettleBudget      = 10 * time.Second
	heldQuestionPersistsIn = 5 * time.Second
)

var closeCases = []string{
	copyBeforeLostSource, questionBlock, lostSource, copyBlock, copyBehindIndex, copyIndexedUnreadable, copyDuringClose, copyAfterFirstPass,
	copyOwed, copyAfterLostSource, answeredSource, copyOfAnswered, newQuestionElsewhere, retiredOwed, owesNothing, newQuestionHeld, newQuestionPastTheEnd,
}

func question(id, words string) string {
	return fmt.Sprintf(":::ask{#%s urgency=\"med\" multiple=\"false\"}\n%s\n\n- Yes: Now.\n- No: Later.\n:::\n", id, words)
}

type closeHooks struct {
	docs.API
	afterFirstPass, duringWrite func()
	firstPass, write            sync.Once
	preparations                atomic.Int32
	afterPreparation            func()
	holdSettlementOf            string
	budgetEnds                  time.Time
	closes                      atomic.Bool
	closeRead                   chan struct{}
}

func (h *closeHooks) holdUntilTheCloseIsRead(t *testing.T) {
	if !h.closes.Load() {
		return
	}
	select {
	case <-h.closeRead:
	case <-t.Context().Done():
	}
}

func (h *closeHooks) SettleIssueDocuments(ctx context.Context, issueKey string) error {
	h.budgetEnds = time.Now().Add(closeSettleBudget)
	err := h.API.SettleIssueDocuments(ctx, issueKey)
	if h.afterFirstPass != nil {
		h.firstPass.Do(h.afterFirstPass)
	}
	return err
}

func (h *closeHooks) PrepareIssueClose(ctx context.Context, issueKey string, deferred []docs.CloseSnapshot) error {
	err := h.API.PrepareIssueClose(ctx, issueKey, deferred)
	if h.preparations.Add(1) == 2 && h.afterPreparation != nil {
		h.afterPreparation()
	}
	return err
}

func (h *closeHooks) WriteIssueAskStates(ctx context.Context, issueKey string, asks []asks.Ask, actor model.Actor, late *docs.LateStates, copies docs.CopyWrite) error {
	err := h.API.WriteIssueAskStates(ctx, issueKey, asks, actor, late, copies)
	if err == nil && h.duringWrite != nil {
		h.write.Do(h.duringWrite)
	}
	if err == nil {
		h.closes.Store(true)
	}
	return err
}

type closeRig struct {
	database        *store.Store
	hooks           *closeHooks
	handler, other  http.Handler
	closing, second *docs.Service
	issue           string
	cases           map[string]string
	documents       []string
	storedAtClose   int
}

func newCloseRig(t *testing.T) *closeRig {
	t.Helper()
	rig := &closeRig{hooks: &closeHooks{closeRead: make(chan struct{})}, cases: map[string]string{}}
	deps := docs.Deps{TestHooks: true, Settle: time.Hour, IssueSettleBudget: closeSettleBudget, CloseMargin: apitest.PastTheRun}
	rig.handler, rig.database = testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		here := deps
		here.Store, here.Identity = database, apitest.HeaderIdentity(database)
		rig.closing = docs.New(here)
		rig.closing.AfterSettleLockForTest(func(room string) {
			if room == rig.hooks.holdSettlementOf {
				testwait.Span(t, time.Until(rig.hooks.budgetEnds)+time.Second, "the pass ends its budget by the clock while this document settles")
			}
			rig.hooks.holdUntilTheCloseIsRead(t)
		})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), rig.closing) })
		rig.hooks.API = rig.closing
		return rig.hooks
	})
	deps.Identity = apitest.HeaderIdentity(rig.database)
	rig.other, rig.second = otherProcess(t, storetest.SecondProcess(t, rig.database), deps)
	rig.second.AfterSettleLockForTest(func(string) { rig.hooks.holdUntilTheCloseIsRead(t) })
	apitest.RunDocumentRoomSync(t, rig.database, rig.closing)
	apitest.RunDocumentRoomSync(t, rig.database, rig.second)
	return rig
}

func (r *closeRig) createDocuments(t *testing.T, cases []string) {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, r.other, "TEST", "A close with work owed", "Context\n")
	r.issue, r.documents = issue.Key, []string{issue.PrimaryArtifactID}
	for index := range len(cases) - 1 {
		document := testserver.UploadIssueDocument(t, r.other, issue.Key, fmt.Sprintf("document-%02d.md", index), "Context\n")
		r.documents = append(r.documents, document.ID)
	}
	slices.Sort(r.documents)
	for index, name := range cases {
		r.cases[name] = r.documents[index]
	}
}

func insertAtTheEnd(t *testing.T, handler http.Handler, document, markdown string) *httptest.ResponseRecorder {
	t.Helper()
	return edit(t, handler, document, map[string]string{"op": "insert", "after": "end", "markdown": markdown})
}

func deleteText(t *testing.T, handler http.Handler, document, text string) *httptest.ResponseRecorder {
	t.Helper()
	return edit(t, handler, document, map[string]string{"op": "delete", "find": text})
}

func edit(t *testing.T, handler http.Handler, document string, op map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/edits", map[string]any{
		"actor": apitest.SessionActor(), "ops": []map[string]string{op},
	})
}

func (r *closeRig) write(t *testing.T, markdown string, cases ...string) {
	t.Helper()
	for _, name := range cases {
		document, here := r.cases[name]
		if !here {
			continue
		}
		apitest.RequireTaken(t, "write "+name, insertAtTheEnd(t, r.other, document, markdown), http.StatusOK)
	}
}

func (r *closeRig) typed(t *testing.T, name, markdown string) {
	t.Helper()
	stored := apitest.StoredUpdateCount(t, r.database, r.cases[name])
	typeBlocks(t, r.second, r.cases[name], markdown, true)
	apitest.AwaitStoredUpdates(t, r.database, r.cases[name], stored+1)
	apitest.AwaitOwedSettlement(t, r.database, r.cases[name])
}

func (r *closeRig) exec(t *testing.T, name, query string) {
	t.Helper()
	changed, err := r.database.Pool.Exec(context.Background(), query, r.cases[name])
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if changed.RowsAffected() == 0 {
		t.Fatalf("%s: no row changed by %s", name, query)
	}
}

const (
	mainQuestion     = "main-question"
	lostQuestion     = "lost-question"
	answeredQuestion = "answered-question"

	elsewhereQuestion = "elsewhere-question"
)

func (r *closeRig) prepare(t *testing.T, route closeRoute) {
	t.Helper()
	main, lost, answered := question(mainQuestion, "Ship it?"), question(lostQuestion, "Keep it?"), question(answeredQuestion, "Which one?")
	r.write(t, main, questionBlock)
	r.write(t, lost, lostSource)
	r.write(t, answered, answeredSource)
	apitest.SettleIssue(t, r.second, r.issue)
	r.write(t, main, copyBlock, copyBehindIndex, copyIndexedUnreadable)
	r.write(t, lost, copyBeforeLostSource, copyAfterLostSource)
	r.write(t, answered, copyOfAnswered)
	apitest.SettleIssue(t, r.second, r.issue)

	r.exec(t, copyBehindIndex, `delete from document_blocks where artifact_id = $1 and block_id = '`+mainQuestion+`'`)
	r.exec(t, copyBehindIndex, `update document_block_versions set version = null where artifact_id = $1`)
	r.exec(t, copyBehindIndex, `delete from document_indexed_versions where artifact_id = $1 and version = (select max(number) from artifact_versions where artifact_id = $1)`)
	r.exec(t, copyIndexedUnreadable, `delete from document_blocks where artifact_id = $1`)

	apitest.RemoveBlockAsABrowserDoes(t, r.second, r.cases[lostSource], lostQuestion)
	apitest.AwaitOwedSettlement(t, r.database, r.cases[lostSource])
	r.typed(t, copyOwed, main)
	r.typed(t, newQuestionElsewhere, question(elsewhereQuestion, "Asked elsewhere?"))
	r.typed(t, retiredOwed, question("question-retired", "Asked before the retirement?"))
	apitest.RetireTestDocument(t, r.database, r.cases[retiredOwed])
	if _, here := r.cases[newQuestionPastTheEnd]; here {
		r.typed(t, newQuestionPastTheEnd, question("question-past-the-end", "Asked last?"))
	}

	answer := func() {
		id := apitest.RequireBlockAsk(t, r.other, r.issue, r.cases[answeredSource], answeredQuestion)
		apitest.RequireTaken(t, "answer the question before the close", apitest.DispatchRequest(t, r.other, http.MethodPost, "/api/v1/asks/"+id+"/answer",
			map[string]any{"selected": []string{"Yes"}, "text": decisionAnswer, "expected_edited_at": testserver.ReadBlockAsk(t, r.other, id).EditedAt}, "alice"), http.StatusOK)
	}
	r.hooks.duringWrite = func() {
		r.storedAtClose = apitest.StoredUpdateCount(t, r.database, r.cases[copyDuringClose])
		typeUnstored(t, r.second, r.cases[copyDuringClose], main, "Ship it?")
	}
	storeCopy := func() {
		r.typed(t, copyAfterFirstPass, main)
		if blocks := r.count(t, `select count(*) from document_blocks where artifact_id = $1 and block_id = '`+mainQuestion+`'`, r.cases[copyAfterFirstPass]); blocks != 0 {
			t.Errorf("%s: the index holds the copy that a page wrote, %d rows, before the document settled", copyAfterFirstPass, blocks)
		}
	}
	if route == stateRoute {
		answer()
		r.hooks.afterPreparation = storeCopy
		return
	}
	r.hooks.afterFirstPass = func() {
		answer()
		storeCopy()
	}
}

func typeUnstored(t *testing.T, documents *docs.Service, document, markdown, words string) {
	t.Helper()
	peer := apitest.ConnectBrowserPeer(t, documents, document)
	testcleanup.Add(t, peer.Close)
	peer.AppendParagraph(t, markdown)
	apitest.WaitForLiveText(t, documents, document, words)
}

func (r *closeRig) holdNewQuestion(t *testing.T) {
	t.Helper()
	document := r.cases[newQuestionHeld]
	stored := apitest.StoredUpdateCount(t, r.database, document)
	if err := r.closing.HoldRoomPersistence(document, heldQuestionPersistsIn); err != nil {
		t.Fatal(err)
	}
	typeUnstored(t, r.closing, document, question("question-held", "Asked here?"), "Asked here?")
	if now := apitest.StoredUpdateCount(t, r.database, document); now != stored {
		t.Fatalf("%s: the store holds %d updates before the close, want the %d from before the page's edit", newQuestionHeld, now, stored)
	}
}

func (r *closeRig) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var count int
	if err := r.database.Pool.QueryRow(context.Background(), query, args...).Scan(&count); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return count
}

func (r *closeRig) lastEvent(t *testing.T) int {
	t.Helper()
	return r.count(t, `select max(seq) from events where issue_key = $1`, r.issue)
}

func (r *closeRig) eventsAfter(t *testing.T, seq int) []string {
	t.Helper()
	rows, err := r.database.Pool.Query(context.Background(), `
		select e.type, coalesce(a.block_artifact_id::text, e.payload->>'artifact_id', '')
		from events e left join asks a on a.id::text = e.payload->>'id'
		where e.issue_key = $1 and e.seq > $2 order by e.seq`, r.issue, seq)
	if err != nil {
		t.Fatalf("read the events of the close: %v", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var kind, document string
		if err := row.Scan(&kind, &document); err != nil {
			return "", err
		}
		for name, id := range r.cases {
			if document == id {
				return kind + ": " + name, nil
			}
		}
		return kind, nil
	})
	if err != nil {
		t.Fatalf("read the events of the close: %v", err)
	}
	return found
}

func (r *closeRig) updates(t *testing.T) map[string]int {
	t.Helper()
	counts := make(map[string]int, len(r.cases))
	for name, document := range r.cases {
		counts[name] = apitest.StoredUpdateCount(t, r.database, document)
	}
	return counts
}

func (r *closeRig) judge(t *testing.T, closed bool) map[string]int {
	t.Helper()
	ctx := context.Background()
	before := r.updates(t)
	rows, err := r.database.Pool.Query(ctx, `
		insert into doc_settlements_pending (artifact_id) select unnest($1::uuid[]) on conflict do nothing returning artifact_id::text`, r.documents)
	if err != nil {
		t.Fatalf("mark each document as one that owes work: %v", err)
	}
	added, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("mark each document as one that owes work: %v", err)
	}
	r.writeStates(t, func(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger) ([]asks.Ask, *docs.LateStates, error) {
		if closed {
			ended, err := api.ServerAskReadsForTest(testserver.UnsentAskServer()).In(tx).EndedUnchecked(ctx, r.issue)
			return nil, &docs.LateStates{Ended: ended}, err
		}
		lock, err := store.HoldOwner(ctx, tx, store.IssueOwner(r.issue))
		if err != nil {
			return nil, nil, err
		}
		open, err := asks.OpenOfIssue(ctx, ledger.Asks, lock, r.issue)
		questions := make([]asks.Ask, len(open))
		for index, stored := range open {
			questions[index] = stored.Ask
		}
		return questions, nil, err
	})
	wrote := map[string]int{}
	for name, count := range r.updates(t) {
		if count != before[name] {
			wrote[name] = count - before[name]
		}
	}
	if _, err := r.database.Pool.Exec(ctx, `delete from doc_settlements_pending where artifact_id = any($1::uuid[])`, added); err != nil {
		t.Fatalf("take the added marks away: %v", err)
	}
	return wrote
}

func (r *closeRig) writeStates(t *testing.T, read func(context.Context, pgx.Tx, *docs.Ledger) ([]asks.Ask, *docs.LateStates, error)) {
	t.Helper()
	ctx := testwait.Context(t)
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	joined, ledger := r.closing.Join(ctx, tx)
	defer ledger.Discard()
	shown, late, err := read(joined, tx, ledger)
	if err != nil {
		t.Fatalf("read the questions of %s: %v", r.issue, err)
	}
	if err := r.closing.WriteIssueAskStates(joined, r.issue, shown, model.Actor{Kind: "user", ID: "alice"}, late, docs.CopiesNow); err != nil {
		t.Fatalf("write the states of the questions of %s: %v", r.issue, err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("write the states of the questions of %s: %v", r.issue, err)
	}
}

func (r *closeRig) storedState(t *testing.T, name, block string) string {
	t.Helper()
	tree, err := docs.StoredTreeForTest(context.Background(), r.database, r.cases[name])
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	state := "no block " + block
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.ID() == block {
			shown, _ := pmdoc.AskOf(node).State()
			state = string(shown)
		}
		return true
	})
	return state
}

func settled(name string) []string { return []string{"artifact.version: " + name} }

func asked(name string) []string { return append(settled(name), "ask.opened: "+name) }

func (r *closeRig) inOrderOfTheirAsks(t *testing.T, names []string) []string {
	t.Helper()
	named := make(map[string]string, len(names))
	for _, name := range names {
		named[r.cases[name]] = name
	}
	rows, err := r.database.Pool.Query(context.Background(), `
		select block_artifact_id::text from asks where block_artifact_id = any($1::uuid[]) order by id`, slices.Collect(maps.Keys(named)))
	if err != nil {
		t.Fatalf("read the asks of %q: %v", names, err)
	}
	ordered, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var document string
		err := row.Scan(&document)
		return named[document], err
	})
	if err != nil {
		t.Fatalf("read the asks of %q: %v", names, err)
	}
	return ordered
}

func (r *closeRig) eventsOfClose(t *testing.T, route closeRoute, cases []string) []string {
	t.Helper()
	want := slices.Concat(settled(lostSource), []string{"ask.resolved: " + lostSource}, settled(copyOwed))
	withdrawn := []string{questionBlock, newQuestionElsewhere, newQuestionHeld}
	if route == stateRoute {
		want = slices.Concat(want, settled(answeredSource), settled(copyOfAnswered), asked(newQuestionElsewhere), asked(newQuestionHeld))
	} else {
		withdrawn = append(withdrawn, copyAfterLostSource)
		want = slices.Concat(want, asked(copyAfterLostSource), asked(newQuestionElsewhere), asked(newQuestionHeld))
		if slices.Contains(cases, newQuestionPastTheEnd) {
			withdrawn = append(withdrawn, newQuestionPastTheEnd)
			want = append(want, asked(newQuestionPastTheEnd)...)
		}
		want = append(want, "ask.answered: "+answeredSource)
	}
	for _, name := range r.inOrderOfTheirAsks(t, withdrawn) {
		want = append(want, "ask.resolved: "+name)
	}
	return append(want, "issue.closed")
}

func (r *closeRig) requireEventsOfClose(t *testing.T, route closeRoute, cases []string, after int) {
	t.Helper()
	want, got := r.eventsOfClose(t, route, cases), r.eventsAfter(t, after)
	if !slices.Equal(got, want) {
		t.Errorf("the events of the close:\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func (r *closeRig) close(t *testing.T, route closeRoute, cases []string) {
	t.Helper()
	before := r.lastEvent(t)
	r.holdNewQuestion(t)
	apitest.RequireTaken(t, "close the issue", route.send(t, r.handler, r.issue, "done"), http.StatusOK)
	for name, opened := range map[string]bool{
		questionBlock: true, copyOwed: route == stateRoute, copyBlock: false, copyBehindIndex: false, copyIndexedUnreadable: false, copyAfterFirstPass: false,
	} {
		state := r.storedState(t, name, mainQuestion)
		if (state == asks.StateResolved) != opened {
			t.Errorf("%s: the store shows %q right after the close; want %s: %t", name, state, asks.StateResolved, opened)
		}
		if state != asks.StateResolved && !apitest.DocumentOwesSettlement(t, r.database, r.cases[name]) {
			t.Errorf("%s: the store shows %q right after the close, and the document owes no settlement", name, state)
		}
	}
	if owes := r.count(t, `select count(*) from doc_settlements_pending where artifact_id = $1`, r.cases[retiredOwed]) != 0; owes != (route == stateRoute) {
		t.Errorf("%s: the document owes its settlement right after the close: %t, want %t", retiredOwed, owes, route == stateRoute)
	}
	r.requireEventsOfClose(t, route, cases, before)
	close(r.hooks.closeRead)
}

func (r *closeRig) requireNoWorkLeft(t *testing.T) {
	t.Helper()
	apitest.AwaitStoredUpdates(t, r.database, r.cases[copyDuringClose], r.storedAtClose+1)
	apitest.SettleIssue(t, r.closing, r.issue)
	for _, name := range []string{questionBlock, copyBlock, copyBehindIndex, copyIndexedUnreadable, copyDuringClose, copyAfterFirstPass, copyOwed} {
		if state := r.storedState(t, name, mainQuestion); state != asks.StateResolved {
			t.Errorf("%s: the store shows %q after the settlement, want %s", name, state, asks.StateResolved)
		}
	}
	if wrote := r.judge(t, true); len(wrote) != 0 {
		t.Errorf("a pass over every document of the closed issue wrote into %v, want none", wrote)
	}
}

func closeWithWorkOwed(t *testing.T, route closeRoute) {
	t.Helper()
	rig := newCloseRig(t)
	cases := closeCases
	if route == stateRoute {
		cases = slices.DeleteFunc(slices.Clone(cases), func(name string) bool { return name == newQuestionPastTheEnd })
	}
	rig.createDocuments(t, cases)
	rig.prepare(t, route)
	rig.hooks.holdSettlementOf = rig.cases[newQuestionHeld]
	if route == stateRoute {
		rig.hooks.holdSettlementOf = ""
		for _, name := range []string{copyBeforeLostSource, copyAfterLostSource} {
			if slices.Contains(rig.closing.ResidentRooms(), rig.cases[name]) {
				t.Fatalf("%s: the closing process holds the document before the close", name)
			}
		}
	}
	rig.close(t, route, cases)
	rig.requireNoWorkLeft(t)

	t.Run("a pass over every document sees an old state", func(t *testing.T) {
		rig.writeStates(t, func(ctx context.Context, tx pgx.Tx, _ *docs.Ledger) ([]asks.Ask, *docs.LateStates, error) {
			ended, err := api.ServerAskReadsForTest(testserver.UnsentAskServer()).In(tx).EndedUnchecked(ctx, rig.issue)
			old := slices.DeleteFunc(ended, func(ask asks.Ask) bool { return *ask.BlockID != elsewhereQuestion })
			for index := range old {
				old[index].State = asks.StateOpen
			}
			return old, nil, err
		})
		rig.exec(t, newQuestionElsewhere, `delete from doc_settlements_pending where artifact_id = $1`)
		if state := rig.storedState(t, newQuestionElsewhere, elsewhereQuestion); state != "" {
			t.Fatalf("the store shows %q, want the state of an open question", state)
		}
		if wrote, want := rig.judge(t, true), map[string]int{newQuestionElsewhere: 1}; !maps.Equal(wrote, want) {
			t.Fatalf("a pass over every document wrote into %v, want %v", wrote, want)
		}
	})
	t.Run("a reopen", func(t *testing.T) {
		apitest.RequireTaken(t, "reopen the issue", route.send(t, rig.handler, rig.issue, "in_progress"), http.StatusOK)
		apitest.SettleIssue(t, rig.closing, rig.issue)
		if state := rig.storedState(t, copyBlock, mainQuestion); state != "" {
			t.Errorf("%s: the store shows %q after the reopen, want the state of an open question", copyBlock, state)
		}
		if wrote := rig.judge(t, false); len(wrote) != 0 {
			t.Errorf("a pass over every document of the reopened issue wrote into %v, want none", wrote)
		}
	})
}

func (r *closeRig) failToOpen(t *testing.T, name string) (release func()) {
	t.Helper()
	document := r.cases[name]
	r.closing.SetWriterWaitForTest(2*time.Second, time.Second)
	if err := r.closing.ArmLiveWritePause(document, docs.PauseAfterCommit); err != nil {
		t.Fatalf("%s: arm the pause after a write's commit: %v", name, err)
	}
	wrote := make(chan *httptest.ResponseRecorder, 1)
	go func() { wrote <- insertAtTheEnd(t, r.handler, document, "Stored and not published.\n") }()
	if err := r.closing.AwaitLiveWriteParked(testwait.Context(t), document, docs.PauseAfterCommit); err != nil {
		t.Fatalf("%s: the write never parked between its commit and its publish: %v", name, err)
	}
	release = sync.OnceFunc(func() {
		if _, err := r.closing.ReleaseLiveWritePause(document, docs.PauseAfterCommit); err != nil {
			t.Errorf("%s: release the write: %v", name, err)
		}
		apitest.RequireTaken(t, "the write that the close found in its way", testwait.Receive(t, "the write to finish", wrote), http.StatusOK)
	})
	testcleanup.Add(t, release)
	r.exec(t, name, `delete from doc_settlements_pending where artifact_id = $1`)
	return release
}

func closeWithADocumentThatFailsToOpen(t *testing.T, route closeRoute) {
	t.Helper()
	t.Run("the question's document", func(t *testing.T) {
		t.Parallel()
		rig := newCloseRig(t)
		rig.createDocuments(t, []string{questionBlock})
		rig.write(t, question(mainQuestion, "Ship it?"), questionBlock)
		apitest.SettleIssue(t, rig.second, rig.issue)
		rig.failToOpen(t, questionBlock)
		before, stored := rig.lastEvent(t), rig.updates(t)
		apitest.RequireTaken(t, "a close whose question stands in a document that fails to open",
			route.send(t, rig.handler, rig.issue, "done"), http.StatusServiceUnavailable)
		if open := rig.count(t, `select count(*) from issues where key = $1 and status <> 'done' and closed_at is null`, rig.issue); open != 1 {
			t.Error("the refused close closed the issue")
		}
		if appended := rig.eventsAfter(t, before); len(appended) != 0 {
			t.Errorf("the refused close appended the events %q, want none", appended)
		}
		if now := rig.updates(t); !maps.Equal(now, stored) {
			t.Errorf("the documents hold %v updates after the refused close, want the %v from before it", now, stored)
		}
	})
	t.Run("another document", func(t *testing.T) {
		t.Parallel()
		rig := newCloseRig(t)
		cases := slices.DeleteFunc(slices.Clone(closeCases), func(name string) bool { return name == newQuestionPastTheEnd })
		cases = slices.Insert(cases, slices.Index(cases, newQuestionHeld), failsToOpen)
		rig.createDocuments(t, cases)
		rig.prepare(t, route)
		release := rig.failToOpen(t, failsToOpen)
		rig.close(t, route, cases)
		release()
		rig.documents = slices.DeleteFunc(rig.documents, func(document string) bool { return document == rig.cases[failsToOpen] })
		delete(rig.cases, failsToOpen)
		rig.requireNoWorkLeft(t)
	})
}

func TestACloseLeavesNoDocumentWithWorkOwed(t *testing.T) {
	t.Parallel()
	closeWithWorkOwed(t, patchRoute)
}

func TestACloseLeavesNoDocumentWithWorkOwedThroughTheStateRoute(t *testing.T) {
	t.Parallel()
	closeWithWorkOwed(t, stateRoute)
}

func TestACloseLeavesNoDocumentWithWorkOwedWhenADocumentFailsToOpen(t *testing.T) {
	t.Parallel()
	closeWithADocumentThatFailsToOpen(t, patchRoute)
}

func TestACloseLeavesNoDocumentWithWorkOwedWhenADocumentFailsToOpenThroughTheStateRoute(t *testing.T) {
	t.Parallel()
	closeWithADocumentThatFailsToOpen(t, stateRoute)
}

func clearIndexVersions(t *testing.T, database *store.Store, documents []string) {
	t.Helper()
	marked, err := database.Pool.Exec(context.Background(), `
		update document_block_versions set version = null
		where artifact_id = any($1::uuid[]) and exists (
			select 1 from document_indexed_versions indexed
			where indexed.artifact_id = document_block_versions.artifact_id
			  and indexed.version = (select max(number) from artifact_versions where artifact_id = indexed.artifact_id))`, documents)
	if err != nil || marked.RowsAffected() != int64(len(documents)) {
		t.Fatalf("clear the index version of %d documents whose latest version is indexed: %d rows, %v", len(documents), marked.RowsAffected(), err)
	}
}

func statementsOnANewProcess(t *testing.T, database *store.Store, logged *apitest.LogBuffer, route closeRoute, issue, status string) int64 {
	t.Helper()
	handler, documents := otherProcess(t, storetest.Reopened(t, database, func(*pgxpool.Config) {}), docs.Deps{Settle: time.Hour})
	apitest.RunDocumentRoomSync(t, database, documents)
	apitest.RequireTaken(t, "move "+issue+" to "+status, route.send(t, handler, issue, status), http.StatusOK)
	lines := apitest.AccessLines(t, logged)
	return accesslogtest.Timings(t, lines[len(lines)-1])[1]
}

func closeStatements(t *testing.T, route closeRoute) {
	t.Helper()
	const (
		noQuestion    = "no question"
		noBlock       = "a question with no block"
		blockAndCopy  = "a question with a block and a copy"
		copies        = "a copy of the question in every document"
		small, larger = 10, 100

		kinds                                       = 5
		createdEmpty, emptiedByAnEdit, indexCleared = 0, 1, 2
	)
	logged := apitest.CaptureLog(t)
	var documents *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documents = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
		return documents
	})
	apitest.RunDocumentRoomSync(t, database, documents)
	statements := map[string]map[int]int64{}
	for _, name := range []string{noQuestion, noBlock, blockAndCopy, copies} {
		statements["the close with "+name] = map[int]int64{}
		if name != copies {
			statements["the reopen with "+name] = map[int]int64{}
		}
	}
	for _, size := range []int{small, larger} {
		issue := apitest.CreateInteractionIssue(t, handler, fmt.Sprintf("OF%d", size), "A close of many documents", "Context\n")
		copied := issue.PrimaryArtifactID
		var others, cleared []string
		for index := range size - 1 {
			content := "Context\n"
			if index%kinds == createdEmpty {
				content = ""
			}
			copied = apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, fmt.Sprintf("document-%d.md", index), content).Artifact.ID
			if index < size-2 {
				others = append(others, copied)
			}
			switch index % kinds {
			case emptiedByAnEdit:
				apitest.RequireTaken(t, "empty document "+copied, deleteText(t, handler, copied, "Context"), http.StatusOK)
			case indexCleared:
				cleared = append(cleared, copied)
			}
		}
		for index := range size {
			apitest.UploadImage(t, handler, issue.Key, fmt.Sprintf("image-%d.png", index), fmt.Sprintf("pixels-%d", index))
		}
		apitest.SettleIssue(t, documents, issue.Key)
		for _, stage := range []struct {
			name string
			ask  func()
		}{
			{noQuestion, func() {}},
			{noBlock, func() { apitest.CreateSessionAsk(t, handler, issue.Key, "Which region?") }},
			{blockAndCopy, func() {
				for _, document := range []string{issue.PrimaryArtifactID, copied} {
					apitest.RequireTaken(t, "ask in the document", insertAtTheEnd(t, handler, document, question(mainQuestion, "Ship it?")), http.StatusOK)
					apitest.SettleIssue(t, documents, issue.Key)
				}
			}},
			{copies, func() {
				for _, document := range others {
					apitest.RequireTaken(t, "copy the question into "+document, insertAtTheEnd(t, handler, document, question(mainQuestion, "Ship it?")), http.StatusOK)
				}
				apitest.SettleIssue(t, documents, issue.Key)
			}},
		} {
			stage.ask()
			clearIndexVersions(t, database, cleared)
			for _, move := range []struct{ name, status string }{{"the close with " + stage.name, "done"}, {"the reopen with " + stage.name, "in_progress"}} {
				t.Run(fmt.Sprintf("%s of %d documents", move.name, size), func(t *testing.T) {
					sent := statementsOnANewProcess(t, database, logged, route, issue.Key, move.status)
					t.Logf("statements: %d", sent)
					if counted, compared := statements[move.name]; compared {
						counted[size] = sent
					}
				})
				apitest.SettleIssue(t, documents, issue.Key)
			}
		}
	}
	for name, counted := range statements {
		t.Run(name, func(t *testing.T) {
			if few, many := counted[small], counted[larger]; few != many {
				t.Fatalf("statements: %d with %d documents, %d with %d; want the same", few, small, many, larger)
			}
		})
	}
}

//nolint:paralleltest // CaptureLog swaps the process's default logger.
func TestAClosesStatementsDoNotGrowWithTheIssuesDocuments(t *testing.T) {
	closeStatements(t, patchRoute)
}

//nolint:paralleltest // CaptureLog swaps the process's default logger.
func TestAClosesStatementsDoNotGrowWithTheIssuesDocumentsThroughTheStateRoute(t *testing.T) {
	closeStatements(t, stateRoute)
}

func TestACloseShowsHowTheQuestionsOfARebuiltDocumentEnded(t *testing.T) {
	t.Parallel()
	for name, route := range map[string]closeRoute{"PATCH": patchRoute, "the state route": stateRoute} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRepairFixtureSettlingAfter(t, apitest.PastTheRun)
			rig := &closeRig{database: f.Database, other: f.Handler, closing: f.Documents, second: f.Documents, cases: map[string]string{}}
			rig.createDocuments(t, []string{questionBlock, copyBlock})
			rig.write(t, question(mainQuestion, "Ship it?"), questionBlock)
			apitest.SettleIssue(t, f.Documents, rig.issue)
			rig.write(t, question(mainQuestion, "Ship it?"), copyBlock)
			apitest.SettleIssue(t, f.Documents, rig.issue)
			ask := apitest.RequireBlockAsk(t, f.Handler, rig.issue, rig.cases[questionBlock], mainQuestion)
			apitest.RequireTaken(t, "resolve the question", apitest.SessionRequest(t, f.Handler, http.MethodPost, "/api/v1/asks/"+ask+"/resolve",
				map[string]any{"kind": "resolved", "actor": apitest.SessionActor(), "reason": "Settled elsewhere."}), http.StatusOK)
			apitest.SettleIssue(t, f.Documents, rig.issue)
			for _, document := range []string{questionBlock, copyBlock} {
				testserver.MakeDocumentUnloadable(t, f, rig.cases[document])
				rebuilt := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/artifacts/"+rig.cases[document]+"/rebuild", map[string]any{}, "alice")
				apitest.RequireTaken(t, "rebuild "+document, rebuilt, http.StatusOK)
				if source := apitest.DecodeBody[docs.RebuildReport](t, rebuilt).Source; source != docs.FromSavedVersion {
					t.Fatalf("%s was rebuilt from %q, want %q", document, source, docs.FromSavedVersion)
				}
				if state := rig.storedState(t, document, mainQuestion); state != "" {
					t.Fatalf("%s: the rebuilt document shows %q, want the state of an open question", document, state)
				}
			}
			apitest.RequireTaken(t, "close the issue", route.send(t, f.Handler, rig.issue, "done"), http.StatusOK)
			for _, document := range []string{questionBlock, copyBlock} {
				if state := rig.storedState(t, document, mainQuestion); state != asks.StateResolved {
					t.Errorf("%s: the store shows %q after the close, want %s", document, state, asks.StateResolved)
				}
			}
		})
	}
}
