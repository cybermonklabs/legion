//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestEventReferencesUseTheSameProjectionOnListsReplayAndLive(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Lifetime: t.Context()})
	issue := rig.Issue(t, apitest.BrokerTestProject, "Readable reference event", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Hidden reference target", nil)
	document := testserver.CreateProjectDocument(t, rig.Handler, apitest.BrokerTestProject, "Reference target", "# Reference target\n")
	askResponse := rig.AsPerson(t, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Ready?", "anchor": map[string]string{"artifact": document.Slug, "quote": "Reference target"},
	})
	apitest.RequireTaken(t, "ask on the public document", askResponse, http.StatusCreated)
	ask := apitest.DecodeBody[model.Ask](t, askResponse)
	rig.MakePrivate(t)
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	dial := func(authorized bool) *testserver.SocketClient {
		t.Helper()
		header := apitest.AsUser(apitest.BrokerTestPerson)
		if !authorized {
			header = rig.Caller.Presenting(t, http.MethodGet, "/ws/live", apitest.ScopedToken, nil).Header
		}
		return testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=reference-test", header).
			ServedBy(rig.Database).Read()
	}
	after := apitest.EventHead(t, rig.Database)
	inside, outside := dial(true), dial(false)
	testserver.SubscribeEvents(t, inside, "events", nil)
	testserver.SubscribeEvents(t, outside, "events", nil)
	tx, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	changes, err := refs.CountedChanges(t.Context(), tx, []refs.Target{{Kind: "issue", ID: hidden}, {Kind: "issue", ID: issue}, {Kind: "ask", ID: ask.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(changes.Targets, func(reference model.ChangedReference) bool {
		return reference.ID == hidden && reference.Project != nil && *reference.Project == apitest.PrivateTestProject
	}) {
		t.Fatalf("the stored entries record no project for an answer to leave out: %+v", changes.Targets)
	}
	stored := map[int64]model.Event{}
	for _, kind := range referenceEventKinds {
		var eventPayload any
		if strings.HasPrefix(kind, "ask.") {
			copied := ask
			copied.Question = "Guess " + hidden
			eventPayload = model.AskEventPayload{
				Ask: copied,
				ReferenceChangesPayload: model.ReferenceChangesPayload{
					ReferencesChanged: changes.Targets,
				},
			}
		} else {
			payload := map[string]any{
				"id": ask.ID, "key": issue, "kind": "question", "question": "Guess " + hidden,
				"body": "Guess " + hidden, "artifact_id": document.ID,
				"artifact": map[string]any{"id": document.ID, "name": "Visible document"},
				"version":  map[string]any{"number": 1}, "version_event_id": nil,
			}
			model.NameReferenceChanges(payload, changes)
			eventPayload = payload
		}
		event, err := rig.Deps.Events.Append(t.Context(), tx, core.IssueOwnerForTest(issue).Event(kind, model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}, eventPayload))
		if err != nil {
			t.Fatal(err)
		}
		stored[event.ID] = event
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	last := rig.Issue(t, apitest.BrokerTestProject, "End of reference projection", nil)
	assert := func(rows []json.RawMessage, authorized bool, ownerList bool) {
		t.Helper()
		seen := map[string]bool{}
		for _, raw := range rows {
			var event struct {
				ID      int64
				Type    string
				Payload struct {
					Body       string
					Question   string
					References []model.ChangedReference `json:"references_changed"`
				}
			}
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			if _, held := stored[event.ID]; !held {
				continue
			}
			seen[event.Type] = true
			if strings.HasPrefix(event.Type, "ask.") {
				if event.Payload.Question != "Guess "+hidden {
					t.Fatalf("visible ask text changed: %s", raw)
				}
			} else if event.Payload.Body != "Guess "+hidden || event.Payload.Question != "Guess "+hidden {
				t.Fatalf("visible text changed: %s", raw)
			}
			if apitest.NamesReference(event.Payload.References, "issue", hidden) != authorized ||
				!apitest.NamesReference(event.Payload.References, "issue", issue) || !apitest.NamesReference(event.Payload.References, "ask", ask.ID) {
				t.Errorf("%s references authorized=%t: %s", event.Type, authorized, raw)
			}
			for _, reference := range event.Payload.References {
				if reference.Project != nil {
					t.Errorf("%s answers the project %q that its stored entry of %s %s records", event.Type, *reference.Project, reference.Kind, reference.ID)
				}
			}
		}
		for _, kind := range referenceEventKinds {
			if ownerList && kind == "references.published" {
				continue
			}
			if !seen[kind] {
				t.Errorf("%s was not served", kind)
			}
		}
	}
	readSocket := func(client *testserver.SocketClient) []json.RawMessage {
		t.Helper()
		var rows []json.RawMessage
		for {
			frame, event := testserver.NextEvent(t, client, "events")
			if event.IssueKey != nil && *event.IssueKey == last {
				return rows
			}
			rows = append(rows, frame.Event)
		}
	}
	assert(readSocket(inside), true, false)
	assert(readSocket(outside), false, false)
	for _, authorized := range []bool{true, false} {
		client := dial(authorized)
		if start := testserver.SubscribeEventsStart(t, client, "events", &after); !start.ReplayComplete {
			t.Fatalf("replay skipped the page: %+v", start)
		}
		assert(readSocket(client), authorized, false)
		for _, base := range []string{"/api/v1/events/log", "/api/v2/events", "/api/v1/issues/" + issue + "/events", "/api/v2/issues/" + issue + "/events"} {
			from := after
			if strings.Contains(base, "/issues/") {
				from = 0
			}
			path := fmt.Sprintf("%s?after=%d&limit=%d", base, from, core.MaxEventPageForTest)
			var response *httptest.ResponseRecorder
			if authorized {
				response = rig.AsPerson(t, http.MethodGet, path, nil)
			} else {
				response = rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
			}
			apitest.RequireTaken(t, path, response, http.StatusOK)
			var rows []json.RawMessage
			if strings.HasPrefix(base, "/api/v1/") {
				rows = apitest.DecodeBody[[]json.RawMessage](t, response)
			} else {
				rows = apitest.DecodeBody[struct{ Items []json.RawMessage }](t, response).Items
			}
			assert(rows, authorized, strings.Contains(base, "/issues/"))
		}
	}
}

var referenceEventKinds = []string{
	"issue.created", "issue.updated", "issue.closed", "artifact.created", "artifact.version",
	"ask.opened", "ask.answered", "ask.edited", "ask.resolved", "ask.handed_back", "ask.asked_of", "ask.anchor_refreshed",
	"comment.created", "comment.edited", "comment.deleted", "comment.answered", "comment.resolved", "comment.reopened", "comment.anchor_refreshed",
	"suggestion.accepted", "suggestion.rejected", "message.created", "message.edited", "message.deleted", "message.answered", "references.published",
}

func TestUnknownEventReferencesUseOneCurrentRequestRoleRead(t *testing.T) {
	t.Parallel()
	queries := &eventReferenceQueries{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: queries})
	issue := rig.Issue(t, apitest.BrokerTestProject, "Visible page owner", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Private question's issue", nil)
	document := testserver.CreateProjectDocument(t, rig.Handler, apitest.BrokerTestProject, "Public question document", "# Public\n")
	ids := []string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	apitest.SeedExec(t, rig.Database, "two questions on the public document and one in the private project", `insert into asks (id, artifact_id, issue_key, author, question)
		values ($1::uuid, $4::uuid, null, '{"kind":"user","id":"alice"}', 'Which?'),
		       ($2::uuid, $4::uuid, null, '{"kind":"user","id":"bob"}', 'Which?'),
		       ($3::uuid, null, $5, '{"kind":"user","id":"alice"}', 'Which?')`, ids[0], ids[1], ids[2], document.ID, hidden)
	rig.MakePrivate(t)
	viewer := model.Viewer{Open: true, Person: "bob", Sees: []string{apitest.BrokerTestProject}, AnyPrivate: true}
	makeEvent := func(references []model.ChangedReference) model.Event {
		raw, err := json.Marshal(map[string]any{"body": "Visible text", "references_changed": references})
		if err != nil {
			t.Fatal(err)
		}
		return model.Event{Type: "message.created", Payload: json.RawMessage(raw), Project: apitest.BrokerTestProject}
	}
	events := []model.Event{makeEvent([]model.ChangedReference{
		{Kind: "ask", ID: ids[0], ArtifactID: &document.ID},
		{Kind: "ask", ID: ids[1], ArtifactID: &document.ID},
		{Kind: "ask", ID: ids[2], IssueKey: &hidden, Project: new("")},
	})}
	queries.take()
	named := func(viewer model.Viewer, page []model.Event) []model.ChangedReference {
		t.Helper()
		page = slices.Clone(page)
		sight, err := rig.Served.ReadEventSight(store.WithSystemWork(t.Context()), viewer, page)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sight.Project(&page[0]); err != nil {
			t.Fatal(err)
		}
		var payload struct {
			References []model.ChangedReference `json:"references_changed"`
		}
		if err := json.Unmarshal(page[0].Payload.(json.RawMessage), &payload); err != nil {
			t.Fatal(err)
		}
		return payload.References
	}
	kept := named(viewer, events)
	if !apitest.NamesReference(kept, "ask", ids[0]) || !apitest.NamesReference(kept, "ask", ids[1]) || apitest.NamesReference(kept, "ask", ids[2]) || queries.take() != 1 {
		t.Fatal("one request-role lookup must keep public-document asks and reject the private project's ask")
	}
	for _, page := range [][]model.Event{{makeEvent(nil)}, {makeEvent([]model.ChangedReference{{Kind: "issue", ID: issue}})}} {
		named(viewer, page)
		if count := queries.take(); count != 0 {
			t.Fatalf("a page with no unresolved reference made %d lookups", count)
		}
	}
	all := viewer
	all.AnyPrivate = false
	if kept := named(all, events); len(kept) != len(ids) || queries.take() != 0 {
		t.Fatalf("while everything is public the page made a lookup or lost a reference: %+v", kept)
	}
	member := viewer
	member.Sees = []string{apitest.BrokerTestProject, apitest.PrivateTestProject}
	if kept := named(member, events); !apitest.NamesReference(kept, "ask", ids[2]) {
		t.Fatalf("a member of the private project lost its ask: %+v", kept)
	}
}

type eventReferenceQueries struct {
	mu    sync.Mutex
	count int
}

func (queries *eventReferenceQueries) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == core.ReadableItemsStatementForTest {
		queries.mu.Lock()
		queries.count++
		queries.mu.Unlock()
	}
	return ctx
}

func (*eventReferenceQueries) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (queries *eventReferenceQueries) take() int {
	queries.mu.Lock()
	defer queries.mu.Unlock()
	count := queries.count
	queries.count = 0
	return count
}

func TestUnknownReferencesKeepReadableItemsAcrossAnUnrelatedPrivateProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "Historical reference owner", nil)
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, "carol", "full", "")
	public := testserver.CreateProjectDocument(t, rig.Handler, apitest.BrokerTestProject, "Public reference", "# Public\n")
	ownFile, otherFile, hiddenFile := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, file := range []struct{ id, author, project string }{
		{ownFile, "dave", ""}, {otherFile, "bob", ""}, {hiddenFile, "carol", apitest.PrivateTestProject},
	} {
		actor := model.Actor{Kind: "user", ID: file.author}
		if file.project != "" {
			actor.Project = &file.project
		}
		by, err := json.Marshal(actor)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rig.Database.Pool.Exec(t.Context(), `insert into artifacts (id, session_id, slug, name, kind, created_by)
			values ($1::uuid, $2, $3, $3, 'file', $4::jsonb)`, file.id, "session-"+file.author, "reference-"+file.author, by); err != nil {
			t.Fatal(err)
		}
	}
	publicAsk := uuid.NewString()
	apitest.SeedExec(t, rig.Database, "a question on the public document", `insert into asks (id, artifact_id, author, question)
		values ($1::uuid, $2::uuid, '{"kind":"user","id":"alice"}', 'Which?')`, publicAsk, public.ID)
	tx, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	event, err := rig.Deps.Events.Append(t.Context(), tx, core.IssueOwnerForTest(issue).Event("message.created", model.Actor{Kind: "user", ID: "alice"}, map[string]any{
		"body": "Guess PRIV-1", "references_changed": []model.ChangedReference{
			{Kind: "ask", ID: publicAsk, ArtifactID: &public.ID},
			{Kind: "artifact", ID: ownFile, Ref: "dispatch://agent/session-dave/artifact/reference-dave", Project: new("")},
			{Kind: "artifact", ID: otherFile, Ref: "dispatch://agent/session-bob/artifact/reference-bob", Project: new("")},
			{Kind: "artifact", ID: hiddenFile, Ref: "dispatch://agent/session-carol/artifact/reference-carol", Project: new("")},
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	read := func(version, login string) []model.ChangedReference {
		t.Helper()
		path := "/api/" + version + "/issues/" + issue + "/events"
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
		apitest.RequireTaken(t, path, response, http.StatusOK)
		type item struct {
			ID      int64
			Payload struct {
				Body       string
				References []model.ChangedReference `json:"references_changed"`
			}
		}
		var rows []item
		if version == "v1" {
			rows = apitest.DecodeBody[[]item](t, response)
		} else {
			rows = apitest.DecodeBody[struct{ Items []item }](t, response).Items
		}
		for _, row := range rows {
			if row.ID == event.ID {
				if row.Payload.Body != "Guess PRIV-1" {
					t.Fatal("visible text changed")
				}
				return row.Payload.References
			}
		}
		t.Fatalf("event %d missing: %s", event.ID, response.Body)
		return nil
	}
	for _, version := range []string{"v1", "v2"} {
		if !apitest.NamesReference(read(version, "bob"), "ask", publicAsk) {
			t.Fatal("all-public reference missing")
		}
	}
	rig.MakePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		named := read(version, "bob")
		if !apitest.NamesReference(named, "ask", publicAsk) || !apitest.NamesReference(named, "artifact", ownFile) || !apitest.NamesReference(named, "artifact", otherFile) || apitest.NamesReference(named, "artifact", hiddenFile) {
			t.Fatalf("full member references = %+v", named)
		}
	}
	testserver.SeedMember(t, rig.Database, rig.Deps, "dave", "restricted", apitest.BrokerTestProject)
	for _, version := range []string{"v1", "v2"} {
		named := read(version, "dave")
		if !apitest.NamesReference(named, "ask", publicAsk) || !apitest.NamesReference(named, "artifact", ownFile) || apitest.NamesReference(named, "artifact", otherFile) || apitest.NamesReference(named, "artifact", hiddenFile) {
			t.Fatalf("limited member references = %+v", named)
		}
	}
}

func TestIssueEventCachesRecheckCurrentReferenceProtection(t *testing.T) {
	t.Parallel()
	queries := &eventReferenceCacheQueries{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: queries, Files: filestest.NewMemory()})
	issue := rig.Issue(t, apitest.BrokerTestProject, "Current reference protection", nil)
	for _, login := range []string{"bob", "carol"} {
		testserver.SeedMember(t, rig.Database, rig.Deps, login, "full", "")
	}
	const askProject = "ASKED"
	apitest.CreateReferenceAPIProject(t, rig.Handler, askProject)
	document := testserver.CreateProjectDocument(t, rig.Handler, askProject, "Current ask reference", "# Current\n")
	ask := uuid.NewString()
	apitest.SeedExec(t, rig.Database, "a current-reader ask", `insert into asks (id, artifact_id, author, question)
		values ($1::uuid, $2::uuid, '{"kind":"user","id":"bob"}', 'Which?')`, ask, document.ID)
	file := uploadConversationFile(t, rig, "bob", "current-reference.txt", "Bob's current file.")
	var refKey string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select ref_key from artifacts where id = $1::uuid`, file.Artifact.ID).Scan(&refKey); err != nil {
		t.Fatal(err)
	}
	block := refKey + "#current-block"
	event := appendReferenceCacheEvent(t, rig, issue, []model.ChangedReference{
		{Kind: "ask", ID: ask, Project: new("")},
		{Kind: "artifact", ID: file.Artifact.ID, Project: new("")},
		{Kind: "block", ID: block, Project: new("")},
	})
	sequence := apitest.IssueLastSeq(t, rig.Database, issue)
	paths := []string{"/api/v1/issues/" + issue + "/events", "/api/v2/issues/" + issue + "/events"}
	tags := map[string]string{}
	for _, path := range paths {
		wantCacheControl := ""
		if strings.HasPrefix(path, "/api/v2/") {
			wantCacheControl = api.TaggedAnswerCacheControlForTest
		}
		first := testserver.ListRead(t, rig.Handler, path, apitest.ListReadOptions{Login: "bob"})
		requireReferenceEvent(t, first, event, ask, file.Artifact.ID, block, true, true)
		tags[path] = apitest.ListETagOf(t, first, "all-public event references")
		if value := first.Header().Get("Cache-Control"); value != wantCacheControl {
			t.Fatalf("public event feed %s Cache-Control = %q, want %q", path, value, wantCacheControl)
		}
		if value := first.Header().Get("Content-Encoding"); value != "" {
			t.Fatalf("public event feed changed Content-Encoding to %q", value)
		}
		if first.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("public event feed content type changed: %v", first.Header())
		}
		testserver.RequireListVary(t, first, "public event page")
		bases, pages, answered := queries.bases.Load(), queries.pages.Load(), rig.Served.ListAnswers.Answered()
		conditional := testserver.ListRead(t, rig.Handler, path, apitest.ListReadOptions{Login: "bob", Etag: tags[path]})
		apitest.RequireNotModified(t, conditional, tags[path], "all-public reference validator")
		if conditional.Header().Get("Cache-Control") != wantCacheControl || conditional.Header().Get("Content-Encoding") != "" {
			t.Fatalf("public conditional response changed cache headers: %v", conditional.Header())
		}
		testserver.RequireListVary(t, conditional, "public event 304")
		warm := testserver.ListRead(t, rig.Handler, path, apitest.ListReadOptions{Login: "bob"})
		requireReferenceEvent(t, warm, event, ask, file.Artifact.ID, block, true, true)
		if warm.Header().Get("ETag") != tags[path] {
			t.Fatalf("public kept response changed validator: %v", warm.Header())
		}
		if queries.bases.Load()-bases != 2 || queries.pages.Load() != pages || rig.Served.ListAnswers.Answered() != answered+1 || queries.take() != 0 {
			t.Fatal("public conditional and kept reads must each read only the original basis, without a page or reference lookup")
		}
	}
	rig.MakePrivate(t)
	bob, err := access.Resolve(t.Context(), rig.Database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatal(err)
	}
	carol, err := access.Resolve(t.Context(), rig.Database.Pool, model.BrowserActor("carol"))
	if err != nil {
		t.Fatal(err)
	}
	if !bob.Open || !carol.Open || !bob.AnyPrivate || !carol.AnyPrivate || !slices.Equal(bob.Sees, carol.Sees) {
		t.Fatalf("need full readers with identical projects and different parties: bob=%+v carol=%+v", bob, carol)
	}
	privateTags := map[string]map[string]string{}
	privateHeld, privateAnswers := rig.Served.ListAnswers.Held(), rig.Served.ListAnswers.Answered()
	for _, path := range paths {
		privateTags[path] = map[string]string{}
		for _, login := range []string{"bob", "carol"} {
			response := testserver.ListRead(t, rig.Handler, path, apitest.ListReadOptions{Login: login, Etag: tags[path]})
			requireReferenceEvent(t, response, event, ask, file.Artifact.ID, block, true, true)
			privateTags[path][login] = apitest.ListETagOf(t, response, "private-context visible event references")
			queries.take()
			apitest.RequireNotModified(t, testserver.ListRead(t, rig.Handler, path, apitest.ListReadOptions{Login: login, Etag: privateTags[path][login]}),
				privateTags[path][login], "unchanged visible page beside an unrelated private project")
			queries.take()
		}
	}
	check := func(askVisible bool) {
		t.Helper()
		if got := apitest.IssueLastSeq(t, rig.Database, issue); got != sequence {
			t.Fatalf("reference-only writes changed parent last_seq from %d to %d", sequence, got)
		}
		for _, path := range paths {
			for index, login := range []string{"carol", "bob", "carol"} {
				queries.take()
				response := testserver.ListRead(t, rig.Handler, path, apitest.ListReadOptions{Login: login})
				requireReferenceEvent(t, response, event, ask, file.Artifact.ID, block, askVisible || login == "bob", true)
				if reads := queries.take(); reads != 1 {
					t.Fatalf("%s for %s made %d current-reference lookups, want one", path, login, reads)
				}
				tag := apitest.ListETagOf(t, response, "current reader projection")
				queries.take()
				conditional := testserver.ListRead(t, rig.Handler, path, apitest.ListReadOptions{Login: login, Etag: privateTags[path][login]})
				if index == 0 {
					requireReferenceEvent(t, conditional, event, ask, file.Artifact.ID, block, askVisible, true)
					if tag == privateTags[path][login] {
						t.Fatal("changed ask visibility reused its old validator")
					}
				} else {
					apitest.RequireNotModified(t, conditional, privateTags[path][login], "unchanged projected references")
				}
				if queries.take() != 1 {
					t.Fatal("conditional page did not make exactly one current-reference lookup")
				}
				privateTags[path][login] = tag
			}
		}
	}
	apitest.SeedExec(t, rig.Database, "make the ask's project private", `update projects set visibility = 'private', owner = 'bob' where key = $1`, askProject)
	check(false)
	apitest.SeedExec(t, rig.Database, "make the ask's project public again", `update projects set visibility = 'public' where key = $1`, askProject)
	check(true)
	for _, writer := range []struct {
		project string
		visible bool
	}{{apitest.PrivateTestProject, false}, {"", true}} {
		writeConversationFileFrom(t, rig, file.Artifact.ID, writer.project)
		if got := apitest.IssueLastSeq(t, rig.Database, issue); got != sequence {
			t.Fatalf("current file writer changed parent last_seq from %d to %d", sequence, got)
		}
		for _, path := range paths {
			queries.take()
			response := testserver.ListRead(t, rig.Handler, path, apitest.ListReadOptions{Login: "bob", Etag: privateTags[path]["bob"]})
			requireReferenceEvent(t, response, event, ask, file.Artifact.ID, block, true, writer.visible)
			tag := apitest.ListETagOf(t, response, "current file reference projection")
			if tag == privateTags[path]["bob"] {
				t.Fatal("changed current file protection reused its old validator")
			}
			privateTags[path]["bob"] = tag
			if reads := queries.take(); reads != 1 {
				t.Fatalf("current file projection made %d lookups, want one for UUID and ref_key together", reads)
			}
			apitest.RequireNotModified(t, testserver.ListRead(t, rig.Handler, path, apitest.ListReadOptions{Login: "bob", Etag: tag}), tag, "unchanged current file protection")
			if queries.take() != 1 {
				t.Fatal("unchanged current file page did not use one reference lookup")
			}
		}
	}
	for _, path := range paths {
		queries.take()
		response := testserver.ListRead(t, rig.Handler, path+"?limit=1", apitest.ListReadOptions{Login: "bob"})
		apitest.RequireTaken(t, "read a page with no unresolved reference", response, http.StatusOK)
		if reads := queries.take(); reads != 0 {
			t.Fatalf("page without unresolved references made %d lookups", reads)
		}
	}
	if rig.Served.ListAnswers.Held() != privateHeld || rig.Served.ListAnswers.Answered() != privateAnswers {
		t.Fatal("privacy-context event pages read or wrote shared answer bytes")
	}
}

type eventReferenceCacheQueries struct {
	eventReferenceQueries
	bases  atomic.Int64
	pages  atomic.Int64
	armed  atomic.Bool
	revoke func()
}

func (queries *eventReferenceCacheQueries) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = queries.eventReferenceQueries.TraceQueryStart(ctx, conn, data)
	if strings.HasPrefix(data.SQL, "select i.last_seq, i.created_at,") {
		queries.bases.Add(1)
	}
	if strings.HasPrefix(data.SQL, core.EventColumnsForTest) {
		queries.pages.Add(1)
	}
	if data.SQL == core.ReadableItemsStatementForTest && queries.armed.CompareAndSwap(true, false) {
		queries.revoke()
	}
	return ctx
}

func appendReferenceCacheEvent(t *testing.T, rig *testserver.PrivateProjectRig, issue string, references []model.ChangedReference) model.Event {
	t.Helper()
	tx, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	event, err := rig.Deps.Events.Append(t.Context(), tx, core.IssueOwnerForTest(issue).Event("message.created", model.BrowserActor("alice"), map[string]any{
		"body": "Visible reference event", "references_changed": references,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return event
}

func requireReferenceEvent(t *testing.T, response *httptest.ResponseRecorder, event model.Event, askID, artifactID, blockID string, askVisible, fileVisible bool) {
	t.Helper()
	apitest.RequireTaken(t, "read current event references", response, http.StatusOK)
	type item struct {
		ID      int64 `json:"id"`
		Payload struct {
			Body       string                   `json:"body"`
			References []model.ChangedReference `json:"references_changed"`
		} `json:"payload"`
	}
	var rows []item
	if strings.HasPrefix(strings.TrimSpace(response.Body.String()), "[") {
		rows = apitest.DecodeBody[[]item](t, response)
	} else {
		rows = apitest.DecodeBody[struct {
			Items []item `json:"items"`
		}](t, response).Items
	}
	for _, row := range rows {
		if row.ID != event.ID {
			continue
		}
		if row.Payload.Body != "Visible reference event" {
			t.Fatalf("reference projection changed visible text: %s", response.Body)
		}
		for _, reference := range []struct {
			kind    string
			id      string
			visible bool
		}{{"ask", askID, askVisible}, {"artifact", artifactID, fileVisible}, {"block", blockID, fileVisible}} {
			if reference.id != "" && apitest.NamesReference(row.Payload.References, reference.kind, reference.id) != reference.visible {
				t.Fatalf("%s %s visible=%t: %s", reference.kind, reference.id, reference.visible, response.Body)
			}
		}
		return
	}
	t.Fatalf("reference event %d missing: %s", event.ID, response.Body)
}

func writeConversationFileFrom(t *testing.T, rig *testserver.PrivateProjectRig, artifact, project string) {
	t.Helper()
	actor := model.Actor{Kind: "user", ID: "bob"}
	if project != "" {
		actor.Project = &project
	}
	by, err := json.Marshal(actor)
	if err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, rig.Database, "replace the conversation file's current writer", `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		select $1::uuid, max(number) + 1, convert_to('Replacement file bytes', 'UTF8'), 'text/plain', 22::bigint, repeat('0', 64),
			jsonb_build_array($2::jsonb) from artifact_versions where artifact_id = $1::uuid`, artifact, by)
}

func TestIssueEventReferenceRevocationAfterThePageRead(t *testing.T) {
	t.Parallel()
	queries := &eventReferenceCacheQueries{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: queries, Files: filestest.NewMemory()})
	issue := rig.Issue(t, apitest.BrokerTestProject, "Late reference revocation", nil)
	file := uploadConversationFile(t, rig, "bob", "late-reference.txt", "A file whose next version is private.").Artifact.ID
	event := appendReferenceCacheEvent(t, rig, issue, []model.ChangedReference{{Kind: "artifact", ID: file, Project: new("")}})
	sequence := apitest.IssueLastSeq(t, rig.Database, issue)
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	queries.revoke = func() { writeConversationFileFrom(t, rig, file, apitest.PrivateTestProject) }
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			path := "/api/" + version + "/issues/" + issue + "/events"
			writeConversationFileFrom(t, rig, file, "")
			warm := testserver.ListRead(t, rig.Handler, path, apitest.ListReadOptions{Login: "bob"})
			requireReferenceEvent(t, warm, event, "", file, "", false, true)
			tag := apitest.ListETagOf(t, warm, "visible late-revoke page")
			queries.take()
			queries.armed.Store(true)
			response := testserver.ListRead(t, rig.Handler, path, apitest.ListReadOptions{Login: "bob", Etag: tag})
			requireReferenceEvent(t, response, event, "", file, "", false, false)
			if queries.armed.Load() || queries.take() != 1 {
				t.Fatal("late revocation must run before the page's single current-reference lookup")
			}
			if got := apitest.IssueLastSeq(t, rig.Database, issue); got != sequence {
				t.Fatalf("late revocation of the file changed parent last_seq from %d to %d", sequence, got)
			}
		})
	}
}

func uploadConversationFile(t *testing.T, rig *testserver.PrivateProjectRig, login, name, content string) core.ArtifactUploadResponse {
	t.Helper()
	response := apitest.MultipartRequest(t, rig.Handler, "/api/v1/agents/"+apitest.AgentSession+"/artifacts",
		map[string]string{"name": name}, name, "text/plain", []byte(content), login)
	apitest.RequireTaken(t, "upload "+name+" as "+login, response, http.StatusCreated)
	return apitest.DecodeBody[core.ArtifactUploadResponse](t, response)
}
