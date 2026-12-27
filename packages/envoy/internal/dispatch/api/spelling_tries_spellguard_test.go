package api

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const guardedQuote = "Keep the tide notice here."
const guardedAskBlock = ":::ask{#guarded-question urgency=\"med\" multiple=\"false\"}\nWhich gate opens first?\n:::\n"
const guardedRequestDocument = commandDocumentBefore + "\n" + guardedAskBlock + "\n" + pmdoctest.RespelledTitledParagraph + "\n"

type spellingGuardFixture struct {
	commandDocumentFixture
	documents []string
	broken    *invalidLoadOnceStore
}

type guardedRequest struct {
	name         string
	prepare      func(*testing.T, spellingGuardFixture) func()
	noSpelling   bool
	searchesOnce bool
	broken       bool
	several      bool
}

func newSpellingGuardFixture(t *testing.T, count int, broken bool) spellingGuardFixture {
	t.Helper()
	var failed *invalidLoadOnceStore
	options := testServerOptions{settle: pastTheRun, documentSocket: true}
	if broken {
		options.persistence = func(database *store.Store) docs.VersionedStore {
			failed = &invalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), invalid: make(map[string]bool)}
			return failed
		}
	}
	w := newHeaderCommandWitnessWithOptions(t, options)
	issue := createInteractionIssue(t, w.alice, commandWitnessProject, "Harbour access plan", guardedRequestDocument)
	f := spellingGuardFixture{commandDocumentFixture: commandDocumentFixture{commandWitness: w, issue: issue.Key, artifact: issue.PrimaryArtifactID}, documents: []string{issue.PrimaryArtifactID}, broken: failed}
	for index := 1; index < count; index++ {
		text := strings.Replace(guardedRequestDocument, "guarded-question", fmt.Sprintf("question-%d", index), 1)
		text = strings.Replace(text, "Which gate opens first?", fmt.Sprintf("Which gate opens at %d?", index), 1)
		text += fmt.Sprintf("\nDocument %d.\n", index)
		artifact := createIssueDocument(t, f.alice, f.issue, fmt.Sprintf("notes%d.md", index), text)
		f.documents = append(f.documents, artifact.ID)
	}
	service := routedDocuments(t, f.server)
	for _, document := range f.documents {
		service.SettleNow(document)
	}
	testwait.Until(t, "every guarded ask block to be indexed", func() (int, bool) {
		var indexed int
		if err := f.db.Pool.QueryRow(t.Context(), `select count(*) from asks where block_artifact_id=any($1::uuid[])`, f.documents).Scan(&indexed); err != nil {
			t.Fatal(err)
		}
		return indexed, indexed == count
	})
	return f
}

func guardedSend(t *testing.T, f spellingGuardFixture, method, path string, body any, status int) *httptest.ResponseRecorder {
	t.Helper()
	answer := dispatchRequest(t, f.alice, method, path, body, "")
	requireCommandStatus(t, "the guarded request", answer, status)
	return answer
}

func guardedAnchor(f spellingGuardFixture) map[string]string {
	return map[string]string{"artifact": f.artifact, "quote": guardedQuote}
}

func guardedComment(t *testing.T, f spellingGuardFixture) string {
	t.Helper()
	return decodeBody[model.Comment](t, guardedSend(t, f, "POST", "/api/v1/issues/"+f.issue+"/comments", map[string]any{"body": "Why?", "anchor": guardedAnchor(f)}, 201)).ID
}

