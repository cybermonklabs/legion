package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const editRoute = "POST /api/v1/artifacts/{id}/edits"

func newEditTestServer(t *testing.T, database *store.Store, deferBlocks int) http.Handler {
	t.Helper()
	handler, stop := newStoppableEditTestServer(t, database, deferBlocks, docs.DefaultSettle)
	t.Cleanup(stop)
	return handler
}

func newStoppableEditTestServer(t *testing.T, database *store.Store, deferBlocks int, settle time.Duration) (http.Handler, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	broker := events.NewBroker()
	ident := identity.HeaderIdentity{People: peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("edit-test-signing-key"), nil)}
	tokens, err := auth.ParseSharedAgentTokens(mixAgentToken)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	docSvc := docs.New(docs.Deps{Store: database, Events: broker, Identity: ident, Settle: settle, DeferBlockIndexBlocks: deferBlocks})
	deps, err := dispatchapi.NewDeps(dispatchapi.DepsInput{Store: database, Identity: ident, Docs: docSvc, Events: broker, AgentTokens: tokens})
	if err != nil {
		cancel()
		_ = docSvc.Shutdown(context.Background())
		t.Fatalf("api.NewDeps: %v", err)
	}
	mux := http.NewServeMux()
	bg := dispatchapi.Register(mux, ctx, deps)
	var once sync.Once
	return mux, func() {
		once.Do(func() {
			cancel()
			bg.Wait()
			if err := docSvc.Shutdown(context.Background()); err != nil {
				t.Errorf("shutdown docs service: %v", err)
			}
		})
	}
}

