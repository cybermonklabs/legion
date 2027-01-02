//go:build testhooks

package writes_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const noFillTask = ":::plan_task{#review steps=\"tester\"}\nReview the draft.\n:::\n"

func noFillVersionPaths(document string, version int) []string {
	return []string{
		fmt.Sprintf("/api/v1/artifacts/%s/versions/%d?blocks=true&task-identities=true", document, version),
		fmt.Sprintf("/api/v2/artifacts/%s/versions/%d?include=blocks&task-identities=true", document, version),
	}
}

func noFillHistorySQL(statements []string) bool {
	return slices.ContainsFunc(statements, func(statement string) bool {
		return strings.Contains(statement, "number between") && strings.Contains(statement, "artifact_version_text(")
	})
}

func noFillCheckIdentity(t *testing.T, handler http.Handler, trace *testserver.RoundTrips, document, refKey string, version, start int, wantTextRead bool) {
	t.Helper()
	for _, path := range noFillVersionPaths(document, version) {
		reply := apitest.CountedGet(t, handler, path)
		statements := trace.Take()
		if reply.Code != http.StatusOK {
			t.Fatalf("%s: HTTP %d: %s", path, reply.Code, reply.Body)
		}
		answer := apitest.DecodeBody[apitest.VersionBlocksAnswer](t, reply)
		want := fmt.Sprintf("%s#review@%d", refKey, start)
		if answer.Blocks == nil || len(*answer.Blocks) != 1 || (*answer.Blocks)[0].BlockID != want {
			t.Fatalf("%s: expected one task at %q: %s", path, want, reply.Body)
		}
		if text := noFillHistorySQL(statements); len(statements) == 0 || text != wantTextRead {
			t.Errorf("%s: text history read=%t, expected %t: %v", path, text, wantTextRead, statements)
		}
		if slices.ContainsFunc(statements, func(sql string) bool { return strings.Contains(sql, "task_run_starts_fill_unreadable") }) {
			t.Errorf("%s called the global completion predicate", path)
		}
		t.Logf("%s returned %s, text history read=%t", path, want, wantTextRead)
	}
}

func noFillClearMaps(t *testing.T, database *store.Store, document string) {
	t.Helper()
	apitest.SeedExec(t, database, "make every historical start missing", `
		update artifact_version_forms f set task_run_starts = null
		from artifact_versions v where v.id = f.version_id and v.artifact_id = $1`, document)
}

func noFillCheckMissing(t *testing.T, database *store.Store, document string, wantTotal, wantStamped int) {
	t.Helper()
	var total, missing, stamped int
	if err := database.Pool.QueryRow(testwait.Context(t), `select count(*), count(*) filter (where f.task_run_starts is null),
		count(*) filter (where v.renderer_version is not null and v.document_token is not null and f.schema_version is not null)
		from artifact_versions v left join artifact_version_forms f on f.version_id = v.id where v.artifact_id = $1`, document).
		Scan(&total, &missing, &stamped); err != nil || total != wantTotal || missing != total || stamped != wantStamped {
		t.Fatalf("%s: total=%d missing=%d stamped=%d, want %d all missing and %d stamped: %v", document, total, missing, stamped, wantTotal, wantStamped, err)
	}
}

