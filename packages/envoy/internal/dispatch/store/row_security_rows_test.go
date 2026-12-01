package store_test

// row_security_rows_test.go writes a generated world (row_security_world_test.go) into a migrated
// database, as the table owner, and records each row's projects as it writes them: rows of every
// class of store.RowSecurityClasses, in batches, each batch one transaction whose rows all belong
// to the projects the batch names.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// rsTime is the moment every generated row is stamped with where a column needs one.
const rsTime = `'2026-11-30T12:00:00Z'::timestamptz`

// rsWord is the word every generated text holds, which the run's searches look for.
const rsWord = "lantern"

// rsRecord is what the generator recorded of the rows it wrote: for each table, each row's identity
// (rsTable.identity) and the projects the row belongs to (rsNoProject for a row of no project); the
// rows the migrations left before the generator wrote anything, which no expected answer judges;
// and the project of each object an edge of the graph can name, by kind and id.
type rsRecord struct {
	owners   map[string]map[string][]string
	baseline map[string]map[string]bool
	objects  map[string][]string
}

// ownersOf is the recorded projects of one row, and false where the generator wrote no such row.
func (r *rsRecord) ownersOf(table, identity string) ([]string, bool) {
	owners, ok := r.owners[table][identity]
	return owners, ok
}

// rows is how many rows the generator recorded in all, and in table.
func (r *rsRecord) rows(table string) int { return len(r.owners[table]) }

// rsTable is one table of schema public as the run reads it: its name, its class, whether row
// security is on, and identity, the SQL expression of a row's identity (its primary key, else a
// unique index of plain columns, else the columns rsIdentityColumns names), as one text.
type rsTable struct {
	name     string
	class    store.RowSecurityClass
	secured  bool
	identity string
}

// rsIdentityColumns names the identity of each table whose rows no primary key and no unique index
// of plain columns tells apart: the columns a row of it is known by.
var rsIdentityColumns = map[string][]string{
	"comment_watermarks":       {"issue_key", "artifact_id"},
	"doc_ask_block_authors":    {"artifact_id", "block_id"},
	"going_request_posts":      {"request_id", "comment_id", "message_id"},
	"session_owners":           {"session_id", "login"},
	"session_projects":         {"session_id", "project_key"},
	"session_reached_projects": {"session_id", "project_key"},
}