func editTestCall(t *testing.T, handler http.Handler, method, path, person string, body any) (int, []byte) {
	t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	if person != "" {
		req.Header.Set("X-Dispatch-User", person)
	} else {
		req.Header.Set("Authorization", "Bearer "+mixAgentToken)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func editTestOK(t *testing.T, handler http.Handler, method, path, person string, body any) []byte {
	t.Helper()
	code, answer := editTestCall(t, handler, method, path, person, body)
	if code/100 != 2 {
		t.Fatalf("%s %s -> %d: %s", method, path, code, answer)
	}
	return answer
}

func newestVersion(t *testing.T, pool *store.Pool, id string) (int, string) {
	t.Helper()
	_, stored, _, err := versions.Newest(context.Background(), pool, id)
	if err != nil {
		t.Fatalf("read the newest version of %s: %v", id, err)
	}
	return stored.Number, stored.Text
}

func textOfVersion(t *testing.T, pool *store.Pool, id string, number int) string {
	t.Helper()
	var text string
	if err := pool.QueryRow(context.Background(), `select `+versions.TextOf("v")+` from artifact_versions v where v.artifact_id = $1::uuid and v.number = $2`, id, number).Scan(&text); err != nil {
		t.Fatalf("read version %d of %s: %v", number, id, err)
	}
	return text
}

const editAskBlock = ":::ask{#retry-limit urgency=\"low\" multiple=\"false\"}\nHow many retries does the worker take?\n\n- Three: Enough for a blip.\n- Ten: Enough for a deploy.\n:::"

type editHistory struct {
	handler  http.Handler
	server   *httptest.Server
	database *store.Store
	url      string
	doc      string
	texts    map[int]string
	newest   int
}

func writeEditHistory(t *testing.T, deferBlocks int, spec string, edits ...[]map[string]any) editHistory {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	h := editHistory{handler: newEditTestServer(t, database, deferBlocks), database: database}
	h.server = httptest.NewServer(h.handler)
	t.Cleanup(h.server.Close)
	h.url = isolatedTestDatabaseURL(t, ctx, database)
	editTestOK(t, h.handler, http.MethodPost, "/api/v1/projects", "alice", map[string]any{"key": "ED", "name": "Edits"})
	editTestOK(t, h.handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": "ED", "title": "The queue's other side", "spec": "# Other\n\nThe queue's other end.\n"})
	editTestOK(t, h.handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": "ED", "title": "Drain the queue", "spec": spec})
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = 'ED-2' and is_primary`).Scan(&h.doc); err != nil {
		t.Fatal(err)
	}
	for _, ops := range edits {
		editTestOK(t, h.handler, http.MethodPost, "/api/v1/artifacts/"+h.doc+"/edits", "alice", map[string]any{"ops": ops})
	}
	h.texts = map[int]string{}
	rows, err := database.Pool.Query(ctx, `select v.number, `+versions.TextOf("v")+` from artifact_versions v where v.artifact_id = $1 order by v.number`, h.doc)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var n int
		var text string
		if err := rows.Scan(&n, &text); err != nil {
			t.Fatal(err)
		}
		h.texts[n], h.newest = text, n
	}
	if h.newest != len(edits)+1 {
		t.Fatalf("UNKNOWN: %d edits wrote versions up to %d, want %d", len(edits), h.newest, len(edits)+1)
	}
	return h
}

func (h editHistory) sent(t *testing.T, ctx context.Context, s *mixSetup, body any) []reqRec {
	t.Helper()
	mr := newMixRun(s, newLogger("test", io.Discard))
	entry := &mixEntry{Name: editRoute, Method: http.MethodPost, Route: "/api/v1/artifacts/{id}/edits", Kind: kindWrite,
		source: &mixRoute{AnswerBytes: mixBytes{P50: 100, P95: 200}}}
	recs := newCollector[reqRec](1)
	mr.send(ctx, newAPI(h.server.URL, mixAgentToken, 1), mixRequest{entry: entry, method: http.MethodPost,
		path: "/api/v1/artifacts/" + h.doc + "/edits", caller: accesslog.KindSession, credential: accesslog.KindSharedToken, marker: 1, body: body}, true, &requestLoad{recs: recs})
	return recs.snapshot()
}

func (h editHistory) replay(t *testing.T, s *mixSetup, body any) int {
	t.Helper()
	sent := h.sent(t, context.Background(), s, body)
	if len(sent) != 1 {
		t.Fatalf("the replay recorded %d answers, want 1", len(sent))
	}
	return sent[0].status
}

func (h editHistory) replayed(t *testing.T, s *mixSetup, seed uint64) any {
	entry := &mixEntry{Name: editRoute, Method: http.MethodPost, Route: "/api/v1/artifacts/{id}/edits", Kind: kindWrite,
		source: &mixRoute{AnswerBytes: mixBytes{P50: 100, P95: 200}}}
	body, _ := genArtifactEdit(s, entry, rand.New(rand.NewPCG(seed, seed)), mixBodyIn{marker: markerTag(7159, int64(seed)), session: traceSession, target: &mixTarget{id: h.doc}})
	return body
}

func sameText(a, b string) bool { return strings.TrimRight(a, "\n") == strings.TrimRight(b, "\n") }

var editHistoryOps = [][]map[string]any{
	{{"op": "insert", "after": "The service reads the queue.", "markdown": "Retries back off for a minute."}},
	{{"op": "replace", "find": "reads", "with": "drains"}},
	{{"op": "insert", "after": "Retries back off for a minute.", "markdown": editAskBlock}},
	{{"op": "insert", "after": "block:retry-limit", "markdown": "- Read the queue.\n- Ack the message."}},
	{{"op": "delete", "find": "Retries back off for a minute."}},
}

func TestAReplayedEditWritesTheVersionBesideItsDocumentsNewest(t *testing.T) {
	t.Parallel()
	h := writeEditHistory(t, 0, "# Spec\n\nThe service reads the queue.\n", editHistoryOps...)
	settleEditHistoryAsk(t, h)
	s := &mixSetup{edits: newMixEditWalks(h.url)}
	t.Cleanup(s.edits.close)

	before, text := newestVersion(t, h.database.Pool, h.doc)
	control := map[string]any{"ops": []any{}, "summary": "load replay", "actor": sessionActor(traceSession)}
	status := h.replay(t, s, control)
	if after, now := newestVersion(t, h.database.Pool, h.doc); status != http.StatusOK || after != before || !sameText(now, text) {
		t.Fatalf("the control edit %v was answered %d and wrote version %d (from %d), want 200 and no version", control, status, after, before)
	}

	want := []int{5, 4, 5, 6, 5, 4, 5, 6, 5, 4, 5}
	for i, holds := range want {
		number, _ := newestVersion(t, h.database.Pool, h.doc)
		status := h.replay(t, s, h.replayed(t, s, uint64(i+1)))
		after, now := newestVersion(t, h.database.Pool, h.doc)
		switch {
		case status/100 != 2:
			t.Fatalf("replayed edit %d was answered %d, want 2xx", i+1, status)
		case after != number+1:
			t.Fatalf("replayed edit %d left the newest version %d (from %d), want %d", i+1, after, number, number+1)
		case !sameText(now, h.texts[holds]):
			t.Fatalf("replayed edit %d left the text\n%q\nwant version %d's\n%q", i+1, now, holds, h.texts[holds])
		}
	}
	if c := s.edits.counts(); c.Walked != int64(len(want)) || c.Fallback != 0 || c.NotLanded != 0 {
		t.Errorf("the edit counts are %+v, want %d walked edits and no fallback or refused one", c, len(want))
	}
}

func loopCount(t *testing.T, pool *store.Pool, name string) int64 {
	t.Helper()
	for _, loop := range backgroundLoops {
		if loop.name != name {
			continue
		}
		var n int64
		if err := pool.QueryRow(context.Background(), loop.count).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", name, err)
		}
		return n
	}
	t.Fatalf("UNKNOWN: no background loop is named %s", name)
	return 0
}

func indexTheOwedTexts(t *testing.T, database *store.Store, what string, holds func() bool) {
	t.Helper()
	service := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
	leases := storetest.Leases(t, database.Pool)
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		service.RunRefsFormsReconciliation(ctx, leases, testwait.Poll)
	}()
	defer func() {
		stop()
		testwait.Receive(t, "the pass over the owed texts to stop", stopped)
		_ = service.Shutdown(context.Background())
	}()
	testwait.UntilPolling(t, testwait.Poll, what, func() (bool, bool) { done := holds(); return done, done })
}

func TestAReplayedEditIndexesItsOwnExcerpts(t *testing.T) {
	t.Parallel()
	for _, deferBlocks := range []int{0, 1} {
		t.Run("bound "+strconv.Itoa(deferBlocks), func(t *testing.T) {
			t.Parallel()
			h := writeEditHistory(t, deferBlocks, "# Spec\n\nThe queue's other end is ED-1.\n\nThe service reads the queue.\n",
				[]map[string]any{{"op": "replace", "find": "reads", "with": "drains"}})
			ctx := context.Background()
			if _, err := h.database.Pool.Exec(ctx, `
				insert into reference_excerpt_freshness (artifact_id, version) values ($1::uuid, $2)
				on conflict (artifact_id) do update set version = excluded.version`, h.doc, h.newest); err != nil {
				t.Fatal(err)
			}
			if _, err := h.database.Pool.Exec(ctx, `update refs set excerpt_version = $2 where from_kind = 'artifact' and from_id = $1`, h.doc, h.newest); err != nil {
				t.Fatal(err)
			}
			if _, err := h.database.Pool.Exec(ctx, `delete from refs_forms_owed`); err != nil {
				t.Fatal(err)
			}
			var mentions int
			if err := h.database.Pool.QueryRow(ctx, `select count(*) from refs where from_kind = 'artifact' and from_id = $1`, h.doc).Scan(&mentions); err != nil || mentions == 0 {
				t.Fatalf("UNKNOWN: the document holds %d references (%v), want its mention of ED-1", mentions, err)
			}
			if n := loopCount(t, h.database.Pool, "reference excerpt reconciliation"); n != 0 {
				t.Fatalf("UNKNOWN: with the reconciliation caught up the excerpt count is %d, want 0", n)
			}
			owes := func() (excerpts int64, forms bool) {
				t.Helper()
				if err := h.database.Pool.QueryRow(ctx, `select exists (select 1 from refs_forms_owed where kind = 'artifact' and id = $1::uuid)`, h.doc).Scan(&forms); err != nil {
					t.Fatal(err)
				}
				return loopCount(t, h.database.Pool, "reference excerpt reconciliation"), forms
			}
			s := &mixSetup{edits: newMixEditWalks(h.url)}
			t.Cleanup(s.edits.close)
			if status := h.replay(t, s, h.replayed(t, s, 1)); status/100 != 2 {
				t.Fatalf("the replayed edit was answered %d, want 2xx", status)
			}
			left := int64(deferBlocks)
			if excerpts, forms := owes(); excerpts != left || forms != (left > 0) {
				t.Errorf("after the replayed edit the reference excerpt reconciliation counts %d documents and refs_forms_owed holds the document %t, want %d and %t", excerpts, forms, left, left > 0)
			}
			if left > 0 {
				indexTheOwedTexts(t, h.database, "the server's pass to index the replayed edit", func() bool { excerpts, forms := owes(); return excerpts == 0 && !forms })
			}
			if v, _ := newestVersion(t, h.database.Pool, h.doc); v != h.newest+1 {
				t.Errorf("the replayed edit left the newest version %d, want %d", v, h.newest+1)
			}
		})
	}
}

func TestAnEditWalkTheServerRefusesAtItsEndFallsBack(t *testing.T) {
	t.Parallel()
	w := planEditWalk([]mixEditVersion{{number: 2, text: "# Spec\n\nThe service drains the queue.\n"}, {number: 1, text: "# Spec\n\nThe service reads the queue.\n"}})
	body, down := w.next()
	if !down || len(body.Ops) != 1 || body.Ops[0].Op != "replace" {
		t.Fatalf("first edit = %+v (down %t), want the undo", body, down)
	}
	w.answered(down, false)
	body, down = w.next()
	if !w.fallback || body.target != "# Spec\n\nThe service reads the queue.\n" {
		t.Fatalf("fallback = %+v, want the older source text", body)
	}
	w.answered(down, false)
	if again, downAgain := w.next(); downAgain != down || !reflect.DeepEqual(again, body) {
		t.Errorf("refused fallback changed from %+v to %+v", body, again)
	}
}

func TestAnEditWalkOfAHistoryWithNoChangeWritesNothing(t *testing.T) {
	t.Parallel()
	for name, vs := range map[string][]mixEditVersion{
		"one text":    {{number: 2, text: "# Spec\n\nThe service reads the queue.\n"}, {number: 1, text: "# Spec\n\nThe service reads the queue.\n"}},
		"blank lines": {{number: 2, text: "# Spec\n\n\nThe service reads the queue.\n"}, {number: 1, text: "# Spec\n\nThe service reads the queue.\n"}},
	} {
		t.Run(name, func(t *testing.T) {
			const id = "6f9619ff-8b86-4d11-b42d-000000000002"
			ws := newMixEditWalks("")
			ws.slots[id] = &mixEditSlot{read: true, walk: planEditWalk(vs)}
			_, measured := newMixEdit(ws, id, "lt-draw", nil, false).write(context.Background(), func(body any) callResult {
				t.Errorf("a draw of a history of %s sent %+v, want nothing", name, body)
				return callResult{status: http.StatusOK}
			})
			if c := ws.counts(); measured || c.Unchanged != 1 || c.Unread != 0 {
				t.Errorf("a draw of a history of %s was measured %t with the counts %+v, want no edit sent and one unchanged", name, measured, c)
			}
		})
	}
}

func TestAFallbackReplyFailurePreservesItsTransportTimestamp(t *testing.T) {
	t.Parallel()
	h := fallbackEditHistory(t, false)
	ws := newMixEditWalks(h.url)
	t.Cleanup(ws.close)
	if err := ws.prepare(context.Background(), []string{h.doc}); err != nil {
		t.Fatal(err)
	}
	settleEditHistoryAsk(t, h)
	calls := 0
	result := callResult{status: http.StatusConflict, start: 100, wrote: 110, end: 120}
	var sent mixEditRequest
	res, measured := newMixEdit(ws, h.doc, "lt-first", nil, false).write(context.Background(), func(body any) callResult {
		sent = body.(mixEditRequest)
		calls++
		return result
	})
	if !measured || calls != 1 || res.status != http.StatusConflict || res.wrote != 110 {
		t.Fatalf("fallback returned %+v, measured %t, calls %d; want one measured written refusal", res, measured, calls)
	}
	if len(sent.Ops) == 0 || sent.Ops[0].Op != "delete" || sent.Ops[0].Block == "" {
		t.Fatalf("fallback request = %+v, want the real block removed", sent)
	}
	var stored bool
	if err := h.database.Pool.QueryRow(context.Background(), `select exists (select 1 from document_blocks where artifact_id = $1::uuid and block_id = $2)`, h.doc, sent.Ops[0].Block).Scan(&stored); err != nil || !stored {
		t.Fatalf("deleted block %q is not a stored block (%v)", sent.Ops[0].Block, err)
	}
	s := &mixSetup{edits: ws}
	if status := h.replay(t, s, h.replayed(t, s, 2)); status/100 != 2 {
		t.Fatalf("retry answered %d", status)
	}
	if _, now := newestVersion(t, h.database.Pool, h.doc); !sameText(now, h.texts[1]) {
		t.Fatalf("refused fallback advanced: got %q, want %q", now, h.texts[1])
	}
}

// TestAnEditItsDocumentCannotTakeGoesToAnother: an edit drawn for a document that no edit can be made
// for, here one whose stored tree is gone, is sent to another prepared document, once for each
// draw, and the counts say why; the document is not read again. With no other document prepared it
// is not sent.
func TestAnEditItsDocumentCannotTakeGoesToAnother(t *testing.T) {
	t.Parallel()
	h := fallbackEditHistory(t, false)
	ctx := context.Background()
	editTestOK(t, h.handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": "ED", "title": "Fill the queue", "spec": "# Spec\n\nThe service fills the queue.\n"})
	var other string
	if err := h.database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = 'ED-3' and is_primary`).Scan(&other); err != nil {
		t.Fatal(err)
	}
	editTestOK(t, h.handler, http.MethodPost, "/api/v1/artifacts/"+other+"/edits", "alice", map[string]any{"ops": []map[string]any{{"op": "replace", "find": "fills", "with": "loads"}}})
	if _, err := h.database.Pool.Exec(ctx, `delete from doc_updates where artifact_id = $1::uuid`, h.doc); err != nil {
		t.Fatal(err)
	}
	for _, alone := range []bool{true, false} {
		s := &mixSetup{edits: newMixEditWalks(h.url)}
		t.Cleanup(s.edits.close)
		ids := []string{h.doc}
		if !alone {
			ids = append(ids, other)
		}
		if err := s.edits.prepare(ctx, ids); err != nil {
			t.Fatal(err)
		}
		s.edits.movesAmong(ids)
		drawnBefore, _ := newestVersion(t, h.database.Pool, h.doc)
		otherBefore, _ := newestVersion(t, h.database.Pool, other)
		answered := 0
		for i := range 2 {
			for _, r := range h.sent(t, ctx, s, h.replayed(t, s, uint64(i+1))) {
				if r.status/100 != 2 {
					t.Fatalf("edit %d was answered %d", i+1, r.status)
				}
				answered++
			}
		}
		drawnAfter, _ := newestVersion(t, h.database.Pool, h.doc)
		otherAfter, _ := newestVersion(t, h.database.Pool, other)
		want := 2
		if alone {
			want = 0
		}
		c := s.edits.counts()
		if answered != want || drawnAfter != drawnBefore || otherAfter != otherBefore+want || c.Moved != int64(want) || c.Unread != 1 || len(c.NoEditBy) != 1 {
			t.Errorf("with the document alone %t, 2 draws gave %d answers, versions %d to %d and the other's %d to %d, counts %+v; want %d edits, each the other's, and one read of the document",
				alone, answered, drawnBefore, drawnAfter, otherBefore, otherAfter, c, want)
		}
	}
}

// TestAnEditWhoseReplyWasLostLeavesItsDocumentEditable: where an edit's answer never came, was a 5xx
// or says that its Idempotency-Key is in flight or committed, the document may hold it or not, so the next edit is made from the document's newest version:
// it lands, whether the lost one was exact or a fallback and whether or not it landed.
func TestAnEditWhoseReplyWasLostLeavesItsDocumentEditable(t *testing.T) {
	t.Parallel()
	for name, history := range map[string]func(*testing.T) editHistory{
		"exact": func(t *testing.T) editHistory {
			return writeEditHistory(t, 0, "# Spec\n\nThe service reads the queue.\n", []map[string]any{{"op": "replace", "find": "reads", "with": "drains"}})
		},
		"fallback": func(t *testing.T) editHistory { return fallbackEditHistory(t, false) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := history(t)
			s := &mixSetup{edits: newMixEditWalks(h.url)}
			t.Cleanup(s.edits.close)
			seed := uint64(0)
			for _, c := range []struct {
				lost   callResult
				landed bool
			}{{callResult{err: context.DeadlineExceeded}, true}, {callResult{err: context.DeadlineExceeded}, false}, {callResult{status: http.StatusBadGateway}, true},
				{callResult{status: http.StatusConflict, code: contracts.IdempotencyKeyInFlight}, true}, {callResult{status: http.StatusConflict, code: contracts.IdempotencyKeyCommitted}, true}} {
				seed++
				before, _ := newestVersion(t, h.database.Pool, h.doc)
				if _, sent := h.replayed(t, s, seed).(*mixEdit).write(context.Background(), func(body any) callResult {
					if c.landed {
						editTestOK(t, h.handler, http.MethodPost, "/api/v1/artifacts/"+h.doc+"/edits", "", body)
					}
					return c.lost
				}); !sent {
					t.Fatalf("%+v: the edit whose reply is lost was not sent", c)
				}
				held, _ := newestVersion(t, h.database.Pool, h.doc)
				if landed := held == before+1; landed != c.landed {
					t.Fatalf("UNKNOWN: %+v left version %d after %d", c, held, before)
				}
				seed++
				if status := h.replay(t, s, h.replayed(t, s, seed)); status/100 != 2 {
					t.Errorf("%+v: the next edit was answered %d", c, status)
				}
				if after, _ := newestVersion(t, h.database.Pool, h.doc); after != held+1 {
					t.Errorf("%+v: the next edit left version %d, want %d", c, after, held+1)
				}
			}
			if got := s.edits.counts(); got.Unanswered != 5 || got.NotLanded != 0 || got.Unread != 0 || got.Moved != 0 {
				t.Errorf("the counts are %+v, want 5 unanswered edits, and none not landed, unread or moved", got)
			}
		})
	}
}

// TestAWriteWhoseReplyWasLostCountsOnceAndLeavesItsDocumentEditable: Dispatch makes an edit or an
// upload of a document's next version, and the connection closes with no answer. On a new
// connection the client gives up; on a reused one it repeats the request under its Idempotency-Key
// and gets the kept answer. Either way the write commits one version event with its marker, each
// answered write counts as committed once, and the document takes the edits and uploads after it.
func TestAWriteWhoseReplyWasLostCountsOnceAndLeavesItsDocumentEditable(t *testing.T) {
	t.Parallel()
	for _, upload := range []bool{false, true} {
		for _, reused := range []bool{false, true} {
			t.Run(fmt.Sprintf("upload_%t_reused_%t", upload, reused), func(t *testing.T) {
				t.Parallel()
				h := writeEditHistory(t, 0, "# Spec\n\nThe service reads the queue.\n", []map[string]any{{"op": "replace", "find": "reads", "with": "drains"}})
				ctx := context.Background()
				if _, err := h.database.Pool.Exec(ctx, commitTriggerSQL); err != nil {
					t.Fatal(err)
				}
				var name string
				if err := h.database.Pool.QueryRow(ctx, `select name from artifacts where id = $1::uuid`, h.doc).Scan(&name); err != nil {
					t.Fatal(err)
				}
				var lose atomic.Bool
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					rec := httptest.NewRecorder()
					h.handler.ServeHTTP(rec, r)
					if lose.CompareAndSwap(true, false) {
						if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
							_ = conn.Close()
						}
						return
					}
					maps.Copy(w.Header(), rec.Header())
					w.WriteHeader(rec.Code)
					_, _ = w.Write(rec.Body.Bytes())
				}))
				t.Cleanup(server.Close)
				s := &mixSetup{edits: newMixEditWalks(h.url)}
				t.Cleanup(s.edits.close)
				mr := newMixRun(s, newLogger("test", io.Discard))
				a := newAPI(server.URL, mixAgentToken, 1)
				before, _ := newestVersion(t, h.database.Pool, h.doc)
				const lost = 2
				for i, upload := range []bool{false, upload, false, true, false} {
					marker := int64(i + 1)
					req := mixRequest{method: http.MethodPost, caller: accesslog.KindSession, credential: accesslog.KindSharedToken, marker: marker,
						entry: &mixEntry{Name: editRoute, Method: http.MethodPost, Route: "/api/v1/artifacts/{id}/edits", Kind: kindWrite},
						path:  "/api/v1/artifacts/" + h.doc + "/edits", body: h.replayed(t, s, uint64(marker))}
					if upload {
						req.entry = &mixEntry{Name: mixIssueUploadRoute, Method: http.MethodPost, Route: "/api/v1/issues/{key}/artifacts", Kind: kindWrite}
						req.path = "/api/v1/issues/ED-2/artifacts"
						req.body = &mixNewVersion{walks: s.edits, id: h.doc, unsent: func() { t.Error("the new version was not sent") },
							upload: mixUpload{Name: name, Type: mixMarkdownType, Summary: markerTag(7159, marker), Actor: sessionActor(traceSession)}}
					}
					if marker == lost {
						lose.Store(true)
						if !reused {
							a = newAPI(server.URL, mixAgentToken, 1)
						}
					}
					recs := newCollector[reqRec](1)
					mr.send(ctx, a, req, true, &requestLoad{recs: recs})
					sent := recs.snapshot()
					if len(sent) != 1 || sent[0].transport != (marker == lost && !reused) || !sent[0].transport && sent[0].status/100 != 2 {
						t.Fatalf("write %d (an upload %t) was recorded as %+v, want an answer of 2xx, or for a lost one on a new connection a transport failure", marker, upload, sent)
					}
					if after, _ := newestVersion(t, h.database.Pool, h.doc); after != before+int(marker) {
						t.Fatalf("write %d (an upload %t) left version %d, want %d", marker, upload, after, before+int(marker))
					}
				}
				commits, err := readCommits(ctx, h.url, 7159, mr.markers())
				if err != nil {
					t.Fatal(err)
				}
				committed := map[int64]int{}
				for _, c := range commits {
					if c.Type == evArtifactVersion {
						committed[c.Marker]++
					}
				}
				if want := map[int64]int{1: 1, 2: 1, 3: 1, 4: 1, 5: 1}; !maps.Equal(committed, want) {
					t.Errorf("the version events by marker are %v, want one of each write, %v", committed, want)
				}
				answered := 5
				if !reused {
					answered--
				}
				if in := mr.effects(7159, commits, mixFrames{}); len(in.Writes) != answered || slices.ContainsFunc(in.Writes, func(w effectsWrite) bool { return w.DBCount != 1 }) {
					t.Errorf("the effects count the writes %+v, want the %d answered ones, each committed once", in.Writes, answered)
				}
			})
		}
	}
}

