package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
)

const editRoute = "POST /api/v1/artifacts/{id}/edits"

func newEditTestServer(t *testing.T, database *store.Store, deferBlocks int) http.Handler {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	broker := events.NewBroker()
	ident := identity.HeaderIdentity{People: peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("edit-test-signing-key"), nil)}
	tokens, err := auth.ParseSharedAgentTokens(mixAgentToken)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	docSvc := docs.New(docs.Deps{Store: database, Events: broker, Identity: ident, DeferBlockIndexBlocks: deferBlocks})
	deps, err := dispatchapi.NewDeps(dispatchapi.DepsInput{Store: database, Identity: ident, Docs: docSvc, Events: broker, AgentTokens: tokens})
	if err != nil {
		cancel()
		t.Fatalf("api.NewDeps: %v", err)
	}
	mux := http.NewServeMux()
	bg := dispatchapi.Register(mux, ctx, deps)
	t.Cleanup(func() {
		cancel()
		bg.Wait()
		if err := docSvc.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown docs service: %v", err)
		}
	})
	return mux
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

func (h editHistory) replay(t *testing.T, s *mixSetup, body any) int {
	t.Helper()
	mr := newMixRun(s, newLogger("test", io.Discard))
	entry := &mixEntry{Name: editRoute, Method: http.MethodPost, Route: "/api/v1/artifacts/{id}/edits", Kind: kindWrite,
		source: &mixRoute{AnswerBytes: mixBytes{P50: 100, P95: 200}}}
	recs := newCollector[reqRec](1)
	mr.send(context.Background(), newAPI(h.server.URL, mixAgentToken, 1), mixRequest{entry: entry, method: http.MethodPost,
		path: "/api/v1/artifacts/" + h.doc + "/edits", caller: accesslog.KindSession, credential: accesslog.KindSharedToken, marker: 1, body: body}, true, recs)
	sent := recs.snapshot()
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

// TestAReplayedEditWritesTheVersionBesideItsDocumentsNewest: a document whose edits wrote a
// paragraph, a word, an ask block, a list and a deletion is replayed through the mix's edit body
// (genArtifactEdit, mixRun.send) on a server built at the head: each replayed edit is answered 2xx,
// writes one new version, and leaves the document's text that of the version before or after the
// one it held, so the walk undoes the five edits and redoes them. Its control, the body the replay
// sent before (no operations), is answered 200 and writes no version and changes no text.
func TestAReplayedEditWritesTheVersionBesideItsDocumentsNewest(t *testing.T) {
	t.Parallel()
	h := writeEditHistory(t, 0, "# Spec\n\nThe service reads the queue.\n", editHistoryOps...)
	s := &mixSetup{edits: newMixEditWalks(h.url)}
	t.Cleanup(s.edits.close)

	before, text := newestVersion(t, h.database.Pool, h.doc)
	for _, control := range []map[string]any{
		{"ops": []any{}, "summary": "load replay"},
		{"ops": []any{}, "summary": "load replay", "actor": sessionActor(traceSession)},
	} {
		status := h.replay(t, s, control)
		if after, now := newestVersion(t, h.database.Pool, h.doc); after != before || !sameText(now, text) {
			t.Fatalf("the control edit %v was answered %d and wrote version %d (from %d): the control no longer writes nothing", control, status, after, before)
		}
		t.Logf("the control edit %v was answered %d and wrote no version", control, status)
	}

	want := []int{5, 4, 3, 2, 1, 2, 3, 4, 5, 6, 5}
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

// TestAReplayedEditIndexesItsOwnExcerpts: an edit through the API writes its version's block index
// and excerpts in its own request at any size, since only a room's settlement leaves a version's
// blocks to the block index (docs' versionWrite.deferBlockIndex, settlement_version.go). So on a
// server that leaves to the block index any version of more than one block
// (DeferBlockIndexBlocks 1, production's is 2,000), a replayed edit of a document that mentions
// another issue owes the reference excerpt reconciliation nothing: its count (backgroundLoops)
// stays 0, and refs_forms_owed holds no row of the document. The edits route cannot feed that
// loop; a settled room's version or a new document above the bound does.
func TestAReplayedEditIndexesItsOwnExcerpts(t *testing.T) {
	t.Parallel()
	h := writeEditHistory(t, 1, "# Spec\n\nThe queue's other end is ED-1.\n\nThe service reads the queue.\n",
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
	s := &mixSetup{edits: newMixEditWalks(h.url)}
	t.Cleanup(s.edits.close)
	if status := h.replay(t, s, h.replayed(t, s, 1)); status/100 != 2 {
		t.Fatalf("the replayed edit was answered %d, want 2xx", status)
	}
	if n := loopCount(t, h.database.Pool, "reference excerpt reconciliation"); n != 0 {
		t.Errorf("after the replayed edit the reference excerpt reconciliation counts %d documents, want 0", n)
	}
	var owed bool
	if err := h.database.Pool.QueryRow(ctx, `select exists (select 1 from refs_forms_owed where kind = 'artifact' and id = $1::uuid)`, h.doc).Scan(&owed); err != nil || owed {
		t.Errorf("after the replayed edit refs_forms_owed holds the document %t (%v), want no row", owed, err)
	}
	if v, _ := newestVersion(t, h.database.Pool, h.doc); v != h.newest+1 {
		t.Errorf("the replayed edit left the newest version %d, want %d", v, h.newest+1)
	}
}

// TestAnEditWalkTheServerRefusesAtItsEndFallsBack: a walk whose first undo the server refuses has
// no edit to turn to at the document's newest version, so its next edit adds a paragraph the size
// of the document's last edit at its end, and the one after takes it out again.
func TestAnEditWalkTheServerRefusesAtItsEndFallsBack(t *testing.T) {
	t.Parallel()
	w := planEditWalk([]mixEditVersion{{number: 2, text: "# Spec\n\nThe service drains the queue.\n"}, {number: 1, text: "# Spec\n\nThe service reads the queue.\n"}}, "ltpad")
	body, down := w.next()
	if !down || len(body.Ops) != 1 || body.Ops[0].Op != "replace" {
		t.Fatalf("the walk's first edit is %+v (down %t), want the undo of the last edit", body, down)
	}
	w.answered(down, false)
	body, down = w.next()
	if !w.fallback || len(body.Ops) != 1 || body.Ops[0].Op != "insert" || body.Ops[0].After != "end" || !strings.HasPrefix(body.Ops[0].Markdown, "ltpad") {
		t.Fatalf("after the refused undo the walk's next edit is %+v, want the fallback paragraph inserted at the end", body)
	}
	w.answered(down, true)
	if body, _ = w.next(); len(body.Ops) != 1 || body.Ops[0].Op != "delete" || !strings.HasPrefix(body.Ops[0].Find, "ltpad") {
		t.Errorf("after the fallback paragraph landed the walk's next edit is %+v, want it deleted", body)
	}
}