func TestNoFillBothAPIsUseIndexOrTextWithEveryMapMissing(t *testing.T) {
	t.Parallel()
	trace := &testserver.RoundTrips{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: trace})
	issue := apitest.CreateArtifactIssue(t, handler)
	plan := testserver.CreateIssueDocument(t, handler, issue.Key, "plan.md", noFillTask)
	apitest.EditToVersion(t, handler, plan.ID, 2, map[string]any{"op": "replace", "find": "Review the draft.", "with": "Review the edit."})
	noFillClearMaps(t, database, plan.ID)
	noFillCheckMissing(t, database, plan.ID, 2, 2)
	var marks int
	if err := database.Pool.QueryRow(testwait.Context(t), `select count(*) from document_indexed_versions where artifact_id = $1`, plan.ID).
		Scan(&marks); err != nil || marks != 2 {
		t.Fatalf("stamped history lacks its complete index: marks=%d: %v", marks, err)
	}
	noFillCheckIdentity(t, handler, trace, plan.ID, plan.RefKey, 2, 1, false)
	apitest.SeedExec(t, database, "leave only the current version indexed while keeping every stamp", `
		delete from document_indexed_versions where artifact_id = $1 and version < 2`, plan.ID)
	noFillCheckIdentity(t, handler, trace, plan.ID, plan.RefKey, 2, 1, true)
	apitest.SeedExec(t, database, "restore the first mark", `
		insert into document_indexed_versions (artifact_id, version) values ($1, 1)`, plan.ID)
	apitest.SeedExec(t, database, "make the historical stamp ambiguous while retaining every index mark", `
		update artifact_versions set renderer_version = null, document_token = null where artifact_id = $1 and number = 1`, plan.ID)
	noFillCheckMissing(t, database, plan.ID, 2, 1)
	noFillCheckIdentity(t, handler, trace, plan.ID, plan.RefKey, 2, 1, true)
	apitest.SeedExec(t, database, "leave only the current version indexed", `
		delete from document_indexed_versions where artifact_id = $1 and version < 2`, plan.ID)
	noFillCheckIdentity(t, handler, trace, plan.ID, plan.RefKey, 2, 1, true)
}

func TestNoFillBothAPIsRefuseMalformedMaplessHistory(t *testing.T) {
	t.Parallel()
	trace := &testserver.RoundTrips{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: trace})
	issue := apitest.CreateArtifactIssue(t, handler)
	plan := testserver.CreateIssueDocument(t, handler, issue.Key, "malformed.md", noFillTask)
	apitest.SeedExec(t, database, "seed a malformed historical body and a readable selected body", `
		insert into artifact_versions (artifact_id, number, markdown)
		values ($1, 2, $2), ($1, 3, $3)`, plan.ID, ":::unknown\nThe plan_task history cannot be parsed.\n:::\n", noFillTask)
	noFillClearMaps(t, database, plan.ID)
	noFillCheckMissing(t, database, plan.ID, 3, 1)
	for _, path := range noFillVersionPaths(plan.ID, 3) {
		reply := apitest.CountedGet(t, handler, path)
		if got := apitest.ResponseCode(t, reply); reply.Code != http.StatusConflict || got != "DOC_SCHEMA" {
			t.Fatalf("%s: expected 409 DOC_SCHEMA: HTTP %d %s", path, reply.Code, reply.Body)
		}
		if !noFillHistorySQL(trace.Take()) {
			t.Errorf("%s did not read the malformed predecessor text", path)
		}
		t.Logf("%s preserved HTTP 409 DOC_SCHEMA", path)
	}
}

func TestNoFillBothAPIsPreserveTaskRecreationAcrossMissingEmptyAndStoredMaps(t *testing.T) {
	t.Parallel()
	trace := &testserver.RoundTrips{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: trace})
	issue := apitest.CreateArtifactIssue(t, handler)
	plan := testserver.CreateIssueDocument(t, handler, issue.Key, "recreated.md", noFillTask)
	apitest.SeedExec(t, database, "seed a task removal and a mapless recreation", `
		with removed as (
			insert into artifact_versions (artifact_id, number, markdown) values ($1, 2, '# No task here') returning id
		)
		insert into artifact_version_forms (version_id, task_run_starts) select id, '{}'::jsonb from removed`, plan.ID)
	apitest.SeedExec(t, database, "seed the next plan version with no form row", `
		insert into artifact_versions (artifact_id, number, markdown) values ($1, 3, $2)`, plan.ID, noFillTask)
	var populated, empty, missing int
	if err := database.Pool.QueryRow(testwait.Context(t), `select
		count(*) filter (where v.number = 1 and f.task_run_starts ->> 'review' = '1'),
		count(*) filter (where v.number = 2 and f.task_run_starts = '{}'::jsonb),
		count(*) filter (where v.number = 3 and f.task_run_starts is null)
		from artifact_versions v left join artifact_version_forms f on f.version_id = v.id where v.artifact_id = $1`, plan.ID).
		Scan(&populated, &empty, &missing); err != nil || populated != 1 || empty != 1 || missing != 1 {
		t.Fatalf("expected one stored, one empty, and one missing value at versions 1, 2 and 3: %d %d %d: %v", populated, empty, missing, err)
	}
	noFillCheckIdentity(t, handler, trace, plan.ID, plan.RefKey, 3, 3, true)
}

