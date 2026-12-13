package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/sourcetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func ruleProjectMigrations(t *testing.T) *sourcetest.RuleProjectMigrationSet {
	t.Helper()
	set, err := sourcetest.RuleProjectMigrationSets(Migrations())
	if err != nil {
		t.Fatalf("partition rule-project migrations: %v", err)
	}
	if len(set.Features) == 0 {
		t.Fatal("head adds no rule-project feature migrations beyond the pinned baseline")
	}
	return set
}

type ruleProjectBaseTemplate struct {
	admin    url.URL
	template string
}

func openRuleProjectBaseTemplate(t *testing.T, set *sourcetest.RuleProjectMigrationSet) ruleProjectBaseTemplate {
	t.Helper()
	migrations, err := pgmigrate.LoadBuilt(set.Base, "migrations")
	if err != nil {
		t.Fatalf("load pure-base migrations: %v", err)
	}
	if len(migrations) == 0 {
		t.Fatal("pure-base migration set is empty")
	}
	admin := adminDatabaseURL(t)
	ladder := newTemplateLadder(func(*testing.T) []pgmigrate.Migration { return migrations })
	t.Cleanup(func() {
		if err := ladder.dropAll(admin); err != nil {
			t.Errorf("drop pure-base template for %s: %v", set.TemplateKey("base"), err)
		}
	})
	return ruleProjectBaseTemplate{
		admin:    admin,
		template: ladder.template(t, admin, latestVersion),
	}
}

