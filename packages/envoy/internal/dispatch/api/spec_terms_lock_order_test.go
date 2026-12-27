package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type roomTermsStatement struct {
	pid  uint32
	sql  string
	args []any
}

type roomTermsTrace struct {
	mu         sync.Mutex
	statements []roomTermsStatement
	before     func(uint32, string, []any)
}

func (r *roomTermsTrace) record(conn *pgx.Conn, sql string, args []any) {
	r.mu.Lock()
	r.statements = append(r.statements, roomTermsStatement{pid: conn.PgConn().PID(), sql: sql, args: slices.Clone(args)})
	before := r.before
	r.mu.Unlock()
	if before != nil {
		before(conn.PgConn().PID(), sql, args)
	}
}

func (r *roomTermsTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.record(conn, data.SQL, data.Args)
	return ctx
}

func (*roomTermsTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *roomTermsTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		r.record(conn, query.SQL, query.Arguments)
	}
	return ctx
}

func (*roomTermsTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*roomTermsTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

func (r *roomTermsTrace) requireNoLaterRoom(t *testing.T, pid uint32) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	terms := false
	rooms := 0
	for _, statement := range r.statements {
		if statement.pid != pid {
			continue
		}
		if strings.Contains(statement.sql, "pg_advisory_xact_lock(hashtext('spec-terms:'") {
			terms = true
		}
		if strings.Contains(statement.sql, "pg_advisory_xact_lock(hashtext($1))") {
			rooms++
			if terms {
				t.Errorf("backend %d took a room after terms: %s %v", pid, statement.sql, statement.args)
			}
		}
	}
	if !terms {
		t.Fatal("the operation never sent its terms lock")
	}
	if rooms == 0 {
		t.Fatal("the operation never sent a document-room lock statement")
	}
}

func roomTermsTree(t *testing.T) (specFormTree, *roomTermsTrace) {
	t.Helper()
	trace := &roomTermsTrace{}
	database := storetest.Open(t)
	traced := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, trace)
	})
	tree := newSpecFormTree(t, testServerOptions{store: traced, specRoots: "ACME-1", parentStatusRuleProjects: []string{"ACME"}, settle: time.Hour, documentSocket: true})
	return tree, trace
}

func roomTermsFollowingVersion(t *testing.T, tree specFormTree, artifact string) roomTermsFollow {
	t.Helper()
	from := latestVersion(t, tree.database, artifact).Number
	markdown := versionText(t, tree.database, artifact, from)
	seedExec(t, tree.database, "the approved version's current head", `
		update artifact_versions set doc_update_version = coalesce((select max(version) from doc_updates where artifact_id = $1::uuid), 0)
		where artifact_id = $1::uuid and number = $2`, artifact, from)
	seedExec(t, tree.database, "the standing approval", `
		insert into artifact_reviews (artifact_id, version, state, actor)
		values ($1::uuid, $2, 'approved', '{"kind":"user","id":"alice"}')`, artifact, from)
	version, err := tree.deps.Docs.SeedStoredVersionForTest(t.Context(), artifact, markdown, nil, docs.SeedCounted)
	if err != nil {
		t.Fatal(err)
	}
	seedExec(t, tree.database, "the closed edit source", `
		insert into doc_closed_edit_sources (artifact_id, last_actor)
		values ($1::uuid, '{"kind":"session","id":"room-terms-editor"}')
		on conflict (artifact_id) do update set last_actor = excluded.last_actor`, artifact)
	return roomTermsFollow{artifact: artifact, from: from, to: version.Number}
}

type roomTermsFollow struct {
	artifact string
	from, to int
}

func (follow roomTermsFollow) require(t *testing.T, tree specFormTree) {
	t.Helper()
	reviews := documentReviews(t, tree.handler, follow.artifact)
	if len(reviews) != 2 || reviews[0].Version != follow.to || reviews[0].CarriesVersion == nil || *reviews[0].CarriesVersion != follow.from {
		t.Fatalf("follow of %s = %+v, want exactly v%d carried from v%d", follow.artifact, reviews, follow.to, follow.from)
	}
	t.Logf("follow artifact=%s approvedVersion=%d carriedVersion=%d", follow.artifact, follow.from, follow.to)
}

func roomTermsRepairHandler(t *testing.T, deps Deps) (http.Handler, uint32) {
	t.Helper()
	callStore, pid := oneConnectionStoreOn(t, deps.Store.Pool.Config())
	deps.Store, deps.Notices, deps.TestHooksEnabled = callStore, nil, true
	mux := http.NewServeMux()
	served := register(mux, t.Context(), deps)
	registerQuietServer(t, callStore, served, documentServiceIn(t, deps.Docs))
	testcleanup.Add(t, served.waitBackground)
	return mux, pid
}

func requireRoomTermsWait(t *testing.T, database *store.Store, pid uint32, root string) {
	t.Helper()
	var waiting bool
	if err := database.Pool.QueryRow(t.Context(), `
		select exists (select from pg_locks
		where pid = $1 and locktype = 'advisory' and not granted and mode = 'ExclusiveLock'
		  and classid = (((hashtext('spec-terms:' || $2)::bigint >> 32) & 4294967295)::oid)
		  and objid = ((hashtext('spec-terms:' || $2)::bigint & 4294967295)::oid) and objsubid = 1)`, pid, root).Scan(&waiting); err != nil {
		t.Fatal(err)
	}
	if !waiting {
		t.Fatalf("backend %d is not itself queued on root %s's terms", pid, root)
	}
	t.Logf("writerPID=%d waitingTermsRoot=%s directTermsWait=true", pid, root)
}

type roomTermsRestoration struct {
	issue        formIssue
	notes, carry model.Artifact
	ask          string
}

func roomTermsRestorableIssue(t *testing.T, tree specFormTree, parent, title string) roomTermsRestoration {
	t.Helper()
	issue := createFormIssue(t, tree.handler, parent, title, closeDecision)
	service := documentServiceIn(t, tree.deps.Docs)
	settleIssue(t, service, issue.Key)
	ask := requireBlockAsk(t, tree.handler, issue.Key, issue.PrimaryArtifactID, "close-decision")
	notes := uploadFormDocument(t, tree.handler, issue.Key, "notes.md", closeDecision)
	carry := uploadFormDocument(t, tree.handler, issue.Key, "verification.md", carrySpec("Dispatch keeps each record."))
	settleIssue(t, service, issue.Key)
	copied := documentMarkdown(t, tree.handler, notes.ID)
	if !strings.Contains(copied, `copied_from="`+ask+`"`) {
		t.Fatalf("notes.md is not a copy of primary ask %s: %s", ask, copied)
	}
	return roomTermsRestoration{issue: issue, notes: notes, carry: carry, ask: ask}
}

func (work roomTermsRestoration) rooms() []string {
	return []string{work.issue.PrimaryArtifactID, work.notes.ID, work.carry.ID}
}

func (work roomTermsRestoration) require(t *testing.T, tree specFormTree) {
	t.Helper()
	ask := requireAskReads(t, tree.handler, work.ask, "the restored question", "open", "")
	if ask.BlockArtifact == nil || ask.BlockArtifact.ID != work.issue.PrimaryArtifactID {
		t.Fatalf("restored ask moved from its primary document: %+v", ask)
	}
	for _, document := range []string{work.issue.PrimaryArtifactID, work.notes.ID} {
		markdown := documentMarkdown(t, tree.handler, document)
		rendered, err := pmdoc.ParseRendering(markdown)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		pmdoc.Walk(rendered, func(node *pmdoc.Node) bool {
			if node.ID() != "close-decision" {
				return true
			}
			found = true
			if state, held := pmdoc.AskOf(node).State(); held && state != pmdoc.AskStateOpen {
				t.Errorf("restored document %s keeps ask state %q", document, state)
			}
			return false
		})
		if !found || !strings.Contains(markdown, "Ship it?") {
			t.Errorf("restored document %s lost its question: %s", document, markdown)
		}
		if document == work.notes.ID && !strings.Contains(markdown, `copied_from="`+work.ask+`"`) {
			t.Errorf("restored copy %s lost its ask source: %s", document, markdown)
		}
	}
}

func requireRoomTermsLocks(t *testing.T, database *store.Store, pid uint32, selected, excluded []string) {
	t.Helper()
	t.Logf("writerPID=%d selectedRooms=%v excludedRooms=%v", pid, selected, excluded)
	for _, set := range []struct {
		rooms []string
		held  bool
	}{{selected, true}, {excluded, false}} {
		for _, room := range set.rooms {
			var held bool
			var locks string
			if err := database.Pool.QueryRow(t.Context(), `
				select exists (select from pg_locks
					where pid = $1 and locktype = 'advisory' and granted and mode = 'ExclusiveLock'
					and classid = (((hashtext($2)::bigint >> 32) & 4294967295)::oid)
					and objid = ((hashtext($2)::bigint & 4294967295)::oid) and objsubid = 1),
					coalesce((select jsonb_agg(jsonb_build_object('pid', pid, 'mode', mode, 'granted', granted,
						'classid', classid, 'objid', objid, 'objsubid', objsubid))::text
						from pg_locks where pid = $1 and locktype = 'advisory'), '[]')`, pid, room).Scan(&held, &locks); err != nil {
				t.Fatal(err)
			}
			t.Logf("writerPID=%d room=%s grantedExclusive=%t advisoryLocks=%s", pid, room, held, locks)
			if held != set.held {
				t.Errorf("backend %d granted room %s = %t, want %t before terms; locks=%s", pid, room, held, set.held, locks)
			}
		}
	}
}

