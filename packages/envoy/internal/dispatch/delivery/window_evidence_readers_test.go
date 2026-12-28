package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func windowEvidenceRequest(t *testing.T, pool *store.Pool) (*store.Pool, context.Context) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `alter table ci_lane_head_holds enable row level security;
		create policy window_evidence_nonrequest_probe on ci_lane_head_holds using (not (select public.dispatch_request_role()));
		create policy window_evidence_probe on ci_lane_head_holds as restrictive to dispatch_app using (false) with check (false)`); err != nil {
		t.Fatal(err)
	}
	request := storetest.Request(t, &store.Store{Pool: pool}).Pool
	// The rules that the route of the window's tail declares.
	ctx := store.WithOwnerRules(store.WithViewer(t.Context(), store.Viewer{Open: true}), t.Name(), []store.OwnerRule{
		store.OwnerReadsRepositoryReferences, store.OwnerReadsMergeBatches,
	})
	return request, ctx
}

func requireClosed(t *testing.T, what string, err error) {
	t.Helper()
	if !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Fatalf("%s answers %v; want SQLSTATE 42501", what, err)
	}
}

func TestWindowEvidenceScalarsKeepRawRowsDeniedAndTheirSnapshot(t *testing.T) {
	t.Parallel()
	w := newEventWindowTest(t)
	w.status(w.sha, 100, "success", w.at)
	stale := w.view()
	w.project(stale)
	w.requireDecision("current projection", true, false)
	for _, relation := range []string{"ci_head_evidence", "ci_lane_covers", "ci_receipt_debts", "ci_receipt_uncovered"} {
		_, err := w.reader.Exec(w.readCtx, `select from `+pgx.Identifier{"public", relation}.Sanitize())
		requireClosed(t, "a raw read of "+relation, err)
	}
	var count int
	if err := w.reader.QueryRow(w.readCtx, `select count(*) from ci_lane_head_holds`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("raw ci_lane_head_holds rows=%d, %v; want none", count, err)
	}
	tx, err := w.reader.BeginTx(w.readCtx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(w.readCtx)
	var before json.RawMessage
	if before, err = readWindowEvidence(w.readCtx, tx, "acme/widgets", w.sha); err != nil {
		t.Fatal(err)
	}
	w.answer(101, 102, "failure", w.at.Add(time.Minute))
	after, err := readWindowEvidence(w.readCtx, tx, "acme/widgets", w.sha)
	if err != nil || string(after) != string(before) {
		t.Fatalf("snapshot evidence changed from %s to %s: %v", before, after, err)
	}
	current := mustWindowEvidence(t, w.readCtx, w.reader, w.sha)
	if string(current) == string(before) {
		t.Fatal("new request snapshot did not observe the evidence change")
	}
	w.requireDecision("new canonical evidence", false, true)
	w.exec(`update pull_request_event_window_checks
		set settlement = jsonb_set(settlement, '{evidence,generation}', '0'::jsonb)
		where repo = 'acme/widgets' and number = 7`)
	w.exec(`alter function public.dispatch_ci_head_generation(text, text, bigint) security invoker`)
	_, err = ReadWindow(w.readCtx, w.reader, "acme/widgets")
	requireClosed(t, "a window without the generation boundary", err)
	w.exec(`alter function public.dispatch_ci_head_generation(text, text, bigint) security definer`)
	w.requireDecision("restored generation boundary", false, true)
}

func TestWindowReceiptCurrentnessNeedsItsNarrowOwnerBoundary(t *testing.T) {
	t.Parallel()
	w := newEventWindowTest(t)
	w.status(w.sha, 100, "success", w.at)
	w.project(w.view())
	w.receipt(w.sha, 103)
	w.exec(`update pull_request_event_window_checks c
		set settlement = jsonb_set(c.settlement, '{evidence,generation}', to_jsonb(e.generation))
		from public.ci_window_evidence_stamp('acme/widgets', $1) e
		where c.repo = 'acme/widgets' and c.number = 7 and c.head_sha = $1`, w.sha)
	w.requireDecision("uncovered receipt", false, true)
	w.exec(`alter function public.dispatch_ci_receipts_current(text, text) security invoker`)
	_, err := ReadWindow(w.readCtx, w.reader, "acme/widgets")
	requireClosed(t, "a window without the receipt boundary", err)
	w.exec(`alter function public.dispatch_ci_receipts_current(text, text) security definer`)
	w.requireDecision("restored receipt boundary", false, true)
}

func TestARequestLearnsTheRepositoryIDOnlyOfANameWhoseRunsItReads(t *testing.T) {
	t.Parallel()
	w := newEventWindowTest(t)
	w.exec(`insert into ci_check_runs (check_run_id, repo, repository_id, head_sha, stub, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		values (1, 'acme/before-the-rename', 517, $1, true, now(), now(), 1, 1, ''), (2, 'acme/widgets', 517, $1, true, now(), now(), 1, 1, '')`, w.sha)
	w.exec(`create policy window_check_runs_probe on ci_check_runs as restrictive to dispatch_app using (repo <> 'acme/before-the-rename')`)
	for repo, want := range map[string]int64{"Acme/Widgets": 517, "acme/before-the-rename": 0, "acme/unknown": 0} {
		var id int64
		if err := w.reader.QueryRow(w.readCtx, `select repository_id from public.ci_window_evidence_stamp($1, $2)`, repo, w.sha).Scan(&id); err != nil || id != want {
			t.Errorf("a request finds repository %d of %s, %v; want %d", id, repo, err, want)
		}
	}
	if owner := mustRepositoryID(t, w.ctx, w.pool, "acme/before-the-rename"); owner != 517 {
		t.Errorf("the owner finds repository %d of the name before the rename; want 517", owner)
	}
}

func mustRepositoryID(t *testing.T, ctx context.Context, q store.Queryer, repo string) (id int64) {
	t.Helper()
	if err := q.QueryRow(ctx, `select public.ci_evidence_repository_id($1)`, repo).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestWindowFilesReadHiddenInvalidationWithoutElevatingContent(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedWindowRepository(t, ctx, pool)
	seedApprovedSeven(t, ctx, pool, "h1")
	if _, err := pool.Exec(ctx, `insert into merge_window_code_owners (repo, base_sha, path, content, unread, read_at)
		values ('acme/widgets', 'base', 'CODEOWNERS', '* @alice', '', now());
		insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at)
		values ('acme/widgets', 7, 'h1', 'main', '{visible.go}', '', '2026-12-01');
		insert into merge_window_base_force_pushes (repo, base_ref, pushed_at, invalidated_at)
		values ('acme/widgets', 'main', '2026-12-02', '2026-12-02')`); err != nil {
		t.Fatal(err)
	}
	request, readCtx := windowEvidenceRequest(t, pool)
	assertFiles := func(want bool) {
		t.Helper()
		read, err := ReadWindow(readCtx, request, "acme/widgets")
		if err != nil || len(read.PullRequests) != 1 || read.PullRequests[0].filesRead != want {
			t.Fatalf("file read = %+v, %v; want filesRead=%t", read.PullRequests, err, want)
		}
	}
	assertFiles(false)
	_, err := request.Exec(readCtx, `select from merge_window_base_force_pushes`)
	requireClosed(t, "a raw read of the force pushes", err)
	if _, err := pool.Exec(ctx, `alter function public.dispatch_window_file_list_current(text, text, timestamptz) security invoker`); err != nil {
		t.Fatal(err)
	}
	_, err = ReadWindow(readCtx, request, "acme/widgets")
	requireClosed(t, "a window without the file boundary", err)
	if _, err := pool.Exec(ctx, `alter function public.dispatch_window_file_list_current(text, text, timestamptz) security definer;
		update pull_request_window_files set read_at = '2026-12-03' where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	assertFiles(true)
	if _, err := pool.Exec(ctx, `alter table pull_request_window_files enable row level security;
		create policy window_files_content_probe on pull_request_window_files as restrictive to dispatch_app using (false);
		alter table merge_window_code_owners enable row level security;
		create policy window_owners_content_probe on merge_window_code_owners as restrictive to dispatch_app using (false)`); err != nil {
		t.Fatal(err)
	}
	assertFiles(false)
	read, err := ReadWindow(readCtx, request, "acme/widgets")
	if err != nil || read.CodeOwners != nil {
		t.Fatalf("hidden CODEOWNERS content leaked: %+v, %v", read.CodeOwners, err)
	}
}

// TestTheWindowAnswersTheSameOnceItsServerTablesClose reads the window through the request pool, whose reads of the merge
// queue run as the owner, and the window's views under two roles: a request's role that no policy takes for one, and the
// read login. The control gives the closed tables back.
func TestTheWindowAnswersTheSameOnceItsServerTablesClose(t *testing.T) {
	t.Parallel()
	w := newEventWindowTest(t)
	w.status(w.sha, 100, "success", w.at)
	w.project(w.view())
	w.receipt(w.sha, 103)
	w.exec(`update pull_request_event_window_checks c
		set settlement = jsonb_set(c.settlement, '{evidence,generation}', to_jsonb(e.generation))
		from public.ci_window_evidence_stamp('acme/widgets', $1) e
		where c.repo = 'acme/widgets' and c.number = 7 and c.head_sha = $1`, w.sha)
	w.exec(`insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at) values
			('acme/widgets', 7, $1, 'main', '{old.go}', '', '2026-12-01'),
			('acme/widgets', 8, 'h8', 'main', '{new.go}', '', '2026-12-03')`, w.sha)
	w.exec(`insert into merge_window_base_force_pushes (repo, base_ref, pushed_at, invalidated_at)
		values ('acme/widgets', 'main', '2026-12-02', '2026-12-02')`)
	w.exec(`insert into merge_bot_queue_reads (repo, read_at, groups, entries)
		select 'acme/widgets', $1::timestamptz, public.merge_window_queue_groups(entries), entries
		from jsonb_build_array(jsonb_build_object('number', 7, 'head', $2::text, 'position', 1, 'state', 'QUEUED')) entries`, w.at, w.sha)
	const views = `select concat(
		(select string_agg(number || ' ' || array_to_string(files, ','), ';' order by number) from merge_window_current_file_lists),
		' checks:', (select string_agg(number || ' ' || head_sha, ';' order by number) from pull_request_serving_window_checks))`
	const reopened = `alter table ci_head_evidence disable row level security; grant select on ci_head_evidence to dispatch_app;
		alter table ci_lane_covers disable row level security; grant select on ci_lane_covers to dispatch_app;
		alter table ci_receipt_debts disable row level security; grant select on ci_receipt_debts to dispatch_app;
		alter table merge_window_base_force_pushes disable row level security; grant select on merge_window_base_force_pushes to dispatch_app`
	requireWindow := func(who, closed, before string) {
		t.Helper()
		if closed != before {
			t.Errorf("%s reads %s, and %s while the tables were open", who, closed, before)
		}
		if !strings.Contains(closed, "8 new.go checks:") || strings.Contains(closed, "old.go") || strings.Contains(closed, "checks:7") {
			t.Errorf("%s reads %s, want the file list of #8 alone and no checks of #7", who, closed)
		}
	}

	suffix := uuid.NewString()[:8]
	open, login := "window_open_"+suffix, "window_login_"+suffix
	err := pgx.BeginFunc(w.ctx, w.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(w.ctx, `create role `+open+` nologin nosuperuser nobypassrls in role dispatch_app;
			create role `+login+` nologin nosuperuser nobypassrls;
			grant usage on schema public to `+login+`; grant select on all tables in schema public to `+login+`;
			grant `+open+`, `+login+` to current_user with set true, inherit false;
			set local dispatch.viewer_sees = ''; set local dispatch.viewer_person = 'reader'; set local dispatch.viewer_session = '';
			set local dispatch.viewer_project = ''; set local dispatch.viewer_open = 'true'`); err != nil {
			return err
		}
		read := func(role, before string) (seen string, err error) {
			probe, err := tx.Begin(w.ctx)
			if err != nil {
				return "", err
			}
			defer probe.Rollback(w.ctx)
			if _, err := probe.Exec(w.ctx, before+`; set local role `+role); err != nil {
				return "", err
			}
			err = probe.QueryRow(w.ctx, views).Scan(&seen)
			return seen, err
		}
		for _, role := range []string{open, login} {
			closed, err := read(role, `select`)
			if err != nil {
				return fmt.Errorf("read the window's views as %s: %w", role, err)
			}
			before, err := read(role, reopened)
			if err != nil {
				return fmt.Errorf("read the window's views as %s while the tables were open: %w", role, err)
			}
			requireWindow(role, closed, before)
		}
		_, err := tx.Exec(w.ctx, `revoke select on all tables in schema public from `+login+`; revoke usage on schema public from `+login+`;
			drop role `+open+`, `+login)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	request := func() string {
		t.Helper()
		var seen string
		if err := w.reader.QueryRow(w.readCtx, views).Scan(&seen); err != nil {
			t.Fatalf("read the window's views as a request: %v", err)
		}
		window, err := ReadWindow(w.readCtx, w.reader, "acme/widgets")
		if err != nil {
			t.Fatalf("read the window as a request: %v", err)
		}
		if len(window.Queue) != 1 || window.Queue[0].Number != 7 {
			t.Fatalf("a request reads the queue %+v, want #7 alone", window.Queue)
		}
		tail, err := ReadWindowTail(w.readCtx, w.reader, "acme/widgets", mergewindow.QueueCaps{}, w.at)
		if err != nil {
			t.Fatalf("read the window's tail as a request: %v", err)
		}
		answer, err := json.Marshal([]any{seen, window, tail})
		if err != nil {
			t.Fatal(err)
		}
		return string(answer)
	}
	closed := request()
	w.exec(reopened)
	requireWindow("a request", closed, request())
}

func TestCIEvidenceDefinersGrantOnlyOpaqueRequestReads(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	request, readCtx := windowEvidenceRequest(t, pool)
	for _, function := range []struct{ signature, call string }{
		{"public.dispatch_ci_head_generation(text, text, bigint)", "select public.dispatch_ci_head_generation('acme/widgets', 'h1', 0)"},
		{"public.dispatch_ci_receipts_current(text, text)", "select public.dispatch_ci_receipts_current('acme/widgets', 'h1')"},
		{"public.dispatch_ci_repository_id(text)", "select public.dispatch_ci_repository_id('acme/widgets')"},
		{"public.dispatch_window_file_list_current(text, text, timestamptz)", "select public.dispatch_window_file_list_current('acme/widgets', 'main', now())"},
	} {
		var app, other, definer, pinned, stable, scalar bool
		if err := pool.QueryRow(ctx, `select has_function_privilege('dispatch_app', p.oid, 'EXECUTE'),
			exists (select from pg_roles r where r.rolname in ('dispatch_reader', 'dispatch_row_limited', 'dispatch_dump_reader')
				and has_function_privilege(r.oid, p.oid, 'EXECUTE')) or exists
				(select from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) a where a.grantee = 0 and a.privilege_type = 'EXECUTE'),
			p.prosecdef, p.proconfig @> array['search_path=pg_catalog, public, pg_temp'],
			p.provolatile = 's', not p.proretset and p.prorettype in ('boolean'::regtype, 'bigint'::regtype)
			from pg_proc p where p.oid = $1::regprocedure`, function.signature).Scan(&app, &other, &definer, &pinned, &stable, &scalar); err != nil {
			t.Fatal(err)
		}
		if !app || other || !definer || !pinned || !stable || !scalar {
			t.Fatalf("%s app=%t other=%t definer=%t pinned=%t stable=%t scalar=%t", function.signature, app, other, definer, pinned, stable, scalar)
		}
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local role dispatch_row_limited`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, function.call)
			return err
		})
		if !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Fatalf("dispatch_row_limited invoking %s answered %v; want SQLSTATE 42501", function.signature, err)
		}
	}
	var generation int64
	if err := request.QueryRow(readCtx, `select public.dispatch_ci_head_generation('another/repo', 'missing-head', 0)`).Scan(&generation); err != nil || generation != 0 {
		t.Fatalf("absent generation = %d, %v; want zero", generation, err)
	}
	if err := request.QueryRow(readCtx, `select public.dispatch_ci_head_generation('another/repo', 'missing-head')`).Scan(&generation); !store.ReadSQLState(err).Is(pgerrcode.UndefinedFunction) {
		t.Fatalf("wrong scalar signature = %v; want SQLSTATE 42883", err)
	}
}

