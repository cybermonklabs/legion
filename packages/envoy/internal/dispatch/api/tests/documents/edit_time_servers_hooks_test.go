//go:build !race && testhooks

package documents_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const roomQuestionWait = 500 * time.Millisecond

type roomQuestion struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Room  string `json:"room"`
	heard time.Time
}

func newServerEditRig(t *testing.T, database *store.Store, customize ...func(*testserver.TestServerOptions)) *editRig {
	t.Helper()
	tracer := &editTracer{}
	return &editRig{
		editServer: newEditServer(t, database, tracer, customize...),
		second:     newEditServer(t, database, nil, customize...),
		tracer:     tracer,
	}
}

func (e timedEdit) phaseAt(when time.Time) editPhase {
	if when.Before(e.granted) {
		return beforeTheLock
	}
	if when.Before(e.granted.Add(e.hold)) {
		return underTheLock
	}
	return afterTheCommit
}

func listenInSilence(t *testing.T, database *store.Store) <-chan roomQuestion {
	t.Helper()
	return listenToQuestions(t, database, docs.ListenerApplicationPrefix+uuid.NewString())
}

func listenToQuestions(t *testing.T, database *store.Store, application string) <-chan roomQuestion {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	conn, err := database.Pool.Dedicated(ctx, application)
	if err != nil {
		stop()
		t.Fatalf("connect %s: %v", application, err)
	}
	questions, ended := make(chan roomQuestion, 16), make(chan struct{})
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, "listen dispatch_doc_query"); err != nil {
		stop()
		t.Fatalf("listen for the other servers' questions: %v", err)
	}
	go func() {
		defer close(ended)
		for {
			notification, err := conn.WaitForNotification(ctx)
			if err != nil {
				return
			}
			question := roomQuestion{heard: time.Now()}
			if err := json.Unmarshal([]byte(notification.Payload), &question); err != nil {
				t.Errorf("a question that does not decode: %v", err)
			}
			select {
			case questions <- question:
			case <-ctx.Done():
				return
			}
		}
	}()
	testcleanup.Add(t, func() {
		stop()
		<-ended
	})
	return questions
}

type editAnswer struct {
	edit timedEdit
	err  error
}

func (r *editRig) sends(t *testing.T, document editedDocument, edit editRequest) <-chan editAnswer {
	t.Helper()
	answered := make(chan editAnswer, 1)
	go func() {
		timed, err := r.try(t, document, edit)
		answered <- editAnswer{edit: timed, err: err}
	}()
	return answered
}

func replaces(find, with string) []model.EditOp {
	return []model.EditOp{{Op: "replace", Find: find, With: with}}
}

func requireEditRefused(t *testing.T, what string, err error, code apicode.Code) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), code.V1Name()) {
		t.Fatalf("%s: %v, want the refusal %s", what, err, code.V1Name())
	}
}

func TestAnEditAsksTheOtherServersBeforeItsLock(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name        string
		edit        editRequest
		text        string
		conditional bool
		judged      bool
	}{
		{"without a precondition", editRequest{ops: replaces("The first place.", "The first place again.")}, "The first place again.", false, true},
		{"with a precondition", editRequest{ops: replaces("The second place.", "The second place again.")}, "The second place again.", true, true},
		{"insert", editRequest{ops: []model.EditOp{{Op: "insert", After: "The first place.", Markdown: "A place between."}}}, "A place between.", false, true},
		{"guarded delete", editRequest{ops: []model.EditOp{{Op: "delete", Find: "The second place."}}}, "The first place.", true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := clocktest.New(time.Now())
			rig := newServerEditRig(t, storetest.Open(t), func(options *testserver.TestServerOptions) { options.DocumentClock, options.Settle = fake, 0 })
			document := rig.upload(t, "asked.md", "# Asked\n\nThe first place.\n\nThe second place.\n")
			if test.conditional {
				test.edit.guard = rig.guard(t, document, editPlace{block: rig.blockWith(t, document, "The second place.")})
			}
			apitest.RunDocumentRoomSync(t, rig.database, rig.documents)
			questions := listenInSilence(t, rig.database)
			answered := rig.sends(t, document, test.edit)
			var heard []roomQuestion
			var got editAnswer
			ctx := testwait.Context(t)
		waiting:
			for {
				select {
				case question := <-questions:
					fake.AwaitArmedAt(t, fmt.Sprintf("the wait for the silent server's answer after %d questions", len(heard)), fake.Now().Add(roomQuestionWait))
					heard = append(heard, question)
					fake.Advance(roomQuestionWait)
				case got = <-answered:
					break waiting
				case <-ctx.Done():
					t.Fatal("the edit did not finish after its room questions")
				}
			}
			if got.err != nil {
				t.Fatal(got.err)
			}
			asked := make([]string, 0, len(heard))
			for _, question := range heard {
				asked = append(asked, question.Kind+" "+string(got.edit.phaseAt(question.heard)))
			}
			want := []string{"flush " + string(beforeTheLock), "flush " + string(underTheLock)}
			if test.judged {
				want = append(want, "flush "+string(afterTheCommit))
			}
			if !slices.Equal(asked, want) {
				t.Errorf("the edit asked the silent server %q, want %q", asked, want)
			}
			rig.blockWith(t, document, test.text)
		})
	}
}