func TestAFallbackCopyHoldsOnlyTheChangedBlocks(t *testing.T) {
	t.Parallel()
	head := "::::decision{#queue}\nWe keep one queue.\n\n:::reading{#why}\nIt is enough.\n:::\n::::\n\n"
	removed, added := changedChunks(head+"The service reads the queue.\n\nIt keeps no state.\n", head+"The service drains the queue.\n\nIt keeps no state.\n")
	if !slices.Equal(removed, []string{"The service reads the queue."}) || !slices.Equal(added, []string{"The service drains the queue."}) {
		t.Errorf("the change's blocks are %q for %q, want the one paragraph it rewrote", removed, added)
	}
}

func TestAnEditWalkCrossesATypedBlockThatHoldsAnother(t *testing.T) {
	t.Parallel()
	h := writeEditHistory(t, 0, "# Spec\n\n::::callout{#outer}\nThe outer note.\n\n:::callout{#inner}\nThe inner note.\n:::\n::::\n\nThe service reads the queue.\n",
		[]map[string]any{{"op": "replace", "find": "reads", "with": "drains"}},
		[]map[string]any{{"op": "delete", "block": "outer"}})
	if !strings.Contains(h.texts[1], "\n::::\n") {
		t.Fatalf("UNKNOWN: the server wrote the document as\n%q\nwith no closing fence of four colons", h.texts[1])
	}
	s := &mixSetup{edits: newMixEditWalks(h.url)}
	t.Cleanup(s.edits.close)
	want := []int{2, 1, 2, 3, 2, 1}
	for i, holds := range want {
		number, _ := newestVersion(t, h.database.Pool, h.doc)
		status := h.replay(t, s, h.replayed(t, s, uint64(i+1)))
		after, now := newestVersion(t, h.database.Pool, h.doc)
		switch {
		case status/100 != 2 || after != number+1:
			t.Fatalf("replayed edit %d was answered %d and left the newest version %d (from %d), want 2xx and %d", i+1, status, after, number, number+1)
		case !sameText(now, h.texts[holds]):
			t.Fatalf("replayed edit %d left the text\n%q\nwant version %d's\n%q", i+1, now, holds, h.texts[holds])
		}
	}
	if c := s.edits.counts(); c.Walked != int64(len(want)) || c.Fallback != 0 || c.NotLanded != 0 {
		t.Errorf("the edit counts are %+v, want %d walked edits and no fallback or refused edit", c, len(want))
	}
}