// rsTables reads every table of schema public from the catalog, with its class and its identity,
// sorted by name. A table no class names, or one whose identity it cannot decide, fails t.
func rsTables(t *testing.T, ctx context.Context, database *store.Store) []rsTable {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select c.relname, c.relrowsecurity,
			coalesce((
				select array_agg(a.attname::text order by k.ordinality)
				from pg_index i
				cross join lateral unnest(i.indkey) with ordinality k (attnum, ordinality)
				join pg_attribute a on a.attrelid = c.oid and a.attnum = k.attnum
				where i.indexrelid = (
					select x.indexrelid from pg_index x
					where x.indrelid = c.oid and x.indisunique and x.indpred is null and x.indexprs is null
					order by x.indisprimary desc, x.indnatts, x.indexrelid limit 1)
			), '{}')
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('r', 'p')
		order by c.relname`)
	if err != nil {
		t.Fatalf("read the tables of schema public: %v", err)
	}
	type catalogTable struct {
		name    string
		secured bool
		columns []string
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (catalogTable, error) {
		var table catalogTable
		return table, row.Scan(&table.name, &table.secured, &table.columns)
	})
	if err != nil {
		t.Fatalf("read the tables of schema public: %v", err)
	}
	var tables []rsTable
	for _, table := range read {
		class, ok := store.RowSecurityClasses[table.name]
		if !ok {
			t.Fatalf("table %s is in no class of store.RowSecurityClasses (TestEveryTableIsClassedForRowSecurity says so too)", table.name)
		}
		columns := table.columns
		if named, ok := rsIdentityColumns[table.name]; ok {
			columns = named
		}
		switch {
		case len(columns) == 0 && !table.secured:
			// A table of class N or X is read whole, row against row: no rule judges its rows.
			tables = append(tables, rsTable{name: table.name, class: class.Class, identity: pgx.Identifier{table.name}.Sanitize() + "::text"})
			continue
		case len(columns) == 0:
			t.Fatalf("table %s has no primary key and no unique index of plain columns: name the columns a row of it is known by in rsIdentityColumns", table.name)
		}
		parts := make([]string, 0, len(columns))
		for _, column := range columns {
			parts = append(parts, fmt.Sprintf(`coalesce(%s::text, '∅')`, pgx.Identifier{column}.Sanitize()))
		}
		tables = append(tables, rsTable{name: table.name, class: class.Class, secured: table.secured, identity: "concat_ws(' | ', " + strings.Join(parts, ", ") + ")"})
	}
	return tables
}

// rsWriter writes a world into database as the table owner, one batch at a time, and records
// each row a batch made: every row of a secured table that no earlier read held is the batch's.
type rsWriter struct {
	t        *testing.T
	ctx      context.Context
	database *store.Store
	world    *rsWorld
	tables   []rsTable
	record   *rsRecord
	seen     map[string]map[string]bool
}

// rsWrite writes world into database and answers what it recorded. It writes the people, the
// groups and the session fill mark first (tables of class N), reads every secured table as the
// baseline the migrations left, then writes each project's rows, the rows of no project, and the
// rows that join two projects.
func rsWrite(t *testing.T, ctx context.Context, database *store.Store, world *rsWorld, tables []rsTable) *rsRecord {
	t.Helper()
	w := &rsWriter{t: t, ctx: ctx, database: database, world: world, tables: tables,
		record: &rsRecord{owners: map[string]map[string][]string{}, baseline: map[string]map[string]bool{}, objects: map[string][]string{}},
		seen:   map[string]map[string]bool{}}
	var machinery strings.Builder
	machinery.WriteString("insert into session_projects_filled default values;\n")
	for _, person := range world.people {
		if person.kind != "" {
			fmt.Fprintf(&machinery, "insert into people (email, member_kind) values (%s, %s);\n", quote(person.login), quote(string(person.kind)))
		}
	}
	for _, group := range world.groups {
		fmt.Fprintf(&machinery, "insert into access_groups (name, owner) values (%s, %s);\n", quote(group.name), quote(group.owner))
		for _, member := range group.members {
			fmt.Fprintf(&machinery, "insert into access_group_members (group_name, person) values (%s, %s);\n", quote(group.name), quote(member))
		}
	}
	w.exec(machinery.String())
	w.snapshot(nil)
	w.record.baseline = w.seen
	w.seen = map[string]map[string]bool{}
	for table, identities := range w.record.baseline {
		w.seen[table] = maps.Clone(identities)
	}
	for index, project := range world.projects {
		w.batch([]string{project.key}, rsProjectRows(world, index))
	}
	if len(world.projects) > 0 {
		w.batch([]string{rsNoProject}, rsUnownedRows())
	}
	for index, project := range world.projects {
		w.batch([]string{rsNoProject, project.key}, rsPriorityRows(world, index))
		for other := range world.projects {
			if other == index {
				continue
			}
			w.batch([]string{project.key, world.projects[other].key}, rsPairRows(world, index, other))
			w.batch([]string{project.key}, rsCheckOfAnotherProject(world, index, other))
		}
	}
	return w.record
}

// exec runs sql, any number of statements, in one transaction of the system pool, failing t.
func (w *rsWriter) exec(sql string) {
	w.t.Helper()
	tx, err := w.database.Pool.Begin(w.ctx)
	if err != nil {
		w.t.Fatalf("begin a generator batch: %v", err)
	}
	defer tx.Rollback(w.ctx)
	if _, err := tx.Exec(w.ctx, sql); err != nil {
		w.t.Fatalf("seed %d: write a generator batch: %v\n%s", w.world.seed, err, sql)
	}
	if err := tx.Commit(w.ctx); err != nil {
		w.t.Fatalf("seed %d: commit a generator batch: %v", w.world.seed, err)
	}
}

// batch writes rows (rsRows) in one transaction and records every row of a secured table it made
// as belonging to owners, and each object rows names as belonging to its project.
func (w *rsWriter) batch(owners []string, rows rsRows) {
	w.t.Helper()
	w.exec(rows.sql)
	w.snapshot(owners)
	for object, project := range rows.objects {
		w.record.objects[object] = []string{project}
	}
}

// snapshot reads every secured table as the owner, in one batch, and records each identity no
// earlier read held as owners' (none where owners is nil, the baseline read). A row of
// delivery_changes that names no repository is recorded as a row of no project whatever batch
// wrote it: the change notices of a session group or of the delivery settings name no
// repository and so no project (rsUnownedChange).
func (w *rsWriter) snapshot(owners []string) {
	w.t.Helper()
	batch := &pgx.Batch{}
	var read []rsTable
	for _, table := range w.tables {
		if table.secured {
			read = append(read, table)
			batch.Queue(`select ` + table.identity + `, ` + rsUnownedChange(table.name) + ` from public.` + pgx.Identifier{table.name}.Sanitize())
		}
	}
	results := w.database.Pool.SendBatch(w.ctx, batch)
	defer results.Close()
	for _, table := range read {
		rows, err := results.Query()
		if err != nil {
			w.t.Fatalf("snapshot %s: %v", table.name, err)
		}
		for rows.Next() {
			var identity string
			var unowned bool
			if err := rows.Scan(&identity, &unowned); err != nil {
				w.t.Fatalf("snapshot %s: %v", table.name, err)
			}
			if w.seen[table.name] == nil {
				w.seen[table.name] = map[string]bool{}
			}
			if w.seen[table.name][identity] {
				continue
			}
			w.seen[table.name][identity] = true
			if owners == nil {
				continue
			}
			if w.record.owners[table.name] == nil {
				w.record.owners[table.name] = map[string][]string{}
			}
			if unowned {
				w.record.owners[table.name][identity] = []string{rsNoProject}
			} else {
				w.record.owners[table.name][identity] = slices.Clone(owners)
			}
		}
		if err := rows.Err(); err != nil {
			w.t.Fatalf("snapshot %s: %v", table.name, err)
		}
	}
	if err := results.Close(); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		w.t.Fatalf("snapshot the secured tables: %v", err)
	}
}

// rsUnownedChange is the SQL of whether a row of table names no project of its own whatever batch
// wrote it: a delivery change that names no repository.
func rsUnownedChange(table string) string {
	if table == "delivery_changes" {
		return "repo is null"
	}
	return "false"
}

// rsRows is one batch's SQL and the project of each object of the graph its rows make, by
// "<kind> <id>", the form an edge of graph_edges names an end by.
type rsRows struct {
	sql     string
	objects map[string]string
}

// rsIDs are the ids of one project's generated rows.
type rsIDs struct {
	key, lower, owner, actor, repo, session         string
	issue1, issue2, doc, guide, docRef, guideRef    string
	ask1, ask2, ask3, comment1, comment2, comment3  string
	message, checkResult, going, conditional, broad string
	run                                             int
}

// rsIDsOf is the ids of the world's project index: every uuid canonical and unique in the world,
// built from the project's place and the object's.
func rsIDsOf(world *rsWorld, index int) rsIDs {
	project := world.projects[index]
	id := func(n int) string { return fmt.Sprintf("%08x-0000-4000-8000-%012x", index+1, n) }
	ids := rsIDs{
		key: project.key, lower: strings.ToLower(project.key), owner: project.owner, repo: project.repo,
		actor:   fmt.Sprintf(`'{"kind":"user","id":%q}'::jsonb`, project.owner),
		session: "ses_" + strings.ToLower(project.key) + "_worker",
		issue1:  project.key + "-1", issue2: project.key + "-2",
		doc: id(1), guide: id(2), ask1: id(3), ask2: id(4), ask3: id(5),
		comment1: id(6), comment2: id(7), comment3: id(8), message: id(9), checkResult: id(10),
		going: id(11), conditional: id(12), broad: id(13),
		run: 1000 + index,
	}
	ids.docRef, ids.guideRef = ids.issue1+"/spec", project.key+"/guide"
	return ids
}

// replace writes the ids into sql, whose tokens are the ids' names in braces.
func (ids rsIDs) replace(sql string) string {
	return strings.NewReplacer(
		"{P}", ids.key, "{p}", ids.lower, "{OWNER}", ids.owner, "{ACTOR}", ids.actor, "{R}", ids.repo, "{S}", ids.session,
		"{I1}", ids.issue1, "{I2}", ids.issue2, "{D}", ids.doc, "{PD}", ids.guide, "{DREF}", ids.docRef, "{PDREF}", ids.guideRef,
		"{A1}", ids.ask1, "{A2}", ids.ask2, "{A3}", ids.ask3, "{DOCNOHYPHENS}", strings.ReplaceAll(ids.doc, "-", ""),
		"{C1}", ids.comment1, "{C2}", ids.comment2, "{C3}", ids.comment3, "{M1}", ids.message,
		"{CR}", ids.checkResult, "{GR}", ids.going, "{CQ}", ids.conditional, "{SG}", ids.broad,
		"{RUN}", fmt.Sprint(ids.run), "{T}", rsTime, "{W}", rsWord,
		"{SHA}", strings.Repeat("a", 40),
	).Replace(sql)
}

// rsProjectRows is every row of the world's project index: the project, its access list, two
// issues, an issue's primary document and a project document, asks and comments on each, a
// message, events of each owner kind, a session working in the project, graph nodes and tuples,
// references, and a row of every other secured table that belongs to one of them, so each table
// of every class holds rows of the project. Triggers write more rows of the same project (the
// search, block and coverage bookkeeping), which the batch records as the project's too.
func rsProjectRows(world *rsWorld, index int) rsRows {
	project := world.projects[index]
	ids := rsIDsOf(world, index)
	visibility := "public"
	if project.private {
		visibility = "private"
	}
	var access strings.Builder
	for _, person := range project.persons {
		fmt.Fprintf(&access, "insert into project_access (project_key, principal_kind, principal, added_by) values ('{P}', 'person', %s, {ACTOR});\n", quote(person))
	}
	for _, group := range project.groups {
		fmt.Fprintf(&access, "insert into project_access (project_key, principal_kind, principal, added_by) values ('{P}', 'group', %s, {ACTOR});\n", quote(group))
	}
	sql := `
insert into projects (key, name, default_assignee, owner, visibility, default_repo, created_at) values ('{P}', 'The {W} project {P}', '{OWNER}', '{OWNER}', '` + visibility + `', '{R}', {T});
` + access.String() + `
insert into issues (key, project_key, number, title, rank, created_by, created_at, updated_at) values ('{I1}', '{P}', 1, 'The {W} issue of {P}', 'm', {ACTOR}, {T}, {T});
insert into issues (key, project_key, number, title, rank, parent_key, created_by, created_at, updated_at) values ('{I2}', '{P}', 2, 'The second {W} issue of {P}', 'n', '{I1}', {ACTOR}, {T}, {T});
insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at) values ('{D}', '{I1}', '{P}', 'spec', 'spec.md', 'doc', true, {ACTOR}, {T});
insert into artifacts (id, project_key, slug, name, kind, created_by, created_at) values ('{PD}', '{P}', 'guide', 'guide.md', 'doc', {ACTOR}, {T});
insert into artifact_versions (artifact_id, number, markdown, created_at) values ('{D}', 1, E'# Spec\n\nThe {W} spec of {P}.\n', {T}), ('{PD}', 1, E'# Guide\n\nThe {W} guide of {P}.\n', {T});
insert into asks (id, issue_key, author, question, options, created_at) values ('{A1}', '{I1}', {ACTOR}, 'Is the {W} of {P} lit?', '[{"label":"Yes"},{"label":"No"}]', {T});
insert into asks (id, artifact_id, author, question, created_at) values ('{A2}', '{PD}', {ACTOR}, 'Does the {W} guide of {P} hold?', {T});
insert into asks (id, issue_key, author, question, anchor, created_at) values ('{A3}', '{I1}', {ACTOR}, 'An anchored {W} ask of {P}', '{"artifact_id":"{DOCNOHYPHENS}"}', {T});
insert into comments (id, issue_key, author, body, created_at) values ('{C1}', '{I1}', {ACTOR}, 'A {W} remark on {I1}.', {T});
insert into comments (id, artifact_id, author, body, created_at) values ('{C2}', '{PD}', {ACTOR}, 'A {W} remark on the guide of {P}.', {T});
insert into comments (id, issue_key, author, body, reply_to, created_at) values ('{C3}', '{I1}', {ACTOR}, 'A {W} reply on {I1}.', '{C1}', {T});
insert into messages (id, issue_key, author, body, target, created_at) values ('{M1}', '{I1}', {ACTOR}, 'A {W} message on {I1}.', 'session:{S}', {T});
insert into events (issue_key, seq, type, actor, payload, notify, created_at) values ('{I1}', 1, 'issue.created', {ACTOR}, '{}', false, {T});
insert into events (project_key, seq, type, actor, payload, notify, created_at) values ('{P}', 1, 'project.created', {ACTOR}, '{}', false, {T});
insert into events (artifact_id, seq, type, actor, payload, notify, created_at) values ('{PD}', 1, 'artifact.created', {ACTOR}, '{}', false, {T});

