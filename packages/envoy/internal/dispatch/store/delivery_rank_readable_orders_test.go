package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

var queueAndRankTables = []string{
	"refs_forms_owed", "refs_grammar_owed", "refs_decisions_forms_owed",
	"delivery_rank_issue_revisions", "delivery_rank_project_revisions",
}

const queueAndRankRowsSQL = `select coalesce(string_agg(entry, ' ' order by entry collate "C"), '') from (
	select 'forms:' || kind || ':' || right(id::text, 2) as entry from refs_forms_owed
	union all select 'grammar:' || kind || ':' || right(id::text, 2) from refs_grammar_owed
	union all select 'decisions:' || kind || ':' || right(id::text, 2) from refs_decisions_forms_owed
	union all select issue_key || '=' || revision from delivery_rank_issue_revisions
	union all select project_key || '=' || revision from delivery_rank_project_revisions) stored`

const rankInputProbe = `
	create or replace function issue_planned_blocker_delivery_enabled() returns boolean
		language sql immutable parallel safe as $$ select true $$;
	create table rank_input_probe (issue_key text);
	grant insert on rank_input_probe to dispatch_app;
	create trigger rank_input_probe after insert on rank_input_probe
		for each row execute function delivery_rank_queue_inputs()`

func queueAndRankSQL(statement string) string {
	return strings.NewReplacer("'@alice'", `'{"kind":"user","id":"alice"}'`, "'@", "'00000000-0000-4000-8000-0000000000").Replace(statement)
}

func inQueueAndRankTx(t *testing.T, database *Store, before string, run func(pgx.Tx)) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	statements := []string{}
	if before != "" {
		statements = append(statements, before)
	}
	for _, table := range queueAndRankTables {
		statements = append(statements, "delete from "+table)
	}
	for _, statement := range statements {
		queueAndRankExec(t, tx, statement)
	}
	run(tx)
}

func queueAndRankExec(t *testing.T, tx pgx.Tx, statement string) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), queueAndRankSQL(statement)); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func queueAndRankRows(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	var stored string
	if err := tx.QueryRow(t.Context(), queueAndRankRowsSQL).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	return stored
}

func closeQueueAndRankTables(t *testing.T, tx pgx.Tx) {
	t.Helper()
	for _, table := range queueAndRankTables {
		queueAndRankExec(t, tx, "alter table "+table+" enable row level security")
	}
}

func queueAndRankRequest(t *testing.T, tx pgx.Tx) {
	t.Helper()
	queueAndRankExec(t, tx, `select set_config('dispatch.viewer_sees', 'CORE', true), set_config('dispatch.viewer_open', 'true', true)`)
	queueAndRankExec(t, tx, "set local role dispatch_app")
}

func seedReadableOrders(t *testing.T, database *Store) {
	t.Helper()
	execFixture(t, t.Context(), database, "seed issues that wait on each other across projects", `
		insert into projects (key, name, default_assignee, visibility) values
			('CORE', 'Core', 'alice', 'public'), ('SIDE', 'Side', 'alice', 'public'),
			('PRIV', 'Private', 'alice', 'private'), ('VAULT', 'Vault', 'alice', 'private');
		insert into issues (key, project_key, number, title, created_by, rank)
			select project || '-' || number, project, number, project || ' ' || number, '{"kind":"user","id":"alice"}'::jsonb, 'm'
			from unnest(array['CORE', 'SIDE', 'PRIV', 'VAULT']) project, generate_series(1, 3) number;
		insert into issue_links (issue_key, kind, target_key) values
			('PRIV-1', 'blocked_by', 'CORE-1'), ('PRIV-1', 'blocked_by', 'PRIV-2'), ('VAULT-1', 'blocked_by', 'CORE-1'),
			('CORE-1', 'blocked_by', 'SIDE-1'), ('SIDE-1', 'blocked_by', 'PRIV-3'), ('CORE-2', 'blocked_by', 'PRIV-2')`)
}

