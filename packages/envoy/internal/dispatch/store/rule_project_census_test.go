package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// ruleProjectRoleMigration is how INFRA-7591's tests find the base its migrations stand on: the
// name every version of #6138's role migration ends with (20261202234111, 20261203163700,
// 20261203222853 and 20261205112700 so far). #6138 gives that migration a new version at each of its
// heads, and every migration of INFRA-7591 sorts after it (plan section 0 and section 10), so the
// tests read the base by this name and never by a version a forward merge can move.
const ruleProjectRoleMigration = "_dispatch_app_role.up.sql"

// ruleProjectBase is the newest embedded migration of the base, the version a database a release
// of #6138 left stands at: the newest migration whose name ends with ruleProjectRoleMigration. And
// INFRA-7591's migrations are every embedded migration numbered above it, in order. The rule holds
// across each forward merge of #6138, whose own migrations sort before its role migration; once
// #6138 has merged and main moves on (task T9), a migration another change adds after the role
// migration would be read as this change's too, and the merge that brings one reads this rule
// again.
func ruleProjectBase(t *testing.T) (pgmigrate.Migration, []pgmigrate.Migration) {
	t.Helper()
	migrations := shippedMigrations(t)
	base := -1
	for index, migration := range migrations {
		if strings.HasSuffix(migration.Name, ruleProjectRoleMigration) {
			base = index
		}
	}
	if base < 0 {
		t.Fatalf("no embedded migration's name ends with %s: #6138's role migration is the base INFRA-7591's migrations sort after (plan section 10)", ruleProjectRoleMigration)
	}
	return migrations[base], migrations[base+1:]
}

// requireRuleProjectMigrations fails t, naming the base, when INFRA-7591 adds no migration after
// it: each test of its migrations would otherwise read nothing and pass (plan section 11, T1:
// written first and failing).
func requireRuleProjectMigrations(t *testing.T, base pgmigrate.Migration, change []pgmigrate.Migration) {
	t.Helper()
	if len(change) == 0 {
		t.Fatalf("no migration sorts after %s, #6138's role migration: INFRA-7591's migrations (plan section 10: the copy columns of R1's class, their lookups and triggers, the fill's tables and its arrival triggers) are not in the embedded set, so there is nothing of this change to judge", base.Name)
	}
}

