//go:build testhooks

package access_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/humaserve"
	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const (
	agentNamingPrivate = "session-of-naming-0001"
	agentOnceInPrivate = "session-of-once-0001"
	agentThatReads     = "session-of-reader-0001"
	agentOfOpen        = "session-of-open-0001"
	agentOfBoth        = "session-of-both-0001"
	daemonOfOpen       = "legion-daemon:" + apitest.BrokerTestProject
	berthsAddress      = "dispatch://" + apitest.BrokerTestProject + "/artifact/berths-md"
	cranesAddress      = "dispatch://" + apitest.BrokerTestProject + "/artifact/cranes-md"
)

var originTitles = map[string]string{
	agentNamingPrivate: "harbour rebuild", agentOnceInPrivate: "quarry survey", agentThatReads: "granary repaint", agentOfOpen: "lighthouse repair",
	agentOfBoth: "foundry audit",
}

type originRig struct {
	*testserver.PrivateProjectRig
	failing  *apitest.FailingStatement
	issue    string
	comments map[string]string
	document string
	events   int
}

func newOriginRig(t *testing.T, serving testserver.TestServerOptions) *originRig {
	t.Helper()
	failing := &apitest.FailingStatement{Marker: access.RosterSessionsSQL, Passes: math.MaxInt32}
	serving.Tracer, serving.Settle = failing, time.Hour
	rig := &originRig{PrivateProjectRig: testserver.NewPrivateProjectRig(t, serving), failing: failing, comments: map[string]string{}}
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.ListedPerson, "full", apitest.PrivateTestProject)
	apitest.SeedExec(t, rig.Database, "the agents' projects marked filled", `insert into session_projects_filled default values on conflict do nothing`)
	for session, projects := range map[string][]string{
		agentNamingPrivate: {apitest.PrivateTestProject}, agentOnceInPrivate: {apitest.PrivateTestProject}, agentThatReads: {apitest.PrivateTestProject},
		agentOfOpen: {apitest.BrokerTestProject}, agentOfBoth: {apitest.BrokerTestProject, apitest.PrivateTestProject},
	} {
		apitest.SeedExec(t, rig.Database, "the projects "+session+" worked in",
			`insert into session_projects (session_id, project_key) select $1, unnest($2::text[])`, session, projects)
	}
	rig.says(agentNamingPrivate, apitest.ListedPerson, cipheroauth.ProjectScopeNamed, apitest.PrivateTestProject)
	rig.says(agentOnceInPrivate, apitest.ListedPerson, cipheroauth.ProjectScopePerson)
	rig.says(agentThatReads, apitest.ListedPerson, cipheroauth.ProjectScopePerson, apitest.BrokerTestProject)
	rig.says(agentOfOpen, apitest.UnlistedPerson, cipheroauth.ProjectScopeNamed, apitest.BrokerTestProject)
	rig.says(agentOfBoth, apitest.ListedPerson, cipheroauth.ProjectScopeNamed, apitest.BrokerTestProject)
	rig.write(t)
	return rig
}

func (rig *originRig) says(session, person, scope string, projects ...string) {
	answer := apitest.LiveNamedToken(rig.Caller.Jkt)
	answer.Session, answer.Person, answer.ProjectScope, answer.Projects = session, person, scope, projects
	rig.Broker.Says(session, answer)
}

func placeOf(session string) string {
	place, _, _ := strings.Cut(originTitles[session], " ")
	return place
}

func (rig *originRig) as(t *testing.T, session, method, path string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	title, place := originTitles[session], placeOf(session)
	body["actor"] = map[string]any{"kind": "session", "id": session,
		"origin": map[string]any{"session_title": title, "cwd": "/srv/" + place, "machine": place + "-machine"}}
	return rig.Send(t, session, method, path, body)
}

