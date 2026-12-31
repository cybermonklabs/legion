package main

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type ownedColumn struct {
	Name, DataType, UDTName string
	Nullable, HasDefault    bool
	Generated               bool
	Shape                   *copyJSONShape
	Element                 string
}

type schemaFK struct {
	Table, Ref string
	Cols, Refs []string
}

var unenforcedKeys = []schemaFK{
	{Table: "workflow_merge_inclusions", Ref: "workflow_run_reports", Cols: []string{"accepted_report"}, Refs: []string{"id"}},
}

type ownedSchema struct {
	tables     []string
	cols       map[string][]ownedColumn
	fks        map[string][]schemaFK
	ids        *copyIDSchema
	owner      map[string]string
	issueOwner map[string]bool
	parent     map[string]schemaFK
	checks     map[string]map[string][]string
	literals   map[string]map[string][]string
	meta       map[string]*copyTableMeta
	controls   map[string][]ownedControlRow
	plans      map[string]*ownedControlPlan
	logf       func(string, ...any)
}

var checkLiteralRE = regexp.MustCompile(`'((?:[^']|'')*)'::`)

func readOwnedSchema(t *testing.T, ctx context.Context, database *store.Store) *ownedSchema {
	t.Helper()
	ids, err := readCopyIDSchema(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read the copy's schema of private rows: %v", err)
	}
	meta, err := loadCopyTableMeta(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read primary keys for private control rows: %v", err)
	}
	s := &ownedSchema{
		cols:       map[string][]ownedColumn{},
		fks:        map[string][]schemaFK{},
		ids:        ids,
		owner:      map[string]string{},
		issueOwner: map[string]bool{},
		parent:     map[string]schemaFK{},
		checks:     map[string]map[string][]string{},
		literals:   map[string]map[string][]string{},
		meta:       meta,
		controls:   map[string][]ownedControlRow{},
		plans:      map[string]*ownedControlPlan{},
		logf:       t.Logf,
	}
	rows, err := database.Pool.Query(ctx, `
		select c.table_name, c.column_name, c.data_type, c.udt_name, c.is_nullable = 'YES',
			c.column_default is not null or c.is_identity = 'YES',
			c.is_generated = 'ALWAYS' or coalesce(c.identity_generation = 'ALWAYS', false)
		from information_schema.columns c
		join information_schema.tables t on t.table_schema = c.table_schema and t.table_name = c.table_name
		where c.table_schema = 'public' and t.table_type = 'BASE TABLE'
		order by c.table_name, c.ordinal_position`)
	if err != nil {
		t.Fatalf("list public columns: %v", err)
	}
	for rows.Next() {
		var table string
		var c ownedColumn
		if err := rows.Scan(&table, &c.Name, &c.DataType, &c.UDTName, &c.Nullable, &c.HasDefault, &c.Generated); err != nil {
			t.Fatalf("scan column: %v", err)
		}
		if slices.Contains(copyEmptyOf(table), c.Name) {
			continue
		}
		if _, ok := s.cols[table]; !ok {
			s.tables = append(s.tables, table)
		}
		c.Shape, c.Element = copyJSONShapes[table][c.Name], copyPlantElements[table+"."+c.Name]
		s.cols[table] = append(s.cols[table], c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("list public columns: %v", err)
	}

	rows, err = database.Pool.Query(ctx, `
		select c.conrelid::regclass::text, c.confrelid::regclass::text,
			array_agg(a.attname::text order by k.ord), array_agg(af.attname::text order by k.ord)
		from pg_constraint c
		cross join lateral unnest(c.conkey, c.confkey) with ordinality as k(col, fcol, ord)
		join pg_attribute a on a.attrelid = c.conrelid and a.attnum = k.col
		join pg_attribute af on af.attrelid = c.confrelid and af.attnum = k.fcol
		where c.contype = 'f' and c.connamespace = 'public'::regnamespace
		group by c.oid, c.conrelid, c.confrelid
		order by 1, 2, 3`)
	if err != nil {
		t.Fatalf("list foreign keys: %v", err)
	}
	for rows.Next() {
		var f schemaFK
		if err := rows.Scan(&f.Table, &f.Ref, &f.Cols, &f.Refs); err != nil {
			t.Fatalf("scan foreign key: %v", err)
		}
		s.fks[f.Table] = append(s.fks[f.Table], f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("list foreign keys: %v", err)
	}
	for _, f := range unenforcedKeys {
		s.fks[f.Table] = append(s.fks[f.Table], f)
	}

	rows, err = database.Pool.Query(ctx, `
		select c.conrelid::regclass::text, a.attname::text, pg_get_constraintdef(c.oid)
		from pg_constraint c
		join pg_attribute a on a.attrelid = c.conrelid and a.attnum = c.conkey[1]
		where c.contype = 'c' and c.connamespace = 'public'::regnamespace and cardinality(c.conkey) = 1
		order by 1, 2, 3`)
	if err != nil {
		t.Fatalf("list checks: %v", err)
	}
	for rows.Next() {
		var table, col, def string
		if err := rows.Scan(&table, &col, &def); err != nil {
			t.Fatalf("scan check: %v", err)
		}
		if s.checks[table] == nil {
			s.checks[table] = map[string][]string{}
			s.literals[table] = map[string][]string{}
		}
		s.checks[table][col] = append(s.checks[table][col], strings.TrimSuffix(strings.TrimPrefix(def, "CHECK "), " NOT VALID"))
		for _, m := range checkLiteralRE.FindAllStringSubmatch(def, -1) {
			s.literals[table][col] = append(s.literals[table][col], strings.ReplaceAll(m[1], "''", "'"))
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("list checks: %v", err)
	}

	for _, table := range s.tables {
		switch {
		case len(ids.projectCols[table]) > 0:
			s.owner[table] = ids.projectCols[table][0]
		case len(ids.issueCols[table]) > 0:
			s.owner[table], s.issueOwner[table] = ids.issueCols[table][0], true
		case !s.nodeOrTuples(table):
			for _, f := range s.fks[table] {
				if f.Ref != table && s.owned(f.Ref) {
					s.parent[table] = f
					break
				}
			}
		}
	}
	return s
}

func (s *ownedSchema) nodeOrTuples(table string) bool {
	return s.ids.nodes[table] != "" || copyRules[table].ValueTuplesOf != ""
}

func (s *ownedSchema) column(table, name string) *ownedColumn {
	for i := range s.cols[table] {
		if s.cols[table][i].Name == name {
			return &s.cols[table][i]
		}
	}
	return nil
}

func (s *ownedSchema) owned(table string) bool {
	return s.ids.holdsPrivateRows(table, nil)
}

func (s *ownedSchema) privateWhere(table, alias string, _ int) string {
	where := s.ids.private(table, alias, 0, nil)
	if where == "false" {
		where += " and ($1::text[] is null or true)"
	}
	return where
}

func (s *ownedSchema) keptOwnedTables() []string {
	kept := map[string]bool{}
	var left []string
	for _, table := range s.tables {
		rule, ok := copyRules[table]
		if ok && s.owned(table) && (rule.Table == copyRuleReplicate || rule.Table == copyRuleGlobal) {
			kept[table] = true
			left = append(left, table)
		}
	}
	var out []string
	placed := map[string]bool{}
	for len(left) > 0 {
		next := -1
		for i, table := range left {
			ready := true
			for _, f := range s.fks[table] {
				if f.Ref != table && kept[f.Ref] && !placed[f.Ref] {
					ready = false
					break
				}
			}
			if ready {
				next = i
				break
			}
		}
		if next < 0 {
			next = 0
		}
		placed[left[next]] = true
		out = append(out, left[next])
		left = slices.Delete(left, next, next+1)
	}
	return out
}

func holdsNoProjectText(rule copyTableRule) map[string]bool {
	out := map[string]bool{}
	for _, list := range [][]string{rule.MetaTextCols, rule.KeyCols, rule.IDCols, rule.ActorCols, rule.TopicCols, rule.TargetCols, rule.UUIDCols, rule.RepoCols, {rule.ProjectKeyCol, rule.IssueKeyCol}} {
		for _, c := range list {
			if c != "" {
				out[c] = true
			}
		}
	}
	return out
}

func censusOfPrivateText(t *testing.T, s *ownedSchema) {
	t.Helper()
	for _, table := range s.keptOwnedTables() {
		rule := copyRules[table]
		plain := holdsNoProjectText(rule)
		for _, c := range s.cols[table] {
			if _, kept := rule.KeptCols[c.Name]; kept || !isTextBearingType(c.DataType, c.UDTName) || plain[c.Name] || slices.Contains(rule.TextCols, c.Name) {
				continue
			}
			t.Errorf("%s holds a project's rows, and its column %s (%s) can hold a private project's text: name it in the copy rule's TextCols, so the copy replaces it, or KeptCols, so the copy keeps only a value of its fixed set, or as holding no project prose (MetaTextCols, KeyCols, IDCols, ActorCols, TopicCols, TargetCols, UUIDCols, RepoCols, ProjectKeyCol, IssueKeyCol)", table, c.Name, c.UDTName)
		}
		if len(rule.TextCols) > 0 {
			if _, err := scrubWhereClause(rule); err != nil {
				t.Errorf("%s: the copy replaces its TextCols, but %v", table, err)
			}
			if len(rule.PKCols) == 0 {
				t.Errorf("%s: the copy replaces its TextCols, but its rule names no PKCols", table)
			}
		}
	}
}

type plantedColumn struct {
	table, column string
	held, reason  string
}

func copyPlantedKeyRE(keys []string) string {
	return `(^|[^A-Za-z0-9])(` + strings.Join(keys, "|") + `)($|[^A-Za-z0-9])`
}

// copyPlantElements gives, for a JSON column whose check takes nothing but a list, the element that a
// server writes in it, with the planted text in each of its strings.
var copyPlantElements = map[string]string{
	"asks.options": "jsonb_build_object('label', %[1]s, 'description', %[1]s)",
}

type copyPlantTie struct {
	reads []string
	form  func(value func(col string) string) string
}

var copyPlantTies = map[string]map[string]copyPlantTie{
	"artifact_versions": {"authors": {reads: []string{"summary"}, form: func(value func(string) string) string {
		return "jsonb_build_array(jsonb_build_object('kind', 'user', 'id', " + value("summary") + "))"
	}}},
	"ask_blocks": {"node_id": {reads: []string{"ask_id", "block_id"}, form: func(value func(string) string) string {
		return "'ask/' || " + value("ask_id") + "::text || '#' || " + value("block_id")
	}}},
}

var copyPlantPartners = map[string]map[string]copyPlantTie{
	"artifact_version_forms": {
		"text_form": {reads: []string{"delta", "text_sha256"}, form: func(func(string) string) string { return "2" }},
		"delta_base": {reads: []string{"delta", "text_sha256"}, form: func(value func(string) string) string {
			return "coalesce(" + value("delta_base") + ", 1)"
		}},
		"text_length": {reads: []string{"delta", "text_sha256"}, form: func(value func(string) string) string {
			return "coalesce(" + value("text_length") + ", 0)"
		}},
		"delta": {reads: []string{"text_sha256"}, form: func(value func(string) string) string {
			return "coalesce(" + value("delta") + ", '[]'::jsonb)"
		}},
		"text_sha256": {reads: []string{"delta"}, form: func(value func(string) string) string {
			return "coalesce(" + value("text_sha256") + ", sha256(''::bytea))"
		}},
	},
	"file_text": {
		"state": {reads: []string{"text"}, form: func(func(string) string) string { return "'text'" }},
	},
	"search_records": {
		"result_kinds": {reads: []string{"result_ids"}, form: func(value func(string) string) string {
			length := "cardinality(" + value("result_ids") + ")"
			return "(" + value("result_kinds") + " || array_fill('issue'::text, array[" + length + "]))[1:" + length + "]"
		}},
		"result_ids": {reads: []string{"result_kinds"}, form: func(value func(string) string) string {
			length := "cardinality(" + value("result_kinds") + ")"
			return "(" + value("result_ids") + " || array_fill(''::text, array[" + length + "]))[1:" + length + "]"
		}},
		"text_version": {reads: []string{"embedder"}, form: func(value func(string) string) string {
			return "case when " + value("embedder") + " is null then null else coalesce(" + value("text_version") + ", 1) end"
		}},
	},
	"workflow_run_reports": {
		"state": {reads: []string{"reason"}, form: func(value func(string) string) string {
			return "case when " + value("reason") + " = '' then 'accepted' else 'returned' end"
		}},
		"rating": {reads: []string{"rating_reason"}, form: func(value func(string) string) string {
			return "case when " + value("rating_reason") + " is null then null else 3 end"
		}},
	},
}

func tiedSets(table, col, value string) string {
	var sets string
	for _, ties := range []map[string]copyPlantTie{copyPlantTies[table], copyPlantPartners[table]} {
		for _, name := range slices.Sorted(maps.Keys(ties)) {
			tie := ties[name]
			if !slices.Contains(tie.reads, col) {
				continue
			}
			sets += ", " + quoteIdent(name) + " = " + tie.form(func(read string) string {
				if read == col {
					return value
				}
				return "t." + quoteIdent(read)
			})
		}
	}
	return sets
}

func columnText(c ownedColumn) string {
	if strings.EqualFold(c.UDTName, "bytea") {
		return "encode(t." + quoteIdent(c.Name) + ", 'escape')"
	}
	return "t." + quoteIdent(c.Name) + "::text"
}

func triggerPlantedColumn(table string, c ownedColumn, keys []string, marker string) (plantedColumn, bool) {
	p := plantedColumn{table: table, column: c.Name}
	switch {
	case table == "artifact_reviews" && c.Name == "content_sha256":
		p.reason = "artifact_review_content_sha256_insert/update derive the approved markdown's SHA-256; artifact_reviews_content_sha256_hex permits only 64 hexadecimal digits"
	case table == "artifact_reviews" && c.Name == "content_sha256_source":
		p.reason = "artifact_review_content_sha256_insert/update and artifact_reviews_content_sha256_source_check permit only insert, backfill, or null"
	case table == "pull_request_texts" && c.Name == "reading":
		p.reason = "pull_request_texts_keys computes attribution_reading(), an MD5 fingerprint of the function definitions and PostgreSQL version"
	case table == "pull_request_texts" && slices.Contains([]string{"title_keys", "branch_keys", "commit_keys", "body_trailer_keys", "commit_trailer_keys"}, c.Name):
		p.held = fmt.Sprintf("%s ~ %s", columnText(c), sqlLiteral(copyPlantedKeyRE(keys)))
		p.reason = "pull_request_texts_keys derives it from planted title, body, head_ref, and commit_messages"
	case table == "pull_request_texts" && c.Name == "cited_issues":
		p.held = tokenHeld(c, marker)
		p.reason = "pull_request_texts_keys derives the planted repository's issue URL from body"
	case table == "artifacts" && c.Name == "ref_key":
		p.held = tokenHeld(c, marker)
		p.reason = "artifacts_ref_key derives it from the planted slug and issue_key, project_key, or session_id"
	case c.Name == "search" && slices.Contains([]string{"artifact_versions", "asks", "comments", "issues", "messages"}, table):
		p.held = tokenHeld(c, marker)
		p.reason = "the before-row search trigger derives lexemes from the planted markdown, question, options, answer, body, title, or issue key"
	case table == "issues" && c.Name == "title_lexemes":
		p.held = tokenHeld(c, marker)
		p.reason = "issues_search derives title_lexemes from the planted title"
	case table == "issue_folds" && c.Name == "key_folded":
		p.held = fmt.Sprintf("%s ~* %s", columnText(c), sqlLiteral(copyPlantedKeyRE(keys)))
		p.reason = "issue_folds_write derives it from the private issue's key"
	default:
		return p, false
	}
	return p, true
}

func (s *ownedSchema) observePlanting(table, column, operation, statement string) func() {
	start := time.Now()
	sum := sha256.Sum256([]byte(statement))
	s.logf("planting query start table=%s column=%s operation=%s bytes=%d sha256=%x", table, column, operation, len(statement), sum)
	return func() {
		s.logf("planting query end table=%s column=%s operation=%s elapsed=%s", table, column, operation, time.Since(start))
	}
}

func plantPrivateNativeRows(t *testing.T, ctx context.Context, database *store.Store, s *ownedSchema, private []string, issueKey, marker string) {
	t.Helper()
	var project, request, artifact, comment, message string
	query := `select i.project_key, r.id::text, a.id::text, c.id::text, m.id::text
		from issues i
		cross join lateral (select id from going_requests where project = i.project_key order by id limit 1) r
		cross join lateral (select id from artifacts where issue_key = i.key and is_primary order by id limit 1) a
		cross join lateral (select id from comments where issue_key = i.key order by created_at, id limit 1) c
		cross join lateral (select id from messages where issue_key = i.key order by created_at, id limit 1) m
		where i.key = $1`
	done := s.observePlanting("issues", "", "native-parents", query)
	err := database.Pool.QueryRow(ctx, query, issueKey).Scan(&project, &request, &artifact, &comment, &message)
	done()
	if err != nil {
		t.Fatalf("find the native fixture's private parents: %v", err)
	}
	for _, row := range []struct {
		table, statement string
		args             []any
	}{
		{"going_events", `insert into going_events as t (request_id, sequence, name, data)
			select $1::uuid, coalesce(max(sequence), 0) + 1, $2, jsonb_build_object('text', $2::text)
			from going_events where request_id = $1::uuid`, []any{request, markerCandidates(marker, "name")[0]}},
		{"doc_ask_block_authors", `insert into doc_ask_block_authors as t (artifact_id, block_id, actor)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb)`, []any{artifact, "b-native-" + marker}},
		{"session_projects", `insert into session_projects as t (session_id, project_key)
			values ($1, $2)`, []any{"native-project-" + marker, project}},
		{"session_reached_projects", `insert into session_reached_projects as t (session_id, project_key)
			values ($1, $2)`, []any{"native-reached-" + marker, project}},
		{"item_person_mentions", `insert into item_person_mentions as t (comment_id, login, writer)
			values ($1::uuid, 'alice', '{"kind":"user","id":"alice"}'::jsonb)`, []any{comment}},
		{"message_deliveries", `insert into message_deliveries as t
			(message_id, attempt, delivery, session_id, state, claimed_at, requested_by, envelope_id, error)
			select $1::uuid, coalesce(max(attempt), 0) + 1, 'steer', $2, 'pending', now(),
				'{"kind":"user","id":"alice"}'::jsonb, $2, $2
			from message_deliveries where message_id = $1::uuid`, []any{message, markerCandidates(marker, "session_id")[0]}},
		{"broadcasts", `with hidden_copy as (
				insert into messages (author, body, target, broadcast_id)
				values ('{"kind":"user","id":"alice"}'::jsonb, $1, 'session:' || $2::text, gen_random_uuid())
				returning id, author, body, target, broadcast_id
			), hidden_node as (
				insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties)
				select 'message', id::text, 'message', 'project', 'live', now(), author, 0, array['person:alice', target] from hidden_copy
			)
			insert into broadcasts as t (id, author, body, delivery)
			select broadcast_id, author, body, 'steer' from hidden_copy`, []any{markerCandidates(marker, "body")[0], markerCandidates(marker, "session_id")[0]}},
	} {
		if err := insertPrivateNativeRow(ctx, database, s, row.table, row.statement, row.args, private); err != nil {
			t.Errorf("plant a complete native row of %s: %v", row.table, err)
		}
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the native resolved-issue fixture: %v", err)
	}
	defer tx.Rollback(ctx)
	var parent, child string
	statement := `insert into issues (key, project_key, number, title, status, priority, created_by, rank)
		select $1::text || '-' || n::text, $1, n, $2, 'todo', 2, '{"kind":"user","id":"alice"}'::jsonb, 'a'
		from (select coalesce(max(number), 0) + 1 as n from issues where project_key = $1) next
		returning key`
	done = s.observePlanting("issues", "priority", "native-parent", statement)
	err = tx.QueryRow(ctx, statement, private[len(private)-1], markerCandidates(marker, "title")[0]).Scan(&parent)
	done()
	if err != nil {
		t.Fatalf("insert the private priority-bearing parent: %v", err)
	}
	statement = `insert into issues (key, project_key, number, title, status, priority, parent_key, created_by, rank)
		select $1::text || '-' || n::text, $1, n, $2, 'todo', null, $3, '{"kind":"user","id":"alice"}'::jsonb, 'b'
		from (select coalesce(max(number), 0) + 1 as n from issues where project_key = $1) next
		returning key`
	done = s.observePlanting("issues", "parent_key", "native-child", statement)
	err = tx.QueryRow(ctx, statement, private[len(private)-1], markerCandidates(marker, "title")[0], parent).Scan(&child)
	done()
	if err != nil {
		t.Fatalf("insert the private child inheriting priority: %v", err)
	}
	if _, err := tx.Exec(ctx, `insert into issue_components (issue_key, mode, reason) values ($1, 'none', $2)`, parent, markerCandidates(marker, "reason")[0]); err != nil {
		t.Fatalf("insert the private parent's component source: %v", err)
	}
	done = s.observePlanting("issue_resolved", "", "native-deferred-constraints", "set constraints all immediate")
	_, err = tx.Exec(ctx, "set constraints all immediate")
	done()
	if err != nil {
		t.Fatalf("derive the native resolved rows: %v", err)
	}
	var held bool
	query = fmt.Sprintf(`select exists (select 1 from issue_resolved t
		where t.issue_key = $2 and t.priority = 2 and t.priority_source = $3 and t.component_owner = $3 and %s)`, s.privateWhere("issue_resolved", "t", 0))
	done = s.observePlanting("issue_resolved", "", "native-derived-row", query)
	err = tx.QueryRow(ctx, query, private, child, parent).Scan(&held)
	done()
	if err != nil || !held {
		t.Fatalf("verify the native child projection %s from %s: held=%v: %v", child, parent, held, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the native resolved-issue fixture: %v", err)
	}
	t.Logf("native issue_resolved sources parent=%s child=%s priority=2 component_owner=%s", parent, child, parent)
}

func insertPrivateNativeRow(ctx context.Context, database *store.Store, s *ownedSchema, table, statement string, args []any, private []string) error {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	meta := s.meta[table]
	identityExpr := ownedControlIdentity(meta)
	physical := meta == nil || len(meta.PK) == 0
	if physical {
		identityExpr = "jsonb_build_object('tableoid', t.tableoid::text, 'ctid', t.ctid::text)"
	}
	statement += " returning " + identityExpr + "::text"
	var identity string
	done := s.observePlanting(table, "", "native-insert", statement)
	err = tx.QueryRow(ctx, statement, args...).Scan(&identity)
	done()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "set constraints all immediate"); err != nil {
		return err
	}
	var held bool
	query := fmt.Sprintf("select coalesce((%s), false) from %s t where %s = $2::jsonb", s.privateWhere(table, "t", 0), quoteIdent(table), identityExpr)
	done = s.observePlanting(table, "", "native-returned-row", query)
	err = tx.QueryRow(ctx, query, private, identity).Scan(&held)
	done()
	if err != nil || !held {
		return fmt.Errorf("verify returned native row: selected-private=%v: %v", held, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if !physical {
		s.controls[table] = append(s.controls[table], ownedControlRow{identity: identity})
	}
	s.logf("native private row committed table=%s physical_identity_discarded=%v", table, physical)
	return nil
}

func plantTriggerSources(t *testing.T, ctx context.Context, database *store.Store, s *ownedSchema, private []string, issueKey, marker, repo string) {
	t.Helper()
	where := s.privateWhere("pull_request_texts", "t", 0)
	statement := `update pull_request_texts t set
		title = title || ' ' || $2 || ' ' || $3,
		body = body || E'\nhttps://github.com/' || $4 || E'/issues/7159\nDispatch: ' || $2,
		head_ref = head_ref || '/' || $2 || '-' || $3,
		commit_messages = array_append(commit_messages, $3 || ' ' || $2 || E'\n\nDispatch: ' || $2)
		where ` + where
	if tag, err := database.Pool.Exec(ctx, statement, private, issueKey, marker, repo); err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("plant pull-request trigger sources: %v, %d rows", err, tag.RowsAffected())
	}
	var checked, invalid int
	query := `select count(*), count(*) filter (where
		(t.title_keys, t.cited_issues, t.branch_keys, t.commit_keys, t.body_trailer_keys, t.commit_trailer_keys)
		is distinct from (k.title_keys, k.cited_issues, k.branch_keys, k.commit_keys, k.body_trailer_keys, k.commit_trailer_keys)
		or t.reading is distinct from attribution_reading())
		from pull_request_texts t cross join lateral attribution_keys(t.repo, t.head_ref, t.title, t.body, t.commit_messages) k
		where ` + where
	if err := database.Pool.QueryRow(ctx, query, private).Scan(&checked, &invalid); err != nil || checked == 0 || invalid != 0 {
		t.Errorf("pull-request trigger outputs: checked=%d invalid=%d: %v", checked, invalid, err)
	}
	plantDeliveryAttributionInputs(t, ctx, database, s, private, issueKey, marker)
}

func plantDeliveryAttributionInputs(t *testing.T, ctx context.Context, database *store.Store, s *ownedSchema, private []string, issueKey, marker string) {
	t.Helper()
	table := "delivery_pull_requests"
	identityExpr := ownedControlIdentity(s.meta[table])
	preserved := `to_jsonb(t) - array['attribution_title_only_keys', 'attribution_checked_at',
		'attribution_inputs_stale', 'attribution_gone_since', 'attribution_retry_after', 'updated_at']::text[]`
	for _, row := range s.controls[table] {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		var currentRepo, title string
		var number int
		var updated time.Time
		query := fmt.Sprintf(`select t.repo, t.number, t.updated_at, t.title
			from delivery_pull_requests t where %s = $2::jsonb and %s for update`, identityExpr, s.privateWhere(table, "t", 0))
		done := s.observePlanting(table, "attribution_title_only_keys", "refresh-current-row", query)
		err = tx.QueryRow(ctx, query, private, row.identity).Scan(&currentRepo, &number, &updated, &title)
		done()
		if err != nil || !strings.Contains(strings.ToLower(title), strings.ToLower(marker)) {
			t.Fatalf("read the planter-owned attribution row with its title marker: %v", err)
		}
		title += " " + issueKey
		var before string
		statement := fmt.Sprintf(`update delivery_pull_requests t set title = $5
			where t.repo = $2 and t.number = $3 and t.updated_at = $4 and %s
			returning t.updated_at, (%s)::text`, s.privateWhere(table, "t", 0), preserved)
		done = s.observePlanting(table, "title", "refresh-final-title", statement)
		err = tx.QueryRow(ctx, statement, private, currentRepo, number, updated, title).Scan(&updated, &before)
		done()
		if err != nil {
			t.Fatalf("plant the final attribution title on its current identity: %v", err)
		}
		statement = fmt.Sprintf(`update delivery_pull_requests t set
			attribution_title_keys = t.attribution_title_keys,
			attribution_cited_issues = t.attribution_cited_issues,
			attribution_branch_keys = t.attribution_branch_keys,
			attribution_commit_keys = t.attribution_commit_keys,
			sessions = t.sessions, attribution_checked_at = null,
			attribution_body_trailer_keys = t.attribution_body_trailer_keys,
			attribution_commit_trailer_keys = t.attribution_commit_trailer_keys,
			attribution_head_repo = t.attribution_head_repo,
			attribution_title_only_keys = (select k.title_keys
				from attribution_keys(t.repo, '', t.title, '', '{}'::text[]) k),
			attribution_inputs_stale = false, attribution_gone_since = null,
			attribution_retry_after = null, updated_at = now()
			where t.repo = $2 and t.number = $3 and t.updated_at = $4 and %s
			returning %s::text`, s.privateWhere(table, "t", 0), identityExpr)
		var identity string
		done = s.observePlanting(table, "attribution_title_only_keys", "refresh-native-inputs", statement)
		err = tx.QueryRow(ctx, statement, private, currentRepo, number, updated).Scan(&identity)
		done()
		if err != nil || identity != row.identity {
			t.Fatalf("refresh exactly the planter-owned attribution PK: got=%s want=%s: %v", identity, row.identity, err)
		}
		if _, err := tx.Exec(ctx, "set constraints all immediate"); err != nil {
			t.Fatalf("enforce the final attribution refresh constraints: %v", err)
		}
		expressions := []string{
			"coalesce((" + s.privateWhere(table, "t", 0) + "), false)",
			"t.title = $3",
			"(" + preserved + ") = $4::jsonb",
			`t.attribution_title_only_keys is not distinct from
				(select k.title_keys from attribution_keys(t.repo, '', t.title, '', '{}'::text[]) k)`,
			"not t.attribution_inputs_stale",
		}
		for _, p := range row.assigned {
			expressions = append(expressions, "coalesce(("+p.held+"), false)")
		}
		holding := make([]bool, len(expressions))
		destinations := make([]any, len(holding))
		for i := range holding {
			destinations[i] = &holding[i]
		}
		query = fmt.Sprintf("select %s from delivery_pull_requests t where %s = $2::jsonb", strings.Join(expressions, ", "), identityExpr)
		done = s.observePlanting(table, "attribution_title_only_keys", "refresh-verify-inputs", query)
		err = tx.QueryRow(ctx, query, private, row.identity, title, before).Scan(destinations...)
		done()
		if err != nil || slices.Contains(holding, false) {
			t.Fatalf("verify refreshed attribution PK=%s selected-private/title/values/native-inputs/assigned=%v: %v", row.identity, holding, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the final attribution refresh: %v", err)
		}
		t.Logf("native delivery attribution refresh PK=%s preserved title and planted values; verified %d assigned private keys", row.identity, len(row.assigned))
	}
}

// plantEveryOwnedTable writes the marker into each text column of each owned table. It leaves the id
// of an author-only issue's embedding: the server stores one under the issue's key and nothing else,
// and by that key alone the rule finds such an issue in a public project.
func plantEveryOwnedTable(t *testing.T, ctx context.Context, database *store.Store, s *ownedSchema, private, keys []string, issueKey, marker, repo string) []plantedColumn {
	t.Helper()
	plantPrivateNativeRows(t, ctx, database, s, private, issueKey, marker)
	var out []plantedColumn
	fkReasons := map[string]string{}
	tables := s.keptOwnedTables()
	for n, table := range tables {
		if s.nodeOrTuples(table) || table == "session_titles" || table == "refs" {
			continue
		}
		tableStart := time.Now()
		t.Logf("planting table start table=%s", table)
		rule := copyRules[table]
		where := s.privateWhere(table, "t", 0)
		fkOf := map[string]string{}
		for _, f := range s.fks[table] {
			for i, col := range f.Cols {
				fkOf[col] = f.Ref + "." + f.Refs[i]
			}
		}
		keyCols := append(slices.Clone(rule.KeyCols), rule.ProjectKeyCol, rule.IssueKeyCol, s.owner[table])
		var ordinary []plantedColumn
		var expressions []string
		for _, c := range s.cols[table] {
			_, derived := triggerPlantedColumn(table, c, keys, marker)
			if isTextBearingType(c.DataType, c.UDTName) && !c.Generated && !derived &&
				copyPlantTies[table][c.Name].form == nil && fkOf[c.Name] == "" &&
				!slices.Contains(rule.RepoCols, c.Name) && slices.Contains(keyCols, c.Name) {
				p := plantedColumn{table: table, column: c.Name, held: fmt.Sprintf("%s ~ %s", columnText(c), sqlLiteral(copyPlantedKeyRE(keys)))}
				ordinary = append(ordinary, p)
				expressions = append(expressions, "coalesce(bool_or(("+p.held+")), false)")
			}
		}
		var held int
		holding := make([]bool, len(ordinary))
		destinations := []any{&held}
		for i := range holding {
			destinations = append(destinations, &holding[i])
		}
		query := "select count(*)"
		if len(expressions) > 0 {
			query += ", " + strings.Join(expressions, ", ")
		}
		query += fmt.Sprintf(" from %s t where %s", quoteIdent(table), where)
		done := s.observePlanting(table, "", "private-key-plan", query)
		err := database.Pool.QueryRow(ctx, query, private).Scan(destinations...)
		done()
		if err != nil {
			t.Errorf("read the private key plan of %s: %v", table, err)
			continue
		}
		var missing []plantedColumn
		for i, p := range ordinary {
			if !holding[i] {
				missing = append(missing, p)
			}
		}
		t.Logf("private row plan table=%s existing=%d missing=%v", table, held, missing)
		empty := false
		if held == 0 || len(missing) > 0 {
			if err := insertPrivateControls(ctx, database, s, table, map[string]bool{}, private, marker, repo, n, missing); err != nil {
				t.Errorf("allocate private controls for %s: %v", table, err)
				var exists bool
				query := fmt.Sprintf("select exists (select 1 from %s t where %s)", quoteIdent(table), where)
				done := s.observePlanting(table, "", "failed-allocation-selection", query)
				checkErr := database.Pool.QueryRow(ctx, query, private).Scan(&exists)
				done()
				if checkErr != nil {
					t.Errorf("recheck private rows after %s allocation failed: %v", table, checkErr)
				} else {
					empty = !exists
				}
			}
		}
		var tied []plantedColumn
		for _, c := range s.cols[table] {
			columnStart := time.Now()
			t.Logf("planting column start table=%s column=%s", table, c.Name)
			p, derived := triggerPlantedColumn(table, c, keys, marker)
			col := quoteIdent(c.Name)
			switch {
			case isVectorType(c.UDTName) || strings.EqualFold(c.UDTName, "bit"):
				p.reason = fmt.Sprintf("a vector (%s) is made from the text and holds no word of it; TestTheCopyRenamesAPrivateProjectsMeaningVectorPartition checks that the copy holds none near the source's", c.UDTName)
			case !isTextBearingType(c.DataType, c.UDTName):
				p.reason = fmt.Sprintf("its type (%s) holds no text", c.UDTName)
			case c.Generated:
				p.reason = "it is generated from the columns of its row"
			case derived:
				t.Logf("%s.%s is planted through its sources: %s", table, c.Name, p.reason)
			case copyPlantTies[table][c.Name].form != nil:
				p.held = tokenHeld(c, marker)
				tied = append(tied, p)
			case fkOf[c.Name] != "":
				p.reason = "a foreign key holds it to " + fkOf[c.Name]
				fkReasons[table+"."+c.Name] = fkOf[c.Name]
			case slices.Contains(rule.RepoCols, c.Name):
				sql := fmt.Sprintf("update %s t set %s = %s%s where %s and (t.%s is null or strpos(lower(t.%s::text), $2) = 0)", quoteIdent(table), col, typedValue(c, "$2"), tiedSets(table, c.Name, typedValue(c, "$2")), where, col, col)
				p.held = fmt.Sprintf("strpos(lower(%s), %s) > 0", columnText(c), sqlLiteral(repo))
				if empty {
					t.Errorf("plant the private repository in %s.%s: allocation left no private row", table, c.Name)
					break
				}
				done := s.observePlanting(table, c.Name, "repository-update", sql)
				_, err := database.Pool.Exec(ctx, sql, private, repo)
				done()
				if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == "23514" {
					_, err = database.Pool.Exec(ctx, sql, private, repo+"-renamed")
				}
				if err != nil {
					t.Errorf("plant the private repository in %s.%s: %v\n%s", table, c.Name, err, sql)
				}
			case slices.Contains(keyCols, c.Name):
				p.held = fmt.Sprintf("%s ~ %s", columnText(c), sqlLiteral(copyPlantedKeyRE(keys)))
				t.Logf("private key obligation %s.%s: %s", table, c.Name, p.held)
				if table == "delivery_pull_requests" && c.Name == "attribution_title_only_keys" {
					p.reason = "delivery_forget_title_only_keys invalidates it on title changes; the final native attribution refresh derives it from the planted final title"
				}
			default:
				if empty {
					p.held = tokenHeld(c, marker)
					t.Errorf("plant the marker in %s.%s: allocation left no private row", table, c.Name)
					break
				}
				forms := shapedMarkers(ctx, database, table, c, marker)
				if !slices.ContainsFunc(forms, func(f markerForm) bool {
					return s.allows(ctx, database, table, c, typedValue(c, "$1"), f.value+markerSuffix(f.value)) || s.allows(ctx, database, table, c, typedValue(c, "$1"), f.value)
				}) {
					p.reason = "a check refuses each form of the marker: " + strings.Join(s.checks[table][c.Name], "; ")
					break
				}
				plantWhere := where
				if table == "embeddings" && c.Name == "id" {
					plantWhere += " and t.project_key = any($1::text[])"
				}
				planted, err := plantColumn(ctx, database, s, table, c, plantWhere, private, marker, forms)
				p.held = tokenHeld(c, planted.token)
				if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == "23503" {
					if form, ok := s.insertedForm(ctx, database, table, c, marker); ok {
						p.held = tokenHeld(c, form.token)
						var holding bool
						var identities []string
						for _, row := range s.controls[table] {
							identities = append(identities, row.identity)
						}
						query := fmt.Sprintf("select exists (select 1 from %s t where %s and (%s) and (%s)::text = any($2::text[]))", quoteIdent(table), where, p.held, ownedControlIdentity(s.meta[table]))
						if err = database.Pool.QueryRow(ctx, query, private, identities).Scan(&holding); err == nil && !holding {
							err = insertPrivateControls(ctx, database, s, table, map[string]bool{}, private, marker, repo, n, []plantedColumn{p})
						}
					} else {
						err = errors.New("its checks allow no form of the marker in a private row of its own")
					}
				}
				if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == "23514" {
					var def string
					if qerr := database.Pool.QueryRow(ctx, `select pg_get_constraintdef(oid) from pg_constraint where conname = $1 and conrelid = $2::regclass`,
						pgErr.ConstraintName, table).Scan(&def); qerr == nil {
						switch {
						case regexp.MustCompile(`\(` + regexp.QuoteMeta(c.Name) + ` = ANY \(ARRAY\[`).MatchString(def):
							p.held, p.reason, err = "", fmt.Sprintf("the check %s keeps it to its listed values: %s", pgErr.ConstraintName, def), nil
						// A table that a parent row owns names no owner, and an empty name would match every check.
						case s.owner[table] != "" && s.owner[table] != c.Name && regexp.MustCompile(`\b`+regexp.QuoteMeta(s.owner[table])+`\b`).MatchString(def):
							p.held, p.reason, err = "", fmt.Sprintf("the check %s, which ties it to the row's owner (%s), refuses it in every row a project owns: %s", pgErr.ConstraintName, s.owner[table], def), nil
						}
					}
				}
				if err != nil {
					t.Errorf("plant the marker in %s.%s: %v", table, c.Name, err)
				}
			}
			out = append(out, p)
			t.Logf("planting column end table=%s column=%s elapsed=%s", table, c.Name, time.Since(columnStart))
		}
		for _, p := range tied {
			var holding int
			err := database.Pool.QueryRow(ctx, fmt.Sprintf("select count(*) from %s t where %s and %s", quoteIdent(table), where, p.held), private).Scan(&holding)
			if err != nil || holding == 0 {
				t.Errorf("%s.%s: a trigger ties it to %s, and their planting left the marker in no private row of it (%v)", table, p.column, strings.Join(copyPlantTies[table][p.column].reads, ", "), err)
			}
		}
		t.Logf("planting table end table=%s elapsed=%s", table, time.Since(tableStart))
	}
	plantTriggerSources(t, ctx, database, s, private, issueKey, marker, repo)
	out = append(out, plantPrivateNodes(t, ctx, database, s, private, keys, issueKey, marker, len(tables))...)
	out = append(out, plantPrivateCustomRows(t, ctx, database, s, private, keys, issueKey, marker, len(tables))...)
	byName := map[string]plantedColumn{}
	for _, p := range out {
		byName[p.table+"."+p.column] = p
	}
	for _, name := range slices.Sorted(maps.Keys(fkReasons)) {
		ref, ok := byName[fkReasons[name]]
		switch {
		case !ok:
			t.Errorf("%s: a foreign key holds it to %s, which is no column of a kept table a project owns, so the copy reads none of it and it can hold a private project's text", name, fkReasons[name])
		case ref.held == "" && ref.reason == "":
			t.Errorf("%s: a foreign key holds it to %s, which the test neither plants nor gives a reason", name, fkReasons[name])
		}
	}
	for _, p := range out {
		if p.held == "" && p.reason == "" {
			t.Errorf("%s.%s can hold a private project's text, and the test plants nothing there and gives no reason", p.table, p.column)
		}
	}
	wantPlantedHeld(t, ctx, database, s, private, out)
	return out
}

// wantPlantedHeld fails for each planted column that no private row holds the marker in, since the
// copy would pass without testing it. It reads each table once: to find the private rows costs far
// more than to read one more column of them.
func wantPlantedHeld(t *testing.T, ctx context.Context, database *store.Store, s *ownedSchema, private []string, planted []plantedColumn) {
	t.Helper()
	byTable := map[string][]plantedColumn{}
	for _, p := range planted {
		if p.held != "" {
			byTable[p.table] = append(byTable[p.table], p)
		}
	}
	for _, table := range slices.Sorted(maps.Keys(byTable)) {
		columns := byTable[table]
		var expressions []string
		held := make([]bool, len(columns))
		destinations := make([]any, len(columns))
		for i, p := range columns {
			expressions = append(expressions, "coalesce(bool_or(("+p.held+")), false)")
			destinations[i] = &held[i]
		}
		sql := fmt.Sprintf("select %s from %s t where %s", strings.Join(expressions, ", "), quoteIdent(table), s.privateWhere(table, "t", 0))
		done := s.observePlanting(table, "", "final-private-held", sql)
		err := database.Pool.QueryRow(ctx, sql, private).Scan(destinations...)
		done()
		if err != nil {
			t.Errorf("check the final planted private rows of %s: %v", table, err)
			continue
		}
		for i, p := range columns {
			if !held[i] {
				t.Errorf("%s.%s: final planting left no private row holding %s", table, p.column, p.held)
			}
		}
	}
}

func plantPrivateCustomRows(t *testing.T, ctx context.Context, database *store.Store, s *ownedSchema, private, keys []string, issueKey, marker string, n int) []plantedColumn {
	t.Helper()
	session := markerCandidates(marker, "session_id")[0]
	if err := insertMarkedRow(ctx, database, s, "session_projects", map[string]string{"session_id": session, "project_key": private[0]}, private, marker, n); err != nil {
		t.Errorf("link the planted title to a private project: %v", err)
	}
	var partition string
	if err := database.Pool.QueryRow(ctx, `select public.meaning_vectors_partition_name($1)`, private[0]).Scan(&partition); err != nil {
		t.Fatal(err)
	}
	var out []plantedColumn
	for _, row := range []struct {
		table   string
		values  map[string]string
		reasons map[string]string
	}{
		{"session_titles", map[string]string{"session_id": session}, nil},
		{"refs", map[string]string{"from_kind": "issue", "from_id": issueKey, "to_kind": "session", "to_id": session, "kind": "mentions"}, map[string]string{
			"from_kind": "the issue discriminator keeps from_id linked to the planted private issue",
			"to_kind":   "the session discriminator keeps to_id linked to the planted private session",
			"kind":      "the mentions relation is the reference protocol value",
		}},
	} {
		if err := insertMarkedRow(ctx, database, s, row.table, row.values, private, marker, n); err != nil {
			t.Errorf("add a complete private row to %s: %v", row.table, err)
		}
		for _, c := range s.cols[row.table] {
			p := plantedColumn{table: row.table, column: c.Name}
			switch {
			case !isTextBearingType(c.DataType, c.UDTName):
				p.reason = fmt.Sprintf("its type (%s) holds no text", c.UDTName)
			case c.Generated:
				p.reason = "it is generated from the columns of its row"
			case row.reasons[c.Name] != "":
				p.reason = row.reasons[c.Name]
			case row.table == "refs" && c.Name == "from_id":
				p.held = fmt.Sprintf("%s ~ %s", columnText(c), sqlLiteral(copyPlantedKeyRE(keys)))
			default:
				p.held = tokenHeld(c, marker)
			}
			out = append(out, p)
		}
	}

	return out
}

func plantPrivateNodes(t *testing.T, ctx context.Context, database *store.Store, s *ownedSchema, private, keys []string, issueKey, marker string, n int) []plantedColumn {
	t.Helper()
	var out []plantedColumn
	for _, nodes := range slices.Sorted(maps.Keys(s.ids.nodes)) {
		tuples := s.ids.nodes[nodes]
		own := marker + strings.ReplaceAll(nodes, "_", "")
		kind, id := markerCandidates(own, "kind")[0], markerCandidates(own, "id")[0]+" "+issueKey
		for _, row := range []struct {
			table  string
			values map[string]string
		}{
			{nodes, map[string]string{"kind": kind, "id": id}},
			{tuples, map[string]string{"from_kind": kind, "from_id": id, "kind": graphstore.TuplePartOf, "to_kind": "issue", "to_id": issueKey}},
			{tuples, map[string]string{"from_kind": kind, "from_id": id}},
		} {
			if err := insertMarkedRow(ctx, database, s, row.table, row.values, private, own, n); err != nil {
				t.Errorf("add a private row of the test's own to %s: %v", row.table, err)
			}
		}
		for _, table := range []string{nodes, tuples} {
			for _, c := range s.cols[table] {
				p := plantedColumn{table: table, column: c.Name}
				switch {
				case !isTextBearingType(c.DataType, c.UDTName):
					p.reason = fmt.Sprintf("its type (%s) holds no text", c.UDTName)
				case c.Generated:
					p.reason = "it is generated from the columns of its row"
				case c.Name == s.owner[table]:
					p.held = fmt.Sprintf("%s ~ %s", columnText(c), sqlLiteral(copyPlantedKeyRE(keys)))
				default:
					p.held = tokenHeld(c, marker)
				}
				out = append(out, p)
			}
		}
	}
	return out
}

func insertMarkedRow(ctx context.Context, database *store.Store, s *ownedSchema, table string, values map[string]string, private []string, marker string, n int) error {
	args := []any{private}
	param := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	var names, exprs []string
	for _, c := range s.cols[table] {
		var v string
		switch {
		case c.Generated:
			continue
		case values[c.Name] != "":
			v = typedValue(c, param(values[c.Name]))
		case c.Name == s.owner[table]:
			v = typedValue(c, param(private[0]))
		case isTextBearingType(c.DataType, c.UDTName):
			form, ok := s.insertedForm(ctx, database, table, c, marker)
			if !ok {
				return fmt.Errorf("the checks of %s allow no form of the marker", c.Name)
			}
			v = typedValue(c, param(form.value))
		case c.Nullable || c.HasDefault:
			continue
		default:
			var ok bool
			if v, ok = s.requiredValue(ctx, database, table, c, n, "true", param); !ok {
				return fmt.Errorf("column %s (%s) is required, and the test has no value for it that its type and its checks allow", c.Name, c.UDTName)
			}
		}
		names = append(names, quoteIdent(c.Name))
		exprs = append(exprs, v)
	}
	sql := fmt.Sprintf("insert into %s (%s) select %s where $1::text[] is not null", quoteIdent(table), strings.Join(names, ", "), strings.Join(exprs, ", "))
	if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
		return fmt.Errorf("%w\n%s", err, sql)
	}
	return nil
}

func plantPrivateValueTuples(t *testing.T, ctx context.Context, database *store.Store, s *ownedSchema, private []string, marker string) map[string]int64 {
	t.Helper()
	added := map[string]int64{}
	for _, nodes := range slices.Sorted(maps.Keys(s.ids.nodes)) {
		table := s.ids.nodes[nodes]
		tag, err := database.Pool.Exec(ctx, fmt.Sprintf(`
			insert into %s (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select n.kind, n.id, 'planted_note', 'value', 'planted ' || $2::text || ' ' || n.id, now(), coalesce(n.made_by, '{"kind":"user","id":"alice"}'::jsonb), 0, true
			from %s n where %s`, quoteIdent(table), quoteIdent(nodes), privateNodeWhere(table, s.column(nodes, "project_key") != nil)), private, marker)
		if err != nil {
			t.Errorf("add a private value tuple to %s: %v", table, err)
			continue
		}
		added[table] = tag.RowsAffected()
	}
	return added
}

// wantPlantedRowsPrivate fails for each table that holds the marker in a row its private rule does
// not select. The scrub keeps a word of such a row in every table, so one row is enough to leave the
// marker all over the copy, and what is left there does not name the row.
func wantPlantedRowsPrivate(t *testing.T, ctx context.Context, database *store.Store, s *ownedSchema, private []string, marker string) {
	t.Helper()
	byTable, err := keptTextColumns(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	var words []string
	for _, form := range markerForms(marker, "") {
		words = append(words, form.token)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, table := range copyIDTables(s.ids, byTable) {
		if !table.holds {
			continue
		}
		public, err := table.publicWords(ctx, tx, words, private)
		if err != nil {
			t.Fatalf("find the marker in the public rows of %s: %v", table.name, err)
		}
		if len(public) > 0 {
			slices.Sort(public)
			t.Errorf("%s: a row that its private rule does not select holds the marker as %v, so the scrub keeps it in every table", table.name, public)
		}
	}
}

func plantColumn(ctx context.Context, database *store.Store, s *ownedSchema, table string, c ownedColumn, where string, private []string, marker string, forms []markerForm) (markerForm, error) {
	col := quoteIdent(c.Name)
	type attempt struct {
		set, value string
		form       markerForm
	}
	var attempts []attempt
	if forms[0].value == markerCandidates(marker, c.Name)[0] {
		attempts = append(attempts, attempt{set: addedValue(c, "t."+col), value: marker, form: markerForm{token: marker}})
	}
	for _, f := range forms {
		suffix := "left(md5(t.ctid::text), 8)"
		if f.value == strings.ToUpper(f.value) {
			suffix = "upper(" + suffix + ")"
		}
		if s.allows(ctx, database, table, c, typedValue(c, "$1"), f.value+markerSuffix(f.value)) {
			attempts = append(attempts, attempt{set: typedValue(c, "($2::text || "+suffix+")"), value: f.value, form: f})
		}
		if s.allows(ctx, database, table, c, typedValue(c, "$1"), f.value) {
			attempts = append(attempts, attempt{set: typedValue(c, "$2"), value: f.value, form: f})
		}
	}
	// A refused attempt moves no row, so the places of the private rows, which cost far more to find
	// than to update, stay right until an attempt succeeds. The rows of two partitions can share a ctid.
	const place = "concat(t.tableoid, ' ', t.ctid)"
	var last error
	for filterIndex, filter := range []string{" and t." + col + " is not null", ""} {
		var places []string
		query := fmt.Sprintf("select coalesce(array_agg(%s), '{}') from %s t where %s%s", place, quoteIdent(table), where, filter)
		done := s.observePlanting(table, c.Name, "marker-rows-filter"+strconv.Itoa(filterIndex), query)
		err := database.Pool.QueryRow(ctx, query, private).Scan(&places)
		done()
		if err != nil {
			return markerForm{}, fmt.Errorf("find the private rows to mark: %w", err)
		}
		if len(places) == 0 {
			continue
		}
		for attemptIndex, a := range attempts {
			sql := fmt.Sprintf("update %s t set %s = %s%s where %s = any($1::text[])", quoteIdent(table), col, a.set, tiedSets(table, c.Name, a.set), place)
			operation := fmt.Sprintf("marker-update-filter%d-attempt%d", filterIndex, attemptIndex)
			done := s.observePlanting(table, c.Name, operation, sql)
			tag, err := database.Pool.Exec(ctx, sql, places, a.value)
			done()
			if err != nil {
				last = fmt.Errorf("%w\n%s", err, sql)
				continue
			}
			if tag.RowsAffected() > 0 {
				return a.form, nil
			}
		}
	}
	if last == nil {
		last = errors.New("the table holds no private row")
	}
	return markerForm{}, last
}

func markerCandidates(marker, col string) []string {
	return []string{"planted " + marker + " " + col, "planted-" + strings.ToLower(marker) + "-" + col}
}

type markerForm struct{ value, token string }

func markerForms(marker, col string) []markerForm {
	if col == "slack_channels" {
		// A Slack channel id has at most 21 characters, and one channel belongs to one private project, so
		// the form leaves room for the 8 that plantColumn adds for each row.
		id := "C" + strings.ToUpper(marker[:min(len(marker), 12)])
		return []markerForm{{id, id}}
	}
	var out []markerForm
	for _, candidate := range markerCandidates(marker, col) {
		out = append(out, markerForm{candidate, marker})
	}
	for _, word := range []string{strings.ToLower(marker), strings.ToUpper(marker)} {
		for n := len(word); n >= 12; n-- {
			out = append(out, markerForm{word[:n], word[:n]})
		}
	}
	sha, sum := sha1.Sum([]byte(marker)), sha256.Sum256([]byte(marker))
	return append(out, markerForm{hex.EncodeToString(sha[:]), hex.EncodeToString(sha[:])}, markerForm{hex.EncodeToString(sum[:]), hex.EncodeToString(sum[:])})
}

func markerSuffix(form string) string {
	if form == strings.ToUpper(form) {
		return "0A1B2C3D"
	}
	return "0a1b2c3d"
}

func tokenHeld(c ownedColumn, token string) string {
	return fmt.Sprintf("strpos(lower(%s), %s) > 0", columnText(c), sqlLiteral(strings.ToLower(token)))
}

func (s *ownedSchema) insertedForm(ctx context.Context, database *store.Store, table string, c ownedColumn, marker string) (markerForm, bool) {
	for _, f := range markerForms(marker, c.Name) {
		if s.allows(ctx, database, table, c, typedValue(c, "$1"), f.value) {
			return f, true
		}
	}
	return markerForm{}, false
}

func shapedMarkers(ctx context.Context, database *store.Store, table string, c ownedColumn, marker string) []markerForm {
	forms := markerForms(marker, c.Name)
	switch strings.ToLower(c.UDTName) {
	case "text", "varchar", "bpchar", "citext":
	default:
		return forms
	}
	col := "t." + quoteIdent(c.Name)
	var capitals, word, ident bool
	if err := database.Pool.QueryRow(ctx, fmt.Sprintf(`select coalesce(bool_and(%[1]s ~ '^[A-Z][A-Z0-9_]*$'), false),
		coalesce(bool_and(%[1]s ~ '^[A-Za-z0-9]+$'), false),
		coalesce(bool_and(%[1]s ~ '^[a-z0-9][a-z0-9_.-]*$'), false) from %[2]s t`, col, quoteIdent(table))).Scan(&capitals, &word, &ident); err != nil {
		return forms
	}
	switch {
	case capitals:
		return append([]markerForm{{strings.ToUpper(marker), marker}}, forms...)
	case word:
		return append([]markerForm{{marker, marker}}, forms...)
	case ident:
		return append([]markerForm{forms[1]}, forms...)
	}
	return forms
}

func addedValue(c ownedColumn, current string) string {
	text := "(' planted ' || $2::text || ' ' || left(md5(t.ctid::text), 8))"
	if c.Shape != nil {
		return shapedValue(c, text)
	}
	if c.Element != "" {
		return current + " || jsonb_build_array(" + fmt.Sprintf(c.Element, text) + ")"
	}
	udt := strings.ToLower(c.UDTName)
	switch strings.TrimPrefix(udt, "_") {
	case "json", "jsonb":
		if strings.HasPrefix(udt, "_") {
			return fmt.Sprintf("coalesce(%s, '{}') || array[jsonb_build_object('planted', %s)::%s]", current, text, strings.TrimPrefix(udt, "_"))
		}
		return fmt.Sprintf("(case jsonb_typeof(%[1]s::jsonb) when 'object' then %[1]s::jsonb || jsonb_build_object('planted', %[2]s) when 'array' then %[1]s::jsonb || to_jsonb(%[2]s) when 'string' then to_jsonb((%[1]s::jsonb #>> '{}') || %[2]s) else jsonb_build_object('planted', %[2]s) end)::%[3]s", current, text, udt)
	case "bytea":
		return fmt.Sprintf("coalesce(%s, ''::bytea) || convert_to(%s, 'UTF8')", current, text)
	case "tsvector":
		return fmt.Sprintf("coalesce(%s, ''::tsvector) || to_tsvector('simple', %s)", current, text)
	}
	if strings.HasPrefix(udt, "_") {
		return fmt.Sprintf("coalesce(%s, '{}') || array[%s]::%s", current, text, sqlType(c))
	}
	return fmt.Sprintf("coalesce(%s, '') || %s", current, text)
}

func typedValue(c ownedColumn, param string) string {
	text := param + "::text"
	if c.Shape != nil {
		return shapedValue(c, text)
	}
	if c.Element != "" {
		return "jsonb_build_array(" + fmt.Sprintf(c.Element, text) + ")"
	}
	udt := strings.ToLower(c.UDTName)
	switch strings.TrimPrefix(udt, "_") {
	case "json", "jsonb":
		if strings.HasPrefix(udt, "_") {
			return fmt.Sprintf("array[jsonb_build_object('planted', %s)::%s]", text, strings.TrimPrefix(udt, "_"))
		}
		return fmt.Sprintf("jsonb_build_object('planted', %s)::%s", text, udt)
	case "bytea":
		return fmt.Sprintf("convert_to(%s, 'UTF8')", text)
	case "tsvector":
		return fmt.Sprintf("to_tsvector('simple', %s)", text)
	}
	if strings.HasPrefix(udt, "_") {
		return fmt.Sprintf("array[%s]::%s", text, sqlType(c))
	}
	return fmt.Sprintf("%s::%s", text, sqlType(c))
}

func shapedValue(c ownedColumn, text string) string {
	for _, kind := range []string{copyJSONProse, copyJSONIdentity, copyJSONSession} {
		document := documentHolding(c.Shape, kind, text)
		switch {
		case document == "":
		case strings.EqualFold(c.UDTName, "bytea"):
			return "convert_to(" + document + "::text, 'UTF8')"
		default:
			return document + "::" + sqlType(c)
		}
	}
	return "null::" + sqlType(c)
}

func documentHolding(shape *copyJSONShape, kind, text string) string {
	switch shape.Kind {
	case kind:
		return "to_jsonb(" + text + ")"
	case copyJSONObject:
		for _, name := range slices.Sorted(maps.Keys(shape.Fields)) {
			if held := documentHolding(shape.Fields[name], kind, text); held != "" {
				return "jsonb_build_object(" + sqlLiteral(name) + ", " + held + ")"
			}
		}
	case copyJSONMap:
		if held := documentHolding(shape.Element, kind, text); held != "" {
			return "jsonb_build_object('1', " + held + ")"
		}
	case copyJSONArray:
		if held := documentHolding(shape.Element, kind, text); held != "" {
			return "jsonb_build_array(" + held + ")"
		}
	case copyJSONTuple:
		for i, element := range shape.Tuple {
			if held := documentHolding(element, kind, text); held != "" {
				return "jsonb_build_array(" + strings.Repeat("null, ", i) + held + ")"
			}
		}
	}
	return ""
}

func sqlType(c ownedColumn) string {
	if udt := strings.ToLower(c.UDTName); strings.HasPrefix(udt, "_") {
		return udt[1:] + "[]"
	}
	return c.UDTName
}

func (s *ownedSchema) allows(ctx context.Context, database *store.Store, table string, c ownedColumn, value string, arg any) bool {
	for _, expr := range s.checks[table][c.Name] {
		var ok bool
		sql := fmt.Sprintf("select coalesce((%s), true) from (select %s as %s) x", expr, value, quoteIdent(c.Name))
		if err := database.Pool.QueryRow(ctx, sql, arg).Scan(&ok); err != nil || !ok {
			return false
		}
	}
	return true
}

type ownedControlPlan struct {
	total, tried int
	refused      []string
	seen         map[string]bool
}

type ownedControlRow struct {
	identity string
	assigned []plantedColumn
}

type ownedControlSeed struct {
	issue, project string
}

func insertPrivateRow(ctx context.Context, database *store.Store, s *ownedSchema, table string, plain map[string]bool, private []string, _ string, marker, repo string, n int) error {
	return insertPrivateControls(ctx, database, s, table, plain, private, marker, repo, n, nil)
}

func insertPrivateParents(ctx context.Context, database *store.Store, s *ownedSchema, table string, private []string, marker, repo string, n int) error {
	for _, f := range s.fks[table] {
		required := slices.ContainsFunc(f.Cols, func(name string) bool { return !s.column(table, name).Nullable })
		if f.Ref == table || !s.owned(f.Ref) || !required {
			continue
		}
		var held bool
		if err := database.Pool.QueryRow(ctx, fmt.Sprintf("select exists (select 1 from %s t where %s)", quoteIdent(f.Ref), s.privateWhere(f.Ref, "t", 0)), private).Scan(&held); err != nil {
			return fmt.Errorf("find the private rows of %s: %w", f.Ref, err)
		}
		if held {
			continue
		}
		if err := insertPrivateParents(ctx, database, s, f.Ref, private, marker, repo, n); err != nil {
			return err
		}
		if err := insertPrivateRow(ctx, database, s, f.Ref, map[string]bool{}, private, "", marker, repo, n); err != nil {
			return fmt.Errorf("add a private row to %s: %w", f.Ref, err)
		}
	}
	return nil
}

func insertPrivateControls(ctx context.Context, database *store.Store, s *ownedSchema, table string, plain map[string]bool, private []string, marker, repo string, n int, missing []plantedColumn) error {
	plan := s.plans[table]
	if plan == nil {
		plan = &ownedControlPlan{seen: map[string]bool{}}
		s.plans[table] = plan
	}
	rows, err := database.Pool.Query(ctx, `select i.key, p.key from issues i join projects p on p.key = i.project_key
		where p.key = any($1::text[]) order by i.key`, private)
	if err != nil {
		return err
	}
	var seeds []ownedControlSeed
	for rows.Next() {
		var seed ownedControlSeed
		if err := rows.Scan(&seed.issue, &seed.project); err != nil {
			rows.Close()
			return err
		}
		seeds = append(seeds, seed)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = database.Pool.Query(ctx, `select p.key from projects p where p.key = any($1::text[])
		and not exists (select 1 from issues i where i.project_key = p.key) order by p.key`, private)
	if err != nil {
		return err
	}
	for rows.Next() {
		var seed ownedControlSeed
		if err := rows.Scan(&seed.project); err != nil {
			rows.Close()
			return err
		}
		seeds = append(seeds, seed)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var oneOwner [][]string
	rows, err = database.Pool.Query(ctx, `select array_agg(a.attname::text order by k.ord)
		from pg_constraint c cross join lateral unnest(c.conkey) with ordinality k(num, ord)
		join pg_attribute a on a.attrelid = c.conrelid and a.attnum = k.num
		where c.conrelid = $1::regclass and c.contype = 'c' and c.conname like '%\_one_owner' escape '\'
		and pg_get_constraintdef(c.oid) not like '%CASE%'
		group by c.oid, c.conname order by c.conname`, table)
	if err != nil {
		return err
	}
	for rows.Next() {
		var cols []string
		if err := rows.Scan(&cols); err != nil {
			rows.Close()
			return err
		}
		oneOwner = append(oneOwner, cols)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	groups := [][]plantedColumn{{}}
	for _, p := range missing {
		placed := false
		for i, group := range groups {
			conflict := slices.ContainsFunc(oneOwner, func(cols []string) bool {
				return slices.Contains(cols, p.column) && slices.ContainsFunc(group, func(q plantedColumn) bool {
					return slices.Contains(cols, q.column)
				})
			})
			if !conflict {
				groups[i] = append(groups[i], p)
				placed = true
				break
			}
		}
		if !placed {
			groups = append(groups, []plantedColumn{p})
		}
	}
	width := 1
	for _, f := range s.fks[table] {
		var count int
		if err := database.Pool.QueryRow(ctx, fmt.Sprintf("select count(*) from %s r where (%s) and $1::text[] is not null",
			quoteIdent(f.Ref), ownedParentWhere(s, f.Ref)), private).Scan(&count); err != nil {
			return err
		}
		width = max(width, count)
	}
	total := len(seeds) * width * len(groups)
	plan.total += total
	s.logf("private candidate plan table=%s seeds=%v parent_width=%d groups=%v total=%d cap=16", table, seeds, width, groups, total)
	for _, group := range groups {
		complete := false
		for candidate := 0; candidate < len(seeds)*width && plan.tried < 16; candidate++ {
			ordinal := plan.tried
			plan.tried++
			seed := seeds[candidate%len(seeds)]
			offset := candidate / len(seeds)
			bound, err := privateControlValues(ctx, database, s, table, private, seed, offset)
			empty := map[string]bool{}
			pinned := map[string]bool{}
			for _, p := range group {
				pinned[p.column] = true
				c := *s.column(table, p.column)
				if tokenHeld(c, marker) == p.held {
					form, ok := s.insertedForm(ctx, database, table, c, marker)
					if !ok {
						err = fmt.Errorf("%s allows no planted marker", p.column)
						break
					}
					bound[p.column] = form.value
				} else if bound[p.column] == "" {
					key := seed.issue
					rule := copyRules[table]
					if p.column == rule.ProjectKeyCol || (p.column == s.owner[table] && !s.issueOwner[table]) || strings.Contains(p.column, "project") {
						key = seed.project
					}
					if key == "" {
						err = fmt.Errorf("%s needs a real private issue", p.column)
						break
					}
					bound[p.column] = key
				}
			}
			for _, cols := range oneOwner {
				keep := ""
				for _, col := range cols {
					if pinned[col] {
						keep = col
						break
					}
					if keep == "" && bound[col] != "" {
						keep = col
					}
				}
				for _, col := range cols {
					if col != keep && !pinned[col] {
						empty[col] = true
					}
				}
			}
			tuple, _ := json.Marshal(bound)
			if err != nil {
				reason := fmt.Sprintf("candidate=%d tuple=%s: %v", ordinal, tuple, err)
				plan.refused = append(plan.refused, reason)
				s.logf("private candidate refused table=%s %s", table, reason)
				continue
			}
			for shape := 0; shape <= len(s.cols[table]); shape++ {
				var last error
				for _, boolean := range []string{"false", "true"} {
					signature := fmt.Sprintf("%s/%v/%s/%d/%v", tuple, slices.Sorted(maps.Keys(empty)), boolean, ordinal, group)
					if plan.seen[signature] {
						return fmt.Errorf("%s repeated candidate %s", table, signature)
					}
					plan.seen[signature] = true
					identity, active, attemptErr := insertPrivateControlCandidate(ctx, database, s, table, plain, empty, pinned, bound, private, marker, repo, n+ordinal*len(s.tables), ordinal, boolean, group)
					if attemptErr == nil {
						if identity != "" {
							s.controls[table] = append(s.controls[table], ownedControlRow{identity: identity, assigned: slices.Clone(group)})
						}
						s.logf("private row inserted table=%s candidate=%d shape=%d tuple=%s pk=%s assigned=%v", table, ordinal, shape, tuple, identity, group)
						complete = true
						break
					}
					last = attemptErr
					var pgErr *pgconn.PgError
					state, constraint := "", ""
					if errors.As(attemptErr, &pgErr) {
						state, constraint = pgErr.Code, pgErr.ConstraintName
					}
					reason := fmt.Sprintf("candidate=%d shape=%d boolean=%s tuple=%s active=%v SQLSTATE=%s constraint=%s: %v", ordinal, shape, boolean, tuple, active, state, constraint, attemptErr)
					plan.refused = append(plan.refused, reason)
					s.logf("private candidate refused table=%s %s", table, reason)
					if state != "23514" {
						break
					}
				}
				if complete {
					break
				}
				var pgErr *pgconn.PgError
				var def string
				if !errors.As(last, &pgErr) || pgErr.Code != "23514" ||
					database.Pool.QueryRow(ctx, `select pg_get_constraintdef(oid) from pg_constraint where conname = $1 and conrelid = $2::regclass`, pgErr.ConstraintName, table).Scan(&def) != nil {
					break
				}
				added := false
				for _, unbound := range []bool{true, false} {
					for _, leaves := range []func(ownedColumn) bool{
						func(c ownedColumn) bool { return c.Nullable },
						func(c ownedColumn) bool { return c.HasDefault },
					} {
						for _, c := range s.cols[table] {
							if leaves(c) && !empty[c.Name] && !pinned[c.Name] && (!unbound || bound[c.Name] == "") &&
								regexp.MustCompile(`\b`+regexp.QuoteMeta(c.Name)+`\b`).MatchString(def) {
								empty[c.Name], added = true, true
								break
							}
						}
						if added {
							break
						}
					}
					if added {
						break
					}
				}
				if !added {
					break
				}
			}
			if complete {
				break
			}
		}
		if !complete {
			return fmt.Errorf("table=%s missing=%v total=%d tried=%d omitted=%d attempted=%s", table, missing, plan.total, plan.tried, max(0, plan.total-plan.tried), strings.Join(plan.refused, "\n"))
		}
	}
	return nil
}

func ownedParentWhere(s *ownedSchema, table string) string {
	if s.owned(table) {
		return s.privateWhere(table, "r", 0)
	}
	return "true"
}

func privateControlValues(ctx context.Context, database *store.Store, s *ownedSchema, table string, private []string, seed ownedControlSeed, offset int) (map[string]string, error) {
	bound := map[string]string{}
	for _, c := range s.cols[table] {
		switch {
		case c.Name == "issue_key" || (c.Name == s.owner[table] && s.issueOwner[table]):
			if seed.issue != "" {
				bound[c.Name] = seed.issue
			}
		case c.Name == s.owner[table] || c.Name == "project" || c.Name == "project_key":
			bound[c.Name] = seed.project
		}
	}
	for _, f := range s.fks[table] {
		parent := s.parent[table]
		required := f.Ref == parent.Ref && slices.Equal(f.Cols, parent.Cols)
		for _, name := range f.Cols {
			c := s.column(table, name)
			required = required || !c.Nullable || bound[name] != ""
		}
		if !required {
			continue
		}
		args := []any{private}
		param := func(v any) string {
			args = append(args, v)
			return "$" + strconv.Itoa(len(args))
		}
		filters := []string{"(" + ownedParentWhere(s, f.Ref) + ")", "$1::text[] is not null"}
		var values, order []string
		for i, name := range f.Cols {
			ref := "r." + quoteIdent(f.Refs[i])
			values = append(values, ref+"::text")
			order = append(order, ref)
			if value, ok := bound[name]; ok {
				filters = append(filters, ref+"::text = "+param(value)+"::text")
			}
		}
		for _, col := range []string{"issue_key", "project_key", "project"} {
			if s.column(f.Ref, col) == nil {
				continue
			}
			value := seed.project
			if col == "issue_key" {
				value = seed.issue
			}
			filters = append(filters, "(r."+quoteIdent(col)+" is null or r."+quoteIdent(col)+"::text = "+param(value)+"::text)")
		}
		query := fmt.Sprintf(`with candidates as (
			select array[%s] as vals, row_number() over (order by %s) - 1 as ordinal, count(*) over () as total
			from %s r where %s)
			select vals from candidates where ordinal = %s::bigint %% total`,
			strings.Join(values, ", "), strings.Join(order, ", "), quoteIdent(f.Ref), strings.Join(filters, " and "), param(offset))
		var tuple []*string
		if err := database.Pool.QueryRow(ctx, query, args...).Scan(&tuple); err != nil {
			return bound, fmt.Errorf("parent %s(%s) for %s(%s): %w", f.Ref, strings.Join(f.Refs, ","), table, strings.Join(f.Cols, ","), err)
		}
		for i, value := range tuple {
			if value == nil {
				return bound, fmt.Errorf("parent %s has a null reference %s", f.Ref, f.Refs[i])
			}
			bound[f.Cols[i]] = *value
		}
	}
	return bound, nil
}

func insertPrivateControlCandidate(ctx context.Context, database *store.Store, s *ownedSchema, table string, plain, empty, pinned map[string]bool, bound map[string]string, private []string, marker, repo string, n, ordinal int, boolean string, assigned []plantedColumn) (string, []string, error) {
	meta := s.meta[table]
	fkCols := map[string]bool{}
	for _, f := range s.fks[table] {
		for _, col := range f.Cols {
			fkCols[col] = true
		}
	}
	args := []any{private}
	param := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	var names, values []string
	for _, c := range s.cols[table] {
		_, derived := triggerPlantedColumn(table, c, private, marker)
		if c.Generated || derived || empty[c.Name] {
			if pinned[c.Name] {
				return "", names, fmt.Errorf("candidate omitted pinned %s.%s", table, c.Name)
			}
			continue
		}
		var v string
		switch {
		case bound[c.Name] != "":
			if pinned[c.Name] && !fkCols[c.Name] {
				v = typedValue(c, param(bound[c.Name]))
			} else {
				v = param(bound[c.Name]) + "::" + sqlType(c)
			}
		case fkCols[c.Name]:
			continue
		case slices.Contains(copyRules[table].RepoCols, c.Name) && s.allows(ctx, database, table, c, typedValue(c, "$1"), repo):
			v = typedValue(c, param(repo))
		default:
			if isTextBearingType(c.DataType, c.UDTName) && !plain[c.Name] {
				leafMarker := marker
				if ordinal > 0 {
					leafMarker += strconv.Itoa(ordinal)
				}
				if form, ok := s.insertedForm(ctx, database, table, c, leafMarker); ok {
					v = typedValue(c, param(form.value))
				}
			}
			if v == "" && (c.Nullable || c.HasDefault) {
				continue
			}
			if v == "" {
				var ok bool
				v, ok = s.requiredValue(ctx, database, table, c, n, boolean, param)
				if !ok {
					return "", names, fmt.Errorf("column %s (%s) has no allowed complete value", c.Name, c.UDTName)
				}
			}
		}
		names = append(names, quoteIdent(c.Name))
		values = append(values, v)
	}
	identityExpr := ownedControlIdentity(meta)
	physical := meta == nil || len(meta.PK) == 0
	if physical {
		identityExpr = "jsonb_build_object('tableoid', t.tableoid::text, 'ctid', t.ctid::text)"
	}
	statement := fmt.Sprintf("insert into %s as t (%s) select %s where $1::text[] is not null returning %s::text",
		quoteIdent(table), strings.Join(names, ", "), strings.Join(values, ", "), identityExpr)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return "", names, err
	}
	defer tx.Rollback(ctx)
	var identity string
	done := s.observePlanting(table, "", "candidate-insert", statement)
	err = tx.QueryRow(ctx, statement, args...).Scan(&identity)
	done()
	if err != nil {
		return "", names, fmt.Errorf("insert complete row: %w\n%s", err, statement)
	}
	if _, err := tx.Exec(ctx, "set constraints all immediate"); err != nil {
		return "", names, fmt.Errorf("enforce deferred constraints: %w", err)
	}
	expressions := []string{"coalesce((" + s.privateWhere(table, "t", 0) + "), false)"}
	holding := make([]bool, 1+len(assigned))
	destinations := make([]any, len(holding))
	for i := range holding {
		destinations[i] = &holding[i]
	}
	for _, p := range assigned {
		expressions = append(expressions, "coalesce(("+p.held+"), false)")
	}
	query := fmt.Sprintf("select %s from %s t where %s = $2::jsonb", strings.Join(expressions, ", "), quoteIdent(table), identityExpr)
	done = s.observePlanting(table, "", "candidate-returned-row", query)
	err = tx.QueryRow(ctx, query, private, identity).Scan(destinations...)
	done()
	if err != nil {
		return "", names, fmt.Errorf("re-read inserted row %s: %w", identity, err)
	}
	if slices.Contains(holding, false) {
		return "", names, fmt.Errorf("row=%s selected-private and assigned held=%v want all true", identity, holding)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", names, fmt.Errorf("commit verified row %s: %w", identity, err)
	}
	if physical {
		identity = ""
	}
	return identity, names, nil
}

func ownedControlIdentity(meta *copyTableMeta) string {
	var pk []string
	if meta != nil {
		for _, col := range meta.PK {
			pk = append(pk, sqlLiteral(col), "t."+quoteIdent(col)+"::text")
		}
	}
	return "jsonb_build_object(" + strings.Join(pk, ", ") + ")"
}

func (s *ownedSchema) requiredValue(ctx context.Context, database *store.Store, table string, c ownedColumn, n int, boolean string, param func(any) string) (string, bool) {
	udt := strings.ToLower(c.UDTName)
	switch udt {
	case "text", "varchar", "bpchar", "citext", "_text", "_varchar":
		candidates := append(slices.Clone(s.literals[table][c.Name]), fmt.Sprintf("plain-%d", n), strings.Repeat("a", 40), strings.Repeat("a", 64), "alice", "a")
		for _, candidate := range candidates {
			if s.allows(ctx, database, table, c, typedValue(c, "$1"), candidate) {
				return typedValue(c, param(candidate)), true
			}
		}
		if strings.HasPrefix(udt, "_") {
			return fmt.Sprintf("'{}'::%s", sqlType(c)), true
		}
		return "", false
	case "json", "jsonb":
		if c.Shape != nil {
			return typedValue(c, "'plain'"), true
		}
		return fmt.Sprintf(`'{"kind":"user","id":"alice"}'::%s`, udt), true
	case "int2", "int4", "int8":
		for _, candidate := range []string{strconv.Itoa(1000 + n), strconv.Itoa(400 + n%100)} {
			if s.allows(ctx, database, table, c, typedValue(c, "$1"), candidate) {
				return candidate, true
			}
		}
		return "", false
	case "numeric", "float4", "float8":
		return "1", true
	case "bool":
		return boolean, true
	case "timestamptz", "timestamp":
		return "now()", true
	case "date":
		return "current_date", true
	case "uuid":
		return "gen_random_uuid()", true
	case "interval":
		return "interval '1 minute'", true
	case "inet", "cidr":
		return "'127.0.0.1'", true
	case "bytea":
		return `'\x00'::bytea`, true
	case "tsvector":
		return "''::tsvector", true
	case "xid8":
		return "pg_current_xact_id()", true
	}
	if strings.HasPrefix(udt, "_") {
		return fmt.Sprintf("'{}'::%s", sqlType(c)), true
	}
	if strings.EqualFold(c.DataType, "USER-DEFINED") {
		return fmt.Sprintf("(select e.enumlabel from pg_enum e where e.enumtypid = '%[1]s'::regtype order by e.enumsortorder limit 1)::%[1]s", udt), true
	}
	return "", false
}
