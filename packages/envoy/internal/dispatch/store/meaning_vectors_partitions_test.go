package store

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

func TestMeaningVectorProjectRecreateAfterReset(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	exec := func(statement string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`insert into projects (key,name,default_assignee) values ('MVRESET','Reset','alice@example.test')`)
	// A partition outlives resetDatabase's truncation, regardless of who created it.
	exec(`create table if not exists public.meaning_vectors_p_mvreset partition of public.meaning_vectors for values in ('MVRESET')`)
	exec(`truncate public.projects cascade`)
	exec(`insert into projects (key,name,default_assignee) values ('MVRESET','Reset','alice@example.test')`)
}

func TestMeaningVectorProjectCreateTakesNoParentLock(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "production", true: "old DDL lock control"}[control], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := context.Background()
			if control {
				if _, err := db.Pool.Exec(ctx, `create function public.test_project_parent_lock() returns trigger language plpgsql as $$ begin lock table public.meaning_vectors in access exclusive mode; return new; end $$; create trigger test_project_parent_lock after insert on public.projects for each row execute function public.test_project_parent_lock()`); err != nil {
					t.Fatal(err)
				}
			}
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if _, err := tx.Exec(ctx, `insert into projects (key,name,default_assignee) values ('MVLOCK','Lock','alice@example.test')`); err != nil {
				t.Fatal(err)
			}
			var held bool
			if err := tx.QueryRow(ctx, `select exists(select 1 from pg_locks where pid=pg_backend_pid() and relation='public.meaning_vectors'::regclass and granted)`).Scan(&held); err != nil {
				t.Fatal(err)
			}
			if held != control {
				t.Fatalf("control=%t: project creation holds a meaning_vectors lock=%t", control, held)
			}
		})
	}
}

func TestMeaningVectorPartitionMovesDefaultRowsAndIsIdempotent(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `insert into projects (key,name,default_assignee) values ('MVMOVE','Move','alice@example.test');
		insert into meaning_vectors (project_key,kind,id,owner_id,author_kind,model,embedding)
		values ('MVMOVE','issue','MVMOVE-1','MVMOVE-1','user','test',
		  ('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536))`); err != nil {
		t.Fatal(err)
	}
	var before string
	if err := db.Pool.QueryRow(ctx, `select tableoid::regclass::text from meaning_vectors where project_key='MVMOVE'`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if before != "meaning_vectors_default" {
		t.Fatalf("control: before the maintenance pass the row is in %s, want default", before)
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("second maintenance pass is not idempotent: %v", err)
	}
	var after string
	var count int
	if err := db.Pool.QueryRow(ctx, `select min(tableoid::regclass::text), count(*) from meaning_vectors where project_key='MVMOVE'`).Scan(&after, &count); err != nil {
		t.Fatal(err)
	}
	if after != "meaning_vectors_p_mvmove" || count != 1 {
		t.Fatalf("after maintenance partition=%s rows=%d", after, count)
	}
	var cleanupDisabled bool
	if err := db.Pool.QueryRow(ctx, `select coalesce(reloptions @> array['vacuum_index_cleanup=off'], false)
		from pg_class where oid='meaning_vectors_p_mvmove'::regclass`).Scan(&cleanupDisabled); err != nil || cleanupDisabled {
		t.Fatalf("new partition disables index cleanup=%t, error=%v; maintenance owns the setting", cleanupDisabled, err)
	}
}