func TestCIEvidenceInvokersKeepNonrequestSourcePrivileges(t *testing.T) {
	t.Parallel()
	w := newEventWindowTest(t)
	w.status(w.sha, 100, "success", w.at)
	w.project(w.view())
	w.exec(`insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at)
		values ('acme/widgets', 7, $1, 'main', '{visible.go}', '', '2026-12-01')`, w.sha)
	tx, err := w.pool.Begin(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(w.ctx)
	role := "ci_evidence_" + uuid.NewString()[:8]
	quoted := pgx.Identifier{role}.Sanitize()
	if _, err := tx.Exec(w.ctx, `create role `+quoted+` nologin nosuperuser nobypassrls;
		grant `+quoted+` to current_user with set true;
		grant usage on schema public to `+quoted+`;
		grant select on all tables in schema public to `+quoted+`;
		set local role `+quoted); err != nil {
		t.Fatal(err)
	}
	for _, function := range []string{
		"public.dispatch_ci_head_generation(text, text, bigint)",
		"public.dispatch_ci_receipts_current(text, text)",
		"public.dispatch_ci_repository_id(text)",
		"public.dispatch_window_file_list_current(text, text, timestamptz)",
	} {
		var allowed bool
		if err := tx.QueryRow(w.ctx, `select has_function_privilege(current_user, $1, 'EXECUTE')`, function).Scan(&allowed); err != nil || allowed {
			t.Fatalf("nonrequest role can invoke %s: %t, %v", function, allowed, err)
		}
	}
	stamp := fmt.Sprintf(`select count(*) from public.ci_window_evidence_stamp('acme/widgets', '%s')`, w.sha)
	current := `select count(*) from public.pull_request_event_window_checks c
		where c.repo = 'acme/widgets' and public.ci_window_evidence_current(c.repo, c.head_sha, c.settlement)`
	files := `select public.merge_window_file_list_current('acme/widgets', 'main', '2026-12-01')`
	fileView := `select count(*) from public.merge_window_current_file_lists where repo = 'acme/widgets'`
	checkView := `select count(*) from public.pull_request_serving_window_checks where repo = 'acme/widgets'`
	for _, query := range []string{stamp, current, fileView, checkView} {
		var count int
		if err := tx.QueryRow(w.ctx, query).Scan(&count); err != nil || count != 1 {
			t.Fatalf("nonrequest caller of %s = %d, %v; want one", query, count, err)
		}
	}
	var fresh bool
	if err := tx.QueryRow(w.ctx, files).Scan(&fresh); err != nil || !fresh {
		t.Fatalf("nonrequest file currentness=%t, %v; want true", fresh, err)
	}
	for _, control := range []struct{ name, source, query string }{
		{"stamp/ci_check_runs", "ci_check_runs", stamp},
		{"stamp/ci_lane_controls", "ci_lane_controls", stamp},
		{"stamp/ci_event_gaps", "ci_event_gaps", stamp},
		{"stamp/ci_head_evidence", "ci_head_evidence", stamp},
		{"current/ci_event_positions", "ci_event_positions", current},
		{"current/ci_commit_statuses", "ci_commit_statuses", current},
		{"current/ci_receipt_debts", "ci_receipt_debts", current},
		{"current/ci_lane_covers", "ci_lane_covers", current},
		{"current/applied_deliveries", "applied_deliveries", current},
		{"current/ci_event_held", "ci_event_held", current},
		{"files/merge_window_base_force_pushes", "merge_window_base_force_pushes", files},
		{"fileView/merge_window_base_force_pushes", "merge_window_base_force_pushes", fileView},
		{"fileView/pull_request_window_files", "pull_request_window_files", fileView},
		{"checkView/pull_request_window_checks", "pull_request_window_checks", checkView},
		{"checkView/pull_request_event_window_checks", "pull_request_event_window_checks", checkView},
		{"checkView/ci_lane_serving", "ci_lane_serving", checkView},
		{"checkView/ci_head_evidence", "ci_head_evidence", checkView},
		{"checkView/ci_receipt_debts", "ci_receipt_debts", checkView},
	} {
		t.Run(control.name, func(t *testing.T) {
			probe, err := tx.Begin(w.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer probe.Rollback(w.ctx)
			if _, err := probe.Exec(w.ctx, `reset role; revoke select on `+pgx.Identifier{"public", control.source}.Sanitize()+` from `+quoted+`; set local role `+quoted); err != nil {
				t.Fatal(err)
			}
			var ignored any
			if err := probe.QueryRow(w.ctx, control.query).Scan(&ignored); !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Fatalf("invoker without %s SELECT answered %v; want SQLSTATE 42501", control.source, err)
			}
		})
	}
}
