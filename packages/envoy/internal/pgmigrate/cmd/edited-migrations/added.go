package main

import (
	"fmt"
	"go/version"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	pgquery "github.com/wasilibs/go-pgquery"
)

const contractFloor = "30.11.0"

var contractTag = regexp.MustCompile(`^legion-envoy-v((?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*))$`)

func migrationsAddedTo(base, head []pgmigrate.Migration) []pgmigrate.Migration {
	versions := make(map[int]bool, len(base))
	for _, migration := range base {
		versions[migration.Version] = true
	}
	var added []pgmigrate.Migration
	for _, migration := range head {
		if !versions[migration.Version] {
			added = append(added, migration)
		}
	}
	return added
}

type addedMigrations struct {
	paths, tags, admitted []string
	refusals              []error
}

func checkAddedMigrations(dir string, history, migrations []pgmigrate.Migration, base, head *tables.Set, admitted map[string]bool) addedMigrations {
	var result addedMigrations
	functions := head.FunctionWrites()
	readHistory := sync.OnceValues(func() (objectTables, error) {
		return readObjectTables(history, migrations)
	})
	for _, migration := range migrations {
		file := path.Join(dir, migration.Name)
		var tags []string
		var err error
		if admitted[file] {
			tags, err = readContracts(migration.SQL)
		} else {
			var objects objectTables
			objects, err = readHistory()
			if err == nil {
				tags, err = checkAddedMigration(migration, base, head, functions, objects)
			}
		}
		if err != nil {
			result.refusals = append(result.refusals, fmt.Errorf("%s: %w", file, err))
			continue
		}
		if admitted[file] {
			result.admitted = append(result.admitted, file)
		} else {
			result.paths = append(result.paths, file)
		}
		result.tags = append(result.tags, tags...)
	}
	slices.Sort(result.tags)
	result.tags = slices.Compact(result.tags)
	return result
}

func (a addedMigrations) report(out io.Writer, pr uint) {
	for _, file := range a.admitted {
		fmt.Fprintf(out, "edited-migrations: PR #%d admits %s without an owner line or Squawk\n", pr, file)
	}
	for _, err := range a.refusals {
		fmt.Fprintf(out, "edited-migrations: %v\n", err)
	}
}

func (a addedMigrations) write(addedFile string, printTags bool, stdout io.Writer) error {
	if addedFile != "" {
		var text string
		if len(a.paths) > 0 {
			text = strings.Join(a.paths, "\n") + "\n"
		}
		if err := os.WriteFile(addedFile, []byte(text), 0o644); err != nil {
			return fmt.Errorf("write added migration paths: %w", err)
		}
	}
	if printTags {
		for _, tag := range a.tags {
			if _, err := fmt.Fprintln(stdout, tag); err != nil {
				return fmt.Errorf("write contract tags: %w", err)
			}
		}
	}
	return nil
}

func checkAddedMigration(migration pgmigrate.Migration, base, head *tables.Set, functions map[string][]string, history objectTables) ([]string, error) {
	header, line := migration.SQL, 1
	if migration.NonTransactional {
		_, header, _ = strings.Cut(header, "\n")
		line++
	}
	header, _, _ = strings.Cut(header, "\n")
	owner, ok := strings.CutPrefix(strings.TrimSuffix(header, "\r"), "-- owner: ")
	if !ok || owner == "" {
		return nil, fmt.Errorf("line %d must be -- owner: <owner ID>", line)
	}
	if _, known := head.Owners[owner]; !known {
		return nil, fmt.Errorf("line %d names unknown owner %q", line, owner)
	}
	tags, err := readContracts(migration.SQL)
	if err != nil {
		return nil, err
	}
	parsed, err := pgquery.Parse(migration.SQL)
	if err != nil {
		return nil, fmt.Errorf("parse SQL: %w", err)
	}
	local := make(objectTables)
	local.read(parsed, history)
	reader := writeReader{
		owner: owner, base: base.Records, head: head.Records, functions: functions,
		baseFunctions: base.FunctionOwners, headFunctions: head.FunctionOwners,
		history: history, objects: local,
	}
	if err := reader.readParsedSQL(migration.SQL, parsed); err != nil {
		return nil, err
	}
	return tags, nil
}

