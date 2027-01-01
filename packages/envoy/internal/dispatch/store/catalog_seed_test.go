package store

import (
	"context"
	"crypto/md5"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type catalogSeedEntry struct {
	rows    []map[string]string
	literal string
}

const seedCommitSHA = "'0123456789abcdef0123456789abcdef01234567'"

var catalogSeedValues = map[string]catalogSeedEntry{
	"artifact_version_forms": {
		rows: []map[string]string{
			{"text_form": "null", "delta_base": "null", "delta": "null", "text_sha256": "null", "text_length": "null", "schema_version": "1"},
			{"text_form": "2", "delta_base": "2", "delta": "'[[0, 1]]'", "text_sha256": "sha256(''::bytea)", "text_length": "1", "schema_version": "1"},
		},
	},
	"artifacts": {
		rows: []map[string]string{
			{"kind": "'doc'", "session_id": "null", "role": "'plan'"},
			{"kind": "'doc'", "project_key": "(select max(key) from projects)"},
		},
	},
	"ask_blocks": {
		rows: []map[string]string{
			{"removed_at": "null", "block_id": "'seed-1'",
				"node_id": "'ask/' || (select id::text from asks order by id::text limit 1) || '#seed-1'"},
			{"removed_at": "'2026-01-03 00:00:00+00'", "block_id": "'seed-2'",
				"node_id": "'ask/' || coalesce((select id::text from asks order by id::text offset 1 limit 1), (select id::text from asks order by id::text limit 1)) || '#seed-2'"},
		},
	},
	"ask_rewrites": {
		rows: []map[string]string{
			{"state": "'failed'"},
			{"state": "'rewriting'"},
		},
	},
	"asks": {
		rows: []map[string]string{
			{"handed_back_reply_id": "null", "artifact_id": "null", "answer": "null", "resolution": "null", "approval": "null"},
			{"handed_back_reply_id": "null", "artifact_id": "null", "issue_key": "(select max(key) from issues)"},
		},
	},
	"check_ins.interval_hours": {literal: "1"},
	"check_ins.state":          {literal: "'active'"},
	"check_results": {
		rows: []map[string]string{
			{"id": "'00000000-0000-4000-8000-000000000001'", "created_at": "'2026-01-01 00:00:00+00'"},
			{"id": "'00000000-0000-4000-8000-000000000002'", "created_at": "'2026-01-02 00:00:00+00'"},
		},
	},
	"check_result_supersessions": {
		rows: []map[string]string{
			{"later_result_id": "'00000000-0000-4000-8000-000000000002'"},
			{"later_result_id": "'00000000-0000-4000-8000-000000000001'"},
		},
	},
	"check_results.commit_sha":       {literal: seedCommitSHA},
	"check_results.role":             {literal: "'tester'"},
	"check_state_sets.head_sha":      {literal: seedCommitSHA},
	"check_state_serials.basis_owed": {literal: "'1'::xid8"},
	"check_state_serials.parent_verification_owed": {
		literal: "'1'::xid8",
	},
	"check_states.head_sha":           {literal: seedCommitSHA},
	"issue_role_holder_revisions.xid": {literal: "'1'::xid8"},
	"comment_blocks": {
		rows: []map[string]string{{"removed_at": "null"}, {"removed_at": "'2026-01-03 00:00:00+00'"}},
	},
	"comment_deliveries.state": {literal: "'sent'"},
	"comment_fallback_copies": {
		rows: []map[string]string{{"target": "null"}, {"session_id": "'seed-session'"}},
	},
	"comments": {
		rows: []map[string]string{
			{"artifact_id": "null", "turn": "'human'"},
			{"artifact_id": "(select id from artifacts order by id limit 1)"},
		},
	},
	"component_depends": {
		rows: []map[string]string{{"kind": "'build'"}, {}},
	},
	"delivery_run_jobs.conclusion": {literal: "'success'"},
	"delivery_runs.conclusion":     {literal: "'success'"},
	"deploys.commit_sha":           {literal: seedCommitSHA},
	"deploys.image_digest":         {literal: "'sha256:' || repeat('0', 64)"},
	"deploys.program":              {literal: "'dispatch'"},
	"deploys.source":               {literal: "'route'"},
	"design_gates.step":            {literal: "'spec'"},
	"doc_room_state.removed_at":    {literal: "null"},
	"going_runs.kind":              {literal: "'new_issue'"},
	"going_runs.level":             {literal: "'fast'"},
	"going_runs.line":              {literal: "'ask'"},
	"going_runs.mode":              {literal: "'ask'"},
	"going_runs.state":             {literal: "'queued'"},
	"handoffs.phase":               {literal: "'implement'"},
	"issue_links": {
		rows: []map[string]string{
			{"target_key": "(select max(key) from issues)"},
			{"target_key": "(select min(key) from issues)"},
		},
	},
	"issues": {
		rows: []map[string]string{{"key": "'SEEDA-1'"}, {"key": "'SEEDB-2'"}},
	},
	"item_person_mentions": {
		rows: []map[string]string{
			{"ask_id": "null", "message_id": "null"},
			{"message_id": "(select id from messages order by id limit 1)"},
		},
	},
	"legion_reads": {
		rows: []map[string]string{{"error": "null"}, {"error": "'seed error'"}},
	},
	"merge_bot_merges.refused_kind":                {literal: "'github_refused'"},
	"merge_bot_pull_request_claims.body_issue_key": {literal: "'ACME-1'"},
	"merge_bot_run_causes.verdict":                 {literal: "'leaves'"},
	"merge_bot_stagings.members":                   {literal: `'[{"number": 1, "head": "0123456789abcdef0123456789abcdef01234567"}]'`},
	"merge_window_stack_lending": {
		rows: []map[string]string{
			{"lender_pr": "101"},
			{"lender_pr": "102"},
		},
	},
	"message_blocks": {
		rows: []map[string]string{{"removed_at": "null"}, {"removed_at": "'2026-01-03 00:00:00+00'"}},
	},
	"message_deliveries": {
		rows: []map[string]string{
			{"accepted_as": "'user_turn'", "urgency": "'med'", "connected_only": "'connected_only'", "command_outcome": "'ran'"},
			{},
		},
	},
	"message_deliveries.state": {literal: "'sent'"},
	"near_copy_checks": {
		rows: []map[string]string{{"outcome": "'passed'", "reason": "null", "spec": "null", "read_stage": "'connect'"}},
	},
	"outbox_role_copy_expiries": {
		rows: []map[string]string{{"outcome": "'kept'"}, {}},
	},
	"post_body_history": {
		rows: []map[string]string{
			{"message_id": "null"},
			{"message_id": "(select id from messages order by id limit 1)"},
		},
	},
	"priority_members": {
		rows: []map[string]string{
			{"own": "true", "inherited": "false"},
			{"own": "false", "inherited": "true"},
		},
	},
	"project_privacy_preparations.revision": {literal: "1"},
	"project_rank_orders.rank_order":        {literal: "'priority_first'"},
	"projects": {
		rows: []map[string]string{{"key": "'SEEDA'"}, {"key": "'SEEDB'"}},
	},
	"request_keys": {
		rows: []map[string]string{{"leased_at": "null"}, {}},
	},
	"route_roster": {
		rows: []map[string]string{{"sessions": "'[]'"}},
	},
	"search_term_totals.snapshot":      {literal: "pg_current_snapshot()"},
	"search_text_versions.body_from":   {literal: "'row'"},
	"search_upkeep_enqueues.write_xid": {literal: "pg_current_xact_id()"},
	"spec_check_results.commit_sha":    {literal: seedCommitSHA},
	"spec_check_run_reads": {
		rows: []map[string]string{
			{"outcome": "'refused'", "reason_code": "'SEED_REFUSED'", "reason": "'seed'", "results": "0"},
			{"outcome": "'recorded'"},
		},
	},
	"spec_check_run_reads.head_sha":       {literal: seedCommitSHA},
	"workflow_run_report_refusals.status": {literal: "409"},
	"workflow_run_reports": {
		rows: []map[string]string{{"state": "'accepted'", "reason": "''"}, {"state": "'returned'", "reason": "'seed refusal'"}},
	},
	"workflow_nodes.kind":        {literal: "'plan'"},
	"graph_nodes.kind":           {literal: "'person'"},
	"graph_nodes.supertag":       {literal: "'person'"},
	"graph_nodes.visibility":     {literal: "'project'"},
	"graph_nodes.state":          {literal: "'live'"},
	"graph_nodes.made_by":        {literal: `'{"kind":"user","id":"alice"}'`},
	"graph_nodes.project_key":    {literal: "null"},
	"graph_tuples.from_kind":     {literal: "(select kind from graph_nodes order by kind, id limit 1)"},
	"graph_tuples.from_id":       {literal: "(select id from graph_nodes order by kind, id limit 1)"},
	"graph_tuples.to_kind":       {literal: "(select kind from graph_nodes order by kind, id limit 1)"},
	"graph_tuples.to_id":         {literal: "(select id from graph_nodes order by kind, id limit 1)"},
	"graph_tuples.kind":          {literal: "'mentions'"},
	"graph_tuples.who":           {literal: `'{"kind":"user","id":"alice"}'`},
	"workflow_nodes.supertag":    {literal: "'plan'"},
	"workflow_nodes.visibility":  {literal: "'project'"},
	"workflow_nodes.state":       {literal: "'live'"},
	"workflow_nodes.made_by":     {literal: `'{"kind":"user","id":"alice"}'`},
	"workflow_tuples.from_kind":  {literal: "'step'"},
	"workflow_tuples.from_id":    {literal: "(select id from workflow_nodes order by kind, id limit 1)"},
	"workflow_tuples.to_kind":    {literal: "'value'"},
	"workflow_tuples.to_id":      {literal: "'implementer'"},
	"workflow_tuples.kind":       {literal: "'role'"},
	"workflow_tuples.who":        {literal: `'{"kind":"user","id":"alice"}'`},
	"priority_members.issue_key": {literal: "(select key from issues order by key limit 1)"},
	"priority_nodes.kind":        {literal: "'priority'"},
	"priority_nodes.supertag":    {literal: "'priority'"},
	"priority_nodes.visibility":  {literal: "'project'"},
	"priority_nodes.state":       {literal: "'live'"},
	"priority_nodes.made_by":     {literal: `'{"kind":"user","id":"alice"}'`},
	"priority_tuples.from_kind":  {literal: "'priority'"},
	"priority_tuples.from_id":    {literal: "coalesce((select id from priority_nodes order by id limit 1), 'seed-priority')"},
	"priority_tuples.to_kind":    {literal: "'value'"},
	"priority_tuples.to_id":      {literal: "'Seed priority title'"},
	"priority_tuples.kind":       {literal: "'title'"},
	"priority_tuples.who":        {literal: `'{"kind":"user","id":"alice"}'`},
	"refs.from_kind":             {literal: "'comment'"},
	"refs.from_id":               {literal: "(select id::text from comments order by id limit 1)"},
	"refs.to_kind":               {literal: "'issue'"},
	"refs.to_id":                 {literal: "(select key from issues order by key limit 1)"},
	"block_refs.to_kind":         {literal: "'issue'"},
	"block_refs.to_id":           {literal: "(select key from issues order by key limit 1)"},
	"ask_block_refs.to_kind":     {literal: "'issue'"},
	"ask_block_refs.to_id":       {literal: "(select key from issues order by key limit 1)"},
	"comment_block_refs.to_kind": {literal: "'issue'"},
	"comment_block_refs.to_id":   {literal: "(select key from issues order by key limit 1)"},
	"message_block_refs.to_kind": {literal: "'issue'"},
	"message_block_refs.to_id":   {literal: "(select key from issues order by key limit 1)"},
}

type seedTable struct {
	name      string
	columns   []seedColumn
	keys      []seedForeignKey
	triggered bool
}

type seedColumn struct {
	name               string
	notNull            bool
	filled             bool
	typeName, category string
	sqlType            string
	maxLength, typmod  int
	listed             []string
}

type seedForeignKey struct {
	name, parent           string
	columns, parentColumns []string
}

var seedEpoch = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

func seedTables(ctx context.Context, conn *pgx.Conn) (map[string]*seedTable, error) {
	read, err := conn.Query(ctx, `select c.oid::regclass::text, a.attname::text, a.attnotnull,
			a.atthasdef or a.attidentity <> '' or a.attgenerated <> '',
			t.typname::text, t.typcategory::text, format_type(a.atttypid, a.atttypmod),
			coalesce(i.character_maximum_length::int, 0), a.atttypmod
		from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		join pg_type t on t.oid = a.atttypid
		left join information_schema.columns i
			on i.table_schema = n.nspname and i.table_name = c.relname and i.column_name = a.attname
		where c.relkind in ('r', 'p') and n.nspname <> 'information_schema' and n.nspname !~ '^pg_'
		order by c.oid::regclass::text, a.attnum`)
	if err != nil {
		return nil, fmt.Errorf("read the columns of the tables to seed: %w", err)
	}
	tables := map[string]*seedTable{}
	var table string
	var column seedColumn
	if _, err := pgx.ForEachRow(read, []any{&table, &column.name, &column.notNull, &column.filled,
		&column.typeName, &column.category, &column.sqlType, &column.maxLength, &column.typmod}, func() error {
		if table == versionTable {
			return nil
		}
		if tables[table] == nil {
			tables[table] = &seedTable{name: table}
		}
		tables[table].columns = append(tables[table].columns, column)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the columns of the tables to seed: %w", err)
	}
	keys, err := conn.Query(ctx, `select c.conname::text, c.conrelid::regclass::text, c.confrelid::regclass::text,
			array(select a.attname::text from unnest(c.conkey) with ordinality k(attnum, at)
				join pg_attribute a on a.attrelid = c.conrelid and a.attnum = k.attnum order by k.at),
			array(select a.attname::text from unnest(c.confkey) with ordinality k(attnum, at)
				join pg_attribute a on a.attrelid = c.confrelid and a.attnum = k.attnum order by k.at)
		from pg_constraint c where c.contype = 'f'
		order by c.conname`)
	if err != nil {
		return nil, fmt.Errorf("read the foreign keys of the tables to seed: %w", err)
	}
	var key seedForeignKey
	if _, err := pgx.ForEachRow(keys, []any{&key.name, &table, &key.parent, &key.columns, &key.parentColumns}, func() error {
		if tables[table] != nil {
			tables[table].keys = append(tables[table].keys, key)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the foreign keys of the tables to seed: %w", err)
	}
	triggers, err := conn.Query(ctx, `select distinct tgrelid::regclass::text from pg_trigger
		where not tgisinternal and tgtype::int & 4 <> 0`)
	if err != nil {
		return nil, fmt.Errorf("read the insert triggers of the tables to seed: %w", err)
	}
	if _, err := pgx.ForEachRow(triggers, []any{&table}, func() error {
		if tables[table] != nil {
			tables[table].triggered = true
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the insert triggers of the tables to seed: %w", err)
	}
	checks, err := conn.Query(ctx, `select c.conrelid::regclass::text, a.attname::text, quote_ident(a.attname), pg_get_expr(c.conbin, c.conrelid)
		from pg_constraint c
		join pg_attribute a on a.attrelid = c.conrelid and a.attnum = c.conkey[1]
		where c.contype = 'c' and cardinality(c.conkey) = 1
		order by c.conname`)
	if err != nil {
		return nil, fmt.Errorf("read the check constraints of the tables to seed: %w", err)
	}
	var name, quoted, expression string
	if _, err := pgx.ForEachRow(checks, []any{&table, &name, &quoted, &expression}, func() error {
		listed, ok := checkListed(quoted, expression)
		if !ok || tables[table] == nil {
			return nil
		}
		for i := range tables[table].columns {
			column := &tables[table].columns[i]
			if column.name != name || (column.typeName != "text" && column.typeName != "varchar") {
				continue
			}
			if column.maxLength > 0 {
				listed = slices.DeleteFunc(listed, func(value string) bool { return len([]rune(value)) > column.maxLength })
			}
			if column.listed == nil {
				column.listed = listed
			} else {
				column.listed = slices.DeleteFunc(column.listed, func(value string) bool { return !slices.Contains(listed, value) })
			}
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the check constraints of the tables to seed: %w", err)
	}
	return tables, nil
}

func checkListed(column, expression string) ([]string, bool) {
	const literal = `'(?:[^']|'')*'::(?:text|character varying(?:\(\d+\))?)`
	list := literal + `(?:, ` + literal + `)*`
	subject := `(?:` + regexp.QuoteMeta(column) + `|\(` + regexp.QuoteMeta(column) + `\)::text)`
	form := regexp.MustCompile(`^\(` + subject + ` = (` + literal + `|ANY \((?:ARRAY\[` + list + `\]|\(ARRAY\[` + list + `\]\)::text\[\])\))\)$`)
	match := form.FindStringSubmatch(expression)
	if match == nil {
		return nil, false
	}
	var listed []string
	for _, quotedValue := range regexp.MustCompile(`'((?:[^']|'')*)'`).FindAllStringSubmatch(match[1], -1) {
		listed = append(listed, strings.ReplaceAll(quotedValue[1], "''", "'"))
	}
	return listed, true
}

func seedEntryRows(table string) ([]map[string]string, bool) {
	entry, ok := catalogSeedValues[table]
	if !ok || entry.rows == nil {
		return nil, false
	}
	return entry.rows, true
}

func seedEntryValue(table, column string, row map[string]string) (string, bool) {
	if literal, ok := row[column]; ok {
		return literal, true
	}
	if entry, ok := catalogSeedValues[table+"."+column]; ok && entry.rows == nil {
		return entry.literal, true
	}
	return "", false
}

func seedWritesKey(table *seedTable, key seedForeignKey) bool {
	rows, ok := seedEntryRows(table.name)
	if !ok {
		rows = []map[string]string{nil}
	}
	for _, row := range rows {
		for _, column := range key.columns {
			if _, given := seedEntryValue(table.name, column, row); !given {
				return true
			}
		}
	}
	return false
}

var seedLiteralReads = regexp.MustCompile(`\bfrom (\w+)\b`)

func seedReads(table string) []string {
	var reads []string
	for name, entry := range catalogSeedValues {
		if owner, _, _ := strings.Cut(name, "."); owner != table {
			continue
		}
		for _, row := range append([]map[string]string{{"": entry.literal}}, entry.rows...) {
			for _, literal := range row {
				for _, read := range seedLiteralReads.FindAllStringSubmatch(literal, -1) {
					reads = append(reads, read[1])
				}
			}
		}
	}
	return reads
}

func seedOrder(tables map[string]*seedTable) ([]*seedTable, error) {
	parents := map[string][]string{}
	for name, table := range tables {
		for _, read := range seedReads(name) {
			if read != name && tables[read] != nil {
				parents[name] = append(parents[name], read)
			}
		}
		for _, key := range table.keys {
			if key.parent != name && tables[key.parent] != nil && seedWritesKey(table, key) {
				parents[name] = append(parents[name], key.parent)
			}
		}
	}
	needed := map[string]bool{}
	var next []string
	for name, table := range tables {
		if table.triggered {
			next = append(next, parents[name]...)
		}
	}
	for len(next) > 0 {
		name := next[len(next)-1]
		next = next[:len(next)-1]
		if !needed[name] {
			needed[name] = true
			next = append(next, parents[name]...)
		}
	}
	tier := func(name string) int {
		switch {
		case tables[name].triggered:
			return 0
		case needed[name]:
			return 1
		default:
			return 2
		}
	}
	placed := map[string]bool{}
	var order []*seedTable
	for len(order) < len(tables) {
		ready := ""
		for _, name := range slices.Sorted(maps.Keys(tables)) {
			if placed[name] || slices.ContainsFunc(parents[name], func(parent string) bool { return !placed[parent] }) {
				continue
			}
			if ready == "" || tier(name) < tier(ready) {
				ready = name
			}
		}
		if ready == "" {
			var cycle []string
			for _, name := range slices.Sorted(maps.Keys(tables)) {
				if !placed[name] && reachesItself(name, parents, placed) {
					cycle = append(cycle, name)
				}
			}
			return nil, fmt.Errorf("the foreign keys of %s, or the tables their seed reads, form a cycle, so no one of them can be written first: give one of them a table entry in catalogSeedValues whose rows set the key that closes the cycle",
				strings.Join(cycle, ", "))
		}
		placed[ready] = true
		order = append(order, tables[ready])
	}
	return order, nil
}

func reachesItself(table string, parents map[string][]string, placed map[string]bool) bool {
	seen := map[string]bool{}
	next := slices.Clone(parents[table])
	for len(next) > 0 {
		parent := next[len(next)-1]
		next = next[:len(next)-1]
		if parent == table {
			return true
		}
		if placed[parent] || seen[parent] {
			continue
		}
		seen[parent] = true
		next = append(next, parents[parent]...)
	}
	return false
}

func parentKeys(ctx context.Context, conn *pgx.Conn, key seedForeignKey) ([][]string, error) {
	texts := make([]string, len(key.parentColumns))
	set := make([]string, len(key.parentColumns))
	for i, column := range key.parentColumns {
		quoted := pgx.Identifier{column}.Sanitize()
		texts[i] = quoted + "::text"
		set[i] = quoted + " is not null"
	}
	read, err := conn.Query(ctx, "select array["+strings.Join(texts, ", ")+"] from "+key.parent+
		" where "+strings.Join(set, " and ")+" order by 1 limit 2")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(read, pgx.RowTo[[]string])
}

func seedInsert(table *seedTable, row map[string]string, ordinal int, parentRows map[string][][]string) (string, []any, error) {
	var columns, values []string
	var args []any
	value := func(column seedColumn, text string) {
		args = append(args, text)
		columns = append(columns, pgx.Identifier{column.name}.Sanitize())
		values = append(values, fmt.Sprintf("$%d::text::%s", len(args), column.sqlType))
	}
	for _, column := range table.columns {
		if literal, ok := seedEntryValue(table.name, column.name, row); ok {
			columns = append(columns, pgx.Identifier{column.name}.Sanitize())
			values = append(values, literal)
			continue
		}
		if column.filled || (!column.notNull && ordinal > 1) {
			continue
		}
		key, ok := seedKeyOf(table, column.name)
		if ok && key.parent == table.name {
			if column.notNull {
				return "", nil, fmt.Errorf("its key %s refers to the table itself through the NOT NULL column %s: give the table an entry in catalogSeedValues whose rows set it",
					key.name, column.name)
			}
			continue
		}
		if ok {
			parents := parentRows[key.name]
			if len(parents) == 0 {
				if column.notNull {
					return "", nil, fmt.Errorf("its key %s needs a row of %s, which holds none", key.name, key.parent)
				}
				continue
			}
			value(column, parents[min(ordinal, len(parents))-1][slices.Index(key.columns, column.name)])
			continue
		}
		if len(column.listed) > 0 {
			value(column, column.listed[0])
			continue
		}
		text, err := seedTypeValue(table.name, column, ordinal)
		if err != nil {
			return "", nil, err
		}
		value(column, text)
	}
	if len(columns) == 0 {
		return "insert into " + table.name + " default values", nil, nil
	}
	return "insert into " + table.name + " (" + strings.Join(columns, ", ") + ") values (" + strings.Join(values, ", ") + ")", args, nil
}

func seedKeyOf(table *seedTable, column string) (seedForeignKey, bool) {
	for _, key := range table.keys {
		if slices.Contains(key.columns, column) {
			return key, true
		}
	}
	return seedForeignKey{}, false
}

func seedTypeValue(table string, column seedColumn, ordinal int) (string, error) {
	text := fmt.Sprintf("%s.%s %d", table, column.name, ordinal)
	if column.category == "A" {
		return "{}", nil
	}
	switch column.typeName {
	case "int2", "int4", "int8", "numeric", "float4", "float8":
		return strconv.Itoa(ordinal), nil
	case "text", "varchar", "bpchar", "bytea", "tsvector":
		if runes := []rune(text); column.maxLength > 0 && len(runes) > column.maxLength {
			text = string(runes[:column.maxLength])
		}
		return text, nil
	case "bool":
		return strconv.FormatBool(ordinal%2 == 1), nil
	case "uuid":
		sum := md5.Sum([]byte(text))
		return fmt.Sprintf("%x-%x-%x-%x-%x", sum[0:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16]), nil
	case "timestamptz", "timestamp":
		return seedEpoch.AddDate(0, 0, ordinal).Format("2006-01-02 15:04:05-07:00"), nil
	case "date":
		return seedEpoch.AddDate(0, 0, ordinal).Format(time.DateOnly), nil
	case "jsonb", "json":
		return fmt.Sprintf(`{"seed": %d}`, ordinal), nil
	case "vector", "halfvec":
		if column.typmod <= 0 {
			return "", fmt.Errorf("%s.%s is a vector with no width, which the seed cannot fill with zeros: give it an entry in catalogSeedValues", table, column.name)
		}
		return "[" + strings.TrimSuffix(strings.Repeat("0,", column.typmod), ",") + "]", nil
	}
	return "", fmt.Errorf("%s.%s is of type %s, which the seed has no value for: give the column an entry in catalogSeedValues", table, column.name, column.sqlType)
}