insert into session_projects (session_id, project_key) values ('{S}', '{P}');
insert into session_reached_projects (session_id, project_key) values ('{S}', '{P}');
insert into session_owners (session_id, login) values ('{S}', 'agent-owner@example.com');
insert into session_titles (session_id, title, titled_at) values ('{S}', 'The {W} session of {P}', {T});
insert into user_agent_state (login, session_id, cleared_before) values ('{OWNER}', '{S}', {T});
insert into user_agent_read (login, session_id, read_through) values ('{OWNER}', '{S}', {T});
insert into user_agent_reply_read (login, session_id, reply_id) values ('{OWNER}', '{S}', '{M1}');
insert into user_agent_pin (login, session_id, pinned_at) values ('{OWNER}', '{S}', {T});
insert into delivery_session_groups (id, name, created_by, updated_by) values ('{SG}', 'The {W} group of {P}', {ACTOR}, {ACTOR});
insert into delivery_session_group_members (session_id, group_id) values ('{S}', '{SG}');

insert into repo_projects (repo, project, created_by, is_default) values ('{R}', '{P}', {ACTOR}, true);
insert into repo_projects (repo, project, created_by, renamed_to) values ('acme/{p}-old', '{P}', {ACTOR}, '{R}');
insert into architecture_sources (project_key, repo, branch, installation_id, created_by) values ('{P}', '{R}', 'main', 1, {ACTOR});
insert into spec_sources (project_key, repo, branch, created_by) values ('{P}', '{R}', 'main', {ACTOR});
insert into architecture_snapshots (project_key, commit, files) values ('{P}', 'c0ffee', '{}');
insert into components (project_key, id, title, prose, snapshot_id, source_id) values
	('{P}', 'core', 'Core', 'The {W} core', (select id from architecture_snapshots where project_key = '{P}'), (select id from architecture_sources where project_key = '{P}')),
	('{P}', 'edge', 'Edge', 'The {W} edge', (select id from architecture_snapshots where project_key = '{P}'), (select id from architecture_sources where project_key = '{P}'));