func TestVersionAPIsServeAFormerFileWithTaskIdentitiesRequested(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateArtifactIssue(t, handler)
	const body = "The plan before conversion to a document.\n"
	id := apitest.SeedRoleDocumentAsFile(t, database.Pool, issue.Key, "plan.md", "file", "text/plain", []byte(body))
	apitest.SeedExec(t, database, "store a second file version before the role changes kind", `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		select artifact_id, 2, content, mime, size, sha256, authors
		from artifact_versions where artifact_id=$1 and number=1`, id)
	target := "/api/v1/issues/" + issue.Key + "/artifacts"
	converted := apitest.DispatchRequest(t, handler, http.MethodPost, target, map[string]string{
		"name": "plan.md", "content": "# Plan\n\n" + noFillTask,
	}, "alice")
	if converted.Code != http.StatusCreated {
		t.Fatalf("convert the file to a document: HTTP %d: %s", converted.Code, converted.Body)
	}
	for _, path := range noFillVersionPaths(id, 2) {
		plain, _, _ := strings.Cut(path, "?")
		ordinary := apitest.CountedGet(t, handler, plain)
		if ordinary.Code != http.StatusOK || ordinary.Body.String() != body {
			t.Fatalf("%s cannot read the former file: HTTP %d: %s", plain, ordinary.Code, ordinary.Body)
		}
		withTasks := apitest.CountedGet(t, handler, path)
		if withTasks.Code != http.StatusOK || withTasks.Body.String() != body || withTasks.Header().Get("Content-Type") != "text/plain" {
			t.Errorf("%s should serve the former file: HTTP %d: %s", path, withTasks.Code, withTasks.Body)
		}
	}
}

type noFillExactRead struct{}

type noFillHistoryReads struct {
	testserver.RoundTrips
	numbers []int
	rows    int64
}

func (r *noFillHistoryReads) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = r.RoundTrips.TraceQueryStart(ctx, conn, data)
	if ctx.Value(apitest.CountedRead{}) != nil && strings.Contains(data.SQL, "artifact_version_text(") &&
		strings.Contains(data.SQL, "v.number = any($2::int[])") && len(data.Args) == 2 {
		if numbers, ok := data.Args[1].([]int); ok {
			return context.WithValue(ctx, noFillExactRead{}, numbers)
		}
	}
	return ctx
}

func (r *noFillHistoryReads) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if numbers, ok := ctx.Value(noFillExactRead{}).([]int); ok {
		r.Mu.Lock()
		defer r.Mu.Unlock()
		r.numbers = append(r.numbers, numbers...)
		r.rows += data.CommandTag.RowsAffected()
	}
}

func (r *noFillHistoryReads) takeExact() ([]int, int64) {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	numbers, rows := r.numbers, r.rows
	r.numbers, r.rows = nil, 0
	return numbers, rows
}

func noFillAssertReviewIdentity(t *testing.T, path string, reply *httptest.ResponseRecorder, want string) {
	t.Helper()
	if reply.Code != http.StatusOK {
		t.Errorf("%s: expected HTTP 200 and %q: HTTP %d %s", path, want, reply.Code, reply.Body)
		return
	}
	answer := apitest.DecodeBody[apitest.VersionBlocksAnswer](t, reply)
	if answer.Blocks == nil || len(*answer.Blocks) != 1 || (*answer.Blocks)[0].BlockID != want {
		t.Errorf("%s: expected one task at %q: %s", path, want, reply.Body)
	}
}

