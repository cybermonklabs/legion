package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type dynamicScopeFixture struct {
	server                                   conditionalQuestionMapServer
	issue, document, root, quoted, untouched string
}

const dynamicScopeSession = "session-scope-evidence"

const dynamicScopeOwner = "scope-owner@example.com"

func newDynamicScopeFixture(t *testing.T) dynamicScopeFixture {
	t.Helper()
	srv := newConditionalQuestionMapServer(t, testServerOptions{buildCommit: "dynamic-scope-evidence"})
	issue := qmCreateIssue(t, srv.handler, srv.database, "DYN", "Session scope evidence", "# Spec\n\nA readable lower-priority document.\n")
	seedExec(t, srv.database, "the other session's owner", `
		insert into people (email, member_kind) values ('bob', 'full'), ($1, 'full')
		on conflict (email) do update set member_kind = excluded.member_kind
	`, dynamicScopeOwner)
	seedExec(t, srv.database, "the private project and its group", `
		insert into projects (key, name, default_assignee, owner, visibility)
		values ('DYNHIDDEN', 'A private project the reader never sees', 'alice', 'alice', 'private');
		insert into access_groups (name, owner) values ('scope-evidence-group', 'alice');
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ('DYNHIDDEN', 'group', 'scope-evidence-group', '{"kind":"user","id":"alice"}');
		insert into session_projects_filled select now() where not exists (select from session_projects_filled);
		delete from route_roster
	`)
	seedExec(t, srv.database, "the session's project", `
		insert into session_projects (session_id, project_key) values ($1, 'DYN')
	`, dynamicScopeSession)
	seedExec(t, srv.database, "the session's tie", `
		insert into session_owners (session_id, login) values ($1, $2)
	`, dynamicScopeSession, dynamicScopeOwner)
	var document string
	if err := srv.database.Pool.QueryRow(context.Background(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'session-notes-md', 'session-notes.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text`, dynamicScopeSession).Scan(&document); err != nil {
		t.Fatalf("store the selected session document: %v", err)
	}
	qmInsertVersion(t, srv.database, document, "# Session notes\n\nThe session passage.\n")
	root := createThreadComment(t, srv.handler, issue.Key, map[string]any{"body": "Alpha.\n\nBeta."}, "alice").ID
	quoted := createThreadComment(t, srv.handler, issue.Key, map[string]any{
		"body": "On beta.", "reply_to": root, "reply_to_block": "b2",
	}, "alice").ID
	untouched := createThreadComment(t, srv.handler, issue.Key, map[string]any{"body": "An unrelated project-only row."}, "alice").ID
	seedExec(t, srv.database, "the stored selected operand", `
		update comments set anchor = jsonb_build_object('artifact_id', $2::text, 'quote', 'The session passage.') where id = $1::uuid
	`, root, document)
	awaitBackgroundWrites(t, srv.served)
	return dynamicScopeFixture{server: srv, issue: issue.Key, document: document, root: root, quoted: quoted, untouched: untouched}
}

func (f dynamicScopeFixture) targets() []scopeDependencyRoute {
	return []scopeDependencyRoute{
		{route: "/api/v1/issues/{key}/comments", texts: scopedArrayOfComments,
			target: func(*scopeDependencyFixture) string { return "/api/v1/issues/" + f.issue + "/comments" }},
		{route: "/api/v2/issues/{key}/comments", texts: scopedItemsOfComments,
			target: func(*scopeDependencyFixture) string { return "/api/v2/issues/" + f.issue + "/comments?limit=200" }},
		{route: "/api/v1/issues/{key}/events", texts: scopedArrayOfEvents, events: true,
			target: func(*scopeDependencyFixture) string { return "/api/v1/issues/" + f.issue + "/events" }},
		{route: "/api/v2/issues/{key}/events", texts: scopedItemsOfEvents, events: true,
			target: func(*scopeDependencyFixture) string { return "/api/v2/issues/" + f.issue + "/events?limit=200" }},
	}
}

func (f dynamicScopeFixture) warmLists(t *testing.T, want string) map[string]string {
	t.Helper()
	tags := map[string]string{}
	for _, route := range f.targets() {
		target := route.target(nil)
		response, _ := f.server.pollPath(t, "bob", target)
		if response.Code != http.StatusOK || response.Header().Get("ETag") == "" {
			t.Fatalf("warm %s: status=%d tag=%q body=%s", target, response.Code, response.Header().Get("ETag"), response.Body.String())
		}
		requireScopeDependencyText(t, route, response.Body.Bytes(), scopeDependency{}, "comment", f.root, want, target)
		tags[target] = response.Header().Get("ETag")
		again, _ := f.server.pollPath(t, "bob", target, tags[target])
		if again.Code != http.StatusNotModified {
			t.Fatalf("unchanged %s: status=%d body=%s, want 304", target, again.Code, again.Body.String())
		}
	}
	return tags
}

func (f dynamicScopeFixture) warm(t *testing.T, want string) map[string]string {
	t.Helper()
	tags := f.warmLists(t, want)
	if want != "" {
		tag, answer := requireFreshTag(t, f.server, "bob", "comment", f.root, "the session source map")
		if answer.Document != want {
			t.Fatalf("the source map names %q, want %q", answer.Document, want)
		}
		tags["map"] = tag
		require304(t, f.server, "bob", "comment", f.root, tag, "the unchanged session source map")
	} else {
		response, _ := f.server.poll(t, "bob", "comment", f.root)
		if response.Code != http.StatusNotFound {
			t.Fatalf("warm denied source map: status=%d body=%s, want 404", response.Code, response.Body.String())
		}
	}
	return tags
}

func (f dynamicScopeFixture) requireChanged(t *testing.T, tags map[string]string, want string) {
	t.Helper()
	for _, route := range f.targets() {
		target := route.target(nil)
		response, _ := f.server.pollPath(t, "bob", target, tags[target])
		if response.Code != http.StatusOK {
			t.Fatalf("changed %s: status=%d body=%s, want 200", target, response.Code, response.Body.String())
		}
		requireScopeDependencyText(t, route, response.Body.Bytes(), scopeDependency{}, "comment", f.root, want, target)
		if route.route == "/api/v1/issues/{key}/comments" {
			if got := replyBlockDocumentOf(t, response.Body.Bytes(), f.quoted, target); got != scopedWanted(want) {
				t.Errorf("%s: the quoted holder names %s, want %s", target, got, scopedWanted(want))
			}
		}
		keptLists, keptAnswers := f.server.served.commentLists, f.server.served.listAnswers
		f.server.served.commentLists = newCommentListCache(commentListCacheBytes)
		f.server.served.listAnswers = newListAnswerCache(listAnswerCacheBytes)
		fresh, _ := f.server.pollPath(t, "bob", target)
		f.server.served.commentLists, f.server.served.listAnswers = keptLists, keptAnswers
		if fresh.Code != response.Code || !bytes.Equal(fresh.Body.Bytes(), response.Body.Bytes()) {
			t.Errorf("%s: kept answer %d %s differs from complete answer %d %s", target, response.Code, response.Body.String(), fresh.Code, fresh.Body.String())
		}
	}
	response, _ := f.server.poll(t, "bob", "comment", f.root, tags["map"])
	if want == "" {
		if response.Code != http.StatusNotFound {
			t.Fatalf("denied source map: status=%d body=%s, want 404", response.Code, response.Body.String())
		}
	} else {
		if response.Code != http.StatusOK || decodeBody[questionMapAnswer](t, response).Document != want || response.Header().Get("ETag") == "" {
			t.Fatalf("restored source map: status=%d tag=%q body=%s, want the selected document %s and a tag",
				response.Code, response.Header().Get("ETag"), response.Body.String(), want)
		}
		require304(t, f.server, "bob", "comment", f.root, response.Header().Get("ETag"), "the restored source map")
	}
}

func (f dynamicScopeFixture) row(t *testing.T, id string) *commentListRow {
	t.Helper()
	cache := f.server.served.commentLists
	cache.mu.Lock()
	defer cache.mu.Unlock()
	for key, element := range cache.items {
		if key.owner != f.issue || key.trees {
			continue
		}
		for _, row := range element.Value.(*commentListEntry).list.rows {
			if row.id == id {
				return row
			}
		}
	}
	t.Fatalf("the kept list holds no row for %s", id)
	return nil
}

func TestASessionOwnersGroupChangeRefreshesOnlyItsDependentScopes(t *testing.T) {
	t.Parallel()
	f := newDynamicScopeFixture(t)
	before := recordedReader(t, f.server.database.Pool, privateNodeReader())
	tags := f.warm(t, f.document)
	untouched := f.row(t, f.untouched)
	seedExec(t, f.server.database, "the session owner's group grant", `
		insert into access_group_members (group_name, person) values ('scope-evidence-group', $1)
	`, dynamicScopeOwner)
	after := recordedReader(t, f.server.database.Pool, privateNodeReader())
	if !bytes.Equal(access.VisibilityArgument(*before.Viewer), access.VisibilityArgument(*after.Viewer)) {
		t.Fatal("the reader's viewer changed, so the unchanged-viewer dependency is not exercised")
	}
	f.requireChanged(t, tags, "")
	if f.row(t, f.untouched) != untouched {
		t.Error("a group change of another session's owner rebuilt an unrelated project-only row")
	}
	for name, who := range map[string]model.Actor{
		"the session itself": {Kind: "session", ID: dynamicScopeSession, Viewer: &model.Viewer{Session: dynamicScopeSession, Open: true, AnyPrivate: true, Sees: []string{"DYN"}}},
		"the server":         model.ServerReader,
	} {
		scope, err := refs.ScopeOf(context.Background(), f.server.database.Pool, who, "comment", f.root)
		if err != nil || scope.Document != f.document {
			t.Errorf("%s: scope=%q error=%v, want the selected document", name, scope.Document, err)
		}
	}
	denied := f.warm(t, "")
	seedExec(t, f.server.database, "the direct group revocation", `
		delete from access_group_members where group_name = 'scope-evidence-group' and person = $1
	`, dynamicScopeOwner)
	f.requireChanged(t, denied, f.document)
}

func TestARosterExpiryRefreshesKeptScopesWithoutASourceWrite(t *testing.T) {
	t.Parallel()
	f := newDynamicScopeFixture(t)
	seedExec(t, f.server.database, "the wider session owner's group", `
		insert into access_group_members (group_name, person) values ('scope-evidence-group', $1)
	`, dynamicScopeOwner)
	seedExec(t, f.server.database, "a fresh roster limiting a wider session", `
		insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, jsonb_build_array(jsonb_build_object('session_id', $1::text, 'projects', jsonb_build_array('DYN'))), now(), now() + interval '1 hour')
	`, dynamicScopeSession)
	tags := f.warm(t, f.document)
	untouched := f.row(t, f.untouched)
	for _, route := range f.targets() {
		target := route.target(nil)
		response, _ := f.server.pollPath(t, "bob", target, tags[target])
		if response.Code != http.StatusNotModified {
			t.Fatalf("unchanged live roster on %s: status=%d body=%s, want 304", target, response.Code, response.Body.String())
		}
	}
	var deadline time.Time
	if err := f.server.database.Pool.QueryRow(context.Background(), `
		update route_roster set expires_at = now() + interval '100 milliseconds' returning expires_at`).Scan(&deadline); err != nil {
		t.Fatalf("set the unchanged roster's deadline: %v", err)
	}
	awaitDatabasePast(t, f.server.database, deadline)
	f.requireChanged(t, tags, "")
	if f.row(t, f.untouched) != untouched {
		t.Error("a roster expiry rebuilt an unrelated project-only row")
	}
	denied := f.warm(t, "")
	seedExec(t, f.server.database, "renewal of the same roster", `update route_roster set expires_at=now()+interval '1 hour'`)
	f.requireChanged(t, denied, f.document)
}

func TestAMissingSelectedSessionDocumentNeverUsesTheReadableSpec(t *testing.T) {
	t.Parallel()
	f := newDynamicScopeFixture(t)
	tags := f.warm(t, f.document)
	seedExec(t, f.server.database, "removal of the selected document's blocks", `delete from document_blocks where artifact_id = $1::uuid`, f.document)
	seedExec(t, f.server.database, "removal of the selected document's versions", `delete from artifact_versions where artifact_id = $1::uuid`, f.document)
	seedExec(t, f.server.database, "removal of the selected document", `delete from artifacts where id = $1::uuid`, f.document)
	f.requireChanged(t, tags, "")
	response, _ := f.server.poll(t, "bob", "comment", f.root)
	if response.Code != http.StatusNotFound {
		t.Fatalf("missing selected document: status=%d body=%s, want 404 instead of the readable spec", response.Code, response.Body.String())
	}
	seedExec(t, f.server.database, "reinsertion of the selected identity", `
		insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1::uuid, $2, 'session-notes-md', 'session-notes.md', 'doc', '{"kind":"user","id":"alice"}')
	`, f.document, dynamicScopeSession)
	qmInsertVersion(t, f.server.database, f.document, "# Session notes\n\nThe session passage.\n")
	if tag, answer := requireFreshTag(t, f.server, "bob", "comment", f.root, "the reinserted selected document"); tag == "" || answer.Document != f.document {
		t.Fatalf("reinserted selected document: tag=%q document=%q", tag, answer.Document)
	}
}

func TestADirectAndReplicaAccessWriterRefreshesActualConditionalAnswers(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"origin", "replica"} {
		t.Run(role, func(t *testing.T) {
			f := newDynamicScopeFixture(t)
			tags := f.warm(t, f.document)
			ctx := context.Background()
			tx, err := f.server.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `select set_config('session_replication_role',$1,true)`, role); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `insert into access_group_members(group_name,person) values('scope-evidence-group',$1)`, dynamicScopeOwner); err != nil {
				t.Fatal(err)
			}
			var retained string
			if err := tx.QueryRow(ctx, `show session_replication_role`).Scan(&retained); err != nil {
				t.Fatal(err)
			}
			if retained != role {
				t.Fatalf("access writer changed replication role to %q, want %q", retained, role)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			f.requireChanged(t, tags, "")
		})
	}
}