update components set parent = 'core' where project_key = '{P}' and id = 'edge';
insert into component_depends (project_key, from_id, to_id) values ('{P}', 'edge', 'core');
insert into component_facts (project_key, id) values ('{P}', 'core');
insert into issue_components (issue_key, mode) values ('{I1}', 'explicit');
insert into issue_component_members (issue_key, project_key, component_id) values ('{I1}', '{P}', 'core');
insert into related_checks (project_key, source_kind, source_issue_key, actor_kind, actor_id, outcome, search, total_ms) values ('{P}', 'issue', '{I1}', 'user', '{OWNER}', 'none', 'keywords_only', 3);
insert into search_term_stats (project_key, lexeme, ndoc) values ('{P}', '{W}-generated', 3);
insert into search_term_totals (project_key, items, refreshed_at) values ('{P}', 3, {T}) on conflict do nothing;
insert into near_copy_checks (project_key, actor_kind, actor_id, outcome, force, title, spec_sha256, issue_key, refuse_score, nudge_score) values ('{P}', 'user', '{OWNER}', 'passed', false, 'A {W} issue', 'sha', '{I1}', 0.9, 0.7);
insert into spec_check_results (project_key, repository, check_id, commit_sha, procedure_digest, job, leg, check_run_id, run_id, attempt, verdict, attestation, session) values ('{P}', '{R}', 'v-check', '{SHA}', 'digest', 'job', 'leg', 1, 1, 1, 'pass', '{}', '{S}');
insert into project_role_holder_marks (project_key) values ('{P}');
insert into legion_settings (project, state_url, created_by) values ('{P}', 'https://legion.example/{p}', {ACTOR});
insert into legion_reads (project, ok, kind) values ('{P}', true, 'read');
insert into legion_observations (project, issue_key, field, value) values ('{P}', '{I1}', 'phase', '"implement"');
insert into legion_event_cursors (project, state_url) values ('{P}', 'https://legion.example/{p}');
insert into legion_event_parts (project, first_seq, last_seq, run, state_id, at, bytes, events) values ('{P}', 1, 1, 'run', 'state', {T}, 1, '[]');
insert into going_requests (id, author, project, words, ends_at) values ('{GR}', {ACTOR}, '{P}', '{W}', {T});
insert into going_events (request_id, sequence, name, data) values ('{GR}', 1, 'item', '{}');
insert into going_request_posts (request_id, comment_id) values ('{GR}', '{C1}');
insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search) values ('issue', '{I1}', '{I1}', '{P}', 1, 1, {T}, 'The {W} issue', 'row', to_tsvector('english', 'The {W} issue'));
insert into search_coverage_project_counts (project_key, kind, model, matched, dead, items) values ('{P}', 'generated', 'm', true, false, 1);

