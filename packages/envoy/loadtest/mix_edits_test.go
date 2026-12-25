package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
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
		path: "/api/v1/artifacts/" + h.doc + "/edits", caller: accesslog.KindSession, credential: accesslog.KindSharedToken, marker: 1, body: body}, true, recs)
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
	control := map[string]any{"ops": []any{}, "summary": "load replay", "actor": sessionActor(traceSession)}
	status := h.replay(t, s, control)
	if after, now := newestVersion(t, h.database.Pool, h.doc); status != http.StatusOK || after != before || !sameText(now, text) {
		t.Fatalf("the control edit %v was answered %d and wrote version %d (from %d), want 200 and no version", control, status, after, before)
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
// no edit to turn to at the document's newest version, so it turns to a copy of the document's last
// change at its end. Its set-up, which the replay sends outside the measured arrivals, inserts the
// newer text's copy, and the walk's next edit turns that copy into the older text. When the server
// refuses that edit, the walk's next edit is the same turn again.
func TestAnEditWalkTheServerRefusesAtItsEndFallsBack(t *testing.T) {
	t.Parallel()
	w := planEditWalk([]mixEditVersion{{number: 2, text: "# Spec\n\nThe service drains the queue.\n"}, {number: 1, text: "# Spec\n\nThe service reads the queue.\n"}}, "ltpad")
	body, down := w.next()
	if !down || len(body.Ops) != 1 || body.Ops[0].Op != "replace" {
		t.Fatalf("the walk's first edit is %+v (down %t), want the undo of the last edit", body, down)
	}
	w.answered(down, false)
	setup := w.setup
	if setup == nil || len(setup.Ops) != 1 || setup.Ops[0].Op != "insert" || setup.Ops[0].After != "end" ||
		!strings.Contains(setup.Ops[0].Markdown, "\nThe service drains the queue.\n") || strings.Contains(setup.Ops[0].Markdown, "reads") {
		t.Fatalf("after the refused undo the walk's set-up is %+v, want the newer text's copy inserted at the end", setup)
	}
	copied := editCopyBlock.FindStringSubmatch(setup.Ops[0].Markdown)
	body, down = w.next()
	if !w.fallback || copied == nil || len(body.Ops) != 2 || body.Ops[0].Op != "delete" || body.Ops[0].Block != copied[1] || body.Ops[1].Op != "insert" || body.Ops[1].After != "end" ||
		!strings.Contains(body.Ops[1].Markdown, "{#"+copied[1]+"}\nThe service reads the queue.\n") {
		t.Fatalf("after the refused undo the walk's next edit is %+v, want the set-up's copy (%q) turned into the older text", body, copied)
	}
	w.answered(down, false)
	if again, downAgain := w.next(); !w.fallback || downAgain != down || !reflect.DeepEqual(again, body) {
		t.Errorf("after the server refused the copy's turn the walk's next edit is %+v (down %t), want the same turn %+v again", again, downAgain, body)
	}
}

// TestAnEditWalkOfAHistoryWithNoChangeWritesNothing: a document whose newest versions hold one text,
// or texts that differ only in the blank lines between their blocks, has no change to replay in
// place or on a copy, so a draw of it sends no edit.
func TestAnEditWalkOfAHistoryWithNoChangeWritesNothing(t *testing.T) {
	t.Parallel()
	for name, vs := range map[string][]mixEditVersion{
		"one text":    {{number: 2, text: "# Spec\n\nThe service reads the queue.\n"}, {number: 1, text: "# Spec\n\nThe service reads the queue.\n"}},
		"blank lines": {{number: 2, text: "# Spec\n\n\nThe service reads the queue.\n"}, {number: 1, text: "# Spec\n\nThe service reads the queue.\n"}},
	} {
		t.Run(name, func(t *testing.T) {
			const id = "6f9619ff-8b86-4d11-b42d-000000000002"
			ws := newMixEditWalks("")
			ws.slots[id] = &mixEditSlot{read: true, walk: planEditWalk(vs, "ltpad")}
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

// TestACopysRefusedSetUpSendsNoEdit: a draw of a document whose last change the walk replays on a
// copy sends the copy's set-up before its measured edit. When the server refuses the set-up, the
// draw sends no measured edit, and the next draw sends the set-up again and then turns the copy
// into the older text.
func TestACopysRefusedSetUpSendsNoEdit(t *testing.T) {
	t.Parallel()
	const id = "6f9619ff-8b86-4d11-b42d-000000000003"
	ws := newMixEditWalks("")
	ws.slots[id] = &mixEditSlot{read: true, walk: planEditWalk([]mixEditVersion{
		{number: 2, text: strings.Join(editRewrittenTo, "\n\n") + "\n"},
		{number: 1, text: strings.Join(editRewrittenFrom, "\n\n") + "\n"},
	}, "ltcopy")}
	var sent [][]replayEditOp
	answer := http.StatusConflict
	call := func(body any) callResult {
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Ops []replayEditOp `json:"ops"`
		}
		if err := json.Unmarshal(payload, &got); err != nil {
			t.Fatal(err)
		}
		sent = append(sent, got.Ops)
		return callResult{status: answer}
	}
	inserts := func(ops []replayEditOp, text string) bool {
		return len(ops) == 1 && ops[0].Op == "insert" && ops[0].After == "end" && strings.HasPrefix(ops[0].Markdown, ":::callout{#ltcopyv2}\n") && strings.Contains(ops[0].Markdown, text)
	}
	if _, measured := newMixEdit(ws, id, "lt-first", nil, false).write(context.Background(), call); measured || len(sent) != 1 || !inserts(sent[0], editRewrittenTo[0]) {
		t.Fatalf("the draw whose set-up the server refused was measured %t and sent %+v, want the newer text's copy inserted alone", measured, sent)
	}
	sent, answer = nil, http.StatusOK
	res, measured := newMixEdit(ws, id, "lt-second", nil, false).write(context.Background(), call)
	if !measured || res.status != http.StatusOK || len(sent) != 2 || !inserts(sent[0], editRewrittenTo[0]) ||
		len(sent[1]) != 2 || sent[1][0].Op != "delete" || sent[1][0].Block != "ltcopyv2" || !inserts(sent[1][1:], editRewrittenFrom[0]) {
		t.Fatalf("the next draw was measured %t (answered %d) and sent %+v, want the set-up again and then the copy turned into the older text", measured, res.status, sent)
	}
	if c := ws.counts(); c.SetUps != 2 || c.SetUpsFailed != 1 || c.Fallback != 1 || c.NotLanded != 0 {
		t.Errorf("the edit counts are %+v, want two set-ups, one of them failed, and one fallback edit", c)
	}
}

var editCopyBlock = regexp.MustCompile(`^:{3,}callout\{#([^\s}]+)\}\n`)

// TestAFallbackCopyHoldsOnlyTheChangedBlocks: a typed block that holds another closes with a fence of
// four colons, and the document splits into blocks at that close, so the copy of a change after it
// holds the one paragraph the change rewrote, not the rest of the document.
func TestAFallbackCopyHoldsOnlyTheChangedBlocks(t *testing.T) {
	t.Parallel()
	head := "::::decision{#queue}\nWe keep one queue.\n\n:::reading{#why}\nIt is enough.\n:::\n::::\n\n"
	removed, added := changedChunks(head+"The service reads the queue.\n\nIt keeps no state.\n", head+"The service drains the queue.\n\nIt keeps no state.\n")
	if !slices.Equal(removed, []string{"The service reads the queue."}) || !slices.Equal(added, []string{"The service drains the queue."}) {
		t.Errorf("the change's blocks are %q for %q, want the one paragraph it rewrote", removed, added)
	}
}

// TestAnEditWalkCrossesATypedBlockThatHoldsAnother: a document holds a callout that holds another,
// which the server writes with fences of four colons outside and three inside. Its edits replace a
// word in the paragraph after that block and then delete the block by its id, and the walk replays
// both, down and back up, on a server built at the head, with no fallback edit.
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
	if c := s.edits.counts(); c.Walked != int64(len(want)) || c.Fallback != 0 || c.SetUps != 0 || c.NotLanded != 0 {
		t.Errorf("the edit counts are %+v, want %d walked edits and no fallback edit, set-up or refused edit", c, len(want))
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

// TestAFallbackEditWritesTheKindSizeAsksAndMentionsOfTheRecordedChange: a document's last edit
// rewrote all five of its blocks, an ask and a mention of ED-1 among them, which the walk cannot
// replay in place (editOps). Each replayed edit of it then writes that change on a copy at the
// document's end. Before the first, a set-up writes the newer blocks' copy outside the measured
// arrivals: the replay records one answer, and the set-up writes a version of its own. Each
// replayed edit, the first included, turns the copy into the older blocks or back, so each removes
// and adds what the recorded change or its undo did, within a tenth of its bytes and with as many
// asks and mentions on each side, and the server indexes the copy's ask and adds and drops the
// document's mention of ED-1.
func TestAFallbackEditWritesTheKindSizeAsksAndMentionsOfTheRecordedChange(t *testing.T) {
	t.Parallel()
	spec := strings.Join([]string{editRewrittenFrom[0], editRewrittenFrom[1], editAskBlock, editRewrittenFrom[3], editRewrittenFrom[4]}, "\n\n") + "\n"
	var rewrite []map[string]any
	for i, from := range editRewrittenFrom {
		rewrite = append(rewrite, map[string]any{"op": "replace", "find": from, "with": editRewrittenTo[i]})
	}
	h := writeEditHistory(t, 0, spec, rewrite)
	if _, ok := editOps(h.texts[2], h.texts[1]); ok {
		t.Fatalf("UNKNOWN: the walk replays the rewrite\n%q\nin place, want a change it cannot replay", h.texts[2])
	}
	recorded := changeOf(h.texts[1], h.texts[2])
	if !strings.Contains(recorded.removed, "ED-1") || strings.Contains(recorded.added, "ED-1") || !strings.Contains(recorded.added, ":::ask{") {
		t.Fatalf("UNKNOWN: the recorded change is %s, want an ask on both sides and ED-1 dropped", recorded)
	}
	ctx := context.Background()
	count := func(sql string) int {
		t.Helper()
		var n int
		if err := h.database.Pool.QueryRow(ctx, sql, h.doc).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	asks := func() int {
		return count(`select count(*)::int from document_blocks where artifact_id = $1::uuid and type = 'ask'`)
	}
	mentions := func() int {
		return count(`select count(*)::int from refs where from_kind = 'artifact' and from_id = $1`)
	}
	baseAsks, baseMentions := asks(), mentions()
	s := &mixSetup{edits: newMixEditWalks(h.url)}
	t.Cleanup(s.edits.close)

	want := []struct {
		change         editChange
		asks, mentions int
	}{
		{recorded.inverse(), baseAsks + 1, baseMentions + 1},
		{recorded, baseAsks + 1, baseMentions},
		{recorded.inverse(), baseAsks + 1, baseMentions + 1},
		{recorded, baseAsks + 1, baseMentions},
	}
	setUp := editChange{added: recorded.added}
	for i, w := range want {
		number, _ := newestVersion(t, h.database.Pool, h.doc)
		status := h.replay(t, s, h.replayed(t, s, uint64(i+1)))
		after, now := newestVersion(t, h.database.Pool, h.doc)
		wrote := 1
		if i == 0 {
			wrote = 2
		}
		if status/100 != 2 || after != number+wrote {
			t.Fatalf("replayed edit %d was answered %d and left the newest version %d (from %d), want 2xx and %d", i+1, status, after, number, number+wrote)
		}
		if i == 0 {
			if got := changeOf(textOfVersion(t, h.database.Pool, h.doc, number), textOfVersion(t, h.database.Pool, h.doc, number+1)); !got.matches(setUp) {
				t.Fatalf("the set-up before replayed edit 1 %s\nwant it to have %s", got, setUp)
			}
		}
		if got := changeOf(textOfVersion(t, h.database.Pool, h.doc, after-1), now); !got.matches(w.change) {
			t.Fatalf("replayed edit %d %s\nwant it to have %s\n(text after it: %q)", i+1, got, w.change, now)
		}
		if a, m := asks(), mentions(); a != w.asks || m != w.mentions {
			t.Fatalf("after replayed edit %d the server indexes %d asks and %d mentions of the document, want %d and %d", i+1, a, m, w.asks, w.mentions)
		}
	}
	if c := s.edits.counts(); c.Fallback != int64(len(want)) || c.SetUps != 1 || c.SetUpsFailed != 0 || c.Walked != 0 || c.NotLanded != 0 {
		t.Errorf("the edit counts are %+v, want %d fallback edits, one set-up and no walked or refused edit", c, len(want))
	}
}

// TestADocumentWhoseHistoryReadFailedIsReadAgain: a draw whose read of the document's versions fails,
// at its query or at the connection, sends nothing: the server writes no version and the replay
// records no answer. The next draw of that document reads its versions again and undoes its last
// edit.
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

// TestAnEditOfARestoredDocumentCarriesItsCountOfDeletes: a document deleted once and restored holds
// a count of deletes of 1 (artifact_deletions), and the server refuses an edit made at another count
// (docs' refuseStaleContent). So the replayed edit of such a document carries delete_count 1 and
// lands, and the replayed edit of a document never deleted carries no count.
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