type heldPage struct {
	rig      *editRig
	document editedDocument
	page     *apitest.SyncedPeer
}

func waitsForEachAnswer(t *testing.T) func(*testserver.TestServerOptions) {
	t.Helper()
	deadline := clock.DeadlineAt(testwait.GiveUpAt(t))
	return func(options *testserver.TestServerOptions) {
		options.DocumentTestHooks, options.RoomQueryDeadline = true, deadline
	}
}

func openHeldPage(t *testing.T) *heldPage {
	t.Helper()
	rig := newServerEditRig(t, storetest.Open(t), waitsForEachAnswer(t))
	document := rig.upload(t, "held.md", "# Held\n\nThe first place.\n\nThe second place.\n")
	apitest.RunDocumentRoomSync(t, rig.database, rig.documents)
	return holdPage(t, rig, document)
}

func holdPage(t *testing.T, rig *editRig, document editedDocument) *heldPage {
	t.Helper()
	apitest.RunDocumentRoomSync(t, rig.database, rig.second.documents)
	page := apitest.ConnectBrowserPeer(t, rig.second.documents, document.id)
	testcleanup.Add(t, func() {
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		payload, err := json.Marshal(map[string]string{"id": uuid.NewString(), "s": rig.documents.ProcessID(), "room": document.id, "kind": "flush"})
		if err != nil {
			t.Errorf("encode the cleanup flush of the held room: %v", err)
		} else if _, err := rig.database.Pool.Exec(ctx, "select pg_notify('dispatch_doc_query', $1)", string(payload)); err != nil {
			t.Errorf("release the held room's persistence: %v", err)
		}
		if err := rig.second.documents.IdleForTest(ctx); err != nil {
			t.Errorf("drain the held room before closing its page: %v", err)
		}
		page.CloseAndWait(t)
	})
	return &heldPage{rig: rig, document: document, page: page}
}

func (h *heldPage) changes(t *testing.T, change func(*pmdoc.Node) error, changed func(text string) bool) {
	t.Helper()
	before := h.rig.stored(t, h.document)
	if err := h.rig.second.documents.HoldRoomPersistenceUntilFlush(h.document.id, time.Hour); err != nil {
		t.Fatalf("hold what the other server stores of its room: %v", err)
	}
	h.page.Edit(t, change)
	testwait.Until(t, "the other server's room to hold the page's change (the room's text)", func() (string, bool) {
		text, err := h.rig.second.documents.Text(context.Background(), h.document.id)
		if err != nil {
			t.Fatalf("read the other server's room: %v", err)
		}
		return text, changed(text)
	})
	if !bytes.Equal(h.rig.stored(t, h.document), before) {
		t.Fatal("the other server stored the page's change, so no edit meets one that it holds")
	}
}

func (h *heldPage) replaces(t *testing.T, find, with string) {
	t.Helper()
	h.changes(t, func(tree *pmdoc.Node) error {
		if !apitest.ReplaceInTextRun(tree, find, with) {
			return fmt.Errorf("the page's document has no text %q", find)
		}
		return nil
	}, func(text string) bool { return strings.Contains(text, with) })
}

