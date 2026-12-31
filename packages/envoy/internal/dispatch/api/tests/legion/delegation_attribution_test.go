//go:build testhooks

package legion_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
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