func roomTermsHold(t *testing.T, database *store.Store, root string) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if err := advisorystore.LockSpecTerms(root).Scan(t.Context(), tx, nil); err != nil {
		t.Fatal(err)
	}
	return tx
}

func roomTermsReopen(t *testing.T, handler http.Handler, database *store.Store, key, door string) *httptest.ResponseRecorder {
	t.Helper()
	method, path := http.MethodPatch, "/api/v1/issues/"+key
	body := map[string]any{"status": "todo"}
	switch door {
	case "status-writes":
		method, path = http.MethodPost, "/api/v2/issues/"+key+"/status-writes"
		body["expected_sequence"], body["write_id"] = issueLastSeq(t, database, key), uuid.NewString()
	case "status-change":
		method, path = http.MethodPost, path+"/status-change"
	}
	return dispatchRequest(t, handler, method, path, body, "alice")
}

func roomTermsCopiedAskState(t *testing.T, document *crdt.Doc, source string) pmdoc.AskState {
	t.Helper()
	tree, err := pmdoc.Read(document.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatal(err)
	}
	state, found := pmdoc.AskStateOpen, 0
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.ID() != "close-decision" {
			return true
		}
		found++
		ask := pmdoc.AskOf(node)
		if copied, _ := ask.CopiedFrom(); copied != source {
			t.Errorf("stored question is copied from %q, want %s", copied, source)
		}
		if held, stated := ask.State(); stated {
			state = held
		}
		return true
	})
	if found != 1 {
		t.Fatalf("stored document holds %d close-decision blocks, want one", found)
	}
	return state
}

func roomTermsAdvanceBehindResident(t *testing.T, database *store.Store, artifact, ask string, resident, advancing *syncedPeer, pid uint32) int64 {
	t.Helper()
	persisted := docs.NewPgVersioned(database)
	closed, err := persisted.LoadDocument(t.Context(), artifact)
	if err != nil || closed.Doc == nil {
		t.Fatalf("load the closed copy: %v (stamp %+v)", err, closed.Stamp)
	}
	defer closed.Doc.Destroy()
	if state := roomTermsCopiedAskState(t, closed.Doc, ask); state != pmdoc.AskStateResolved {
		t.Fatalf("the closed copy's question is %q, want resolved before restoration", state)
	}
	replacement, err := pmdoc.Read(closed.Doc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatal(err)
	}
	advancing.transact(t, func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		fragment.Delete(txn, 0, len(fragment.Children()))
		return pmdoc.Update(txn, fragment, replacement)
	})
	advancing.appendParagraph(t, "Live browser text survives restoration.")
	advancing.barrier(t)
	head := testwait.Until(t, "the other process's browser edit to advance the stored head (head)", func() (int64, bool) {
		stored, err := persisted.LoadDocument(t.Context(), artifact)
		if err != nil || stored.Doc == nil {
			t.Fatalf("load the browser edit: %v (stamp %+v)", err, stored.Stamp)
		}
		defer stored.Doc.Destroy()
		if stored.Stamp.Version <= closed.Stamp.Version ||
			!strings.Contains(renderDocument(t, stored.Doc), "Live browser text survives restoration.") {
			return stored.Stamp.Version, false
		}
		if state := roomTermsCopiedAskState(t, stored.Doc, ask); state != pmdoc.AskStateResolved {
			t.Fatalf("the browser's replacement question is %q, want resolved before restoration", state)
		}
		return stored.Stamp.Version, true
	})
	resident.barrier(t)
	if err := resident.connection().AskForDocument(); err != nil {
		t.Fatal(err)
	}
	room, err := docspeer.AnswerDoc(testwait.Receive(t, "the writer's resident room before reservation", resident.connection().Answers))
	if err != nil {
		t.Fatal(err)
	}
	defer room.Destroy()
	if strings.Contains(renderDocument(t, room), "Live browser text survives restoration.") {
		t.Fatal("the writer's resident room already holds the other process's browser edit")
	}
	if state := roomTermsCopiedAskState(t, room, ask); state != pmdoc.AskStateResolved {
		t.Fatalf("the writer's resident question is %q, want resolved before restoration", state)
	}
	t.Logf("writerPID=%d discoveryArtifact=%s previousHead=%d advancedHead=%d residentBehind=true",
		pid, artifact, closed.Stamp.Version, head)
	return head
}

func TestReopenAcquiresEveryLaterRoomBeforeSpecTerms(t *testing.T) {
	t.Parallel()
	for _, door := range []string{"PATCH", "status-writes", "status-change", "boot"} {
		t.Run(door, func(t *testing.T) {
			tree, trace := roomTermsTree(t)
			zero := createFormIssue(t, tree.handler, tree.root, "No withdrawn question", "No question here.")
			ancestor := roomTermsRestorableIssue(t, tree, zero.Key, "Ancestor with restoration work")
			leaf := roomTermsRestorableIssue(t, tree, ancestor.issue.Key, "Requested restoration")
			retired := uploadFormDocument(t, tree.handler, ancestor.issue.Key, "retired.md", "Retired text.")
			deleted := uploadFormDocument(t, tree.handler, ancestor.issue.Key, "deleted.md", "Deleted text.")
			retireTestDocument(t, tree.database, retired.ID)
			markDeleted(t, tree.database, deleted.ID, 1)
			peer := connectBrowserPeer(t, documentServiceIn(t, tree.deps.Docs), ancestor.notes.ID)
			testcleanup.Add(t, peer.close)
			var advancingPeer *syncedPeer
			if door == "PATCH" {
				second := storetest.SecondProcess(t, tree.database)
				documents := docs.New(docs.Deps{
					Store: second, Identity: headerIdentity(second), Origins: testOrigins,
					Settle: time.Hour, CloseMargin: time.Hour,
				})
				testcleanup.Add(t, func() {
					if err := docstest.Shutdown(t, context.Background(), documents); err != nil {
						t.Errorf("shut down the second document service: %v", err)
					}
				})
				advancingPeer = connectBrowserPeer(t, documents, ancestor.notes.ID)
				testcleanup.Add(t, advancingPeer.close)
			}
			for _, issue := range []formIssue{leaf.issue, ancestor.issue, zero} {
				setIssueStatus(t, tree.handler, issue.Key, "done")
			}
			followWork := []roomTermsRestoration{leaf, ancestor}
			selected := append(leaf.rooms(), ancestor.rooms()...)
			excluded := []string{zero.PrimaryArtifactID, retired.ID, deleted.ID}
			if door == "boot" {
				seedExec(t, tree.database, "an open descendant for boot repair", `update issues set status = 'todo', closed_at = null where key = $1`, leaf.issue.Key)
				followWork = []roomTermsRestoration{ancestor}
				selected = ancestor.rooms()
				excluded = append(excluded, leaf.rooms()...)
			}
			follows := make([]roomTermsFollow, len(followWork))
			for index, work := range followWork {
				follows[index] = roomTermsFollowingVersion(t, tree, work.carry.ID)
			}
			holder := roomTermsHold(t, tree.database, tree.root)
			var pid uint32
			answered := make(chan *httptest.ResponseRecorder, 1)
			var run func()
			if door == "boot" {
				callStore, backend := oneConnectionStoreOn(t, tree.deps.Store.Pool.Config())
				pid = backend
				deps := tree.deps
				deps.Store = callStore
				run = func() {
					response := httptest.NewRecorder()
					if err := RunParentStatusRepairAtBoot(t.Context(), deps); err != nil {
						response.Code = 500
						_, _ = fmt.Fprint(response, err)
					} else {
						response.Code = 200
					}
					answered <- response
				}
			} else {
				handler, backend := oneConnectionHandler(t, tree.deps)
				pid = backend
				run = func() { answered <- roomTermsReopen(t, handler, tree.database, leaf.issue.Key, door) }
			}
			discovered := make(chan struct{}, 1)
			release := make(chan struct{})
			releaseDiscovery := sync.OnceFunc(func() { close(release) })
			if door == "PATCH" {
				var once sync.Once
				trace.mu.Lock()
				trace.before = func(backend uint32, sql string, args []any) {
					if backend != pid || !strings.Contains(sql, "select a.id::text from artifacts a where a.issue_key = $1") ||
						!strings.Contains(sql, "artifact_retirements") || len(args) != 1 || args[0] != ancestor.issue.Key {
						return
					}
					once.Do(func() {
						discovered <- struct{}{}
						<-release
					})
				}
				trace.mu.Unlock()
			}
			requestDone := make(chan struct{})
			t.Cleanup(func() {
				releaseDiscovery()
				_ = holder.Rollback(context.Background())
				testwait.Receive(t, "the reopen request to finish", requestDone)
			})
			go func() {
				defer close(requestDone)
				run()
			}()
			var discoveredHead int64
			if door == "PATCH" {
				testwait.UntilBeforeAnswer(t, "active-document discovery", "reopen", answered, func() (struct{}, bool) {
					select {
					case <-discovered:
						return struct{}{}, true
					default:
						return struct{}{}, false
					}
				})
				discoveredHead = roomTermsAdvanceBehindResident(t, tree.database, ancestor.notes.ID, ancestor.ask, peer, advancingPeer, pid)
				releaseDiscovery()
			}
			if response, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
				t.Fatalf("reopen answered %d before terms: %s", response.Code, response.Body.String())
			}
			requireRoomTermsWait(t, tree.database, pid, tree.root)
			requireRoomTermsLocks(t, tree.database, pid, selected, excluded)
			if err := holder.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			response := testwait.Receive(t, "reopen after terms release", answered)
			if response.Code != http.StatusOK {
				t.Fatalf("reopen = %d: %s", response.Code, response.Body.String())
			}
			for _, issue := range []formIssue{zero, ancestor.issue, leaf.issue} {
				var status string
				if err := tree.database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, issue.Key).Scan(&status); err != nil {
					t.Fatal(err)
				}
				if status == "done" {
					t.Errorf("%s stayed done", issue.Key)
				}
			}
			ancestor.require(t, tree)
			if door != "boot" {
				leaf.require(t, tree)
			}
			var previousEvent int64
			for _, follow := range follows {
				follow.require(t, tree)
				var eventID int64
				if err := tree.database.Pool.QueryRow(t.Context(), `
					select id from events where type = 'artifact.approved'
					and payload->>'artifact_id' = $1 and (payload->>'version')::int = $2
				`, follow.artifact, follow.to).Scan(&eventID); err != nil {
					t.Fatal(err)
				}
				if eventID <= previousEvent {
					t.Errorf("follow of %s recorded event %d after %d, want requested issue before its ancestors",
						follow.artifact, eventID, previousEvent)
				}
				previousEvent = eventID
			}
			trace.requireNoLaterRoom(t, pid)
			if door == "PATCH" {
				if !strings.Contains(documentMarkdown(t, tree.handler, ancestor.notes.ID), "Live browser text survives restoration.") {
					t.Error("the served document lost the discovery-time browser text")
				}
				stored, err := docs.NewPgVersioned(tree.database).LoadDocument(t.Context(), ancestor.notes.ID)
				if err != nil || stored.Doc == nil {
					t.Fatalf("load the restored copy: %v (stamp %+v)", err, stored.Stamp)
				}
				defer stored.Doc.Destroy()
				if stored.Stamp.Version <= discoveredHead {
					t.Errorf("restoration left the copy at head %d, want past the discovery head %d", stored.Stamp.Version, discoveredHead)
				}
				if state := roomTermsCopiedAskState(t, stored.Doc, ancestor.ask); state != pmdoc.AskStateOpen {
					t.Errorf("the current stored copy's question is %q, want open after restoration", state)
				}
				if !strings.Contains(renderDocument(t, stored.Doc), "Live browser text survives restoration.") {
					t.Error("the current stored copy lost the discovery-time browser text")
				}
			}
		})
	}
}