var (
	editRewrittenFrom = []string{
		"Workers read the queue once a minute, and each keeps no state of its own between two reads, so a restart loses nothing a read had not yet acknowledged to the queue's owner.",
		"Its other end is ED-1, which writes each job to the store before it acknowledges the request that made the job, so a job the queue holds is a job the store holds.",
		"How many retries does the worker take?",
		"A job that fails three times in a row goes to the dead letter queue, where a person reads it and either sends it back to the queue or deletes it for good.",
		"The dead letter queue keeps each job for a week and then deletes it with no notice, so a person who wants to keep one copies it out before the week ends.",
	}
	editRewrittenTo = []string{
		"Pollers drain the queue every second, and each holds no record of its own between two polls, so a crash drops nothing a poll had not yet confirmed to the queue's writer.",
		"Its producer stores each task in the table before it confirms the call that made the task, so a task the queue lists is a task the table lists as well, once written.",
		"How long does a worker wait to retry?",
		"A task that fails five times in a row moves to the parking lot, where an operator reads it and either requeues it or drops it from the system for good.",
		"The parking lot holds each task for a month and then drops it silently, so an operator who wants to keep one exports it before the month is over.",
	}
)

type editChange struct{ removed, added string }

func changeOf(before, after string) editChange {
	p := 0
	for p < len(before) && p < len(after) && before[p] == after[p] {
		p++
	}
	s := 0
	for s < len(before)-p && s < len(after)-p && before[len(before)-1-s] == after[len(after)-1-s] {
		s++
	}
	return editChange{removed: before[p : len(before)-s], added: after[p : len(after)-s]}
}

