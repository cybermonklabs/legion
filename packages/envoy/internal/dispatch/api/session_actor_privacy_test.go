package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	hiddenWriterSession = "session-hidden-item-writer"
	hiddenWriterTitle   = "Hidden writer's own title"
	hiddenWriterCwd     = "/hidden/writer/checkout"
)

func namesHiddenWriter(body string) string {
	for _, secret := range []string{hiddenWriterSession, hiddenWriterTitle, hiddenWriterCwd, `"` + privateTestProject + `"`} {
		if strings.Contains(body, secret) {
			return secret
		}
	}
	return ""
}

func TestHiddenSessionActorsLeaveEveryVisibleAnswer(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context()})
	rig.makePrivate(t)
	const full, limited, token = "bob@example.com", "carol@example.com", "a-token-of-the-hidden-writer"
	seedMember(t, rig.database, rig.deps, full, "full", "")
	seedMember(t, rig.database, rig.deps, limited, "restricted", brokerTestProject)
	answer := liveNamedToken(rig.caller.jkt)
	answer.Session, answer.Projects = hiddenWriterSession, []string{privateTestProject}
	rig.broker.Says(token, answer)
	writer := model.Actor{Kind: "session", ID: hiddenWriterSession, Origin: &model.ActorOrigin{SessionTitle: hiddenWriterTitle, Cwd: hiddenWriterCwd}}
	write := func(method, path string, body map[string]any, status int) *httptest.ResponseRecorder {
		t.Helper()
		body["actor"] = writer
		response := rig.send(t, token, method, path, body)
		requireTaken(t, method+" "+path+" as the hidden writer", response, status)
		return response
	}

	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	dial := func(login string) *socketClient {
		t.Helper()
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=session-actor-test", asUser(login)).
			servedBy(rig.database).read()
	}
	after := eventHead(t, rig.database)
	readers := []struct {
		login  string
		inside bool
	}{{brokerTestPerson, true}, {full, false}, {limited, false}}
	live := map[string]*socketClient{}
	for _, login := range []string{brokerTestPerson, full} {
		live[login] = dial(login)
		subscribeEvents(t, live[login], "events", nil)
	}

	issue := createdIssue(t, "file as the hidden writer", write(http.MethodPost, "/api/v1/issues",
		map[string]any{"project": brokerTestProject, "title": "Readable filed issue", "force": true}, http.StatusCreated)).Key
	at := "/api/v1/issues/" + issue
	comment := createdID(t, write(http.MethodPost, at+"/comments", map[string]any{"body": "Readable first wording."}, http.StatusCreated))
	write(http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": "Readable edited comment."}, http.StatusOK)
	write(http.MethodPost, at+"/comments", map[string]any{"body": "Readable reply.", "reply_to": comment}, http.StatusCreated)
	ask := createdID(t, write(http.MethodPost, at+"/asks", map[string]any{"question": "Readable question?"}, http.StatusCreated))
	requireTaken(t, "answer the hidden writer's question", rig.asPerson(t, http.MethodPost, "/api/v1/asks/"+ask+"/answer",
		map[string]any{"text": "Readable answer.", "expected_edited_at": nil}), http.StatusOK)
	message := createdID(t, write(http.MethodPost, at+"/messages", map[string]any{"body": "Readable message."}, http.StatusCreated))
	handoff := createdID(t, write(http.MethodPost, at+"/handoffs/implement", map[string]any{"body": `{"built":"Readable handoff"}`}, http.StatusCreated))
	const markerTitle = "End of the hidden writer's items"
	marker := rig.issue(t, brokerTestProject, markerTitle, nil)

	stable := strings.NewReplacer(issue, "{issue}", comment, "{comment}", message, "{message}", handoff, "{handoff}")
	for _, reader := range readers {
		t.Run("answers/"+reader.login, func(t *testing.T) {
			for _, route := range []struct {
				path  string
				texts []string
			}{
				{"/api/v1/comments/" + comment, []string{"Readable edited comment."}},
				{at, []string{"Readable filed issue"}},
				{"/api/v2/issues/" + issue, []string{"Readable filed issue"}},
				{"/api/v1/issues?project=" + brokerTestProject, []string{"Readable filed issue"}},
				{at + "/comments", []string{"Readable edited comment.", "Readable reply."}},
				{"/api/v2/issues/" + issue + "/comments", []string{"Readable edited comment.", "Readable reply."}},
				{at + "/asks", []string{"Readable question?", "Readable answer."}},
				{at + "/messages", []string{"Readable message."}},
				{"/api/v1/messages/" + message, []string{"Readable message."}},
				{at + "/handoffs", []string{handoff}},
				{"/api/v1/handoffs/" + handoff, []string{"Readable handoff"}},
				{at + "/events", []string{"Readable edited comment.", "Readable reply.", "Readable question?", "Readable message."}},
				{"/api/v2/issues/" + issue + "/events", []string{"Readable reply.", "Readable question?"}},
				{"/api/v2/events/pages?issue=" + issue, []string{"comment.created"}},
			} {
				t.Run(stable.Replace(route.path), func(t *testing.T) {
					var etag, plain string
					for _, options := range []listReadOptions{{}, {gzip: true}, {gzip: true}, {}} {
						options.login = reader.login
						response := listRead(t, rig.handler, route.path, options)
						body := string(commentListBody(t, response, route.path))
						for _, text := range route.texts {
							if !strings.Contains(body, text) {
								t.Fatalf("the answer lost %q: %s", text, body)
							}
						}
						if secret := namesHiddenWriter(body); (secret == "") == reader.inside {
							t.Fatalf("inside=%t, and the answer names the writer by %q: %s", reader.inside, secret, body)
						}
						if !reader.inside && !strings.Contains(body, `{"kind":"system","id":"dispatch"}`) {
							t.Fatalf("the hidden writer left no actor: %s", body)
						}
						if !options.gzip {
							etag, plain = response.Header().Get("ETag"), body
						}
					}
					if etag == "" {
						return
					}
					if again := listRead(t, rig.handler, route.path, listReadOptions{login: reader.login, etag: etag}); again.Code != http.StatusNotModified {
						t.Errorf("the tag of %s does not name the answer it came with: %d", plain, again.Code)
					}
				})
			}
		})
	}

	for _, reader := range readers {
		for _, base := range []string{"/api/v1/events/log", "/api/v2/events"} {
			t.Run("log/"+reader.login+base, func(t *testing.T) {
				path := fmt.Sprintf("%s?after=%d", base, after)
				body := awaitHorizonRead(t, rig.database, path, func() string {
					response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, reader.login)
					requireTaken(t, path, response, http.StatusOK)
					return response.Body.String()
				}, func(body string) bool { return strings.Contains(body, markerTitle) }, func(body string) string { return body })
				if secret := namesHiddenWriter(body); (secret == "") == reader.inside || !strings.Contains(body, "Readable reply.") {
					t.Errorf("inside=%t, and the log names the writer by %q: %s", reader.inside, secret, body)
				}
			})
		}
	}

	written := []string{"issue.created", "comment.created", "comment.edited", "ask.opened", "message.created", "handoff.recorded"}
	read := func(t *testing.T, client *socketClient, inside bool) {
		t.Helper()
		want := model.Actor{Kind: "system", ID: "dispatch"}
		if inside {
			want = writer
		}
		seen := map[string]bool{}
		for {
			frame, event := nextEvent(t, client, "events")
			if event.IssueKey != nil && *event.IssueKey == marker {
				break
			}
			if event.IssueKey == nil || *event.IssueKey != issue {
				continue
			}
			if secret := namesHiddenWriter(string(frame.Event)); !inside && secret != "" {
				t.Errorf("%s names the hidden writer by %q: %s", event.Type, secret, frame.Event)
			}
			if !slices.Contains(written, event.Type) {
				continue
			}
			seen[event.Type] = true
			var published struct {
				Actor   model.Actor `json:"actor"`
				Payload struct {
					Author *model.Actor `json:"author"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(frame.Event, &published); err != nil {
				t.Fatal(err)
			}
			for _, actor := range []*model.Actor{&published.Actor, published.Payload.Author} {
				if actor != nil && !actor.SameAs(want) {
					t.Errorf("inside=%t: %s carries %+v, want %+v", inside, event.Type, actor, want)
				}
			}
		}
		for _, kind := range written {
			if !seen[kind] {
				t.Errorf("the visible %s never arrived", kind)
			}
		}
	}
	for login, client := range live {
		t.Run("live/"+login, func(t *testing.T) { read(t, client, login == brokerTestPerson) })
		t.Run("replay/"+login, func(t *testing.T) {
			client := dial(login)
			if start := subscribeEventsStart(t, client, "events", &after); !start.ReplayComplete {
				t.Fatalf("the replay left out events: %+v", start)
			}
			read(t, client, login == brokerTestPerson)
		})
	}

	t.Run("keyed", func(t *testing.T) {
		const key = "retitle-the-hidden-writers-issue"
		for attempt := range 2 {
			response := keyedRequest(t, rig.handler, http.MethodPatch, at, map[string]any{"title": "Readable retitled issue"}, full, key)
			requireTaken(t, "retitle the issue", response, http.StatusOK)
			if secret := namesHiddenWriter(response.Body.String()); replayed(response) != (attempt == 1) || secret != "" ||
				!strings.Contains(response.Body.String(), "Readable retitled issue") ||
				!strings.Contains(response.Body.String(), `"created_by":{"kind":"system","id":"dispatch"}`) {
				t.Fatalf("attempt %d names the writer by %q: %s", attempt, secret, response.Body)
			}
		}
		var stored []byte
		if err := rig.database.Pool.QueryRow(t.Context(), `select response from request_keys where idempotency_key = $1`, key).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(stored), hiddenWriterSession) {
			t.Fatalf("the kept answer lost the writer that a reader of its project sees: %s", stored)
		}
	})
}

func TestAKeptReplyBlockHidesTheSessionThatDeletedIt(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	const token = "a-token-of-the-hidden-block-writer"
	answer := liveNamedToken(rig.caller.jkt)
	answer.Session, answer.Projects = hiddenWriterSession, []string{privateTestProject}
	rig.broker.Says(token, answer)
	writer := map[string]any{"kind": "session", "id": hiddenWriterSession}
	issue := rig.issue(t, brokerTestProject, "Readable quoted comment", nil)
	path := commentListOf(issue)
	quoted := createdID(t, rig.send(t, token, http.MethodPost, path, map[string]any{"actor": writer, "body": "Readable alpha.\n\nReadable beta."}))
	reply := createdID(t, rig.asPerson(t, http.MethodPost, path, map[string]any{"body": "Readable reply.", "reply_to": quoted, "reply_to_block": "b2"}))
	other := createdID(t, rig.asPerson(t, http.MethodPost, path, map[string]any{"body": "Readable unrelated comment."}))
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	read := func() (string, *commentList) {
		t.Helper()
		settleServed(t, rig.served)
		body := string(commentListBody(t, listRead(t, rig.handler, path, listReadOptions{login: "bob", gzip: true}), path))
		return body, rig.served.commentLists.get(commentListKey{owner: issue, sight: commentListSight(t, rig.served, "bob")})
	}
	_, before := read()
	if keptRowOf(before, reply) == nil || keptRowOf(before, other) == nil {
		t.Fatal("the first read kept no list")
	}
	requireTaken(t, "delete the quoted comment as the hidden writer",
		rig.send(t, token, http.MethodDelete, "/api/v1/comments/"+quoted, map[string]any{"actor": writer}), http.StatusOK)
	body, after := read()
	if keptRowOf(after, other) != keptRowOf(before, other) {
		t.Fatal("the second read was not built from the kept list")
	}
	row := keptRowOf(after, reply)
	if row == nil || !strings.Contains(string(row.encoded[row.blockAt:row.blockEnd]), `"deleted_by":{"kind":"system","id":"dispatch"}`) {
		t.Fatalf("the kept row does not hold the redacted block: %+v", row)
	}
	if secret := namesHiddenWriter(body); secret != "" || !strings.Contains(body, "Readable reply.") {
		t.Fatalf("the list names the hidden writer by %q or lost the reply: %s", secret, body)
	}
}

func TestAClaimRefusalNamesItsHolderOnlyToWhoMayKnowIt(t *testing.T) {
	t.Parallel()
	live := &liveRegistry{}
	live.set(hiddenWriterSession)
	registry := claimListener(t, live, nil).Config.Handler
	var silent atomic.Bool
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if silent.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":"the message bus did not answer"}`)
			return
		}
		registry.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, listener.Close)
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.URL})
	rig.makePrivate(t)
	const outsider, listed, token = "bob", "carol@example.com", "a-token-of-the-hidden-holder"
	for _, login := range []string{outsider, listed} {
		seedMember(t, rig.database, rig.deps, login, "full", "")
	}
	grant := "/api/v2/projects/" + privateTestProject + "/access/persons/" + listed
	requireTaken(t, "list a member on the private project", rig.asPerson(t, http.MethodPut, grant, nil), http.StatusOK)
	answer := liveNamedToken(rig.caller.jkt)
	answer.Session, answer.Projects = hiddenWriterSession, []string{privateTestProject}
	rig.broker.Says(token, answer)
	issue := rig.issue(t, brokerTestProject, "Readable claimed issue", nil)
	path := "/api/v1/issues/" + issue + "/claim"
	requireTaken(t, "claim as the hidden session", rig.send(t, token, http.MethodPost, path,
		map[string]any{"actor": claimActorBody(hiddenWriterSession, hiddenWriterTitle)}), http.StatusOK)

	claim := func(login, key string) *httptest.ResponseRecorder {
		return keyedRequest(t, rig.handler, http.MethodPost, path, map[string]any{}, login, key)
	}
	check := func(t *testing.T, response *httptest.ResponseRecorder, status int, text string, inside bool) {
		t.Helper()
		body := response.Body.String()
		if secret := namesHiddenWriter(body); response.Code != status || !strings.Contains(body, text) || (secret == "") == inside {
			t.Errorf("inside=%t: %d names the holder by %q in %s, want %d with %q", inside, response.Code, secret, body, status, text)
		}
	}
	readers := []struct {
		login      string
		inside     bool
		holder     string
		unanswered string
	}{
		{brokerTestPerson, true, "session " + hiddenWriterSession, envoy.ErrUnavailable.Error()},
		{outsider, false, "another session", "Envoy did not answer, so Dispatch cannot tell whether another session is still working"},
	}
	for _, reader := range readers {
		t.Run("claimed/"+reader.login, func(t *testing.T) {
			first := claim(reader.login, "claim-the-held-issue")
			check(t, first, http.StatusConflict, reader.holder, reader.inside)
			if again := claim(reader.login, "claim-the-held-issue"); again.Code != first.Code || again.Body.String() != first.Body.String() {
				t.Errorf("the repeat is answered %d %s, want %d %s", again.Code, again.Body, first.Code, first.Body)
			}
		})
		t.Run("contended/"+reader.login, func(t *testing.T) {
			ctx := rig.served.requestContext(withRequestViewer(t.Context(), model.BrowserActor(reader.login)))
			response := httptest.NewRecorder()
			rig.served.hideSessionActors(func(w http.ResponseWriter, r *http.Request) {
				rig.served.answerContendedClaim(w, r, issue)
			})(response, httptest.NewRequest(http.MethodPost, path, nil).WithContext(ctx))
			check(t, response, http.StatusConflict, reader.holder, reader.inside)
		})
	}
	t.Run("a repeat after the reader left the private project", func(t *testing.T) {
		check(t, claim(listed, "claim-while-listed"), http.StatusConflict, "session "+hiddenWriterSession, true)
		requireTaken(t, "take the member off the private project", rig.asPerson(t, http.MethodDelete, grant, nil), http.StatusOK)
		check(t, claim(listed, "claim-while-listed"), http.StatusConflict, "ISSUE_CLAIMED", false)
	})
	silent.Store(true)
	for _, reader := range readers {
		t.Run("the listener does not answer/"+reader.login, func(t *testing.T) {
			check(t, claim(reader.login, ""), http.StatusServiceUnavailable, reader.unanswered, reader.inside)
		})
	}
}