func roomTermsExcludedDocuments(t *testing.T, tree specFormTree, issue string) []string {
	t.Helper()
	retired := uploadFormDocument(t, tree.handler, issue, "still-retired.md", "Retired content.\n")
	deleted := uploadFormDocument(t, tree.handler, issue, "still-deleted.md", "Deleted content.\n")
	retireTestDocument(t, tree.database, retired.ID)
	markDeleted(t, tree.database, deleted.ID, 1)
	return []string{retired.ID, deleted.ID}
}

func TestAskRepairAcquiresEveryLaterRoomBeforeSpecTerms(t *testing.T) {
	t.Parallel()
	tree, trace := roomTermsTree(t)
	work := roomTermsRestorableIssue(t, tree, tree.root, "Repair the withdrawn question")
	excluded := roomTermsExcludedDocuments(t, tree, work.issue.Key)
	setIssueStatus(t, tree.handler, work.issue.Key, "done")
	follow := roomTermsFollowingVersion(t, tree, work.carry.ID)
	seedExec(t, tree.database, "the older build's reopen", `update issues set status = 'todo', closed_at = null where key = $1`, work.issue.Key)
	appendIssueEvent(t, repairFixture{database: tree.database, deps: tree.deps}, work.issue.Key, "issue.updated", "todo", model.Actor{Kind: "user", ID: "alice"})
	holder := roomTermsHold(t, tree.database, tree.root)
	handler, pid := roomTermsRepairHandler(t, tree.deps)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+work.issue.Key+"/_test/ask-repair", nil, "alice")
	}()
	if response, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("repair answered %d before terms: %s", response.Code, response.Body.String())
	}
	requireRoomTermsWait(t, tree.database, pid, tree.root)
	requireRoomTermsLocks(t, tree.database, pid, work.rooms(), excluded)
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	response := testwait.Receive(t, "ask repair after terms release", answered)
	if response.Code != http.StatusOK {
		t.Fatalf("repair = %d: %s", response.Code, response.Body.String())
	}
	if opened := decodeBody[askRepairHookAnswer](t, response).Opened; !slices.Equal(opened, []string{work.ask}) {
		t.Fatalf("repair opened %v, want primary question %s", opened, work.ask)
	}
	work.require(t, tree)
	follow.require(t, tree)
	trace.requireNoLaterRoom(t, pid)
}

func TestRoomWorkLeavesUnrelatedActiveDocumentsUnlocked(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"reopen", "repair", "decisions"} {
		t.Run(operation, func(t *testing.T) {
			tree, _ := roomTermsTree(t)
			issue := createFormIssue(t, tree.handler, tree.root, "No non-approval restoration work", "The service keeps each record.\n")
			plan := uploadFormDocument(t, tree.handler, issue.Key, "plan.md", "An unrelated active plan.\n")
			var run func(http.Handler) *httptest.ResponseRecorder
			if operation == "decisions" {
				seedDecisionsDocument(t, tree.database, documentServiceIn(t, tree.deps.Docs), issue.Key,
					"# Decisions\n\n## Keep every record\n\nThe service keeps every record.\n")
				run = nil
			} else {
				request := requireFormRequestOpened(t, requestFormApproval(t, tree.handler, issue.PrimaryArtifactID, nil)).Ask.ID
				setIssueStatus(t, tree.handler, issue.Key, "done")
				if operation == "repair" {
					seedExec(t, tree.database, "a reopen without restoration", `update issues set status = 'todo', closed_at = null where key = $1`, issue.Key)
					appendIssueEvent(t, repairFixture{database: tree.database, deps: tree.deps}, issue.Key, "issue.updated", "todo", model.Actor{Kind: "user", ID: "alice"})
					run = func(handler http.Handler) *httptest.ResponseRecorder {
						return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/_test/ask-repair", nil, "alice")
					}
				} else {
					run = func(handler http.Handler) *httptest.ResponseRecorder {
						return roomTermsReopen(t, handler, tree.database, issue.Key, "PATCH")
					}
				}
				t.Cleanup(func() {
					if state := readBlockAsk(t, tree.handler, request).State; state != "open" {
						t.Errorf("approval request state = %s, want open", state)
					}
				})
			}
			settleIssue(t, documentServiceIn(t, tree.deps.Docs), issue.Key)
			before := documentMarkdown(t, tree.handler, plan.ID)
			holder, err := tree.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			if err := docs.LockDocumentRoom(t.Context(), holder, plan.ID); err != nil {
				t.Fatal(err)
			}
			answered := make(chan *httptest.ResponseRecorder, 1)
			handler, pid := oneConnectionHandler(t, tree.deps)
			if operation == "repair" {
				handler, pid = roomTermsRepairHandler(t, tree.deps)
			}
			if operation == "decisions" {
				callStore, backend := oneConnectionStoreOn(t, tree.deps.Store.Pool.Config())
				pid = backend
				go func() {
					step := docs.NewDecisionStep(callStore, "", nil)
					step.UseDocuments(documentServiceIn(t, tree.deps.Docs))
					pass, err := step.RestoreAndConvert(t.Context(), "ACME", true, false)
					response := httptest.NewRecorder()
					if err != nil || len(pass.Failed) != 0 || len(pass.Done) != 1 {
						response.Code = 500
						_, _ = fmt.Fprintf(response, "%+v: %v", pass, err)
					} else {
						response.Code = 200
					}
					answered <- response
				}()
			} else {
				go func() { answered <- run(handler) }()
			}
			if response, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
				if response.Code != http.StatusOK {
					t.Fatalf("%s = %d: %s", operation, response.Code, response.Body.String())
				}
			} else {
				_ = holder.Rollback(t.Context())
				_ = testwait.Receive(t, "the incorrectly room-blocked operation to finish", answered)
				t.Fatal("the operation waited for the unrelated active plan's room")
			}
			if after := documentMarkdown(t, tree.handler, plan.ID); after != before {
				t.Errorf("unrelated plan changed from %q to %q", before, after)
			}
			if operation != "decisions" {
				if got := documentMarkdown(t, tree.handler, issue.PrimaryArtifactID); got != "The service keeps each record.\n" {
					t.Errorf("the zero-room issue's primary document changed: %q", got)
				}
			}
		})
	}
}

func TestDecisionRestoreLocksItsReactivatedAndPresentDocumentsBeforeSpecTerms(t *testing.T) {
	t.Parallel()
	for _, retired := range []bool{false, true} {
		t.Run(fmt.Sprintf("retired=%t", retired), func(t *testing.T) {
			runRoomTermsDecisionRestore(t, retired)
		})
	}
}

func roomTermsSeedVersion(t *testing.T, tree specFormTree, artifact, markdown string) int {
	t.Helper()
	version, err := tree.deps.Docs.SeedStoredVersionForTest(t.Context(), artifact, markdown, nil, docs.SeedCounted)
	if err != nil {
		t.Fatal(err)
	}
	seedExec(t, tree.database, "the rollback version's unchanged block index", `
		update document_block_versions set version = $2 where artifact_id = $1::uuid`, artifact, version.Number)
	return version.Number
}