func (c editChange) inverse() editChange { return editChange{removed: c.added, added: c.removed} }

func (c editChange) String() string {
	side := func(s string) string {
		return fmt.Sprintf("%d bytes with %d asks and %d mentions of ED-1", len(s), strings.Count(s, ":::ask{"), strings.Count(s, "ED-1"))
	}
	return "removed " + side(c.removed) + ", added " + side(c.added)
}

func (c editChange) matches(want editChange) bool {
	near := func(got, want string) bool {
		return (got == "") == (want == "") && abs(len(got)-len(want))*10 <= len(want) &&
			strings.Count(got, ":::ask{") == strings.Count(want, ":::ask{") && strings.Count(got, "ED-1") == strings.Count(want, "ED-1")
	}
	return near(c.removed, want.removed) && near(c.added, want.added)
}

func fallbackEditHistory(t *testing.T, newestMention bool) editHistory {
	t.Helper()
	from, to := slices.Clone(editRewrittenFrom), slices.Clone(editRewrittenTo)
	if newestMention {
		from[1] = strings.ReplaceAll(from[1], "ED-1", "the producer")
		to[1] += " See ED-1."
	}
	spec := strings.Join([]string{from[0], from[1], editAskBlock, from[3], from[4]}, "\n\n") + "\n"
	var rewrite []map[string]any
	for i, text := range from {
		rewrite = append(rewrite, map[string]any{"op": "replace", "find": text, "with": to[i]})
	}
	return writeEditHistory(t, 0, spec, rewrite)
}