// TestTheCopiedProjectMigrationsPassTheCensusAboveItsLimit (c-census, plan section 10 and section
// 12's census row): over a database at #6138's newest migration, with the table limit at one byte,
// so every table that holds a byte stands above it, the census admits each migration of
// INFRA-7591 with no refusal. Of each migration that touches, by the census's own report, a table
// that exists at the base and stands above the limit there, the report must hold that table's
// measurement above the limit, so the migration is admitted by an exemption and not by a size it
// was never measured at; the test reads which tables those are from the report, never from a list,
// so a migration that is moved or split keeps its requirement. It also requires the migrations
// section 10 names on the large tables: the copy columns of document_blocks, and (0b) and (0d) on
// server_processes and dashboard_builds. Its negative control adds a migration that updates the
// copy column of every row of document_blocks, which the census refuses on that table's size.
func TestTheCopiedProjectMigrationsPassTheCensusAboveItsLimit(t *testing.T) {
	t.Parallel()
	base, change := ruleProjectBase(t)
	options := pgmigrate.CensusOptions{TableLimit: 1}

	t.Run("an_update_of_every_row_is_refused", func(t *testing.T) {
		t.Parallel()
		database := openMigratedTestStore(t, base.Version)
		set := migrationsThrough(t, latestVersion)
		shipped := shippedMigrations(t)
		next := shipped[len(shipped)-1].Version + 1
		name := fmt.Sprintf("migrations/%d_rule_project_every_block", next)
		set[name+".up.sql"] = &fstest.MapFile{Data: []byte("update public.document_blocks set rule_project = rule_project;\n")}
		set[name+".census.sql"] = &fstest.MapFile{Data: []byte("-- the negative control's update rewrites every row of document_blocks.\nselect count(*) from public.document_blocks;\n")}
		report, err := census(context.Background(), database.Pool.Config().ConnString(), set, options)
		if err != nil {
			t.Fatalf("census: %v", err)
		}
		refused := false
		for _, entry := range report.Pending {
			if entry.Migration.Version != next {
				continue
			}
			for _, reason := range entry.Refusals {
				if strings.Contains(reason, "document_blocks is ") {
					refused = true
				}
			}
		}
		if !refused {
			t.Fatalf("the census did not refuse an update of every row of document_blocks on that table's size, so it would admit any migration of INFRA-7591; report:\n%s", reportText(report))
		}
	})

	requireRuleProjectMigrations(t, base, change)
	database := openMigratedTestStore(t, base.Version)
	report, err := census(context.Background(), database.Pool.Config().ConnString(), migrationFiles, options)
	if err != nil {
		t.Fatalf("census: %v", err)
	}
	pending := make([]int, len(report.Pending))
	for index, entry := range report.Pending {
		pending[index] = entry.Migration.Version
	}
	want := make([]int, len(change))
	for index, migration := range change {
		want[index] = migration.Version
	}
	if !slices.Equal(pending, want) {
		t.Fatalf("the census over %s holds pending %v, want INFRA-7591's migrations %v; report:\n%s", base.Name, pending, want, reportText(report))
	}

	// sizes is each table of the base's own measure, read by the test rather than taken from the
	// report, so a table the census touched but never measured is still found above the limit.
	sizes := map[string]int64{}
	rows, err := database.Pool.Query(context.Background(), `
		select c.relname::text, pg_total_relation_size(c.oid)
		from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')`)
	if err != nil {
		t.Fatalf("read the base's table sizes: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var bytes int64
		if err := rows.Scan(&name, &bytes); err != nil {
			t.Fatalf("read a table size: %v", err)
		}
		sizes[name] = bytes
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the base's table sizes: %v", err)
	}

	measuredAbove := map[string]bool{}
	for _, entry := range report.Pending {
		for _, reason := range entry.Refusals {
			t.Errorf("the census refuses %s above a table limit of %d byte: %s", entry.Migration.Name, options.TableLimit, reason)
		}
		for _, table := range entry.Tables {
			bytes, atTheBase := sizes[table.Name]
			if !atTheBase || bytes <= options.TableLimit {
				continue
			}
			if !table.Exists || table.Unread != "" || table.Bytes <= options.TableLimit {
				t.Errorf("%s touches %s, which stands at %d bytes at the base, above the limit of %d, and the census's report holds no measurement of it above the limit (exists %t, %d bytes, unread %q)",
					entry.Migration.Name, table.Name, bytes, options.TableLimit, table.Exists, table.Bytes, table.Unread)
				continue
			}
			measuredAbove[table.Name] = true
		}
	}
	for _, table := range []struct{ name, why string }{
		{"document_blocks", "the copy column of group D (plan section 1), migration (1) of section 10"},
		{"server_processes", "rule_project_writer (0b) and the registration's arrival trigger and the last deregistration's trigger (0d)"},
		{"dashboard_builds", "rule_project_writer (0b) and the publish's arrival trigger (0d)"},
	} {
		if !measuredAbove[table.name] {
			t.Errorf("no migration of INFRA-7591 touches %s and is measured above the limit there: it must add %s and be admitted at that table's size", table.name, table.why)
		}
	}
	if t.Failed() {
		t.Logf("report:\n%s", reportText(report))
	}
}

// boundaryGenerated matches a column default whose value the database makes in each database
// anew: a clock, a random value or the transaction's own id.
var boundaryGenerated = regexp.MustCompile(`now\(\)|clock_timestamp|statement_timestamp|transaction_timestamp|gen_random_uuid|random\(|txid_current|pg_current_xact_id`)

// boundaryGeneratedTypes are the column types whose value, where no write supplies it, the database
// makes from its clock or its transaction ids (a default or a trigger's now()).
var boundaryGeneratedTypes = map[string]bool{
	"timestamp with time zone": true, "timestamp without time zone": true, "xid": true, "xid8": true,
}

// coverageInputsXmin is the embedding row's xmin in search_coverage_issues.inputs
// (search_coverage_issue_inputs: the issue's created_at, the embedding row's id and xmin, and the
// source text).
var coverageInputsXmin = regexp.MustCompile(`^([^:]*:[^:]*:)[0-9]+:`)

// boundaryDerivedColumns are the columns of no generated type or default whose value a trigger
// derives in part from a value the database makes, each with what keeps the rest of it: of
// search_coverage_issues.inputs, whose created_at boundaryWrites supplies, only the xmin is the
// database's.
var boundaryDerivedColumns = map[string]func(string) string{
	"search_coverage_issues.inputs": func(inputs string) string { return coverageInputsXmin.ReplaceAllString(inputs, "${1}xmin:") },
}

// boundaryAt and boundaryEnds are the times boundaryWrites supplies, so each column that takes one
// is compared as it was written.
const (
	boundaryAt   = `'2026-12-01 00:00:00+00'`
	boundaryEnds = `'2026-12-02 00:00:00+00'`
)

// boundaryWrites are the writes the release before sends to each source and to the tables of the
// class around them (section 12's row): a project, issues, a going request about a project made
// after it, a document with a block, a comment with a block, a message, an issue link, two
// citations (from a comment to an issue and from a document to a block), a graph node and a tuple,
// a workflow node and its part_of tuple, and a pull request head. Each names the base's columns
// alone, as that release's statements do, and none names a copy column; each supplies its row's
// ids and times, so the comparison reads them as written (boundaryColumns).
var boundaryWrites = []string{
	`insert into projects (key, name, default_assignee, created_at) values ('BNDA', 'Boundary A', 'alice@example.com', ` + boundaryAt + `), ('BNDB', 'Boundary B', 'alice@example.com', ` + boundaryAt + `)`,
	`insert into issues (key, project_key, number, title, created_by, rank, created_at, updated_at) values
		('BNDA-1', 'BNDA', 1, 'First', '{"kind":"user","id":"alice@example.com"}', 'a', ` + boundaryAt + `, ` + boundaryAt + `),
		('BNDA-2', 'BNDA', 2, 'Second', '{"kind":"user","id":"alice@example.com"}', 'b', ` + boundaryAt + `, ` + boundaryAt + `),
		('BNDB-1', 'BNDB', 1, 'Other', '{"kind":"user","id":"alice@example.com"}', 'a', ` + boundaryAt + `, ` + boundaryAt + `)`,
	`insert into going_requests (id, author, project, words, created_at, ends_at) values
		('8a0b6b52-6d55-4f3c-9f0e-000000000001', '{"kind":"user","id":"alice@example.com"}', 'BNDL', 'about a later project', ` + boundaryAt + `, ` + boundaryEnds + `)`,
	// project is unbounded text: the author's rule accepts a value no projects key can hold.
	// Keep this poorly compressible value in every boundary's writes, not only the index test.
	`insert into going_requests (id, author, project, words, created_at, ends_at)
		select '8a0b6b52-6d55-4f3c-9f0e-000000000005', '{"kind":"user","id":"alice@example.com"}',
			string_agg(md5(n::text), '' order by n), 'about an unknown long project', ` + boundaryAt + `, ` + boundaryEnds + `
		from generate_series(1, 512) n`,
	`insert into projects (key, name, default_assignee, created_at) values ('BNDL', 'Boundary later', 'alice@example.com', ` + boundaryAt + `)`,
	`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at) values
		('8a0b6b52-6d55-4f3c-9f0e-000000000002', 'BNDA-1', 'BNDA', 'spec', 'spec.md', 'doc', '{"kind":"user","id":"alice@example.com"}', ` + boundaryAt + `)`,
	`insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, created_at) values
		('8a0b6b52-6d55-4f3c-9f0e-000000000002', 'b-one', 'BNDA-1/spec#b-one', 'paragraph', 'sha', 'One', 1, ` + boundaryAt + `, ` + boundaryAt + `)`,
	`insert into comments (id, issue_key, author, body, created_at) values
		('8a0b6b52-6d55-4f3c-9f0e-000000000003', 'BNDA-1', '{"kind":"user","id":"alice@example.com"}', 'See BNDB-1', ` + boundaryAt + `)`,
	`insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at, created_at) values
		('8a0b6b52-6d55-4f3c-9f0e-000000000003', 'c-one', 'comment/8a0b6b52-6d55-4f3c-9f0e-000000000003#c-one', 0, 'paragraph', 'sha', 'See', 1, ` + boundaryAt + `, ` + boundaryAt + `)`,
	`insert into messages (id, issue_key, author, body, created_at) values
		('8a0b6b52-6d55-4f3c-9f0e-000000000004', 'BNDA-2', '{"kind":"session","id":"s-boundary"}', 'A message', ` + boundaryAt + `)`,
	`insert into issue_links (issue_key, kind, target_key, created_at) values ('BNDA-2', 'blocked_by', 'BNDA-1', ` + boundaryAt + `)`,
	`insert into refs (from_kind, from_id, to_kind, to_id, created_at) values
		('comment', '8a0b6b52-6d55-4f3c-9f0e-000000000003', 'issue', 'BNDB-1', ` + boundaryAt + `),
		('artifact', '8a0b6b52-6d55-4f3c-9f0e-000000000002', 'block', 'BNDA-1/spec#b-one', ` + boundaryAt + `)`,
	`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key) values
		('issue', 'BNDA-1', 'issue', 'project', 'live', ` + boundaryAt + `, '{"kind":"user","id":"alice@example.com"}', 0, 'BNDA'),
		('issue', 'BNDB-1', 'issue', 'project', 'live', ` + boundaryAt + `, '{"kind":"user","id":"alice@example.com"}', 0, 'BNDB')`,
	`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
		('issue', 'BNDA-1', 'mentions', 'issue', 'BNDB-1', ` + boundaryAt + `, '{"kind":"user","id":"alice@example.com"}', 0)`,
	`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event) values
		('step', 'bnd-step', 'step', 'project', 'live', '{"issue":"BNDA-1"}', ` + boundaryAt + `, '{"kind":"user","id":"alice@example.com"}', 0)`,
	`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
		('step', 'bnd-step', 'part_of', 'issue', 'BNDA-1', ` + boundaryAt + `, '{"kind":"user","id":"alice@example.com"}', 0)`,
	`insert into pull_request_heads (repo, number, head_sha, state, issue_key, event_at) values ('acme/boundary', 1, 'aaaa', 'open', 'BNDA-1', ` + boundaryAt + `)`,
}

// boundaryInsert reads the table and the column list of one of boundaryWrites.
var boundaryInsert = regexp.MustCompile(`(?is)^\s*insert\s+into\s+(\w+)\s*\(([^)]*)\)`)

// boundarySupplied is each column boundaryWrites names, table.column, whose value the write supplies.
func boundarySupplied() map[string]bool {
	supplied := map[string]bool{}
	for _, statement := range boundaryWrites {
		match := boundaryInsert.FindStringSubmatch(statement)
		if match == nil {
			continue
		}
		for _, column := range strings.Split(match[2], ",") {
			supplied[match[1]+"."+strings.TrimSpace(column)] = true
		}
	}
	return supplied
}

// boundaryRequestSettings are the viewer settings the request role writes under: a person who
// sees the three projects the writes make, in a deployment that holds a private project, so each
// policy decides each row by its own arm rather than by the fast path; its caller is the going
// request's author, whom the author rule admits while the request's project does not exist yet.
var boundaryRequestSettings = []any{"BNDA,BNDB,BNDL", "alice@example.com", "true", "", "true", `{"kind":"user","id":"alice@example.com"}`}

// TestEachMigrationBoundaryAcceptsEveryWrite (section 12's row "every migration boundary keeps the
// writes"): for each migration of INFRA-7591 in order, a database migrated through it takes the
// writes the release before sends (boundaryWrites), as the owner and as dispatch_app, each as at
// the base: no error, and the same rows in every table of the base, read by the base's columns,
// each value the writes supply compared as written and each value the database makes read for its
// nullness and its deterministic part alone (boundaryColumns). Each boundary runs with the copies
// off, as the migration's literal rows leave them (P13), which is how the release before meets each
// boundary while a deploy applies them. Its negative control is a trigger of the test that rewrites
// the changed_at a document block's write supplies, which the comparison must name.
func TestEachMigrationBoundaryAcceptsEveryWrite(t *testing.T) {
	t.Parallel()
	base, change := ruleProjectBase(t)
	tables := boundaryColumns(t, openMigratedTestStore(t, base.Version))
	roles := []struct {
		name     string
		settings string
		values   []any
	}{
		{"the owner", "", nil},
		{"dispatch_app", requestSettingsSQL, boundaryRequestSettings},
	}
	want := map[string]map[string]string{}
	for _, role := range roles {
		rows, err := boundaryRows(openMigratedTestStore(t, base.Version), tables, role.settings, role.values)
		if err != nil {
			t.Fatalf("the base (%s) refuses the writes of the release before as %s: %v", base.Name, role.name, err)
		}
		want[role.name] = rows
	}
	t.Run("a_rewritten_supplied_time_is_named", func(t *testing.T) {
		database := openMigratedTestStore(t, base.Version)
		if _, err := database.Pool.Exec(context.Background(), `
			create function public.boundary_rewrites_changed_at() returns trigger language plpgsql as $$
			begin new.changed_at := new.changed_at + interval '1 second'; return new; end $$;
			create trigger boundary_rewrites_changed_at before insert on public.document_blocks
				for each row execute function public.boundary_rewrites_changed_at()`); err != nil {
			t.Fatalf("make the trigger that rewrites a supplied changed_at: %v", err)
		}
		rows, err := boundaryRows(database, tables, "", nil)
		if err != nil {
			t.Fatalf("the writes of the release before beside the rewriting trigger: %v", err)
		}
		if differences := boundaryDifferences(want["the owner"], rows); !slices.Equal(differences, []string{"document_blocks"}) {
			t.Fatalf("a trigger that rewrites document_blocks.changed_at, which the write supplies, leaves the tables %v different from the base's, want document_blocks alone", differences)
		}
	})
	requireRuleProjectMigrations(t, base, change)
	for _, migration := range change {
		t.Run(strings.TrimSuffix(migration.Name, ".up.sql"), func(t *testing.T) {
			t.Parallel()
			for _, role := range roles {
				// Clone the same base template used for want, then run this boundary's migrations.
				// Separately built through-version templates stamp their schema seed rows at
				// different times. Those are not differences caused by this change's migrations,
				// and normalizing the whole columns would hide the supplied times we must compare.
				database := openMigratedTestStore(t, base.Version)
				if err := database.migrate(context.Background(), migrationsThrough(t, migration.Version)); err != nil {
					t.Fatalf("migrate a clone of the base through %s: %v", migration.Name, err)
				}
				rows, err := boundaryRows(database, tables, role.settings, role.values)
				if err != nil {
					t.Errorf("a database migrated through %s refuses, as %s, a write of the release before that the base takes: %v", migration.Name, role.name, err)
					continue
				}
				for _, table := range boundaryDifferences(want[role.name], rows) {
					t.Errorf("as %s, through %s, %s holds rows the base does not:\nat the base:\n%s\nthrough %s:\n%s",
						role.name, migration.Name, table, want[role.name][table], migration.Name, rows[table])
				}
			}
		})
	}
}

// TestTheGoingProjectIndexKeepsUnboundedProjects checks both the build over a value the base
// accepted and a later insert. Hex-encoded MD5 digests of successive integers give 16 KiB of text
// with little repetition, unlike repeat('x', ...), which a B-tree entry can compress to fit.
func TestTheGoingProjectIndexKeepsUnboundedProjects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base, _ := ruleProjectBase(t)
	database := openMigratedTestStore(t, base.Version)
	var before string
	if err := database.Pool.QueryRow(ctx, `
		insert into going_requests (id, author, project, words, created_at, ends_at)
		select '8a0b6b52-6d55-4f3c-9f0e-000000000006', '{"kind":"user","id":"alice@example.com"}',
			string_agg(md5(n::text), '' order by n), 'before the index', `+boundaryAt+`, `+boundaryEnds+`
		from generate_series(1, 512) n returning project`).Scan(&before); err != nil {
		t.Fatalf("the base refuses the unbounded project: %v", err)
	}
	if len(before) != 16384 {
		t.Fatalf("project is %d bytes, want 16384", len(before))
	}
	if err := database.migrate(ctx, migrationsThrough(t, 20261206171411)); err != nil {
		t.Fatalf("build the going_requests project index over the base's long value: %v", err)
	}
	var method string
	var valid bool
	if err := database.Pool.QueryRow(ctx, `
		select a.amname::text, x.indisvalid from pg_class c
		join pg_am a on a.oid = c.relam join pg_index x on x.indexrelid = c.oid
		where c.oid = 'public.going_requests_project'::regclass`).Scan(&method, &valid); err != nil {
		t.Fatal(err)
	}
	if method != "hash" || !valid {
		t.Fatalf("going_requests_project is %s, valid %t, want a valid hash index", method, valid)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into going_requests (id, author, project, words, created_at, ends_at)
		values ('8a0b6b52-6d55-4f3c-9f0e-000000000007', '{"kind":"user","id":"alice@example.com"}',
			$1, 'after the index', `+boundaryAt+`, `+boundaryEnds+`)`, before); err != nil {
		t.Fatalf("insert a long project after the index build: %v", err)
	}
	var preserved int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from going_requests where project = $1 and id in (
			'8a0b6b52-6d55-4f3c-9f0e-000000000006', '8a0b6b52-6d55-4f3c-9f0e-000000000007')`,
		before).Scan(&preserved); err != nil {
		t.Fatal(err)
	}
	if preserved != 2 {
		t.Fatalf("%d requests preserve the whole long project, want both", preserved)
	}
	// The control proves this value exercises the B-tree entry limit, not just TOAST storage.
	if _, err := database.Pool.Exec(ctx, `create index going_project_btree_control on going_requests (project)`); err == nil {
		t.Fatal("a B-tree accepted the long project: the fixture does not exercise its entry-size limit")
	} else if pgErr, ok := err.(interface{ SQLState() string }); !ok || pgErr.SQLState() != "54000" {
		t.Fatalf("the B-tree control answered %v, want 54000 (index entry too large)", err)
	}
}