func guardedBlockAsk(t *testing.T, f spellingGuardFixture) string {
	t.Helper()
	var id string
	if err := f.db.Pool.QueryRow(t.Context(), `select id::text from asks where block_artifact_id=$1::uuid and block_id='guarded-question'`, f.artifact).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func guardedRequests() map[string][]guardedRequest {
	request := func(method string, path func(spellingGuardFixture) string, body any, status int) func(*testing.T, spellingGuardFixture) func() {
		return func(t *testing.T, f spellingGuardFixture) func() {
			return func() { guardedSend(t, f, method, path(f), body, status) }
		}
	}
	commentAction := func(state string) func(*testing.T, spellingGuardFixture) func() {
		return func(t *testing.T, f spellingGuardFixture) func() {
			id := guardedComment(t, f)
			if state == "open" {
				guardedSend(t, f, "PUT", "/api/v2/comments/"+id+"/state", map[string]string{"state": "resolved"}, 200)
			}
			return func() {
				guardedSend(t, f, "PUT", "/api/v2/comments/"+id+"/state", map[string]string{"state": state}, 200)
			}
		}
	}
	suggestion := func(state string, withdraw bool) func(*testing.T, spellingGuardFixture) func() {
		return func(t *testing.T, f spellingGuardFixture) func() {
			id := f.postSuggestion(t, guardedQuote, "Move it.")
			if withdraw {
				guardedSend(t, f, "PUT", "/api/v2/comments/"+id+"/state", map[string]string{"state": state}, 200)
			}
			return func() {
				if withdraw {
					guardedSend(t, f, "DELETE", "/api/v1/comments/"+id, nil, 200)
				} else {
					guardedSend(t, f, "PUT", "/api/v2/comments/"+id+"/state", map[string]string{"state": state}, 200)
				}
			}
		}
	}
	return map[string][]guardedRequest{
		"writeComment": {
			{name: "comment on quoted words", prepare: func(t *testing.T, f spellingGuardFixture) func() { return func() { guardedComment(t, f) } }},
			{name: "suggestion on quoted words", prepare: func(t *testing.T, f spellingGuardFixture) func() {
				return func() { f.postSuggestion(t, guardedQuote, "Move it.") }
			}},
			{name: "comment without an anchor", noSpelling: true, prepare: request("POST", func(f spellingGuardFixture) string { return "/api/v1/issues/" + f.issue + "/comments" }, map[string]string{"body": "Why?"}, 201)},
			{name: "reply projects and reopens the root mark", noSpelling: true, searchesOnce: true, prepare: func(t *testing.T, f spellingGuardFixture) func() {
				id := guardedComment(t, f)
				guardedSend(t, f, "PUT", "/api/v2/comments/"+id+"/state", map[string]string{"state": "resolved"}, 200)
				return func() {
					guardedSend(t, f, "POST", "/api/v1/issues/"+f.issue+"/comments", map[string]any{"body": "Because.", "reply_to": id}, 201)
				}
			}},
		},
		"openAsk": {{name: "ask on quoted words", prepare: func(t *testing.T, f spellingGuardFixture) func() {
			return func() {
				guardedSend(t, f, "POST", "/api/v1/issues/"+f.issue+"/asks", map[string]any{"question": "Which gate?", "anchor": guardedAnchor(f)}, 201)
			}
		}}},
		"closeAsk": {
			{name: "answer an ask block", prepare: func(t *testing.T, f spellingGuardFixture) func() {
				id := guardedBlockAsk(t, f)
				return func() {
					guardedSend(t, f, "POST", "/api/v1/asks/"+id+"/answer", map[string]any{"text": "North", "expected_edited_at": nil}, 200)
				}
			}},
			{name: "answer an ask on quoted words", noSpelling: true, prepare: func(t *testing.T, f spellingGuardFixture) func() {
				ask := decodeBody[model.Ask](t, guardedSend(t, f, "POST", "/api/v1/issues/"+f.issue+"/asks", map[string]any{"question": "Which gate?", "anchor": guardedAnchor(f)}, 201))
				return func() {
					guardedSend(t, f, "POST", "/api/v1/asks/"+ask.ID+"/answer", map[string]any{"text": "North", "expected_edited_at": nil}, 200)
				}
			}},
			{name: "withdraw an ask block", prepare: func(t *testing.T, f spellingGuardFixture) func() {
				id := guardedBlockAsk(t, f)
				return func() {
					guardedSend(t, f, "POST", "/api/v1/asks/"+id+"/resolve", map[string]string{"kind": "retracted", "reason": "Not needed."}, 200)
				}
			}},
			{name: "resolve an ask block", prepare: func(t *testing.T, f spellingGuardFixture) func() {
				id := guardedBlockAsk(t, f)
				return func() {
					guardedSend(t, f, "POST", "/api/v1/asks/"+id+"/resolve", map[string]string{"kind": "resolved", "reason": "Settled."}, 200)
				}
			}},
			{name: "decline an ask block", prepare: func(t *testing.T, f spellingGuardFixture) func() {
				id := guardedBlockAsk(t, f)
				return func() {
					guardedSend(t, f, "POST", "/api/v1/asks/"+id+"/decline", map[string]string{"note": "Not mine."}, 200)
				}
			}},
		},
		"rewordAsk": {{name: "reword an ask block", prepare: func(t *testing.T, f spellingGuardFixture) func() {
			id := guardedBlockAsk(t, f)
			return func() {
				guardedSend(t, f, "PATCH", "/api/v1/asks/"+id, map[string]any{"question": "Which gate opens last?", "options": []map[string]string{{"label": "North", "description": "By the quay"}, {"label": "South", "description": "By the road"}}}, 200)
			}
		}}},
		"reopenCommentAs": {{name: "reopen a comment", noSpelling: true, searchesOnce: true, prepare: commentAction("open")}},
		"editCommentAs": {{name: "edit a comment", noSpelling: true, searchesOnce: true, prepare: func(t *testing.T, f spellingGuardFixture) func() {
			id := guardedComment(t, f)
			return func() { guardedSend(t, f, "PATCH", "/api/v1/comments/"+id, map[string]string{"body": "Why so?"}, 200) }
		}}},
		"deleteCommentAs": {
			{name: "delete a comment", noSpelling: true, searchesOnce: true, prepare: func(t *testing.T, f spellingGuardFixture) func() {
				id := guardedComment(t, f)
				return func() { guardedSend(t, f, "DELETE", "/api/v1/comments/"+id, nil, 200) }
			}},
			{name: "withdraw an accepted suggestion", noSpelling: true, searchesOnce: true, prepare: suggestion("accepted", true)},
			{name: "withdraw a rejected suggestion", noSpelling: true, searchesOnce: true, prepare: suggestion("rejected", true)},
			{name: "withdraw an open suggestion", prepare: func(t *testing.T, f spellingGuardFixture) func() {
				id := f.postSuggestion(t, guardedQuote, "Move it.")
				return func() { guardedSend(t, f, "DELETE", "/api/v1/comments/"+id, nil, 200) }
			}},
		},
		"commentActionAs": {
			{name: "resolve a comment", noSpelling: true, searchesOnce: true, prepare: commentAction("resolved")},
			{name: "accept a suggestion", prepare: suggestion("accepted", false)},
			{name: "reject a suggestion", noSpelling: true, searchesOnce: true, prepare: suggestion("rejected", false)},
			{name: "undo a command suggestion", noSpelling: true, searchesOnce: true, prepare: func(t *testing.T, f spellingGuardFixture) func() {
				plan := f.approveDocument(t, commandDocumentWords, f.suggestChange(t), 0)
				return func() {
					requireCommandStatus(t, "undo the command suggestion", reverseCommand(f.alice, commandBarRuns+"/"+plan.Run), 200)
				}
			}},
		},
		"recordReview": {
			{name: "review a document", noSpelling: true, prepare: request("POST", func(f spellingGuardFixture) string { return "/api/v1/artifacts/" + f.artifact + "/reviews" }, map[string]string{"state": "approved"}, 201)},
			{name: "review answers its approval request", noSpelling: true, prepare: func(t *testing.T, f spellingGuardFixture) func() {
				guardedSend(t, f, "POST", "/api/v1/artifacts/"+f.artifact+"/approval-requests", map[string]any{}, 201)
				return func() {
					guardedSend(t, f, "POST", "/api/v1/artifacts/"+f.artifact+"/reviews", map[string]string{"state": "approved"}, 201)
				}
			}},
		},
		"requestApproval": {{name: "request approval", noSpelling: true, prepare: request("POST", func(f spellingGuardFixture) string { return "/api/v1/artifacts/" + f.artifact + "/approval-requests" }, map[string]any{}, 201)}},
		"applyEdits":      {{name: "edit adds an ask block", prepare: request("POST", func(f spellingGuardFixture) string { return "/api/v2/artifacts/" + f.artifact + "/edits" }, map[string]any{"ops": []map[string]string{{"op": "insert", "after": "start", "markdown": ":::ask{urgency=\"med\" multiple=\"false\"}\nAnother question?\n:::"}}}, 200)}},
		"storeArtifact": {
			{name: "upload a document", prepare: request("POST", func(f spellingGuardFixture) string { return "/api/v1/issues/" + f.issue + "/artifacts" }, map[string]string{"name": "notes.md", "content": guardedRequestDocument}, 201)},
			{name: "upload a next version", prepare: request("POST", func(f spellingGuardFixture) string { return "/api/v1/issues/" + f.issue + "/artifacts" }, map[string]string{"name": "spec.md", "content": "New start.\n\n" + guardedRequestDocument}, 201)},
		},
		"nameVersion": {{name: "name a version", prepare: request("POST", func(f spellingGuardFixture) string { return "/api/v1/artifacts/" + f.artifact + "/versions" }, map[string]string{"summary": "Named"}, 201)}},
		"rebuildDocument": {{name: "rebuild a document", broken: true, prepare: func(t *testing.T, f spellingGuardFixture) func() {
			if err := routedDocuments(t, f.server).Evict(t.Context(), f.artifact); err != nil {
				t.Fatal(err)
			}
			f.broken.failNextLoad(f.artifact)
			return func() { guardedSend(t, f, "POST", "/api/v2/artifacts/"+f.artifact+"/rebuilds", map[string]any{}, 200) }
		}}},
		"createIssueFrom": {{name: "create an issue with a spec", prepare: request("POST", func(spellingGuardFixture) string { return "/api/v1/issues" }, map[string]any{"project": commandWitnessProject, "title": "Another harbour", "spec": guardedRequestDocument, "force": true}, 201)}},
		"writeIssueAttempt": {
			{name: "close an issue writes its ask blocks", several: true, prepare: request("PATCH", func(f spellingGuardFixture) string { return "/api/v1/issues/" + f.issue }, map[string]string{"status": "done"}, 200)},
			{name: "reopen an issue writes its ask blocks", several: true, prepare: func(t *testing.T, f spellingGuardFixture) func() {
				guardedSend(t, f, "PATCH", "/api/v1/issues/"+f.issue, map[string]string{"status": "done"}, 200)
				return func() {
					guardedSend(t, f, "PATCH", "/api/v1/issues/"+f.issue, map[string]string{"status": "todo"}, 200)
				}
			}},
		},
		"writeHeadingKeep": {{name: "keep a decision under a heading", prepare: func(t *testing.T, f spellingGuardFixture) func() {
			keep := guardedHeadingKeep(t, f)
			return func() { requireCommandStatus(t, "keep the decision", keep(f.alice, ""), 200) }
		}}},
		"writeRunRewrite":        {{name: "worker rewrites an ask block", prepare: guardedRewrite}},
		"sweepClosedIssueAsksTx": {{name: "sweep a closed issue", several: true, prepare: guardedSweep}},
		"repairIssueAsksOf": {
			{name: "repair a closed issue", several: true, prepare: guardedRepair(false)},
			{name: "repair an open issue", several: true, prepare: guardedRepair(true)},
		},
	}
}

func guardedRewrite(t *testing.T, f spellingGuardFixture) func() {
	t.Helper()
	id := guardedBlockAsk(t, f)
	ask, err := f.server.loadAsk(t.Context(), f.db.Pool, id)
	if err != nil {
		t.Fatal(err)
	}
	run := askRewriteRun{askID: id, run: uuid.NewString(), person: model.Actor{Kind: "user", ID: commandWitnessAlice}}
	original, err := encodeJSON(askWordingRead(ask))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Pool.Exec(t.Context(), `insert into ask_rewrites (ask_id,run,state,asked_by,original) values ($1,$2,'rewriting',$3,$4)`, id, run.run, `{"kind":"user","id":"alice@d.example"}`, original); err != nil {
		t.Fatal(err)
	}
	read := reviewer.Text{Body: ask.Question, Options: ask.Options, Multiple: ask.Multiple}
	rewrite := read
	rewrite.Body = "Which gate opens last?"
	return func() {
		_, refused, err := f.server.applyAskRewrite(t.Context(), run, read, rewrite, model.AskRewriteEdit{By: model.RewriteByPerson, AskedBy: run.person})
		if err != nil || refused != "" {
			t.Fatalf("rewrite: refused %q, error %v", refused, err)
		}
	}
}

func guardedIssueClosed(t *testing.T, f spellingGuardFixture) {
	t.Helper()
	if _, err := f.db.Pool.Exec(t.Context(), `update issues set status='done',closed_at=now() where key=$1`, f.issue); err != nil {
		t.Fatal(err)
	}
	appendIssueEvent(t, repairFixture{database: f.db, deps: f.server.deps}, f.issue, "issue.closed", "done", model.Actor{Kind: "user", ID: commandWitnessAlice})
}

func guardedSweep(t *testing.T, f spellingGuardFixture) func() {
	t.Helper()
	guardedIssueClosed(t, f)
	resolution := model.AskResolution{Kind: model.AskResolutionWithdrawn, Actor: model.Actor{Kind: "user", ID: commandWitnessAlice}, Reason: WithdrawnReason(f.issue), At: time.Now().UTC()}
	if _, err := f.db.Pool.Exec(t.Context(), `update asks set state='resolved',resolution=$2 where issue_key=$1`, f.issue, resolution); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := f.server.sweepClosedIssueAsksTx(t.Context(), f.issue, nil, model.Actor{Kind: "user", ID: commandWitnessAlice}); err != nil {
			t.Fatal(err)
		}
	}
}