insert into issue_external_links (issue_key, url, kind) values ('{I1}', 'https://example.com/{p}', 'doc');
insert into handoffs (issue_key, phase, version, body, author) values ('{I1}', 'implement', 1, 'A {W} handoff', {ACTOR});
insert into design_gates (issue, step, artifact_id) values ('{I1}', 'spec', '{D}');
insert into issue_role_holders (issue_key, role, session) values ('{I1}', 'worker', '{S}');
insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor) values ('{CR}', '{I1}', '{I1}', '{D}', 'b1', 1, 'sha', '', '{SHA}', 'pass', {ACTOR});
insert into check_result_retractions (result_id, reason, actor) values ('{CR}', 'withdrawn', {ACTOR});
insert into write_suggestions (source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id) values ('issue', '{I1}', 'user', '{OWNER}', 'related', 1, 'issue', '{I2}');
insert into write_suggestions (source_kind, source_artifact_id, source_ask_id, actor_kind, actor_id, role, rank, suggested_kind, suggested_id) values ('ask', '{PD}', '{A2}', 'user', '{OWNER}', 'related', 2, 'issue', '{I2}');
insert into embedding_issue_sources (key, source) values ('{I1}', 'title');
insert into user_issue_state (login, issue_key) values ('{OWNER}', '{I1}');
insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ('{R}', 1, 'h1', 'open', '{I1}'), ('{R}', 2, 'h2', 'open', null);
insert into issue_links (issue_key, kind, target_key) values ('{I2}', 'blocked_by', '{I1}');