func TestANonObjectRosterProjectionPreservesDirectAndReplicaWriters(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"origin", "replica"} {
		t.Run(mode, func(t *testing.T) {
			for _, projects := range []string{`null`, `[]`, `"unknown"`, `42`, `true`} {
				t.Run(projects, func(t *testing.T) {
					f := newDynamicScopeFixture(t)
					scopeGrant(t, f)
					seedExec(t, f.server.database, "a live narrow roster for a wider session", `
						insert into route_roster(answered,sessions,sent_at,expires_at)
						values(true,jsonb_build_array(jsonb_build_object('session_id',$1::text,
							'projects',jsonb_build_array('DYN'))),now(),now()+interval '1 hour')`, dynamicScopeSession)
					drainScopeCache(t, f.server.database)
					var original []byte
					if err := f.server.database.Pool.QueryRow(t.Context(), `
						select projects from route_roster_session_projects where id=true`).Scan(&original); err != nil {
						t.Fatal(err)
					}
					write := func(value string) {
						t.Helper()
						tx, err := f.server.database.Pool.Begin(t.Context())
						if err != nil {
							t.Fatal(err)
						}
						defer func() { _ = tx.Rollback(t.Context()) }()
						if _, err := tx.Exec(t.Context(), `select set_config('session_replication_role',$1,true)`, mode); err != nil {
							t.Fatal(err)
						}
						if _, err := tx.Exec(t.Context(), `
							update route_roster_session_projects set projects=$1::jsonb where id=true`, value); err != nil {
							t.Fatalf("a %s writer's schema-permitted projects value %s was rejected: %v", mode, value, err)
						}
						var retained string
						if err := tx.QueryRow(t.Context(), `show session_replication_role`).Scan(&retained); err != nil {
							t.Fatal(err)
						}
						if retained != mode {
							t.Fatalf("roster writer changed replication role: got %q, want %q", retained, mode)
						}
						if err := tx.Commit(t.Context()); err != nil {
							t.Fatal(err)
						}
					}
					readable := f.warm(t, f.document)
					write(projects)
					f.requireChanged(t, readable, "")
					denied := f.warm(t, "")
					write(string(original))
					f.requireChanged(t, denied, f.document)
					drainScopeCache(t, f.server.database)
					f.warm(t, f.document)
				})
			}
		})
	}
}