func roomTermsDecisionPass(t *testing.T, pass docs.DecisionPass, err error) docs.DecisionIssue {
	t.Helper()
	for _, left := range pass.Left {
		t.Logf("decisionLeft issue=%s reason=%v", left.Issue, left.Reason)
	}
	for _, failed := range pass.Failed {
		t.Logf("decisionFailed issue=%s error=%v", failed.Issue, failed.Err)
	}
	if err != nil || len(pass.Left) != 0 || len(pass.Failed) != 0 || len(pass.Done) != 1 {
		t.Fatalf("restore = %+v, %v", pass, err)
	}
	return pass.Done[0]
}

func runRoomTermsDecisionRestore(t *testing.T, retired bool) {
	t.Helper()
	tree, trace := roomTermsTree(t)
	service := documentServiceIn(t, tree.deps.Docs)
	issue := createFormIssue(t, tree.handler, tree.root, "Restore decisions and present asks", "The store holds the corpus.\n")
	var present []model.Artifact
	var askIDs []string
	for index := range 4 {
		block := fmt.Sprintf("present-%d", index)
		document := uploadFormDocument(t, tree.handler, issue.Key, fmt.Sprintf("reader-%d.md", index),
			fmt.Sprintf(":::ask{#%s urgency=\"med\" multiple=\"false\"}\nWhich region for reader %d?\n\n- East: Near.\n- West: Far.\n:::\n", block, index))
		settleIssue(t, service, issue.Key)
		ask := requireBlockAsk(t, tree.handler, issue.Key, document.ID, block)
		answerDecisionBlock(t, tree.handler, ask, "alice", []string{"East"}, "East.", nil)
		present, askIDs = append(present, document), append(askIDs, ask)
	}
	decisions := seedDecisionsDocument(t, tree.database, service, issue.Key,
		"# Decisions\n\n"+
			"## Moving question\n\n:::ask{#moving urgency=\"med\" multiple=\"false\"}\nWhich region moves into the spec?\n\n- East: Near.\n- West: Far.\n:::\n\n"+
			"## First reading\n\nWe read the answer as the east region. Decided in dispatch://"+issue.Key+"/ask/"+askIDs[0]+".\n\n"+
			"## Second reading\n\nWe read the answer as a region near the reader. Decided in dispatch://"+issue.Key+"/ask/"+askIDs[1]+".\n\n"+
			"## Empty answer: dispatch://"+issue.Key+"/ask/"+askIDs[2]+"\n\n"+
			"## Plain answer: dispatch://"+issue.Key+"/ask/"+askIDs[3]+"\n\nEast.\n\n"+
			"## A changed decision\n\nThe service writes the corpus once.\n")
	plan := uploadFormDocument(t, tree.handler, issue.Key, "plan.md", "No waiting blocks here.\n")
	excluded := append(roomTermsExcludedDocuments(t, tree, issue.Key), plan.ID)
	settleIssue(t, service, issue.Key)
	moving := requireBlockAsk(t, tree.handler, issue.Key, decisions, "moving")
	answerDecisionBlock(t, tree.handler, moving, "alice", []string{"East"}, "East.", nil)
	settleIssue(t, service, issue.Key)
	full := versionText(t, tree.database, decisions, latestVersion(t, tree.database, decisions).Number)
	specApproved := latestVersion(t, tree.database, issue.PrimaryArtifactID).Number
	seedExec(t, tree.database, "the spec's approved earlier design", `
		update artifact_versions set markdown = E'The previously approved design.\n'
		where artifact_id = $1::uuid and number = $2`, issue.PrimaryArtifactID, specApproved)
	seedExec(t, tree.database, "the spec's standing approval", `
		insert into artifact_reviews (artifact_id, version, state, actor)
		values ($1::uuid, $2, 'approved', '{"kind":"user","id":"alice"}')`, issue.PrimaryArtifactID, specApproved)
	decisionsApproved := latestVersion(t, tree.database, decisions).Number
	if !retired {
		seedExec(t, tree.database, "the decisions document's approved empty rendering", `
			update artifact_versions set markdown = E'# Decisions\n'
			where artifact_id = $1::uuid and number = $2`, decisions, decisionsApproved)
	}
	seedExec(t, tree.database, "the decisions document's standing approval", `
		insert into artifact_reviews (artifact_id, version, state, actor)
		values ($1::uuid, $2, 'approved', '{"kind":"user","id":"alice"}')`, decisions, decisionsApproved)
	if retired {
		retireTestDocument(t, tree.database, decisions)
	}
	latestText := full
	if retired {
		latestText += "\nRollback prose.\n"
	}
	requested := roomTermsSeedVersion(t, tree, decisions, latestText)
	shared := roomTermsSharedRequest(t, tree, issue.Key, decisions, issue.PrimaryArtifactID)
	for _, document := range present[2:] {
		if err := service.Evict(t.Context(), document.ID); err != nil {
			t.Fatal(err)
		}
		if err := docs.AppendStoredChangeForTest(t.Context(), tree.database, document.ID, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
			for _, child := range fragment.Children() {
				if block, ok := child.(*crdt.YXmlElement); ok && pmdoc.TypeWaitsOnPerson(block.NodeName) {
					block.SetAttributeValue(transaction, "selected", []any{"East"})
					block.SetAttributeValue(transaction, "answer", "East.")
					return nil
				}
			}
			return fmt.Errorf("present document %s holds no ask block", document.ID)
		}); err != nil {
			t.Fatal(err)
		}
		stored, err := docs.StoredTreeForTest(t.Context(), tree.database, document.ID)
		if err != nil {
			t.Fatal(err)
		}
		var selected, answer bool
		pmdoc.Walk(stored, func(node *pmdoc.Node) bool {
			if pmdoc.TypeWaitsOnPerson(node.Type) {
				values, _ := json.Marshal(node.Attrs.Block["selected"])
				selected = string(values) == `["East"]`
				answer = node.Attrs.Block["answer"] == "East."
				return false
			}
			return true
		})
		if !selected || !answer {
			t.Fatalf("present document %s lacks the stored selected/answer attributes before restore", document.ID)
		}
		markdown, err := pmdoc.Render(stored)
		if err != nil {
			t.Fatal(err)
		}
		roomTermsSeedVersion(t, tree, document.ID, markdown)
	}
	presentBefore := make([]int, len(present))
	for index, document := range present {
		presentBefore[index] = latestVersion(t, tree.database, document.ID).Number
		seedExec(t, tree.database, "the present document's standing approval", `
			insert into artifact_reviews (artifact_id, version, state, actor)
			values ($1::uuid, $2, 'approved', '{"kind":"user","id":"alice"}')`, document.ID, presentBefore[index])
	}
	selected := []string{issue.PrimaryArtifactID, decisions}
	for _, document := range present {
		selected = append(selected, document.ID)
	}
	hold := roomTermsHold(t, tree.database, tree.root)
	callStore, pid := oneConnectionStoreOn(t, tree.deps.Store.Pool.Config())
	step := docs.NewDecisionStep(callStore, "", nil)
	step.UseDocuments(service)
	type answer struct {
		pass docs.DecisionPass
		err  error
	}
	answered := make(chan answer, 1)
	var afterSeq int64
	if err := tree.database.Pool.QueryRow(t.Context(), `select coalesce(max(seq), 0) from events where issue_key = $1`, issue.Key).Scan(&afterSeq); err != nil {
		t.Fatal(err)
	}
	go func() {
		pass, err := step.RestoreAndConvert(t.Context(), "ACME", true, false)
		answered <- answer{pass, err}
	}()
	if response, early := storetest.WaitForQueuedBehind(t, hold, pid, answered); early {
		for _, left := range response.pass.Left {
			t.Logf("decisionLeft issue=%s reason=%v", left.Issue, left.Reason)
		}
		t.Fatalf("decisions restore answered before terms: %+v", response)
	}
	requireRoomTermsWait(t, tree.database, pid, tree.root)
	requireRoomTermsLocks(t, tree.database, pid, selected, excluded)
	if err := hold.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	response := testwait.Receive(t, "decisions restore after terms release", answered)
	got := roomTermsDecisionPass(t, response.pass, response.err)
	if got.Readings != 2 || got.Decisions != 1 || got.Dropped != 3 || got.OtherVersions != 4 ||
		len(got.Restored) != 1 || got.Restored[0].Ask != moving || !got.Retired || got.SpecApproval != "superseded" {
		t.Errorf("conversion = %+v, want two readings, one decision, three dropped sections, four present versions, one relocated ask, retired D and superseded S", got)
	}
	specFinal, decisionsCarried := specApproved+1, requested+1
	decisionsFinal := decisionsCarried
	if retired {
		decisionsFinal++
	}
	if got.SpecVersion != specFinal || got.DecisionsVersion != decisionsFinal {
		t.Errorf("versions S=%d D=%d, want S=%d D=%d", got.SpecVersion, got.DecisionsVersion, specFinal, decisionsFinal)
	}
	request := readBlockAsk(t, tree.handler, shared)
	if request.State != "answered" || request.Approval == nil || request.Answer == nil || request.Answer.User != "alice" {
		t.Fatalf("shared request = %+v, want answered by alice before later S version", request)
	}
	for _, expected := range []struct {
		id                 string
		version, requested int
	}{{decisions, decisionsCarried, requested}, {issue.PrimaryArtifactID, specApproved, specApproved}} {
		named := request.Approval.Document(expected.id)
		if named == nil || named.Version != expected.version || named.RequestedVersion != expected.requested {
			t.Errorf("request document %s = %+v, want version=%d requested=%d", expected.id, named, expected.version, expected.requested)
		}
	}
	reviews := documentReviews(t, tree.handler, decisions)
	if len(reviews) != 2 || reviews[0].Version != decisionsCarried || reviews[0].CarriesVersion == nil ||
		*reviews[0].CarriesVersion != decisionsApproved || reviews[0].AskID == nil || *reviews[0].AskID != shared {
		t.Errorf("decisions reviews = %+v, want exactly baseline v%d and shared-request carry to v%d", reviews, decisionsApproved, decisionsCarried)
	}
	if reviews := documentReviews(t, tree.handler, issue.PrimaryArtifactID); len(reviews) != 1 || reviews[0].Version != specApproved || reviews[0].CarriesVersion != nil {
		t.Errorf("spec reviews = %+v, want only original approval v%d", reviews, specApproved)
	}
	wantAccounting := 2
	if len(got.Superseded) != wantAccounting {
		t.Errorf("approval accounting = %+v, want %d superseded approvals", got.Superseded, wantAccounting)
	}
	for _, approval := range got.Superseded {
		switch approval.Document {
		case "dispatch://" + issue.Key + "/spec":
			if approval.Approval.ApprovedVersion != specApproved || approval.Approval.CarriesVersion != nil || len(approval.Asks) != 1 ||
				approval.Asks[0] != "dispatch://"+issue.Key+"/ask/"+moving {
				t.Errorf("spec approval accounting = %+v", approval)
			}
		case "dispatch://" + issue.Key + "/artifact/decisions-md":
			wantMoved := 0
			if retired {
				wantMoved = 1
			}
			if approval.Approval.ApprovedVersion != decisionsCarried || approval.Approval.CarriesVersion == nil ||
				*approval.Approval.CarriesVersion != decisionsApproved || len(approval.Asks) != wantMoved {
				t.Errorf("decisions approval accounting = %+v", approval)
			}
		default:
			t.Errorf("unexpected approval accounting: %+v", approval)
		}
	}
	moved := readBlockAsk(t, tree.handler, moving)
	if moved.State != "answered" || moved.BlockArtifact == nil || moved.BlockArtifact.ID != issue.PrimaryArtifactID || moved.BlockID == nil || *moved.BlockID != "moving" {
		t.Errorf("relocated ask = %+v, want answered at S#moving", moved)
	}
	specText := versionText(t, tree.database, issue.PrimaryArtifactID, specFinal)
	if !strings.Contains(specText, "#moving ") || !strings.Contains(specText, ":::decision") || !strings.Contains(specText, "The service writes the corpus once.") {
		t.Errorf("final S omitted restored ask or decision: %s", specText)
	}
	if text := versionText(t, tree.database, decisions, decisionsFinal); strings.TrimSpace(text) != "# Decisions" {
		t.Errorf("final D = %q, want only its title", text)
	}
	for index, document := range present {
		if ask := readBlockAsk(t, tree.handler, askIDs[index]); ask.BlockArtifact == nil || ask.BlockArtifact.ID != document.ID || ask.State != "answered" {
			t.Errorf("present ask %d moved or lost its answer: %+v", index, ask)
		}
		if version := latestVersion(t, tree.database, document.ID).Number; version != presentBefore[index]+1 {
			t.Errorf("present %d version=%d, want %d", index, version, presentBefore[index]+1)
		}
		text := versionText(t, tree.database, document.ID, presentBefore[index]+1)
		if strings.Contains(text, ":::reading") != (index < 2) || strings.Contains(text, " selected=") || strings.Contains(text, " answer=") {
			t.Errorf("present %d reading/attribute effects = %s", index, text)
		}
		reviews := documentReviews(t, tree.handler, document.ID)
		if len(reviews) != 2 || reviews[0].Version != presentBefore[index]+1 || reviews[0].CarriesVersion == nil ||
			*reviews[0].CarriesVersion != presentBefore[index] {
			t.Errorf("present %d approval carry = %+v, want v%d from v%d", index, reviews, presentBefore[index]+1, presentBefore[index])
		}
		t.Logf("decisionOracle present=%d version=%d markdown=%q", index, presentBefore[index]+1, text)
	}
	roomTermsDecisionEvents(t, tree, issue.Key, shared, decisions, issue.PrimaryArtifactID, present, presentBefore,
		afterSeq, decisionsCarried, decisionsFinal, specFinal, retired)
	t.Logf("decisionOracle retired=%t requestState=%s namedD=%d requestedD=%d namedS=%d approvedD=%d carriedD=%d finalD=%d finalS=%d restored=%d readings=%d decisions=%d dropped=%d otherVersions=%d superseded=%d spec=%q decisionsText=%q",
		retired, request.State, decisionsCarried, requested, specApproved, decisionsApproved, decisionsCarried, decisionsFinal, specFinal,
		len(got.Restored), got.Readings, got.Decisions, got.Dropped, got.OtherVersions, len(got.Superseded), specText, versionText(t, tree.database, decisions, decisionsFinal))
	trace.requireNoLaterRoom(t, pid)
}

