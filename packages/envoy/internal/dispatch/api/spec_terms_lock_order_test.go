package api

import (
	"context"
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

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
}

func (r *roomTermsTrace) record(conn *pgx.Conn, sql string, args []any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statements = append(r.statements, roomTermsStatement{pid: conn.PgConn().PID(), sql: sql, args: slices.Clone(args)})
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
	for _, statement := range r.statements {
		if statement.pid != pid {
			continue
		}
		if strings.Contains(statement.sql, "pg_advisory_xact_lock(hashtext('spec-terms:'") {
			terms = true
		}
		if terms && strings.Contains(statement.sql, "pg_advisory_xact_lock(hashtext($1))") {
			t.Errorf("backend %d took a room after terms: %s %v", pid, statement.sql, statement.args)
		}
	}
	if !terms {
		t.Fatal("the operation never sent its terms lock")
	}
}

func roomTermsTree(t *testing.T) (specFormTree, *roomTermsTrace) {
	t.Helper()
	trace := &roomTermsTrace{}
	database := storetest.Open(t)
	traced := storetest.TracedStore(t, database, trace)
	tree := newSpecFormTree(t, testServerOptions{store: traced, specRoots: "ACME-1", parentStatusRuleProjects: []string{"ACME"}, settle: time.Hour, documentSocket: true})
	return tree, trace
}