// TestEachAttachedPartitionGetsRowSecurityAndItsParentsPolicies holds one pass of
// EnsureMeaningVectorPartitions to giving every attached partition of meaning_vectors row security
// and the three policies of its parent's class, EM, each with its command, its kind and its roles:
// meaning_vectors_p_labl, which the pass's attach makes; meaning_vectors_p_mvbare, attached with
// neither, as a release before this one attached a partition; and meaning_vectors_p_mvpart,
// attached with row security, viewer and other_roles but no limited_reader, which the pass must
// give limited_reader alone, since create policy refuses a name the table already holds.
//
// Negative controls: `return s.secureMeaningVectorPartitions(ctx)` replaced by `return nil` in
// EnsureMeaningVectorPartitions fails the check after the pass, naming meaning_vectors_p_mvbare's
// row security and each of its policies and meaning_vectors_p_mvpart's limited_reader, and nothing
// else: the attach still gives meaning_vectors_p_labl all of them. `as restrictive` taken out of
// limited_reader's clauses in meaningVectorPartitionPolicies fails the kind check of limited_reader
// on all three partitions, which a check of the policy's name alone would pass.
func TestEachAttachedPartitionGetsRowSecurityAndItsParentsPolicies(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `insert into projects (key,name,default_assignee) values
		('MVBARE','Bare','alice@example.test'), ('MVPART','Part','alice@example.test');
		create table public.meaning_vectors_p_mvbare partition of public.meaning_vectors for values in ('MVBARE');
		create table public.meaning_vectors_p_mvpart partition of public.meaning_vectors for values in ('MVPART');
		alter table public.meaning_vectors_p_mvpart enable row level security;
		create policy viewer on public.meaning_vectors_p_mvpart for all to dispatch_app
			using (public.dispatch_rule_em(project_key, kind, id))
			with check (public.dispatch_rule_em(project_key, kind, id));
		create policy other_roles on public.meaning_vectors_p_mvpart for all to public
			using (not public.dispatch_request_role())
			with check (not public.dispatch_request_role())`); err != nil {
		t.Fatal(err)
	}
	// policy is one row of pg_policy: its command (polcmd, * for all), whether it is permissive,
	// its roles (public for PUBLIC) joined by commas in order, and its two expressions as
	// pg_get_expr prints them, empty where it has none.
	type policy struct {
		command, roles   string
		permissive       bool
		using, withCheck string
	}
	read := func(t *testing.T, table string) (bool, map[string]policy) {
		t.Helper()
		var rowSecurity bool
		if err := db.Pool.QueryRow(ctx, `select relrowsecurity from pg_class where oid = to_regclass($1)`,
			"public."+table).Scan(&rowSecurity); err != nil {
			t.Fatalf("read the row security of %s: %v", table, err)
		}
		rows, err := db.Pool.Query(ctx, `select p.polname::text, p.polcmd::text, p.polpermissive,
			array_to_string(array(select case when r = 0 then 'public' else r::regrole::text end
			  from unnest(p.polroles) as r order by 1), ','),
			coalesce(pg_get_expr(p.polqual, p.polrelid), ''), coalesce(pg_get_expr(p.polwithcheck, p.polrelid), '')
			from pg_policy p where p.polrelid = to_regclass($1)`, "public."+table)
		if err != nil {
			t.Fatalf("read the policies of %s: %v", table, err)
		}
		defer rows.Close()
		policies := map[string]policy{}
		for rows.Next() {
			var name string
			var p policy
			if err := rows.Scan(&name, &p.command, &p.permissive, &p.roles, &p.using, &p.withCheck); err != nil {
				t.Fatalf("scan a policy of %s: %v", table, err)
			}
			policies[name] = p
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the policies of %s: %v", table, err)
		}
		return rowSecurity, policies
	}

	// The state before the pass, which the check after it must see change.
	if rowSecurity, policies := read(t, "meaning_vectors_p_mvbare"); rowSecurity || len(policies) != 0 {
		t.Fatalf("control: before the pass meaning_vectors_p_mvbare has row security %t and policies %v, want neither", rowSecurity, policies)
	}
	if rowSecurity, policies := read(t, "meaning_vectors_p_mvpart"); !rowSecurity || len(policies) != 2 {
		t.Fatalf("control: before the pass meaning_vectors_p_mvpart has row security %t and policies %v, want row security, viewer and other_roles", rowSecurity, policies)
	} else if _, ok := policies["limited_reader"]; ok {
		t.Fatal("control: before the pass meaning_vectors_p_mvpart holds limited_reader")
	}

	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}

	// Each wanted expression is compared whole, after policyExpression has taken away what
	// pg_get_expr may add or leave out: the schema public before a function, the parentheses around
	// the whole, white space and the case of a keyword. So `dispatch_request_role()` without its
	// `not`, or a wrapper's call followed by `and false`, fails here and is not read as a match.
	want := map[string]policy{
		"viewer":         {command: "*", roles: "dispatch_app", permissive: true, using: "dispatch_rule_em(project_key, kind, id)", withCheck: "dispatch_rule_em(project_key, kind, id)"},
		"other_roles":    {command: "*", roles: "public", permissive: true, using: "not dispatch_request_role()", withCheck: "not dispatch_request_role()"},
		"limited_reader": {command: "r", roles: LimitedReaderRole, permissive: false, using: "dispatch_limited_rule_em(project_key, kind, id)"},
	}
	for _, table := range []string{"meaning_vectors_p_labl", "meaning_vectors_p_mvbare", "meaning_vectors_p_mvpart"} {
		rowSecurity, policies := read(t, table)
		if !rowSecurity {
			t.Errorf("%s has row security off after the pass", table)
		}
		for name, w := range want {
			got, ok := policies[name]
			switch {
			case !ok:
				t.Errorf("%s holds no policy %s after the pass", table, name)
			case got.command != w.command || got.permissive != w.permissive || got.roles != w.roles:
				t.Errorf("%s's policy %s is for command %s, permissive %t, to %s; want command %s, permissive %t, to %s",
					table, name, got.command, got.permissive, got.roles, w.command, w.permissive, w.roles)
			case policyExpression(got.using) != policyExpression(w.using) || policyExpression(got.withCheck) != policyExpression(w.withCheck):
				t.Errorf("%s's policy %s uses %q and checks %q; want it to use %q and check %q",
					table, name, got.using, got.withCheck, w.using, w.withCheck)
			}
		}
		for name := range policies {
			if _, ok := want[name]; !ok {
				t.Errorf("%s holds a policy %s beside its parent's three", table, name)
			}
		}
	}
}