func roomTermsDecisionEvents(t *testing.T, tree specFormTree, issue, request, decisions, spec string, present []model.Artifact, before []int,
	after int64, carried, finalD, finalS int, retired bool) {
	t.Helper()
	rows, err := tree.database.Pool.Query(t.Context(), `
		select type, payload from events where issue_key = $1 and seq > $2
		and (type in ('artifact.version', 'artifact.approved', 'document.retired') or
			(type in ('ask.edited', 'ask.answered') and payload->>'id' = $3))
		order by seq`, issue, after, request)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var kind string
		var raw []byte
		if err := rows.Scan(&kind, &raw); err != nil {
			t.Fatal(err)
		}
		var payload struct {
			ArtifactID string          `json:"artifact_id"`
			Artifact   model.Artifact  `json:"artifact"`
			Version    json.RawMessage `json:"version"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(kind, "ask.") {
			got = append(got, kind)
			continue
		}
		id := payload.ArtifactID
		if id == "" {
			id = payload.Artifact.ID
		}
		label := map[string]string{decisions: "D", spec: "S"}[id]
		for index, document := range present {
			if id == document.ID {
				label = fmt.Sprintf("P%d", index)
			}
		}
		number := 0
		if kind == "artifact.version" {
			var version model.Version
			if err := json.Unmarshal(payload.Version, &version); err != nil {
				t.Fatal(err)
			}
			number = version.Number
		} else if kind == "artifact.approved" {
			if err := json.Unmarshal(payload.Version, &number); err != nil {
				t.Fatal(err)
			}
		}
		got = append(got, fmt.Sprintf("%s:%s:%d", kind, label, number))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{"ask.edited", "ask.answered", fmt.Sprintf("artifact.approved:D:%d", carried), fmt.Sprintf("artifact.version:D:%d", carried)}
	if retired {
		want = append(want, fmt.Sprintf("artifact.version:D:%d", finalD))
	}
	want = append(want, fmt.Sprintf("artifact.version:S:%d", finalS))
	order := make([]int, len(present))
	for index := range order {
		order[index] = index
	}
	slices.SortFunc(order, func(left, right int) int { return strings.Compare(present[left].ID, present[right].ID) })
	for _, index := range order {
		want = append(want, fmt.Sprintf("artifact.approved:P%d:%d", index, before[index]+1),
			fmt.Sprintf("artifact.version:P%d:%d", index, before[index]+1))
	}
	want = append(want, "document.retired:D:0")
	t.Logf("decisionOracle events=%v", got)
	if !slices.Equal(got, want) {
		t.Errorf("per-version events = %v, want %v", got, want)
	}
}

func roomTermsSharedRequest(t *testing.T, tree specFormTree, issue, document, spec string) string {
	t.Helper()
	documents := []model.AskApprovalDocument{
		{ArtifactID: document, Name: "decisions.md", Version: latestVersion(t, tree.database, document).Number, RequestedVersion: latestVersion(t, tree.database, document).Number},
		{ArtifactID: spec, Name: "spec.md", Version: 1, RequestedVersion: 1},
	}
	approval, err := docs.EncodeApproval(&model.AskApproval{Documents: documents})
	if err != nil {
		t.Fatal(err)
	}
	var ask string
	if err := tree.database.Pool.QueryRow(t.Context(), `
		insert into asks (issue_key, author, question, options, urgency, kind, approval)
		values ($1, '{"kind":"session","id":"room-terms-editor"}', $2, '[{"label":"Approve"},{"label":"Request changes"}]', 'high', 'approval', $3)
		returning id::text`, issue, docs.ApprovalQuestion(documents, "Review both documents."), approval).Scan(&ask); err != nil {
		t.Fatal(err)
	}
	return ask
}

type roomTermsCall struct {
	tree  specFormTree
	run   func(http.Handler) *httptest.ResponseRecorder
	check func()
	rooms []string
}

func roomTermsApprovalCall(t *testing.T, path string) roomTermsCall {
	t.Helper()
	tree, _ := roomTermsTree(t)
	issue := createFormIssue(t, tree.handler, tree.root, "The approval caller "+path, carrySpec("Dispatch keeps each record."))
	call := roomTermsCall{tree: tree}
	artifact := issue.PrimaryArtifactID
	actor := sessionActor()
	named := func(handler http.Handler) *httptest.ResponseRecorder {
		return sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact+"/versions", map[string]any{"summary": "Name the saved text.", "actor": actor})
	}
	if path == "document-review" || path == "named-version-review" {
		call.run = func(handler http.Handler) *httptest.ResponseRecorder {
			url := "/api/v1/artifacts/" + artifact
			if path == "named-version-review" {
				url += "/versions/1"
			}
			return dispatchRequest(t, handler, http.MethodPost, url+"/reviews", map[string]any{"state": "approved"}, "alice")
		}
		call.check = func() {
			if got := readApproval(t, tree.handler, artifact).Approval; got == nil || got.State != "approved" {
				t.Fatalf("review produced no approval: %+v", got)
			}
		}
		return call
	}
	if path == "answered-approval-ask" {
		ask := requireFormRequestOpened(t, requestFormApproval(t, tree.handler, artifact, nil)).Ask
		call.run = func(handler http.Handler) *httptest.ResponseRecorder {
			return answerFormApproval(t, handler, ask.ID, docs.ApprovalOptionApprove, "")
		}
		call.check = func() {
			if got := readBlockAsk(t, tree.handler, ask.ID).State; got != "answered" {
				t.Fatalf("approval ask state %s", got)
			}
		}
		return call
	}
	if path == "move-under-root" {
		outside := createFormIssue(t, tree.handler, tree.outside, "Move destination is configured", "A document outside the root.")
		call.run = func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+outside.Key, map[string]any{"parent": tree.root}, "alice")
		}
		call.check = func() {
			var parent string
			if err := tree.database.Pool.QueryRow(t.Context(), `select parent_key from issues where key = $1`, outside.Key).Scan(&parent); err != nil || parent != tree.root {
				t.Fatalf("move parent %s: %v", parent, err)
			}
		}
		return call
	}
	if path == "root-term-list-carry" {
		document := uploadFormDocument(t, tree.handler, tree.root, "terms.md", termsMd(termLine("lease", leaseDefinition)))
		artifact = document.ID
		issue = formIssue{Key: tree.root, PrimaryArtifactID: artifact}
	}
	reviewDocument(t, tree.handler, artifact, "alice", "approved", "")
	call.rooms = []string{artifact}
	call.check = func() {
		reviews := documentReviews(t, tree.handler, artifact)
		if len(reviews) < 2 || reviews[0].CarriesVersion == nil || *reviews[0].CarriesVersion != 1 {
			t.Fatalf("caller %s produced no carried review: %+v", path, reviews)
		}
	}
	switch path {
	case "quoted-comment-anchor", "mark-id-comment-anchor", "anchored-ask-quote", "anchored-ask-mark-id":
		anchor := map[string]any{"artifact": artifact, "quote": "Dispatch keeps each record."}
		kind := docs.MarkComment
		if strings.HasPrefix(path, "anchored-ask") {
			kind = docs.MarkAsk
		}
		if strings.Contains(path, "mark-id") {
			writeBrowserMark(t, tree.database, documentServiceIn(t, tree.deps.Docs), artifact, docs.MarkSpec{
				Kind: kind, ID: "room-terms-mark", By: model.Actor{Kind: "user", ID: "alice"},
			}, "Dispatch keeps each record.")
			anchor = map[string]any{"artifact": artifact, "mark_id": "room-terms-mark"}
		}
		roomTermsOlderLatest(t, tree, artifact)
		call.run = func(handler http.Handler) *httptest.ResponseRecorder {
			if kind == docs.MarkAsk {
				return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{"question": "Keep this wording?", "anchor": anchor}, "alice")
			}
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Keep this wording.", "anchor": anchor}, "alice")
		}
	case "suggestion-acceptance":
		reviseDocument(t, tree.handler, artifact, "Dispatch keeps each record.", "Dispatch stores each record.", 2)
		created := dispatchRequest(t, tree.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": "Restore the approved wording.", "anchor": map[string]any{"artifact": artifact, "quote": "Dispatch stores each record."},
			"suggestion": map[string]any{"replace_with": "Dispatch keeps each record."},
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("suggestion = %d: %s", created.Code, created.Body.String())
		}
		comment := decodeBody[model.Comment](t, created)
		call.run = func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")
		}
	case "upload-carry", "root-term-list-carry":
		original := documentMarkdown(t, tree.handler, artifact)
		if path == "root-term-list-carry" {
			uploadFormDocument(t, tree.handler, issue.Key, "terms.md", original+"\nA temporary explanation.\n")
		} else {
			reviseDocument(t, tree.handler, artifact, "Dispatch keeps each record.", "Dispatch stores each record.", 2)
		}
		base := uploadBase(t, tree.handler, artifact)
		name := "spec.md"
		if path == "root-term-list-carry" {
			name = "terms.md"
		}
		call.run = func(handler http.Handler) *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{"name": name, "content": original, "precondition": base, "actor": actor})
		}
	case "rebuild-carry":
		original := documentMarkdown(t, tree.handler, artifact)
		reviseDocument(t, tree.handler, artifact, "Dispatch keeps each record.", "Dispatch stores each record.", 2)
		if affected := makeDocumentUnloadable(t, repairFixture{
			database: tree.database, documents: documentServiceIn(t, tree.deps.Docs),
		}, artifact); affected == 0 {
			t.Fatal("the rebuild fixture corrupted no stored update")
		}
		call.run = func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact+"/rebuild", map[string]any{"markdown": original}, "alice")
		}
	case "comment-delete-settlement-carry":
		const inserted = "Temporary inserted words. "
		reviseDocument(t, tree.handler, artifact, "Dispatch keeps each record.", inserted+"Dispatch keeps each record.", 2)
		writeBrowserMark(t, tree.database, documentServiceIn(t, tree.deps.Docs), artifact, docs.MarkSpec{
			Kind: docs.MarkSuggestion, ID: "m-del-insert", Attrs: browserSuggestionAttrs("m-del-insert", "user:alice", "insert"),
		}, inserted)
		created := dispatchRequest(t, tree.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": "Drop the inserted words.", "anchor": map[string]any{"artifact": artifact, "mark_id": "m-del-insert"}, "suggestion": map[string]string{"replace_with": inserted},
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("insert comment = %d: %s", created.Code, created.Body.String())
		}
		comment := decodeBody[model.Comment](t, created)
		call.run = func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodDelete, "/api/v1/comments/"+comment.ID, nil, "alice")
		}
	case "cross-root-request-carry":
		outside := createFormIssue(t, tree.handler, tree.outside, "Outside document naming a covered spec", "Outside spec text.")
		reviewDocument(t, tree.handler, outside.PrimaryArtifactID, "alice", "approved", "")
		reviseDocument(t, tree.handler, outside.PrimaryArtifactID, "Outside spec text.", "Temporary outside text.", 2)
		roomTermsSharedRequest(t, tree, outside.Key, outside.PrimaryArtifactID, artifact)
		artifact = outside.PrimaryArtifactID
		call.rooms = []string{artifact}
		call.check = func() {
			reviews := documentReviews(t, tree.handler, artifact)
			if len(reviews) < 2 || reviews[0].CarriesVersion == nil || *reviews[0].CarriesVersion != 1 {
				t.Fatalf("cross-root carry produced no review: %+v", reviews)
			}
		}
		call.run = func(handler http.Handler) *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits", map[string]any{
				"ops": []map[string]string{replaceOp("Temporary outside text.", "Outside spec text.")}, "actor": actor,
			})
		}
	case "edit-without-summary", "edit-with-summary":
		reviseDocument(t, tree.handler, artifact, "Dispatch keeps each record.", "Dispatch stores each record.", 2)
		call.run = func(handler http.Handler) *httptest.ResponseRecorder {
			body := map[string]any{"ops": []map[string]string{replaceOp("Dispatch stores each record.", "Dispatch keeps each record.")}, "actor": actor}
			if path == "edit-with-summary" {
				body["summary"] = "Restore the approved text."
			}
			return sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits", body)
		}
	default:
		call.run = named
	}
	return call
}

func TestEveryWriteThatTakesSpecTermsWaitsForItsRootsTerms(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		"document-review", "named-version-review", "answered-approval-ask", "parent-approval",
		"settlement-carry", "upload-carry", "named-version-carry", "rebuild-carry", "edit-without-summary", "edit-with-summary",
		"quoted-comment-anchor", "mark-id-comment-anchor", "comment-delete-settlement-carry",
		"root-term-list-carry", "cross-root-request-carry",
		"anchored-ask-quote", "anchored-ask-mark-id", "suggestion-acceptance",
		"patch-reopen-rule-off", "patch-reopen-rule-on", "status-writes-reopen", "status-change-reopen",
		"parent-status-boot-repair", "ask-repair-restore-follow", "decisions-step-restore-active", "decisions-step-restore-retired",
		"move-under-root",
		"backfill-block-ids-carry", "two-configured-roots-request-carry",
	} {
		t.Run(path, func(t *testing.T) {
			if path == "backfill-block-ids-carry" {
				runRoomTermsBackfill(t)
				return
			}
			if path == "two-configured-roots-request-carry" {
				runRoomTermsTwoRoots(t, false)
				return
			}
			if path == "settlement-carry" {
				runRoomTermsSettlement(t)
				return
			}
			if path == "parent-approval" {
				runRoomTermsParentApproval(t)
				return
			}
			if strings.Contains(path, "reopen") || path == "parent-status-boot-repair" || path == "ask-repair-restore-follow" || strings.HasPrefix(path, "decisions-step-restore-") {
				runRoomTermsCensusLifecycleRow(t, path)
				return
			}
			call := roomTermsApprovalCall(t, path)
			holder := roomTermsHold(t, call.tree.database, call.tree.root)
			handler, pid := oneConnectionHandler(t, call.tree.deps)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- call.run(handler) }()
			if response, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
				t.Fatalf("%s answered %d before terms: %s", path, response.Code, response.Body.String())
			}
			requireRoomTermsLocks(t, call.tree.database, pid, call.rooms, nil)
			requireRoomTermsWait(t, call.tree.database, pid, call.tree.root)
			if err := holder.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			response := testwait.Receive(t, path+" after terms release", answered)
			if response.Code < 200 || response.Code >= 300 {
				t.Fatalf("%s = %d: %s", path, response.Code, response.Body.String())
			}
			call.check()
		})
	}
	for _, path := range []string{"open-approval-request", "restore-without-carry", "read-only", "non-carrying-version"} {
		t.Run(path, func(t *testing.T) {
			tree, _ := roomTermsTree(t)
			issue := createFormIssue(t, tree.handler, tree.root, "No terms wait "+path, carrySpec("Dispatch keeps each record."))
			if path == "restore-without-carry" {
				requireFormRequestOpened(t, requestFormApproval(t, tree.handler, issue.PrimaryArtifactID, nil))
				setIssueStatus(t, tree.handler, issue.Key, "done")
			}
			holder := roomTermsHold(t, tree.database, tree.root)
			handler, pid := oneConnectionHandler(t, tree.deps)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				switch path {
				case "open-approval-request":
					answered <- requestFormApproval(t, handler, issue.PrimaryArtifactID, nil)
				case "restore-without-carry":
					answered <- roomTermsReopen(t, handler, tree.database, issue.Key, "PATCH")
				case "read-only":
					answered <- dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/spec-form", nil, "alice")
				case "non-carrying-version":
					answered <- sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/versions", map[string]any{"summary": "A version with no standing approval.", "actor": sessionActor()})
				}
			}()
			response, early := storetest.WaitForQueuedBehind(t, holder, pid, answered)
			if !early {
				_ = holder.Rollback(t.Context())
				_ = testwait.Receive(t, "the unexpectedly blocked non-taking write", answered)
				t.Fatal("non-taking path waited for terms")
			}
			if response.Code < 200 || response.Code >= 300 {
				t.Fatalf("%s = %d: %s", path, response.Code, response.Body.String())
			}
		})
	}
}

func TestAWriteUnderOneSpecRootWaitsOnNoOtherRootsTerms(t *testing.T) {
	t.Parallel()
	t.Run("two-configured-roots-unrelated-control", func(t *testing.T) { runRoomTermsTwoRoots(t, true) })
	for _, path := range []string{"document-review", "named-version-carry", "edit-with-summary", "move-under-root"} {
		t.Run(path, func(t *testing.T) {
			call := roomTermsApprovalCall(t, path)
			holder := roomTermsHold(t, call.tree.database, call.tree.outside)
			handler, pid := oneConnectionHandler(t, call.tree.deps)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- call.run(handler) }()
			response, early := storetest.WaitForQueuedBehind(t, holder, pid, answered)
			if !early {
				_ = holder.Rollback(t.Context())
				_ = testwait.Receive(t, "the unexpectedly blocked unrelated-root write", answered)
				t.Fatal("write waited for unrelated root terms")
			}
			if response.Code < 200 || response.Code >= 300 {
				t.Fatalf("%s = %d: %s", path, response.Code, response.Body.String())
			}
			call.check()
		})
	}
}

func roomTermsOlderLatest(t *testing.T, tree specFormTree, artifact string) {
	t.Helper()
	markdown := versionText(t, tree.database, artifact, latestVersion(t, tree.database, artifact).Number)
	roomTermsSeedVersion(t, tree, artifact, markdown+"\nA temporary explanation.\n")
}

func runRoomTermsParentApproval(t *testing.T) {
	t.Helper()
	f := newParentApprovalFixtureOn(t, testServerOptions{specRoots: brokerTestProject + "-1"})
	child := asOfIssue(t, f.rig.handler, map[string]any{
		"project": brokerTestProject, "title": "Read the archive title",
		"spec":   ":::requirement{#read-title}\nRead the title of each archive entry.\n:::\n",
		"parent": f.parent.Key, "assignee": "alice",
	})
	holder := roomTermsHold(t, f.rig.database, f.parent.Key)
	handler, pid := oneConnectionHandler(t, f.rig.deps)
	answered := make(chan *httptest.ResponseRecorder, 1)
	request := f.caller.presenting(t, http.MethodPost, "/api/v2/issues/"+child.Key+"/parent-approvals", parentApprovalOwnerToken, map[string]any{
		"spec_version": 1, "divides": map[string]string{"read-title": f.parentRequirementRef()},
	})
	go func() { response := httptest.NewRecorder(); handler.ServeHTTP(response, request); answered <- response }()
	if response, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("parent approval answered %d before terms: %s", response.Code, response.Body.String())
	}
	requireRoomTermsWait(t, f.rig.database, pid, f.parent.Key)
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	response := testwait.Receive(t, "parent approval after terms release", answered)
	if response.Code != http.StatusCreated {
		t.Fatalf("parent approval = %d: %s", response.Code, response.Body.String())
	}
	f.requireReview(t, child.PrimaryArtifactID, 1)
}

func runRoomTermsCensusLifecycleRow(t *testing.T, path string) {
	t.Helper()
	if strings.HasPrefix(path, "decisions-step-restore-") {
		runRoomTermsDecisionRestore(t, path == "decisions-step-restore-retired")
		return
	}
	options := testServerOptions{specRoots: "ACME-1", settle: time.Hour}
	if path != "patch-reopen-rule-off" {
		options.parentStatusRuleProjects = []string{"ACME"}
	}
	tree := newSpecFormTree(t, options)
	ancestor := roomTermsRestorableIssue(t, tree, tree.root, "Ancestor "+path)
	leaf := roomTermsRestorableIssue(t, tree, ancestor.issue.Key, "Leaf "+path)
	for _, issue := range []formIssue{leaf.issue, ancestor.issue} {
		setIssueStatus(t, tree.handler, issue.Key, "done")
	}
	followWork := leaf
	selected := append(leaf.rooms(), ancestor.rooms()...)
	excluded := []string{}
	if path == "patch-reopen-rule-off" || path == "ask-repair-restore-follow" {
		selected, excluded = leaf.rooms(), ancestor.rooms()
	}
	if path == "parent-status-boot-repair" {
		seedExec(t, tree.database, "open child for boot repair", `update issues set status='todo',closed_at=null where key=$1`, leaf.issue.Key)
		followWork = ancestor
		selected, excluded = ancestor.rooms(), leaf.rooms()
	}
	follow := roomTermsFollowingVersion(t, tree, followWork.carry.ID)
	holder := roomTermsHold(t, tree.database, tree.root)
	var pid uint32
	answered := make(chan *httptest.ResponseRecorder, 1)
	switch path {
	case "parent-status-boot-repair":
		callStore, backend := oneConnectionStoreOn(t, tree.deps.Store.Pool.Config())
		pid = backend
		deps := tree.deps
		deps.Store = callStore
		go func() {
			response := httptest.NewRecorder()
			if err := RunParentStatusRepairAtBoot(t.Context(), deps); err != nil {
				response.Code = 500
				_, _ = fmt.Fprint(response, err)
			} else {
				response.Code = 200
			}
			answered <- response
		}()
	case "ask-repair-restore-follow":
		seedExec(t, tree.database, "open issue for ask repair", `update issues set status='todo',closed_at=null where key=$1`, leaf.issue.Key)
		appendIssueEvent(t, repairFixture{database: tree.database, deps: tree.deps}, leaf.issue.Key, "issue.updated", "todo", model.Actor{Kind: "user", ID: "alice"})
		handler, backend := roomTermsRepairHandler(t, tree.deps)
		pid = backend
		go func() {
			answered <- dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+leaf.issue.Key+"/_test/ask-repair", nil, "alice")
		}()
	default:
		door := "PATCH"
		if path == "status-writes-reopen" {
			door = "status-writes"
		}
		if path == "status-change-reopen" {
			door = "status-change"
		}
		handler, backend := oneConnectionHandler(t, tree.deps)
		pid = backend
		go func() { answered <- roomTermsReopen(t, handler, tree.database, leaf.issue.Key, door) }()
	}
	if response, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("%s answered %d before terms: %s", path, response.Code, response.Body.String())
	}
	requireRoomTermsWait(t, tree.database, pid, tree.root)
	requireRoomTermsLocks(t, tree.database, pid, selected, excluded)
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	response := testwait.Receive(t, path+" after terms release", answered)
	if response.Code < 200 || response.Code >= 300 {
		t.Fatalf("%s = %d: %s", path, response.Code, response.Body.String())
	}
	restored := []roomTermsRestoration{leaf, ancestor}
	if path == "patch-reopen-rule-off" || path == "ask-repair-restore-follow" {
		restored = []roomTermsRestoration{leaf}
	}
	if path == "parent-status-boot-repair" {
		restored = []roomTermsRestoration{ancestor}
	}
	for _, work := range restored {
		var state string
		if err := tree.database.Pool.QueryRow(t.Context(), `select status from issues where key=$1`, work.issue.Key).Scan(&state); err != nil || state == "done" {
			t.Errorf("restored issue %s after %s = %s: %v", work.issue.Key, path, state, err)
		}
		work.require(t, tree)
	}
	if path == "ask-repair-restore-follow" {
		if opened := decodeBody[askRepairHookAnswer](t, response).Opened; !slices.Equal(opened, []string{leaf.ask}) {
			t.Errorf("repair opened %v, want %s", opened, leaf.ask)
		}
	}
	follow.require(t, tree)
}

func runRoomTermsSettlement(t *testing.T) {
	t.Helper()
	tree, trace := roomTermsTree(t)
	issue := createFormIssue(t, tree.handler, tree.root, "Settlement under configured root", carrySpec("Dispatch keeps each record."))
	artifact := issue.PrimaryArtifactID
	reviewDocument(t, tree.handler, artifact, "alice", "approved", "")
	reviseDocument(t, tree.handler, artifact, "Dispatch keeps each record.", "Dispatch stores each record.", 2)
	if err := tree.deps.Docs.Evict(t.Context(), artifact); err != nil {
		t.Fatal(err)
	}
	callStore, pid := oneConnectionStoreOn(t, tree.deps.Store.Pool.Config())
	documents := docs.New(docs.Deps{Store: callStore, Events: tree.deps.Events, Identity: headerIdentity(callStore), Origins: testOrigins, Settle: time.Hour})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
	if _, err := NewSpecForm(tree.root, testOrigins, documents); err != nil {
		t.Fatal(err)
	}
	peer := connectBrowserPeer(t, documents, artifact)
	testcleanup.Add(t, peer.close)
	peer.edit(t, func(node *pmdoc.Node) error {
		if !replaceInTextRun(node, "Dispatch stores each record.", "Dispatch keeps each record.") {
			return fmt.Errorf("the browser found no replacement target")
		}
		return nil
	})
	peer.barrier(t)
	holder := roomTermsHold(t, tree.database, tree.root)
	answered := make(chan error, 1)
	go func() { answered <- documents.SettleIssueDocuments(t.Context(), issue.Key) }()
	if err, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("settlement answered before terms: %v", err)
	}
	requireRoomTermsWait(t, tree.database, pid, tree.root)
	requireRoomTermsLocks(t, tree.database, pid, []string{artifact}, nil)
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "settlement after terms release", answered); err != nil {
		t.Fatal(err)
	}
	reviews := documentReviews(t, tree.handler, artifact)
	if len(reviews) != 2 || reviews[0].Version != 3 || reviews[0].CarriesVersion == nil || *reviews[0].CarriesVersion != 1 {
		t.Fatalf("settlement carried no approval to v3 from v1: %+v", reviews)
	}
	if got := versionText(t, tree.database, artifact, 3); got != versionText(t, tree.database, artifact, 1) {
		t.Errorf("settlement did not retain the browser's approved wording: %s", got)
	}
	trace.requireNoLaterRoom(t, pid)
}

func runRoomTermsBackfill(t *testing.T) {
	t.Helper()
	tree, _ := roomTermsTree(t)
	service := documentServiceIn(t, tree.deps.Docs)
	issue := createFormIssue(t, tree.handler, tree.root, "Backfill carries an unsettled answer", closeDecision)
	settleIssue(t, service, issue.Key)
	askID := requireBlockAsk(t, tree.handler, issue.Key, issue.PrimaryArtifactID, "close-decision")
	reviewDocument(t, tree.handler, issue.PrimaryArtifactID, "alice", "approved", "")
	tx, err := tree.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	joined, ledger := service.Join(t.Context(), tx)
	defer ledger.Discard()
	at := time.Now().UTC()
	alice := model.Actor{Kind: "user", ID: "alice"}
	change := asks.Answered(model.AskAnswer{User: "alice", Selected: []string{"Yes"}, At: at})
	change.Who, change.At = alice, at
	answeredAsk, err := asks.Settle(joined, tx, askID, change)
	if err != nil {
		_ = tx.Rollback(t.Context())
		t.Fatal(err)
	}
	block := "close-decision"
	answeredAsk.BlockID, answeredAsk.BlockArtifactID = &block, &issue.PrimaryArtifactID
	if err := service.KeepAskBlockInStep(joined, answeredAsk, alice); err != nil {
		_ = tx.Rollback(t.Context())
		t.Fatal(err)
	}
	if err := ledger.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	peer := connectBrowserPeer(t, service, issue.PrimaryArtifactID)
	testcleanup.Add(t, peer.close)
	peer.edit(t, func(tree *pmdoc.Node) error {
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.Type == "paragraph" {
				node.Attrs.BlockID = pmdoc.Attr[string]{}
			}
			return true
		})
		return nil
	})
	peer.barrier(t)
	if err := service.Quiesce(t.Context()); err != nil {
		t.Fatal(err)
	}
	var owed int
	if err := tree.database.Pool.QueryRow(t.Context(), `select count(*) from doc_settlements_pending where artifact_id = $1`, issue.PrimaryArtifactID).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	approved := latestVersion(t, tree.database, issue.PrimaryArtifactID).Number
	if owed != 1 {
		t.Fatalf("backfill fixture owes %d settlements, want one unanswered version", owed)
	}
	callStore, pid := oneConnectionStoreOn(t, tree.deps.Store.Pool.Config())
	backfill := docs.New(docs.Deps{Store: callStore, Events: tree.deps.Events, Identity: headerIdentity(callStore), Origins: testOrigins, Settle: time.Hour})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), backfill) })
	if _, err := NewSpecForm(tree.root, testOrigins, backfill); err != nil {
		t.Fatal(err)
	}
	holder := roomTermsHold(t, tree.database, tree.root)
	type result struct {
		reports []docs.BlockIDBackfill
		err     error
	}
	done := make(chan result, 1)
	go func() {
		reports, err := backfill.BackfillBlockIDs(t.Context())
		if err == nil {
			err = backfill.Shutdown(t.Context())
		}
		done <- result{reports, err}
	}()
	if response, early := storetest.WaitForQueuedBehind(t, holder, pid, done); early {
		t.Fatalf("backfill answered before terms: %+v", response)
	}
	requireRoomTermsWait(t, tree.database, pid, tree.root)
	requireRoomTermsLocks(t, tree.database, pid, []string{issue.PrimaryArtifactID}, nil)
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	response := testwait.Receive(t, "backfill after terms release", done)
	if response.err != nil {
		t.Fatal(response.err)
	}
	stamped := false
	for _, report := range response.reports {
		if report.Err != nil {
			t.Error(report.Err)
		}
		if report.ArtifactID == issue.PrimaryArtifactID {
			stamped = report.Stamped > 0 && report.Skipped == "" && report.Err == nil
		}
	}
	if !stamped {
		t.Errorf("backfill did not stamp the selected document: %+v", response.reports)
	}
	reviews := documentReviews(t, tree.handler, issue.PrimaryArtifactID)
	if len(reviews) != 2 || reviews[0].Version != approved+1 || reviews[0].CarriesVersion == nil || *reviews[0].CarriesVersion != approved {
		t.Fatalf("backfill lifecycle carried no approval from v%d to v%d: %+v", approved, approved+1, reviews)
	}
}

func runRoomTermsTwoRoots(t *testing.T, unrelated bool) {
	t.Helper()
	tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1,ACME-2,ACME-3", settle: time.Hour})
	third := createFormIssue(t, tree.handler, "", "An unrelated configured root", "Third root.\n")
	if third.Key != "ACME-3" {
		t.Fatalf("third root = %s", third.Key)
	}
	first := createFormIssue(t, tree.handler, tree.root, "Covered named document", carrySpec("Dispatch keeps each record."))
	second := createFormIssue(t, tree.handler, tree.outside, "Other-root carrying document", carrySpec("Dispatch stores each reply."))
	reviewDocument(t, tree.handler, first.PrimaryArtifactID, "alice", "approved", "")
	reviewDocument(t, tree.handler, second.PrimaryArtifactID, "alice", "approved", "")
	reviseDocument(t, tree.handler, second.PrimaryArtifactID, "Dispatch stores each reply.", "Dispatch deletes each reply.", 2)
	request := roomTermsSharedRequest(t, tree, second.Key, second.PrimaryArtifactID, first.PrimaryArtifactID)
	root := tree.root
	if unrelated {
		root = third.Key
	}
	holder := roomTermsHold(t, tree.database, root)
	handler, pid := oneConnectionHandler(t, tree.deps)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+second.PrimaryArtifactID+"/edits", map[string]any{
			"ops": []map[string]string{replaceOp("Dispatch deletes each reply.", "Dispatch stores each reply.")}, "actor": sessionActor(),
		})
	}()
	response, early := storetest.WaitForQueuedBehind(t, holder, pid, done)
	if unrelated {
		if !early {
			_ = holder.Rollback(t.Context())
			_ = testwait.Receive(t, "incorrect unrelated-root wait", done)
			t.Fatal("write waited for third root")
		}
	} else {
		if early {
			t.Fatalf("two-root carry answered %d before approval-named root terms: %s", response.Code, response.Body.String())
		}
		requireRoomTermsWait(t, tree.database, pid, root)
		requireRoomTermsLocks(t, tree.database, pid, []string{second.PrimaryArtifactID}, nil)
		if err := holder.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		response = testwait.Receive(t, "two-root carry after named-root release", done)
	}
	if response.Code != http.StatusOK {
		t.Fatalf("two-root carry = %d: %s", response.Code, response.Body.String())
	}
	if got := readBlockAsk(t, tree.handler, request).State; got != "answered" {
		t.Errorf("two-root request state=%s", got)
	}
	reviews := documentReviews(t, tree.handler, second.PrimaryArtifactID)
	if len(reviews) < 2 || reviews[0].CarriesVersion == nil {
		t.Fatalf("two-root carry wrote no review: %+v", reviews)
	}
}