func TestAnIssueReachesOnlyTheOrdersThatCountIt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedReadableOrders(t, database)
	const (
		counted = `delivery_rank_order_projects(array[$1::text])`
		shown   = `delivery_rank_order_projects(array[$1::text], array[split_part($1, '-', 1)])`
		linked  = `delivery_rank_linked_projects(array[$1::text])`
	)
	for _, test := range []struct{ name, call, seed, want string }{
		{"a public issue, through public issues and into one private project", counted, "CORE-1", "CORE PRIV SIDE VAULT"},
		{"a private issue, through a public one", counted, "PRIV-1", "PRIV"},
		{"a private issue, never into a second private project", counted, "VAULT-1", "VAULT"},
		{"a private blocker of a public issue", counted, "PRIV-2", "PRIV"},
		{"a private issue counted as public", shown, "PRIV-1", "CORE PRIV SIDE"},
		{"a private blocker counted as public", shown, "PRIV-2", "CORE PRIV"},
		{"every project that links reach from a private issue", linked, "PRIV-1", "CORE PRIV SIDE"},
		{"every project that links reach from a private blocker", linked, "PRIV-2", "CORE PRIV"},
	} {
		var projects string
		if err := database.Pool.QueryRow(t.Context(), `select string_agg(project, ' ' order by project) from `+test.call+` project`,
			test.seed).Scan(&projects); err != nil || projects != test.want {
			t.Errorf("%s: %s reaches %q (%v), want %q", test.name, test.seed, projects, err, test.want)
		}
	}
}

func rankOrderWakes(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	var wakes string
	if err := tx.QueryRow(t.Context(), `select coalesce(string_agg(concat_ws(':', project_key, advanced), ' ' order by project_key), '')
		from delivery_rank_order_wakes`).Scan(&wakes); err != nil {
		t.Fatal(err)
	}
	return wakes
}

func TestARequestsWriteWakesEveryOrderThatCountsIt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedReadableOrders(t, database)
	for _, test := range []struct{ name, before, write, wakes, revisions string }{
		{"a delivery of a public issue", rankInputProbe, `insert into rank_input_probe values ('CORE-1')`,
			"CORE:t PRIV:t SIDE:t VAULT:t", "CORE=1 PRIV=1 SIDE=1 VAULT=1"},
		{"a delivery of a private blocker", rankInputProbe, `insert into rank_input_probe values ('PRIV-2')`,
			"PRIV:t", "CORE=0 PRIV=1"},
		{"two deliveries, the second of a public issue", rankInputProbe, `insert into rank_input_probe values ('PRIV-2'), ('CORE-1')`,
			"CORE:t PRIV:t SIDE:t VAULT:t", "CORE=1 PRIV=1 SIDE=1 VAULT=1"},
		{"a project that a statement of the release before names", "",
			`insert into delivery_rank_order_wakes (project_key) values ('SIDE')`, "SIDE:t", "SIDE=1"},
		{"a switch to private", "", `update projects set visibility = 'private' where key = 'CORE'`,
			"PRIV:t SIDE:t VAULT:t", "CORE=1 PRIV=1 SIDE=1 VAULT=1"},
		{"a write of the visibility that stands", "", `update projects set visibility = 'public' where key = 'CORE'`, "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			inQueueAndRankTx(t, database, test.before, func(tx pgx.Tx) {
				closeQueueAndRankTables(t, tx)
				queueAndRankRequest(t, tx)
				for _, statement := range []string{test.write, "set constraints delivery_rank_commit_inputs immediate", "reset role"} {
					queueAndRankExec(t, tx, statement)
				}
				if wakes := rankOrderWakes(t, tx); wakes != test.wakes {
					t.Errorf("the write leaves the wakes %q, want %q", wakes, test.wakes)
				}
				if revisions := queueAndRankRows(t, tx); revisions != test.revisions {
					t.Errorf("the write counts %q, want %q", revisions, test.revisions)
				}
			})
		})
	}
}

func beginRankWrite(t *testing.T, database *Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
	return tx
}