func (h *heldPage) deletes(t *testing.T, gone string) {
	t.Helper()
	if text, err := h.rig.second.documents.Text(context.Background(), h.document.id); err != nil || !strings.Contains(text, gone) {
		t.Fatalf("the other server's room reads %q (%v), want it with %q, or its deletion shows nothing", text, err, gone)
	}
	h.changes(t, func(tree *pmdoc.Node) error {
		tree.Children = slices.DeleteFunc(tree.Children, func(block *pmdoc.Node) bool { return pmdoc.TextContent(block) == gone })
		return nil
	}, func(text string) bool { return !strings.Contains(text, gone) })
}

func answerAfter[A any](t *testing.T, h *heldPage, send func() A, afterTheCopy func()) A {
	t.Helper()
	return answerAfterTheWait(t, h, send, func(copied <-chan error) error { return <-copied }, afterTheCopy)
}

func answerAfterTheWait[A any](t *testing.T, h *heldPage, send func() A, wait func(copied <-chan error) error, afterTheCopy func()) A {
	t.Helper()
	documents, document := h.rig.documents, h.document.id
	if err := documents.ArmLiveWritePause(document, docs.PauseAfterFirstAppend); err != nil {
		t.Fatalf("pause the write after its copy: %v", err)
	}
	testcleanup.Add(t, func() { _, _ = documents.ReleaseLiveWritePause(document, docs.PauseAfterFirstAppend) })
	answered, copied, ctx := make(chan A, 1), make(chan error, 1), testwait.Context(t)
	go func() { answered <- send() }()
	go func() { copied <- documents.AwaitLiveWriteParked(ctx, document, docs.PauseAfterFirstAppend) }()
	if err := wait(copied); err != nil {
		t.Fatalf("await the write after its copy: %v", err)
	}
	afterTheCopy()
	if _, err := documents.ReleaseLiveWritePause(document, docs.PauseAfterFirstAppend); err != nil {
		t.Fatalf("let the write go on: %v", err)
	}
	return testwait.Receive(t, "the answer to the write whose text the page deleted", answered)
}

func (h *heldPage) requireStored(t *testing.T, want, gone string) {
	t.Helper()
	text := pmdoc.TextContent(treeOf(t, decodedState(t, h.rig.stored(t, h.document))))
	if !strings.Contains(text, want) || strings.Contains(text, gone) {
		t.Errorf("the stored document reads %q, want it with %q and without %q", text, want, gone)
	}
}

func (r *editRig) sendsBehindTheLock(t *testing.T, document editedDocument, edit editRequest, meanwhile func()) error {
	t.Helper()
	ctx := context.Background()
	holder, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the issue's lock: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(ctx) })
	if err := store.LockOwner(ctx, holder, store.IssueOwner(document.issue)); err != nil {
		t.Fatal(err)
	}
	answered := r.sends(t, document, edit)
	if early, ended, _ := storetest.AwaitOwnerLockWaiter(t, r.database, "the edit", answered); ended {
		t.Fatalf("the edit ended (%v) while another transaction held its issue's lock", early.err)
	}
	meanwhile()
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the issue's lock: %v", err)
	}
	return testwait.Receive(t, "the answer to the edit that waited for its issue's lock", answered).err
}