func TestBothVersionAPIsReadFilledMixedStampHistoryByExactNumber(t *testing.T) {
	t.Parallel()
	const versionCount, lastUnqualified, qualified = 288, 232, 172
	trace := &noFillHistoryReads{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: trace})
	issue := apitest.CreateArtifactIssue(t, handler)
	plan := testserver.CreateIssueDocument(t, handler, issue.Key, "plan.md", noFillTask)
	apitest.SeedExec(t, database, "keep review in every version and omit stamps on even versions through 232", `
		with added as (
			insert into artifact_versions (artifact_id, number, markdown, renderer_version, document_token)
			select initial.artifact_id, n, replace($3::text, 'the draft', 'draft ' || n::text),
				case when n > $4 or n % 2 = 1 then initial.renderer_version end,
				case when n > $4 or n % 2 = 1 then initial.document_token end
			from artifact_versions initial cross join generate_series(2, $2::int) as generated(n)
			where initial.artifact_id = $1 and initial.number = 1
			returning id
		)
		insert into artifact_version_forms (version_id, schema_version) select id, $5::int from added
	`, plan.ID, versionCount, noFillTask, lastUnqualified, pmdoc.SchemaVersion())
	noFillClearMaps(t, database, plan.ID)
	noFillCheckMissing(t, database, plan.ID, versionCount, qualified)
	ctx := testwait.Context(t)
	apitest.SeedExec(t, database, "store the run that every version continues from version 1", `
		update artifact_version_forms f set task_run_starts = '{"review":1}'
		from artifact_versions v where v.id = f.version_id and v.artifact_id = $1`, plan.ID)
	var filled, distinctBodies, stamps int
	err := database.Pool.QueryRow(ctx, `
		select count(*) filter (where f.task_run_starts = '{"review":1}'::jsonb), count(distinct v.markdown),
			count(*) filter (where v.renderer_version = $2 and v.document_token is not null and f.schema_version <= $3)
		from artifact_versions v join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1`, plan.ID, pmdoc.RendererVersion, pmdoc.SchemaVersion()).Scan(&filled, &distinctBodies, &stamps)
	if err != nil || filled != versionCount || distinctBodies != versionCount || stamps != qualified {
		t.Fatalf("after the seed: %d maps with review@1, %d distinct bodies, %d qualified stamps, want %d, %d, %d: %v",
			filled, distinctBodies, stamps, versionCount, versionCount, qualified, err)
	}

	wantNumbers := make([]int, 0, versionCount-qualified)
	for n := 2; n <= lastUnqualified; n += 2 {
		wantNumbers = append(wantNumbers, n)
	}
	for _, path := range noFillVersionPaths(plan.ID, versionCount) {
		reply := apitest.CountedGet(t, handler, path)
		noFillAssertReviewIdentity(t, path, reply, plan.RefKey+"#review@1")
		statements := trace.Take()
		if noFillHistorySQL(statements) {
			t.Errorf("%s paged through version history despite the filled maps", path)
		}
		numbers, rows := trace.takeExact()
		slices.Sort(numbers)
		if !slices.Equal(numbers, wantNumbers) || rows != int64(len(wantNumbers)) {
			t.Errorf("%s fetched %d exact-number rows for versions %v, want %d rows for %v",
				path, rows, numbers, len(wantNumbers), wantNumbers)
		}
		t.Logf("%s fetched %d exact-number history rows", path, rows)
	}
}

func TestBothVersionAPIsRejectAgreedStartsAcrossUnstampedRemoval(t *testing.T) {
	t.Parallel()
	trace := &testserver.RoundTrips{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: trace})
	issue := apitest.CreateArtifactIssue(t, handler)
	plan := testserver.CreateIssueDocument(t, handler, issue.Key, "plan.md", noFillTask)
	apitest.SeedExec(t, database, "store a false continuation across an unstamped version without review", `
		with added as (
			insert into artifact_versions (artifact_id, number, markdown)
			values ($1, 2, '# No task here'), ($1, 3, $2) returning id
		)
		insert into artifact_version_forms (version_id, task_run_starts)
		select id, '{"review":1}'::jsonb from added
	`, plan.ID, noFillTask)
	noFillCheckIdentity(t, handler, trace, plan.ID, plan.RefKey, 3, 3, true)
}

func noFillSeedMalformedBoundary(t *testing.T, database *store.Store, document string, boundaryStarts any, boundarySchema int) {
	t.Helper()
	const malformed = ":::unknown\nThe plan_task history cannot be parsed.\n:::\n"
	apitest.SeedExec(t, database, "store a malformed predecessor and a new run starting at version 3", `
		with added as (
			insert into artifact_versions (artifact_id, number, markdown)
			values ($1, 2, $2), ($1, 3, $3) returning id, number
		)
		insert into artifact_version_forms (version_id, schema_version, task_run_starts)
		select id, case when number = 2 then nullif($5::int, 0) else $6::int end,
			case when number = 2 then $4::jsonb else '{"review":3}'::jsonb end
		from added
	`, document, malformed, noFillTask, boundaryStarts, boundarySchema, pmdoc.SchemaVersion())
}