func TestAMissingRequiredCommentNeverUsesItsReadableDescendantsSpec(t *testing.T) {
	t.Parallel()
	f := newDynamicScopeFixture(t)
	seedExec(t, f.server.database, "an unfenced stored parent pointer", `update comments set replies_to_block=null where id=$1::uuid`, f.quoted)
	tags := f.warm(t, f.document)
	ctx := context.Background()
	removed, err := f.server.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = removed.Rollback(ctx) }()
	if _, err := removed.Exec(ctx, `set local session_replication_role=replica`); err != nil {
		t.Fatal(err)
	}
	if _, err := removed.Exec(ctx, `delete from comments where id=$1::uuid`, f.root); err != nil {
		t.Fatal(err)
	}
	if err := removed.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	target := "/api/v1/issues/" + f.issue + "/comments"
	response, _ := f.server.pollPath(t, "bob", target, tags[target])
	if response.Code != http.StatusOK {
		t.Fatalf("missing ancestor: %d %s", response.Code, response.Body.String())
	}
	requireScopeDependencyText(t, scopeDependencyRoute{texts: scopedArrayOfComments}, response.Body.Bytes(), scopeDependency{}, "comment", f.quoted, "", target)
	seedExec(t, f.server.database, "reinsertion of the ancestor identity", `insert into comments(id,issue_key,author,body,anchor)
		values($1::uuid,$2,'{"kind":"user","id":"alice"}','Alpha. Beta.',jsonb_build_object('artifact_id',$3::text))`, f.root, f.issue, f.document)
	restored, _ := f.server.pollPath(t, "bob", target, response.Header().Get("ETag"))
	if restored.Code != http.StatusOK {
		t.Fatalf("restored ancestor: %d %s", restored.Code, restored.Body.String())
	}
	requireScopeDependencyText(t, scopeDependencyRoute{texts: scopedArrayOfComments}, restored.Body.Bytes(), scopeDependency{}, "comment", f.quoted, f.document, target)
}

