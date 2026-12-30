package main

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type ownedColumn struct {
	Name, DataType, UDTName string
	Nullable, HasDefault    bool
	Generated               bool
}

type schemaFK struct {
	Table, Ref string
	Cols, Refs []string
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
}

var checkLiteralRE = regexp.MustCompile(`'((?:[^']|'')*)'::`)

func readOwnedSchema(t *testing.T, ctx context.Context, database *store.Store) *ownedSchema {
	t.Helper()
	ids, err := readCopyIDSchema(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read the copy's schema of private rows: %v", err)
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
		if _, ok := s.cols[table]; !ok {
			s.tables = append(s.tables, table)
		}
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

func (s *ownedSchema) privateWhere(table, alias string, depth int) string {
	return s.privateWhereFrom(table, alias, depth, map[string]bool{})
}

func (s *ownedSchema) privateWhereFrom(table, alias string, depth int, seen map[string]bool) string {
	switch col := s.owner[table]; {
	case col != "" && s.issueOwner[table]:
		return fmt.Sprintf("exists (select 1 from issues i%d where i%d.key = %s.%s and i%d.project_key = any($1::text[]))", depth, depth, alias, quoteIdent(col), depth)
	case col != "":
		return fmt.Sprintf("%s.%s = any($1::text[])", alias, quoteIdent(col))
	case s.nodeOrTuples(table):
		return s.ids.private(table, alias, 0, nil)
	}
	seen = maps.Clone(seen)
	seen[table] = true
	var paths []string
	for i, f := range s.fks[table] {
		if seen[f.Ref] || !s.owned(f.Ref) {
			continue
		}
		next := fmt.Sprintf("p%d_%d", depth, i)
		on := make([]string, len(f.Cols))
		for j := range f.Cols {
			on[j] = fmt.Sprintf("%s.%s = %s.%s", next, quoteIdent(f.Refs[j]), alias, quoteIdent(f.Cols[j]))
		}
		paths = append(paths, fmt.Sprintf("exists (select 1 from %s %s where %s and %s)", quoteIdent(f.Ref), next, strings.Join(on, " and "), s.privateWhereFrom(f.Ref, next, depth+1, seen)))
	}
	if len(paths) == 0 {
		return "false"
	}
	return "(" + strings.Join(paths, " or ") + ")"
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
		for _, list := range [][]string{rule.TextCols, rule.MetaTextCols, slices.Sorted(maps.Keys(rule.KeptCols)), rule.KeyCols, rule.IDCols, rule.ActorCols, rule.TopicCols, rule.TargetCols, rule.UUIDCols, rule.RepoCols, rule.PKCols, {rule.ProjectKeyCol, rule.IssueKeyCol}} {
			for _, c := range list {
				if c != "" && s.column(table, c) == nil {
					t.Errorf("the copy rule of %s names %q, which is no column of it", table, c)
				}
			}
		}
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
}

func plantEveryOwnedTable(t *testing.T, ctx context.Context, database *store.Store, s *ownedSchema, private, keys []string, issueKey, marker, repo string) []plantedColumn {
	t.Helper()
	var out []plantedColumn
	fkReasons := map[string]string{}
	tables := s.keptOwnedTables()
	for n, table := range tables {
		if s.nodeOrTuples(table) {
			continue
		}
		rule := copyRules[table]
		where := s.privateWhere(table, "t", 0)
		var held int
		if err := database.Pool.QueryRow(ctx, fmt.Sprintf("select count(*) from %s t where %s", quoteIdent(table), where), private).Scan(&held); err != nil {
			t.Errorf("count the private rows of %s: %v", table, err)
			continue
		}
		ownRow := held == 0
		if ownRow {
			if err := insertPrivateRow(ctx, database, s, table, map[string]bool{}, private, issueKey, marker, repo, n); err != nil {
				t.Errorf("add a private row to %s: %v", table, err)
				continue
			}
		}
		fkOf := map[string]string{}
		for _, f := range s.fks[table] {
			for i, col := range f.Cols {
				fkOf[col] = f.Ref + "." + f.Refs[i]
			}
		}
		keyCols := append(slices.Clone(rule.KeyCols), rule.ProjectKeyCol, rule.IssueKeyCol, s.owner[table])
		var tied []plantedColumn
		for _, c := range s.cols[table] {
			p, derived := triggerPlantedColumn(table, c, keys, marker)
			col := quoteIdent(c.Name)
			switch {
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
				_, err := database.Pool.Exec(ctx, sql, private, repo)
				if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == "23514" {
					_, err = database.Pool.Exec(ctx, sql, private, repo+"-renamed")
				}
				if err != nil {
					t.Errorf("plant the private repository in %s.%s: %v\n%s", table, c.Name, err, sql)
				}
				p.held = fmt.Sprintf("strpos(lower(%s), %s) > 0", columnText(c), sqlLiteral(repo))
			case slices.Contains(keyCols, c.Name):
				key := issueKey
				if c.Name == rule.ProjectKeyCol || (c.Name == s.owner[table] && !s.issueOwner[table]) || strings.Contains(c.Name, "project") {
					key = keys[0]
				}
				p.held = fmt.Sprintf("%s ~ %s", columnText(c), sqlLiteral(copyPlantedKeyRE(keys)))
				if !s.allows(ctx, database, table, c, typedValue(c, "$1"), key) {
					p.held, p.reason = "", "a check refuses a private project's key: "+strings.Join(s.checks[table][c.Name], "; ")
					break
				}
				for _, filter := range []string{"%[1]s is not null", "not exists (select 1 from %[2]s t where %[3]s and (%[4]s))"} {
					sql := fmt.Sprintf("update %s t set %s = %s%s where %s and (%s is null or not (%s)) and ", quoteIdent(table), col, typedValue(c, "$2"), tiedSets(table, c.Name, typedValue(c, "$2")), where, columnText(c), p.held) +
						fmt.Sprintf(filter, columnText(c), quoteIdent(table), where, p.held)
					if _, err := database.Pool.Exec(ctx, sql, private, key); err != nil {
						t.Errorf("plant a private project's key in %s.%s: %v\n%s", table, c.Name, err, sql)
						break
					}
				}
			default:
				forms := shapedMarkers(ctx, database, table, c, marker)
				if !slices.ContainsFunc(forms, func(f markerForm) bool {
					return s.allows(ctx, database, table, c, typedValue(c, "$1"), f.value+markerSuffix(f.value)) || s.allows(ctx, database, table, c, typedValue(c, "$1"), f.value)
				}) {
					p.reason = "a check refuses each form of the marker: " + strings.Join(s.checks[table][c.Name], "; ")
					break
				}
				planted, err := plantColumn(ctx, database, s, table, c, where, private, marker, forms)
				p.held = tokenHeld(c, planted.token)
				if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == "23503" {
					err = nil
					if !ownRow {
						err = insertPrivateRow(ctx, database, s, table, map[string]bool{}, private, issueKey, marker, repo, n)
						ownRow = err == nil
					}
					if form, ok := s.insertedForm(ctx, database, table, c, marker); ok {
						p.held = tokenHeld(c, form.token)
					} else if err == nil {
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
						case s.owner[table] != c.Name && regexp.MustCompile(`\b`+regexp.QuoteMeta(s.owner[table])+`\b`).MatchString(def):
							p.held, p.reason, err = "", fmt.Sprintf("the check %s, which ties it to the row's owner (%s), refuses it in every row a project owns: %s", pgErr.ConstraintName, s.owner[table], def), nil
						}
					}
				}
				if err != nil {
					t.Errorf("plant the marker in %s.%s: %v", table, c.Name, err)
				}
			}
			out = append(out, p)
		}
		for _, p := range tied {
			var holding int
			err := database.Pool.QueryRow(ctx, fmt.Sprintf("select count(*) from %s t where %s and %s", quoteIdent(table), where, p.held), private).Scan(&holding)
			if err != nil || holding == 0 {
				t.Errorf("%s.%s: a trigger ties it to %s, and their planting left the marker in no private row of it (%v)", table, p.column, strings.Join(copyPlantTies[table][p.column].reads, ", "), err)
			}
		}
	}
	plantTriggerSources(t, ctx, database, s, private, issueKey, marker, repo)
	out = append(out, plantPrivateNodes(t, ctx, database, s, private, keys, issueKey, marker, len(tables))...)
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
		set  string
		args []any
		form markerForm
	}
	var attempts []attempt
	if forms[0].value == markerCandidates(marker, c.Name)[0] {
		attempts = append(attempts, attempt{set: addedValue(c, "t."+col), args: []any{private, marker}, form: markerForm{token: marker}})
	}
	for _, f := range forms {
		suffix := "left(md5(t.ctid::text), 8)"
		if f.value == strings.ToUpper(f.value) {
			suffix = "upper(" + suffix + ")"
		}
		if s.allows(ctx, database, table, c, typedValue(c, "$1"), f.value+markerSuffix(f.value)) {
			attempts = append(attempts, attempt{set: typedValue(c, "($2::text || "+suffix+")"), args: []any{private, f.value}, form: f})
		}
		if s.allows(ctx, database, table, c, typedValue(c, "$1"), f.value) {
			attempts = append(attempts, attempt{set: typedValue(c, "$2"), args: []any{private, f.value}, form: f})
		}
	}
	var last error
	for _, filter := range []string{" and t." + col + " is not null", ""} {
		for _, a := range attempts {
			sql := fmt.Sprintf("update %s t set %s = %s%s where %s%s", quoteIdent(table), col, a.set, tiedSets(table, c.Name, a.set), where, filter)
			tag, err := database.Pool.Exec(ctx, sql, a.args...)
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

func insertPrivateRow(ctx context.Context, database *store.Store, s *ownedSchema, table string, plain map[string]bool, private []string, issueKey, marker, repo string, n int) error {
	empty := maps.Clone(plain)
	for {
		var err error
		for _, boolean := range []string{"false", "true"} {
			if err = insertPrivateRowWith(ctx, database, s, table, empty, private, issueKey, marker, repo, n, boolean); err == nil {
				return nil
			}
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
				return err
			}
		}
		var pgErr *pgconn.PgError
		var def string
		if !errors.As(err, &pgErr) || database.Pool.QueryRow(ctx, `select pg_get_constraintdef(oid) from pg_constraint where conname = $1 and conrelid = $2::regclass`,
			pgErr.ConstraintName, table).Scan(&def) != nil {
			return err
		}
		added := false
		for _, leaves := range []func(ownedColumn) bool{
			func(c ownedColumn) bool { return c.Nullable },
			func(c ownedColumn) bool { return c.HasDefault },
		} {
			for _, c := range s.cols[table] {
				if leaves(c) && !empty[c.Name] && regexp.MustCompile(`\b`+regexp.QuoteMeta(c.Name)+`\b`).MatchString(def) {
					empty[c.Name], added = true, true
				}
			}
			if added {
				break
			}
		}
		if !added {
			return err
		}
	}
}

func insertPrivateRowWith(ctx context.Context, database *store.Store, s *ownedSchema, table string, plain map[string]bool, private []string, issueKey, marker, repo string, n int, boolean string) error {
	parent, hangs := s.parent[table]
	fkOf := map[string]schemaFK{}
	for _, f := range s.fks[table] {
		for _, c := range f.Cols {
			if _, ok := fkOf[c]; !ok {
				fkOf[c] = f
			}
		}
	}
	args := []any{private}
	param := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	var names, values []string
	for _, c := range s.cols[table] {
		if c.Generated {
			continue
		}
		f := fkOf[c.Name]
		var form markerForm
		marked := false
		if isTextBearingType(c.DataType, c.UDTName) && !plain[c.Name] {
			form, marked = s.insertedForm(ctx, database, table, c, marker)
		}
		var v string
		switch {
		case hangs && slices.Contains(parent.Cols, c.Name):
			v = "p." + quoteIdent(parent.Refs[slices.Index(parent.Cols, c.Name)])
		case f.Ref != "" && len(f.Cols) > 1 && !c.Nullable:
			v = pickReferenced(s, f, c.Name)
		case c.Name == "issue_key" || (c.Name == s.owner[table] && s.issueOwner[table]):
			v = param(issueKey) + "::text"
		case c.Name == s.owner[table] || c.Name == "project" || c.Name == "project_key":
			v = param(private[0]) + "::text"
		case f.Ref != "" && !c.Nullable:
			v = pickReferenced(s, f, c.Name)
		case f.Ref != "":
			continue
		case slices.Contains(copyRules[table].RepoCols, c.Name) && s.allows(ctx, database, table, c, typedValue(c, "$1"), repo):
			v = typedValue(c, param(repo))
		case marked:
			v = typedValue(c, param(form.value))
		case c.Nullable || c.HasDefault:
			continue
		default:
			var ok bool
			if v, ok = s.requiredValue(ctx, database, table, c, n, boolean, param); !ok {
				return fmt.Errorf("column %s (%s) is required, and the test has no value for it that its type and its checks allow", c.Name, c.UDTName)
			}
		}
		names = append(names, quoteIdent(c.Name))
		values = append(values, v)
	}
	sql := fmt.Sprintf("insert into %s (%s) select %s", quoteIdent(table), strings.Join(names, ", "), strings.Join(values, ", "))
	if hangs {
		sql += fmt.Sprintf(" from %s p where %s and $1::text[] is not null limit 1", quoteIdent(parent.Ref), s.privateWhere(parent.Ref, "p", 0))
	} else {
		sql += " where $1::text[] is not null"
	}
	tag, err := database.Pool.Exec(ctx, sql, args...)
	if err != nil {
		return fmt.Errorf("%w\n%s", err, sql)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("the insert added %d rows, want 1\n%s", tag.RowsAffected(), sql)
	}
	return nil
}

func pickReferenced(s *ownedSchema, f schemaFK, col string) string {
	pick := "true"
	if s.owned(f.Ref) {
		pick = s.privateWhere(f.Ref, "r", 10)
	}
	return fmt.Sprintf("(select r.%s from %s r where %s order by r.ctid desc limit 1)", quoteIdent(f.Refs[slices.Index(f.Cols, col)]), quoteIdent(f.Ref), pick)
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
		return fmt.Sprintf(`'{"kind":"user","id":"alice"}'::%s`, udt), true
	case "int2", "int4", "int8":
		return strconv.Itoa(1000 + n), true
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
	}
	if strings.HasPrefix(udt, "_") {
		return fmt.Sprintf("'{}'::%s", sqlType(c)), true
	}
	if strings.EqualFold(c.DataType, "USER-DEFINED") {
		return fmt.Sprintf("(select e.enumlabel from pg_enum e where e.enumtypid = '%[1]s'::regtype order by e.enumsortorder limit 1)::%[1]s", udt), true
	}
	return "", false
}