func TestAnswersHideSessionActorsHoweverTheyAreWritten(t *testing.T) {
	t.Parallel()
	const (
		actor  = `{"kind":"session","id":"` + hiddenWriterSession + `","project":"` + privateTestProject + `"}`
		system = `{"kind":"system","id":"dispatch"}`
		body   = `{"author":` + actor + `,"body":"Readable"}`
		tagged = `"the-tag-of-the-unredacted-body"`
	)
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedExec(t, rig.database, "the session of the hidden project", `insert into agent_sessions (id, project_key, placed_by_broker) values ($1, $2, true)`, hiddenWriterSession, privateTestProject)
	rig.makePrivate(t)
	served := rig.served
	holder := model.IssueClaim{At: time.Unix(0, 0).UTC(), Actor: model.Actor{
		Kind: "session", ID: hiddenWriterSession, Project: new(privateTestProject), Origin: &model.ActorOrigin{SessionTitle: hiddenWriterTitle},
	}}
	claimed := func(state string, lastSeen time.Time) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			served.writeClaimError(w, r, &claimConflict{claim: holder, state: state, lastSeen: lastSeen})
		}
	}
	outsider := model.Viewer{Open: true, AnyPrivate: true, Sees: []string{brokerTestProject}}
	send := func(viewer model.Viewer, etag string, write http.HandlerFunc) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "/api/v2/comments/readable", nil)
		request = request.WithContext(served.requestContext(withHeldViewer(request.Context(), viewer)))
		if etag != "" {
			request.Header.Set("If-None-Match", etag)
		}
		response := httptest.NewRecorder()
		served.hideSessionActors(write)(response, request)
		return response
	}
	raw := func(header, value string, chunks ...string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if header != "" {
				w.Header().Set(header, value)
			}
			for _, chunk := range chunks {
				_, _ = io.WriteString(w, chunk)
			}
		}
	}
	for _, row := range []struct {
		name   string
		write  http.HandlerFunc
		status int
		hides  bool
	}{
		{"WriteJSON", func(w http.ResponseWriter, _ *http.Request) { WriteJSON(w, http.StatusOK, json.RawMessage(body)) }, http.StatusOK, true},
		{"a claim whose session runs", claimed(envoy.StateLive, time.Time{}), http.StatusConflict, true},
		{"a claim whose session is silent", claimed(envoy.StateUnresponsive, time.Unix(60, 0)), http.StatusConflict, true},
		{"raw chunks", raw("", "", body[:20], body[20:]), http.StatusOK, true},
		{"a body of a stated length", raw("Content-Length", "120", body), http.StatusOK, true},
		{"a person's JSON file", raw("Content-Disposition", `attachment; filename="notes.json"`, body), http.StatusOK, false},
		{"an answer already compressed", raw("Content-Encoding", "gzip", body), http.StatusOK, false},
		{"a list already projected", func(w http.ResponseWriter, _ *http.Request) { writeListAnswerBytes(w, false, listAnswerBytes(body)) }, http.StatusOK, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			bare := httptest.NewRecorder()
			row.write(bare, httptest.NewRequest(http.MethodGet, "/", nil))
			for _, viewer := range []model.Viewer{{Open: true}, {Open: true, AnyPrivate: true, Sees: []string{brokerTestProject, privateTestProject}}} {
				if got := send(viewer, "", row.write); got.Code != row.status || got.Body.String() != bare.Body.String() || got.Header().Get("Content-Length") != bare.Header().Get("Content-Length") {
					t.Errorf("a reader of every actor gets %d %s, want the handler's own %s", got.Code, got.Body, bare.Body)
				}
			}
			got := send(outsider, "", row.write)
			if secret := namesHiddenWriter(got.Body.String()); got.Code != row.status || (secret == "") != row.hides || strings.Contains(got.Body.String(), system) != row.hides {
				t.Errorf("an outsider gets %d and reads %q in %s, want the actor hidden=%t", got.Code, secret, got.Body, row.hides)
			}
			if row.hides && got.Header().Get("Content-Length") != "" {
				t.Errorf("the answer states the length of the body it replaced: %v", got.Header())
			}
		})
	}
	hiddenCtx := withHeldViewer(t.Context(), outsider)
	if _, err := served.fetchHolderLiveness(hiddenCtx, served.deps.Store.Pool, outsider, holder); err == nil || namesHiddenWriter(err.Error()) != "" {
		t.Errorf("the refusal without a listener names the hidden holder: %v", err)
	}
	refusal, err := served.namedClaimConflict(hiddenCtx, claimConflict{claim: holder, liveTitle: hiddenWriterTitle, state: envoy.StateLive})
	if err != nil || namesHiddenWriter(refusal.Error()) != "" {
		t.Errorf("the refusal of a claim names the live title of its hidden holder: %q (%v)", refusal.Error(), err)
	}
	first := send(outsider, "", raw("ETag", tagged, body))
	tag := first.Header().Get("ETag")
	if tag == "" || tag == tagged || !strings.Contains(first.Body.String(), system) {
		t.Fatalf("the redacted answer is tagged %q: %s", tag, first.Body)
	}
	if again := send(outsider, tag, raw("ETag", tagged, body)); again.Code != http.StatusNotModified || again.Body.Len() != 0 {
		t.Errorf("the redacted answer's own tag is answered %d %s, want 304", again.Code, again.Body)
	}
	if inside := send(model.Viewer{Open: true}, "", raw("ETag", tagged, body)); inside.Header().Get("ETag") != tagged {
		t.Errorf("a reader of every row lost the handler's tag: %q", inside.Header().Get("ETag"))
	}
}