func TestEqualProjectSightDoesNotShareAnAuthorsReservedScope(t *testing.T) {
	t.Parallel()
	f := newDynamicScopeFixture(t)
	target := "/api/v1/issues/" + f.issue + "/comments"
	seedExec(t, f.server.database, "equal project sight for both authors", `
		insert into project_access(project_key,principal_kind,principal,added_by)
		values('DYNHIDDEN','person','bob','{"kind":"user","id":"alice"}')`)
	setScopedNodeVisibility(t, f.server.database, "comment", f.root, privateNodeAuthor(), "author")
	shared := model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"DYN", "DYNHIDDEN"}}
	read := func(login, tag string) *httptest.ResponseRecorder {
		req := newDispatchRequest(t, http.MethodGet, target, nil, login)
		actor, human, err := f.server.served.optionalActor(req)
		if err != nil || !human {
			t.Fatalf("resolve the actual author %s: human=%t error=%v", login, human, err)
		}
		ctx := context.WithValue(req.Context(), resolvedCallerKey{}, resolvedCaller{actor: actor, human: human})
		ctx = withReadViewer(ctx, &lazyViewer{caller: actor, viewer: shared, held: true})
		viewer, _ := viewerFrom(ctx)
		if !bytes.Equal(access.VisibilityArgument(viewer), access.VisibilityArgument(shared)) {
			t.Fatal("the author-key case does not bind equal full viewers")
		}
		req = req.WithContext(ctx)
		req.SetPathValue("key", f.issue)
		req.Header.Set("If-None-Match", tag)
		response := httptest.NewRecorder()
		f.server.served.listComments(response, req)
		return response
	}
	first := read("alice", "")
	tag := listETagOf(t, first, "the first author's readable reserved scope")
	requireScopeDependencyText(t, scopeDependencyRoute{texts: scopedArrayOfComments}, first.Body.Bytes(), scopeDependency{}, "comment", f.root, f.document, target)
	second := read("bob", tag)
	if second.Code != http.StatusOK {
		t.Fatalf("different author with the first tag: %d %s", second.Code, second.Body.String())
	}
	requireScopeDependencyText(t, scopeDependencyRoute{texts: scopedArrayOfComments}, second.Body.Bytes(), scopeDependency{}, "comment", f.root, "", target)
}