func (rig *originRig) write(t *testing.T) {
	t.Helper()
	rig.issue = rig.Issue(t, apitest.BrokerTestProject, "Rebuild the quay", nil)
	apitest.RequireTaken(t, "make a priority", rig.as(t, agentOnceInPrivate, http.MethodPost, "/api/v2/priorities",
		map[string]any{"id": "mend-the-harbour", "title": "Mend the harbour"}), http.StatusCreated)
	parked := rig.Issue(t, apitest.BrokerTestProject, "Dredge the basin", map[string]any{"advances": []string{"mend-the-harbour"}})
	apitest.RequireTaken(t, "park an issue", rig.as(t, agentOnceInPrivate, http.MethodPatch, "/api/v1/issues/"+parked, map[string]any{"status": "backlog"}), http.StatusOK)
	rig.document = testserver.UploadProjectDocument(t, rig.Handler, apitest.BrokerTestProject, "quay.md", "# The quay\n\nIt is dry.\n")
	berths := testserver.UploadProjectDocument(t, rig.Handler, apitest.BrokerTestProject, "berths.md", "# The berths\n")
	cranes := testserver.UploadProjectDocument(t, rig.Handler, apitest.BrokerTestProject, "cranes.md", "# The cranes\n")
	apitest.RequireTaken(t, "start the issue", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+rig.issue, map[string]any{"status": "in_progress"}), http.StatusOK)
	comments, asks := "/api/v1/issues/"+rig.issue+"/comments", "/api/v1/issues/"+rig.issue+"/asks"
	for _, session := range slices.Sorted(maps.Keys(originTitles)) {
		rig.comments[session] = testserver.CreatedID(t, rig.as(t, session, http.MethodPost, comments, map[string]any{"body": "The quay is dry."}))
		ask := testserver.CreatedID(t, rig.as(t, session, http.MethodPost, asks, map[string]any{"question": apitest.RewriteQuestion,
			"options": []map[string]string{apitest.Option("Ship it", "Release it today."), apitest.Option("Do not file", "Wait.")}}))
		testserver.CreatedID(t, rig.as(t, session, http.MethodPost, comments, map[string]any{"body": "The crane answers it.", "ask_id": ask}))
		testserver.CreatedID(t, rig.as(t, session, http.MethodPost, "/api/v1/artifacts/"+rig.document+"/comments", map[string]any{"body": "The plan holds."}))
		for _, added := range []struct{ document, text string }{
			{berths, ":::callout{#" + placeOf(session) + " kind=\"note\" title=\"\"}\nIt is dry.\n:::"},
			{cranes, "One stands at " + berthsAddress + "#b-" + placeOf(session) + "."},
		} {
			apitest.RequireTaken(t, "edit a document", rig.as(t, session, http.MethodPost, "/api/v1/artifacts/"+added.document+"/edits", map[string]any{
				"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": added.text}}, "summary": "edit"}), http.StatusOK)
		}
	}
	apitest.SeedExec(t, rig.Database, "the comments' places in the issue's tree", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'comment', id::text, 'part_of', 'issue', issue_key, statement_timestamp(), author, 0, true from comments where issue_key = $1 and ask_id is null
	`, rig.issue)
	apitest.SeedExec(t, rig.Database, "each agent's approval of the document, the newest by "+agentOfBoth, `
		insert into artifact_reviews (artifact_id, version, state, actor, created_at)
		select $1::uuid, 1, 'approved', author, case when id::text = $3 then statement_timestamp() else created_at end
		from comments where id::text = any($2::text[])
	`, rig.document, slices.Collect(maps.Values(rig.comments)), rig.comments[agentOfBoth])
	resolved := testserver.CreatedID(t, rig.as(t, agentNamingPrivate, http.MethodPost, comments, map[string]any{"body": "The gate is shut."}))
	apitest.RequireTaken(t, "resolve a comment", rig.as(t, agentNamingPrivate, http.MethodPost, "/api/v1/comments/"+resolved+"/resolve", map[string]any{}), http.StatusOK)
	deleted := testserver.CreatedID(t, rig.as(t, agentNamingPrivate, http.MethodPost, comments, map[string]any{"body": "The gate is open."}))
	testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, comments, map[string]any{"body": "It is not.", "reply_to": deleted}))
	apitest.RequireTaken(t, "delete a comment", rig.as(t, agentNamingPrivate, http.MethodDelete, "/api/v1/comments/"+deleted, map[string]any{}), http.StatusOK)
	apitest.RequireTaken(t, "claim the issue", rig.as(t, agentNamingPrivate, http.MethodPost, "/api/v1/issues/"+rig.issue+"/claim", map[string]any{}), http.StatusOK)
	apitest.CreatedIssue(t, "file an issue", rig.as(t, agentNamingPrivate, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.BrokerTestProject, "title": "Paint the gate", "force": true}))
	apitest.AccessWrite(t, rig.Database, "name a spec source by each agent", func(tx pgx.Tx) error {
		for _, session := range slices.Sorted(maps.Keys(originTitles)) {
			by := model.Actor{Kind: "session", ID: session, Origin: &model.ActorOrigin{SessionTitle: originTitles[session]}}
			if _, err := rig.Deps.Events.Append(t.Context(), tx, model.SpecSourceUpdated.New(model.Event{ProjectKey: new(apitest.BrokerTestProject)}, by,
				model.SpecSourceEventPayload{Source: model.SpecSource{Project: apitest.BrokerTestProject, Repo: "acme/" + placeOf(session), Branch: "main", CreatedBy: by}})); err != nil {
				return err
			}
		}
		return nil
	})
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from events`).Scan(&rig.events); err != nil {
		t.Fatalf("count the events: %v", err)
	}
}