func guardedRepair(open bool) func(*testing.T, spellingGuardFixture) func() {
	return func(t *testing.T, f spellingGuardFixture) func() {
		if open {
			guardedSend(t, f, "PATCH", "/api/v1/issues/"+f.issue, map[string]string{"status": "done"}, 200)
			if _, err := f.db.Pool.Exec(t.Context(), `update issues set status='todo',closed_at=null where key=$1`, f.issue); err != nil {
				t.Fatal(err)
			}
			appendIssueEvent(t, repairFixture{database: f.db, deps: f.server.deps}, f.issue, "issue.updated", "todo", model.Actor{Kind: "user", ID: commandWitnessAlice})
		} else {
			guardedIssueClosed(t, f)
		}
		return func() {
			got, err := f.server.repairIssueAsksOf(t.Context(), f.issue, nil)
			count := got.Withdrawn
			if open {
				count = got.Restored
			}
			if err != nil || count != len(f.documents) {
				t.Fatalf("repair: %+v, error %v; want %d asks repaired", got, err, len(f.documents))
			}
		}
	}
}

type guardedTryRecorder struct {
	docs.API
	calls       map[string]int
	tries       int
	beforeTries func()
	afterTry    func(int)
}

func (g *guardedTryRecorder) SpellingTries(ctx context.Context, prelock func(context.Context), try func(context.Context)) error {
	pcs := make([]uintptr, 16)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		if name, ok := strings.CutPrefix(frame.Function, "github.com/sjawhar/envoy/internal/dispatch/api.(*server)."); ok && name != "spellingTries" && name != "spellingTriesOf" {
			g.calls[name]++
			break
		}
		if !more {
			break
		}
	}
	if g.beforeTries != nil {
		g.beforeTries()
	}
	return g.API.SpellingTries(ctx, prelock, func(ctx context.Context) {
		g.tries++
		try(ctx)
		if g.afterTry != nil {
			g.afterTry(g.tries)
		}
	})
}