// TestARefusalStandsWhereItsReaderCannotBeResolved holds that finishing an answer turns no refusal into
// a server error, as where a stalled body has ended the request's context. A session that the
// refusal names is hidden, since nothing shows that the reader may see it.
func TestARefusalStandsWhereItsReaderCannotBeResolved(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	ended, end := context.WithCancel(t.Context())
	end()
	for name, body := range map[string]any{
		"a refusal that names nobody": issueClaimedError{Code: "ISSUE_CLAIMED"},
		"a refusal that names a session": issueClaimedError{Claim: &model.IssueClaim{
			Actor: model.Actor{Kind: "session", ID: hiddenWriterSession, Project: new(privateTestProject)}, At: time.Unix(0, 0).UTC(),
		}, Code: "ISSUE_CLAIMED"},
	} {
		request := requestWithViewer(httptest.NewRequestWithContext(ended, http.MethodPost, "/api/v1/issues/TEST-1/claim", nil), model.BrowserActor(brokerTestPerson))
		response := httptest.NewRecorder()
		rig.served.hideSessionActors(func(w http.ResponseWriter, _ *http.Request) { WriteJSON(w, http.StatusConflict, body) })(response, request)
		if secret := namesHiddenWriter(response.Body.String()); response.Code != http.StatusConflict || responseCode(t, response) != "ISSUE_CLAIMED" || secret != "" {
			t.Errorf("%s: %d %s, which names %q; want its own 409 with the session hidden", name, response.Code, response.Body, secret)
		}
		if _, err := rig.served.requestViewer(request.Context()); err == nil {
			t.Fatalf("%s: the reader was resolved after the request ended, so the test shows nothing", name)
		}
	}
}