func TestBothVersionAPIsUseFilledRestartAfterMalformedMaplessBoundary(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateArtifactIssue(t, handler)
	plan := testserver.CreateIssueDocument(t, handler, issue.Key, "plan.md", noFillTask)
	noFillSeedMalformedBoundary(t, database, plan.ID, nil, 0)
	apitest.SeedExec(t, database, "continue the saved restart through version 4 without a stamp", `
		with added as (
			insert into artifact_versions (artifact_id, number, markdown)
			values ($1, 4, $2) returning id
		)
		insert into artifact_version_forms (version_id, task_run_starts)
		select id, '{"review":3}'::jsonb from added
	`, plan.ID, noFillTask)
	for _, number := range []int{3, 4} {
		for _, path := range noFillVersionPaths(plan.ID, number) {
			noFillAssertReviewIdentity(t, path, apitest.CountedGet(t, handler, path), plan.RefKey+"#review@3")
		}
	}
}

func TestBothVersionAPIsEndEveryRunAtAMalformedPredecessorWithNoPlanTask(t *testing.T) {
	t.Parallel()
	const markerless = ":::unknown\nHistorical content.\n:::\n"
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateArtifactIssue(t, handler)
	for _, fixture := range []struct {
		name   string
		saved  bool
		starts string
	}{
		{name: "no-value", starts: `{"1": {"review": 1}, "2": null, "3": {"review": 3}}`},
		{name: "a-saves-empty-value", saved: true, starts: `{"1": {"review": 1}, "2": {}, "3": {"review": 3}}`},
	} {
		plan := testserver.CreateIssueDocument(t, handler, issue.Key, fixture.name+".md", noFillTask)
		apitest.SeedExec(t, database, "store a malformed version with no plan_task and no value, and a plan version that starts its run again", `
			with added as (
				insert into artifact_versions (artifact_id, number, markdown) values ($1, 2, $2), ($1, 3, $3) returning id, number
			)
			insert into artifact_version_forms (version_id, task_run_starts)
			select id, '{"review":3}'::jsonb from added where number = 3`, plan.ID, markerless, noFillTask)
		if fixture.saved {
			apitest.SeedExec(t, database, "give the malformed version the empty value a save of its text stores", `
				insert into artifact_version_forms (version_id, task_run_starts)
				select id, '{}'::jsonb from artifact_versions where artifact_id = $1 and number = 2
				on conflict (version_id) do update set task_run_starts = excluded.task_run_starts`, plan.ID)
		}
		var starts string
		if err := database.Pool.QueryRow(testwait.Context(t), `
			select jsonb_object_agg(v.number, f.task_run_starts)::text
			from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
			where v.artifact_id = $1`, plan.ID).Scan(&starts); err != nil || starts != fixture.starts {
			t.Fatalf("%s: the versions hold %s, want %s: %v", fixture.name, starts, fixture.starts, err)
		}
		for _, path := range noFillVersionPaths(plan.ID, 3) {
			noFillAssertReviewIdentity(t, fixture.name+" "+path, apitest.CountedGet(t, handler, path), plan.RefKey+"#review@3")
		}
	}
}

func TestBothVersionAPIsPreserveMalformedBoundaryRefusals(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateArtifactIssue(t, handler)
	for _, fixture := range []struct {
		name   string
		starts any
		schema int
		code   string
	}{
		{name: "empty-map", starts: `{}`, code: "DOC_SCHEMA"},
		{name: "json-null", starts: `null`, code: "DOC_SCHEMA"},
		{name: "newer-schema", schema: pmdoc.SchemaVersion() + 1, code: "DOC_NEWER_CONTENT"},
	} {
		plan := testserver.CreateIssueDocument(t, handler, issue.Key, fixture.name+".md", noFillTask)
		noFillSeedMalformedBoundary(t, database, plan.ID, fixture.starts, fixture.schema)
		for _, path := range noFillVersionPaths(plan.ID, 3) {
			reply := apitest.CountedGet(t, handler, path)
			if got := apitest.ResponseCode(t, reply); reply.Code != http.StatusConflict || got != fixture.code {
				t.Errorf("%s %s: expected 409 %s: HTTP %d %s", fixture.name, path, fixture.code, reply.Code, reply.Body)
			}
		}
	}
}

