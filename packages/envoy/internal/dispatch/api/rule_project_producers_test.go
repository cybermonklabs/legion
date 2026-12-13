package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const ruleProjectProducerPerson = "owner@example.com"

type ruleProjectProducerResult struct {
	Table             string
	Producer          string
	Rows              map[string]int64
	ProjectFreeRows   int64
	ProjectFreeReason string
}

type ruleProjectProducerFamily struct {
	Tables      map[string]string
	ProjectFree map[string]string
	Seed        func(*testing.T, *driveWorld)
	AfterDrain  func(*testing.T, *driveWorld)
}

var ruleProjectProducerFamilies = map[string]ruleProjectProducerFamily{}

func ruleProjectProducerFixture(t *testing.T, table string) *store.Store {
	t.Helper()
	database := newRuleProjectCorpus(t).database(t)
	ruleProjectProducerTableResults(t, database, []string{table})
	copiedProjectExec(t, database.Pool, `update projects set visibility='private' where key='ACME'`)
	return database
}

func seedRuleProjectRealProducers(t *testing.T, world *driveWorld) []ruleProjectProducerResult {
	t.Helper()
	names := slices.SortedFunc(func(yield func(string) bool) {
		for name := range ruleProjectProducerFamilies {
			if !yield(name) {
				return
			}
		}
	}, strings.Compare)
	func() {
		drain := testcleanup.Scope(t)
		defer drain()
		for _, name := range names {
			if seed := ruleProjectProducerFamilies[name].Seed; seed != nil {
				seed(t, world)
			}
		}
	}()
	awaitSettledDocuments(t, world.raw)
	// Attribution events use the database clock, so the writer's first results read must
	// precede the snapshot rather than append a different event in each comparison clone.
	world.as(t, rlsOwner, http.MethodGet, world.fill(t, readRowDrives["GET /api/v1/issues/{key}/results"].target), nil, http.StatusOK)
	world.as(t, ruleProjectProducerPerson, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, http.StatusOK)
	awaitSettledDocuments(t, world.raw)
	if err := embedqueue.Cover(t.Context(), embedqueue.Deps{Store: world.raw, Embedder: &fakeEmbedder{}}); err != nil {
		t.Fatalf("run the embedding coverage producer: %v", err)
	}
	fillCoverageCounts(t, world.raw)
	drainSearchItems(t, t.Context(), world.raw)
	if err := world.waitReadWork(t.Context()); err != nil {
		t.Fatal(err)
	}
	var attributed bool
	if err := world.raw.Pool.QueryRow(t.Context(), `select exists (
		select from pull_request_heads h join events e on e.issue_key=h.issue_key
		where h.issue_key=$1 and h.repo=$2 and h.head_sha=$3
		and e.type='issue.pull_request_attribution_changed'
		and e.payload->>'repo'=h.repo and e.payload->>'number'=h.number::text
	)`, world.values["issue"], driveRepo, headCommit).Scan(&attributed); err != nil || !attributed {
		t.Fatalf("the writer's results producer left no learned head and attribution event: present=%t error=%v", attributed, err)
	}
	for _, name := range names {
		if seed := ruleProjectProducerFamilies[name].AfterDrain; seed != nil {
			seed(t, world)
		}
	}
	return ruleProjectProducerResults(t, world.raw)
}

func ruleProjectProducerResults(t *testing.T, database *store.Store) []ruleProjectProducerResult {
	t.Helper()
	inventory := openRuleProjectInventory(t)
	tables := slices.Clone(inventory.class)
	tables = append(tables, "graph_nodes", "embeddings", "going_requests")
	slices.Sort(tables)
	return ruleProjectProducerTableResults(t, database, tables)
}