insert into doc_updates (artifact_id, version, update) values ('{D}', 1, '\x00'::bytea);
insert into doc_snapshots (artifact_id, name, version, state) values ('{D}', 'base', 1, '\x00'::bytea);
insert into doc_checkpoints (artifact_id, ceiling, state) values ('{PD}', 1, null);
insert into artifact_reviews (artifact_id, version, state, actor) values ('{D}', 1, 'approved', {ACTOR});
insert into doc_pending_authors (artifact_id, actor_kind, actor_id, actor, written_through) values ('{D}', 'user', '{OWNER}', {ACTOR}, 1);
insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at) values ('{D}', 'b1', 'block:{D}#b1', 'paragraph', 'sha', 'The {W} spec', 1, {T});
insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version) values ('{D}', 'b1', 'block:{D}#b1', 'issue', '{I2}', 1);
insert into document_block_texts (artifact_id, block_id, version, text) values ('{D}', 'b1', 1, 'The {W} spec');
insert into document_indexed_versions (artifact_id, version) values ('{D}', 1);
insert into document_edit_notices (artifact_id, from_version, to_version) values ('{PD}', 1, 1);
insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by) values ('{D}', 'b1', 'sha', 1, '{OWNER}');
insert into doc_ask_block_authors (artifact_id, block_id, actor) values ('{D}', 'b1', {ACTOR});
insert into doc_conditional_edit_queue (artifact_id, process_id, queued) values ('{PD}', '{CQ}', 1);
insert into doc_closed_edit_sources (artifact_id, last_actor) values ('{PD}', {ACTOR});
insert into doc_retired_clients (artifact_id, client) values ('{D}', 7);
insert into user_document_reads (login, artifact_id, version) values ('{OWNER}', '{D}', 1);

insert into comment_mentions (comment_id, target, delivery) values ('{C1}', 'session:{S}', 'btw');
insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ('{C1}', 'session:{S}', 1, 'btw', 'sent');
insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at) values ('{C1}', 'b1', 'comment/{C1}#b1', 0, 'paragraph', 'sha', 'A {W} remark', 1, {T});
insert into comment_block_texts (comment_id, block_id, revision, text) values ('{C1}', 'b1', 1, 'A {W} remark');
insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id) values ('{C1}', 'b1', 'comment/{C1}#b1', 'issue', '{I2}');
insert into comment_fallback_copies (comment_id, destination, event_id, session_id) values ('{C1}', 'session', (select id from events where issue_key = '{I1}' and seq = 1), '{S}');
insert into comment_thread_follows (comment_id, session_id, follows) values ('{C1}', '{S}', true);
insert into ask_followers (ask_id, session_id) values ('{A1}', '{S}');
insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at) values ('{A1}', 'b1', 'ask/{A1}#b1', 0, 'question', 'sha', 'Is the {W} lit', 1, {T});
insert into ask_block_texts (ask_id, block_id, revision, text) values ('{A1}', 'b1', 1, 'Is the {W} lit');
insert into ask_block_refs (ask_id, block_id, from_node, to_kind, to_id) values ('{A1}', 'b1', 'ask/{A1}#b1', 'issue', '{I2}');
insert into user_ask_snooze (login, ask_id, snoozed_until) values ('{OWNER}', '{A2}', {T});
insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ('{M1}', 1, 'btw', '{S}', 'sent');
insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at) values ('{M1}', 'b1', 'message/{M1}#b1', 0, 'paragraph', 'sha', 'A {W} message', {T}, {T});
insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id) values ('{M1}', 'b1', 'message/{M1}#b1', 'issue', '{I2}');
insert into user_agent_thread_dismissed (login, message_id, dismissed_at) values ('{OWNER}', '{M1}', {T});
insert into post_body_history (comment_id, body, edited_by) values ('{C1}', 'An earlier {W} remark', {ACTOR});
insert into post_body_history (message_id, body, edited_by) values ('{M1}', 'An earlier {W} message', {ACTOR});
insert into project_access_changes (event_id) values ((select id from events where project_key = '{P}' and seq = 1));
insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at) values ((select id from events where issue_key = '{I1}' and seq = 1), 'legion-{p}-worker', 1, 1, 'dedupe-{P}', {T}, {T});
insert into outbox_role_undelivered_notes (event_id, role, issue_key, event_type, keeps, reason, window_opened_at) values ((select id from events where issue_key = '{I1}' and seq = 1), 'legion-{p}-worker', '{I1}', 'issue.created', 1, 'expired', {T});

insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key) values
	('issue', '{I1}', 'issue', 'public', 'live', {T}, {ACTOR}, 1, '{P}'),
	('issue', '{I2}', 'issue', 'public', 'live', {T}, {ACTOR}, 1, '{P}'),
	('artifact', '{DREF}', 'artifact', 'public', 'live', {T}, {ACTOR}, 1, '{P}'),
	('comment', '{C1}', 'comment', 'public', 'live', {T}, {ACTOR}, 1, '{P}'),
	('ask', '{A1}', 'ask', 'public', 'live', {T}, {ACTOR}, 1, '{P}'),
	('message', '{M1}', 'message', 'public', 'live', {T}, {ACTOR}, 1, '{P}'),
	('block', 'block:{D}#b1', 'block', 'public', 'live', {T}, {ACTOR}, 1, '{P}');
insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event) values
	('comment_block', 'comment/{C1}#b1', 'comment_block', 'public', 'live', {T}, {ACTOR}, 1),
	('component', '{P}/core', 'component', 'public', 'live', {T}, {ACTOR}, 1),
	('session', '{S}', 'session', 'public', 'live', {T}, {ACTOR}, 1);
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
	('comment', '{C1}', 'part_of', 'issue', '{I1}', {T}, {ACTOR}, 1),
	('issue', '{I1}', 'mentions', 'artifact', '{DREF}', {T}, {ACTOR}, 1),
	('block', 'block:{D}#b1', 'mentions', 'issue', '{I2}', {T}, {ACTOR}, 1),
	('comment_block', 'comment/{C1}#b1', 'part_of', 'comment', '{C1}', {T}, {ACTOR}, 1),
	('issue', '{I2}', 'affects', 'component', '{P}/core', {T}, {ACTOR}, 1),
	('ask', '{A1}', 'followed_by', 'session', '{S}', {T}, {ACTOR}, 1),
	('issue', '{I1}', 'title', 'value', '{W}', {T}, {ACTOR}, 1);
insert into refs (from_kind, from_id, to_kind, to_id) values
	('comment', '{C1}', 'issue', '{I2}'),
	('artifact', '{D}', 'artifact', '{PDREF}'),
	('ask', '{A1}', 'comment', '{C1}'),
	('message', '{M1}', 'block', 'block:{D}#b1'),
	('comment', '{C3}', 'component', '{P}/core'),
	('comment', '{C2}', 'comment_block', 'comment/{C1}#b1'),
	('ask', '{A2}', 'ask_block', 'ask/{A1}#b1'),
	('artifact', '{PD}', 'message_block', 'message/{M1}#b1');
insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event) values
	('step', 'step-{P}-1', 'step', 'public', 'live', '{"issue":"{I1}"}', {T}, {ACTOR}, 1),
	('step', 'step-{P}-2', 'step', 'public', 'live', '{}', {T}, {ACTOR}, 1);
insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
	('step', 'step-{P}-1', 'next', 'step', 'step-{P}-2', {T}, {ACTOR}, 1),
	('step', 'step-{P}-2', 'part_of', 'issue', '{I1}', {T}, {ACTOR}, 1);
insert into embeddings (kind, id, text_snapshot, content_hash, embedding) values
	('comment', '{C1}', 'A {W} remark', 'h-{C1}', array_fill(0.5::real, array[1536])::vector),
	('document_block', '{D}#b1', 'The {W} spec', 'h-{D}', array_fill(0.25::real, array[1536])::vector);
insert into embedding_window_states (kind, owner_key, block_state) values ('document_block', '{D}', 'ok'), ('comment_block', 'comment/{C1}', 'ok');

insert into delivery_pull_requests (repo, number, title, url, author, issue_key) values
	('{R}', 1, 'A {W} change', 'https://github.example/{R}/pull/1', 'octo', '{I1}'),
	('{R}', 2, 'A second {W} change', 'https://github.example/{R}/pull/2', 'octo', null);