const (
	noFillKept      = ":::plan_task{#keep steps=\"tester\"}\nKeep this task.\n:::\n"
	noFillMalformed = ":::unknown\nThe plan_task history cannot be parsed.\n:::\n"
)

func noFillRestartedPlan(t *testing.T, handler http.Handler) model.Artifact {
	t.Helper()
	plan := testserver.CreateIssueDocument(t, handler, apitest.CreateArtifactIssue(t, handler).Key, "plan.md", noFillKept+"\n"+noFillTask)
	for i, op := range []map[string]any{
		{"op": "replace", "find": "Keep this task.", "with": "Keep the first task."},
		{"op": "delete", "block": "review"},
		{"op": "replace", "find": "Keep the first task.", "with": "Keep the only task."},
		{"op": "insert", "after": "end", "markdown": noFillTask},
		{"op": "replace", "find": "Review the draft.", "with": "Review the edit."},
	} {
		var precondition map[string]string
		if op["op"] == "delete" {
			precondition = apitest.UploadBase(t, handler, plan.ID)
		}
		apitest.EditToVersionFrom(t, handler, plan.ID, i+2, precondition, op)
	}
	return plan
}

func noFillReviewedPlan(t *testing.T, handler http.Handler, issueKey, name string) model.Artifact {
	t.Helper()
	plan := testserver.CreateIssueDocument(t, handler, issueKey, name, noFillTask)
	apitest.EditToVersion(t, handler, plan.ID, 2, map[string]any{"op": "replace", "find": "the draft", "with": "the edit"})
	apitest.EditToVersion(t, handler, plan.ID, 3, map[string]any{"op": "replace", "find": "the edit", "with": "the result"})
	return plan
}

func noFillStampFromOtherBuilds(t *testing.T, database *store.Store, document string) {
	t.Helper()
	apitest.SeedExec(t, database, "stamp each version before 6 from another renderer", `
		update artifact_versions set renderer_version = case when number = 2 then $2::int + 1 else $2::int - number end
		where artifact_id = $1 and number < 6`, document, pmdoc.RendererVersion)
	apitest.SeedExec(t, database, "leave the schema version of the stamped versions 1, 2, 3 and 5 undeclared", `
		update artifact_version_forms f set schema_version = null
		from artifact_versions v where v.id = f.version_id and v.artifact_id = $1 and v.number in (1, 2, 3, 5)`, document)
}

func noFillHoldReads(t *testing.T, handler http.Handler, trace *noFillHistoryReads, plan model.Artifact, version int, starts map[string]int, wantNumbers []int, wantPages bool) {
	t.Helper()
	want := make(map[string]string, len(starts))
	for id, start := range starts {
		want[id] = fmt.Sprintf("%s#%s@%d", plan.RefKey, id, start)
	}
	for _, path := range noFillVersionPaths(plan.ID, version) {
		reply := apitest.CountedGet(t, handler, path)
		statements := trace.Take()
		numbers, _ := trace.takeExact()
		if reply.Code != http.StatusOK {
			t.Fatalf("%s: HTTP %d: %s", path, reply.Code, reply.Body)
		}
		answer := apitest.DecodeBody[apitest.VersionBlocksAnswer](t, reply)
		got := make(map[string]string, len(*answer.Blocks))
		for _, block := range *answer.Blocks {
			got[block.ID] = block.BlockID
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s: identities %v, want %v", path, got, want)
		}
		slices.Sort(numbers)
		if !slices.Equal(numbers, wantNumbers) {
			t.Errorf("%s read the text of versions %v, want %v", path, numbers, wantNumbers)
		}
		if pages := noFillHistorySQL(statements); pages != wantPages {
			t.Errorf("%s paged through the version texts=%t, want %t", path, pages, wantPages)
		}
	}
}