func TestAQuestionMapRechecksEveryPendingAccessTable(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"access_group_members", "issues", "people", "session_projects_filled"} {
		t.Run(table, func(t *testing.T) {
			f := newDynamicScopeFixture(t)
			if table == "people" {
				scopeGrant(t, f)
				seedExec(t, f.server.database, "the tied group member starts restricted", `update people set member_kind='restricted' where email=$1`, dynamicScopeOwner)
				drainScopeCache(t, f.server.database)
			}
			tag, answer := requireFreshTag(t, f.server, "bob", "comment", f.root, "before the pending "+table+" write")
			if answer.Document != f.document {
				t.Fatalf("initial map document=%q, want %q", answer.Document, f.document)
			}
			require304(t, f.server, "bob", "comment", f.root, tag, "the warmed map")
			switch table {
			case "access_group_members":
				scopeGrant(t, f)
			case "issues":
				seedExec(t, f.server.database, "the source issue moves out of sight", `update issues set project_key='DYNHIDDEN' where key=$1`, f.issue)
			case "people":
				seedExec(t, f.server.database, "the tied group member becomes full", `update people set member_kind='full' where email=$1`, dynamicScopeOwner)
			case "session_projects_filled":
				seedExec(t, f.server.database, "the session fill marker is removed", `delete from session_projects_filled`)
			}
			denied, _ := f.server.poll(t, "bob", "comment", f.root, tag)
			if denied.Code != http.StatusNotFound {
				t.Fatalf("%s write: status=%d body=%s, want404, never a stale304", table, denied.Code, denied.Body.String())
			}
			switch table {
			case "access_group_members":
				seedExec(t, f.server.database, "the tied person's group grant is removed", `delete from access_group_members where group_name='scope-evidence-group' and person=$1`, dynamicScopeOwner)
			case "issues":
				seedExec(t, f.server.database, "the source issue returns to its readable project", `update issues set project_key='DYN' where key=$1`, f.issue)
			case "people":
				seedExec(t, f.server.database, "the tied group member returns to restricted", `update people set member_kind='restricted' where email=$1`, dynamicScopeOwner)
			case "session_projects_filled":
				seedExec(t, f.server.database, "the session fill marker is restored", `insert into session_projects_filled default values`)
			}
			restored, _ := f.server.poll(t, "bob", "comment", f.root)
			if restored.Code != http.StatusOK || decodeBody[questionMapAnswer](t, restored).Document != f.document || restored.Header().Get("ETag") == "" {
				t.Fatalf("%s restoration: status=%d tag=%q body=%s, want the selected document and a tag", table, restored.Code, restored.Header().Get("ETag"), restored.Body.String())
			}
			require304(t, f.server, "bob", "comment", f.root, restored.Header().Get("ETag"), "the restored "+table+" map")
		})
	}
}

