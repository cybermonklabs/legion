//go:build testhooks

package legion_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reviewer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/frameprojects"
)

func requireDelegationGraphAuthor(t *testing.T, rig *testserver.DelegationAPIRig, comment string) {
	t.Helper()
	authors, err := graphstore.CurrentOut(t.Context(), rig.Database.Pool, "comment", comment, []string{"authored_by"})
	if err != nil {
		t.Fatal(err)
	}
	if len(authors) != 1 || authors[0].ToKind != "session" || authors[0].ToID != rig.Subject {
		t.Fatalf("comment's graph author = %+v; want only subject session %q", authors, rig.Subject)
	}
	rig.RequireActor(t, "authored_by tuple writer", authors[0].Who)
	aliases, err := graphstore.CurrentOut(t.Context(), rig.Database.Pool, "session", rig.Subject, []string{"alias_of"})
	if err != nil {
		t.Fatal(err)
	}
	if rig.Person != "" {
		if len(aliases) != 1 || aliases[0].ToKind != "person" || aliases[0].ToID != rig.Person {
			t.Fatalf("subject's ownership alias = %+v; want %q -> person %q", aliases, rig.Subject, rig.Person)
		}
	} else if len(aliases) != 0 {
		t.Fatalf("ownerless subject acquired an owner alias: %+v", aliases)
	}
	daemonAliases, err := graphstore.CurrentOut(t.Context(), rig.Database.Pool, "session", "legion-daemon:ACME", []string{"alias_of"})
	if err != nil {
		t.Fatal(err)
	}
	if len(daemonAliases) != 0 {
		t.Fatalf("delegation aliased the daemon to a subject owner: %+v", daemonAliases)
	}
	var daemonNodes int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from graph_nodes where kind = 'session' and id = 'legion-daemon:ACME'`).Scan(&daemonNodes); err != nil {
		t.Fatal(err)
	}
	if daemonNodes != 0 {
		t.Fatal("delegated subjects' writes created a daemon author node")
	}
}

func TestDelegationAttributionConsumers(t *testing.T) {
	t.Parallel()
	t.Run("joined-subject-owner-and-reviewer", func(t *testing.T) {
		rig := testserver.NewDelegationAPIRig(t)
		own := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "Delegated attribution readers")
		other := delegationSecondSubject(t, rig, "acme-independent-writer", ciphertest.DelegationAccount)
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			t.Run(prefix, func(t *testing.T) {
				operation := apitest.DelegationOperation{Name: "forgery-proof delegated comment", Method: http.MethodPost,
					Path: prefix + "/issues/" + own.Issue + "/comments", Kind: "comment", Event: "comment.created"}
				body := map[string]any{
					"body": "Subject one retained its identity " + prefix,
					"actor": map[string]any{
						"kind": "session", "id": rig.Subject, "owner": "forged@example.com", "service": "forged-service", "project": "OTHER", "proven": false,
						"act": map[string]any{"session": "forged-daemon", "session_proven": true, "scopes": []string{"person", "approve", "p0"}},
					},
				}
				written := rig.Send(t, operation.Method, operation.Path, body, "")
				id := rig.RequireRecordedOperation(t, operation, written)
				author := apitest.DecodeBody[model.Comment](t, written).Author
				requireDelegationGraphAuthor(t, rig, id)
				if kind, authorID, named := graphstore.AuthorOf(author); !named || kind != "session" || authorID != rig.Subject {
					t.Fatalf("shared graph author reader = %s/%s (%v); want subject", kind, authorID, named)
				}
				if !graphstore.SameAuthor(author, model.BrowserActor(rig.Person)) {
					t.Fatal("author-private identity lost the authenticated subject owner")
				}
				if author.Credential != nil || author.Viewer != nil {
					t.Fatalf("recorded actor retained request-only facts: %+v", author)
				}

				before := delegationEffectSnapshot(t, rig)
				refused := rig.Send(t, http.MethodPost, operation.Path, map[string]any{
					"body": "A body cannot select another subject.", "actor": map[string]any{"kind": "session", "id": other.Subject},
				}, "")
				if refused.Code != http.StatusForbidden || apitest.GateRefusalOf(refused).Code != "ACTOR_SESSION_MISMATCH" {
					t.Fatalf("another body writer = %d %s; want 403 ACTOR_SESSION_MISMATCH", refused.Code, refused.Body.String())
				}
				delegationUnchanged(t, rig, before, "mismatching body writer")

				otherOperation := apitest.DelegationOperation{Name: "independent second writer", Method: http.MethodPost, Path: operation.Path,
					Kind: "comment", Event: "comment.created", Body: map[string]any{"body": "Subject two has independent words " + prefix, "reply_to": id}}
				secondWritten := other.Send(t, http.MethodPost, otherOperation.Path, otherOperation.Body, "")
				secondID := other.RequireRecordedOperation(t, otherOperation, secondWritten)
				secondAuthor := apitest.DecodeBody[model.Comment](t, secondWritten).Author
				requireDelegationGraphAuthor(t, other, secondID)
				if author.SameAs(secondAuthor) || author.SameAs(model.Actor{Kind: "session", ID: "legion-daemon:ACME"}) {
					t.Fatal("different subjects or subject and daemon became the same writer")
				}
				for _, test := range []struct {
					actor  model.Actor
					writer string
					want   string
				}{
					{author, rig.Subject, "the writer agent"},
					{secondAuthor, rig.Subject, "another agent"},
					{author, "legion-daemon:ACME", "another agent"},
					{secondAuthor, "legion-daemon:ACME", "another agent"},
				} {
					if got := reviewer.Author(test.actor, test.writer); got != test.want {
						t.Errorf("reviewer label for actor %q and writer %q = %q; want %q", test.actor.ID, test.writer, got, test.want)
					}
				}
				for _, writer := range []string{rig.Subject, other.Subject, "legion-daemon:ACME"} {
					record, err := reviewer.BuildRecord(t.Context(), rig.Database, reviewer.Subject{
						Text: reviewer.Text{Kind: reviewer.KindComment, Body: "The next text."}, IssueKey: own.Issue, Writer: writer, ReplyTo: id,
					})
					if err != nil {
						t.Fatal(err)
					}
					var texts []string
					for _, entry := range record.WriterTexts {
						texts = append(texts, entry.Text)
					}
					firstText, secondText := body["body"].(string), otherOperation.Body["body"].(string)
					if slices.Contains(texts, firstText) != (writer == rig.Subject) || slices.Contains(texts, secondText) != (writer == other.Subject) ||
						(writer == "legion-daemon:ACME" && len(texts) != 0) {
						t.Errorf("reviewer texts for %q = %q; must not merge subject and daemon authors", writer, texts)
					}
					for _, entry := range record.Thread {
						want := "another agent"
						if entry.Text == firstText && writer == rig.Subject || entry.Text == secondText && writer == other.Subject {
							want = "the writer agent"
						}
						if (entry.Text == firstText || entry.Text == secondText) && entry.Author != want {
							t.Errorf("reviewer thread entry %q for %q labelled %q; want %q", entry.Text, writer, entry.Author, want)
						}
					}
				}

				read := rig.AsPerson(t, http.MethodGet, "/api/v1/comments/"+id, nil)
				apitest.RequireDelegationStatus(t, "capture delegated read", read, http.StatusOK)
				captured := apitest.DecodeBody[apitest.CommentThreadRead](t, read).Comment.Author
				if prefix == "/api/v2" {
					v2Read := rig.AsPerson(t, http.MethodGet, "/api/v2/comments/"+id, nil)
					apitest.RequireDelegationStatus(t, "capture delegated v2 read", v2Read, http.StatusOK)
					rig.RequireActor(t, "delegated v2 read", apitest.DecodeBody[model.Comment](t, v2Read).Author)
					t.Logf("DELEGATION_V2_READ_CAPTURE=%s", v2Read.Body.String())
				}
				event := rig.EventActor(t, "comment.created", id)
				payload := rig.RequireOperationEvent(t, operation, id)
				var eventComment struct {
					Author model.Actor `json:"author"`
				}
				if err := json.Unmarshal(payload, &eventComment); err != nil {
					t.Fatal(err)
				}
				capture, err := json.Marshal(map[string]any{"comment_author": captured, "event_actor": event, "event_payload_author": eventComment.Author})
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("DELEGATION_ACTOR_CAPTURE=%s", capture)
			})
		}
	})
	t.Run("joined-service-subject", func(t *testing.T) {
		rig := testserver.NewDelegationAPIRig(t)
		own := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "Delegated service subject")
		service := delegationSecondSubject(t, rig, "acme-service-writer", ciphertest.DelegationServiceAccount)
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			operation := apitest.DelegationOperation{Name: "personless delegated comment", Method: http.MethodPost,
				Path: prefix + "/issues/" + own.Issue + "/comments", Kind: "comment", Event: "comment.created",
				Body: map[string]any{"body": "The service subject answers without an invented owner."}}
			response := service.Send(t, operation.Method, operation.Path, operation.Body, "")
			id := service.RequireRecordedOperation(t, operation, response)
			requireDelegationGraphAuthor(t, service, id)
			author := apitest.DecodeBody[model.Comment](t, response).Author
			if !graphstore.SameAuthor(author, model.Actor{Kind: "session", ID: service.Subject, Proven: true}) ||
				graphstore.SameAuthor(author, model.Actor{Kind: "session", ID: "legion-daemon:ACME", Proven: true}) {
				t.Fatal("ownerless proven author is not the subject alone")
			}
		}
	})
}

type frameActors struct {
	Actor   model.Actor `json:"actor"`
	Payload struct {
		Author model.Actor      `json:"author"`
		Answer *model.AskAnswer `json:"answer"`
	} `json:"payload"`
}

func readFrameActors(t *testing.T, frame []byte) frameActors {
	t.Helper()
	var item contracts.Envelope
	var event frameActors
	if err := json.Unmarshal(frame, &item); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
		t.Fatal(err)
	}
	return event
}

func cutStoredEvent(t *testing.T, rig *testserver.BrokerTokenRig, eventType, id, project string) (stored, shown frameActors, frame []byte) {
	t.Helper()
	events, err := access.Of(rig.Served.Server).ReadEventRows(t.Context(), model.BrowserActor(apitest.BrokerTestPerson),
		core.EventSelect+` where e.type = $1 and e.payload->>'id' = $2`, eventType, id)
	if err != nil || len(events) != 1 {
		t.Fatalf("the stored %s of %s = %+v, %v; want one event", eventType, id, events, err)
	}
	item, _, err := outbox.Envelope(events[0], "")
	if err != nil {
		t.Fatal(err)
	}
	whole, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	reader := frameprojects.Reader{Session: "ses_frame_reader", Sees: func(asked string) bool { return asked == project }}
	frame, err = frameprojects.Read(whole).Cut(reader)
	if err != nil {
		t.Fatal(err)
	}
	again, err := frameprojects.Read(frame).Cut(reader)
	if err != nil || !bytes.Equal(again, frame) {
		t.Errorf("a second cut changed the %s: %v\n got %s\nwant %s", eventType, err, again, frame)
	}
	return readFrameActors(t, whole), readFrameActors(t, frame), frame
}

func TestAFrameOfItsProjectKeepsADelegatedAgentsActAndOrigin(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDelegationAPIRig(t)
	own := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "Delegated frames")
	origin := &model.ActorOrigin{Host: "delegated-host", Machine: "delegated-machine", Cwd: "/delegated-directory",
		Tmux: "delegated-tmux", Pane: "delegated-pane", SessionTitle: "Delegated title"}
	operation := apitest.DelegationOperation{Name: "delegated comment with an origin", Method: http.MethodPost,
		Path: "/api/v1/issues/" + own.Issue + "/comments", Kind: "comment", Event: "comment.created"}
	id := rig.RequireRecordedOperation(t, operation, rig.Send(t, operation.Method, operation.Path, map[string]any{
		"body": "Readable answer", "actor": map[string]any{"kind": "session", "id": rig.Subject, "origin": origin},
	}, ""))
	stored, shown, frame := cutStoredEvent(t, rig.BrokerTokenRig, operation.Event, id, "ACME")
	for what, actor := range map[string]model.Actor{"stored event's actor": stored.Actor, "stored comment's author": stored.Payload.Author} {
		rig.RequireActor(t, what, actor)
		if !reflect.DeepEqual(actor.Origin, origin) {
			t.Fatalf("%s has the origin %+v; want the one the request named: %+v", what, actor.Origin, origin)
		}
	}
	if !reflect.DeepEqual(shown, stored) {
		t.Errorf("the frame shows %+v; want the delegated agent as it is stored, %+v: %s", shown, stored, frame)
	}
}

func TestAFrameHidesTheActAndOriginOfABrokerTokensWriter(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const named, persons = "a-named-token-that-comments-in-another-project", "a-persons-token-that-answers"
	rig.Broker.Says(named, apitest.LiveNamedToken(caller.Jkt))
	rig.Broker.Says(persons, apitest.PersonScopedTokenAnswer(caller.Jkt))
	testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
	other := testserver.SeedProject(t, rig, "OTHER", "Other")
	system := model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}

	t.Run("a session of another project", func(t *testing.T) {
		origin := &model.ActorOrigin{Host: "foreign-host", Machine: "foreign-machine", Cwd: "/foreign-directory",
			Tmux: "foreign-tmux", Pane: "foreign-pane", SessionTitle: "Foreign title"}
		written := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+other.Issue+"/comments", named, map[string]any{
			"body": "Readable answer", "actor": map[string]any{"kind": "session", "id": apitest.BrokerTestSession, "origin": origin},
		}))
		if written.Code != http.StatusCreated {
			t.Fatalf("a named token's comment in another project = %d %s; want 201", written.Code, written.Body.String())
		}
		id := apitest.DecodeBody[model.Comment](t, written).ID
		if resolved := rig.AsPerson(t, http.MethodPost, "/api/v1/comments/"+id+"/resolve", map[string]any{}); resolved.Code != http.StatusOK {
			t.Fatalf("a person's resolve of the comment = %d %s; want 200", resolved.Code, resolved.Body.String())
		}
		for _, eventType := range []string{"comment.created", "comment.resolved"} {
			stored, shown, frame := cutStoredEvent(t, rig, eventType, id, "OTHER")
			author := stored.Payload.Author
			if author.ID != apitest.BrokerTestSession || author.Project == nil || *author.Project != apitest.BrokerTestProject || !reflect.DeepEqual(author.Origin, origin) ||
				author.Act == nil || author.Act.Session != apitest.BrokerTestSession || !author.Act.SessionProven {
				t.Fatalf("UNKNOWN: the stored %s has the author %+v with act %+v; want the named token's session, its proof and its origin", eventType, author, author.Act)
			}
			want := stored
			want.Payload.Author = system
			if eventType == "comment.created" {
				want.Actor = system
			}
			if !reflect.DeepEqual(shown, want) {
				t.Errorf("the %s shows %+v; want %+v: %s", eventType, shown, want, frame)
			}
			for _, hidden := range []string{apitest.BrokerTestSession, "session_proven", "foreign-", "Foreign title"} {
				if bytes.Contains(frame, []byte(hidden)) {
					t.Errorf("the %s tells %q of an agent of a hidden project: %s", eventType, hidden, frame)
				}
			}
		}
	})

	t.Run("a session that acted for a person", func(t *testing.T) {
		askID := testserver.OpenAskAs(t, rig.Handler, other.Issue, "session-asking", "Which option?")
		answered := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/asks/"+askID+"/answer", persons, map[string]any{
			"selected": []string{"Yes"}, "expected_edited_at": nil,
		}))
		if answered.Code != http.StatusOK {
			t.Fatalf("an answer under a person's broker token = %d %s; want 200", answered.Code, answered.Body.String())
		}
		stored, shown, frame := cutStoredEvent(t, rig, "ask.answered", askID, "OTHER")
		apitest.RequirePersonActor(t, "the stored answer's", stored.Actor, apitest.BrokerTestPerson)
		act := stored.Actor.Act
		if act == nil || act.Session != apitest.BrokerTestSession || !act.SessionProven || stored.Payload.Answer == nil || !reflect.DeepEqual(stored.Payload.Answer.Act, act) {
			t.Fatalf("UNKNOWN: the stored answer has the act %+v and the answer %+v; want the session that the broker proved in both", act, stored.Payload.Answer)
		}
		hidden, answer := *act, *stored.Payload.Answer
		hidden.Session, hidden.SessionProven = contracts.DispatchHiddenWorkflowActorID, false
		answer.Act = &hidden
		want := stored
		want.Actor.Act, want.Payload.Answer = &hidden, &answer
		if !reflect.DeepEqual(shown, want) {
			t.Errorf("the frame shows %+v with act %+v and answer %+v; want the person, the answer and an act that names no agent: %s",
				shown.Actor, shown.Actor.Act, shown.Payload.Answer, frame)
		}
		for _, told := range []string{apitest.BrokerTestSession, "session_proven"} {
			if bytes.Contains(frame, []byte(told)) {
				t.Errorf("the frame tells %q of the agent that acted: %s", told, frame)
			}
		}
	})
}