func roomTermsFollowingVersion(t *testing.T, tree specFormTree, artifact string) {
	t.Helper()
	seedExec(t, tree.database, "the standing approval", `
		insert into artifact_reviews (artifact_id, version, state, actor)
		values ($1::uuid, 1, 'approved', '{"kind":"user","id":"alice"}')`, artifact)
	seedExec(t, tree.database, "the equivalent version written while closed", `
		insert into artifact_versions (artifact_id, number, markdown, authors, doc_update_version)
		select artifact_id, (select max(number) + 1 from artifact_versions where artifact_id = $1::uuid), markdown, authors,
		       coalesce((select max(version) from doc_updates where artifact_id = $1::uuid), 0)
		from artifact_versions where artifact_id = $1::uuid and number = 1`, artifact)
	seedExec(t, tree.database, "the closed edit source", `
		insert into doc_closed_edit_sources (artifact_id, last_actor)
		values ($1::uuid, '{"kind":"session","id":"room-terms-editor"}')
		on conflict (artifact_id) do update set last_actor = excluded.last_actor`, artifact)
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
			if err := database.Pool.QueryRow(t.Context(), `
				select exists (select from pg_locks
				where pid = $1 and locktype = 'advisory' and granted and mode = 'ExclusiveLock'
				and classid = case when hashtext($2)::bigint < 0 then 4294967295::oid else 0::oid end
				and objid = ((hashtext($2)::bigint & 4294967295)::oid) and objsubid = 1)`, pid, room).Scan(&held); err != nil {
				t.Fatal(err)
			}
			if held != set.held {
				t.Errorf("backend %d granted room %s = %t, want %t before terms", pid, room, held, set.held)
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

func TestReopenAcquiresEveryLaterRoomBeforeSpecTerms(t *testing.T) {
	t.Parallel()
	for _, door := range []string{"PATCH", "status-writes", "status-change", "boot"} {
		t.Run(door, func(t *testing.T) {
			tree, trace := roomTermsTree(t)
			zero := createFormIssue(t, tree.handler, tree.root, "No withdrawn question", "No question here.")
			ancestor := createFormIssue(t, tree.handler, zero.Key, "Ancestor with restoration work", closeDecision)
			leaf := createFormIssue(t, tree.handler, ancestor.Key, "Requested restoration", closeDecision)
			settleIssue(t, documentServiceIn(t, tree.deps.Docs), ancestor.Key)
			settleIssue(t, documentServiceIn(t, tree.deps.Docs), leaf.Key)
			notes := uploadFormDocument(t, tree.handler, ancestor.Key, "notes.md", closeDecision)
			settleIssue(t, documentServiceIn(t, tree.deps.Docs), ancestor.Key)
			retired := uploadFormDocument(t, tree.handler, ancestor.Key, "retired.md", "Retired text.")
			peer := connectBrowserPeer(t, documentServiceIn(t, tree.deps.Docs), notes.ID)
			if door == "PATCH" {
				peer.appendParagraph(t, "Live browser text survives restoration.")
				peer.barrier(t)
			}
			deleted := uploadFormDocument(t, tree.handler, ancestor.Key, "deleted.md", "Deleted text.")
			retireTestDocument(t, tree.database, retired.ID)
			seedExec(t, tree.database, "the deleted document", `insert into artifact_deletions (artifact_id, deleted_at) values ($1::uuid, now())`, deleted.ID)
			for _, issue := range []formIssue{leaf, ancestor, zero} {
				setIssueStatus(t, tree.handler, issue.Key, "done")
			}
			roomTermsFollowingVersion(t, tree, leaf.PrimaryArtifactID)
			selected := []string{leaf.PrimaryArtifactID, ancestor.PrimaryArtifactID, notes.ID}
			excluded := []string{zero.PrimaryArtifactID, retired.ID, deleted.ID}
			holder := roomTermsHold(t, tree.database, tree.root)
			var pid uint32
			answered := make(chan *httptest.ResponseRecorder, 1)
			if door == "boot" {
				seedExec(t, tree.database, "an open descendant for boot repair", `update issues set status = 'todo', closed_at = null where key = $1`, leaf.Key)
				roomTermsFollowingVersion(t, tree, ancestor.PrimaryArtifactID)
				selected = []string{ancestor.PrimaryArtifactID, notes.ID}
				excluded = append(excluded, leaf.PrimaryArtifactID)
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
			} else {
				handler, backend := oneConnectionHandler(t, tree.deps)
				pid = backend
				go func() { answered <- roomTermsReopen(t, handler, tree.database, leaf.Key, door) }()
			}
			if response, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
				t.Fatalf("reopen answered %d before terms: %s", response.Code, response.Body.String())
			}
			requireRoomTermsLocks(t, tree.database, pid, selected, excluded)
			if err := holder.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			response := testwait.Receive(t, "reopen after terms release", answered)
			if response.Code != http.StatusOK {
				t.Fatalf("reopen = %d: %s", response.Code, response.Body.String())
			}
			for _, issue := range []formIssue{zero, ancestor, leaf} {
				var status string
				if err := tree.database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, issue.Key).Scan(&status); err != nil {
					t.Fatal(err)
				}
				if status == "done" {
					t.Errorf("%s stayed done", issue.Key)
				}
			}
			var withdrawn int
			if err := tree.database.Pool.QueryRow(t.Context(), `select count(*) from asks a where issue_key = $1 and `+withdrawnAsk, ancestor.Key).Scan(&withdrawn); err != nil {
				t.Fatal(err)
			}
			if withdrawn != 0 {
				t.Errorf("ancestor retained %d withdrawn asks", withdrawn)
			}
			trace.requireNoLaterRoom(t, pid)
			if got := documentMarkdown(t, tree.handler, notes.ID); !strings.Contains(got, `state="open"`) {
				t.Errorf("the copied ask outside its direct block location was not restored: %s", got)
			}
			if door == "PATCH" && !strings.Contains(documentMarkdown(t, tree.handler, notes.ID), "Live browser text survives restoration.") {
				t.Error("the reopen lost live browser text from its copied-ask document")
			}
		})
	}
}