func TestEventListsLeaveOutOtherPeoplesMarksForALimitedMember(t *testing.T) {
	t.Parallel()
	pages := &limitedMarkPages{completed: make(chan limitedMarkPage, liveEventsBuffer)}
	f, project := newProjectEventFixture(t, pages)
	mark := func(login string) model.Event {
		return projectOwner(project).event("user_state.updated", model.Actor{Kind: "user", ID: login}, map[string]any{"login": login, "changed": []string{"pinned"}})
	}
	thread := mark(accessAdmin)
	thread.Type = "user_thread_state.updated"
	assignee := projectOwner(project).event("settings.project_default_assignee.updated", model.Actor{Kind: "user", ID: accessOwner},
		map[string]any{"project": project, "assignee": accessAdmin})
	last := projectOwner(project).event("project.updated", model.Actor{Kind: "user", ID: accessOwner}, map[string]any{"key": project})
	ids := f.appendEvents(t, mark(accessAdmin), thread, assignee, mark(accessFull), mark(accessRestricted), last)
	own := []int64{ids[4], ids[5]}
	read := func(t *testing.T, base, login string, limit int) []int64 {
		t.Helper()
		var got []int64
		for _, event := range f.readEvents(t, fmt.Sprintf("%s?after=%d&limit=%d", base, ids[0]-1, limit), login) {
			got = append(got, event.ID)
		}
		return got
	}
	for _, base := range []string{"/api/v1/events/log", "/api/v2/events"} {
		awaitHorizonRead(t, f.database, base, func() []int64 { return read(t, base, accessFull, 100) },
			func(got []int64) bool { return slices.Contains(got, ids[5]) }, func(got []int64) string { return fmt.Sprint(got) })
		for _, reader := range []struct {
			login string
			limit int
			want  []int64
		}{
			{accessRestricted, 2, own},
			{accessRestricted, 100, own},
			{accessFull, 100, ids},
			{accessFull, 2, ids[:2]},
		} {
			t.Run(fmt.Sprintf("%s/%s/limit=%d", base, reader.login, reader.limit), func(t *testing.T) {
				if got := read(t, base, reader.login, reader.limit); !slices.Equal(got, reader.want) {
					t.Errorf("the page holds events %v, want %v", got, reader.want)
				}
			})
		}
	}
	t.Run("ws", func(t *testing.T) { checkMarksOnLiveSockets(t, f, project, pages) })
}