const (
	indexObject    = pg.ObjectType_OBJECT_INDEX
	sequenceObject = pg.ObjectType_OBJECT_SEQUENCE
)

type tableObjectName struct {
	kind pg.ObjectType
	name relation
}

// Keep historical bindings even after a drop or rename: an existing database may
// not have applied every migration, and the SQL still identifies the table.
// A zero relation marks a name that the migrations tie to more than one table.
type objectTables map[tableObjectName]relation

func readObjectTables(history, added []pgmigrate.Migration) (objectTables, error) {
	versions := make(map[int]bool, len(added))
	for _, migration := range added {
		versions[migration.Version] = true
	}
	objects := make(objectTables)
	for _, migration := range history {
		if versions[migration.Version] {
			continue // Each added file may use its own declarations, not another added file's.
		}
		parsed, err := pgquery.Parse(migration.SQL)
		if err != nil {
			return nil, fmt.Errorf("read table objects in %s: %w", migration.Name, err)
		}
		objects.read(parsed, nil)
	}
	return objects, nil
}

func (o objectTables) bind(key tableObjectName, table relation) {
	if key.name.name == "" {
		return // PostgreSQL chooses the name of an unnamed index.
	}
	if previous, ok := o[key]; ok && previous != table {
		o[key] = relation{}
	} else {
		o[key] = table
	}
}

func (o objectTables) read(parsed *pg.ParseResult, history objectTables) {
	for _, raw := range parsed.Stmts {
		switch stmt := raw.Stmt.Node.(type) {
		case *pg.Node_IndexStmt:
			n := stmt.IndexStmt
			table := relationOf(n.Relation)
			index := table
			index.name = n.Idxname
			o.bind(tableObjectName{indexObject, index}, table)
		case *pg.Node_CreateSeqStmt:
			n := stmt.CreateSeqStmt
			if table := ownedBy(n.Options); table.name != "" {
				o.bind(tableObjectName{sequenceObject, relationOf(n.Sequence)}, table)
			}
		case *pg.Node_AlterSeqStmt:
			n := stmt.AlterSeqStmt
			if table := ownedBy(n.Options); history == nil && table.name != "" {
				o.bind(tableObjectName{sequenceObject, relationOf(n.Sequence)}, table)
			}
		case *pg.Node_CreateStmt:
			n := stmt.CreateStmt
			table := relationOf(n.Relation)
			for _, element := range n.TableElts {
				if col := element.GetColumnDef(); col != nil {
					o.columnSequence(table, col)
				}
			}
		case *pg.Node_AlterTableStmt:
			n := stmt.AlterTableStmt
			if !tableObject(n.Objtype) {
				continue
			}
			table := relationOf(n.Relation)
			for _, node := range n.Cmds {
				cmd := node.GetAlterTableCmd()
				switch cmd.GetSubtype() {
				case pg.AlterTableType_AT_AddColumn:
					if col := cmd.Def.GetColumnDef(); col != nil {
						o.columnSequence(table, col)
					}
				case pg.AlterTableType_AT_AddIdentity:
					o.identitySequence(table, cmd.Name, cmd.Def.GetConstraint().GetOptions())
				}
			}
		case *pg.Node_RenameStmt:
			n := stmt.RenameStmt
			if n.RenameType == indexObject || n.RenameType == sequenceObject {
				from := relationOf(n.Relation)
				to := from
				to.name = n.Newname
				o.alias(n.RenameType, from, to, history)
			}
		case *pg.Node_AlterObjectSchemaStmt:
			n := stmt.AlterObjectSchemaStmt
			if n.ObjectType == indexObject || n.ObjectType == sequenceObject {
				from := relationOf(n.Relation)
				to := from
				to.schema = n.Newschema
				o.alias(n.ObjectType, from, to, history)
			}
		}
	}
}

func (o objectTables) alias(kind pg.ObjectType, from, to relation, history objectTables) {
	key := tableObjectName{kind, from}
	alias := tableObjectName{kind, to}
	if table, ok := history[key]; ok {
		o.bind(alias, table)
	}
	if table, ok := o[key]; ok {
		o.bind(alias, table)
	}
}