func guardedEventCounts(registry *metrics.Registry) map[string]int {
	counts := map[string]int{}
	recorder := httptest.NewRecorder()
	registry.Handler().ServeHTTP(recorder, httptest.NewRequest("GET", "/metrics", nil))
	for line := range strings.Lines(recorder.Body.String()) {
		if rest, ok := strings.CutPrefix(line, docs.SpellingEventsMetric+`{event="`); ok {
			event, value, _ := strings.Cut(rest, `"} `)
			counts[event], _ = strconv.Atoi(strings.TrimSpace(value))
		}
	}
	return counts
}

func runGuardedRequests(t *testing.T, callers ...string) {
	t.Helper()
	for _, caller := range callers {
		rows := guardedRequests()[caller]
		if len(rows) == 0 {
			t.Errorf("%s has no guarded request to run", caller)
		}
		for _, row := range rows {
			counts := []int{1}
			if row.several {
				counts = []int{1, 2, 4, 5}
			}
			for _, documents := range counts {
				t.Run(fmt.Sprintf("%s/%d documents", row.name, documents), func(t *testing.T) {
					f := newSpellingGuardFixture(t, documents, row.broken)
					write := row.prepare(t, f)
					service := routedDocuments(t, f.server)
					registry := metrics.New()
					service.RegisterSpellingEvents(registry)
					recorder := &guardedTryRecorder{API: f.server.deps.Docs, calls: map[string]int{}}
					f.server.deps.Docs = recorder
					var mu sync.Mutex
					spelled := 0
					restore := docs.SpellingsForTest(func(_, _ string, _ pmdoc.DocumentSpelling) { mu.Lock(); spelled++; mu.Unlock() })
					testcleanup.Add(t, restore)
					pmdoc.SearchViolations()
					write()
					restore()
					f.server.deps.Docs = recorder.API
					events := guardedEventCounts(registry)
					if recorder.calls[caller] == 0 {
						t.Errorf("the request never entered %s's spelling tries: %v", caller, recorder.calls)
					}
					if events["under-lock"] != 0 {
						t.Errorf("%s: %d searches under the owner lock with nobody else writing; want 0", row.name, events["under-lock"])
					}
					if row.several && events["retry"] != 0 {
						t.Errorf("%s (%d documents): %d retries with nobody else writing; want 0", row.name, documents, events["retry"])
					}
					if violations := pmdoc.SearchViolations(); len(violations) > 0 {
						t.Errorf("%s: %d searches under a lock or outside a place; first:\n%s", row.name, len(violations), violations[0])
					}
					mu.Lock()
					searches := spelled
					mu.Unlock()
					runs := 0
					for _, count := range recorder.calls {
						runs += count
					}
					wanted := runs
					if row.searchesOnce {
						wanted++
					}
					if row.noSpelling && (searches != 0 || events["retry"] != 0 || recorder.tries != wanted) {
						t.Errorf("%s: %d spellings, %d retries and %d tries in %d runs, want no spelling, no retry and %d tries: the request changes only a margin record or removes a mark, and renders the document at most once, before its lock", row.name, searches, events["retry"], recorder.tries, runs, wanted)
					}
					if !row.noSpelling && searches == 0 && recorder.tries == runs {
						t.Errorf("%s reached no search: want a spelling or an unwound try beside the titled paragraph", row.name)
					}
					t.Logf("%s, %d documents: retries %d, under-lock %d, spellings %d, tries %d", row.name, documents, events["retry"], events["under-lock"], searches, recorder.tries)
				})
			}
		}
	}
}