func checkMarksOnLiveSockets(t *testing.T, f projectEventFixture, project string, pages *limitedMarkPages) {
	t.Helper()
	issue := createdIssue(t, "file the visible marked issue", f.send(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": "A visible issue with personal marks", "force": true}, accessOwner)).Key
	thread := createdID(t, f.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "A thread the other person takes part in."}, accessAdmin))
	requireTaken(t, "reply to the other person's thread", f.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "A reply to mark read.", "reply_to": thread}, accessOwner), http.StatusCreated)
	ask := createdID(t, f.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		map[string]any{"question": "When should this visible work start?"}, accessOwner))
	host := httptest.NewServer(f.handler)
	testcleanup.Add(t, host.Close)
	dial := func(t *testing.T, login string) *socketClient {
		t.Helper()
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(host.URL, "http")+"/ws/live?web_build=personal-mark-test", asUser(login)).
			servedBy(f.database).read()
	}
	type markEvent struct {
		kind, login, changed string
	}
	hidden := []markEvent{
		{"user_state.updated", accessAdmin, "pinned"},
		{"user_thread_state.updated", accessAdmin, ""},
		{"user_state.updated", accessAdmin, "snoozed"},
		{"settings.project_default_assignee.updated", "", ""},
	}
	read := func(t *testing.T, client *socketClient, want markEvent) int64 {
		t.Helper()
		_, event := nextEvent(t, client, "events")
		var payload struct {
			Login, Project, Assignee string
			ThreadID                 string `json:"thread_id"`
			Changed                  []string
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if event.Type != want.kind || payload.Login != want.login ||
			want.changed != "" && !slices.Equal(payload.Changed, []string{want.changed}) {
			t.Fatalf("recipient received event %d %s %s, want %s for %q changing %q", event.ID, event.Type, event.Payload, want.kind, want.login, want.changed)
		}
		if want.kind == "user_thread_state.updated" && payload.ThreadID != thread {
			t.Fatalf("thread read event = %s, want thread %s", event.Payload, thread)
		}
		if want.kind == "settings.project_default_assignee.updated" && (payload.Project != project || payload.Assignee != accessFull) {
			t.Fatalf("default-assignee event = %s, want %s assigned to %s", event.Payload, project, accessFull)
		}
		return event.ID
	}
	live := map[string]*socketClient{}
	for _, login := range []string{accessRestricted, accessFull} {
		live[login] = dial(t, login)
	}
	readUpdate := func(t *testing.T, client *socketClient, title string) {
		t.Helper()
		_, event := nextEvent(t, client, "events")
		if event.Type != "issue.updated" || event.IssueKey == nil || *event.IssueKey != issue || !strings.Contains(string(event.Payload), title) {
			t.Fatalf("event = %+v, want the visible issue update %q", event, title)
		}
	}
	for _, client := range live {
		subscribeEvents(t, client, "events", nil)
	}
	const readyTitle = "Ready for other people's marks"
	requireTaken(t, "put a readable barrier before the personal marks", f.send(t, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"title": readyTitle}, accessOwner), http.StatusOK)
	var since int64
	for _, client := range live {
		for {
			_, event := nextEvent(t, client, "events")
			if event.Type == "issue.updated" && event.IssueKey != nil && *event.IssueKey == issue && strings.Contains(string(event.Payload), readyTitle) {
				if since != 0 && since != event.ID {
					t.Fatalf("the readers received different barrier events: %d and %d", since, event.ID)
				}
				since = event.ID
				break
			}
		}
	}
	writeMark := func(kind, id, login string, body map[string]any) {
		t.Helper()
		requireTaken(t, "write "+login+"'s "+kind+" mark", f.send(t, http.MethodPatch, "/api/v2/me/marks/"+kind+"/"+id, body, login), http.StatusOK)
	}
	writeMark("issue", issue, accessAdmin, map[string]any{"pinned": true})
	writeMark("thread", thread, accessAdmin, map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)})
	writeMark("ask", ask, accessAdmin, map[string]any{"snoozed_until": time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)})
	requireTaken(t, "change the visible project's default assignee", f.send(t, http.MethodPut, "/api/v1/projects/"+project+"/default-assignee",
		map[string]any{"assignee": accessFull}, accessOwner), http.StatusOK)
	var hiddenIDs []int64
	for _, want := range hidden {
		hiddenIDs = append(hiddenIDs, read(t, live[accessFull], want))
	}
	pages.await(t, hiddenIDs)
	for _, login := range []string{accessRestricted, accessFull} {
		client := dial(t, login)
		if start := subscribeEventsStart(t, client, "events", &since); start != liveEventsStart("events", since, true) {
			t.Fatalf("%s's replay of other people's marks = %+v, want a complete replay from %d", login, start, since)
		}
		live[login+"/empty-replay"] = client
		if login == accessFull {
			for index, want := range hidden {
				if id := read(t, client, want); id != hiddenIDs[index] {
					t.Fatalf("replayed event = %d, want %d", id, hiddenIDs[index])
				}
			}
		}
	}
	f.appendEvents(t, projectOwner(project).event("user_state.updated", model.Actor{Kind: "user", ID: accessRestricted},
		map[string]any{"login": accessRestricted, "changed": []string{"pinned"}}))
	const laterTitle = "Still readable after other people's marks"
	requireTaken(t, "write a readable event after the filtered page", f.send(t, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"title": laterTitle}, accessOwner), http.StatusOK)
	own := markEvent{"user_state.updated", accessRestricted, "pinned"}
	for name, client := range live {
		t.Run("continued/"+name, func(t *testing.T) {
			read(t, client, own)
			readUpdate(t, client, laterTitle)
		})
	}
	for _, login := range []string{accessRestricted, accessFull} {
		t.Run("replay/"+login, func(t *testing.T) {
			client := dial(t, login)
			if start := subscribeEventsStart(t, client, "events", &since); start != liveEventsStart("events", since, true) {
				t.Fatalf("the replay left out events: %+v", start)
			}
			if login == accessFull {
				for index, want := range hidden {
					if id := read(t, client, want); id != hiddenIDs[index] {
						t.Fatalf("replayed event = %d, want %d", id, hiddenIDs[index])
					}
				}
			}
			read(t, client, own)
			readUpdate(t, client, laterTitle)
		})
	}
}

