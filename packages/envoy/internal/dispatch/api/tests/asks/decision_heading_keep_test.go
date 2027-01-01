//go:build testhooks

package asks_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAHeadingKeepThatWaitsBehindTheStepsRetirementIsNotFound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: 20 * time.Millisecond})
	service := deps.Docs.(*docs.Service)
	apitest.CreateReferenceAPIProject(t, handler, "KEEP")
	issue := apitest.CreateSpecIssue(t, handler, "KEEP", "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n")
	const heading = "## The census runs first"
	decisions := apitest.SeedDecisionsDocument(t, database, service, issue.Key, "# Decisions\n\n"+heading+"\n\nThe census reads the corpus before any view of it.\n")
	headingID := testserver.BlockIDsByText(t, handler, decisions)[heading]
	if headingID == "" {
		t.Fatalf("the decisions document's heading %q has no block id", heading)
	}
	section, found, err := service.DecisionHeading(ctx, database.Pool, decisions, headingID)
	if err != nil || !found {
		t.Fatalf("the heading %s reads no section (%t, %v), want the section it opens", headingID, found, err)
	}
	keepHandler, keepPID := testserver.OneConnectionHandler(t, deps)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the step's transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := docs.RetireDocument(ctx, holder, events.NewBroker(), decisions, docs.DecisionStepActor,
		"The decisions step converted every section of the issue's decisions document."); err != nil {
		t.Fatalf("retire the decisions document: %v", err)
	}
	kept := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		kept <- apitest.DispatchRequest(t, keepHandler, http.MethodPost, "/api/v1/artifacts/"+decisions+"/blocks/"+headingID+"/keep",
			map[string]any{"text_sha256": section.TextSHA256}, "alice")
	}()
	if answer, early := storetest.WaitForQueuedBehind(t, holder, keepPID, kept); early {
		t.Fatalf("the Keep answered %d before it queued behind the retirement: %s", answer.Code, answer.Body.String())
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the retirement: %v", err)
	}
	response := testwait.Receive(t, "the Keep to answer after the retirement committed", kept)
	if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), "TARGET_NOT_FOUND") {
		t.Fatalf("the Keep that waited behind the retirement answers status=%d body=%s, want 404 TARGET_NOT_FOUND", response.Code, response.Body.String())
	}
	var rows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from decision_keeps where artifact_id = $1::uuid`, decisions).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("the retired document holds %d decision_keeps rows (%v), want none", rows, err)
	}
	var keptEvents int
	if err := database.Pool.QueryRow(ctx, `select count(*) from events where issue_key = $1 and type = 'decision.kept'`, issue.Key).Scan(&keptEvents); err != nil || keptEvents != 0 {
		t.Fatalf("the issue holds %d decision.kept events (%v), want none", keptEvents, err)
	}
}

func TestAHeadingKeepOfARetiredDecisionsDocumentOwedAgainIsNotFound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, service := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	apitest.CreateReferenceAPIProject(t, handler, "KEEP")
	issue := apitest.CreateSpecIssue(t, handler, "KEEP", "# Spec\n\nThe store holds the corpus.\n")
	const heading = "## The census runs first"
	decisions := apitest.SeedDecisionsDocument(t, database, service, issue.Key, "# Decisions\n\n"+heading+"\n\nThe corpus is read first.\n")
	headingID := testserver.BlockIDsByText(t, handler, decisions)[heading]
	section, found, err := service.DecisionHeading(ctx, database.Pool, decisions, headingID)
	if headingID == "" || err != nil || !found {
		t.Fatalf("the standing heading %q (%s) reads no section (%t, %v)", heading, headingID, found, err)
	}
	apitest.RetireTestDocument(t, database, decisions)
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors, doc_update_version, created_at)
		select v.artifact_id, v.number + 1, v.markdown, v.authors, v.doc_update_version, r.last_retired_at + interval '1 microsecond'
		from artifact_versions v join artifact_retirements r on r.artifact_id = v.artifact_id
		where v.artifact_id = $1 order by v.number desc limit 1
	`, decisions); err != nil {
		t.Fatalf("write the rollback version: %v", err)
	}
	var owed bool
	if err := database.Pool.QueryRow(ctx, `select exists (select 1 from decisions_documents() where id = $1)`, decisions).
		Scan(&owed); err != nil || !owed {
		t.Fatalf("the decisions step owes the retired document %t (%v), want true", owed, err)
	}

	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+decisions+"/blocks/"+headingID+"/keep",
		map[string]any{"text_sha256": section.TextSHA256}, "alice")
	if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), "TARGET_NOT_FOUND") {
		t.Errorf("the Keep answers status=%d body=%s, want 404 TARGET_NOT_FOUND", response.Code, response.Body.String())
	}
	var rows, events int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from decision_keeps where artifact_id = $1),
		       (select count(*) from events where issue_key = $2 and type = 'decision.kept')
	`, decisions, issue.Key).Scan(&rows, &events); err != nil || rows != 0 || events != 0 {
		t.Errorf("the Keep left %d rows and %d events (%v), want none", rows, events, err)
	}
}

const holdVersionEvents = `
	create function hold_version_event() returns trigger language plpgsql as $$
	begin
		perform pg_advisory_xact_lock(tg_argv[0]::bigint);
		return new;
	end $$;
	create trigger hold_version_event before insert on events for each row
		when (new.type = 'artifact.version' and new.actor->>'id' = 'dispatch-decisions-step')
		execute function hold_version_event('1150005');`

func TestAHeadingKeepThatWaitsBehindTheStepsConversionOfItsSectionIsNotFound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: 20 * time.Millisecond})
	service := deps.Docs.(*docs.Service)
	apitest.CreateReferenceAPIProject(t, handler, "KEPT")
	issue := apitest.CreateSpecIssue(t, handler, "KEPT", "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n")
	const heading = "## The census runs first"
	decisions := apitest.SeedDecisionsDocument(t, database, service, issue.Key, "# Decisions\n\n"+heading+"\n\nThe census reads the corpus before any view of it.\n\n"+
		"## Which region goes first\n\n:::ask{#q-open urgency=\"low\" multiple=\"false\"}\nWhich region goes first?\n:::\n")
	headingID := testserver.BlockIDsByText(t, handler, decisions)[heading]
	if headingID == "" {
		t.Fatalf("the decisions document's heading %q has no block id", heading)
	}
	section, found, err := service.DecisionHeading(ctx, database.Pool, decisions, headingID)
	if err != nil || !found {
		t.Fatalf("the heading %s reads no section (%t, %v), want the section it opens", headingID, found, err)
	}
	if _, err := database.Pool.Exec(ctx, holdVersionEvents); err != nil {
		t.Fatalf("install the trigger that holds the step's first version: %v", err)
	}
	keepHandler, keepPID := testserver.OneConnectionHandler(t, deps)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the step: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(1150005)`); err != nil {
		t.Fatalf("take the key the step's version waits on: %v", err)
	}
	step := docs.NewDecisionStep(database, "", nil)
	step.UseDocuments(service)
	type pass struct {
		done   []docs.DecisionIssue
		failed []docs.DecisionIssueFailure
		err    error
	}
	passed := make(chan pass, 1)
	go func() {
		answered, err := step.RestoreAndConvert(ctx, "KEPT", true, false)
		passed <- pass{answered.Done, answered.Failed, err}
	}()
	apitest.WaitForDatabaseLocks(t, holder, 1)
	kept := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		kept <- apitest.DispatchRequest(t, keepHandler, http.MethodPost, "/api/v1/artifacts/"+decisions+"/blocks/"+headingID+"/keep",
			map[string]any{"text_sha256": section.TextSHA256}, "alice")
	}()
	if answer, early := storetest.WaitForQueuedBehind(t, holder, keepPID, kept); early {
		t.Fatalf("the Keep answered %d before it queued behind the step's conversion: %s", answer.Code, answer.Body.String())
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("let the step's pass go on: %v", err)
	}
	result := testwait.Receive(t, "the step's pass to answer after it was let go", passed)
	if result.err != nil || len(result.failed) > 0 || len(result.done) != 1 || result.done[0].Decisions != 1 || result.done[0].Left != 0 || !result.done[0].Retired {
		t.Fatalf("the pass did %+v, %+v, %v, want the heading's section a decision, the ask's section converted and the document retired", result.done, result.failed, result.err)
	}
	response := testwait.Receive(t, "the Keep to answer after the pass committed", kept)
	if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), "TARGET_NOT_FOUND") {
		t.Fatalf("the Keep that waited behind the conversion of its section answers status=%d body=%s, want 404 TARGET_NOT_FOUND", response.Code, response.Body.String())
	}
	var rows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from decision_keeps where artifact_id = $1::uuid`, decisions).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("the decisions document holds %d decision_keeps rows (%v), want none", rows, err)
	}
}
