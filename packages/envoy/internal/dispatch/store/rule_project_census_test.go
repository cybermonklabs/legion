package store

import (
	"context"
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

// boundaryVolatile matches a column default that answers another value in each database: a
// clock, a random value or the transaction's own id. A column of such a default, or of a time or
// a transaction id type, holds a value no two databases share, so the comparison leaves it out.
var boundaryVolatile = regexp.MustCompile(`now\(\)|clock_timestamp|statement_timestamp|transaction_timestamp|gen_random_uuid|random\(|txid_current|pg_current_xact_id`)

// boundaryVolatileTypes are the column types the comparison leaves out for the same reason.
var boundaryVolatileTypes = map[string]bool{
	"timestamp with time zone": true, "timestamp without time zone": true, "xid": true, "xid8": true,
}

// boundaryVolatileColumns are the columns of no volatile type or default whose value a trigger
// derives from one, each with what it is derived from, which the comparison leaves out too.
var boundaryVolatileColumns = map[string]string{
	"search_coverage_issues.inputs": "search_coverage_issue_inputs over the issue's created_at and its embedding row's xmin",
}

// boundaryWrites are the writes the release before sends to each source and to the tables of the
// class around them (section 12's row): a project, issues, a going request about a project made
// after it, a document with a block, a comment with a block, a message, an issue link, two
// citations (from a comment to an issue and from a document to a block), a graph node and a tuple,
// a workflow node and its part_of tuple, and a pull request head. Each names the base's columns
// alone, as that release's statements do, and none names a copy column.
var boundaryWrites = []string{
	`insert into projects (key, name, default_assignee) values ('BNDA', 'Boundary A', 'alice@example.com'), ('BNDB', 'Boundary B', 'alice@example.com')`,
	`insert into issues (key, project_key, number, title, created_by, rank) values
		('BNDA-1', 'BNDA', 1, 'First', '{"kind":"user","id":"alice@example.com"}', 'a'),
		('BNDA-2', 'BNDA', 2, 'Second', '{"kind":"user","id":"alice@example.com"}', 'b'),
		('BNDB-1', 'BNDB', 1, 'Other', '{"kind":"user","id":"alice@example.com"}', 'a')`,
	`insert into going_requests (id, author, project, words, ends_at) values
		('8a0b6b52-6d55-4f3c-9f0e-000000000001', '{"kind":"user","id":"alice@example.com"}', 'BNDL', 'about a later project', now() + interval '1 day')`,
	`insert into projects (key, name, default_assignee) values ('BNDL', 'Boundary later', 'alice@example.com')`,
	`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by) values
		('8a0b6b52-6d55-4f3c-9f0e-000000000002', 'BNDA-1', 'BNDA', 'spec', 'spec.md', 'doc', '{"kind":"user","id":"alice@example.com"}')`,
	`insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at) values
		('8a0b6b52-6d55-4f3c-9f0e-000000000002', 'b-one', 'BNDA-1/spec#b-one', 'paragraph', 'sha', 'One', 1, now())`,
	`insert into comments (id, issue_key, author, body) values
		('8a0b6b52-6d55-4f3c-9f0e-000000000003', 'BNDA-1', '{"kind":"user","id":"alice@example.com"}', 'See BNDB-1')`,
	`insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at) values
		('8a0b6b52-6d55-4f3c-9f0e-000000000003', 'c-one', 'comment/8a0b6b52-6d55-4f3c-9f0e-000000000003#c-one', 0, 'paragraph', 'sha', 'See', 1, now())`,
	`insert into messages (id, issue_key, author, body) values
		('8a0b6b52-6d55-4f3c-9f0e-000000000004', 'BNDA-2', '{"kind":"session","id":"s-boundary"}', 'A message')`,
	`insert into issue_links (issue_key, kind, target_key) values ('BNDA-2', 'blocked_by', 'BNDA-1')`,
	`insert into refs (from_kind, from_id, to_kind, to_id) values
		('comment', '8a0b6b52-6d55-4f3c-9f0e-000000000003', 'issue', 'BNDB-1'),
		('artifact', '8a0b6b52-6d55-4f3c-9f0e-000000000002', 'block', 'BNDA-1/spec#b-one')`,
	`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key) values
		('issue', 'BNDA-1', 'issue', 'project', 'live', now(), '{"kind":"user","id":"alice@example.com"}', 0, 'BNDA'),
		('issue', 'BNDB-1', 'issue', 'project', 'live', now(), '{"kind":"user","id":"alice@example.com"}', 0, 'BNDB')`,
	`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
		('issue', 'BNDA-1', 'mentions', 'issue', 'BNDB-1', now(), '{"kind":"user","id":"alice@example.com"}', 0)`,
	`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event) values
		('step', 'bnd-step', 'step', 'project', 'live', '{"issue":"BNDA-1"}', now(), '{"kind":"user","id":"alice@example.com"}', 0)`,
	`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
		('step', 'bnd-step', 'part_of', 'issue', 'BNDA-1', now(), '{"kind":"user","id":"alice@example.com"}', 0)`,
	`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ('acme/boundary', 1, 'aaaa', 'open', 'BNDA-1')`,
}

// boundaryRequestSettings are the viewer settings the request role writes under: a person who
// sees the three projects the writes make, in a deployment that holds a private project, so each
// policy decides each row by its own arm rather than by the fast path; its caller is the going
// request's author, whom the author rule admits while the request's project does not exist yet.
var boundaryRequestSettings = []any{"BNDA,BNDB,BNDL", "alice@example.com", "true", "", "true", `{"kind":"user","id":"alice@example.com"}`}

// TestEachMigrationBoundaryAcceptsEveryWrite (section 12's row "every migration boundary keeps the
// writes"): for each migration of INFRA-7591 in order, a database migrated through it takes the
// writes the release before sends (boundaryWrites), as the owner and as dispatch_app, each as at
// the base: no error, and the same rows in every table of the base, read by the base's columns.
// Each boundary runs with the copies off, as the migration's literal rows leave them (P13), which
// is how the release before meets each boundary while a deploy applies them.
func TestEachMigrationBoundaryAcceptsEveryWrite(t *testing.T) {
	t.Parallel()
	base, change := ruleProjectBase(t)
	requireRuleProjectMigrations(t, base, change)
	columns := boundaryColumns(t, openMigratedTestStore(t, base.Version))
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
		rows, err := boundaryRows(openMigratedTestStore(t, base.Version), columns, role.settings, role.values)
		if err != nil {
			t.Fatalf("the base (%s) refuses the writes of the release before as %s: %v", base.Name, role.name, err)
		}
		want[role.name] = rows
	}
	for _, migration := range change {
		t.Run(strings.TrimSuffix(migration.Name, ".up.sql"), func(t *testing.T) {
			t.Parallel()
			for _, role := range roles {
				rows, err := boundaryRows(openMigratedTestStore(t, migration.Version), columns, role.settings, role.values)
				if err != nil {
					t.Errorf("a database migrated through %s refuses, as %s, a write of the release before that the base takes: %v", migration.Name, role.name, err)
					continue
				}
				for _, table := range slices.Sorted(maps.Keys(columns)) {
					if rows[table] != want[role.name][table] {
						t.Errorf("as %s, through %s, %s holds rows the base does not:\nat the base:\n%s\nthrough %s:\n%s",
							role.name, migration.Name, table, want[role.name][table], migration.Name, rows[table])
					}
				}
			}
		})
	}
}