// TestTheCopiedProjectIndexesKeepUnboundedIssueKeys checks the three new indexes over issue-key
// text that has no foreign key or length bound. Each must build over a poorly compressible 16 KiB
// value the base accepts, preserve it whole, and accept a different long value afterward.
func TestTheCopiedProjectIndexesKeepUnboundedIssueKeys(t *testing.T) {
	t.Parallel()
	base, _ := ruleProjectBase(t)
	for _, row := range []struct {
		table, column, index, insert string
		version                      int
	}{
		{
			"search_term_queue", "issue_key", "search_term_queue_issue_key",
			`insert into search_term_queue (id, kind, issue_key) values ($2, 'issue', $1)`,
			20261206171406,
		},
		{
			"pull_request_attribution_moves", "from_key", "pull_request_attribution_moves_from_key",
			`insert into pull_request_attribution_moves (repo, number, from_key, source)
				values ('acme/long-key', $2, $1, 'title')`,
			20261206171409,
		},
		{
			"pull_request_attribution_moves", "to_key", "pull_request_attribution_moves_to_key",
			`insert into pull_request_attribution_moves (repo, number, to_key, source)
				values ('acme/long-key', $2, $1, 'title')`,
			20261206171410,
		},
	} {
		t.Run(row.table+"."+row.column, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := openMigratedTestStore(t, base.Version)
			var before string
			if err := database.Pool.QueryRow(ctx,
				`select string_agg(md5(n::text), '' order by n) from generate_series(1, 512) n`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			if len(before) != 16384 {
				t.Fatalf("the fixture is %d bytes, want 16384", len(before))
			}
			if _, err := database.Pool.Exec(ctx, row.insert, before, 1); err != nil {
				t.Fatalf("the base refuses the long %s: %v", row.column, err)
			}
			if err := database.migrate(ctx, migrationsThrough(t, row.version)); err != nil {
				t.Fatalf("build %s over the base's long value: %v", row.index, err)
			}
			var method string
			var valid bool
			if err := database.Pool.QueryRow(ctx, `
				select a.amname::text, x.indisvalid from pg_class c
				join pg_am a on a.oid = c.relam join pg_index x on x.indexrelid = c.oid
				where c.oid = $1::text::regclass`, "public."+row.index).Scan(&method, &valid); err != nil {
				t.Fatal(err)
			}
			if method != "hash" || !valid {
				t.Fatalf("%s is %s, valid %t, want a valid hash index", row.index, method, valid)
			}
			after := before + "-after"
			if _, err := database.Pool.Exec(ctx, row.insert, after, 2); err != nil {
				t.Fatalf("insert another long %s after the index build: %v", row.column, err)
			}
			table := pgx.Identifier{"public", row.table}.Sanitize()
			column := pgx.Identifier{row.column}.Sanitize()
			for _, value := range []string{before, after} {
				var preserved int
				if err := database.Pool.QueryRow(ctx, "select count(*) from "+table+" where "+column+" = $1", value).Scan(&preserved); err != nil {
					t.Fatal(err)
				}
				if preserved != 1 {
					t.Fatalf("%s preserves %d rows with the whole %d-byte value, want one", row.column, preserved, len(value))
				}
			}
			// The value must actually exceed a B-tree entry's limit, rather than compress to fit.
			if _, err := database.Pool.Exec(ctx, "create index copied_project_btree_control on "+table+" ("+column+")"); err == nil {
				t.Fatal("a B-tree accepted the long key: the fixture does not exercise its entry-size limit")
			} else if pgErr, ok := err.(interface{ SQLState() string }); !ok || pgErr.SQLState() != "54000" {
				t.Fatalf("the B-tree control answered %v, want 54000 (index entry too large)", err)
			}
		})
	}
}