func requireProjectRevisions(t *testing.T, database *Store, want string) {
	t.Helper()
	var revisions string
	if err := database.Pool.QueryRow(t.Context(), `select string_agg(key || '=' || coalesce(revision, 0), ' ' order by key)
		from projects left join delivery_rank_project_revisions on project_key = key`).Scan(&revisions); err != nil || revisions != want {
		t.Errorf("the two writes count %q (%v), want %q", revisions, err, want)
	}
}

func TestADeliveryRaisesTheOrdersThatCountItAtItsCommit(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, issue, change, revisions string }{
		{"a hidden blocker is shown first", "PRIV-2", `update projects set visibility = 'public' where key = 'PRIV'`,
			"CORE=2 PRIV=2 SIDE=1 VAULT=0"},
		{"a public blocker is hidden first", "SIDE-1", `update projects set visibility = 'private' where key = 'SIDE'`,
			"CORE=1 PRIV=1 SIDE=2 VAULT=0"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedReadableOrders(t, database)
			execFixture(t, t.Context(), database, "deliver through a probe", rankInputProbe+`; delete from delivery_rank_project_revisions`)
			delivering, switching := beginRankWrite(t, database), beginRankWrite(t, database)
			queueAndRankExec(t, delivering, `insert into rank_input_probe values ('`+test.issue+`')`)
			queueAndRankExec(t, switching, test.change)

			backend := delivering.Conn().PgConn().PID()
			delivered := make(chan error, 1)
			go func() { delivered <- delivering.Commit(context.WithoutCancel(t.Context())) }()
			testwait.Eventually(t, "the delivery's commit to wait for the switch", func() bool { return lockWaitQueued(t, switching, backend) })
			if err := switching.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the delivery's commit", delivered); err != nil {
				t.Fatal(err)
			}
			requireProjectRevisions(t, database, test.revisions)
		})
	}
}