func (o objectTables) columnSequence(table relation, col *pg.ColumnDef) {
	for _, constraint := range col.Constraints {
		if c := constraint.GetConstraint(); c.GetContype() == pg.ConstrType_CONSTR_IDENTITY {
			o.identitySequence(table, col.Colname, c.Options)
			return
		}
	}
	if names := col.TypeName.GetNames(); len(names) == 1 && len(col.TypeName.ArrayBounds) == 0 {
		switch names[0].GetString_().GetSval() {
		case "smallserial", "serial2", "serial", "serial4", "bigserial", "serial8":
			o.identitySequence(table, col.Colname, nil)
		}
	}
}

func (o objectTables) identitySequence(table relation, column string, options []*pg.Node) {
	for _, option := range options {
		if def := option.GetDefElem(); def.GetDefname() == "sequence_name" {
			key := objectRelation(def.Arg, false)
			if len(def.Arg.GetList().GetItems()) == 1 {
				key.catalog, key.schema = table.catalog, table.schema
			}
			o.bind(tableObjectName{sequenceObject, key}, table)
			return
		}
	}
	key := table
	key.name = table.name + "_" + column + "_seq"
	if len(key.name) <= 63 { // Do not guess how PostgreSQL shortens a long generated name.
		o.bind(tableObjectName{sequenceObject, key}, table)
	}
}

func ownedBy(options []*pg.Node) relation {
	for _, option := range options {
		if def := option.GetDefElem(); def.GetDefname() == "owned_by" {
			return objectRelation(def.Arg, true) // OWNED BY NONE has no table.
		}
	}
	return relation{}
}

func readContracts(sql string) ([]string, error) {
	scan, err := pgquery.Scan(sql)
	if err != nil {
		return nil, fmt.Errorf("scan SQL comments: %w", err)
	}
	var tags []string
	var previousContractLine int
	line, lineStart, offset := 1, 0, 0
	for _, token := range scan.Tokens {
		lineComment := token.Token == pg.Token_SQL_COMMENT
		if !lineComment && token.Token != pg.Token_C_COMMENT {
			continue
		}
		comment := sql[token.Start+2 : token.End]
		if !lineComment {
			comment = strings.TrimSuffix(comment, "*/")
		}
		body := strings.TrimSpace(comment)
		preceding := sql[offset:token.Start]
		line += strings.Count(preceding, "\n")
		if newline := strings.LastIndexByte(preceding, '\n'); newline >= 0 {
			lineStart = offset + newline + 1
		}
		offset = int(token.Start)
		standalone := lineComment && strings.TrimSpace(sql[lineStart:offset]) == ""
		if tag, ok := strings.CutPrefix(body, "contract:"); ok && standalone {
			tag = strings.TrimSpace(tag)
			match := contractTag.FindStringSubmatch(tag)
			if match == nil {
				return nil, fmt.Errorf("line %d: contract must name a legion-envoy-v<major>.<minor>.<patch> release tag", line)
			}
			if version.Compare("go"+match[1], "go"+contractFloor) < 0 {
				return nil, fmt.Errorf("line %d: contract tag %s is below legion-envoy-v%s", line, tag, contractFloor)
			}
			tags = append(tags, tag)
			previousContractLine = line
			continue
		}
		// Squawk v2.74.0 trims a trailing comment and accepts both SQL comment forms.
		body, _, _ = strings.Cut(body, "--")
		switch {
		case strings.HasPrefix(body, "squawk-ignore-file"):
			return nil, fmt.Errorf("line %d: squawk-ignore-file is not allowed; ignore an individual rule at its statement", line)
		case strings.TrimSpace(body) == "squawk-disable-assume-in-transaction":
			return nil, fmt.Errorf("line %d: only the pgmigrate:non-transactional header can change the transaction mode", line)
		}
		if rules, ok := strings.CutPrefix(body, "squawk-ignore"); ok {
			for rule := range strings.SplitSeq(rules, ",") {
				switch rule = strings.TrimSpace(rule); rule {
				case "ban-drop-column", "ban-drop-table", "renaming-column", "renaming-table", "changing-column-type":
					if !standalone || previousContractLine == 0 || previousContractLine != line-1 {
						return nil, fmt.Errorf("line %d: put -- contract: legion-envoy-v<version> on the line immediately before the -- squawk-ignore for %s", line, rule)
					}
				}
			}
		}
	}
	return tags, nil
}