// TestCopiedProjectMigrationsGiveUpBeforeAReadOrWriteCycleDeadlocks uses the shipped migrations
// and runner, including its SHARE UPDATE EXCLUSIVE first locks. Those locks let the hand
// transaction through; each migration's later upgrade closes the concrete read/write cycle.
// Its 500 ms local bound must lose with retryable 55P03 before deadlock_timeout can abort either
// participant with 40P01, after which the runner retries and applies the migration.
func TestCopiedProjectMigrationsGiveUpBeforeAReadOrWriteCycleDeadlocks(t *testing.T) {
	for _, row := range []struct {
		name, held, next, mode, waiting string
		before, through                 int
	}{
		{"copy columns against a document read", "artifacts", "artifact_versions", "access share", "AccessExclusiveLock", 20261206171403, 20261206171404},
		{"writer columns against a dashboard read", "dashboard_builds", "server_processes", "access share", "AccessExclusiveLock", 20261206171400, 20261206171401},
		{"arrival triggers against a deregistration", "server_processes", "dashboard_builds", "row exclusive", "ShareRowExclusiveLock", 20261206171402, 20261206171403},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			database := openMigratedTestStore(t, row.before)
			logs := captureLogs(t)
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			if _, err := holder.Exec(ctx, "lock table public."+row.held+" in "+row.mode+" mode"); err != nil {
				t.Fatal(err)
			}
			migrated := make(chan error, 1)
			go func() { migrated <- database.migrate(ctx, migrationsThrough(t, row.through)) }()
			waitForQueuedLock(t, database, row.held, row.waiting)
			if _, err := holder.Exec(ctx, "lock table public."+row.next+" in "+row.mode+" mode"); err != nil {
				t.Fatalf("the live transaction lost instead of the migration's shorter bound: %v", err)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-migrated; err != nil {
				t.Fatalf("the migration's retry failed: %v", err)
			}
			if text := logs.String(); !strings.Contains(text, "the runner tries it again") ||
				!strings.Contains(text, fmt.Sprintf("migration=%d_", row.through)) || !strings.Contains(text, "attempt=1") {
				t.Fatalf("the migration did not give up at its own lock bound and retry:\n%s", text)
			}
		})
	}
}