func TestASwitchRaisesTheOrdersThatLinksReachWhileItWaits(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedReadableOrders(t, database)
	execFixture(t, t.Context(), database, "two projects that nothing waits on", `
		insert into projects (key, name, default_assignee) values ('EDGE', 'Edge', 'alice'), ('FAR', 'Far', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('EDGE-1', 'EDGE', 1, 'Edge 1', '{"kind":"user","id":"alice"}', 'm'),
			('FAR-1', 'FAR', 1, 'Far 1', '{"kind":"user","id":"alice"}', 'm');
		delete from delivery_rank_project_revisions`)
	links := []pgx.Tx{beginRankWrite(t, database), beginRankWrite(t, database)}
	for index, statements := range [][]string{
		{`insert into issue_links (issue_key, kind, target_key) values ('SIDE-1', 'blocked_by', 'EDGE-1')`, `select delivery_rank_advance_project('SIDE')`},
		{`insert into issue_links (issue_key, kind, target_key) values ('EDGE-1', 'blocked_by', 'FAR-1')`, `select delivery_rank_advance_project('EDGE')`},
	} {
		for _, statement := range statements {
			queueAndRankExec(t, links[index], statement)
		}
	}

	switching := beginRankWrite(t, database)
	backend := switching.Conn().PgConn().PID()
	switched := make(chan error, 1)
	go func() {
		_, err := switching.Exec(context.WithoutCancel(t.Context()), `update projects set visibility = 'public' where key = 'PRIV'`)
		switched <- err
	}()
	for _, link := range links {
		testwait.Eventually(t, "the switch to wait for the link", func() bool { return lockWaitQueued(t, link, backend) })
		if err := link.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if err := testwait.Receive(t, "the switch", switched); err != nil {
		t.Fatal(err)
	}
	if err := switching.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireProjectRevisions(t, database, "CORE=1 EDGE=2 FAR=1 PRIV=1 SIDE=2 VAULT=0")
}

func TestARaiseWaitsForNoRevisionBelowOneItHolds(t *testing.T) {
	t.Parallel()
	const show, hide = `update projects set visibility = 'public' where key in `, `update projects set visibility = 'private' where key in `
	for _, test := range []struct {
		name, raise   string
		linked        bool
		first, second string
		revisions     string
	}{
		{"a switch that a new link leads to a lower project", show + `('PRIV')`, true, "ABLE", "CORE", "ABLE=2 CORE=2 PRIV=1 SIDE=2 VAULT=0"},
		{"a switch to private that a new link leads to a lower project", hide + `('SIDE')`, true, "ABLE", "CORE", "ABLE=2 CORE=2 PRIV=1 SIDE=2 VAULT=0"},
		{"a delivery that a new link leads to a lower project", `insert into rank_input_probe values ('CORE-1')`, true, "ABLE", "CORE",
			"ABLE=2 CORE=2 PRIV=1 SIDE=2 VAULT=1"},
		{"a switch of two projects in one statement", show + `('PRIV', 'ABLE')`, false, "ABLE", "CORE", "ABLE=2 CORE=2 PRIV=1 SIDE=1 VAULT=0"},
		{"a switch that finds the row of the lowest project alone", show + `('PRIV')`, false, "CORE", "SIDE", "ABLE=0 CORE=2 PRIV=1 SIDE=2 VAULT=0"},
		{"a delivery that finds the row of the lowest project alone", `insert into rank_input_probe values ('CORE-1')`, false, "CORE", "SIDE",
			"ABLE=0 CORE=2 PRIV=1 SIDE=2 VAULT=1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedReadableOrders(t, database)
			execFixture(t, t.Context(), database, "a project below every other, and one revision row", rankInputProbe+`;
				insert into projects (key, name, default_assignee, visibility) values ('ABLE', 'Able', 'alice', 'private');
				insert into issues (key, project_key, number, title, created_by, rank)
					values ('ABLE-1', 'ABLE', 1, 'Able 1', '{"kind":"user","id":"alice"}', 'm');
				delete from delivery_rank_project_revisions;
				insert into delivery_rank_project_revisions (project_key, revision) values ('CORE', 0)`)
			linking, other, raising := beginRankWrite(t, database), beginRankWrite(t, database), beginRankWrite(t, database)
			if test.linked {
				queueAndRankExec(t, linking, `insert into issue_links (issue_key, kind, target_key) values ('SIDE-1', 'blocked_by', 'ABLE-1')`)
				queueAndRankExec(t, linking, `select delivery_rank_advance_project('SIDE')`)
			}
			queueAndRankExec(t, other, `select delivery_rank_advance_project('`+test.first+`')`)

			backend := raising.Conn().PgConn().PID()
			raised := make(chan error, 1)
			go func() {
				ctx := context.WithoutCancel(t.Context())
				_, err := raising.Exec(ctx, test.raise)
				if err == nil {
					err = raising.Commit(ctx)
				}
				raised <- err
			}()
			if test.linked {
				testwait.Eventually(t, "the raise to wait for the link", func() bool { return lockWaitQueued(t, linking, backend) })
				if err := linking.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			testwait.Eventually(t, "the raise to wait for the other writer", func() bool { return lockWaitQueued(t, other, backend) })
			if _, err := other.Exec(t.Context(), `select delivery_rank_advance_project($1)`, test.second); err != nil {
				t.Fatalf("the other writer takes %s after %s: %v", test.second, test.first, err)
			}
			if err := other.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the raise", raised); err != nil {
				t.Fatalf("the raise beside the other writer: %v", err)
			}
			requireProjectRevisions(t, database, test.revisions)
		})
	}
}