// boundaryColumns is, for each table of schema public at the base but schema_migrations, the
// columns the comparison reads: every column but one whose type or default holds a value of the
// database it was written in (boundaryVolatile, boundaryVolatileTypes).
func boundaryColumns(t *testing.T, base *Store) map[string][]string {
	t.Helper()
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
	columns := map[string][]string{}
	for rows.Next() {
		var table, column, kind, defaulted string
		if err := rows.Scan(&table, &column, &kind, &defaulted); err != nil {
			t.Fatalf("read a column of the base: %v", err)
		}
		if _, seen := columns[table]; !seen {
			columns[table] = []string{}
		}
		if _, derived := boundaryVolatileColumns[table+"."+column]; derived || boundaryVolatileTypes[kind] || boundaryVolatile.MatchString(defaulted) {
			continue
		}
		columns[table] = append(columns[table], column)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the base's columns: %v", err)
	}
	if len(columns) == 0 {
		t.Fatal("the base holds no table of schema public, so the boundaries compare nothing")
	}
	return columns
}

// boundaryRows runs boundaryWrites in one transaction on database, first sending settings with
// values where settings is not empty (the request role's settings statement), commits, and answers
// each table's rows read by its columns, each row as its JSON text, one to a line in sorted order.
func boundaryRows(database *Store, columns map[string][]string, settings string, values []any) (map[string]string, error) {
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
	for _, table := range slices.Sorted(maps.Keys(columns)) {
		literal := "'{}'::text[]"
		if len(columns[table]) > 0 {
			literal = "array['" + strings.Join(columns[table], "', '") + "']::text[]"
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
		read[table] = text
	}
	return read, rows.Err()
}