type originReader struct {
	name       string
	hidden     []string
	restricted bool
	send       func(t *testing.T, path, tag string) *httptest.ResponseRecorder
}

func (rig *originRig) readers() []originReader {
	browser := func(login string) func(*testing.T, string, string) *httptest.ResponseRecorder {
		return func(t *testing.T, path, tag string) *httptest.ResponseRecorder {
			t.Helper()
			return testserver.ListRead(t, rig.Handler, path, apitest.ListReadOptions{Login: login, Etag: tag})
		}
	}
	return []originReader{
		{"a person outside the private project", []string{agentNamingPrivate, agentOnceInPrivate, agentThatReads, agentOfBoth}, false, browser(apitest.UnlistedPerson)},
		{"a member of the private project", nil, false, browser(apitest.ListedPerson)},
		{"a member's agent whose token lists the open project alone", []string{agentNamingPrivate, agentOnceInPrivate, agentOfBoth}, true,
			func(t *testing.T, path, tag string) *httptest.ResponseRecorder {
				t.Helper()
				request := rig.Caller.Presenting(t, http.MethodGet, path, agentThatReads, nil)
				if tag != "" {
					request.Header.Set("If-None-Match", tag)
				}
				return rig.Serve(request)
			}},
	}
}

type originRead struct {
	path     string
	names    []string
	events   bool
	wholeLog bool
}

func (rig *originRig) reads() []originRead {
	everyone := slices.Sorted(maps.Keys(originTitles))
	claimant := []string{agentNamingPrivate}
	targets := url.Values{}
	for _, session := range everyone {
		targets.Add("ref", "dispatch://"+rig.issue+"/comment/"+rig.comments[session])
	}
	reads := []originRead{
		{path: "/api/v2/issues/" + rig.issue + "/tree?view=conversation", names: everyone},
		{path: "/api/v2/issues/" + rig.issue + "?exclude=artifacts&include=collaborators", names: everyone},
		{path: fmt.Sprintf("/api/v1/events/log?limit=%d", rig.events), names: everyone, events: true, wholeLog: true},
		{path: fmt.Sprintf("/api/v2/events?limit=%d", rig.events), names: everyone, events: true, wholeLog: true},
		{path: "/api/v2/events/pages?issue=" + rig.issue, names: everyone, events: true, wholeLog: true},
		{path: "/api/v2/artifacts/" + rig.document, names: []string{agentOfBoth}},
		{path: "/api/v2/artifacts/" + rig.document + "?include=text", names: []string{agentOfBoth}},
		{path: "/api/v2/artifacts/" + rig.document + "?version=1&include=text,blocks", names: []string{agentOfBoth}},
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		reads = append(reads,
			originRead{path: version + "/issues/" + rig.issue + "/comments", names: everyone},
			originRead{path: version + "/issues/" + rig.issue + "/asks", names: everyone},
			originRead{path: version + "/issues/" + rig.issue + "/events", names: everyone, events: true},
			originRead{path: version + "/artifacts/" + rig.document + "/events", names: everyone, events: true},
			originRead{path: version + "/artifacts/" + rig.document + "/reviews", names: everyone},
			originRead{path: version + "/issues/" + rig.issue + "/collaborators", names: everyone},
			originRead{path: version + "/reference-targets?" + targets.Encode(), names: everyone},
			originRead{path: version + "/references?" + url.Values{"to": {berthsAddress}}.Encode(), names: everyone},
			originRead{path: version + "/block-links?" + url.Values{"from": {cranesAddress}, "to": {berthsAddress}}.Encode(), names: everyone},
			originRead{path: version + "/issues?project=" + apitest.BrokerTestProject, names: claimant})
	}
	return append(reads,
		originRead{path: "/api/v1/priorities", names: []string{agentNamingPrivate, agentOnceInPrivate}},
		originRead{path: "/api/v2/priorities", names: []string{agentOnceInPrivate}})
}

func withoutOriginsOf(value any, hidden []string) any {
	switch value := value.(type) {
	case []any:
		for index := range value {
			value[index] = withoutOriginsOf(value[index], hidden)
		}
	case map[string]any:
		for name := range value {
			value[name] = withoutOriginsOf(value[name], hidden)
		}
		id, _ := value["id"].(string)
		collaborator, _ := value["session_id"].(string)
		if value["kind"] == "session" && slices.Contains(hidden, id) {
			delete(value, "origin")
			delete(value, "project")
		}
		if act, acts := value["act"].(map[string]any); acts {
			if session, _ := act["session"].(string); slices.Contains(hidden, session) {
				delete(act, "token_id")
				delete(act, "token_name")
				delete(act, "scopes")
			}
		}
		if value["kind"] == "session" && slices.Contains(hidden, collaborator) {
			delete(value, "title")
			if _, nulls := value["legion"]; nulls {
				value["title"] = nil
			}
		}
	}
	return value
}

