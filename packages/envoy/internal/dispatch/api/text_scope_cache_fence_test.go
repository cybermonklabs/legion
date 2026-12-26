package api

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func scopeGrant(t *testing.T, f dynamicScopeFixture) {
	t.Helper()
	seedExec(t, f.server.database, "the other session owner's group grant", `
		insert into access_group_members(group_name,person) values('scope-evidence-group',$1)`, dynamicScopeOwner)
}

func scopeRows(t *testing.T, f dynamicScopeFixture, total int) []string {
	t.Helper()
	rows, err := f.server.database.Pool.Query(t.Context(), `
		insert into comments(issue_key,author,body,anchor)
		select $1,'{"kind":"user","id":"alice"}','A dependent row '||n,
			jsonb_build_object('artifact_id',$2::text) from generate_series(1,$3) n returning id::text`, f.issue, f.document, total)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func requirePendingScope(t *testing.T, f dynamicScopeFixture, target, id, want, tag string) string {
	t.Helper()
	answer, _ := f.server.pollPath(t, "bob", target, tag)
	if answer.Code != http.StatusOK {
		t.Fatalf("pending source read %s: status=%d body=%s", target, answer.Code, answer.Body.String())
	}
	route := scopeDependencyRoute{texts: scopedArrayOfComments}
	requireScopeDependencyText(t, route, answer.Body.Bytes(), scopeDependency{}, "comment", id, want, target)
	keptLists, keptAnswers := f.server.served.commentLists, f.server.served.listAnswers
	f.server.served.commentLists = newCommentListCache(commentListCacheBytes)
	f.server.served.listAnswers = newListAnswerCache(listAnswerCacheBytes)
	fresh, _ := f.server.pollPath(t, "bob", target)
	f.server.served.commentLists, f.server.served.listAnswers = keptLists, keptAnswers
	if fresh.Code != answer.Code || !bytes.Equal(fresh.Body.Bytes(), answer.Body.Bytes()) {
		t.Fatalf("pending kept response differs from a complete response: kept=%d %s fresh=%d %s",
			answer.Code, answer.Body.String(), fresh.Code, fresh.Body.String())
	}
	return listETagOf(t, answer, "the pending source's current answer")
}

func TestAPausedScopeWorkerDoesNotReuseAProvisionalAnswer(t *testing.T) {
	t.Parallel()
	f := newDynamicScopeFixture(t)
	tags := f.warm(t, f.document)
	scopeGrant(t, f)
	f.requireChanged(t, tags, "")
	denied := f.warm(t, "")
	seedExec(t, f.server.database, "the same unresolved fact's later revocation", `
		delete from access_group_members where group_name='scope-evidence-group' and person=$1`, dynamicScopeOwner)
	f.requireChanged(t, denied, f.document)
	drainScopeCache(t, f.server.database)
	f.warm(t, f.document)
}

func TestAWorkerRetiresOnlyItsSnapshotFactsDuringNewRegistration(t *testing.T) {
	t.Parallel()
	f := newDynamicScopeFixture(t)
	other := qmCreateIssue(t, f.server.handler, f.server.database, "DYN", "A concurrent registration", "# Spec\n")
	drainScopeCache(t, f.server.database)
	ctx := t.Context()
	held, err := f.server.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback(ctx) }()
	var registered string
	if err := held.QueryRow(ctx, `insert into comments(issue_key,author,body,anchor)
		values($1,'{"kind":"user","id":"alice"}','A held registration',jsonb_build_object('artifact_id',$2::text)) returning id::text`,
		other.Key, f.document).Scan(&registered); err != nil {
		t.Fatal(err)
	}
	// A separate issue's deferred watermark can commit while this registration remains open.
	sibling := createThreadComment(t, f.server.handler, f.issue, map[string]any{"body": "A committed sibling."}, "alice")
	target := "/api/v1/issues/" + f.issue + "/comments"
	seedExec(t, f.server.database, "the sibling's selected session target", `update comments set anchor=jsonb_build_object('artifact_id',$2::text) where id=$1::uuid`, sibling.ID, f.document)
	requirePendingScope(t, f, target, sibling.ID, f.document, "")
	drainScopeCache(t, f.server.database)
	scopeGrant(t, f)
	worker := refs.ScopeCache{Pool: f.server.database.Pool, BeforeCommit: func() {
		if err := held.Commit(ctx); err != nil {
			t.Fatalf("commit registration beside worker: %v", err)
		}
	}}
	if worked, err := worker.Pass(ctx); err != nil || !worked {
		t.Fatalf("worker overlap: worked=%t error=%v", worked, err)
	}
	var pending bool
	if err := f.server.database.Pool.QueryRow(ctx, `select exists(select from scope_cache_pending where kind='comment' and key=$1)`, registered).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if !pending {
		t.Fatal("the worker deleted a registration outside its snapshot")
	}
	requirePendingScope(t, f, "/api/v1/issues/"+other.Key+"/comments", registered, "", "")
	drainScopeCache(t, f.server.database)
	requirePendingScope(t, f, "/api/v1/issues/"+other.Key+"/comments", registered, "", "")
}