func TestAFallbackEditWritesTheKindSizeAsksAndMentionsOfTheRecordedChange(t *testing.T) {
	t.Parallel()
	for _, newestMention := range []bool{false, true} {
		t.Run(fmt.Sprintf("newest_mention_%t", newestMention), func(t *testing.T) {
			t.Parallel()
			h := fallbackEditHistory(t, newestMention)
			settleEditHistoryAsk(t, h)
			if _, ok := editOps(h.texts[2], h.texts[1]); ok {
				t.Fatal("fixture is not a fallback rewrite")
			}
			recorded := changeOf(h.texts[1], h.texts[2])
			s := &mixSetup{edits: newMixEditWalks(h.url)}
			t.Cleanup(s.edits.close)
			if err := s.edits.prepare(context.Background(), []string{h.doc}); err != nil {
				t.Fatal(err)
			}
			prepared, _ := newestVersion(t, h.database.Pool, h.doc)
			if prepared != 2 {
				t.Fatalf("preparation wrote version %d, want 2", prepared)
			}
			for i, source := range []int{1, 2, 1, 2} {
				before, _ := newestVersion(t, h.database.Pool, h.doc)
				if status := h.replay(t, s, h.replayed(t, s, uint64(i+1))); status/100 != 2 {
					t.Fatalf("edit %d answered %d", i+1, status)
				}
				after, now := newestVersion(t, h.database.Pool, h.doc)
				if after != before+1 || !sameText(now, h.texts[source]) {
					t.Fatalf("edit %d wrote version %d from %d holding %q, want source version %d: %q", i+1, after, before, now, source, h.texts[source])
				}
				want := recorded
				if source == 1 {
					want = recorded.inverse()
				}
				if got := changeOf(textOfVersion(t, h.database.Pool, h.doc, before), now); !got.matches(want) {
					t.Fatalf("edit %d: %s, want %s", i+1, got, want)
				}
				var asks, mentions int
				if err := h.database.Pool.QueryRow(context.Background(), `select
					(select count(*) from document_blocks where artifact_id = $1::uuid and type = 'ask'),
					(select count(*) from refs where from_kind = 'artifact' and from_id = $1::text and to_kind = 'issue' and to_id = 'ED-1')`, h.doc).Scan(&asks, &mentions); err != nil {
					t.Fatal(err)
				}
				wantMention := 0
				if (source == 2) == newestMention {
					wantMention = 1
				}
				if asks != 1 || mentions != wantMention {
					t.Fatalf("edit %d indexes %d asks and %d ED-1 references, want 1 and %d", i+1, asks, mentions, wantMention)
				}
			}
			if c := s.edits.counts(); c.Fallback != 4 || c.Walked != 0 || c.NotLanded != 0 {
				t.Fatalf("edit counts = %+v, want four fallback edits", c)
			}
		})
	}
}

func TestPreparedFallbackAddsOnlyOneServerObservationPerArrival(t *testing.T) {
	t.Parallel()
	h := fallbackEditHistory(t, true)
	settleEditHistoryAsk(t, h)
	registry := metrics.New()
	observer := accesslog.NewObserver(registry, []string{http.MethodPost})
	h.server.Close()
	h.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.handler.ServeHTTP(w, r.WithContext(accesslog.WithObserver(r.Context(), observer)))
	}))
	t.Cleanup(h.server.Close)
	count := func() int64 {
		t.Helper()
		name := accesslog.RequestDurationMetric + `_count{method="POST",route="/api/v1/artifacts/{id}/edits",code="2xx"} `
		for line := range strings.SplitSeq(string(registry.Text(accesslog.RequestDurationMetric)), "\n") {
			if value, ok := strings.CutPrefix(line, name); ok {
				n, err := strconv.ParseInt(value, 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				return n
			}
		}
		return 0
	}
	s := &mixSetup{edits: newMixEditWalks(h.url)}
	t.Cleanup(s.edits.close)
	if err := s.edits.prepare(context.Background(), []string{h.doc}); err != nil {
		t.Fatal(err)
	}
	baseline := count()
	for i := 1; i <= 3; i++ {
		h.replay(t, s, h.replayed(t, s, uint64(i)))
		if got := count() - baseline; got != int64(i) {
			t.Fatalf("%d arrivals added %d server observations, want %d", i, got, i)
		}
	}
}

