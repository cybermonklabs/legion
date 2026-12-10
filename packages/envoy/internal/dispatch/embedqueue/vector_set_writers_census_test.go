package embedqueue

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// vectorSetWrite matches one write of a vector set's store: an insert, an update, a delete, a
// merge or a truncate of embeddings, which holds the set main reads, or of embedding_set_rows,
// which holds every other set (dispatch://INFRA-5538, the plan's "Two stores"), with its schema
// or without, anywhere in a statement, a data-modifying common table expression's included. It
// reads a statement lowercased with its whitespace collapsed.
var vectorSetWrite = regexp.MustCompile(
	`\b(?:insert into|update|delete from|merge into|truncate(?: table)?)(?: only)? (?:public\.)?(?:embeddings|embedding_set_rows)\b`)

// statementWhitespace collapses the whitespace of a statement, so a clause written across several
// lines reads as one line.
var statementWhitespace = regexp.MustCompile(`\s+`)

// writerModuleRoot is the envoy module's root, from this package's directory, and
// writerSourceRoots the trees under it whose non-test Go files the census reads: the Dispatch
// server and every command, cmd/dispatch-seed's loaders among them.
const writerModuleRoot = "../../.."

var writerSourceRoots = []string{"internal/dispatch", "cmd"}

// writerMigrationsPath is the census's key for the SQL functions: the migrations' directory,
// within which each function is named by the migration that gives it its newest body.
const writerMigrationsPath = "internal/dispatch/store/migrations/"

// sourceStatement is one statement of a Go file: the file's path within the module, the symbol
// it is declared in (a top-level function, or the package-level constant or variable that holds
// it), and its text, lowercased with its whitespace collapsed.
type sourceStatement struct {
	path, symbol, statement string
}

