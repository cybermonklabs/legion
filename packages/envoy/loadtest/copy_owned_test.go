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
// tables hold private rows, by the copy's own definition (copyIDSchema.holdsPrivateRows), and
// how a private project's rows of each are selected: through the column that names a row's
// project or issue, a foreign key that names such a table's private row, or, for a node or a
// tuple table, the copy's selection of a private node (privateNodeWhere).
type ownedSchema struct {
	tables []string
	cols   map[string][]ownedColumn
	fks    map[string][]schemaFK
	ids    *copyIDSchema
	// owner is the column that names each table's project or, where issueOwner says so, issue.
	owner      map[string]string
	issueOwner map[string]bool
	parent     map[string]schemaFK
	// checks holds each one-column check's expression, and literals the quoted literals in them,
	// by table and column.
	checks   map[string]map[string][]string
	literals map[string]map[string][]string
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

// nodeOrTuples reports whether table is a node table a rule names (ValueTuplesOf) or the tuple
// table of one, whose private rows are its private nodes and their tuples.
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

// privateWhere selects, with alias the table's alias and $1::text[] the private project keys, the
// rows of table a private project owns: through the column that names its project or issue, as
// the copy selects a node table's private nodes and their tuples, or through any of its foreign
// keys that names a private row of an owned table.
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

// plantedColumn is one text-bearing column of a kept owned table, as the marker test treats it:
// held is the SQL test, over the column's text in row t, of a row that still holds what the test
// planted there, which the copy must leave in no row; reason is why the test plants nothing there,
// where it plants nothing.
type plantedColumn struct {
	table, column string
	held, reason  string
}

// copyPlantedKeyRE is a key of a private project the marker test writes (copyPlantedKeys), standing
// alone, as the copy's dump or a key column holds it.
func copyPlantedKeyRE(keys []string) string {
	return `(^|[^A-Za-z0-9])(` + strings.Join(keys, "|") + `)($|[^A-Za-z0-9])`
}

// copyPlantTie is a column a trigger holds to a form over other columns of its row: reads names
// those columns, and form is the column's value given each one's.
type copyPlantTie struct {
	reads []string
	form  func(value func(col string) string) string
}

// copyPlantTies are the tied columns of each table (copyPlantTie). A tied column takes no marker
// of its own, since the trigger refuses any value but its form; the update that plants a column
// its form reads writes the form again (tiedSets), so the tied column carries what that planted.
var copyPlantTies = map[string]map[string]copyPlantTie{
	// backlink_mark_ask_blocks (migration 20261221015400) refuses a row whose node_id is not
	// ask/<ask_id>#<block_id>.
	"ask_blocks": {"node_id": {reads: []string{"ask_id", "block_id"}, form: func(value func(string) string) string {
		return "'ask/' || " + value("ask_id") + "::text || '#' || " + value("block_id")
	}}},
}

// tiedSets is what an update of table that sets col to value sets beside it: each column tied to
// col (copyPlantTies) written again from value, each as ", column = form".
func tiedSets(table, col, value string) string {
	var sets string
	for _, name := range slices.Sorted(maps.Keys(copyPlantTies[table])) {
		tie := copyPlantTies[table][name]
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
	return sets
}

// columnText is column c of row t as text: a bytea's read as escaped text, as its UTF-8 bytes show.
func columnText(c ownedColumn) string {
	if strings.EqualFold(c.UDTName, "bytea") {
		return "encode(t." + quoteIdent(c.Name) + ", 'escape')"
	}
	return "t." + quoteIdent(c.Name) + "::text"
}

// plantEveryOwnedTable plants, in the private rows of every kept owned table, adding one that hangs
// off private rows where the table holds none, something the copy must leave in no row, in each of
// its text-bearing columns, TextCols and the id, key and meta-text columns alike: a column that
// holds a repository (RepoCols) the private repository repo; a key column (KeyCols, ProjectKeyCol,
// IssueKeyCol) a private project's key in its form, which its private rows hold already where they
// name one (keys[0], or issueKey, one of its issues); every other column marker, in the first form
// its checks allow (shapedMarkers); a column a trigger ties to others (copyPlantTies) what their
// planting writes into it. A node table and its tuple table take rows of the test's own
// (plantPrivateNodes). A column whose row cannot take one carries a reason: its type holds no
// text, it is generated from its row, a check refuses each form of the marker, or a foreign key
// holds it to a column the test plants or that carries a reason itself. It fails by name on each
// column with neither, and answers every column with what it planted or why it planted nothing.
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
			p := plantedColumn{table: table, column: c.Name}
			col := quoteIdent(c.Name)
			switch {
			case !isTextBearingType(c.DataType, c.UDTName):
				p.reason = fmt.Sprintf("its type (%s) holds no text", c.UDTName)
			case c.Generated:
				p.reason = "it is generated from the columns of its row"
			case copyPlantTies[table][c.Name].form != nil:
				p.held = tokenHeld(c, marker)
				tied = append(tied, p)
			case fkOf[c.Name] != "":
				p.reason = "a foreign key holds it to " + fkOf[c.Name]
				fkReasons[table+"."+c.Name] = fkOf[c.Name]
			case slices.Contains(rule.RepoCols, c.Name):
				// A value that names the repository already, as a URL of it does, keeps its form. A
				// check across columns that refuses the repository in a second column of one row
				// (repo_projects' renamed_to <> repo) gets the name the repository was renamed from,
				// which the private project's row names too.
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
				// Rows that hold a value go first, and only where no private row then holds the
				// key do the empty ones take it, so a check tying the column to another one holds.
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
					// Rows of another table name the private rows' values by a foreign key, so the
					// marker goes into a private row of its own that none names, which holds it in
					// each of its columns.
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
					// A check across the columns of the row refuses the marker in every row a
					// project owns where it ties the column to the row's owner, and in every row
					// where it keeps the column to listed values.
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

// plantPrivateNodes adds, to each node table a rule names (ValueTuplesOf) and to its tuple table,
// rows of the test's own, private as a store package's are: a node that is part of the private
// issue issueKey by a part_of tuple, and a second tuple of it. The node holds the marker in each
// text-bearing column but the one that names its project, which holds a private project's key, so
// its tuples' columns that name it (from_kind, from_id) hold the marker too; the second tuple holds
// it in each other text-bearing column. The marker stands in a word that names the node table,
// which no other table's row holds, so only these private rows make it a private word of the id
// rule; the node's id also names its issue, as a run's or a plan's does, so each replica of it
// takes an id of its own. A node's other private rows keep what they hold, since their tuples are
// what makes them private. It answers each column of both tables with what it planted or why it
// planted nothing.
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

// insertMarkedRow adds one row to table: each column values names takes its value, the column
// that names the row's project a private project's key, each other text-bearing column the first
// form of marker its checks allow (insertedForm), and each other column its default, or a value
// its type and its checks allow where it has none.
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
	// $1, the private project keys, is named by every statement, so its type is known when no
	// column names it.
	sql := fmt.Sprintf("insert into %s (%s) select %s where $1::text[] is not null", quoteIdent(table), strings.Join(names, ", "), strings.Join(exprs, ", "))
	if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
		return fmt.Errorf("%w\n%s", err, sql)
	}
	return nil
}

// plantPrivateValueTuples adds, in the tuple table of each node table a rule names (ValueTuplesOf),
// a value tuple holding marker to each private node (privateNodeWhere), the test's own
// (plantPrivateNodes) among them. It answers how many tuples it added to each table.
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

// plantColumn writes marker into column c of table's private rows: it adds the marker to each value
// of a column of free text, and otherwise writes the first of forms (shapedMarkers) that the
// column's checks allow, made each row's own where they allow that too; rows that hold a value go
// first, so a check tying the column to another one holds. It answers the form it wrote.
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

// markerCandidates are the values that carry marker in column col, plain and in lower case for a
// column whose checks refuse the first; each names its column, so two columns of a row differ.
func markerCandidates(marker, col string) []string {
	return []string{"planted " + marker + " " + col, "planted-" + strings.ToLower(marker) + "-" + col}
}

// markerForm is a value that carries the marker in a column, and token, the part of it the copy
// must leave in no row.
type markerForm struct{ value, token string }

// markerForms are the forms that carry marker in column col: markerCandidates, then, for a column
// whose checks hold it to a pattern, the marker alone in lower case and in capitals, each cut down
// to 12 characters, and the hex SHA-1 and SHA-256 digests of it, a form of a commit or a digest.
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

// markerSuffix is a sample of the 8 hex digits plantColumn adds to form to make each row's value
// its own, in capitals where form is in capitals: what a check of the column reads beside form.
func markerSuffix(form string) string {
	if form == strings.ToUpper(form) {
		return "0A1B2C3D"
	}
	return "0a1b2c3d"
}

// tokenHeld is the SQL test, over row t, of a row whose column c holds token, in any case.
func tokenHeld(c ownedColumn, token string) string {
	return fmt.Sprintf("strpos(lower(%s), %s) > 0", columnText(c), sqlLiteral(strings.ToLower(token)))
}

// insertedForm is the form of the marker a row the test adds holds in column c: the first of
// markerForms its checks allow.
func (s *ownedSchema) insertedForm(ctx context.Context, database *store.Store, table string, c ownedColumn, marker string) (markerForm, bool) {
	for _, f := range markerForms(marker, c.Name) {
		if s.allows(ctx, database, table, c, typedValue(c, "$1"), f.value) {
			return f, true
		}
	}
	return markerForm{}, false
}

// shapedMarkers are the forms that carry marker in column c (markerForms), the form its values
// take first: a column of text whose every value is capitals, digits and underscores takes the
// marker in capitals first, one whose every value is letters and digits the marker as one word,
// and one whose every value is a lower-case identifier the marker as one.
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
// added with true; where a check still refuses it, the nullable columns that check names are left
// empty, so a column the check ties to another one holds nothing beside it.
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
		for _, c := range s.cols[table] {
			if c.Nullable && !empty[c.Name] && regexp.MustCompile(`\b`+regexp.QuoteMeta(c.Name)+`\b`).MatchString(def) {
				empty[c.Name], added = true, true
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