func TestAnEditStoresTheTextTheOtherServerHeld(t *testing.T) {
	t.Parallel()
	t.Run("held when the edit asks", func(t *testing.T) {
		held := openHeldPage(t)
		held.replaces(t, "The second place.", "What the page typed.")

		held.rig.edit(t, held.document, editRequest{ops: replaces("What the page typed.", "What the page typed, and an agent changed.")})

		held.requireStored(t, "What the page typed, and an agent changed.", "The second place.")
	})

	t.Run("deleted after the edit's copy", func(t *testing.T) {
		held := openHeldPage(t)
		rig, document := held.rig, held.document
		refused := answerAfter(t, held, func() error {
			_, err := rig.try(t, document, editRequest{ops: replaces("The first place.", "The first place, changed by an agent.")})
			return err
		}, func() { held.deletes(t, "The first place.") })
		requireEditRefused(t, "the edit of the text that the page deleted", refused, apicode.EditLostToConcurrentChange)

		rig.edit(t, document, editRequest{ops: replaces("The second place.", "The second place, changed by an agent.")})

		held.requireStored(t, "The second place, changed by an agent.", "The first place")
	})

	const typed = "The first place. Typed by the page."
	pastOneShare := typed + strings.Repeat(" And more words of the page.", 3000)
	deletesBlock := func(block string) []model.EditOp { return []model.EditOp{{Op: "delete", Block: block}} }
	deletesText := func(string) []model.EditOp { return []model.EditOp{{Op: "delete", Find: "The first place."}} }
	replacesText := func(string) []model.EditOp { return replaces("The first place.", "The agent's replacement.") }
	for _, test := range []struct {
		name     string
		ops      func(block string) []model.EditOp
		guarded  bool
		resident bool
		typed    string
	}{
		{"guarded delete", deletesBlock, true, false, typed},
		{"guarded delete, resident", deletesBlock, true, true, typed},
		{"guarded delete, more text than a share carries", deletesBlock, true, false, pastOneShare},
		{"guarded replacement", replacesText, true, false, typed},
		{"guarded replacement, resident", replacesText, true, true, typed},
		{"guarded replacement, more text than a share carries", replacesText, true, false, pastOneShare},
		{"delete with no guard", deletesText, false, false, typed},
		{"delete with no guard, resident", deletesText, false, true, typed},
	} {
		t.Run(test.name, func(t *testing.T) {
			held := openHeldPage(t)
			rig, document := held.rig, held.document
			block := rig.blockWith(t, document, "The first place.")
			edit := editRequest{ops: test.ops(block)}
			if test.guarded {
				edit.guard = rig.guard(t, document, editPlace{block: block})
			}
			if test.resident {
				page := apitest.ConnectBrowserPeer(t, rig.documents, document.id)
				testcleanup.Add(t, func() { page.CloseAndWait(t) })
			}
			versions := func() int64 {
				return apitest.CountRows(t, rig.database, "select count(*) from artifact_versions where artifact_id = $1", document.id)
			}
			before := versions()

			err := rig.sendsBehindTheLock(t, document, edit, func() { held.replaces(t, "The first place.", test.typed) })

			if !test.guarded {
				if err != nil {
					t.Fatalf("the delete with no guard: %v", err)
				}
				held.requireStored(t, "Typed by the page.", "The first place.")
				return
			}
			requireEditRefused(t, "the guard read before the page typed", err, apicode.PreconditionFailed)
			held.requireStored(t, test.typed, "The agent's replacement.")
			if after := versions(); after != before {
				t.Errorf("the refused edit left %d versions, want the %d before it", after, before)
			}
		})
	}
}

type silentServer struct {
	id        string
	database  *store.Store
	clock     *clocktest.Fake
	questions <-chan roomQuestion
}

func startSilentServer(t *testing.T, database *store.Store, asking *clocktest.Fake) silentServer {
	t.Helper()
	id := uuid.NewString()
	return silentServer{id: id, database: database, clock: asking, questions: listenToQuestions(t, database, docs.ListenerApplicationPrefix+id)}
}

func (s silentServer) staysSilentUntil(t *testing.T, copied <-chan error) error {
	t.Helper()
	for {
		select {
		case err := <-copied:
			return err
		case question := <-s.questions:
			s.clock.AwaitArmedAt(t, "the wait for the silent server's answer to the question "+question.Kind, s.clock.Now().Add(roomQuestionWait))
			s.clock.Advance(roomQuestionWait)
		}
	}
}