type limitedMarkPages struct {
	completed chan limitedMarkPage
}

type limitedMarkPage struct {
	ids  []int64
	rows int64
	err  error
}

type limitedMarkPageKey struct{}

func (pages *limitedMarkPages) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	reader, held := model.SocketReader(ctx)
	if !held || reader.ID != accessRestricted || !strings.Contains(data.SQL, eventSelect) ||
		!strings.Contains(data.SQL, "where e.id = any($1::bigint[])") {
		return ctx
	}
	ids, ok := data.Args[0].([]int64)
	if !ok {
		return ctx
	}
	return context.WithValue(ctx, limitedMarkPageKey{}, slices.Clone(ids))
}

func (pages *limitedMarkPages) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	ids, held := ctx.Value(limitedMarkPageKey{}).([]int64)
	if !held {
		return
	}
	select {
	case pages.completed <- limitedMarkPage{ids: ids, rows: data.CommandTag.RowsAffected(), err: data.Err}:
	case <-ctx.Done():
	}
}

func (pages *limitedMarkPages) await(t *testing.T, ids []int64) {
	t.Helper()
	seen := map[int64]bool{}
	for len(seen) < len(ids) {
		page := testwait.Receive(t, "the limited recipient to read the other people's marks before any readable event", pages.completed)
		if !slices.ContainsFunc(page.ids, func(id int64) bool { return slices.Contains(ids, id) }) {
			continue
		}
		if page.err != nil {
			t.Fatalf("read the limited recipient's page: %v", page.err)
		}
		if page.rows != 0 {
			t.Errorf("a limited recipient read %d rows from a page containing only other people's marks: %v", page.rows, page.ids)
		}
		for _, id := range page.ids {
			if slices.Contains(ids, id) {
				seen[id] = true
			}
		}
	}
}