func TestAQuestionMapRestorationRechecksItsPendingScope(t *testing.T) {
	t.Parallel()
	f := newDynamicScopeFixture(t)
	scopeGrant(t, f)
	denied, _ := f.server.poll(t, "bob", "comment", f.root)
	if denied.Code != http.StatusNotFound {
		t.Fatalf("the pending group grant did not deny the map: %d %s", denied.Code, denied.Body.String())
	}
	seedExec(t, f.server.database, "the live listener temporarily restores the selected session", `
		insert into route_roster(answered,sessions,sent_at,expires_at)
		values(true,jsonb_build_array(jsonb_build_object('session_id',$1::text,'projects',jsonb_build_array('DYN'))),now(),now()+interval '1 hour')`, dynamicScopeSession)
	tag, answer := requireFreshTag(t, f.server, "bob", "comment", f.root, "the provisionally restored map")
	if answer.Document != f.document {
		t.Fatalf("provisional map document=%q, want %q", answer.Document, f.document)
	}
	require304(t, f.server, "bob", "comment", f.root, tag, "the unchanged provisional map")
	seedExec(t, f.server.database, "the listener restoration expires without draining the group fact", `update route_roster set expires_at=now()-interval '1 second'`)
	denied, _ = f.server.poll(t, "bob", "comment", f.root, tag)
	if denied.Code != http.StatusNotFound {
		t.Fatalf("expired restoration: status=%d body=%s, want404, never the provisional map's stale304", denied.Code, denied.Body.String())
	}
	seedExec(t, f.server.database, "the listener renews the same semantic session mapping", `update route_roster set expires_at=now()+interval '1 hour'`)
	restored, _ := f.server.poll(t, "bob", "comment", f.root)
	if restored.Code != http.StatusOK || decodeBody[questionMapAnswer](t, restored).Document != f.document || restored.Header().Get("ETag") == "" {
		t.Fatalf("renewed restoration: status=%d tag=%q body=%s", restored.Code, restored.Header().Get("ETag"), restored.Body.String())
	}
	require304(t, f.server, "bob", "comment", f.root, restored.Header().Get("ETag"), "the renewed restoration")
}
