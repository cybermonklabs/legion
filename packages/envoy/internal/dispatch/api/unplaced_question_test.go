package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Under row security every full member holds a row of no project. So only the conditions of the server's own reads keep a
// question that a person asked under no project for that person.
func TestAQuestionUnderNoProjectIsItsAuthorsAlone(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "CORE")
	createReferenceAPIProject(t, handler, "HIDE")
	const author, outsider, member = "alice", "unplaced-outsider@example.com", "unplaced-member@example.com"
	seedMember(t, database, deps, author, "full", "")
	seedMember(t, database, deps, outsider, "full", "")
	seedMember(t, database, deps, member, "full", "HIDE")
	issue, hidden := createReferenceAPIIssue(t, handler, "CORE").Key, createReferenceAPIIssue(t, handler, "HIDE").Key
	accessWrite(t, database, "make HIDE private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "HIDE", model.ProjectPrivate, model.BrowserActor(author))
		return err
	})

	const word, phrase = "vellichor", "late in the vellichor plan"
	asked := dispatchRequest(t, handler, http.MethodPost, "/api/v2/going-requests",
		map[string]any{"words": "Why is " + hidden + " " + phrase + "?"}, author)
	requireTaken(t, "ask under no project", asked, http.StatusCreated)
	run := decodeBody[askedRun](t, asked)
	if run.Project != "" {
		t.Fatalf("the question stands under the project %q, want none", run.Project)
	}
	goingRoutesRig{handler: handler, server: directServer(deps), database: database}.awaitTerminal(t, run.ID)
	runWindowAhead(t, database, run.ID)
	written := requestForRun(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "What the run found."}, author, run.ID)
	requireTaken(t, "write a comment under the question", written, http.StatusCreated)

	reads := func(name, login string) *credentialReads {
		return &credentialReads{t: t, handler: handler, name: name, login: login}
	}
	her := reads("the author", author)
	others := []*credentialReads{reads("a full member outside HIDE", outsider), reads("a member who sees every project", member)}

	then := url.QueryEscape(run.CreatedAt.UTC().Format(time.RFC3339Nano))
	byID := func(id string) []string {
		address := url.QueryEscape("dispatch://" + graphstore.KindInteraction + "/" + id)
		return []string{
			"/api/v1/references?to=" + address, "/api/v1/references?from=" + address, "/api/v1/references?to=" + address + "&as_of=" + then,
			"/api/v2/references?to=" + address, "/api/v2/references?from=" + address,
			"/api/v1/reference-targets?ref=" + address, "/api/v2/reference-targets?ref=" + address,
			"/api/v2/going-requests/" + id + "/stream",
		}
	}
	nobodys := uuid.NewString()
	held, missing := byID(run.ID), byID(nobodys)
	for _, reader := range others {
		for index, path := range held {
			question, none := reader.get(path), reader.get(missing[index])
			if question.Code != none.Code || question.Body.String() != strings.ReplaceAll(none.Body.String(), nobodys, run.ID) {
				t.Errorf("%s reads %s as %d %s, and a question that nobody asked as %d %s", reader.name, path,
					question.Code, question.Body.String(), none.Code, none.Body.String())
			}
		}
	}
	if node := decodeBody[model.GraphReferences](t, her.ok(held[0])).Node; !strings.Contains(node.Text, phrase) || len(node.Frames) == 0 {
		t.Errorf("the author reads her question as %+v, want its words and its frames", node)
	}

	comment := url.QueryEscape("dispatch://" + issue + "/comment/" + decodeBody[writtenRecord](t, written).ID)
	for _, list := range []struct {
		path  string
		shows bool
	}{
		{"/api/v1/references?from=" + comment, true},
		{"/api/v2/references?from=" + comment, true},
		{"/api/v1/people/" + author + "/nodes", true},
		{"/api/v2/nodes?person=" + author, true},
		{"/api/v1/search?q=" + word, false},
		{"/api/v1/search?q=" + word + "&as_of=" + then, false},
		{"/api/v2/search-results?q=" + word, false},
	} {
		for _, reader := range append(others, her) {
			body := reader.ok(list.path).Body.String()
			if shown := strings.Contains(body, run.ID); shown != (list.shows && reader == her) {
				t.Errorf("%s: %s names the question: %t, want %t: %s", reader.name, list.path, shown, !shown, body)
			}
			var answer struct {
				Total                       *int
				Edges, Rows, Items, Results []json.RawMessage
			}
			if err := json.Unmarshal([]byte(body), &answer); err != nil {
				t.Fatalf("decode %s: %v", list.path, err)
			}
			listed := len(answer.Edges) + len(answer.Rows) + len(answer.Items) + len(answer.Results)
			if answer.Total != nil && *answer.Total != listed {
				t.Errorf("%s: %s counts %d and lists %d: %s", reader.name, list.path, *answer.Total, listed, body)
			}
		}
	}
	for _, reader := range others {
		for _, body := range reader.bodies {
			if strings.Contains(body, phrase) {
				t.Errorf("%s reads the question's words in %s", reader.name, body)
			}
		}
	}
}