func (s silentServer) answersEach(t *testing.T) (asked func() []string) {
	t.Helper()
	ctx, stop := context.WithCancel(testwait.Context(t))
	kinds, ended := make(chan []string, 1), make(chan struct{})
	testcleanup.Add(t, func() {
		stop()
		<-ended
	})
	go func() {
		defer close(ended)
		var heard []string
		defer func() { kinds <- heard }()
		for {
			select {
			case question := <-s.questions:
				if question.Kind == "end" {
					return
				}
				heard = append(heard, question.Kind)
				answer := fmt.Sprintf(`{"id":%q,"p":%q,"holds":false,"part":0,"last":true}`, question.ID, s.id)
				if _, err := s.database.Pool.Exec(ctx, "select pg_notify('dispatch_doc_answer', $1)", answer); err != nil {
					t.Errorf("answer the question %s: %v", question.Kind, err)
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	return func() []string {
		t.Helper()
		apitest.SeedExec(t, s.database, "the end of the questions", `select pg_notify('dispatch_doc_query', '{"kind":"end"}')`)
		return testwait.Receive(t, "the questions that the write asked after its copy", kinds)
	}
}

type writeAnswer struct {
	status int
	body   string
}

func (s *editServer) requests(t *testing.T, method, path string, body any) writeAnswer {
	t.Helper()
	response := apitest.DispatchRequest(t, s.handler, method, path, body, "alice")
	return writeAnswer{status: response.Code, body: response.Body.String()}
}

func (s *editServer) suggests(t *testing.T, document editedDocument, anchor map[string]any, with string) model.Comment {
	t.Helper()
	anchor["artifact"] = document.id
	return apitest.CreateThreadComment(t, s.handler, document.issue, map[string]any{
		"body": "A suggested change.", "anchor": anchor, "suggestion": map[string]string{"replace_with": with},
	}, "alice")
}

type lostWrite struct {
	document editedDocument
	deleted  string
	send     func() writeAnswer
	kept     func(t *testing.T)
}

func (s *editServer) approvesGoingEdit(t *testing.T) lostWrite {
	t.Helper()
	as := func(login string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set(identity.UserHeader, login)
			s.handler.ServeHTTP(w, r)
		})
	}
	fixture := testserver.SeedCommandDocument(t, testserver.CommandWitness{
		Db: s.database, Alice: as(apitest.CommandWitnessAlice), Bob: as(apitest.CommandWitnessBob), Server: s.served,
	})
	arguments := fixture.DirectEdit()
	arguments["artifact"] = fixture.Artifact
	path, client := fixture.Propose(t, testserver.CommandDocumentWords, agentwire.PlanChange{
		Tool: testserver.CommandDocumentEditTool, Arguments: apitest.CommandJSON(t, arguments),
	})
	plan := fixture.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the edit", fixture.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
	return lostWrite{
		document: editedDocument{issue: fixture.Issue, id: fixture.Artifact},
		deleted:  "See the old ferry map.",
		send: func() writeAnswer {
			row := run.Rows[0]
			answer, err := client.Call(t.Context(), agentwire.CallRequest{
				Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1, Kind: agentwire.KindRoute,
				Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments,
			})
			if err != nil {
				return writeAnswer{body: err.Error()}
			}
			return writeAnswer{status: answer.Status, body: string(answer.Body)}
		},
	}
}

func TestAWriteAsksAgainAfterASilenceUnlessItsAnswerNamesTheLoss(t *testing.T) {
	t.Parallel()
	const place = "The first place."
	comment := func(t *testing.T, server *editServer, id string) model.Comment {
		t.Helper()
		response := apitest.DispatchRequest(t, server.handler, http.MethodGet, "/api/v1/comments/"+id, nil, "alice")
		return apitest.DecodeBody[struct{ Comment model.Comment }](t, response).Comment
	}
	for _, test := range []struct {
		name     string
		prepare  func(t *testing.T, server *editServer) lostWrite
		answered bool
	}{
		{"an edit", func(t *testing.T, server *editServer) lostWrite {
			document := server.upload(t, "edited.md", place+"\n\nThe second place.\n")
			return lostWrite{document: document, deleted: place, send: func() writeAnswer {
				return server.requests(t, http.MethodPost, "/api/v1/artifacts/"+document.id+"/edits",
					map[string]any{"ops": replaces(place, "The first place, changed by an agent.")})
			}}
		}, true},
		{"an accepted suggestion", func(t *testing.T, server *editServer) lostWrite {
			document := server.upload(t, "accepted.md", place+"\n\nThe second place.\n")
			suggestion := server.suggests(t, document, map[string]any{"quote": place}, "The suggested place.")
			return lostWrite{document: document, deleted: place, send: func() writeAnswer {
				return server.requests(t, http.MethodPost, "/api/v1/comments/"+suggestion.ID+"/accept", map[string]any{})
			}, kept: func(t *testing.T) {
				if after := comment(t, server, suggestion.ID); after.Resolved || after.Suggestion == nil || after.Suggestion.Accepted != nil {
					t.Errorf("the refused accept left the suggestion %+v, want it open", after)
				}
			}}
		}, false},
		{"a deleted comment with a pending insertion", func(t *testing.T, server *editServer) lostWrite {
			document := server.upload(t, "deleted.md", "The introduction.\n\nThe firstQQ\n\nZZ place.\n")
			for _, inserted := range []string{"QQ", "ZZ"} {
				apitest.WriteBrowserMark(t, server.database, server.documents, document.id, docs.MarkSpec{
					Kind: docs.MarkSuggestion, ID: "m-insert", Attrs: apitest.BrowserSuggestionAttrs("m-insert", "user:alice", "insert"),
				}, inserted)
			}
			insertion := server.suggests(t, document, map[string]any{"mark_id": "m-insert"}, "QQ\n\nZZ")
			return lostWrite{document: document, deleted: "The firstQQ", send: func() writeAnswer {
				return server.requests(t, http.MethodDelete, "/api/v1/comments/"+insertion.ID, nil)
			}, kept: func(t *testing.T) {
				if after := comment(t, server, insertion.ID); after.DeletedAt != nil {
					t.Errorf("the refused delete left the comment deleted at %v, want it kept", *after.DeletedAt)
				}
			}}
		}, false},
		{"an approved Going edit", func(t *testing.T, server *editServer) lostWrite { return server.approvesGoingEdit(t) }, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake, database, tracer := clocktest.New(time.Now()), storetest.Open(t), &editTracer{}
			rig := &editRig{
				editServer: newEditServer(t, database, tracer, func(options *testserver.TestServerOptions) {
					options.DocumentTestHooks, options.DocumentClock, options.Settle = true, fake, 0
				}),
				second: newEditServer(t, database, nil, waitsForEachAnswer(t)),
				tracer: tracer,
			}
			write := test.prepare(t, rig.editServer)
			apitest.RunDocumentRoomSync(t, database, rig.documents)
			held := holdPage(t, rig, write.document)
			silent := startSilentServer(t, database, fake)
			versions := func() int64 {
				return apitest.CountRows(t, database, "select count(*) from artifact_versions where artifact_id = $1", write.document.id)
			}
			before := versions()
			var questions func() []string

			answer := answerAfterTheWait(t, held, write.send, func(copied <-chan error) error { return silent.staysSilentUntil(t, copied) }, func() {
				questions = silent.answersEach(t)
				held.deletes(t, write.deleted)
			})

			asked := questions()
			if test.answered {
				var body struct {
					LostOps []int `json:"lost_ops"`
				}
				if err := json.Unmarshal([]byte(answer.body), &body); err != nil || answer.status != http.StatusOK || !slices.Equal(body.LostOps, []int{0}) {
					t.Errorf("the answer is %+v (%v), want 200 with the lost operation 0", answer, err)
				}
				if !slices.Equal(asked, []string{"flush"}) {
					t.Errorf("after its copy the write asked %q, want one flush after the commit", asked)
				}
				return
			}
			if !strings.Contains(answer.body, apicode.EditLostToConcurrentChange.V1Name()) || answer.status == http.StatusOK {
				t.Errorf("the answer is %+v, want the refusal %s", answer, apicode.EditLostToConcurrentChange.V1Name())
			}
			if !slices.Equal(asked, []string{"share"}) {
				t.Errorf("after its copy the write asked %q, want one share before the commit", asked)
			}
			if after := versions(); after != before {
				t.Errorf("the refused write left %d versions, want the %d before it", after, before)
			}
			if write.kept != nil {
				write.kept(t)
			}
		})
	}
}

func TestAReviewedEditIsComparedWithTheTextTheOtherServerHeld(t *testing.T) {
	t.Parallel()
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprintf("changed=%t", changed), func(t *testing.T) {
			held := openHeldPage(t)
			rig, document := held.rig, held.document
			ctx := testwait.Context(t)
			ops := replaces("The first place.", "The approved change.")
			precondition := model.EditPrecondition{Blocks: rig.guard(t, document, editPlace{block: rig.blockWith(t, document, "The first place.")})}
			_, _, reviewed, err := rig.documents.PreviewEdit(ctx, document.id, ops, precondition)
			if err != nil {
				t.Fatalf("preview the edit for its review: %v", err)
			}
			prepared, release, err := rig.documents.LoadBeforeLock(ctx, document.id, true)
			if err != nil {
				t.Fatalf("prepare the reviewed edit: %v", err)
			}
			testcleanup.Add(t, release)
			if changed {
				held.replaces(t, "The second place.", "The second place, changed by the page.")
			}
			tx, err := rig.database.Pool.Begin(prepared)
			if err != nil {
				t.Fatalf("begin the reviewed edit: %v", err)
			}
			testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
			if err := store.LockOwner(prepared, tx, store.IssueOwner(document.issue)); err != nil {
				t.Fatal(err)
			}
			joined, ledger := rig.documents.Join(prepared, tx)
			testcleanup.Add(t, ledger.Discard)

			_, err = rig.documents.ApplyOps(docs.WithReviewedDocument(joined, reviewed), document.id, ops, model.Actor{Kind: "user", ID: "alice"}, &precondition)

			var stale *docs.ErrPreconditionFailed
			if refused := errors.As(err, &stale); refused != changed || !refused && err != nil {
				t.Errorf("the reviewed edit answered %v, want it refused as stale: %t", err, changed)
			}
		})
	}
}