func TestBothVersionAPIsReadOnlyTheRestartBoundaryOfAnIndexedHistoryFromOtherRenderers(t *testing.T) {
	t.Parallel()
	trace := &noFillHistoryReads{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: trace})
	plan := noFillRestartedPlan(t, handler)
	noFillClearMaps(t, database, plan.ID)
	noFillStampFromOtherBuilds(t, database, plan.ID)
	want := map[string]int{"keep": 1, "review": 5}
	noFillHoldReads(t, handler, trace, plan, 6, want, []int{4}, false)
	apitest.SeedExec(t, database, "omit the stamp of version 2", `
		update artifact_versions set renderer_version = null, document_token = null where artifact_id = $1 and number = 2`, plan.ID)
	noFillHoldReads(t, handler, trace, plan, 6, want, []int{2, 4}, false)
	apitest.SeedExec(t, database, "leave only the current version indexed", `
		delete from document_indexed_versions where artifact_id = $1 and version < 6`, plan.ID)
	noFillHoldReads(t, handler, trace, plan, 6, want, nil, true)
}

func TestBothVersionAPIsReadNoEarlierTextWhereTheSavedStartsAndTheIndexAgree(t *testing.T) {
	t.Parallel()
	trace := &noFillHistoryReads{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: trace})
	plan := noFillRestartedPlan(t, handler)
	noFillStampFromOtherBuilds(t, database, plan.ID)
	apitest.SeedExec(t, database, "omit the stamp of version 2", `
		update artifact_versions set renderer_version = null, document_token = null where artifact_id = $1 and number = 2`, plan.ID)
	noFillHoldReads(t, handler, trace, plan, 6, map[string]int{"keep": 1, "review": 5}, nil, false)
	noFillHoldReads(t, handler, trace, plan, 4, map[string]int{"keep": 1}, nil, false)
}

func TestBothVersionAPIsReadTheTextWhereTheSavedStartsAndTheIndexDiffer(t *testing.T) {
	t.Parallel()
	trace := &noFillHistoryReads{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: trace})
	plan := noFillRestartedPlan(t, handler)
	apitest.SeedExec(t, database, "save a run of review that continues through its removal", `
		update artifact_version_forms f set task_run_starts = '{"keep":1,"review":1}'
		from artifact_versions v where v.id = f.version_id and v.artifact_id = $1`, plan.ID)
	noFillHoldReads(t, handler, trace, plan, 6, map[string]int{"keep": 1, "review": 5}, []int{4}, true)
}

func TestBothVersionAPIsReadARestartBoundaryWhoseSavedStartsDoNotRuleOutTheTask(t *testing.T) {
	t.Parallel()
	trace := &noFillHistoryReads{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: trace})
	issue := apitest.CreateArtifactIssue(t, handler)
	for _, fixture := range []struct {
		name     string
		boundary any
	}{
		{name: "no-saved-starts"},
		{name: "saved-starts-with-the-task", boundary: `{"review":1}`},
	} {
		plan := noFillReviewedPlan(t, handler, issue.Key, fixture.name+".md")
		apitest.SeedExec(t, database, "save a restart at version 3", `
			update artifact_version_forms f set task_run_starts = case when v.number = 3 then '{"review":3}' else $2::jsonb end
			from artifact_versions v where v.id = f.version_id and v.artifact_id = $1 and v.number > 1`, plan.ID, fixture.boundary)
		apitest.SeedExec(t, database, "index version 2 with no blocks", `
			update document_block_text_store set kept_text = null where artifact_id = $1 and block_id = 'review' and version = 2`, plan.ID)
		noFillHoldReads(t, handler, trace, plan, 3, map[string]int{"review": 1}, []int{2}, true)
	}
}

