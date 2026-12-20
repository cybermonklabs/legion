package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ownedColumn is one column of a public base table, as the private-text census reads it.
type ownedColumn struct {
	Name, DataType, UDTName string
	Nullable, HasDefault    bool
	Generated               bool
}

// schemaFK is one foreign key: Table's Cols name Ref's Refs, pair by pair.
type schemaFK struct {
	Table, Ref string
	Cols, Refs []string
}

// ownedSchema is the public schema read for TestNoTextOfAPrivateProjectSurvivesTheCopy: which
// tables a project owns, and how a private project's rows of each are selected. A table is owned
// where a column names its project (project, project_key) or its issue (issue_key), where it is
// projects itself, or where a foreign key names an owned table, so a table a migration adds is
// owned the day it names a project or hangs off a project's rows, whatever copyRules says.
type ownedSchema struct {
	tables []string
	cols   map[string][]ownedColumn
	fks    map[string][]schemaFK
	owner  map[string]string
	parent map[string]schemaFK
	// checks holds each one-column check's expression, and literals the quoted literals in them,
	// by table and column.
	checks   map[string]map[string][]string
	literals map[string]map[string][]string
}

var checkLiteralRE = regexp.MustCompile(`'((?:[^']|'')*)'::`)

func readOwnedSchema(t *testing.T, ctx context.Context, database *store.Store) *ownedSchema {
	t.Helper()
	s := &ownedSchema{
		cols:     map[string][]ownedColumn{},
		fks:      map[string][]schemaFK{},
		owner:    map[string]string{},
		parent:   map[string]schemaFK{},
		checks:   map[string]map[string][]string{},
		literals: map[string]map[string][]string{},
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

	s.owner["projects"] = "key"
	for _, table := range s.tables {
		if table == "projects" {
			continue
		}
		for _, name := range []string{"project", "project_key", "issue_key"} {
			if s.column(table, name) != nil {
				s.owner[table] = name
				break
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, table := range s.tables {
			if s.owned(table) {
				continue
			}
			for _, f := range s.fks[table] {
				if f.Ref != table && s.owned(f.Ref) {
					s.parent[table] = f
					changed = true
					break
				}
			}
		}
	}
	return s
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
	if s.owner[table] != "" {
		return true
	}
	_, ok := s.parent[table]
	return ok
}

// privateWhere selects, with alias the table's alias and $1::text[] the private project keys, the
// rows of table a private project owns: through the column that names its project or issue, or
// through any of its foreign keys that names a private row of an owned table.
func (s *ownedSchema) privateWhere(table, alias string, depth int) string {
	return s.privateWhereFrom(table, alias, depth, map[string]bool{})
}

func (s *ownedSchema) privateWhereFrom(table, alias string, depth int, seen map[string]bool) string {
	switch col := s.owner[table]; col {
	case "key", "project", "project_key":
		return fmt.Sprintf("%s.%s = any($1::text[])", alias, quoteIdent(col))
	case "issue_key":
		return fmt.Sprintf("exists (select 1 from issues i%d where i%d.key = %s.issue_key and i%d.project_key = any($1::text[]))", depth, depth, alias, depth)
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

// keptOwnedTables is every owned table whose rows the copy keeps (replicate or global; it empties
// omit and cache tables), each after every other one its foreign keys name, so a row added to it
// can name theirs.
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
			next = 0 // a cycle of foreign keys: take the first by name
		}
		placed[left[next]] = true
		out = append(out, left[next])
		left = slices.Delete(left, next, next+1)
	}
	return out
}

// holdsNoProjectText is the set of rule's columns the rule names as holding no project's prose:
// keys, identifiers, structural metadata and repository names, which the repository rule replaces.
func holdsNoProjectText(rule copyTableRule) map[string]bool {
	out := map[string]bool{}
	for _, list := range [][]string{rule.MetaTextCols, rule.KeyCols, rule.IDCols, rule.UUIDCols, rule.RepoCols, {rule.ProjectKeyCol, rule.IssueKeyCol}} {
		for _, c := range list {
			if c != "" {
				out[c] = true
			}
		}
	}
	return out
}

// censusOfPrivateText fails for each column of a kept owned table that can hold a private
// project's text and that the copy neither replaces (TextCols, under a selection of the private
// rows and the table's key) nor its rule names as holding no project text, and for each name of a
// rule that is no column of its table.
func censusOfPrivateText(t *testing.T, s *ownedSchema) {
	t.Helper()
	for _, table := range s.keptOwnedTables() {
		rule := copyRules[table]
		plain := holdsNoProjectText(rule)
		for _, list := range [][]string{rule.TextCols, rule.MetaTextCols, rule.KeyCols, rule.IDCols, rule.UUIDCols, rule.RepoCols, rule.PKCols, {rule.ProjectKeyCol, rule.IssueKeyCol}} {
			for _, c := range list {
				if c != "" && s.column(table, c) == nil {
					t.Errorf("the copy rule of %s names %q, which is no column of it", table, c)
				}
			}
		}
		for _, c := range s.cols[table] {
			if !isTextBearingType(c.DataType, c.UDTName) || plain[c.Name] || slices.Contains(rule.TextCols, c.Name) {
				continue
			}
			t.Errorf("%s holds a project's rows, and its column %s (%s) can hold a private project's text: name it in the copy rule's TextCols, so the copy replaces it, or as holding no project prose (MetaTextCols, KeyCols, IDCols, UUIDCols, RepoCols, ProjectKeyCol, IssueKeyCol)", table, c.Name, c.UDTName)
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

// plantEveryOwnedTable writes marker into every column of every kept owned table that the copy
// must replace for a private project (each text-bearing column its rule does not name as holding
// no project text), and the private repository repo, which holds the marker too, into each column
// that holds a repository (RepoCols), identifier and metadata columns among them, in the private
// rows the table holds; where it holds none, it first adds one that hangs off private rows, so no
// owned table goes unplanted.
func plantEveryOwnedTable(t *testing.T, ctx context.Context, database *store.Store, s *ownedSchema, private []string, issueKey, marker, repo string) {
	t.Helper()
	for n, table := range s.keptOwnedTables() {
		rule := copyRules[table]
		plain := holdsNoProjectText(rule)
		var planted, repos []ownedColumn
		for _, c := range s.cols[table] {
			switch {
			case c.Generated || !isTextBearingType(c.DataType, c.UDTName):
			case slices.Contains(rule.RepoCols, c.Name):
				repos = append(repos, c)
			case !plain[c.Name]:
				planted = append(planted, c)
			}
		}
		if len(planted)+len(repos) == 0 {
			continue
		}
		where := s.privateWhere(table, "t", 0)
		var held int
		if err := database.Pool.QueryRow(ctx, fmt.Sprintf("select count(*) from %s t where %s", quoteIdent(table), where), private).Scan(&held); err != nil {
			t.Errorf("count the private rows of %s: %v", table, err)
			continue
		}
		if held == 0 {
			if err := insertPrivateRow(ctx, database, s, table, plain, private, issueKey, marker, repo, n); err != nil {
				t.Errorf("add a private row to %s: %v", table, err)
				continue
			}
		}
		for _, c := range planted {
			if err := plantColumn(ctx, database, s, table, c, where, private, marker); err != nil {
				t.Errorf("plant the marker in %s.%s: %v", table, c.Name, err)
			}
		}
		// A value that names the repository already, as a URL of it does, keeps its form. A check
		// across columns that refuses the repository in a second column of one row (repo_projects'
		// renamed_to <> repo) gets the name the repository was renamed from, which the private
		// project's row names too.
		for _, c := range repos {
			col := quoteIdent(c.Name)
			sql := fmt.Sprintf("update %s t set %s = %s where %s and (t.%s is null or strpos(lower(t.%s::text), $2) = 0)", quoteIdent(table), col, typedValue(c, "$2"), where, col, col)
			_, err := database.Pool.Exec(ctx, sql, private, repo)
			if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == "23514" {
				_, err = database.Pool.Exec(ctx, sql, private, repo+"-renamed")
			}
			if err != nil {
				t.Errorf("plant the private repository in %s.%s: %v\n%s", table, c.Name, err, sql)
			}
		}
	}
}

// plantPrivateValueTuples adds, in every tuple table a rule names the node table of
// (ValueTuplesOf), a value tuple holding marker to each private node: each node of a private
// project, where the node table names projects, and each whose visibility is 'author'. A node
// table that holds no private node first gets an author-only node, so every tuple table holds a
// private value. It answers how many tuples it added to each table.
func plantPrivateValueTuples(t *testing.T, ctx context.Context, database *store.Store, s *ownedSchema, private []string, marker string) map[string]int64 {
	t.Helper()
	added := map[string]int64{}
	for _, table := range slices.Sorted(maps.Keys(copyRules)) {
		nodes := copyRules[table].ValueTuplesOf
		if nodes == "" {
			continue
		}
		owner := `($1::text[] is not null and n.visibility = 'author')`
		if s.column(nodes, "project_key") != nil {
			owner = `(n.project_key = any($1::text[]) or n.visibility = 'author')`
		}
		var held bool
		if err := database.Pool.QueryRow(ctx, fmt.Sprintf(`select exists (select 1 from %s n where %s)`, quoteIdent(nodes), owner), private).Scan(&held); err != nil {
			t.Errorf("read the private nodes of %s: %v", nodes, err)
			continue
		}
		if !held {
			if _, err := database.Pool.Exec(ctx, fmt.Sprintf(`
				insert into %s (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				values ('planted', 'author-only', 'planted', 'author', 'live', now(), '{"kind":"user","id":"alice"}', 0)`, quoteIdent(nodes))); err != nil {
				t.Errorf("add an author-only node to %s: %v", nodes, err)
				continue
			}
		}
		tag, err := database.Pool.Exec(ctx, fmt.Sprintf(`
			insert into %s (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select n.kind, n.id, 'planted_note', 'value', 'planted ' || $2::text || ' ' || n.id, now(), coalesce(n.made_by, '{"kind":"user","id":"alice"}'::jsonb), 0, true
			from %s n where %s`, quoteIdent(table), quoteIdent(nodes), owner), private, marker)
		if err != nil {
			t.Errorf("add a private value tuple to %s: %v", table, err)
			continue
		}
		added[table] = tag.RowsAffected()
	}
	return added
}

// plantColumn writes marker into column c of table's private rows: it adds the marker to each
// value, or failing that replaces the value with one that holds the marker and that the column's
// checks allow; rows that hold a value go first, so a check tying the column to another one holds.
func plantColumn(ctx context.Context, database *store.Store, s *ownedSchema, table string, c ownedColumn, where string, private []string, marker string) error {
	col := quoteIdent(c.Name)
	type attempt struct {
		set  string
		args []any
	}
	attempts := []attempt{{set: addedValue(c, "t."+col), args: []any{private, marker}}}
	for _, candidate := range markerCandidates(marker, c.Name) {
		if s.allows(ctx, database, table, c, typedValue(c, "$1"), candidate) {
			attempts = append(attempts, attempt{set: typedValue(c, "$2"), args: []any{private, candidate}})
		}
	}
	var last error
	for _, filter := range []string{" and t." + col + " is not null", ""} {
		for _, a := range attempts {
			sql := fmt.Sprintf("update %s t set %s = %s where %s%s", quoteIdent(table), col, a.set, where, filter)
			tag, err := database.Pool.Exec(ctx, sql, a.args...)
			if err != nil {
				last = fmt.Errorf("%w\n%s", err, sql)
				continue
			}
			if tag.RowsAffected() > 0 {
				return nil
			}
		}
	}
	if last == nil {
		last = errors.New("the table holds no private row")
	}
	return last
}

// markerCandidates are the values that carry marker in column col, plain and in lower case for a
// column whose checks refuse the first; each names its column, so two columns of a row differ.
func markerCandidates(marker, col string) []string {
	return []string{"planted " + marker + " " + col, "planted-" + strings.ToLower(marker) + "-" + col}
}

// addedValue is the SQL value that keeps current's text and adds $2 (the marker) to it, unique per
// row, in column c's type.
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

// typedValue is the SQL value of column c's type that holds the text parameter param.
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

// allows reports whether each one-column check of table's column c holds for value, the SQL value
// that reads its text from $1.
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

// insertPrivateRow adds one row to table that a private project owns: the columns of the foreign
// key it hangs off take a private row's, the columns that name an issue or a project take the
// private ones, each repository column (RepoCols) the private repository repo, each other required
// column a value its type and its checks allow, and each column the copy must replace carries the
// marker. Where a check across columns refuses the row with false in each required boolean, it is
// added with true.
func insertPrivateRow(ctx context.Context, database *store.Store, s *ownedSchema, table string, plain map[string]bool, private []string, issueKey, marker, repo string, n int) error {
	var err error
	for _, boolean := range []string{"false", "true"} {
		if err = insertPrivateRowWith(ctx, database, s, table, plain, private, issueKey, marker, repo, n, boolean); err == nil {
			return nil
		}
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			return err
		}
	}
	return err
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
		var v string
		switch {
		case hangs && slices.Contains(parent.Cols, c.Name):
			v = "p." + quoteIdent(parent.Refs[slices.Index(parent.Cols, c.Name)])
		case f.Ref != "" && len(f.Cols) > 1 && !c.Nullable:
			v = pickReferenced(s, f, c.Name)
		case c.Name == "issue_key":
			v = param(issueKey) + "::text"
		case c.Name == s.owner[table] || c.Name == "project" || c.Name == "project_key":
			v = param(private[0]) + "::text"
		case f.Ref != "" && !c.Nullable:
			v = pickReferenced(s, f, c.Name)
		case slices.Contains(copyRules[table].RepoCols, c.Name) && s.allows(ctx, database, table, c, typedValue(c, "$1"), repo):
			v = typedValue(c, param(repo))
		case isTextBearingType(c.DataType, c.UDTName) && !plain[c.Name]:
			var found bool
			for _, candidate := range markerCandidates(marker, c.Name) {
				if s.allows(ctx, database, table, c, typedValue(c, "$1"), candidate) {
					v, found = typedValue(c, param(candidate)), true
					break
				}
			}
			if !found {
				return fmt.Errorf("the checks of column %s refuse each value that holds the marker", c.Name)
			}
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
	// $1, the private project keys, is named by every statement, so its type is known when no
	// selection names it.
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

// pickReferenced is the SQL value of column col of a row that foreign key f names: a private row
// where f names an owned table, else any row; the newest, so two keys of one table that must
// differ name different rows where the table holds two.
func pickReferenced(s *ownedSchema, f schemaFK, col string) string {
	pick := "true"
	if s.owned(f.Ref) {
		pick = s.privateWhere(f.Ref, "r", 10)
	}
	return fmt.Sprintf("(select r.%s from %s r where %s order by r.ctid desc limit 1)", quoteIdent(f.Refs[slices.Index(f.Cols, col)]), quoteIdent(f.Ref), pick)
}

// requiredValue is a value of c's type for row n that each one-column check of c allows; boolean
// is the value of a boolean.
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