func TestAskRepairAcquiresEveryLaterRoomBeforeSpecTerms(t *testing.T) {
	t.Parallel()
	tree, trace := roomTermsTree(t)
	issue := createFormIssue(t, tree.handler, tree.root, "Repair the withdrawn question", closeDecision)
	notes := uploadFormDocument(t, tree.handler, issue.Key, "notes.md", "Other active document.")
	setIssueStatus(t, tree.handler, issue.Key, "done")
	roomTermsFollowingVersion(t, tree, issue.PrimaryArtifactID)
	seedExec(t, tree.database, "the older build's reopen", `update issues set status = 'todo', closed_at = null where key = $1`, issue.Key)
	appendIssueEvent(t, repairFixture{database: tree.database, deps: tree.deps}, issue.Key, "issue.updated", "todo", model.Actor{Kind: "user", ID: "alice"})
	holder := roomTermsHold(t, tree.database, tree.root)
	handler, pid := oneConnectionHandler(t, tree.deps)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/~test/ask-repair", nil, "alice")
	}()
	if response, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("repair answered %d before terms: %s", response.Code, response.Body.String())
	}
	requireRoomTermsLocks(t, tree.database, pid, []string{issue.PrimaryArtifactID, notes.ID}, nil)
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	response := testwait.Receive(t, "ask repair after terms release", answered)
	if response.Code != http.StatusOK {
		t.Fatalf("repair = %d: %s", response.Code, response.Body.String())
	}
	if len(decodeBody[askRepairHookAnswer](t, response).Opened) == 0 {
		t.Fatal("repair restored no question")
	}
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
						return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/~test/ask-repair", nil, "alice")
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
			tree, trace := roomTermsTree(t)
			issue := createFormIssue(t, tree.handler, tree.root, "Restore decisions and present asks", "The store holds the corpus.\n")
			service := documentServiceIn(t, tree.deps.Docs)
			var present []model.Artifact
			var asks []string
			for index := range 2 {
				block := fmt.Sprintf("present-%d", index)
				question := fmt.Sprintf("Which region for reader %d?", index)
				document := uploadFormDocument(t, tree.handler, issue.Key, fmt.Sprintf("reader-%d.md", index),
					fmt.Sprintf(":::ask{#%s urgency=\"med\" multiple=\"false\"}\n%s\n\n- East: Near.\n- West: Far.\n:::\n", block, question))
				settleIssue(t, service, issue.Key)
				ask := requireBlockAsk(t, tree.handler, issue.Key, document.ID, block)
				answerDecisionBlock(t, tree.handler, ask, "alice", []string{"East"}, "East.", nil)
				present, asks = append(present, document), append(asks, ask)
			}
			decisions := seedDecisionsDocument(t, tree.database, service, issue.Key,
				"# Decisions\n\n## First reading\n\nWe read the answer as the east region. Decided in dispatch://"+issue.Key+"/ask/"+asks[0]+".\n\n"+
					"## Second reading\n\nWe read the answer as a region near the reader. Decided in dispatch://"+issue.Key+"/ask/"+asks[1]+".\n\n"+
					"## A changed decision\n\nThe service writes the corpus once.\n")
			plan := uploadFormDocument(t, tree.handler, issue.Key, "plan.md", "No waiting blocks here.\n")
			settleIssue(t, service, issue.Key)
			seedExec(t, tree.database, "the spec's standing approval", `insert into artifact_reviews (artifact_id, version, state, actor)
				select $1::uuid, max(number), 'approved', '{"kind":"user","id":"alice"}' from artifact_versions where artifact_id = $1::uuid`, issue.PrimaryArtifactID)
			seedExec(t, tree.database, "the decisions document's standing approval", `insert into artifact_reviews (artifact_id, version, state, actor)
				select $1::uuid, max(number), 'approved', '{"kind":"user","id":"alice"}' from artifact_versions where artifact_id = $1::uuid`, decisions)
			seedExec(t, tree.database, "the spec's approved earlier design", `
				update artifact_versions set markdown = E'The previously approved design.\n' where artifact_id = $1::uuid and number = 1`, issue.PrimaryArtifactID)
			var shared string
			if !retired {
				seedExec(t, tree.database, "the active decisions document's full unapproved version", `
					insert into artifact_versions (artifact_id, number, markdown, authors, doc_update_version)
					select artifact_id, number + 1, markdown, authors, doc_update_version
					from artifact_versions where artifact_id = $1::uuid order by number desc limit 1`, decisions)
				seedExec(t, tree.database, "the active decisions document's approved empty rendering", `
					update artifact_versions set markdown = E'# Decisions\n' where artifact_id = $1::uuid and number = 1`, decisions)
				shared = roomTermsSharedRequest(t, tree, issue.Key, decisions, issue.PrimaryArtifactID)
			}
			if retired {
				retireTestDocument(t, tree.database, decisions)
				seedExec(t, tree.database, "a rollback version above the retirement mark", `
					insert into artifact_versions (artifact_id, number, markdown, authors, doc_update_version)
					select artifact_id, number + 1, markdown || E'\nRollback prose.\n', authors, doc_update_version
					from artifact_versions where artifact_id = $1::uuid order by number desc limit 1`, decisions)
				shared = roomTermsSharedRequest(t, tree, issue.Key, decisions, issue.PrimaryArtifactID)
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
				t.Fatalf("decisions restore answered before terms: %+v", response)
			}
			requireRoomTermsLocks(t, tree.database, pid, []string{issue.PrimaryArtifactID, decisions, present[0].ID, present[1].ID}, []string{plan.ID})
			if err := hold.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			response := testwait.Receive(t, "decisions restore after terms release", answered)
			if response.err != nil || len(response.pass.Failed) != 0 || len(response.pass.Done) != 1 {
				t.Fatalf("restore = %+v, %v", response.pass, response.err)
			}
			if got := response.pass.Done[0]; got.Readings != 2 || got.Decisions != 1 || got.OtherVersions != 2 || got.SpecApproval != "superseded" {
				t.Errorf("conversion = %+v, want two readings, one decision, two present documents and the spec's approval superseded", got)
			}
			request := readBlockAsk(t, tree.handler, shared)
			if request.State != "answered" || request.Approval == nil {
				t.Fatalf("shared request = %+v, want answered before the later unapproved spec version", request)
			}
			if named := request.Approval.Document(issue.PrimaryArtifactID); named == nil || named.Version != 1 {
				t.Errorf("shared request no longer names approved spec v1: %+v", request.Approval)
			}
			var edited, answeredAt, carried, versioned int64
			if err := tree.database.Pool.QueryRow(t.Context(), `
				select coalesce(min(seq) filter (where type = 'ask.edited' and payload->>'id' = $2), 0),
				       coalesce(min(seq) filter (where type = 'ask.answered' and payload->>'id' = $2), 0),
				       coalesce(min(seq) filter (where type = 'artifact.approved' and payload->>'artifact_id' = $3), 0),
				       coalesce(min(seq) filter (where type = 'artifact.version' and payload->>'artifact_id' = $3), 0)
				from events where issue_key = $1 and seq > $4`, issue.Key, shared, decisions, afterSeq).Scan(&edited, &answeredAt, &carried, &versioned); err != nil {
				t.Fatal(err)
			}
			if edited == 0 || answeredAt <= edited || carried <= answeredAt || versioned <= carried {
				t.Errorf("preliminary approval event order edited=%d answered=%d carried=%d version=%d, want edited < answered < carried < version", edited, answeredAt, carried, versioned)
			}
			for _, document := range present {
				if got := documentMarkdown(t, tree.handler, document.ID); !strings.Contains(got, ":::reading") {
					t.Errorf("present document %s has no converted reading: %s", document.ID, got)
				}
			}
			trace.requireNoLaterRoom(t, pid)
		})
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
		if err := documentServiceIn(t, tree.deps.Docs).InjectSchemaInvalidForTest(t.Context(), artifact); err != nil {
			t.Fatal(err)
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
	case "settlement-carry":
		reviseDocument(t, tree.handler, artifact, "Dispatch keeps each record.", "Dispatch stores each record.", 2)
		replaceTextAsABrowserDoes(t, documentServiceIn(t, tree.deps.Docs), artifact, "Dispatch stores each record.", "Dispatch keeps each record.")
		call.run = func(_ http.Handler) *httptest.ResponseRecorder {
			response := httptest.NewRecorder()
			if err := documentServiceIn(t, tree.deps.Docs).SettleIssueDocuments(t.Context(), issue.Key); err != nil {
				response.Code = 500
				_, _ = fmt.Fprint(response, err)
			} else {
				response.Code = 200
			}
			return response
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
	seedExec(t, tree.database, "an older unapproved rendering", `
		insert into artifact_versions (artifact_id, number, markdown, authors, doc_update_version)
		select artifact_id, number + 1, markdown || E'\nA temporary explanation.\n', authors, doc_update_version
		from artifact_versions where artifact_id = $1::uuid order by number desc limit 1`, artifact)
}

func runRoomTermsParentApproval(t *testing.T) {
	t.Helper()
	f := newParentApprovalFixtureOn(t, testServerOptions{specRoots: brokerTestProject + "-1"})
	child := f.child(t, f.parentRequirementRef())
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
	options := testServerOptions{specRoots: "ACME-1", settle: time.Hour}
	if path != "patch-reopen-rule-off" {
		options.parentStatusRuleProjects = []string{"ACME"}
	}
	tree := newSpecFormTree(t, options)
	if strings.HasPrefix(path, "decisions-step-restore-") {
		retired := path == "decisions-step-restore-retired"
		issue := createFormIssue(t, tree.handler, tree.root, "Census decisions "+path, "The store holds the corpus.\n")
		service := documentServiceIn(t, tree.deps.Docs)
		decisions := seedDecisionsDocument(t, tree.database, service, issue.Key, "# Decisions\n\n## Census decision\n\nThe service writes once.\n")
		settleIssue(t, service, issue.Key)
		seedExec(t, tree.database, "decisions standing approval", `insert into artifact_reviews (artifact_id,version,state,actor)
			select $1::uuid,max(number),'approved','{"kind":"user","id":"alice"}' from artifact_versions where artifact_id=$1::uuid`, decisions)
		if retired {
			retireTestDocument(t, tree.database, decisions)
			seedExec(t, tree.database, "rollback edit above retirement", `insert into artifact_versions (artifact_id,number,markdown,authors,doc_update_version)
				select artifact_id,number+1,markdown||E'\nRollback prose.\n',authors,doc_update_version from artifact_versions where artifact_id=$1::uuid order by number desc limit 1`, decisions)
		} else {
			roomTermsOlderLatest(t, tree, decisions)
			seedExec(t, tree.database, "approved empty decisions rendering", `update artifact_versions set markdown=E'# Decisions\n' where artifact_id=$1::uuid and number=1`, decisions)
		}
		holder := roomTermsHold(t, tree.database, tree.root)
		callStore, pid := oneConnectionStoreOn(t, tree.deps.Store.Pool.Config())
		step := docs.NewDecisionStep(callStore, "", nil)
		step.UseDocuments(service)
		type answer struct {
			pass docs.DecisionPass
			err  error
		}
		answered := make(chan answer, 1)
		go func() {
			pass, err := step.RestoreAndConvert(t.Context(), "ACME", true, false)
			answered <- answer{pass, err}
		}()
		if response, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
			t.Fatalf("%s answered before terms: %+v", path, response)
		}
		requireRoomTermsLocks(t, tree.database, pid, []string{issue.PrimaryArtifactID, decisions}, nil)
		if err := holder.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		response := testwait.Receive(t, path+" after terms release", answered)
		if response.err != nil || len(response.pass.Failed) != 0 || len(response.pass.Done) != 1 {
			t.Fatalf("%s = %+v, %v", path, response.pass, response.err)
		}
		if response.pass.Done[0].Decisions != 1 {
			t.Errorf("%s converted %+v, want one decision", path, response.pass.Done[0])
		}
		return
	}
	ancestor := createFormIssue(t, tree.handler, tree.root, "Ancestor "+path, closeDecision)
	leaf := createFormIssue(t, tree.handler, ancestor.Key, "Leaf "+path, closeDecision)
	notes := uploadFormDocument(t, tree.handler, ancestor.Key, "notes.md", "Active extra doc.")
	for _, issue := range []formIssue{leaf, ancestor} {
		setIssueStatus(t, tree.handler, issue.Key, "done")
	}
	roomTermsFollowingVersion(t, tree, leaf.PrimaryArtifactID)
	selected := []string{leaf.PrimaryArtifactID, ancestor.PrimaryArtifactID, notes.ID}
	if path == "patch-reopen-rule-off" || path == "ask-repair-restore-follow" {
		selected = []string{leaf.PrimaryArtifactID}
	}
	holder := roomTermsHold(t, tree.database, tree.root)
	var pid uint32
	answered := make(chan *httptest.ResponseRecorder, 1)
	switch path {
	case "parent-status-boot-repair":
		seedExec(t, tree.database, "open child for boot repair", `update issues set status='todo',closed_at=null where key=$1`, leaf.Key)
		roomTermsFollowingVersion(t, tree, ancestor.PrimaryArtifactID)
		selected = []string{ancestor.PrimaryArtifactID, notes.ID}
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
		seedExec(t, tree.database, "open issue for ask repair", `update issues set status='todo',closed_at=null where key=$1`, leaf.Key)
		appendIssueEvent(t, repairFixture{database: tree.database, deps: tree.deps}, leaf.Key, "issue.updated", "todo", model.Actor{Kind: "user", ID: "alice"})
		handler, backend := oneConnectionHandler(t, tree.deps)
		pid = backend
		go func() {
			answered <- dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+leaf.Key+"/~test/ask-repair", nil, "alice")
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
		go func() { answered <- roomTermsReopen(t, handler, tree.database, leaf.Key, door) }()
	}
	if response, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("%s answered %d before terms: %s", path, response.Code, response.Body.String())
	}
	requireRoomTermsLocks(t, tree.database, pid, selected, nil)
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if response := testwait.Receive(t, path+" after terms release", answered); response.Code < 200 || response.Code >= 300 {
		t.Fatalf("%s = %d: %s", path, response.Code, response.Body.String())
	}
	var state string
	if err := tree.database.Pool.QueryRow(t.Context(), `select status from issues where key=$1`, leaf.Key).Scan(&state); err != nil || state == "done" {
		t.Errorf("leaf after %s = %s: %v", path, state, err)
	}
}