func TestFreshEditWalkersKeepTheOriginalSourceHistory(t *testing.T) {
	t.Parallel()
	h := fallbackEditHistory(t, true)
	settleEditHistoryAsk(t, h)
	for process, sources := range [][]int{{1}, {2, 1, 2}, {1, 2}} {
		ws := newMixEditWalks(h.url)
		if err := ws.prepare(context.Background(), []string{h.doc}); err != nil {
			ws.close()
			t.Fatal(err)
		}
		vs, _, err := ws.read(context.Background(), h.doc)
		if err != nil || len(vs) != 2 || vs[0].number != 2 || vs[1].number != 1 {
			ws.close()
			t.Fatalf("process %d source history = %+v, %v; want versions 2 and 1", process, vs, err)
		}
		s := &mixSetup{edits: ws}
		for i, source := range sources {
			before, _ := newestVersion(t, h.database.Pool, h.doc)
			status := h.replay(t, s, h.replayed(t, s, uint64(i+1)))
			after, now := newestVersion(t, h.database.Pool, h.doc)
			if status/100 != 2 || after != before+1 || !sameText(now, h.texts[source]) {
				ws.close()
				t.Fatalf("process %d edit %d answered %d and wrote %d from %d holding %q, want source %d: %q", process, i, status, after, before, now, source, h.texts[source])
			}
		}
		ws.close()
	}
}

func TestFreshWalkersResumeAtTheSourceVersionAlreadyStored(t *testing.T) {
	t.Parallel()
	h := writeEditHistory(t, 0, "# Spec\n\nThe service reads the queue.\n", editHistoryOps...)
	settleEditHistoryAsk(t, h)
	for process, sources := range [][]int{{5, 4}, {5, 6, 5, 4, 5, 6}} {
		ws := newMixEditWalks(h.url)
		if err := ws.prepare(context.Background(), []string{h.doc}); err != nil {
			ws.close()
			t.Fatal(err)
		}
		s := &mixSetup{edits: ws}
		for i, source := range sources {
			status := h.replay(t, s, h.replayed(t, s, uint64(i+1)))
			if _, now := newestVersion(t, h.database.Pool, h.doc); status/100 != 2 || !sameText(now, h.texts[source]) {
				ws.close()
				t.Fatalf("process %d edit %d answered %d holding %q, want source version %d: %q", process, i, status, now, source, h.texts[source])
			}
		}
		ws.close()
	}
}

func TestEditPreparationRefusesAnInvalidDocumentID(t *testing.T) {
	t.Parallel()
	h := fallbackEditHistory(t, false)
	ws := newMixEditWalks(h.url)
	t.Cleanup(ws.close)
	if err := ws.prepare(context.Background(), []string{"not-a-document-id"}); err == nil {
		t.Fatal("preparation accepted an invalid document ID")
	}
	if err := ws.prepare(context.Background(), []string{h.doc}); err != nil {
		t.Fatal(err)
	}
	var source int
	if err := h.database.Pool.QueryRow(context.Background(), `select source_number from public.loadtest_mix_edit_sources where artifact_id = $1::uuid`, h.doc).Scan(&source); err != nil || source != 2 {
		t.Fatalf("source boundary = %d, %v; want 2", source, err)
	}
}

func TestAFallbackTinyFencedInsertionKeepsItsStoredBytes(t *testing.T) {
	t.Parallel()
	h := writeEditHistory(t, 0, "Before.\n\nAfter.\n",
		[]map[string]any{{"op": "insert", "after": "Before.", "markdown": "```\nx\n```"}})
	if _, ok := editOps(h.texts[2], h.texts[1]); ok {
		t.Fatal("fixture does not need fallback")
	}
	s := &mixSetup{edits: newMixEditWalks(h.url)}
	t.Cleanup(s.edits.close)
	if err := s.edits.prepare(context.Background(), []string{h.doc}); err != nil {
		t.Fatal(err)
	}
	for i, source := range []int{1, 2, 1} {
		before, _ := newestVersion(t, h.database.Pool, h.doc)
		status := h.replay(t, s, h.replayed(t, s, uint64(i+1)))
		after, now := newestVersion(t, h.database.Pool, h.doc)
		if status/100 != 2 || after != before+1 || !sameText(now, h.texts[source]) {
			t.Fatalf("edit %d answered %d and wrote %d from %d: %q, want %q", i, status, after, before, now, h.texts[source])
		}
	}
}

func TestADocumentWhoseHistoryReadFailedIsReadAgain(t *testing.T) {
	t.Parallel()
	h := writeEditHistory(t, 0, "# Spec\n\nThe service reads the queue.\n", []map[string]any{{"op": "replace", "find": "reads", "with": "drains"}})
	unreachable, err := url.Parse(h.url)
	if err != nil {
		t.Fatal(err)
	}
	unreachable.Host = "127.0.0.1:1"
	query := unreachable.Query()
	query.Del("host")
	query.Set("connect_timeout", "5")
	unreachable.RawQuery = query.Encode()
	for _, failing := range []string{"query", "connection"} {
		t.Run(failing, func(t *testing.T) {
			ctx := context.Background()
			ws := newMixEditWalks(h.url)
			t.Cleanup(ws.close)
			s := &mixSetup{edits: ws}
			first := ctx
			if failing == "query" {
				if err := ws.connect(ctx); err != nil {
					t.Fatalf("UNKNOWN: connect: %v", err)
				}
				gone, cancel := context.WithCancel(ctx)
				cancel()
				first = gone
			} else {
				ws.pgURL = unreachable.String()
			}
			before, text := newestVersion(t, h.database.Pool, h.doc)
			sent := h.sent(t, first, s, h.replayed(t, s, 1))
			if after, now := newestVersion(t, h.database.Pool, h.doc); len(sent) != 0 || after != before || !sameText(now, text) {
				t.Fatalf("the draw whose history read failed recorded %d answers and left the newest version %d (from %d) holding\n%q\nwant no answer and no version", len(sent), after, before, now)
			}
			if c := ws.counts(); c.Unread != 1 || c.Documents != 0 {
				t.Fatalf("after the failed read the counts are %+v, want one unread edit", c)
			}
			ws.pgURL = h.url
			status := h.replay(t, s, h.replayed(t, s, 2))
			after, now := newestVersion(t, h.database.Pool, h.doc)
			if c, previous := ws.counts(), textOfVersion(t, h.database.Pool, h.doc, before-1); status/100 != 2 || after != before+1 || !sameText(now, previous) || c.Documents != 1 || c.Walked != 1 {
				t.Errorf("the draw after the failed read was answered %d and left the newest version %d (from %d) holding\n%q\nwith the counts %+v, want version %d's text %q",
					status, after, before, now, c, before-1, previous)
			}
		})
	}
}