//nolint:paralleltest // pmdoc.SearchViolations and docs.SpellingsForTest record process-wide searches.
func TestCommentRequestsSpellBeforeTheirLock(t *testing.T) {
	runGuardedRequests(t, "writeComment", "reopenCommentAs", "editCommentAs", "commentActionAs", "deleteCommentAs")
}

//nolint:paralleltest // pmdoc.SearchViolations and docs.SpellingsForTest record process-wide searches.
func TestAskRequestsSpellBeforeTheirLock(t *testing.T) {
	runGuardedRequests(t, "openAsk", "closeAsk", "rewordAsk")
}

//nolint:paralleltest // pmdoc.SearchViolations and docs.SpellingsForTest record process-wide searches.
func TestArtifactRequestsSpellBeforeTheirLock(t *testing.T) {
	runGuardedRequests(t, "applyEdits", "storeArtifact", "nameVersion", "rebuildDocument")
}

//nolint:paralleltest // pmdoc.SearchViolations and docs.SpellingsForTest record process-wide searches.
func TestReviewRequestsSpellBeforeTheirLock(t *testing.T) {
	runGuardedRequests(t, "recordReview", "requestApproval")
}

//nolint:paralleltest // pmdoc.SearchViolations and docs.SpellingsForTest record process-wide searches.
func TestIssueRequestsSpellBeforeTheirLock(t *testing.T) {
	runGuardedRequests(t, "createIssueFrom", "writeIssueAttempt")
}