// policyExpression is a policy expression with what pg_get_expr may add or leave out taken away:
// each `public.` before a name, every white space character, the case of a keyword, and each pair of
// parentheses that holds the whole expression. Nothing else is taken away, so two expressions that
// differ in any operator, call or argument stay different.
func policyExpression(expression string) string {
	expression = strings.ToLower(strings.ReplaceAll(expression, "public.", ""))
	expression = strings.Join(strings.Fields(expression), "")
	for len(expression) >= 2 && expression[0] == '(' && expression[len(expression)-1] == ')' {
		depth, wraps := 0, true
		for i, r := range expression {
			switch r {
			case '(':
				depth++
			case ')':
				depth--
			}
			if depth == 0 && i < len(expression)-1 {
				wraps = false
				break
			}
		}
		if !wraps {
			break
		}
		expression = expression[1 : len(expression)-1]
	}
	return expression
}

func TestMeaningVectorOrphanPartitionDoesNotStopOtherBuilds(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `insert into projects (key,name,default_assignee) values ('MVDROP','Drop','alice@example.test')`); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `delete from projects where key='MVDROP'`); err != nil {
		t.Fatal(err)
	}
	var orphan bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('public.meaning_vectors_p_mvdrop') is not null`).Scan(&orphan); err != nil || !orphan {
		t.Fatalf("control: orphan partition exists=%t, error=%v", orphan, err)
	}
	built, err := db.BuildMeaningVectorIndexes(ctx)
	if err != nil {
		t.Fatalf("an orphan partition stopped builds: %v", err)
	}
	var ready bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('public.meaning_vectors_p_labl_hnsw') is not null`).Scan(&ready); err != nil || !ready {
		t.Fatalf("other project's index ready=%t, built=%v, error=%v", ready, built, err)
	}
}