func withoutFollowers(value any, hidden []string) any {
	switch value := value.(type) {
	case []any:
		for index := range value {
			value[index] = withoutFollowers(value[index], hidden)
		}
	case map[string]any:
		for name := range value {
			value[name] = withoutFollowers(value[name], hidden)
		}
		if followers, named := value["ask_sessions"].([]any); named {
			value["ask_sessions"] = slices.DeleteFunc(followers, func(follower any) bool {
				session, _ := follower.(string)
				return slices.Contains(hidden, session)
			})
		}
	}
	return value
}

func decodedAnswer(t *testing.T, what string, response *httptest.ResponseRecorder) any {
	t.Helper()
	apitest.RequireTaken(t, what, response, http.StatusOK)
	var value any
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		t.Fatalf("%s: %v: %s", what, err, response.Body)
	}
	return value
}

func requireOrigins(t *testing.T, what string, response *httptest.ResponseRecorder, names, hidden []string) {
	t.Helper()
	body := response.Body.String()
	for _, session := range names {
		if titled := strings.Contains(body, originTitles[session]); !strings.Contains(body, session) || titled == slices.Contains(hidden, session) {
			t.Errorf("%s, and the answer names %s: %t, with its title: %t, want its name, and its title unless it is one of %v: %s",
				what, session, strings.Contains(body, session), titled, hidden, body)
		}
	}
}

func eventsByAgents(value any) []map[string]any {
	var found []map[string]any
	switch value := value.(type) {
	case []any:
		for _, each := range value {
			found = append(found, eventsByAgents(each)...)
		}
	case map[string]any:
		if value["type"] == "comment.created" || value["type"] == model.SpecSourceUpdated.Type() {
			return []map[string]any{value}
		}
		for _, each := range value {
			found = append(found, eventsByAgents(each)...)
		}
	}
	return found
}

func requireEventOrigins(t *testing.T, what string, answer any, names, hidden []string) {
	t.Helper()
	written := map[string]int{}
	for _, event := range eventsByAgents(answer) {
		places := map[string]any{"actor": event["actor"]}
		if payload, held := event["payload"].(map[string]any); held {
			places["payload.author"] = payload["author"]
			if source, held := payload["source"].(map[string]any); held {
				places["payload.source.created_by"] = source["created_by"]
			}
		}
		for place, named := range places {
			actor, _ := named.(map[string]any)
			session, _ := actor["id"].(string)
			if !slices.Contains(names, session) {
				continue
			}
			written[session]++
			if _, placed := actor["origin"]; placed == slices.Contains(hidden, session) {
				t.Errorf("%s, and the %s of an event is %v, want its origin unless it is one of %v", what, place, actor, hidden)
			}
		}
	}
	for _, session := range names {
		if written[session] == 0 {
			t.Errorf("%s, and no event is by %s", what, session)
		}
	}
}