func TestProjectEventsNameOnlyWhomTheirReaderMayKnow(t *testing.T) {
	t.Parallel()
	const hiddenController, shownController = "a-controller-of-the-hidden-project", "a-controller-of-the-shown-project"
	queries := &projectEventQueries{}
	f, project := newProjectEventFixture(t, queries)
	seedExec(t, f.database, "a hidden and a visible controller", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, 'HIDDEN', true, $3), ($2, $4, true, $3)`, hiddenController, shownController, accessOwner, project)
	server := httptest.NewServer(f.handler)
	testcleanup.Add(t, server.Close)
	dial := func(login string) *socketClient {
		t.Helper()
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=project-event-test", asUser(login)).
			servedBy(f.database).read()
	}
	live := map[string]*socketClient{}
	for _, login := range []string{accessRestricted, accessFull, accessOwner} {
		live[login] = dial(login)
		subscribeEvents(t, live[login], "events", nil)
	}
	kinds := []string{"project.created", "project.updated", "project.access_changed", projectControllerChanged}
	var events []model.Event
	for _, kind := range kinds {
		for _, login := range []string{accessOwner, accessAdmin} {
			payload := map[string]any{"key": project}
			if kind == projectControllerChanged {
				payload = map[string]any{"previous_session": hiddenController, "session": shownController, "written_at": "2026-12-27T00:00:00Z"}
			}
			events = append(events, projectOwner(project).event(kind, model.Actor{Kind: "user", ID: login}, payload))
		}
	}
	ids := f.appendEvents(t, events...)
	check := func(t *testing.T, login string, got []projectEventRow) {
		t.Helper()
		if len(got) != len(ids) {
			t.Fatalf("%s reads %d of the project's %d events", login, len(got), len(ids))
		}
		for index, event := range got {
			want := events[index].Actor
			if login == accessRestricted && want.ID == accessAdmin {
				want = model.Actor{Kind: "system", ID: "dispatch"}
			}
			if event.ID != ids[index] || event.Type != events[index].Type || !event.Actor.SameAs(want) {
				t.Errorf("%s reads event %d %s by %+v, want %d by %+v", login, event.ID, event.Type, event.Actor, ids[index], want)
			}
			if event.Type != projectControllerChanged {
				continue
			}
			previous := hiddenController
			if login != accessOwner {
				previous = ""
			}
			if deref(event.Payload.Session) != shownController || deref(event.Payload.PreviousSession) != previous {
				t.Errorf("%s reads the controller change %+v, want from %q to %q", login, event.Payload, previous, shownController)
			}
		}
	}
	readSocket := func(t *testing.T, client *socketClient) []projectEventRow {
		t.Helper()
		var got []projectEventRow
		for len(got) < len(ids) {
			frame, event := nextEvent(t, client, "events")
			if event.ID < ids[0] {
				continue
			}
			var row projectEventRow
			if err := json.Unmarshal(frame.Event, &row); err != nil {
				t.Fatal(err)
			}
			got = append(got, row)
		}
		return got
	}
	since := ids[0] - 1
	for _, login := range []string{accessRestricted, accessFull, accessOwner} {
		for _, base := range []string{"/api/v1/events/log", "/api/v2/events"} {
			t.Run(login+base, func(t *testing.T) {
				path := fmt.Sprintf("%s?after=%d", base, since)
				check(t, login, awaitHorizonRead(t, f.database, path, func() []projectEventRow { return f.readEvents(t, path, login) },
					func(got []projectEventRow) bool { return len(got) >= len(ids) }, func(got []projectEventRow) string { return fmt.Sprint(got) }))
			})
		}
	}
	for login, client := range live {
		t.Run(login+"/live", func(t *testing.T) { check(t, login, readSocket(t, client)) })
		t.Run(login+"/replay", func(t *testing.T) {
			client := dial(login)
			subscribeEvents(t, client, "events", &since)
			check(t, login, readSocket(t, client))
		})
	}
	queries.take()
	f.readEvents(t, fmt.Sprintf("/api/v2/events?after=%d", since), accessFull)
	if people, sessions := queries.take(); people != 0 || sessions != 1 {
		t.Errorf("a full member's page of %d project events reads the known people %d times and the sessions %d times, want none and one", len(ids), people, sessions)
	}
	f.readEvents(t, fmt.Sprintf("/api/v2/events?after=%d", since), accessRestricted)
	if people, sessions := queries.take(); people != 1 || sessions != 1 {
		t.Errorf("a limited member's page of %d project events reads the known people %d times and the sessions %d times, want one read of each", len(ids), people, sessions)
	}
	client := dial(accessRestricted)
	queries.take()
	if start := subscribeEventsStart(t, client, "events", &since); !start.ReplayComplete {
		t.Fatalf("the replay left out events: %+v", start)
	}
	check(t, accessRestricted, readSocket(t, client))
	if people, sessions := queries.take(); people != 1 || sessions != 1 {
		t.Errorf("a limited member's replay of %d project events reads the known people %d times and the sessions %d times, want one read of each", len(ids), people, sessions)
	}
	other := f.appendEvents(t, projectOwner(project).event("user_state.updated", model.Actor{Kind: "user", ID: accessRestricted},
		map[string]any{"login": accessRestricted, "changed": []string{"pinned"}}))
	if _, event := nextEvent(t, client, "events"); event.ID != other[0] {
		t.Fatalf("the limited member receives event %d, want its own mark %d", event.ID, other[0])
	}
	if people, sessions := queries.take(); people != 0 || sessions != 0 {
		t.Errorf("a live frame with no project event reads the known people %d times and the sessions %d times", people, sessions)
	}
	path := fmt.Sprintf("/api/v2/events?after=%d", other[0]-1)
	awaitHorizonRead(t, f.database, path, func() []projectEventRow {
		queries.take()
		return f.readEvents(t, path, accessRestricted)
	}, func(got []projectEventRow) bool { return len(got) == 1 }, func(got []projectEventRow) string { return fmt.Sprint(got) })
	if people, sessions := queries.take(); people != 0 || sessions != 0 {
		t.Errorf("a page with no project event reads the known people %d times and the sessions %d times", people, sessions)
	}
}

type projectEventQueries struct {
	mu                       sync.Mutex
	people, sessions, titles int
}

func (queries *projectEventQueries) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	queries.mu.Lock()
	defer queries.mu.Unlock()
	switch {
	case data.SQL == projectNamedPeopleSQL:
		queries.people++
	case data.SQL == access.RosterSessionsSQL:
		queries.sessions++
	case strings.Contains(data.SQL, "session_title_readable"):
		queries.titles++
	}
	return ctx
}

func (*projectEventQueries) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (queries *projectEventQueries) take() (people, sessions int) {
	queries.mu.Lock()
	defer queries.mu.Unlock()
	people, sessions = queries.people, queries.sessions
	queries.people, queries.sessions = 0, 0
	return people, sessions
}

func (queries *projectEventQueries) takeTitles() int {
	queries.mu.Lock()
	defer queries.mu.Unlock()
	titles := queries.titles
	queries.titles = 0
	return titles
}

type projectEventRow struct {
	ID      int64                   `json:"id"`
	Type    string                  `json:"type"`
	Actor   model.Actor             `json:"actor"`
	Payload projectControllerChange `json:"payload"`
}

type projectEventFixture struct{ accessFixture }

func newProjectEventFixture(t *testing.T, tracer pgx.QueryTracer) (projectEventFixture, string) {
	t.Helper()
	const project = "SHOWN"
	f := projectEventFixture{newAccessFixture(t, testServerOptions{lifetime: t.Context(), tracer: tracer})}
	f.project(t, project)
	f.project(t, "HIDDEN")
	requireTaken(t, "list the limited member", f.send(t, http.MethodPut, "/api/v2/projects/"+project+"/access/persons/"+accessRestricted, nil, accessOwner), http.StatusOK)
	f.makePrivate(t, "HIDDEN")
	return f, project
}

func (f projectEventFixture) appendEvents(t *testing.T, events ...model.Event) []int64 {
	t.Helper()
	tx, err := f.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	ids := make([]int64, len(events))
	for index, event := range events {
		appended, err := f.deps.Events.Append(t.Context(), tx, event)
		if err != nil {
			t.Fatalf("append %s: %v", event.Type, err)
		}
		ids[index] = appended.ID
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return ids
}

func (f projectEventFixture) readEvents(t *testing.T, path, login string) []projectEventRow {
	t.Helper()
	response := f.send(t, http.MethodGet, path, nil, login)
	requireTaken(t, path+" as "+login, response, http.StatusOK)
	if strings.HasPrefix(path, "/api/v2/") {
		return decodeBody[logPage[projectEventRow]](t, response).Items
	}
	return decodeBody[[]projectEventRow](t, response)
}