func ruleProjectProducerTableResults(t *testing.T, database *store.Store, tables []string) []ruleProjectProducerResult {
	t.Helper()
	slices.Sort(tables)
	producers := make(map[string]string)
	projectFree := make(map[string]string)
	for _, family := range ruleProjectProducerFamilies {
		for table, producer := range family.Tables {
			if old, exists := producers[table]; exists {
				t.Fatalf("%s has two producer fixture owners: %s and %s", table, old, producer)
			}
			producers[table] = producer
			projectFree[table] = family.ProjectFree[table]
		}
	}
	var report []ruleProjectProducerResult
	for _, table := range slices.Compact(tables) {
		if _, excluded := leftOutOfTheClass[table]; excluded {
			continue
		}
		producer := producers[table]
		if producer == "" {
			t.Errorf("%s has no real-producer fixture", table)
			continue
		}
		rows, err := database.Pool.Query(t.Context(), `select copy_name,expression from dispatch_rule_project_copy_plan($1)`, table)
		if err != nil {
			t.Fatal(err)
		}
		var projects, wrong []string
		for rows.Next() {
			var column, expression string
			if err := rows.Scan(&column, &expression); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			projects = append(projects, "("+expression+")")
			wrong = append(wrong, "l."+pgx.Identifier{column}.Sanitize()+" is distinct from ("+expression+")")
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		switch table {
		case "embeddings":
			projects = append(projects, "l.project_key")
		case "going_requests":
			projects = append(projects, "nullif(l.project,'')")
		case "graph_nodes":
			projects = append(projects, "case when l.kind in ('issue','artifact','ask','comment','message','block','lens','risk','constraint','interaction') then l.project_key end")
		}
		if len(projects) == 0 {
			t.Fatalf("%s has no source project expression", table)
		}
		name := "public." + pgx.Identifier{table}.Sanitize()
		bound := "array_remove(array[" + strings.Join(projects, ",") + "]::text[],null)"
		result := ruleProjectProducerResult{Table: table, Producer: producer, Rows: map[string]int64{}, ProjectFreeReason: projectFree[table]}
		for _, project := range []string{"ACME", "BETA"} {
			var count int64
			if err := database.Pool.QueryRow(t.Context(), "select count(*) from "+name+" l where "+bound+" @> array[$1::text]", project).Scan(&count); err != nil {
				t.Fatal(err)
			}
			result.Rows[project] = count
			if result.Rows[project] == 0 && result.ProjectFreeReason == "" {
				t.Errorf("%s: %s produced no source row requiring %s", table, producer, project)
			}
		}
		if result.ProjectFreeReason != "" {
			if err := database.Pool.QueryRow(t.Context(), "select count(*) from "+name+" l where cardinality("+bound+")=0").Scan(&result.ProjectFreeRows); err != nil {
				t.Fatal(err)
			}
			if result.ProjectFreeRows == 0 {
				t.Errorf("%s produced no real project-free row: %s", table, result.ProjectFreeReason)
			}
			if result.Rows["ACME"] != 0 || result.Rows["BETA"] != 0 {
				t.Errorf("%s unexpectedly acquired project-bearing runtime roots", table)
			}
		}
		if len(wrong) != 0 {
			var mismatches int64
			if err := database.Pool.QueryRow(t.Context(), "select count(*) from "+name+" l where "+strings.Join(wrong, " or ")).Scan(&mismatches); err != nil {
				t.Fatal(err)
			}
			if mismatches != 0 {
				t.Errorf("%s: %s left %d copied rows different from their real sources", table, producer, mismatches)
			}
		}
		t.Logf("real producer: table=%s ACME=%d BETA=%d project_free=%d caller=%s reason=%s", table, result.Rows["ACME"], result.Rows["BETA"], result.ProjectFreeRows, producer, result.ProjectFreeReason)
		report = append(report, result)
	}
	if t.Failed() {
		t.FailNow()
	}
	return report
}

func seedRuleProjectAPICore(t *testing.T, world *driveWorld) {
	t.Helper()
	seedPeople(t, world.raw, ruleProjectProducerPerson)
	stand := modeltest.New(t,
		modeltest.Rule{Contains: rewriteMarker, Reply: modeltest.Reply{Text: `{"body":"Which way does the producer go?\nThe server writes each row through its own operation.","options":[],"multiple":false}`}},
		modeltest.Rule{Contains: defineMarker, Reply: modeltest.Reply{Text: `{"definitions":[{"words":"producer","meaning":"The server operation that writes the row.","links":[]}]}`}},
	)
	world.rig.deps.RewriteDefine = NewRewriteDefine(RewriteDefineConfig{Model: standInModel(stand.URL), Rules: reviewer.DefaultRules})
	world.rig.served.deps.RewriteDefine = world.rig.deps.RewriteDefine
	for _, project := range []string{"ACME", "BETA"} {
		world.as(t, ruleProjectProducerPerson, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project + " producer fixture"}, http.StatusCreated)
		issue := decodeBody[model.Issue](t, world.as(t, ruleProjectProducerPerson, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": project + " producer rows", "force": true,
			"spec":       "# Producer\n\n:::requirement{#r1}\nThe producer writes project rows.\n:::\n\nA source paragraph.\n",
			"components": map[string]string{"mode": "none", "reason": "A fixture with no architecture attachment."},
		}, http.StatusCreated))
		world.values["producer"+project+"Issue"] = issue.Key
		world.values["producer"+project+"Artifact"] = issue.PrimaryArtifactID
		world.as(t, ruleProjectProducerPerson, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
			"route": "session:" + driveSession, "assignee": ruleProjectProducerPerson,
			"external_links": []map[string]string{{"url": "https://example.com/" + strings.ToLower(project)}},
		}, http.StatusOK)
		other := decodeBody[model.Issue](t, world.as(t, ruleProjectProducerPerson, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": project + " dependency", "force": true,
		}, http.StatusCreated))
		world.as(t, ruleProjectProducerPerson, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"blocked_by": []string{other.Key}}, http.StatusOK)
		world.as(t, ruleProjectProducerPerson, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "A document reference to dispatch://" + other.Key + "."}},
		}, http.StatusOK)
		comment := createThreadComment(t, world.rig.handler, issue.Key, map[string]any{"body": "The producer links dispatch://" + other.Key + "."}, ruleProjectProducerPerson)
		world.values["producer"+project+"Comment"] = comment.ID
		world.as(t, ruleProjectProducerPerson, http.MethodPatch, "/api/v1/comments/"+comment.ID, map[string]string{"body": "The corrected producer links dispatch://" + other.Key + "."}, http.StatusOK)
		world.asSession(t, driveSession, http.MethodPut, "/api/v1/comments/"+comment.ID+"/followers/"+driveSession, map[string]any{}, http.StatusNoContent)
		message := createIssueMessage(t, world.rig.handler, issue.Key, map[string]any{"body": "The producer refers to dispatch://" + other.Key + ".", "target": "session:" + driveSession, "delivery": "btw"}, ruleProjectProducerPerson)
		world.values["producer"+project+"Message"] = message.ID
		world.as(t, ruleProjectProducerPerson, http.MethodPatch, "/api/v1/messages/"+message.ID, map[string]string{"body": "The corrected producer refers to dispatch://" + other.Key + "."}, http.StatusOK)
		ask := idOf(t, "producer ask", world.as(t, ruleProjectProducerPerson, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{"question": "Which way does the producer go? Read dispatch://" + other.Key + "."}, http.StatusCreated))
		world.values["producer"+project+"Ask"] = ask
		world.asSession(t, driveSession, http.MethodPut, "/api/v1/asks/"+ask+"/followers/"+driveSession, map[string]any{}, http.StatusNoContent)
		world.as(t, ruleProjectProducerPerson, http.MethodPut, "/api/v1/me/asks/"+ask+"/snooze", map[string]string{"snoozed_until": databaseNow(t, world.raw.Pool).Add(24 * time.Hour).Format(time.RFC3339Nano)}, http.StatusOK)
		world.as(t, ruleProjectProducerPerson, http.MethodPost, "/api/v1/definitions", map[string]any{"ask_id": ask, "words": []string{"producer"}}, http.StatusCreated)
		rewriteAsk := idOf(t, "producer rewrite ask", world.as(t, ruleProjectProducerPerson, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{"question": "Which way does the producer go?"}, http.StatusCreated))
		world.as(t, ruleProjectProducerPerson, http.MethodPost, "/api/v1/asks/"+rewriteAsk+"/rewrites", map[string]any{}, http.StatusAccepted)
		waitAskRewrite(t, world.raw, rewriteAsk, model.RewriteRewritten)
		world.as(t, ruleProjectProducerPerson, http.MethodPut, "/api/v1/me/issues/"+issue.Key+"/state", map[string]bool{"pinned": true}, http.StatusOK)
		world.as(t, ruleProjectProducerPerson, http.MethodPut, "/api/v1/me/documents/"+issue.PrimaryArtifactID+"/read", map[string]int{"version": 1}, http.StatusOK)
		world.asSession(t, driveSession, http.MethodPut, "/api/v1/issues/"+issue.Key+"/design-gates", map[string]any{"gates": []map[string]any{{"step": "spec", "artifact_id": issue.PrimaryArtifactID, "holds": true}}}, http.StatusOK)
		daemon := daemonSessionOf(project)
		putStepOK(t, world.rig.handler, issue.Key, uuid.NewString(), implementerStart(daemon))
		putPlanRecordOK(t, world.rig.handler, issue.Key, uuid.NewString(), defaultPlanBody(daemon, 1))
		world.asSession(t, driveSession, http.MethodPost, "/api/v1/issues/"+issue.Key+"/handoffs/planning", map[string]any{"body": `{"plan":"producer fixture"}`}, http.StatusCreated)
		if response := putRoleHoldersAs(t, world.rig.handler, issue.Key, map[string]any{"holders": []issueRoleHolder{{Role: "implementer", Session: driveSession}}, "actor": daemon}); response.Code != http.StatusOK {
			t.Fatalf("publish producer roles: %d %s", response.Code, response.Body.String())
		}
		priority := createTestPriority(t, world.rig.handler, map[string]any{"id": "producer-" + strings.ToLower(project), "title": project + " producer", "owner": ruleProjectProducerPerson}, ruleProjectProducerPerson)
		world.as(t, ruleProjectProducerPerson, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"advances": []string{priority.ID}}, http.StatusOK)
		ctx := store.WithViewer(t.Context(), personViewer(t, world.raw, ruleProjectProducerPerson))
		run, err := world.rig.served.recordGoingRequest(ctx, model.Actor{Kind: "user", ID: ruleProjectProducerPerson}, project, "Read the producer rows")
		if err != nil {
			t.Fatal(err)
		}
		world.values["producer"+project+"Request"] = run.ID
		if _, err := appendGoingEvent(ctx, world.rig.served.deps.Store.Pool, run.ID, going.Text("The producer wrote its rows.")); err != nil {
			t.Fatal(err)
		}
		hits := []going.Hit{{Kind: "comment", ID: comment.ID}, {Kind: "message", ID: message.ID}}
		texts, err := world.rig.served.goingBodies(run.ID)(ctx, hits)
		if err != nil {
			t.Fatal(err)
		}
		for _, hit := range hits {
			if texts[hit.Key()] == "" {
				t.Fatalf("the going producer read no body for %s", hit.Key())
			}
		}
	}
	if err := world.waitReadWork(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func init() {
	tables := map[string]string{}
	add := func(producer string, names ...string) {
		for _, table := range names {
			tables[table] = producer
		}
	}
	add("POST /api/v1/issues -> createIssueFrom/QueueNewArtifact and document/index triggers", "artifacts", "artifact_versions", "doc_updates", "document_blocks", "document_block_versions", "document_block_texts", "document_indexed_versions", "document_search", "block_refs", "embeddings", "question_document_revisions", "question_owner_revisions", "question_version_revisions", "search_coverage_issues", "search_term_queue")
	add("embedqueue.Cover -> coverPass -> recordSources -> recordIssueSources (embedqueue/coverage.go), after document settlement (system store)", "embedding_issue_sources")
	add("POST and PATCH issue comments -> writeComment/editCommentAs -> item index/history/watermark triggers; PUT comment followers", "comments", "comment_blocks", "comment_block_state", "comment_block_texts", "comment_block_refs", "comment_watermarks", "post_body_history", "comment_thread_follows")
	add("POST and PATCH issue messages -> createStoredMessage/editMessageAs -> item index and pending delivery", "messages", "message_blocks", "message_block_state", "message_block_refs", "message_deliveries")
	add("POST issue asks, PUT ask followers/snooze, POST definitions/rewrites", "asks", "ask_blocks", "ask_block_state", "ask_block_texts", "ask_block_refs", "ask_followers", "user_ask_snooze", "definitions", "ask_rewrites")
	add("PATCH issues -> writeIssue/writeIssueComponents/replaceIssueLinks", "issue_components", "issue_links", "issue_external_links")
	add("PUT issue design-gates, plans, steps, role-holders; POST handoffs", "design_gates", "workflow_nodes", "workflow_tuples", "issue_role_holders", "issue_role_session_holders", "issue_sessions", "handoffs")
	add("POST priorities and PATCH issue advances -> prioritystore.Write", "priority_tuples")
	add("PUT me issue state/document read", "user_issue_state", "user_document_reads")
	add("real API writes, including writer GET /api/v1/issues/{key}/results -> delivery.StoreCommitPulls -> writeHeadAttributionAndLinkRead -> events.Broker", "events")
	add("real API writes -> graphstore.Write", "graph_nodes", "graph_tuples", "refs")
	add("recordGoingRequest; appendGoingEvent; recordGoingPosts (goingBodies consumer)", "going_requests", "going_events", "going_request_posts")
	ruleProjectProducerFamilies["api_core"] = ruleProjectProducerFamily{Tables: tables, Seed: seedRuleProjectAPICore}
}