func TestAnAnswerKeepsWhatAHiddenAgentWroteWithoutItsOrigin(t *testing.T) {
	t.Parallel()
	rig := newOriginRig(t, testserver.TestServerOptions{})
	readers, reads := rig.readers(), rig.reads()
	public := map[string]*httptest.ResponseRecorder{}
	for _, reader := range readers {
		for _, read := range reads {
			what := reader.name + " reads " + read.path
			response := reader.send(t, read.path, "")
			answer := decodedAnswer(t, what+" while all is public", response)
			requireOrigins(t, what+" while all is public", response, read.names, nil)
			if read.events {
				requireEventOrigins(t, what+" while all is public", answer, read.names, nil)
			}
			public[what] = response
		}
	}
	for _, read := range reads {
		with, without := rig.pastTheOrigins(t, read.path)
		if with.Code != http.StatusOK || without.Code != with.Code || !maps.EqualFunc(with.Header(), without.Header(), slices.Equal) ||
			!bytes.Equal(with.Body.Bytes(), without.Body.Bytes()) {
			t.Errorf("while all is public, %s answers %d %v %s, want the answer of a chain that hides no origin: %d %v %s",
				read.path, with.Code, with.Header(), with.Body, without.Code, without.Header(), without.Body)
		}
	}

	rig.MakePrivate(t)
	for _, reader := range readers {
		for _, read := range reads {
			what := reader.name + " reads " + read.path
			want := withoutOriginsOf(decodedAnswer(t, what, public[what]), reader.hidden)
			tag := ""
			if len(reader.hidden) > 0 {
				tag = public[what].Header().Get("ETag")
			}
			response := reader.send(t, read.path, tag)
			if read.wholeLog && reader.restricted && response.Code == http.StatusForbidden {
				if code, _ := testserver.RefusalOf(t, response); code != "RESTRICTED_MEMBER" {
					t.Errorf("%s and is refused: %s, want RESTRICTED_MEMBER or the answer", what, response.Body)
				}
				continue
			}
			if response.Code != http.StatusOK {
				t.Errorf("%s with the tag of the public answer: status=%d body=%s, want 200", what, response.Code, response.Body)
				continue
			}
			got := decodedAnswer(t, what, response)
			if read.events {
				requireEventOrigins(t, what, got, read.names, reader.hidden)
			}
			if read.wholeLog {
				requireOrigins(t, what, response, read.names, reader.hidden)
				continue
			}
			got, want = withoutFollowers(got, reader.hidden), withoutFollowers(want, reader.hidden)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s and gets %s, want the public answer without the origins of %v: %s", what, response.Body, reader.hidden, public[what].Body)
			}
			own := response.Header().Get("ETag")
			if tag != "" && (own == "" || own == tag) {
				t.Errorf("%s and gets the tag %q, want a tag other than the public answer's %q", what, own, tag)
			}
			if own != "" {
				apitest.RequireTaken(t, what+" with its own tag", reader.send(t, read.path, own), http.StatusNotModified)
			}
		}
	}

	rig.failing.Passes = 0
	everyone := slices.Sorted(maps.Keys(originTitles))
	comments := "/api/v1/issues/" + rig.issue + "/comments"
	for index, hidden := range [][]string{everyone, everyone, {agentNamingPrivate, agentOnceInPrivate, agentOfOpen, agentOfBoth}} {
		reader := readers[index]
		what := reader.name + " reads " + comments
		want := withoutOriginsOf(decodedAnswer(t, what, public[what]), hidden)
		response := reader.send(t, comments, "")
		if got := decodedAnswer(t, what+" while the agents cannot be asked for", response); !reflect.DeepEqual(got, want) || response.Header().Get("ETag") != "" {
			t.Errorf("while the agents cannot be asked for, %s and gets the tag %q and %s, want no tag, and the public answer without the origins of %v",
				what, response.Header().Get("ETag"), response.Body, hidden)
		}
	}
	if failed := rig.failing.Failed.Load(); int(failed) != len(readers) {
		t.Errorf("%d questions for the agents failed, want one for each of the %d answers", failed, len(readers))
	}
}

func TestAReadByItsTagIsAnsweredAgainOnceAnAgentItNamesIsHidden(t *testing.T) {
	t.Parallel()
	rig := newOriginRig(t, testserver.TestServerOptions{})
	rig.MakePrivate(t)
	outsider, tags := rig.readers()[0], map[string]string{}
	for _, read := range rig.reads() {
		if !slices.Contains(read.names, agentOfOpen) {
			continue
		}
		what := outsider.name + " reads " + read.path + " while the open project's agent works there alone"
		open := outsider.send(t, read.path, "")
		apitest.RequireTaken(t, what, open, http.StatusOK)
		requireOrigins(t, what, open, []string{agentOfOpen}, nil)
		if tag := open.Header().Get("ETag"); tag != "" {
			tags[read.path] = tag
			apitest.RequireTaken(t, what+" by its tag", outsider.send(t, read.path, tag), http.StatusNotModified)
		}
	}
	if len(tags) == 0 {
		t.Fatal("no read that names the open project's agent has a tag, so none can be asked by it")
	}
	apitest.SeedExec(t, rig.Database, "the open project's agent begins to work in the private one",
		`insert into session_projects (session_id, project_key) values ($1, $2)`, agentOfOpen, apitest.PrivateTestProject)
	for path, tag := range tags {
		what := outsider.name + " reads " + path + " by the tag of the answer that held the origin"
		hidden := outsider.send(t, path, tag)
		if hidden.Code != http.StatusOK {
			t.Errorf("%s: status=%d, want 200", what, hidden.Code)
			continue
		}
		requireOrigins(t, what, hidden, []string{agentOfOpen}, []string{agentOfOpen})
		apitest.RequireTaken(t, what+", then by the cut answer's", outsider.send(t, path, hidden.Header().Get("ETag")), http.StatusNotModified)
	}
	apitest.SeedExec(t, rig.Database, "the agent is of the open project alone again",
		`delete from session_projects where session_id = $1 and project_key = $2`, agentOfOpen, apitest.PrivateTestProject)
	for path, tag := range tags {
		apitest.RequireTaken(t, outsider.name+" reads "+path+" by its first tag once the agent is shown again", outsider.send(t, path, tag), http.StatusNotModified)
	}
}