func TestOneStatementRaisesOnceForEveryProjectItSwitches(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedReadableOrders(t, database)
	for _, test := range []struct{ name, write, wakes, revisions string }{
		{"two projects hidden", `update projects set visibility = 'private' where key in ('CORE', 'SIDE')`,
			"CORE:t PRIV:t SIDE:t VAULT:t", "CORE=1 PRIV=1 SIDE=1 VAULT=1"},
		{"every project shown, two of them already", `update projects set visibility = 'public'`,
			"CORE:t PRIV:t SIDE:t VAULT:t", "CORE=1 PRIV=1 SIDE=1 VAULT=1"},
		{"one hidden and one shown", `update projects set visibility = case key when 'CORE' then 'private' else 'public' end where key in ('CORE', 'VAULT')`,
			"CORE:t PRIV:t SIDE:t VAULT:t", "CORE=1 PRIV=1 SIDE=1 VAULT=1"},
		{"another column written beside the visibility that stands", `update projects set visibility = visibility, name = name || '!'`, "", ""},
	} {
		inQueueAndRankTx(t, database, "", func(tx pgx.Tx) {
			queueAndRankExec(t, tx, test.write)
			if wakes := rankOrderWakes(t, tx); wakes != test.wakes {
				t.Errorf("%s: the statement leaves the wakes %q, want %q", test.name, wakes, test.wakes)
			}
			if revisions := queueAndRankRows(t, tx); revisions != test.revisions {
				t.Errorf("%s: the statement counts %q, want %q", test.name, revisions, test.revisions)
			}
		})
	}
}

func TestASwitchWaitsForARevisionThatAnotherWriteHolds(t *testing.T) {
	t.Parallel()
	const show = `update projects set visibility = 'public' where key = `
	for _, test := range []struct{ name, earlier, project, holds, owner, revisions string }{
		{name: "a statement beside the owner of its project", project: "ABLE", holds: "ABLE", owner: "ABLE",
			revisions: "ABLE=2 CORE=0 PRIV=0 SIDE=0 VAULT=0"},
		{name: "a second statement that needs a higher revision", earlier: "ABLE", project: "PRIV", holds: "CORE",
			revisions: "ABLE=1 CORE=2 PRIV=1 SIDE=1 VAULT=0"},
		{name: "a second statement that needs a lower revision", earlier: "PRIV", project: "ABLE", holds: "ABLE",
			revisions: "ABLE=2 CORE=1 PRIV=1 SIDE=1 VAULT=0"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedReadableOrders(t, database)
			execFixture(t, t.Context(), database, "a project below every other", `
				insert into projects (key, name, default_assignee, visibility) values ('ABLE', 'Able', 'alice', 'private');
				delete from delivery_rank_project_revisions`)
			other, switching := beginRankWrite(t, database), beginRankWrite(t, database)
			if test.owner != "" {
				if err := LockOwner(t.Context(), other, ProjectOwner(test.owner)); err != nil {
					t.Fatal(err)
				}
			}
			queueAndRankExec(t, other, `select delivery_rank_advance_project('`+test.holds+`')`)
			if test.earlier != "" {
				queueAndRankExec(t, switching, show+`'`+test.earlier+`'`)
			}

			backend := switching.Conn().PgConn().PID()
			switched := make(chan error, 1)
			go func() {
				_, err := switching.Exec(context.WithoutCancel(t.Context()), show+`'`+test.project+`'`)
				switched <- err
			}()
			testwait.Eventually(t, "the switch to wait for the other writer", func() bool { return lockWaitQueued(t, other, backend) })
			if err := other.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the switch", switched); err != nil {
				t.Fatal(err)
			}
			if err := switching.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			requireProjectRevisions(t, database, test.revisions)
		})
	}
}