// boundaryDifferences is each table whose rows differ between want and got, sorted.
func boundaryDifferences(want, got map[string]string) []string {
	var differences []string
	for _, table := range slices.Sorted(maps.Keys(want)) {
		if got[table] != want[table] {
			differences = append(differences, table)
		}
	}
	for _, table := range slices.Sorted(maps.Keys(got)) {
		if _, compared := want[table]; !compared {
			differences = append(differences, table)
		}
	}
	return differences
}

// boundaryTable is what the comparison reads of one table of the base: its columns, and of them
// the columns whose value the database makes, read for their nullness alone.
type boundaryTable struct {
	columns   []string
	generated map[string]bool
}

// boundaryColumns is, for each table of schema public at the base but schema_migrations, the
// columns the comparison reads: every column, each compared as written but a column whose value the
// database makes, one of a generated type or default (boundaryGeneratedTypes, boundaryGenerated)
// that no write of boundaryWrites supplies (boundarySupplied), which is read for its nullness.
func boundaryColumns(t *testing.T, base *Store) map[string]boundaryTable {
	t.Helper()
	supplied := boundarySupplied()
	rows, err := base.Pool.Query(context.Background(), `
		select c.relname::text, a.attname::text, format_type(a.atttypid, a.atttypmod), coalesce(pg_get_expr(d.adbin, d.adrelid), '')
		from pg_class c
		join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and c.relname <> 'schema_migrations'
		order by c.relname, a.attnum`)
	if err != nil {
		t.Fatalf("read the base's columns: %v", err)
	}
	defer rows.Close()
	tables := map[string]boundaryTable{}
	for rows.Next() {
		var table, column, kind, defaulted string
		if err := rows.Scan(&table, &column, &kind, &defaulted); err != nil {
			t.Fatalf("read a column of the base: %v", err)
		}
		read, seen := tables[table]
		if !seen {
			read = boundaryTable{generated: map[string]bool{}}
		}
		read.columns = append(read.columns, column)
		if (boundaryGeneratedTypes[kind] || boundaryGenerated.MatchString(defaulted)) && !supplied[table+"."+column] {
			read.generated[column] = true
		}
		tables[table] = read
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the base's columns: %v", err)
	}
	if len(tables) == 0 {
		t.Fatal("the base holds no table of schema public, so the boundaries compare nothing")
	}
	for column := range supplied {
		name, field, _ := strings.Cut(column, ".")
		if !slices.Contains(tables[name].columns, field) {
			t.Fatalf("boundaryWrites supplies %s, which is no column of the base", column)
		}
	}
	return tables
}