func (b ruleProjectBaseTemplate) open(t *testing.T) *Store {
	t.Helper()
	return openDatabaseCopy(t, b.admin, "dispatch_test_"+randomDatabaseSuffix(t), b.template)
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
	`insert into going_requests (id, author, project, words, created_at, ends_at)
		select '8a0b6b52-6d55-4f3c-9f0e-000000000005', '{"kind":"user","id":"alice@example.com"}',
			string_agg(md5(n::text), '' order by n), 'about an unknown long project', ` + boundaryAt + `, ` + boundaryEnds + `
		from generate_series(1, 512) n`,
	`insert into projects (key, name, default_assignee, created_at) values ('BNDL', 'Boundary later', 'alice@example.com', ` + boundaryAt + `)`,
	`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at) values
		('8a0b6b52-6d55-4f3c-9f0e-000000000002', 'BNDA-1', 'BNDA', 'spec', 'spec.md', 'doc', '{"kind":"user","id":"alice@example.com"}', ` + boundaryAt + `)`,
	`insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		values ('8a0b6b52-6d55-4f3c-9f0e-000000000002', ` + boundaryAt + `, '{"kind":"user","id":"alice@example.com"}', 1)`,
	`update artifact_deletions set deleted_at=null, deleted_by=null where artifact_id='8a0b6b52-6d55-4f3c-9f0e-000000000002'`,
	`insert into artifact_deletions as d (artifact_id, deleted_at, deleted_by, delete_count)
		values ('8a0b6b52-6d55-4f3c-9f0e-000000000002', ` + boundaryEnds + `, '{"kind":"user","id":"alice@example.com"}', 1)
		on conflict (artifact_id) do update set deleted_at=excluded.deleted_at, deleted_by=excluded.deleted_by, delete_count=d.delete_count+1`,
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

// The explicit project list also admits a request before its project exists.
// A nonempty project never falls back to the request's author.
func boundaryRequestSettings(t *testing.T, database *Store) []any {
	t.Helper()
	var project string
	if err := database.Pool.QueryRow(context.Background(),
		`select string_agg(md5(n::text), '' order by n) from generate_series(1, 512) n`).Scan(&project); err != nil {
		t.Fatalf("read the long project for the request role's viewer: %v", err)
	}
	return []any{"BNDA,BNDB,BNDL," + project, "alice@example.com", "true", "", "true", `{"kind":"user","id":"alice@example.com"}`}
}

// Each boundary runs with copies off, matching a rolling deploy while the previous release
// still writes. The negative control rewrites a supplied timestamp to prove the diff catches it.
func TestEachMigrationBoundaryAcceptsEveryWrite(t *testing.T) {
	t.Parallel()
	set := ruleProjectMigrations(t)
	base := openRuleProjectBaseTemplate(t, set)
	t.Run("the_deletion_mark_extension_invalidates_a_completed_fill", func(t *testing.T) {
		testDeletionMarkCopyExtension(t, set, base)
	})
	baseline := base.open(t)
	tables := boundaryColumns(t, baseline)
	roles := []struct {
		name     string
		settings string
		values   []any
	}{
		{"the owner", "", nil},
		{"dispatch_app", requestSettingsSQL, boundaryRequestSettings(t, baseline)},
	}
	want := map[string]map[string]string{}
	for _, role := range roles {
		rows, err := boundaryRows(base.open(t), tables, role.settings, role.values)
		if err != nil {
			t.Fatalf("the pure base (%s) refuses the writes of the release before as %s: %v", set.BaseIdentity, role.name, err)
		}
		want[role.name] = rows
	}
	t.Run("a_rewritten_supplied_time_is_named", func(t *testing.T) {
		database := base.open(t)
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
	for _, migration := range set.Features {
		t.Run(strings.TrimSuffix(migration.Name, ".up.sql"), func(t *testing.T) {
			t.Parallel()
			boundary, err := set.Through(migration.Version)
			if err != nil {
				t.Fatalf("build boundary set through %s: %v", migration.Name, err)
			}
			for _, role := range roles {
				// Clone the same base template used for want, then run this boundary's migrations.
				// Separately built through-version templates stamp their schema seed rows at
				// different times. Those are not differences caused by this change's migrations,
				// and normalizing the whole columns would hide the supplied times we must compare.
				database := base.open(t)
				if err := database.MigrateSet(context.Background(), boundary); err != nil {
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

// Hex-encoded MD5 digests of successive integers give 16 KiB of text with little
// repetition, unlike repeat('x', ...), which a B-tree entry can compress to fit.
func TestGoingRequestProjectCopiesKeepUnboundedValues(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	set := ruleProjectMigrations(t)
	base := openRuleProjectBaseTemplate(t, set)
	database := base.open(t)
	var project string
	if err := database.Pool.QueryRow(ctx,
		`select string_agg(md5(n::text), '' order by n) from generate_series(1, 512) n`).Scan(&project); err != nil {
		t.Fatal(err)
	}
	if len(project) != 16384 {
		t.Fatalf("project is %d bytes, want 16384", len(project))
	}
	settings := boundaryRequestSettings(t, database)
	write := func(id string, request bool) error {
		return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if request {
				if _, err := tx.Exec(ctx, requestSettingsSQL, settings...); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `
				insert into going_requests (id, author, project, words, created_at, ends_at)
				values ($1, '{"kind":"user","id":"alice@example.com"}', $2,
					'about an unknown long project', `+boundaryAt+`, `+boundaryEnds+`)`, id, project); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `
				insert into going_events (request_id, sequence, name, data, created_at)
				values ($1, 1, 'start', '{}', `+boundaryAt+`)`, id)
			return err
		})
	}
	var requests []string
	read := func(copied bool) {
		t.Helper()
		for _, id := range requests {
			var stored string
			var copy *string
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, requestSettingsSQL, settings...); err != nil {
					return err
				}
				if copied {
					return tx.QueryRow(ctx, `
						select r.project, e.rule_project from going_requests r
						join going_events e on e.request_id = r.id
						where r.id = $1 and e.sequence = 1`, id).Scan(&stored, &copy)
				}
				return tx.QueryRow(ctx, `
					select r.project from going_requests r
					join going_events e on e.request_id = r.id
					where r.id = $1 and e.sequence = 1`, id).Scan(&stored)
			}); err != nil {
				t.Fatalf("read request %s and its event as dispatch_app: %v", id, err)
			}
			if stored != project {
				t.Fatalf("request %s holds %q, want the whole %d-byte project", id, stored, len(project))
			}
			if copied {
				if copy == nil {
					t.Fatalf("request %s's event has no project copy", id)
				}
				if *copy != project {
					t.Fatalf("request %s's event holds copy %q, want the whole %d-byte project", id, *copy, len(project))
				}
			}
		}
		hidden := slices.Clone(settings)
		hidden[0] = ""
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, requestSettingsSQL, hidden...); err != nil {
				return err
			}
			var seen int
			if err := tx.QueryRow(ctx, `
				select (select count(*) from going_requests where project = $1)
					+ (select count(*) from going_events where request_id in (
						'8a0b6b52-6d55-4f3c-9f0e-000000000006', '8a0b6b52-6d55-4f3c-9f0e-000000000007',
						'8a0b6b52-6d55-4f3c-9f0e-000000000008', '8a0b6b52-6d55-4f3c-9f0e-000000000009'))`,
				project).Scan(&seen); err != nil {
				return err
			}
			if seen != 0 {
				return fmt.Errorf("the author without project access reads %d requests or events, want none", seen)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		id      string
		request bool
	}{
		{"8a0b6b52-6d55-4f3c-9f0e-000000000006", false},
		{"8a0b6b52-6d55-4f3c-9f0e-000000000007", true},
	} {
		if err := write(row.id, row.request); err != nil {
			t.Fatalf("the base refuses the long project and its event (request role %t): %v", row.request, err)
		}
		requests = append(requests, row.id)
	}
	read(false)
	head, err := set.Through(set.Features[len(set.Features)-1].Version)
	if err != nil {
		t.Fatalf("build full feature migration set: %v", err)
	}
	if err := database.MigrateSet(ctx, head); err != nil {
		t.Fatalf("apply the feature migrations over the base's long project: %v", err)
	}
	read(false)
	var empty int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from going_events where rule_project is null and request_id in (
			'8a0b6b52-6d55-4f3c-9f0e-000000000006', '8a0b6b52-6d55-4f3c-9f0e-000000000007')`).Scan(&empty); err != nil || empty != len(requests) {
		t.Fatalf("the migrations leave %d old event copies empty (%v), want %d for the background fill", empty, err, len(requests))
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_catalog.pg_advisory_xact_lock_shared($1, $2)`, RuleProjectGateNamespace, RuleProjectGateKey); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			update public.rule_project_earlier_mark
			set seen_at = least(seen_at, now() - make_interval(secs => $1) - interval '1 minute')
			where singleton`, OwnerLockMarkWindow.Seconds())
		return err
	}); err != nil {
		t.Fatalf("age the earlier-build mark under the copy gate: %v", err)
	}
	if _, err := database.FillRuleProjects(ctx); err != nil {
		t.Fatalf("fill the old event copies and activate their policies: %v", err)
	}
	state, err := database.RuleProjectFillState(ctx)
	if err != nil || state.Due() {
		t.Fatalf("the fill leaves state %+v (%v), want writing and reading on with the full pass complete", state, err)
	}
	read(true)
	for _, row := range []struct {
		id      string
		request bool
	}{
		{"8a0b6b52-6d55-4f3c-9f0e-000000000008", false},
		{"8a0b6b52-6d55-4f3c-9f0e-000000000009", true},
	} {
		if err := write(row.id, row.request); err != nil {
			t.Fatalf("write the long project and its event with copies acting (request role %t): %v", row.request, err)
		}
		requests = append(requests, row.id)
	}
	read(true)
	if _, err := database.FillRuleProjects(ctx); err != nil {
		t.Fatalf("run the upkeep pass over the long project copies: %v", err)
	}
	read(true)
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
	set := ruleProjectMigrations(t)
	base := openRuleProjectBaseTemplate(t, set)
	for _, row := range []struct {
		table, column, index, insert string
		version                      int
	}{
		{
			"search_term_queue", "issue_key", "search_term_queue_issue_key",
			`insert into search_term_queue (id, kind, issue_key) values ($2, 'issue', $1)`,
			20261212195301,
		},
		{
			"pull_request_attribution_moves", "from_key", "pull_request_attribution_moves_from_key",
			`insert into pull_request_attribution_moves (repo, number, from_key, source)
				values ('acme/long-key', $2, $1, 'title')`,
			20261212195304,
		},
		{
			"pull_request_attribution_moves", "to_key", "pull_request_attribution_moves_to_key",
			`insert into pull_request_attribution_moves (repo, number, to_key, source)
				values ('acme/long-key', $2, $1, 'title')`,
			20261212195305,
		},
	} {
		t.Run(row.table+"."+row.column, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := base.open(t)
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
			boundary, err := set.Through(row.version)
			if err != nil {
				t.Fatalf("build boundary set through %d: %v", row.version, err)
			}
			if err := database.MigrateSet(ctx, boundary); err != nil {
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

func TestCopiedProjectColumnMigrationLetsADocumentReaderFinish(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	set := ruleProjectMigrations(t)
	base := openRuleProjectBaseTemplate(t, set)
	database := base.open(t)
	before, err := set.Through(20261212195102)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.MigrateSet(ctx, before); err != nil {
		t.Fatal(err)
	}
	through, err := set.Through(20261212195103)
	if err != nil {
		t.Fatal(err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, "lock table public.artifacts in access share mode"); err != nil {
		t.Fatal(err)
	}
	migrated := make(chan error, 1)
	go func() { migrated <- database.MigrateSet(ctx, through) }()
	waitForQueuedLock(t, database, "artifacts", "AccessExclusiveLock")
	if _, err := holder.Exec(ctx, "lock table public.artifact_versions in access share mode"); err != nil {
		t.Fatalf("the document reader cannot finish while its column migration waits: %v", err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-migrated; err != nil {
		t.Fatalf("the column migration failed after the document reader finished: %v", err)
	}
}

// TestCopiedProjectMigrationsGiveUpBeforeAReadOrWriteCycleDeadlocks uses the shipped migrations
// and runner, including its SHARE UPDATE EXCLUSIVE first locks. Those locks let the hand
// transaction through; each migration's later upgrade closes the concrete read/write cycle.
// Its 500 ms local bound must lose with retryable 55P03 before deadlock_timeout can abort either
// participant with 40P01, after which the runner retries and applies the migration.
func TestCopiedProjectMigrationsGiveUpBeforeAReadOrWriteCycleDeadlocks(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLogs, logtest.SetDefault) to read the runner's retry line.
	for _, row := range []struct {
		name, held, next, mode, waiting string
		before, through                 int
	}{
		{"writer columns against a dashboard read", "dashboard_builds", "server_processes", "access share", "AccessExclusiveLock", 20261212195000, 20261212195001},
		{"arrival triggers against a deregistration", "server_processes", "dashboard_builds", "row exclusive", "ShareRowExclusiveLock", 20261212195002, 20261212195003},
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

func testDeletionMarkCopyExtension(t *testing.T, set *sourcetest.RuleProjectMigrationSet, base ruleProjectBaseTemplate) {
	t.Helper()
	ctx := t.Context()
	database := base.open(t)
	before, err := set.Through(20261212195902)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.MigrateSet(ctx, before); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`update rule_project_earlier_mark set seen_at='-infinity',writing=true where singleton`)
	exec(`update rule_project_fill set generation=(select generation from rule_project_earlier_mark where singleton),done_at=now(),ended_at=now()`)
	exec(`update rule_project_reading set reading=true where singleton`)
	exec(`insert into projects(key,name,default_assignee) values ('MARK','Mark copies','owner@example.com')`)
	exec(`insert into issues(key,project_key,number,title,created_by,rank) values ('MARK-1','MARK',1,'Mark copies','{}','a')`)
	const document = "00000000-0000-4000-8000-000000000079"
	exec(`insert into artifacts(id,issue_key,project_key,slug,name,kind,created_by) values ($1,'MARK-1','MARK','mark','Mark','doc','{}')`, document)
	exec(`insert into artifact_deletions(artifact_id,deleted_at,deleted_by,delete_count) values ($1,now(),'{"kind":"user","id":"owner@example.com"}',1)`, document)
	old, err := database.RuleProjectFillState(ctx)
	if err != nil || old.Due() {
		t.Fatalf("the completed earlier table set is due=%t, error=%v", old.Due(), err)
	}
	for _, version := range []int{20261213212714, 20261213212715, 20261213212716, 20261213212717} {
		boundary, err := set.Through(version)
		if err != nil {
			t.Fatal(err)
		}
		if err := database.MigrateSet(ctx, boundary); err != nil {
			t.Fatal(err)
		}
		state, err := database.RuleProjectFillState(ctx)
		if err != nil || state.Writing || state.Reading || !state.Due() || state.Generation != old.Generation+1 {
			t.Fatalf("after %d: state=%+v error=%v, want both switches off and a new full generation", version, state, err)
		}
		var pending bool
		if err := database.Pool.QueryRow(ctx, `select generation is null and done_at is null and ended_at is null
			from rule_project_fill where table_name='artifact_deletions'`).Scan(&pending); err != nil || !pending {
			t.Fatalf("after %d the new table is marked filled: pending=%t error=%v", version, pending, err)
		}
	}
	exec(`update rule_project_earlier_mark set writing=true where singleton`)
	exec(`update rule_project_fill set generation=(select generation from rule_project_earlier_mark where singleton)`)
	exec(`update rule_project_reading set reading=true where singleton`)
	state, err := database.RuleProjectFillState(ctx)
	if err != nil || state.Reading || !state.Due() {
		t.Fatalf("an older pass's raw reading flag authorized the unwalked mark table: state=%+v error=%v", state, err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `create or replace function public.dispatch_rule_project_reading() returns boolean
		language sql stable security definer set search_path=pg_catalog,public
		begin atomic select coalesce((select reading from public.rule_project_reading where singleton),false); end`); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal(err)
	}
	var wronglyReading bool
	if err := tx.QueryRow(ctx, `select public.dispatch_rule_project_reading()`).Scan(&wronglyReading); err != nil || !wronglyReading {
		_ = tx.Rollback(ctx)
		t.Fatalf("removing the new-table activation guard did not expose the stale reading flag: reading=%t error=%v", wronglyReading, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	ended, err := (RuleProjectFill{}).endPass(ctx, database, state.Generation, true)
	if err != nil || ended {
		t.Fatalf("a pass with an unwalked registered table ended=%t error=%v", ended, err)
	}
	if _, err := (RuleProjectFill{}).Run(ctx, database); err != nil {
		t.Fatal(err)
	}
	var complete bool
	if err := database.Pool.QueryRow(ctx, `select public.dispatch_rule_project_reading() and d.rule_project='MARK'
		and d.delete_count=1 and d.deleted_at is not null and f.done_at is not null
		from artifact_deletions d join rule_project_fill f on f.table_name='artifact_deletions'
		where d.artifact_id=$1::uuid`, document).Scan(&complete); err != nil || !complete {
		t.Fatalf("the full extension fill left an incomplete mark or changed its retained fields: complete=%t error=%v", complete, err)
	}
}