func TestASwitchOutlastsEveryLinkThatReachesFurther(t *testing.T) {
	t.Parallel()
	const steps = 7
	database := openTestStore(t)
	seedReadableOrders(t, database)
	execFixture(t, t.Context(), database, "a chain of projects without links", `
		insert into projects (key, name, default_assignee) select 'STEP' || n, 'Step ' || n, 'alice' from generate_series(1, 7) n;
		insert into issues (key, project_key, number, title, created_by, rank)
			select 'STEP' || n || '-1', 'STEP' || n, 1, 'Step ' || n, '{"kind":"user","id":"alice"}'::jsonb, 'm' from generate_series(1, 7) n;
		delete from delivery_rank_project_revisions`)
	link := func(step int) pgx.Tx {
		project := "SIDE"
		if step > 1 {
			project = fmt.Sprintf("STEP%d", step-1)
		}
		tx := beginRankWrite(t, database)
		queueAndRankExec(t, tx, fmt.Sprintf(`insert into issue_links (issue_key, kind, target_key) values ('%s-1', 'blocked_by', 'STEP%d-1')`, project, step))
		queueAndRankExec(t, tx, `select delivery_rank_advance_project('`+project+`')`)
		return tx
	}

	linking, switching := link(1), beginRankWrite(t, database)
	backend := switching.Conn().PgConn().PID()
	switched := make(chan error, 1)
	go func() {
		_, err := switching.Exec(context.WithoutCancel(t.Context()), `update projects set visibility = 'public' where key = 'PRIV'`)
		switched <- err
	}()
	for step := 1; step <= steps; step++ {
		var next pgx.Tx
		if step < steps {
			next = link(step + 1)
		}
		testwait.Eventually(t, fmt.Sprintf("the switch to wait for link %d", step), func() bool { return lockWaitQueued(t, linking, backend) })
		if err := linking.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		linking = next
	}
	if err := testwait.Receive(t, "the switch", switched); err != nil {
		t.Fatal(err)
	}
	if err := switching.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireProjectRevisions(t, database, "CORE=1 PRIV=1 SIDE=2 STEP1=2 STEP2=2 STEP3=2 STEP4=2 STEP5=2 STEP6=2 STEP7=1 VAULT=0")
}

func TestAFixedSnapshotRaisesNoOrder(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedReadableOrders(t, database)
	execFixture(t, t.Context(), database, "deliver through a probe", rankInputProbe)
	stored := func() string {
		t.Helper()
		var rows string
		if err := database.Pool.QueryRow(t.Context(), `select concat_ws(' ',
			(select string_agg(key || ':' || visibility, ',' order by key) from projects),
			(select string_agg(project_key || '=' || revision, ',' order by project_key) from delivery_rank_project_revisions),
			(select count(*) from delivery_rank_order_wakes), (select count(*) from rank_input_probe), (select count(*) from events))`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	before := stored()
	for _, isolation := range []pgx.TxIsoLevel{pgx.RepeatableRead, pgx.Serializable} {
		for _, write := range []struct {
			name, statement string
			refused         bool
		}{
			{"a switch", `update projects set visibility = 'public' where key = 'PRIV'`, true},
			{"a delivery of a blocker", `insert into rank_input_probe values ('CORE-1')`, true},
			{"a delivery of an issue that nothing waits on", `insert into rank_input_probe values ('CORE-3')`, true},
			{"an issue write's search for the connected projects", `select delivery_rank_linked_projects(array['CORE-1'])`, true},
			{"the search of the release before", `select delivery_rank_order_projects(array['CORE-1'])`, true},
			{"a new name for a project", `update projects set name = 'Renamed' where key = 'PRIV'`, false},
		} {
			tx, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: isolation})
			if err != nil {
				t.Fatal(err)
			}
			_, err = tx.Exec(t.Context(), write.statement)
			if rolledBack := tx.Rollback(t.Context()); rolledBack != nil {
				t.Fatal(rolledBack)
			}
			var refused *pgconn.PgError
			errors.As(err, &refused)
			switch {
			case !write.refused && err != nil:
				t.Errorf("%s at %s: %v, want no error", write.name, isolation, err)
			case write.refused && (refused == nil || refused.Code != pgerrcode.ObjectNotInPrerequisiteState):
				t.Errorf("%s at %s: %v, want SQLSTATE %s", write.name, isolation, err, pgerrcode.ObjectNotInPrerequisiteState)
			}
			if after := stored(); after != before {
				t.Errorf("%s at %s left %q, want %q", write.name, isolation, after, before)
			}
		}
	}
}