func TestAnEditOfARestoredDocumentCarriesItsCountOfDeletes(t *testing.T) {
	t.Parallel()
	for _, deletes := range []int64{0, 1} {
		t.Run(fmt.Sprintf("deleted %d times", deletes), func(t *testing.T) {
			t.Parallel()
			h := writeEditHistory(t, 0, "# Spec\n\nThe service reads the queue.\n", []map[string]any{{"op": "replace", "find": "reads", "with": "drains"}})
			if deletes > 0 {
				if _, err := h.database.Pool.Exec(context.Background(), `insert into artifact_deletions (artifact_id, delete_count) values ($1::uuid, $2)`, h.doc, deletes); err != nil {
					t.Fatal(err)
				}
			}
			var bodies []map[string]any
			recorder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				payload, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				var body map[string]any
				if err := json.Unmarshal(payload, &body); err != nil {
					t.Errorf("the replayed edit's body %q: %v", payload, err)
				}
				bodies = append(bodies, body)
				r.Body = io.NopCloser(bytes.NewReader(payload))
				h.handler.ServeHTTP(w, r)
			}))
			t.Cleanup(recorder.Close)
			h.server = recorder
			s := &mixSetup{edits: newMixEditWalks(h.url)}
			t.Cleanup(s.edits.close)
			before, _ := newestVersion(t, h.database.Pool, h.doc)
			status := h.replay(t, s, h.replayed(t, s, 1))
			if after, now := newestVersion(t, h.database.Pool, h.doc); status/100 != 2 || after != before+1 || !sameText(now, h.texts[1]) {
				t.Fatalf("the replayed edit was answered %d and left the newest version %d (from %d) holding\n%q\nwant 2xx and its last edit undone", status, after, before, now)
			}
			count, carried := bodies[0]["delete_count"]
			if deletes == 0 && carried || deletes > 0 && count != float64(deletes) {
				t.Errorf("the replayed edit of a document deleted %d times carried delete_count %v (%t), want %d, or none for 0", deletes, count, carried, deletes)
			}
		})
	}
}

func TestReplayDoesNotRemoveASettledOpenAsk(t *testing.T) {
	t.Parallel()
	h := writeEditHistory(t, 0, "# Spec\n\nThe service reads the queue.\n",
		[]map[string]any{{"op": "insert", "after": "The service reads the queue.", "markdown": editAskBlock}},
		[]map[string]any{{"op": "replace", "find": "reads", "with": "drains"}})
	ctx := context.Background()
	settleEditHistoryAsk(t, h)
	s := &mixSetup{edits: newMixEditWalks(h.url)}
	t.Cleanup(s.edits.close)
	for i := range 6 {
		body := h.replayed(t, s, uint64(i+1)).(*mixEdit)
		calls := 0
		res, sent := body.write(ctx, func(payload any) callResult {
			calls++
			code, answer := editTestCall(t, h.handler, http.MethodPost, "/api/v1/artifacts/"+h.doc+"/edits", "", payload)
			return callResult{status: code, body: answer}
		})
		if sent && !res.ok() {
			t.Fatalf("success edit %d sent an infeasible transition: HTTP %d %s", i, res.status, res.body)
		}
		if !sent && calls != 0 {
			t.Fatalf("unavailable edit %d made %d HTTP calls", i, calls)
		}
		if _, text := newestVersion(t, h.database.Pool, h.doc); !strings.Contains(text, "retry-limit") {
			t.Fatalf("success edit %d removed the settled ask: %q", i, text)
		}
	}
}

func settleEditHistoryAsk(t *testing.T, h editHistory) {
	t.Helper()
	testwait.Until(t, "the history's ask to settle", func() (bool, bool) {
		var open bool
		if err := h.database.Pool.QueryRow(context.Background(), `select exists (select 1 from asks
			where block_artifact_id = $1::uuid and block_id = 'retry-limit' and state = 'open')`, h.doc).Scan(&open); err != nil {
			t.Fatal(err)
		}
		return open, open
	})
}

func TestReplayLeavesAnOnlyAskRemovalUnsent(t *testing.T) {
	t.Parallel()
	h := writeEditHistory(t, 0, "# Spec\n\nThe service reads the queue.\n",
		[]map[string]any{{"op": "insert", "after": "The service reads the queue.", "markdown": editAskBlock}})
	settleEditHistoryAsk(t, h)
	ws := newMixEditWalks(h.url)
	t.Cleanup(ws.close)
	before, text := newestVersion(t, h.database.Pool, h.doc)
	if code, answer := editTestCall(t, h.handler, http.MethodPost, "/api/v1/artifacts/"+h.doc+"/edits", "", map[string]any{
		"ops": []map[string]any{{"op": "delete", "block": "retry-limit"}}, "actor": sessionActor(traceSession),
	}); code != http.StatusBadRequest || !strings.Contains(string(answer), "INVALID_ASK_BLOCK") {
		t.Fatalf("the server guard answered %d %s, want 400 INVALID_ASK_BLOCK", code, answer)
	}
	_, sent := newMixEdit(ws, h.doc, "lt-unavailable", sessionActor(traceSession), false).write(context.Background(), func(body any) callResult {
		t.Fatalf("an infeasible success arrival reached HTTP: %+v", body)
		return callResult{}
	})
	if after, now := newestVersion(t, h.database.Pool, h.doc); sent || after != before || now != text {
		t.Fatalf("unavailable edit sent %t and changed version %d to %d holding %q", sent, before, after, now)
	}
}

// TestAnEditAnsweredUnchangedOwesNoVersion gives the record of the writes the server's answers to an edit. An edit that
// leaves the document as its newest version reads it has no version to look for after the load, and each other one has.
func TestAnEditAnsweredUnchangedOwesNoVersion(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		body string
		want string
	}{
		{`{"applied":1,"changed":false,"version":{"number":4}}`, ""},
		{`{"applied":1,"changed":true,"version":{"number":5}}`, evArtifactVersion},
		{`{"applied":1,"version":{"number":5}}`, evArtifactVersion},
		{`{"applied":1,"changed":fal`, evArtifactVersion},
	} {
		if got := owedEvent(evArtifactVersion, callResult{status: http.StatusOK, body: []byte(c.body)}); got != c.want {
			t.Errorf("the answer %s owes %q, want %q", c.body, got, c.want)
		}
	}
	if got := owedEvent(evCommentEdited, callResult{status: http.StatusOK, body: []byte(`{"changed":false}`)}); got != evCommentEdited {
		t.Errorf("another write's answer with changed false owes %q, want %q", got, evCommentEdited)
	}
}