// boundaryRows runs boundaryWrites in one transaction on database, first sending settings with
// values where settings is not empty (the request role's settings statement), commits, and answers
// each table's rows read by its columns, each row as its JSON text normalised by boundaryNormalized,
// one to a line in sorted order.
func boundaryRows(database *Store, tables map[string]boundaryTable, settings string, values []any) (map[string]string, error) {
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if settings != "" {
			if _, err := tx.Exec(ctx, settings, values...); err != nil {
				return fmt.Errorf("send the request role's settings: %w", err)
			}
		}
		for _, statement := range boundaryWrites {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return fmt.Errorf("%s: %w", strings.Join(strings.Fields(statement), " "), err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var reads []string
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		literal := "'{}'::text[]"
		if len(tables[table].columns) > 0 {
			literal = "array['" + strings.Join(tables[table].columns, "', '") + "']::text[]"
		}
		reads = append(reads, fmt.Sprintf(`select '%s'::text, coalesce((select string_agg(r, E'\n' order by r) from
			(select (select jsonb_object_agg(e.key, e.value) from jsonb_each(to_jsonb(t)) e where e.key = any(%s))::text r from public.%s t) s), '')`,
			table, literal, pgx.Identifier{table}.Sanitize()))
	}
	rows, err := database.Pool.Query(ctx, strings.Join(reads, "\nunion all\n"))
	if err != nil {
		return nil, fmt.Errorf("read the rows of the base's tables: %w", err)
	}
	defer rows.Close()
	read := map[string]string{}
	for rows.Next() {
		var table, text string
		if err := rows.Scan(&table, &text); err != nil {
			return nil, fmt.Errorf("read the rows of a table: %w", err)
		}
		if read[table], err = boundaryNormalized(table, tables[table], text); err != nil {
			return nil, err
		}
	}
	return read, rows.Err()
}

// boundaryNormalized is one table's rows, one JSON object to a line, as the comparison reads them:
// in each row a generated column's value, where it is not null, is "generated", and a derived
// column's value is what boundaryDerivedColumns keeps of it; every other value stays as written. The
// rows are sorted again, since a normalised value can move a row.
func boundaryNormalized(name string, table boundaryTable, text string) (string, error) {
	if text == "" {
		return "", nil
	}
	lines := strings.Split(text, "\n")
	for index, line := range lines {
		decoder := json.NewDecoder(strings.NewReader(line))
		decoder.UseNumber()
		var row map[string]any
		if err := decoder.Decode(&row); err != nil {
			return "", fmt.Errorf("read a row of %s: %w", name, err)
		}
		for column, value := range row {
			switch keep, derived := boundaryDerivedColumns[name+"."+column]; {
			case value == nil:
			case table.generated[column]:
				row[column] = "generated"
			case derived:
				if written, ok := value.(string); ok {
					row[column] = keep(written)
				}
			}
		}
		normalized, err := json.Marshal(row)
		if err != nil {
			return "", fmt.Errorf("write a row of %s: %w", name, err)
		}
		lines[index] = string(normalized)
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n"), nil
}