func TestAFileIsAnsweredByItsTagWhileAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	rig := newOriginRig(t, testserver.TestServerOptions{})
	uploaded := apitest.MultipartRequest(t, rig.Handler, "/api/v1/issues/"+rig.issue+"/artifacts", map[string]string{"name": "quay.png"},
		"quay.png", "image/png", apitest.PngBytes("the quay"), apitest.BrokerTestPerson)
	apitest.RequireTaken(t, "upload an image", uploaded, http.StatusCreated)
	image := "/api/v2/artifacts/" + apitest.DecodeBody[apitest.Uploaded](t, uploaded).Artifact.ID + "/versions/1"
	rig.MakePrivate(t)
	outsider := rig.readers()[0]
	for name, path := range map[string]string{
		"an image": image, "an image as a download": image + "?download=true",
		"a document as a download": "/api/v2/artifacts/" + rig.document + "/versions/1?download=true",
	} {
		t.Run(name, func(t *testing.T) {
			tag := apitest.ListETagOf(t, outsider.send(t, path, ""), outsider.name+" reads "+path)
			apitest.RequireNotModified(t, outsider.send(t, path, tag), tag, outsider.name+" reads "+path+" by its tag")
		})
	}
}

func (rig *originRig) pastTheOrigins(t *testing.T, target string) (with, without *httptest.ResponseRecorder) {
	t.Helper()
	hides := reflect.ValueOf(api.ServerHideAgentOriginsForTest).Pointer()
	table := api.RouteLayerTableForTest()
	rest := slices.DeleteFunc(slices.Clone(table), func(layer api.RouteLayerForTest) bool {
		return reflect.ValueOf(api.RouteLayerWrapForTest(&layer)).Pointer() == hides
	})
	if len(rest) != len(table)-1 {
		t.Fatalf("the route table holds the layer that hides origins %d times, want once", len(table)-len(rest))
	}
	caller := *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Human: true,
		Actor: model.Actor{Kind: "user", ID: apitest.UnlistedPerson, Credential: core.PersonCredentialForTest, Proven: true}})
	var operations []routing.Binding
	for _, route := range rig.Served.Deps.Routes {
		if route.Binding != nil && route.Route.Version == core.ApiV2 && route.Method() == http.MethodGet {
			operations = append(operations, *route.Binding)
		}
	}
	answer := func(layers []api.RouteLayerForTest) *httptest.ResponseRecorder {
		through := func(route core.ApiRoute) http.HandlerFunc {
			chain := api.WithAPIVersionForTest(route.Version, api.ServerThroughLayersForTest(rig.Served, layers, route))
			return func(w http.ResponseWriter, r *http.Request) {
				chain(w, r.WithContext(context.WithValue(r.Context(), core.ResolvedCallerKeyForTest{}, caller)))
			}
		}
		mux := http.NewServeMux()
		for _, route := range api.ServerRoutesForTest(rig.Served) {
			if route.Method == http.MethodGet && !route.Ref.NamesOperation() {
				mux.HandleFunc(route.Method+" "+route.Pattern, through(route))
			}
		}
		if err := routing.Compose(humaconfig.API(mux, humaconfig.New(routing.NewRegistry(api.SchemaNames()))), routing.Layer{
			Chain: func(facts routing.OperationFacts) func(http.Handler) http.Handler {
				route := api.ServerOperationsForTest(rig.Served)[facts.Huma.Method+" "+facts.Huma.Path]
				return func(next http.Handler) http.Handler {
					route.Handler = humaserve.Handler(route, next)
					return through(route)
				}
			},
			Request: api.ServerBackgroundForTest(rig.Served).Request,
			Needs:   api.OperationNeeds,
		}, operations); err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, target, nil))
		return response
	}
	return answer(table), answer(rest)
}

type statusActors struct {
	child           string
	workflow, event map[string]any
}

func (rig *originRig) statusActors(t *testing.T, child string) statusActors {
	t.Helper()
	type source struct {
		ID    int64          `json:"event_id"`
		Actor map[string]any `json:"actor"`
	}
	workflow := rig.Send(t, daemonOfOpen, http.MethodGet, "/api/v2/issues/"+child+"/workflow", nil)
	apitest.RequireTaken(t, "read the workflow of "+child, workflow, http.StatusOK)
	changed := apitest.DecodeBody[struct {
		People struct {
			Status struct {
				Changed source `json:"changed"`
			} `json:"status"`
		} `json:"people"`
	}](t, workflow).People.Status.Changed
	events := rig.Send(t, daemonOfOpen, http.MethodGet, fmt.Sprintf("/api/v1/issues/%s/events?ids=%d", child, changed.ID), nil)
	apitest.RequireTaken(t, "read the status event of "+child, events, http.StatusOK)
	found := apitest.DecodeBody[[]source](t, events)
	if len(found) != 1 {
		t.Fatalf("%s has %d events of the id %d, want one: %s", child, len(found), changed.ID, events.Body)
	}
	return statusActors{child: child, workflow: changed.Actor, event: found[0].Actor}
}