//nolint:paralleltest // pmdoc.SearchViolations and docs.SpellingsForTest record process-wide searches.
func TestDocumentJobsSpellBeforeTheirLock(t *testing.T) {
	runGuardedRequests(t, "writeRunRewrite", "sweepClosedIssueAsksTx", "repairIssueAsksOf", "writeHeadingKeep")
}

func TestAnAskEditedBetweenSpellingTriesRefusesTheAnswer(t *testing.T) {
	t.Parallel()
	f := newSpellingGuardFixture(t, 1, false)
	id := guardedBlockAsk(t, f)
	before := readBlockAsk(t, f.alice, id)
	var edited commandDocumentState
	recorder := &guardedTryRecorder{API: f.server.deps.Docs, calls: map[string]int{}}
	recorder.afterTry = func(number int) {
		if number != 1 {
			return
		}
		f.server.deps.Docs = recorder.API
		guardedSend(t, f, "PATCH", "/api/v1/asks/"+id, map[string]any{"question": "Which gate opens last?", "expected_edited_at": before.EditedAt}, 200)
		edited = f.document(t)
		f.server.deps.Docs = recorder
	}
	f.server.deps.Docs = recorder
	response := guardedSend(t, f, "POST", "/api/v1/asks/"+id+"/answer", map[string]any{"text": "North.", "expected_edited_at": before.EditedAt}, 409)
	f.server.deps.Docs = recorder.API
	if !strings.Contains(response.Body.String(), `"code":"ASK_EDITED"`) || recorder.tries != 2 {
		t.Fatalf("answer after the question changed: %s, tries %d; want ASK_EDITED on the second try", response.Body, recorder.tries)
	}
	if ask := readBlockAsk(t, f.alice, id); ask.State != "open" || ask.Answer != nil || ask.Question != "Which gate opens last?" {
		t.Fatalf("the refused answer changed the edited ask: %+v", ask)
	}
	f.requireDocument(t, "the refused answer leaves the edited block unchanged", edited)
	var answers int
	if err := f.db.Pool.QueryRow(t.Context(), `select count(*) from events where type='ask.answered' and payload->>'id'=$1`, id).Scan(&answers); err != nil {
		t.Fatal(err)
	}
	if answers != 0 {
		t.Fatalf("the refused answer stored %d answer events; want none", answers)
	}
}