func TestAPartialScopeFanoutKeepsItsRootPending(t *testing.T) {
	t.Parallel()
	f := newDynamicScopeFixture(t)
	ids := scopeRows(t, f, 140)
	drainScopeCache(t, f.server.database)
	tags := f.warm(t, f.document)
	scopeGrant(t, f)
	worker := refs.ScopeCache{Pool: f.server.database.Pool}
	if worked, err := worker.Pass(t.Context()); err != nil || !worked {
		t.Fatalf("first fanout page: worked=%t error=%v", worked, err)
	}
	var rootPending bool
	if err := f.server.database.Pool.QueryRow(t.Context(), `select exists(select from scope_cache_pending where kind='person' and key=$1 and after_kind is not null)`, dynamicScopeOwner).Scan(&rootPending); err != nil {
		t.Fatal(err)
	}
	if !rootPending {
		t.Fatal("a partial fanout retired its root before the next keyset page")
	}
	target := "/api/v1/issues/" + f.issue + "/comments"
	if len(ids) != 140 {
		t.Fatalf("partial-fanout fixture holds %d added rows, want 140", len(ids))
	}
	response, _ := f.server.pollPath(t, "bob", target, tags[target])
	if response.Code != http.StatusOK {
		t.Fatalf("partial fanout response: %d %s", response.Code, response.Body.String())
	}
	for _, id := range ids {
		requireScopeDependencyText(t, scopeDependencyRoute{texts: scopedArrayOfComments},
			response.Body.Bytes(), scopeDependency{}, "comment", id, "", target)
	}
	f.requireChanged(t, tags, "")
	drainScopeCache(t, f.server.database)
	f.warm(t, "")
}

func TestAnUnfinishedIntermediaryMoveGuardsOldAndNewOwnerPaths(t *testing.T) {
	t.Parallel()
	f := newDynamicScopeFixture(t)
	other := qmCreateIssue(t, f.server.handler, f.server.database, "DYN", "The moved ask owner", "# Spec\n")
	var ask string
	if err := f.server.database.Pool.QueryRow(t.Context(), `insert into asks(issue_key,author,question,block_artifact_id,block_id)
		values($1,'{"kind":"user","id":"alice"}','A required ask',$2::uuid,'q1') returning id::text`, f.issue, f.document).Scan(&ask); err != nil {
		t.Fatal(err)
	}
	seedExec(t, f.server.database, "a required ask instead of a local anchor", `update comments set anchor=null,ask_id=$2::uuid where id=$1::uuid`, f.root, ask)
	drainScopeCache(t, f.server.database)
	tags := f.warm(t, f.document)
	second := scopeSessionDocument(t, f, "second-session", "second-document")
	seedExec(t, f.server.database, "the intermediary's owner and selected target move", `update asks set issue_key=$2,block_artifact_id=$3::uuid where id=$1::uuid`, ask, other.Key, second)
	beforeAccess := f.warmLists(t, second)
	beforeAccess["map"] = tags["map"]
	moved, _ := f.server.poll(t, "bob", "comment", f.root, tags["map"])
	if moved.Code != http.StatusOK || moved.Header().Get("ETag") != "" || decodeBody[questionMapAnswer](t, moved).Document != second {
		t.Fatalf("cross-owner map: status=%d tag=%q body=%s, want the new document without a tag", moved.Code, moved.Header().Get("ETag"), moved.Body.String())
	}
	seedExec(t, f.server.database, "access on the newly selected session", `insert into session_reached_projects(session_id,project_key) values('second-session','DYNHIDDEN')`)
	f.requireChanged(t, beforeAccess, "")
	var reaches bool
	if err := f.server.database.Pool.QueryRow(t.Context(), `select exists(select from scope_cache_reach r join scope_cache_sources s
		on (s.source_kind,s.source_key,s.publication)=(r.source_kind,r.source_key,r.publication)
		where r.source_kind='comment' and r.source_key=$1 and r.dependency_kind='session' and r.dependency_key='second-session')`, f.root).Scan(&reaches); err != nil {
		t.Fatal(err)
	}
	if reaches {
		t.Fatal("the old projection already reaches the new session; the topology-gap case was not exercised")
	}
	f.requireChanged(t, tags, "")
	drainScopeCache(t, f.server.database)
	f.warm(t, "")
}