func runRoomTermsSettlement(t *testing.T) {
	t.Helper()
	tree, _ := roomTermsTree(t)
	issue := createFormIssue(t, tree.handler, tree.root, "Settlement under configured root", carrySpec("Dispatch keeps each record."))
	artifact := issue.PrimaryArtifactID
	reviewDocument(t, tree.handler, artifact, "alice", "approved", "")
	reviseDocument(t, tree.handler, artifact, "Dispatch keeps each record.", "Dispatch stores each record.", 2)
	peer := connectBrowserPeer(t, documentServiceIn(t, tree.deps.Docs), artifact)
	peer.edit(t, func(node *pmdoc.Node) error {
		if !replaceInTextRun(node, "Dispatch stores each record.", "Dispatch keeps each record.") {
			return fmt.Errorf("the browser found no replacement target")
		}
		return nil
	})
	peer.barrier(t)
	peer.close()
	callStore, pid := oneConnectionStoreOn(t, tree.deps.Store.Pool.Config())
	documents := docs.New(docs.Deps{Store: callStore, Identity: headerIdentity(callStore), Settle: time.Hour})
	t.Cleanup(func() { _ = docstest.Shutdown(t, context.Background(), documents) })
	if _, err := NewSpecForm(tree.root, testOrigins, documents); err != nil {
		t.Fatal(err)
	}
	holder := roomTermsHold(t, tree.database, tree.root)
	answered := make(chan error, 1)
	go func() { answered <- documents.SettleIssueDocuments(t.Context(), issue.Key) }()
	if err, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("settlement answered before terms: %v", err)
	}
	requireRoomTermsLocks(t, tree.database, pid, []string{artifact}, nil)
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "settlement after terms release", answered); err != nil {
		t.Fatal(err)
	}
	reviews := documentReviews(t, tree.handler, artifact)
	if len(reviews) < 2 || reviews[0].CarriesVersion == nil || *reviews[0].CarriesVersion != 1 {
		t.Fatalf("settlement carried no approval: %+v", reviews)
	}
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
	callStore, pid := oneConnectionStoreOn(t, tree.deps.Store.Pool.Config())
	backfill := docs.New(docs.Deps{Store: callStore, Identity: headerIdentity(callStore), Settle: time.Hour})
	t.Cleanup(func() { _ = docstest.Shutdown(t, context.Background(), backfill) })
	if _, err := NewSpecForm(tree.root, testOrigins, backfill); err != nil {
		t.Fatal(err)
	}
	holder := roomTermsHold(t, tree.database, tree.root)
	type result struct {
		reports []docs.BlockIDBackfill
		err     error
	}
	done := make(chan result, 1)
	go func() { reports, err := backfill.BackfillBlockIDs(t.Context()); done <- result{reports, err} }()
	if response, early := storetest.WaitForQueuedBehind(t, holder, pid, done); early {
		t.Fatalf("backfill answered before terms: %+v", response)
	}
	requireRoomTermsLocks(t, tree.database, pid, []string{issue.PrimaryArtifactID}, nil)
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	response := testwait.Receive(t, "backfill after terms release", done)
	if response.err != nil {
		t.Fatal(response.err)
	}
	for _, report := range response.reports {
		if report.Err != nil {
			t.Error(report.Err)
		}
	}
	reviews := documentReviews(t, tree.handler, issue.PrimaryArtifactID)
	if len(reviews) < 2 || reviews[0].CarriesVersion == nil {
		t.Fatalf("backfill carried no approval: %+v", reviews)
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