//nolint:paralleltest // pmdoc.SearchViolations and docs.SpellingsForTest record process-wide searches.
func TestDocumentRecordWritesNeedNoSpellingTry(t *testing.T) {
	for _, name := range []string{"plan review", "keep a decision"} {
		t.Run(name, func(t *testing.T) {
			f := newSpellingGuardFixture(t, 1, false)
			document := createIssueDocument(t, f.alice, f.issue, "plan.md", guardedRequestDocument+"\n:::decision{#guarded-decision}\nKeep the quay open.\n:::\n")
			service := routedDocuments(t, f.server)
			service.SettleNow(document.ID)
			testwait.Until(t, "the decision block to settle and be indexed", func() (bool, bool) {
				var ready bool
				if err := f.db.Pool.QueryRow(t.Context(), `
					select exists (select 1 from document_blocks where artifact_id=$1 and block_id='guarded-decision')
						and not exists (select 1 from doc_settlements_pending where artifact_id=$1)
				`, document.ID).Scan(&ready); err != nil {
					t.Fatal(err)
				}
				return ready, ready
			})
			write := func() {
				guardedSend(t, f, "POST", "/api/v1/artifacts/"+document.ID+"/plan-reviews", map[string]any{"version": 1}, 201)
			}
			if name == "keep a decision" {
				var sum string
				for _, decision := range readIssueDecisions(t, f.alice, f.issue).Decisions {
					if decision.BlockID == "guarded-decision" {
						sum = decision.TextSHA256
					}
				}
				if sum == "" {
					t.Fatal("the indexed decision has no text hash")
				}
				write = func() {
					guardedSend(t, f, "POST", "/api/v1/artifacts/"+document.ID+"/blocks/guarded-decision/keep", map[string]string{"text_sha256": sum}, 200)
				}
			}
			var before int
			if err := f.db.Pool.QueryRow(t.Context(), `select max(number) from artifact_versions where artifact_id=$1`, document.ID).Scan(&before); err != nil {
				t.Fatal(err)
			}
			recorder := &guardedTryRecorder{API: f.server.deps.Docs, calls: map[string]int{}}
			f.server.deps.Docs = recorder
			registry := metrics.New()
			service.RegisterSpellingEvents(registry)
			var spelled atomic.Int64
			restore := docs.SpellingsForTest(func(_, _ string, _ pmdoc.DocumentSpelling) { spelled.Add(1) })
			testcleanup.Add(t, restore)
			pmdoc.SearchViolations()
			write()
			restore()
			f.server.deps.Docs = recorder.API
			var after int
			if err := f.db.Pool.QueryRow(t.Context(), `select max(number) from artifact_versions where artifact_id=$1`, document.ID).Scan(&after); err != nil {
				t.Fatal(err)
			}
			if before != after || recorder.tries != 0 || spelled.Load() != 0 {
				t.Errorf("%s: version %d -> %d, tries %d, spellings %d; want no document write, try or spelling", name, before, after, recorder.tries, spelled.Load())
			}
			if counts := guardedEventCounts(registry); counts["under-lock"] != 0 || counts["retry"] != 0 {
				t.Errorf("%s: spelling events %v; want no retry or search under the lock", name, counts)
			}
			if violations := pmdoc.SearchViolations(); len(violations) != 0 {
				t.Errorf("%s: searches under a lock or outside a place: %v", name, violations)
			}
			t.Logf("%s: writes no document, spells no tree, enters no spelling tries", name)
		})
	}
}

var spellingTryHelpers = map[string]bool{"spellingTries": true, "spellingTriesOf": true}

func runsSpellingTries(selector *ast.SelectorExpr) bool {
	return spellingTryHelpers[selector.Sel.Name] || selector.Sel.Name == "SpellingTries"
}

func eachMethodCall(t *testing.T, visit func(function *ast.FuncDecl, call *ast.CallExpr, selector *ast.SelectorExpr)) {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			ast.Inspect(function.Body, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					if selector, ok := call.Fun.(*ast.SelectorExpr); ok {
						visit(function, call, selector)
					}
				}
				return true
			})
		}
	}
}