func scopeSessionDocument(t *testing.T, f dynamicScopeFixture, session, slug string) string {
	t.Helper()
	seedExec(t, f.server.database, "another session's project", `
		insert into session_projects(session_id,project_key) values($1,'DYN')`, session)
	seedExec(t, f.server.database, "another session's owner", `
		insert into session_owners(session_id,login) values($1,$2)`, session, dynamicScopeOwner)
	var id string
	if err := f.server.database.Pool.QueryRow(t.Context(), `insert into artifacts(session_id,slug,name,kind,created_by)
		values($1,$2,$2,'doc','{"kind":"user","id":"alice"}') returning id::text`, session, slug).Scan(&id); err != nil {
		t.Fatal(err)
	}
	qmInsertVersion(t, f.server.database, id, "# Notes\n\nThe session passage.\n")
	return id
}

func TestASelectedDocumentSessionMoveRefreshesPausedWorkerAnswers(t *testing.T) {
	t.Parallel()
	f := newDynamicScopeFixture(t)
	seedExec(t, f.server.database, "a denied replacement session", `insert into session_projects(session_id,project_key) values('denied-session','DYNHIDDEN')`)
	drainScopeCache(t, f.server.database)
	tags := f.warm(t, f.document)
	seedExec(t, f.server.database, "the selected document's mutable session", `update artifacts set session_id='denied-session' where id=$1::uuid`, f.document)
	f.requireChanged(t, tags, "")
	denied := f.warm(t, "")
	seedExec(t, f.server.database, "the selected document's original session", `update artifacts set session_id=$2 where id=$1::uuid`, f.document, dynamicScopeSession)
	f.requireChanged(t, denied, f.document)
}

func TestAFirstSessionTieGuardsAccessBeforeItsPersonEdgeExists(t *testing.T) {
	t.Parallel()
	f := newDynamicScopeFixture(t)
	seedExec(t, f.server.database, "an untied selected session", `delete from session_owners where session_id=$1`, dynamicScopeSession)
	drainScopeCache(t, f.server.database)
	denied := f.warm(t, "")
	seedExec(t, f.server.database, "the first person-session tie", `insert into session_owners(session_id,login) values($1,$2)`, dynamicScopeSession, dynamicScopeOwner)
	f.requireChanged(t, denied, f.document)
	tags := f.warm(t, f.document)
	scopeGrant(t, f)
	f.requireChanged(t, tags, "")
	drainScopeCache(t, f.server.database)
	f.warm(t, "")
}

func TestALateDeferredPrivateProjectWriteLeavesACommittedSessionFact(t *testing.T) {
	t.Parallel()
	f := newDynamicScopeFixture(t)
	seedExec(t, f.server.database, "a public project listed by the selected session", `
		insert into projects(key,name,owner,default_assignee,visibility) values('LATE','A late private project','alice','alice','public')`)
	seedExec(t, f.server.database, "the selected session's two-project roster", `
		insert into route_roster(answered,sessions,sent_at,expires_at) values(true,
			jsonb_build_array(jsonb_build_object('session_id',$1::text,'projects',jsonb_build_array('DYN','LATE'))),now(),now()+interval '1 hour')`, dynamicScopeSession)
	drainScopeCache(t, f.server.database)
	tags := f.warm(t, f.document)
	tx, err := f.server.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if _, err := tx.Exec(t.Context(), `insert into comments(issue_key,author,body) values($1,'{"kind":"user","id":"alice"}','A watermark taken before the private projection')`, f.issue); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `set constraints all immediate; set constraints all deferred`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `update projects set visibility='private' where key='LATE'`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	var reached, pending bool
	if err := f.server.database.Pool.QueryRow(t.Context(), `select
		exists(select from session_reached_projects where session_id=$1 and project_key='LATE'),
		exists(select from scope_cache_pending where kind='session' and key=$1)`, dynamicScopeSession).Scan(&reached, &pending); err != nil {
		t.Fatal(err)
	}
	if !reached || !pending {
		t.Fatalf("late deferred write: reached=%t pending=%t", reached, pending)
	}
	f.requireChanged(t, tags, "")
}