func TestMeaningVectorPartitionFailureDoesNotStopLaterAttachOrBuild(t *testing.T) {
	// Not parallel: it replaces the process-wide logger to check per-project errors.
	db := openLabelTestStore(t)
	ctx := context.Background()
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into projects (key,name,default_assignee) values
		('MVAA','Bad','alice@example.test'), ('MVAB','Also bad','alice@example.test'),
		('MVZZ','Good','alice@example.test');
		create table public.meaning_vectors_p_mvaa (unrelated integer);
		create table public.meaning_vectors_p_mvab (unrelated integer);
		update meaning_vectors_fill set done=true, paused=false, requires_backup=false`); err != nil {
		t.Fatal(err)
	}
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))

	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("per-project attach errors must not abort maintenance: %v", err)
	}
	var attached bool
	if err := db.Pool.QueryRow(ctx, `select exists(select 1 from pg_inherits
		where inhparent='public.meaning_vectors'::regclass
		and inhrelid='public.meaning_vectors_p_mvzz'::regclass)`).Scan(&attached); err != nil || !attached {
		t.Fatalf("later project attached=%t, error=%v", attached, err)
	}
	assertMeaningVectorPartitionLog(t, logs.String(), "MVAA", "ERROR")
	assertMeaningVectorPartitionLog(t, logs.String(), "MVAB", "ERROR")

	built, err := db.BuildMeaningVectorIndexes(ctx)
	if err != nil {
		t.Fatalf("partition errors stopped index build: %v", err)
	}
	var ready bool
	if err := db.Pool.QueryRow(ctx, `select exists(select 1 from pg_index
		where indexrelid=to_regclass('public.meaning_vectors_p_mvzz_hnsw')
		and indisvalid and indisready and indislive)`).Scan(&ready); err != nil || !ready {
		t.Fatalf("later project index ready=%t, built=%v, error=%v", ready, built, err)
	}
}

func TestMeaningVectorPartitionLockTimeoutIsInformational(t *testing.T) {
	// Not parallel: it replaces the process-wide logger to check the lock-timeout level.
	db := openLabelTestStore(t)
	ctx := context.Background()
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into projects (key,name,default_assignee) values
		('MVTIME1','One','alice@example.test'), ('MVTIME2','Two','alice@example.test')`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `lock table public.meaning_vectors_default in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("lock timeout must not abort maintenance: %v", err)
	}
	assertMeaningVectorPartitionLog(t, logs.String(), "MVTIME1", "INFO")
	assertMeaningVectorPartitionLog(t, logs.String(), "MVTIME2", "INFO")
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	var attached bool
	if err := db.Pool.QueryRow(ctx, `select exists(select 1 from pg_inherits
		where inhparent='public.meaning_vectors'::regclass
		and inhrelid='public.meaning_vectors_p_mvtime2'::regclass)`).Scan(&attached); err != nil || !attached {
		t.Fatalf("partition attached after lock release=%t, error=%v", attached, err)
	}
}

type cancelOnPartitionLog struct {
	logtest.Buffer
	cancel context.CancelFunc
}

func (w *cancelOnPartitionLog) Write(p []byte) (int, error) {
	n, err := w.Buffer.Write(p)
	w.cancel()
	return n, err
}

func TestMeaningVectorPartitionCancellationStopsLaterProjects(t *testing.T) {
	// Not parallel: it replaces the process-wide logger to cancel after the first failure.
	db := openLabelTestStore(t)
	ctx := context.Background()
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into projects (key,name,default_assignee) values
		('MVCA','Bad','alice@example.test'), ('MVCB','Also bad','alice@example.test'),
		('MVCZ','Good','alice@example.test');
		create table public.meaning_vectors_p_mvca (unrelated integer);
		create table public.meaning_vectors_p_mvcb (unrelated integer)`); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	logs := &cancelOnPartitionLog{cancel: cancel}
	logtest.SetDefault(t, slog.NewJSONHandler(logs, nil))

	err := db.EnsureMeaningVectorPartitions(cancelled)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("maintenance after cancellation: got %v, want context.Canceled", err)
	}
	assertMeaningVectorPartitionLog(t, logs.String(), "MVCA", "ERROR")
	if strings.Contains(logs.String(), `"project":"MVCB"`) || strings.Contains(logs.String(), `"project":"MVCZ"`) {
		t.Fatalf("maintenance logged later projects after cancellation: %s", logs.String())
	}
	var attached bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('public.meaning_vectors_p_mvcz') is not null`).Scan(&attached); err != nil || attached {
		t.Fatalf("later partition created=%t, error=%v", attached, err)
	}
}

func assertMeaningVectorPartitionLog(t *testing.T, output, project, level string) {
	t.Helper()
	found := false
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		var record struct {
			Level   string `json:"level"`
			Project string `json:"project"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode log %q: %v", line, err)
		}
		if record.Project == project {
			if record.Level != level {
				t.Fatalf("project %s log level=%s, want %s: %s", project, record.Level, level, output)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("no log for project %s: %s", project, output)
	}
}