func TestTheWorkflowAndTheStatusEventNameOneActor(t *testing.T) {
	t.Parallel()
	rig := newOriginRig(t, testserver.TestServerOptions{})
	rig.Broker.Says(daemonOfOpen, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.BrokerTestProject))
	var public []statusActors
	for _, by := range []string{agentNamingPrivate, agentOnceInPrivate} {
		for _, status := range []string{"todo", "done"} {
			child := apitest.CreatedIssue(t, by+" files a child", rig.as(t, by, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": apitest.BrokerTestProject, "title": "Mend the " + status + " rail", "parent": rig.issue, "status": "todo", "force": true})).Key
			if status != "todo" {
				apitest.RequireTaken(t, by+" ends "+child, rig.as(t, by, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": status}), http.StatusOK)
			}
			actors := rig.statusActors(t, child)
			for _, actor := range []map[string]any{actors.workflow, actors.event} {
				if actor["kind"] != "session" || actor["id"] != by {
					t.Fatalf("while all is public, the %s of %s was set by %v, want %s", status, child, actor, by)
				}
			}
			public = append(public, actors)
		}
	}

	rig.MakePrivate(t)
	for _, before := range public {
		withoutOriginsOf(before.event, []string{agentNamingPrivate, agentOnceInPrivate})
		if got := rig.statusActors(t, before.child); !reflect.DeepEqual(got, before) {
			t.Errorf("the daemon of the open project reads that %v set the status of %s, and in the event %v, want %v and %v",
				got.workflow, before.child, got.event, before.workflow, before.event)
		}
	}
}

func memberOf(value any, name string) any {
	object, held := value.(map[string]any)
	if !held {
		return nil
	}
	if member, held := object[name]; held {
		return member
	}
	for _, each := range object {
		if found := memberOf(each, name); found != nil {
			return found
		}
	}
	return nil
}

func TestARefusalAndAWritesAnswerNameAHiddenAgentWithoutItsOrigin(t *testing.T) {
	t.Parallel()
	live := &apitest.LiveRegistry{}
	live.Set(agentNamingPrivate)
	rig := newOriginRig(t, testserver.TestServerOptions{EnvoyURL: apitest.ClaimListener(t, live, func(int) {}).URL})
	require := func(what string, response *httptest.ResponseRecorder, status int, holder, member, session string, hidden bool) {
		t.Helper()
		apitest.RequireTaken(t, what, response, status)
		var answer any
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatalf("%s: %v: %s", what, err, response.Body)
		}
		if holder != "" {
			answer = memberOf(answer, holder)
		}
		actor, _ := memberOf(answer, member).(map[string]any)
		_, placed := actor["origin"]
		_, project := actor["project"]
		if actor["kind"] != "session" || actor["id"] != session || placed == hidden || hidden && project {
			t.Errorf("%s names %v, want %s, hidden %t: %s", what, actor, session, hidden, response.Body)
		}
	}
	for _, state := range []struct {
		name, write string
		hidden      bool
	}{{"while all is public", "resolve", false}, {"while a project is private", "reopen", true}} {
		if state.hidden {
			rig.MakePrivate(t)
		}
		require("a refused claim "+state.name, rig.as(t, agentOfOpen, http.MethodPost, "/api/v1/issues/"+rig.issue+"/claim", map[string]any{}),
			http.StatusConflict, "claim", "actor", agentNamingPrivate, state.hidden)
		require("a refused claim in v2 "+state.name, rig.as(t, agentOfOpen, http.MethodPut, "/api/v2/issues/"+rig.issue+"/claim", map[string]any{}),
			http.StatusConflict, "claim", "actor", agentNamingPrivate, state.hidden)
		require("a person's "+state.write+" of a comment "+state.name, apitest.DispatchRequest(t, rig.Handler, http.MethodPost,
			"/api/v1/comments/"+rig.comments[agentOfBoth]+"/"+state.write, map[string]any{}, apitest.UnlistedPerson),
			http.StatusOK, "", "author", agentOfBoth, state.hidden)
	}
	for _, caller := range []struct {
		name, token string
		hidden      bool
	}{
		{"by an outsider's agent", rig.NamingTokenOf(apitest.UnlistedPerson), true},
		{"by a member's agent", rig.NamingTokenOf(apitest.ListedPerson), false},
	} {
		issue, comment := "/api/v1/issues/"+rig.issue, "/api/v1/comments/"+rig.comments[agentOfBoth]
		for _, request := range []struct {
			name, method, path      string
			body                    map[string]any
			status                  int
			holder, member, session string
		}{
			{"a read of the comment", http.MethodGet, comment, nil, http.StatusOK, "comment", "author", agentOfBoth},
			{"a resolve of the comment", http.MethodPost, comment + "/resolve", map[string]any{}, http.StatusOK, "", "author", agentOfBoth},
			{"a reopen of the comment", http.MethodPost, comment + "/reopen", map[string]any{}, http.StatusOK, "", "author", agentOfBoth},
			{"a refused claim", http.MethodPost, issue + "/claim", map[string]any{}, http.StatusConflict, "claim", "actor", agentNamingPrivate},
			{"a read of the issue", http.MethodGet, issue, nil, http.StatusOK, "claim", "actor", agentNamingPrivate},
			{"a new title", http.MethodPatch, issue, map[string]any{"title": "Rebuild the quay " + caller.name}, http.StatusOK, "claim", "actor", agentNamingPrivate},
		} {
			require(request.name+" "+caller.name, rig.Send(t, caller.token, request.method, request.path, request.body),
				request.status, request.holder, request.member, request.session, caller.hidden)
		}
	}
}

func TestAThreadsFollowersKeepTheReaderOfTitles(t *testing.T) {
	t.Parallel()
	rig := newOriginRig(t, testserver.TestServerOptions{})
	followers := "/api/v2/comments/" + rig.comments[agentOfBoth] + "/followers"
	require := func(when, login string, titled bool) {
		t.Helper()
		for _, agent := range []struct{ session, how string }{{agentOfBoth, "writer"}, {agentNamingPrivate, "explicit"}} {
			want := conversations.CommentThreadFollowerForTest{SessionID: agent.session, How: agent.how}
			if titled {
				want.Title = originTitles[agent.session]
			}
			followed := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, followers+"/"+agent.session, map[string]any{}, login)
			apitest.RequireTaken(t, login+" follows for "+agent.session+" "+when, followed, http.StatusOK)
			if got := apitest.DecodeBody[conversations.CommentThreadFollowerForTest](t, followed); got != want {
				t.Errorf("%s: the follow answers %+v to %s, want %+v", when, got, login, want)
			}
			listed := testserver.ListRead(t, rig.Handler, followers, apitest.ListReadOptions{Login: login})
			apitest.RequireTaken(t, login+" lists the followers "+when, listed, http.StatusOK)
			got := apitest.DecodeBody[conversations.CommentThreadFollowersForTest](t, listed).Followers
			if titled && !slices.Contains(got, want) {
				t.Errorf("%s: the list names %+v to %s, want %+v in it", when, got, login, want)
			}
			if !titled && slices.ContainsFunc(got, func(follower conversations.CommentThreadFollowerForTest) bool {
				return follower.SessionID == agent.session
			}) {
				t.Errorf("%s: the list names %+v to %s, who may not see %s", when, got, login, agent.session)
			}
		}
		apitest.RequireTaken(t, login+" ends the follow of an agent that writes nothing there "+when,
			apitest.DispatchRequest(t, rig.Handler, http.MethodDelete, followers+"/"+agentNamingPrivate, map[string]any{}, login), http.StatusNoContent)
	}
	require("while all is public", apitest.UnlistedPerson, true)
	rig.MakePrivate(t)
	require("while a project is private", apitest.UnlistedPerson, false)
	require("while a project is private", apitest.ListedPerson, true)
}

func TestARepeatedFollowAnswersWhatItsCallerSeesNow(t *testing.T) {
	t.Parallel()
	rig := newOriginRig(t, testserver.TestServerOptions{})
	type keyedFollow struct{ login, session, key, answer string }
	follow := func(of keyedFollow) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, rig.Handler, http.MethodPut,
			"/api/v2/comments/"+rig.comments[agentOfBoth]+"/followers/"+of.session, map[string]any{}, of.login, of.key)
	}
	var sent []keyedFollow
	for _, login := range []string{apitest.UnlistedPerson, apitest.ListedPerson} {
		for _, session := range []string{agentOfBoth, agentNamingPrivate} {
			first := keyedFollow{login: login, session: session, key: uuid.NewString()}
			answer := follow(first)
			if first.answer = answer.Body.String(); answer.Code != http.StatusOK || apitest.Replayed(answer) || !strings.Contains(first.answer, `"title":"`+originTitles[session]+`"`) {
				t.Fatalf("while all is public, %s follows for %s: %d %s, want 200 with the title", login, session, answer.Code, first.answer)
			}
			sent = append(sent, first)
		}
	}
	rig.MakePrivate(t)
	for _, first := range sent {
		want := first.answer
		if first.login == apitest.UnlistedPerson {
			want = strings.Replace(want, originTitles[first.session], "", 1)
		}
		if again := follow(first); again.Code != http.StatusOK || !apitest.Replayed(again) || again.Body.String() != want {
			t.Errorf("while a project is private, %s repeats the follow for %s: %d %s, want the kept %s", first.login, first.session, again.Code, again.Body.String(), want)
		}
	}
}