func TestAReplicaWriterWithNoSetPrivilegeStillAppendsAccessFacts(t *testing.T) {
	t.Parallel()
	f := newDynamicScopeFixture(t)
	tags := f.warm(t, f.document)
	role := "scope_writer_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	ctx := context.Background()
	if _, err := f.server.database.Pool.Exec(ctx, `create role `+role+` nologin nosuperuser nocreaterole`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := f.server.database.Pool.Exec(ctx, `drop owned by `+role+`; drop role `+role); err != nil {
			t.Errorf("remove replica proof role: %v", err)
		}
	}()
	if _, err := f.server.database.Pool.Exec(ctx, `grant usage on schema public to `+role+`;
		grant insert on access_group_members,scope_cache_pending to `+role+`;
		grant usage on sequence scope_cache_pending_id_seq to `+role); err != nil {
		t.Fatal(err)
	}
	tx, err := f.server.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local session_replication_role=replica; set local role `+role); err != nil {
		t.Fatal(err)
	}
	var canSet bool
	if err := tx.QueryRow(ctx, `select has_parameter_privilege(current_user,'session_replication_role','SET')`).Scan(&canSet); err != nil {
		t.Fatal(err)
	}
	if canSet {
		t.Fatal("the effective replica writer can SET session_replication_role; no-SET case was not exercised")
	}
	if _, err := tx.Exec(ctx, `insert into access_group_members(group_name,person) values('scope-evidence-group',$1)`, dynamicScopeOwner); err != nil {
		t.Fatal(err)
	}
	var mode string
	if err := tx.QueryRow(ctx, `show session_replication_role`).Scan(&mode); err != nil || mode != "replica" {
		t.Fatalf("replica write changed its inherited mode: %q %v", mode, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	f.requireChanged(t, tags, "")
}

func TestScopeProjectionResetRecoversWithoutRestart(t *testing.T) {
	t.Parallel()
	for _, change := range []struct{ name, sql string }{
		{"direct rows", `delete from scope_cache_reach where source_kind='comment'`},
		{"truncate", `truncate scope_cache_reach`},
		{"disabled trigger", `alter table access_group_members disable trigger scope_cache_access_group_members`},
		{"rewritten table", `alter table scope_cache_reach set (fillfactor=80); cluster scope_cache_reach using scope_cache_reach_pkey`},
	} {
		t.Run(change.name, func(t *testing.T) {
			f := newDynamicScopeFixture(t)
			tags := f.warm(t, f.document)
			seedExec(t, f.server.database, "a projection continuity loss", change.sql)
			scopeGrant(t, f)
			f.requireChanged(t, tags, "")
			if change.name == "disabled trigger" {
				seedExec(t, f.server.database, "restore the authentic tracking trigger", `alter table access_group_members enable always trigger scope_cache_access_group_members`)
			}
			drainScopeCache(t, f.server.database)
			f.warm(t, "")
		})
	}
}

func TestAScopeDefinitionChangeCannotBeBlessedByRefill(t *testing.T) {
	t.Parallel()
	f := newDynamicScopeFixture(t)
	tags := f.warm(t, f.document)
	_, restore := scopeFunctionMutation(t, f, "public.scope_cache_access_written()",
		"if tg_table_name = 'route_roster_session_projects' then",
		"if tg_table_name='access_group_members' then return null; end if;\n  if tg_table_name = 'route_roster_session_projects' then")
	scopeGrant(t, f)
	f.requireChanged(t, tags, "")
	worker := refs.ScopeCache{Pool: f.server.database.Pool}
	if worked, err := worker.Pass(t.Context()); err != nil || worked {
		t.Fatalf("refill accepted a changed definition: worked=%t error=%v", worked, err)
	}
	var ready bool
	if err := f.server.database.Pool.QueryRow(t.Context(), store.ScopeCacheWith(`select `+store.ScopeCacheReadySQL)).Scan(&ready); err != nil {
		t.Fatal(err)
	}
	if ready {
		t.Fatal("changed definition left the projection trusted")
	}
	restore()
	drainScopeCache(t, f.server.database)
	f.warm(t, "")
}

func TestPendingScopeProofControlsObserveStaleResponses(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"omit access fact", "omit topology reach", "retire root early", "delete unrelated facts", "omit temporal phase", "reuse saved quoted scope"} {
		t.Run(fault, func(t *testing.T) { pendingScopeControl(t, fault) })
	}
}

func scopeFunctionMutation(t *testing.T, f dynamicScopeFixture, signature, old, new string) (string, func()) {
	t.Helper()
	var definition string
	if err := f.server.database.Pool.QueryRow(t.Context(), `select pg_get_functiondef($1::regprocedure)`, signature).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(definition, old) {
		t.Fatalf("mutation %s has no exact operand %q", signature, old)
	}
	if _, err := f.server.database.Pool.Exec(t.Context(), strings.Replace(definition, old, new, 1)); err != nil {
		t.Fatal(err)
	}
	var manifest string
	if err := f.server.database.Pool.QueryRow(t.Context(), store.ScopeCacheManifestSQL).Scan(&manifest); err != nil {
		t.Fatal(err)
	}
	return manifest, func() {
		t.Helper()
		seedExec(t, f.server.database, "the original scope function", definition)
	}
}

func pendingScopeControl(t *testing.T, fault string) {
	t.Helper()
	f := newDynamicScopeFixture(t)
	target := "/api/v1/issues/" + f.issue + "/comments"
	manifest := ""
	var restore func()
	switch fault {
	case "omit access fact":
		manifest, restore = scopeFunctionMutation(t, f, "public.scope_cache_access_written()", "if tg_table_name = 'route_roster_session_projects' then", "if tg_table_name='access_group_members' then return null; end if;\n  if tg_table_name = 'route_roster_session_projects' then")
	case "omit topology reach":
		pendingTopologyControl(t, f)
		return
	case "retire root early":
		manifest, restore = scopeFunctionMutation(t, f, "public.scope_cache_process(bigint,bigint,integer)", "last_kind:=fact.after_kind;", "delete from public.scope_cache_pending where id=p_id; return;\n  last_kind:=fact.after_kind;")
	case "delete unrelated facts":
		manifest, restore = scopeFunctionMutation(t, f, "public.scope_cache_process(bigint,bigint,integer)", "if fact.origin<>0 then", "if fact.origin<>0 then if fact.origin=1 then delete from public.scope_cache_pending where id<>p_id; end if;")
	}
	if fault == "omit access fact" || fault == "retire root early" || fault == "delete unrelated facts" {
		drainScopeCache(t, f.server.database, manifest)
	}
	if fault == "omit temporal phase" || fault == "reuse saved quoted scope" {
		if fault == "reuse saved quoted scope" {
			seedExec(t, f.server.database, "a quoted holder's session distinct from its reply's own scope", `
				update comments set reply_to=null,anchor=jsonb_build_object('artifact_id',(select id::text from artifacts where issue_key=$2 and is_primary)) where id=$1::uuid`, f.quoted, f.issue)
		}
		scopeGrant(t, f)
		seedExec(t, f.server.database, "the expiry control roster", `
			insert into route_roster(answered,sessions,sent_at,expires_at) values(true,jsonb_build_array(jsonb_build_object('session_id',$1::text,'projects',jsonb_build_array('DYN'))),now(),now()+interval '1 hour')`, dynamicScopeSession)
		drainScopeCache(t, f.server.database)
		if fault == "omit temporal phase" {
			scopeCacheWrite(t, f.server.database, `update scope_cache_sessions set listed=false`)
		}
		tags := f.warm(t, f.document)
		if fault == "reuse saved quoted scope" {
			scopeCacheWrite(t, f.server.database, `delete from scope_cache_sessions where source_kind='comment' and source_key=$1`, f.quoted)
		}
		seedExec(t, f.server.database, "the expired control roster", `update route_roster set expires_at=now()-interval '1 second'`)
		response, _ := f.server.pollPath(t, "bob", target, tags[target])
		if fault == "omit temporal phase" {
			if response.Code != http.StatusNotModified {
				t.Fatalf("phase-removal control did not keep the stale response: %d %s", response.Code, response.Body.String())
			}
		} else {
			if response.Code != http.StatusOK || replyBlockDocumentOf(t, response.Body.Bytes(), f.quoted, target) != scopedWanted(f.document) {
				t.Fatalf("saved-block control did not expose the stale quoted response: %d %s", response.Code, response.Body.String())
			}
		}
		seedExec(t, f.server.database, "restore the temporal projection through authentic recovery", `update scope_cache_state set complete=false where id=true`)
		drainScopeCache(t, f.server.database)
		restored, _ := f.server.pollPath(t, "bob", target, tags[target])
		if restored.Code != http.StatusOK || replyBlockDocumentOf(t, restored.Body.Bytes(), f.quoted, target) != "null" {
			t.Fatalf("restored temporal tracking: %d %s", restored.Code, restored.Body.String())
		}
		f.warm(t, "")
		return
	}
	tags := f.warm(t, f.document)
	if fault == "delete unrelated facts" {
		seedExec(t, f.server.database, "an earlier dependent work item", `insert into scope_cache_pending(kind,key,origin) values('comment',$1,1)`, f.untouched)
	}
	scopeGrant(t, f)
	if fault == "retire root early" || fault == "delete unrelated facts" {
		drainScopeCache(t, f.server.database, manifest)
	}
	response, _ := f.server.pollPath(t, "bob", target, tags[target])
	if fault == "delete unrelated facts" {
		if response.Code != http.StatusOK {
			t.Fatalf("unrelated-fact deletion control: %d %s", response.Code, response.Body.String())
		}
		requireScopeDependencyText(t, scopeDependencyRoute{texts: scopedArrayOfComments}, response.Body.Bytes(), scopeDependency{}, "comment", f.root, f.document, target)
	} else if response.Code != http.StatusNotModified {
		t.Fatalf("%s control did not expose a stale conditional response: %d %s", fault, response.Code, response.Body.String())
	}
	freshMap, _ := f.server.poll(t, "bob", "comment", f.root)
	if freshMap.Code != http.StatusNotFound {
		t.Fatalf("%s control had no real denied source: %d %s", fault, freshMap.Code, freshMap.Body.String())
	}
	restore()
	drainScopeCache(t, f.server.database)
	f.requireChanged(t, tags, "")
}

func pendingTopologyControl(t *testing.T, f dynamicScopeFixture) {
	t.Helper()
	second := scopeSessionDocument(t, f, "topology-control-session", "topology-control")
	var ask string
	if err := f.server.database.Pool.QueryRow(t.Context(), `insert into asks(issue_key,author,question,block_artifact_id,block_id)
		values($1,'{"kind":"user","id":"alice"}','A control intermediary',$2::uuid,'q1') returning id::text`,
		f.issue, f.document).Scan(&ask); err != nil {
		t.Fatal(err)
	}
	seedExec(t, f.server.database, "the control's required intermediary", `update comments set anchor=null,ask_id=$2::uuid where id=$1::uuid`, f.root, ask)
	drainScopeCache(t, f.server.database)
	scopeCacheWrite(t, f.server.database, `delete from scope_cache_reach where dependency_kind='ask' and dependency_key=$1`, ask)
	seedExec(t, f.server.database, "the unrecorded intermediary move", `update asks set block_artifact_id=$2::uuid where id=$1::uuid`, ask, second)
	provisional := f.warm(t, second)
	seedExec(t, f.server.database, "access beyond the stale topology", `insert into session_reached_projects(session_id,project_key) values('topology-control-session','DYNHIDDEN')`)
	target := "/api/v1/issues/" + f.issue + "/comments"
	response, _ := f.server.pollPath(t, "bob", target, provisional[target])
	if response.Code != http.StatusNotModified {
		t.Fatalf("topology-removal control did not expose stale provisional reuse: %d %s", response.Code, response.Body.String())
	}
	denied, _ := f.server.poll(t, "bob", "comment", f.root)
	if denied.Code != http.StatusNotFound {
		t.Fatalf("topology control has no real denied map: %d %s", denied.Code, denied.Body.String())
	}
	seedExec(t, f.server.database, "rebuild the removed topology through authentic recovery", `update scope_cache_state set complete=false where id=true`)
	drainScopeCache(t, f.server.database)
	f.requireChanged(t, provisional, "")
}