func TestBothVersionAPIsStartATaskAfterAnUnreadableVersionThatHeldNoTask(t *testing.T) {
	t.Parallel()
	trace := &noFillHistoryReads{}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: trace, BrowserPeers: true, Settle: time.Hour})
	documentService := deps.Docs.(*docs.Service)
	plan := testserver.CreateIssueDocument(t, handler, apitest.CreateArtifactIssue(t, handler).Key, "plan.md", "Intro.\n\nfoo <div>x</div> bar\n")
	edit := func(find, with string) {
		t.Helper()
		if edited := apitest.EditDocument(t, handler, plan.ID, map[string]any{
			"ops": []map[string]any{{"op": "replace", "find": find, "with": with}},
		}); edited.Code != http.StatusOK {
			t.Fatalf("replace %q: HTTP %d: %s", find, edited.Code, edited.Body)
		}
	}
	apitest.ReplaceTextAsABrowserDoes(t, documentService, plan.ID, "foo ", "")
	edit("Intro.", "Start.")
	apitest.WriteBrowserDocument(t, documentService, plan.ID, noFillTask)
	edit("the draft", "the edit")

	var newest, first int
	var before, starts string
	var indexed bool
	if err := database.Pool.QueryRow(testwait.Context(t), `
		select task.newest, task.first, v.markdown, f.task_run_starts::text,
			exists (select from document_indexed_versions m where m.artifact_id = $1 and m.version = v.number)
		from (
			select max(number) as newest, min(number) filter (where markdown like '%plan_task%') as first
			from artifact_versions where artifact_id = $1
		) as task
		join artifact_versions v on v.artifact_id = $1 and v.number = task.first - 1
		join artifact_version_forms f on f.version_id = v.id`, plan.ID).Scan(&newest, &first, &before, &starts, &indexed); err != nil {
		t.Fatalf("read the version before the task: %v", err)
	}
	if _, err := pmdoc.VersionSource(before); err == nil || starts != "{}" || !indexed {
		t.Fatalf("version %d before the task: text %q reads with error %v, saved starts %s, indexed=%t; want unreadable text, {} and an index",
			first-1, before, err, starts, indexed)
	}
	noFillHoldReads(t, handler, trace, plan, newest, map[string]int{"review": first}, nil, false)
}

func TestBothVersionAPIsRefuseAnUnreadableVersionInsideARun(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateArtifactIssue(t, handler)
	for _, fixture := range []struct {
		name, seed string
		savedMaps  bool
		code       string
	}{
		{name: "unstamped", code: "DOC_SCHEMA", seed: `
			update artifact_versions set renderer_version = null, document_token = null where artifact_id = $1 and number = 2`},
		{name: "saved run across a version with no starts", code: "DOC_SCHEMA", savedMaps: true, seed: `
			update artifact_version_forms f set task_run_starts = null
			from artifact_versions v where v.id = f.version_id and v.artifact_id = $1 and v.number = 2`},
		{name: "newer schema", code: "DOC_NEWER_CONTENT", seed: `
			update artifact_version_forms f set schema_version = 1000000
			from artifact_versions v where v.id = f.version_id and v.artifact_id = $1 and v.number = 2`},
		{name: "newer schema with saved starts", code: "DOC_NEWER_CONTENT", savedMaps: true, seed: `
			update artifact_version_forms f set schema_version = 1000000
			from artifact_versions v where v.id = f.version_id and v.artifact_id = $1 and v.number = 2`},
	} {
		plan := noFillReviewedPlan(t, handler, issue.Key, strings.ReplaceAll(fixture.name, " ", "-")+".md")
		noFillMakeVersionTwoUnreadable(t, database, plan.ID)
		if !fixture.savedMaps {
			noFillClearMaps(t, database, plan.ID)
		}
		apitest.SeedExec(t, database, fixture.name, fixture.seed, plan.ID)
		for _, path := range noFillVersionPaths(plan.ID, 3) {
			reply := apitest.CountedGet(t, handler, path)
			if got := apitest.ResponseCode(t, reply); reply.Code != http.StatusConflict || got != fixture.code {
				t.Errorf("%s %s: expected 409 %s: HTTP %d %s", fixture.name, path, fixture.code, reply.Code, reply.Body)
			}
		}
	}
}

func TestBothVersionAPIsTrustTheIndexForAStampedUnreadableVersionThatTheTaskWriterRefuses(t *testing.T) {
	t.Parallel()
	trace := &noFillHistoryReads{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: trace})
	plan := noFillReviewedPlan(t, handler, apitest.CreateArtifactIssue(t, handler).Key, "plan.md")
	noFillMakeVersionTwoUnreadable(t, database, plan.ID)
	noFillClearMaps(t, database, plan.ID)
	noFillHoldReads(t, handler, trace, plan, 3, map[string]int{"review": 1}, nil, false)
}

func noFillMakeVersionTwoUnreadable(t *testing.T, database *store.Store, document string) {
	t.Helper()
	apitest.SeedExec(t, database, "store a version 2 that no parser reads", `
		update artifact_versions set markdown = $2 where artifact_id = $1 and number = 2`, document, noFillMalformed)
	apitest.SeedExec(t, database, "leave the schema version of version 2 undeclared", `
		update artifact_version_forms f set schema_version = null
		from artifact_versions v where v.id = f.version_id and v.artifact_id = $1 and v.number = 2`, document)
}