insert into delivery_runs (repo, run_id, kind, head_sha, head_commit_at, started_at, url) values ('{R}', {RUN}, 'pr_checks', 'h1', {T}, {T}, 'https://github.example/{R}/actions/runs/{RUN}');
insert into delivery_run_jobs (repo, run_id, name) values ('{R}', {RUN}, 'test');
insert into delivery_run_warnings (repo, run_id, job_names, apply_step) values ('{R}', {RUN}, '{test}', 'apply');
insert into branch_commits (repo, branch, sha, on_branch) values ('{R}', 'main', 'h1', true);
insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values ('{R}', 'h1', 'm1', true, {T});
insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by) values ('{R}', 'dispatch', '{SHA}', {T}, 'route', {ACTOR});
insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ('{R}', 'h1', 'gh-readonly-queue/main/pr-1', 'b1');
insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ('{R}', 'main', 'b1', '{}', {T});
insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at) values ('{R}', 1, 'octo', {RUN}, 'APPROVED', 'h1', {T});
insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks) values ('{R}', 1, 'h1', '{}', '{}');
insert into pull_request_window_facts (repo, number, head_sha) values ('{R}', 1, 'h1');
insert into commit_pull_reads (repo, sha, not_before) values ('{R}', 'h1', {T});
insert into pull_request_texts (repo, number, head_sha, head_ref, head_repo, base_ref, title, body) values ('{R}', 1, 'h1', 'topic', '{R}', 'main', 'A {W} change', 'Its body.');
insert into pull_request_reads_owed (repo, number, reason) values ('{R}', 2, 'failure');
insert into pull_request_attribution_moves (repo, number, from_key, to_key, source) values ('{R}', 1, '{I1}', '{I2}', 'title'), ('{R}', 2, null, null, 'title');
insert into delivery_changes (kind, repo) values ('run', '{R}');
`
	objects := map[string]string{}
	for _, object := range []string{
		"issue {I1}", "issue {I2}", "artifact {DREF}", "artifact {PDREF}", "artifact {D}", "artifact {PD}",
		"ask {A1}", "ask {A2}", "ask {A3}", "comment {C1}", "comment {C2}", "comment {C3}", "message {M1}",
		"session {S}", "component {P}/core", "component {P}/edge", "block block:{D}#b1",
		"comment_block comment/{C1}#b1", "ask_block ask/{A1}#b1", "message_block message/{M1}#b1",
	} {
		objects[ids.replace(object)] = project.key
	}
	return rsRows{sql: ids.replace(sql), objects: objects}
}

// rsUnownedRows is the rows of no project: a priority, an event that names no owner, a
// broadcast no copy follows, the listener's answer, a delivery change of no repository and the
// search coverage count of items of no project.
func rsUnownedRows() rsRows {
	return rsRows{sql: strings.NewReplacer("{T}", rsTime, "{W}", rsWord).Replace(`
insert into priority_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event) values ('priority', '{W}-priority', 'priority', 'public', 'live', {T}, '{"kind":"user","id":"broadcaster@example.com"}', 1);
insert into events (seq, type, actor, payload, notify, created_at) values (1, 'priority.updated', '{"kind":"user","id":"broadcaster@example.com"}', '{}', false, {T});
insert into broadcasts (id, author, body, delivery) values ('ffffffff-0000-4000-8000-000000000001', '{"kind":"user","id":"broadcaster@example.com"}', 'A {W} broadcast', 'btw');
insert into route_roster (id, answered, sessions, sent_at, expires_at) values (true, true, '[]', {T}, {T});
insert into delivery_changes (kind, repo) values ('settings', null);
insert into search_coverage_project_counts (project_key, kind, model, matched, dead, items) values ('', 'generated', 'm', true, false, 1);
`)}
}

// rsPriorityRows is the rows that join the priority of no project to the world's project index:
// a tuple from the priority to the project's first issue.
func rsPriorityRows(world *rsWorld, index int) rsRows {
	ids := rsIDsOf(world, index)
	return rsRows{sql: ids.replace(`
insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values ('priority', '{W}-priority', 'advanced_by', 'issue', '{I1}', {T}, {ACTOR}, 1);
`)}
}

// rsPairRows is the rows that join the world's project index to its project other: a blocked_by
// link between their first issues, a reference from the first project's comment to the other's
// issue, a graph tuple between their issues, and a pull request's attribution moved from one's
// issue to the other's.
func rsPairRows(world *rsWorld, index, other int) rsRows {
	ids, them := rsIDsOf(world, index), rsIDsOf(world, other)
	return rsRows{sql: strings.NewReplacer("{Q1}", them.issue1, "{N}", fmt.Sprint(10+other)).Replace(ids.replace(`
insert into issue_links (issue_key, kind, target_key) values ('{I1}', 'blocked_by', '{Q1}');
insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', '{C1}', 'issue', '{Q1}');
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values ('issue', '{I1}', 'mentions', 'issue', '{Q1}', {T}, {ACTOR}, 1);
insert into pull_request_attribution_moves (repo, number, from_key, to_key, source) values ('{R}', {N}, '{I1}', '{Q1}', 'title');
`))}
}

// rsCheckOfAnotherProject is a check result of the world's project index whose check is the first
// issue of its project other: a row of the project whose issue it names (issue_key), whose check
// names another project's issue and document.
func rsCheckOfAnotherProject(world *rsWorld, index, other int) rsRows {
	ids, them := rsIDsOf(world, index), rsIDsOf(world, other)
	id := fmt.Sprintf("%08x-0000-4000-8001-%012x", index+1, other+1)
	return rsRows{sql: strings.NewReplacer("{Q1}", them.issue1, "{QD}", them.doc, "{ID}", id).Replace(ids.replace(`
insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor) values ('{ID}', '{I1}', '{Q1}', '{QD}', 'b1', 1, 'sha', '', '{SHA}', 'pass', {ACTOR});
`))}
}

// quote is s as a SQL string literal.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