// goSourceStatements is every statement of every non-test Go file under writerSourceRoots: each
// string literal, or `+` chain that holds one, inside a top-level function or a package-level
// value (stringText). It resolves no constant: a write names its table in its own text, which is
// how every writer of a vector set's store spells it.
func goSourceStatements(t *testing.T) []sourceStatement {
	t.Helper()
	var statements []sourceStatement
	positions := token.NewFileSet()
	for _, root := range writerSourceRoots {
		if err := filepath.WalkDir(filepath.Join(writerModuleRoot, root), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(positions, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			within, err := filepath.Rel(writerModuleRoot, path)
			if err != nil {
				return err
			}
			for _, declared := range file.Decls {
				for symbol, node := range declarationSymbols(declared) {
					for _, statement := range stringStatements(node) {
						statements = append(statements, sourceStatement{filepath.ToSlash(within), symbol, statement})
					}
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("read the Go sources under %s: %v", root, err)
		}
	}
	if len(statements) == 0 {
		t.Fatalf("the source read found no statement under %s; the tree is not where this test looks", writerModuleRoot)
	}
	return statements
}

// declarationSymbols is each symbol a top-level declaration declares with the node that holds
// its statements: a function with its whole declaration, and a package-level constant or
// variable with its value, or, in a declaration of several names whose values are not one per
// name (`a, b = f()`), the names joined with the whole spec. An import or a type holds no
// statement.
func declarationSymbols(declared ast.Decl) map[string]ast.Node {
	symbols := map[string]ast.Node{}
	switch node := declared.(type) {
	case *ast.FuncDecl:
		symbols[node.Name.Name] = node
	case *ast.GenDecl:
		for _, spec := range node.Specs {
			values, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			if len(values.Values) == len(values.Names) {
				for index, name := range values.Names {
					symbols[name.Name] = values.Values[index]
				}
				continue
			}
			names := make([]string, len(values.Names))
			for index, name := range values.Names {
				names[index] = name.Name
			}
			symbols[strings.Join(names, ", ")] = values
		}
	}
	return symbols
}

// stringStatements is every statement under node (stringText), lowercased with its whitespace
// collapsed. A whole `+` chain is one statement, and its parts are not statements of their own.
func stringStatements(node ast.Node) []string {
	var statements []string
	ast.Inspect(node, func(visited ast.Node) bool {
		expression, ok := visited.(ast.Expr)
		if !ok {
			return true
		}
		text, ok := stringText(expression)
		if !ok {
			return true
		}
		statements = append(statements, statementWhitespace.ReplaceAllString(strings.ToLower(text), " "))
		return false
	})
	return statements
}

// stringText renders a string literal, or a `+` chain that holds one, as its text: each literal
// as it reads, and each other operand as the string literals inside it, padded by a space on
// each side, so a clause built around a runtime value or a call is still read for the words it
// spells.
func stringText(expression ast.Expr) (string, bool) {
	switch node := expression.(type) {
	case *ast.BasicLit:
		if node.Kind != token.STRING {
			return "", false
		}
		text, err := strconv.Unquote(node.Value)
		return text, err == nil
	case *ast.BinaryExpr:
		if node.Op != token.ADD {
			return "", false
		}
		left, leftOK := stringText(node.X)
		right, rightOK := stringText(node.Y)
		if !leftOK && !rightOK {
			return "", false
		}
		if !leftOK {
			left = " " + literalsIn(node.X) + " "
		}
		if !rightOK {
			right = " " + literalsIn(node.Y) + " "
		}
		return left + right, true
	}
	return "", false
}

// literalsIn is every string literal inside expression, joined by a space.
func literalsIn(expression ast.Expr) string {
	var parts []string
	ast.Inspect(expression, func(node ast.Node) bool {
		if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == token.STRING {
			if text, err := strconv.Unquote(literal.Value); err == nil {
				parts = append(parts, text)
			}
		}
		return true
	})
	return strings.Join(parts, " ")
}

// migrationLineComment is a migration's `--` comment, which says in prose what the statements do
// and is no statement.
var migrationLineComment = regexp.MustCompile(`--[^\n]*`)

// migrationFunctionStatement matches, in a migration with its comments taken out, one create
// function with its name and its dollar-quoted body, or one drop function with its name, so the
// migrations read in order leave each function's newest body and no function a later migration
// dropped. api's meaning-reader census reads the functions the same way (its
// newestMigrationFunctions); the two packages share no test code.
var migrationFunctionStatement = regexp.MustCompile(
	`(?is)\bcreate\s+(?:or\s+replace\s+)?function\s+(?:public\.)?([a-z_][a-z0-9_]*)\s*\(.*?\$\$(.*?)\$\$` +
		`|\bdrop\s+function\s+(?:if\s+exists\s+)?(?:public\.)?([a-z_][a-z0-9_]*)`)

// migrationTriggerStatement matches, in a migration with its comments taken out, one create
// trigger with its name, its timing, what stands between the timing and the function (the
// events, the table and the level), and the function it runs; or one drop trigger with its name
// and its table.
var migrationTriggerStatement = regexp.MustCompile(
	`(?is)\bcreate\s+(?:or\s+replace\s+)?(?:constraint\s+)?trigger\s+([a-z_][a-z0-9_]*)\s+(before|after|instead\s+of)\s+(.*?)\bexecute\s+(?:function|procedure)\s+(?:public\.)?([a-z_][a-z0-9_]*)` +
		`|\bdrop\s+trigger\s+(?:if\s+exists\s+)?([a-z_][a-z0-9_]*)\s+on\s+(?:public\.)?([a-z_][a-z0-9_]*)`)

// triggerTable is the table in the middle of a create trigger (migrationTriggerStatement's third
// group), and rowLevel whether the trigger fires for each row.
var (
	triggerTable = regexp.MustCompile(`(?is)\bon\s+(?:public\.)?([a-z_][a-z0-9_]*)\b`)
	rowLevel     = regexp.MustCompile(`(?is)\bfor\s+each\s+row\b`)
)

// migrationFunction is one SQL function as the migrations leave it: the migration that defines it
// last, and its body, lowercased with its whitespace collapsed.
type migrationFunction struct {
	migration, body string
}

// migrationTrigger is one trigger as the migrations leave it: its table, its timing, whether it
// fires for each row, and the function it runs.
type migrationTrigger struct {
	table, timing, function string
	eachRow                 bool
}

// newestMigrations reads Dispatch's migrations in the order of their names, which is the order
// the runner applies them in, and answers every SQL function no later migration drops, with the
// newest body a migration gives it, and every trigger no later migration drops, keyed by its
// table and its name.
func newestMigrations(t *testing.T) (map[string]migrationFunction, map[string]migrationTrigger) {
	t.Helper()
	directory := filepath.Join(writerModuleRoot, "internal", "dispatch", "store", "migrations")
	paths, err := filepath.Glob(filepath.Join(directory, "*.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatalf("no migrations under %s", directory)
	}
	slices.Sort(paths)
	functions := map[string]migrationFunction{}
	triggers := map[string]migrationTrigger{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text := migrationLineComment.ReplaceAllString(string(data), "")
		for _, statement := range migrationFunctionStatement.FindAllStringSubmatch(text, -1) {
			if statement[3] != "" {
				delete(functions, strings.ToLower(statement[3]))
				continue
			}
			functions[strings.ToLower(statement[1])] = migrationFunction{
				migration: filepath.Base(path),
				body:      statementWhitespace.ReplaceAllString(strings.ToLower(statement[2]), " "),
			}
		}
		for _, statement := range migrationTriggerStatement.FindAllStringSubmatch(text, -1) {
			if statement[5] != "" {
				delete(triggers, strings.ToLower(statement[6]+"."+statement[5]))
				continue
			}
			table := triggerTable.FindStringSubmatch(statement[3])
			if table == nil {
				t.Fatalf("%s: create trigger %s names no table this test reads: %q", filepath.Base(path), statement[1], statement[3])
			}
			triggers[strings.ToLower(table[1]+"."+statement[1])] = migrationTrigger{
				table:    strings.ToLower(table[1]),
				timing:   strings.ToLower(statementWhitespace.ReplaceAllString(statement[2], " ")),
				function: strings.ToLower(statement[4]),
				eachRow:  rowLevel.MatchString(statement[3]),
			}
		}
	}
	return functions, triggers
}

// sqlCallOf matches a call of any of functions, nil when there are none.
func sqlCallOf(functions []string) *regexp.Regexp {
	if len(functions) == 0 {
		return nil
	}
	return regexp.MustCompile(`\b(?:` + strings.Join(functions, "|") + `)\s*\(`)
}

// vectorSetWritingFunctions is every SQL function of functions that writes a vector set's store:
// one whose body writes it (vectorSetWrite); one a before-row trigger on it runs, which writes
// every row the statement stores, as embeddings_project_key_label's function sets project_key; and
// one that calls another such function, the enqueue functions' callers among them, which writes
// as surely as a statement of its own.
func vectorSetWritingFunctions(functions map[string]migrationFunction, triggers map[string]migrationTrigger) map[string]bool {
	writing := map[string]bool{}
	for _, trigger := range triggers {
		if (trigger.table == "embeddings" || trigger.table == "embedding_set_rows") && trigger.timing == "before" && trigger.eachRow {
			if _, ok := functions[trigger.function]; ok {
				writing[trigger.function] = true
			}
		}
	}
	for changed := true; changed; {
		changed = false
		calls := sqlCallOf(slices.Sorted(maps.Keys(writing)))
		for name, function := range functions {
			if !writing[name] && (vectorSetWrite.MatchString(function.body) || (calls != nil && calls.MatchString(function.body))) {
				writing[name], changed = true, true
			}
		}
	}
	return writing
}

// vectorSetWriters is the census: every writer of a vector set's store, by the file it is
// declared in, within the module, and its symbol, with how it reaches every live set. A Go writer
// is named by the function its statement is spelled in, or, for a statement declared outside any
// function, by the package-level constant or variable that holds it. A SQL function is named by
// the migration that gives it its newest body (writerMigrationsPath) and its own name.
//
// A writer that writes the embeddings store's set alone says so; a writer that reaches the sets of
// the new store says how. The queue and the coverage pass run once for each set a process is
// configured with (embedqueue.Run, Deps.Set), and each of their statements over a set's rows is
// answered by a function of the set: main's statement, which writes the embeddings store's set,
// for that set, and the same statement rendered over embedding_set_rows, under the set's id, for a
// set of the new store. The line is for the reader: nothing here compares it with the statement.
var vectorSetWriters = map[string]map[string]string{
	"cmd/dispatch-seed/embeddings.go": {
		"writeEmbeddings": "writes the embeddings store's set alone: the seed's vectors, at its own model, into a database no server serves yet",
	},
	"cmd/dispatch-seed/next_set.go": {
		"writeNextSet": "writes the seed's one next set of the new store alone, under its id: a copy of the embeddings store's rows and a share of their vectors at the set's size, into a database no server serves yet",
	},
	"internal/dispatch/docs/block_index.go": {
		"retire": "writes the embeddings store's set alone: it deletes an owner's whole-text row once the owner holds a window with a vector of its current text",
	},
	"internal/dispatch/embedqueue/claim.go": {
		"extendClaimStatement": "writes the one set the queue fills (Deps.Set): main's extend over embeddings for the embeddings store's set, or the same extend over embedding_set_rows under the set's id; the queue's extend, which moves next_attempt_at of the rows it still holds",
	},
	"internal/dispatch/embedqueue/coverage.go": {
		"dropForeignVectors":           "writes the embeddings store's set alone: the coverage pass's step that empties the vectors of a model other than the configured identity, which a set of the new store, whose set fixes its identity, never runs",
		"insertMissingIssues":          "writes the embeddings store's set alone: main's statement of the coverage pass's step that inserts a row for each issue that has none, which insertMissingIssuesStatement answers for that set",
		"insertMissingIssuesStatement": "writes the one set of the new store it is rendered for, under its id, each issue at the set's text version: the coverage pass's step that inserts a row for each issue that has none, run by the queue of each set of the new store a process is configured with",
		"readmitForeignDead":           "writes the embeddings store's set alone: the coverage pass's step that makes the dead rows of another model pending again, which a set of the new store, whose set fixes its identity, never runs",
		"repairStaleIssues":            "writes the embeddings store's set alone: main's statement of the coverage pass's step that queues again each issue row whose text is stale, which repairStaleIssuesStatement answers for that set",
		"repairStaleIssuesStatement":   "writes the one set of the new store it is rendered for, under its id, each issue at the set's text version: the coverage pass's step that queues again each issue row whose text is stale, run by the queue of each set of the new store a process is configured with",
		"settleDeadNothingToEmbed":     "writes the embeddings store's set alone: main's statement of the coverage pass's settle of the dead rows whose text has nothing to embed, which settleDeadStatement answers for that set",
		"settleDeadStatement":          "writes the one set of the new store it is rendered for, under its id: the coverage pass's settle of the dead rows whose text has nothing to embed, run by the queue of each set of the new store a process is configured with",
	},
	"internal/dispatch/embedqueue/queue.go": {
		"commitStatement":      "writes the one set the queue fills (Deps.Set): main's commit over embeddings, at the configured identity, for the embeddings store's set, or the same commit over embedding_set_rows under the set's id, each vector cast to the set's size; the queue's commit of each vector",
		"retryStatement":       "writes the one set the queue fills (Deps.Set): main's retry over embeddings for the embeddings store's set, or the same retry over embedding_set_rows under the set's id; the queue's retry, which counts a failure and marks a row dead",
		"scanPendingStatement": "writes the one set the queue fills (Deps.Set): main's claim and settle over embeddings for the embeddings store's set, or the same over embedding_set_rows under the set's id; the queue's claim of the rows due now, and its settle of those with nothing to embed",
	},
	"internal/dispatch/refs/blocks.go": {
		"windowsStatement": "writes each set owed an owner's windows, in one statement: the embeddings store's set as main writes it, through embeddings_enqueue_window and the delete of the windows it no longer has, unless the owner is owed them for its marks alone; each set of the new store that held a mark of the owner when the writer's read step read it (refs.readWindowTargets), at the set's own text version, through embedding_set_enqueue_window and the delete of the set's windows it no longer has; and, for the delete of a post, every set of the new store",
	},
	"internal/dispatch/store/embedding_project_key_fill.go": {
		"fillEmbeddingProjectKeysBatchQuery": "writes the embeddings store's set alone: the boot fill's batch, which labels each row with its owner's project_key",
	},
	"internal/dispatch/vectorsets/drop.go": {
		"deleteSetRows":           "writes one dropped set of the new store alone, under its id: the drop's delete of the set's rows, a batch at a time, once no live process names the set (vectorsets.Drop)",
		"truncateEmbeddingsStore": "writes the embeddings store's set alone: the drop's truncate of embeddings, once a move from that set is recorded and no live process names it, and once the enqueue functions write nothing to it (vectorsets.Drop)",
	},
	writerMigrationsPath + "20261130135509_embedding_sets.up.sql": {
		"embeddings_enqueue":           "writes the embeddings store's set alone, and nothing once that set is dropped: the enqueue of an issue's whole text, which the two issue triggers call",
		"embeddings_enqueue_issue":     "writes the embeddings store's set through embeddings_enqueue, as 0140 does, and every live set of the new store through embedding_set_enqueue_issue: the trigger of an issue's insert and of a change to its title, which on a changed title also marks, for every live set of the new store at text version 2, the owners whose context names the title (embedding_windows_owe_issue)",
		"embeddings_enqueue_window":    "writes the embeddings store's set alone, and nothing once that set is dropped: the enqueue of one window, which refs' windowsStatement calls",
		"embedding_set_enqueue":        "writes one set of the new store, the one its caller names: the upsert of one row, which embedding_set_enqueue_issue calls for each live set and embedding_set_enqueue_window for the set its caller names",
		"embedding_set_enqueue_issue":  "writes every live set of the new store, each at the issue text of its own text version (embedding_issue_text): the issue triggers' send to the new store",
		"embedding_set_enqueue_window": "writes the one set of the new store its caller names: the enqueue of one window, which refs' windowsStatement calls for each set owed the owner's windows, at that set's text version",
	},
	writerMigrationsPath + "20261210094743_embedding_set_enqueue_issue_spec.up.sql": {
		"embeddings_enqueue_issue_spec": "writes the embeddings store's set through embeddings_enqueue, as 0140 does, and every live set of the new store through embedding_set_enqueue_issue, under main's lock of the issue (20261209083726): the trigger of a version of an issue's primary document",
	},
	writerMigrationsPath + "20261110064913_embeddings_project_key_label.up.sql": {
		"embeddings_label_project_key": "writes the embeddings store's set alone: the function of the before-insert trigger embeddings_project_key_label, which labels each row it inserts with its owner's project_key",
	},
}

// TestEveryWriterOfAVectorSetIsListed holds the names half of what a next vector set rests on
// (dispatch://INFRA-5538, RC4): a live write reaches every live set, so a set is whole when search
// moves to it. This half is that every writer of a vector set's store is named, with how it
// reaches every live set, so a writer added tomorrow that writes embeddings alone cannot leave a
// next set behind unnoticed.
//
// It reads every non-test Go file of the Dispatch server and the commands (writerSourceRoots) for
// a statement that inserts, updates, deletes, merges or truncates embeddings or
// embedding_set_rows (vectorSetWrite), or calls a SQL function that does; and every SQL function
// of Dispatch's migrations, at its newest body, that does either, or that a before-row trigger on
// either runs (vectorSetWritingFunctions). It fails for a writer no entry of vectorSetWriters
// names and for an entry that names no writer, since a census that keeps an entry it no longer
// covers stops saying anything.
//
// Its reach is a statement that spells its table: a write whose table a runtime value or a format
// verb fills is not read, and none of the writers of a vector set's store builds its table that
// way. A writer that renders its statement for a set names the store's table in its own text, or
// this census does not see it.
func TestEveryWriterOfAVectorSetIsListed(t *testing.T) {
	t.Parallel()
	functions, triggers := newestMigrations(t)
	writingFunctions := vectorSetWritingFunctions(functions, triggers)
	writingCall := sqlCallOf(slices.Sorted(maps.Keys(writingFunctions)))
	var unlisted []string
	answered := map[string]map[string]bool{}
	answer := func(file, symbol string) {
		if answered[file] == nil {
			answered[file] = map[string]bool{}
		}
		answered[file][symbol] = true
	}
	for _, found := range goSourceStatements(t) {
		if !vectorSetWrite.MatchString(found.statement) && (writingCall == nil || !writingCall.MatchString(found.statement)) {
			continue
		}
		if _, listed := vectorSetWriters[found.path][found.symbol]; !listed {
			unlisted = append(unlisted, fmt.Sprintf("%s %s: %s", found.path, found.symbol, found.statement))
			continue
		}
		answer(found.path, found.symbol)
	}
	for name := range writingFunctions {
		file := writerMigrationsPath + functions[name].migration
		if _, listed := vectorSetWriters[file][name]; !listed {
			unlisted = append(unlisted, fmt.Sprintf("%s %s: %s", file, name, functions[name].body))
			continue
		}
		answer(file, name)
	}
	slices.Sort(unlisted)
	if unlisted = slices.Compact(unlisted); len(unlisted) > 0 {
		t.Errorf("a writer of a vector set's store is on no entry of the census (vectorSetWriters):\n\t%s\n"+
			"Add it, by its file and its symbol, with how it reaches every live set: a live write that reaches the "+
			"embeddings store alone leaves a next set behind, and search moves to a set only when it is whole.",
			strings.Join(unlisted, "\n\t"))
	}
	var stale []string
	for file, symbols := range vectorSetWriters {
		for symbol := range symbols {
			if !answered[file][symbol] {
				stale = append(stale, file+" "+symbol)
			}
		}
	}
	slices.Sort(stale)
	if len(stale) > 0 {
		t.Errorf("a census entry answers no writer of a vector set's store, so it says nothing:\n\t%s\n"+
			"Delete it, or name the symbol that writes the store now.", strings.Join(stale, "\n\t"))
	}
}