func testsNamingGuardedRequests(t *testing.T) map[string][]string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "spelling_tries_spellguard_test.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	named := map[string][]string{}
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Body == nil || !strings.HasPrefix(function.Name.Name, "Test") {
			continue
		}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			if name, ok := call.Fun.(*ast.Ident); !ok || name.Name != "runGuardedRequests" {
				return true
			}
			for _, argument := range call.Args[1:] {
				caller, ok := argument.(*ast.BasicLit)
				if !ok {
					t.Errorf("%s must name each guarded caller in a string literal", function.Name.Name)
					continue
				}
				name := strings.Trim(caller.Value, `"`)
				named[name] = append(named[name], function.Name.Name)
			}
			return true
		})
	}
	return named
}

func TestEverySpellingTryCallerHasAGuardedRequest(t *testing.T) {
	t.Parallel()
	rows, named := guardedRequests(), testsNamingGuardedRequests(t)
	seen := map[string]bool{}
	eachMethodCall(t, func(function *ast.FuncDecl, _ *ast.CallExpr, selector *ast.SelectorExpr) {
		caller := function.Name.Name
		if !runsSpellingTries(selector) || spellingTryHelpers[caller] {
			return
		}
		seen[caller] = true
		if len(rows[caller]) == 0 {
			t.Errorf("%s calls %s but has no request beside a searched paragraph", caller, selector.Sel.Name)
		}
	})
	for caller := range rows {
		if !seen[caller] {
			t.Errorf("guarded caller %s no longer calls spelling tries", caller)
		}
		if len(named[caller]) != 1 {
			t.Errorf("tests %v run the guarded requests of %s; want exactly one", named[caller], caller)
		}
	}
	if len(seen) == 0 {
		t.Fatal("no spelling try callers found")
	}
	t.Logf("%d spelling try callers each have a guarded request that one test runs", len(seen))
}

func TestEveryDocumentLedgerIsJoinedInASpellingTry(t *testing.T) {
	t.Parallel()
	writesNoDocument := map[string]string{
		"server.joinExistingOutage": "it adds a comment to the outage's issue",
		"MergeBotTeller.Tell":       "it adds a comment to a pull request's issue",
		"server.takeParentApproval": "it records reviews of versions that are stored already",
		"server.recordPlanReview":   "it records a review of a version that is stored already",
		"statusChangeRun.finish":    "it adds a comment to the issue that the change names",
	}
	inTry, inTryCalls := map[string]bool{}, map[*ast.CallExpr]bool{}
	joiners, excused := map[string]bool{}, map[string]bool{}
	type methodCall struct {
		function string
		call     *ast.CallExpr
		method   string
	}
	var calls []methodCall
	var joins []*ast.FuncDecl
	eachMethodCall(t, func(function *ast.FuncDecl, call *ast.CallExpr, selector *ast.SelectorExpr) {
		calls = append(calls, methodCall{function.Name.Name, call, selector.Sel.Name})
		if on, ok := selector.X.(*ast.SelectorExpr); ok && selector.Sel.Name == "Join" && on.Sel.Name == "Docs" {
			joins = append(joins, function)
		}
		if !runsSpellingTries(selector) || spellingTryHelpers[function.Name.Name] {
			return
		}
		try, ok := call.Args[len(call.Args)-1].(*ast.FuncLit)
		if !ok {
			t.Errorf("%s hands its spelling tries a function that this check cannot read; want a function literal", function.Name.Name)
			return
		}
		ast.Inspect(try, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				if selector, ok := call.Fun.(*ast.SelectorExpr); ok {
					inTry[selector.Sel.Name] = true
					inTryCalls[call] = true
				}
			}
			return true
		})
	})
	for _, function := range joins {
		name := function.Name.Name
		if function.Recv != nil {
			receiver := function.Recv.List[0].Type
			if pointer, ok := receiver.(*ast.StarExpr); ok {
				receiver = pointer.X
			}
			if named, ok := receiver.(*ast.Ident); ok {
				name = named.Name + "." + name
			}
		}
		switch {
		case inTry[function.Name.Name]:
			joiners[function.Name.Name] = true
		case writesNoDocument[name] != "":
			excused[name] = true
		default:
			t.Errorf("%s joins a document ledger outside spelling tries, where a write of a document searches under its owner lock: run it in tries, or name here why it writes no document", name)
		}
	}
	for _, called := range calls {
		if joiners[called.method] && !inTryCalls[called.call] {
			t.Errorf("%s calls %s outside spelling tries", called.function, called.method)
		}
	}
	for name := range writesNoDocument {
		if !excused[name] {
			t.Errorf("%s no longer joins a document ledger outside spelling tries: take its exception out", name)
		}
	}
	if len(joiners) == 0 {
		t.Fatal("no document ledger is joined in a spelling try")
	}
}