func TestAnEditWithoutAPreconditionIsNotRefusedByAFullQueue(t *testing.T) {
	t.Parallel()
	const waitingElsewhere = 32
	rig := newServerEditRig(t, storetest.Open(t))
	document := rig.upload(t, "queued.md", "# Queued\n\nThe first place.\n\nThe second place.\n")
	guard := rig.guard(t, document, editPlace{block: rig.blockWith(t, document, "The second place.")})
	apitest.RunDocumentRoomSync(t, rig.database, rig.documents)
	apitest.RunDocumentRoomSync(t, rig.database, rig.second.documents)
	apitest.SeedExec(t, rig.database, "the edits that wait on the other server",
		`insert into doc_conditional_edit_queue (artifact_id, process_id, queued) values ($1, $2, $3)`,
		document.id, rig.second.documents.ProcessID(), waitingElsewhere)

	_, err := rig.try(t, document, editRequest{ops: replaces("The second place.", "The second place again."), guard: guard})
	requireEditRefused(t, "an edit with a precondition behind 32 others", err, apicode.EditQueueFull)

	rig.edit(t, document, editRequest{ops: replaces("The first place.", "The first place again.")})
	rig.blockWith(t, document, "The first place again.")
}

func TestACanceledRoomQuestionReleasesTheEditsTurn(t *testing.T) {
	t.Parallel()
	for _, conditional := range []bool{false, true} {
		t.Run(fmt.Sprintf("conditional=%t", conditional), func(t *testing.T) {
			fake := clocktest.New(time.Now())
			rig := newServerEditRig(t, storetest.Open(t), func(options *testserver.TestServerOptions) { options.DocumentClock, options.Settle = fake, 0 })
			document := rig.upload(t, "canceled.md", "# Canceled\n\nThe document.\n")
			apitest.RunDocumentRoomSync(t, rig.database, rig.documents)
			questions := listenInSilence(t, rig.database)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			answered := make(chan error, 1)
			go func() {
				_, release, err := rig.documents.LoadBeforeLock(ctx, document.id, conditional)
				if err == nil {
					release()
				}
				answered <- err
			}()
			fake.AwaitArmedAt(t, "the question to cancel", fake.Now().Add(roomQuestionWait))
			testwait.Receive(t, "the question whose caller cancels", questions)
			cancel()
			if err := testwait.Receive(t, "the canceled question's error", answered); !errors.Is(err, context.Canceled) {
				t.Fatalf("the canceled question returned %v, want context.Canceled", err)
			}
			nextCtx, stopNext := context.WithCancel(testwait.Context(t))
			nextEnded := make(chan struct{})
			defer func() {
				stopNext()
				testwait.ReceiveInCleanup(t, "the next edit's preparation to stop", nextEnded)
			}()
			go func() {
				defer close(nextEnded)
				_, release, err := rig.documents.LoadBeforeLock(nextCtx, document.id, conditional)
				if err == nil {
					release()
				}
				answered <- err
			}()
			select {
			case <-questions:
			case err := <-answered:
				t.Fatalf("the next edit did not take the released turn: %v", err)
			}
			fake.AwaitArmedAt(t, "the next edit's question after it takes the released turn", fake.Now().Add(roomQuestionWait))
			fake.Advance(roomQuestionWait)
			if err := testwait.Receive(t, "the next edit's prepared document", answered); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type roomQuestionFaultKey struct{}

type roomQuestionFault struct {
	err       error
	statement bool
	acquires  int
}

type roomQuestionFaultConn struct{ store.Conn }

func (c roomQuestionFaultConn) CheckContext(ctx context.Context, method string) error {
	fault, _ := ctx.Value(roomQuestionFaultKey{}).(*roomQuestionFault)
	if fault != nil && method == "Acquire from the rooms pool" {
		fault.acquires++
		if !fault.statement {
			return fault.err
		}
	}
	return c.Conn.CheckContext(ctx, method)
}

type roomQuestionFaultTracer struct{}

func (tr *roomQuestionFaultTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	fault, _ := ctx.Value(roomQuestionFaultKey{}).(*roomQuestionFault)
	if fault != nil && fault.statement && strings.Contains(data.SQL, "array_agg(distinct application_name") {
		if _, err := conn.Exec(ctx, "set search_path = pg_temp, pg_catalog"); err == nil {
			_, err = conn.Exec(ctx, "create temporary view pg_stat_activity as select 1 as datname, ''::text as application_name")
			if err != nil {
				panic(err)
			}
		} else {
			panic(err)
		}
	}
	return ctx
}

func (*roomQuestionFaultTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAFailedRoomQuestionAnswersUnavailableAndReleasesTheTurn(t *testing.T) {
	t.Parallel()
	for _, conditional := range []bool{false, true} {
		for _, statement := range []bool{false, true} {
			t.Run(fmt.Sprintf("conditional=%t/statement=%t", conditional, statement), func(t *testing.T) {
				base := storetest.Open(t)
				config := base.Pool.Config()
				tracer := &roomQuestionFaultTracer{}
				config.ConnConfig.Tracer = tracer
				raw, err := pgxpool.NewWithConfig(testwait.Context(t), config)
				if err != nil {
					t.Fatal(err)
				}
				database := &store.Store{Pool: store.NewPool(raw, func(inner store.Conn) store.Conn {
					return roomQuestionFaultConn{Conn: inner}
				})}
				testcleanup.Add(t, database.Pool.Close)
				logged, logger := apitest.ServerLog()
				server := newEditServer(t, database, nil, func(options *testserver.TestServerOptions) { options.DocumentLogger = logger })
				document := server.upload(t, "unavailable.md", "# Unavailable\n\nThe first place.\n")
				block := server.blockWith(t, document, "The first place.")
				var guard []model.EditBlockPrecondition
				if conditional {
					guard = server.guard(t, document, editPlace{block: block})
				}
				fault := &roomQuestionFault{err: errors.New("the rooms pool cannot acquire a connection"), statement: statement}
				ctx := context.WithValue(testwait.Context(t), roomQuestionFaultKey{}, fault)
				body := map[string]any{"actor": apitest.SessionActor(), "ops": replaces("The first place.", "The first place again.")}
				if conditional {
					body["precondition"] = map[string]any{"blocks": guard}
				}
				request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/artifacts/"+document.id+"/edits", body, "").WithContext(ctx)
				request.Header.Set("Authorization", "Bearer agent-token")
				response := httptest.NewRecorder()
				server.handler.ServeHTTP(response, request)
				if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"DOC_SERVICE_UNAVAILABLE"`) {
					t.Fatalf("the failed room question returned status=%d body=%s, want 503 DOC_SERVICE_UNAVAILABLE", response.Code, response.Body.String())
				}
				cause := "error=unclassified\n"
				if statement {
					cause = "error=postgres sqlstate=42883\n"
				}
				line := fmt.Sprintf("level=WARN msg=%q room=%s %s", "dispatch: the question to the other servers before a document edit's lock failed", document.id, cause)
				if count := strings.Count(logged.String(), line); count != 1 {
					t.Fatalf("the failed room question logged %q %d times, want once in:\n%s", line, count, logged.String())
				}
				if fault.acquires != 1 {
					t.Fatalf("the failed room question acquired %d times, want one attempt", fault.acquires)
				}
				rooms, err := database.Pool.Rooms()
				if err != nil {
					t.Fatal(err)
				}
				rooms.Reset()
				if queued := apitest.CountRows(t, database, "select coalesce(sum(queued), 0) from doc_conditional_edit_queue where artifact_id = $1", document.id); queued != 0 {
					t.Fatalf("the failed room question left %d queued conditional edits", queued)
				}
				if err := server.send(t, testwait.Context(t), document, replaces("The first place.", "The first place again."), guard); err != nil {
					t.Fatalf("the edit after the failed room question could not use the released turn: %v", err)
				}
			})
		}
	}
}
