package graphstore

import (
	"fmt"
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// mapSQLToken keeps SQL strings opaque. WithoutComments and Statements supply the
// repository's PostgreSQL comment and migration statement rules; this small reader
// only needs identifiers, nesting and the clauses of SELECT/INSERT/UPDATE/DELETE.
type mapSQLToken struct {
	word           string
	at, end, depth int
}

var mapSQLLexeme = regexp.MustCompile(`(?s)'(?:''|[^'])*'|"(?:""|[^"])*"|«[^»]*»|\$[A-Za-z_][A-Za-z_0-9]*\$|\$\$|[A-Za-z_][A-Za-z_0-9$]*|[0-9]+|[^\s]`)

func mapSQLTokens(sql string) []mapSQLToken {
	sql = pgmigrate.WithoutComments(sql)
	var tokens []mapSQLToken
	depth := 0
	for _, match := range mapSQLLexeme.FindAllStringIndex(sql, -1) {
		word := sql[match[0]:match[1]]
		if strings.HasPrefix(word, "'") {
			word = "?"
		} else if strings.HasPrefix(word, `"`) {
			word = strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(word, `"`), `"`), `""`, `"`)
		} else {
			word = strings.ToLower(word)
		}
		if word == ")" {
			depth--
		}
		tokens = append(tokens, mapSQLToken{word: word, at: match[0], end: match[1], depth: depth})
		if word == "(" {
			depth++
		}
	}
	return tokens
}

func mapSQLName(tokens []mapSQLToken, at int) (string, int) {
	if at >= len(tokens) {
		return "", at
	}
	name := tokens[at].word
	if !mapIdentifier.MatchString(name) && !strings.HasPrefix(name, "«") {
		return "", at
	}
	at++
	for at+1 < len(tokens) && tokens[at].word == "." {
		name = tokens[at+1].word
		at += 2
	}
	return name, at
}

var mapIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z_0-9$]*$`)
var mapSQLKeywords = func() map[string]bool {
	out := map[string]bool{}
	for _, word := range strings.Fields("select from where join inner outer left right full cross lateral on using as and or not exists is null true false distinct all union intersect except order by asc desc nulls first last limit offset for update no key share skip locked group having returning set case when then else end in any some between like ilike escape collate cast with recursive values into insert delete only conflict do nothing now current_timestamp interval over partition filter coalesce greatest least count min max sum text uuid integer bigint boolean jsonb timestamptz extract epoch make_interval") {
		out[word] = true
	}
	return out
}()

// mapWorkSelections reads the rows a drain selects, not scalar display or lease
// lookups. A joined relation also supplies work when its selected identity is one
// of the primary keys read from the schema.
func mapWorkSelections(sql string, schema ...map[string]map[string]bool) (map[string]map[string]bool, error) {
	var keys map[string]map[string]bool
	if len(schema) > 0 {
		keys = schema[0]
	}
	return mapWorkSelectionsWithFunctions(sql, keys, nil)
}

func mapDirectWorkSelections(sql string, keys map[string]map[string]bool) (map[string]map[string]bool, error) {
	tokens := mapSQLTokens(sql)
	selected := map[string]map[string]bool{}
	ctes := map[string]bool{}
	for i, token := range tokens {
		if token.word != "as" || i == 0 {
			continue
		}
		next := i + 1
		if next < len(tokens) && tokens[next].word == "not" {
			next++
		}
		if next < len(tokens) && tokens[next].word == "materialized" {
			next++
		}
		if next >= len(tokens) || tokens[next].word != "(" {
			continue
		}
		name := i - 1
		if tokens[name].word == ")" {
			depth := tokens[name].depth
			for name > 0 && !(tokens[name].word == "(" && tokens[name].depth == depth) {
				name--
			}
			name--
		}
		if name >= 0 {
			ctes[tokens[name].word] = true
		}
	}
	for start, token := range tokens {
		if token.word != "select" {
			continue
		}
		depth := token.depth
		from, end := -1, len(tokens)
		for i := start + 1; i < len(tokens); i++ {
			if tokens[i].depth < depth || tokens[i].depth == depth && (tokens[i].word == ";" || tokens[i].word == "union") {
				end = i
				break
			}
			if tokens[i].depth == depth && tokens[i].word == "from" && from < 0 {
				from = i
			}
		}
		if from < 0 {
			continue
		}
		lookup := false
		for outer := start - 1; outer >= 0; outer-- {
			if tokens[outer].word != "select" || tokens[outer].depth >= depth {
				continue
			}
			inFrom := false
			for i := outer + 1; i < start; i++ {
				if tokens[i].depth != tokens[outer].depth {
					continue
				}
				switch tokens[i].word {
				case "from", "join":
					inFrom = true
				case "where", "having", "order":
					inFrom = false
				}
			}
			lookup = !inFrom
			break
		}
		if lookup {
			continue
		}
		for at := from; at < end; at++ {
			if tokens[at].depth != depth || tokens[at].word != "from" && tokens[at].word != "join" {
				continue
			}
			root := tokens[at].word == "from"
			nameAt := at + 1
			if nameAt < end && tokens[nameAt].word == "only" {
				nameAt++
			}
			table, after := mapSQLName(tokens, nameAt)
			if table == "" || ctes[table] || strings.HasPrefix(table, "graph_") {
				continue
			}
			if strings.HasPrefix(table, "«") {
				return nil, fmt.Errorf("unresolved graph drain work table %s in %q", table, sql)
			}
			if after < end && tokens[after].word == "(" {
				continue
			}
			alias := table
			if after < end && tokens[after].word == "as" {
				after++
			}
			if after < end && mapIdentifier.MatchString(tokens[after].word) && !mapSQLKeywords[tokens[after].word] {
				alias = tokens[after].word
			}
			identity := false
			for i := start + 1; i+2 < from; i++ {
				if tokens[i].word == alias && tokens[i+1].word == "." && keys[table][tokens[i+2].word] {
					identity = true
				}
			}
			if !root && !identity {
				continue
			}
			if selected[table] == nil {
				selected[table] = map[string]bool{}
			}
			predicate := false
			for i := after; i < end; i++ {
				word := tokens[i].word
				if tokens[i].depth == depth {
					switch word {
					case "where", "order", "having", "on":
						predicate = true
						continue
					}
				}
				if !predicate || !mapIdentifier.MatchString(word) || mapSQLKeywords[word] {
					continue
				}
				if i+2 < end && tokens[i+1].word == "." {
					if word == alias || word == table {
						selected[table][tokens[i+2].word] = true
					}
					i += 2
				} else if i == 0 || tokens[i-1].word != "." {
					if i+1 == end || tokens[i+1].word != "(" {
						selected[table][word] = true
					}
				}
			}
		}
	}
	return selected, nil
}

type mapWriteCandidate struct {
	kind, file, function, verb, table string
	columns                           map[string]bool
	position                          token.Pos
	offset, line                      int
	owner                             *mapSourceFunction
	sameDatabase                      bool
	sql                               string
}

func (w mapWriteCandidate) selected(queues map[string]map[string]bool) bool {
	if strings.HasPrefix(w.table, "graph_") {
		return true
	}
	columns, queue := queues[w.table]
	if !queue || !w.sameDatabase {
		return false
	}
	if w.verb == "insert into" || w.verb == "copy into" {
		return true
	}
	if w.verb != "update" {
		return false
	}
	for column := range w.columns {
		if columns[column] {
			return true
		}
	}
	return false
}

func mapSQLWrites(sql string) []mapWriteCandidate {
	tokens := mapSQLTokens(sql)
	var found []mapWriteCandidate
	for i := 0; i < len(tokens); i++ {
		start, verb, at := i, tokens[i].word, i+1
		switch verb {
		case "insert":
			if at >= len(tokens) || tokens[at].word != "into" {
				continue
			}
			at++
			verb = "insert into"
		case "delete":
			if at >= len(tokens) || tokens[at].word != "from" {
				continue
			}
			at++
			verb = "delete from"
		case "update":
			if i > 0 && (tokens[i-1].word == "do" || tokens[i-1].word == "for" || tokens[i-1].word == "key") {
				continue
			}
		default:
			continue
		}
		if at < len(tokens) && tokens[at].word == "only" {
			at++
		}
		table, after := mapSQLName(tokens, at)
		if table == "" {
			continue
		}
		if verb == "update" {
			if after < len(tokens) && tokens[after].word == "as" {
				after += 2
			} else if after < len(tokens) && tokens[after].word != "set" {
				after++
			}
			if after >= len(tokens) || tokens[after].word != "set" {
				continue
			}
		}
		if verb == "insert into" && after < len(tokens) && tokens[after].word != "(" && tokens[after].word != "values" && tokens[after].word != "select" && tokens[after].word != "as" && tokens[after].word != "default" && tokens[after].word != "with" {
			continue
		}
		write := mapWriteCandidate{verb: verb, table: table, offset: tokens[start].at, columns: map[string]bool{}}
		if verb == "update" {
			depth := tokens[after].depth
			for j := after + 1; j < len(tokens); j++ {
				word := tokens[j].word
				if tokens[j].depth < depth || tokens[j].depth == depth && (word == "where" || word == "from" || word == "returning" || word == ";") {
					break
				}
				if mapIdentifier.MatchString(word) && j+1 < len(tokens) && tokens[j+1].word == "=" {
					write.columns[word] = true
				}
				if word == "(" && tokens[j].depth == depth {
					end := j + 1
					for end < len(tokens) && !(tokens[end].word == ")" && tokens[end].depth == depth) {
						end++
					}
					if end+1 < len(tokens) && tokens[end+1].word == "=" {
						for k := j + 1; k < end; k++ {
							if mapIdentifier.MatchString(tokens[k].word) {
								write.columns[tokens[k].word] = true
							}
						}
					}
				}
			}
		}
		found = append(found, write)
	}
	return found
}

// sourceDatabasePackages follows imports to Dispatch's store. A same-named table
// in another database is not evidence of a graph queue.
func (g *mapSourceGraph) sourceDatabasePackages() map[string]bool {
	connected := map[string]bool{"github.com/sjawhar/envoy/internal/dispatch/store": true}
	for changed := true; changed; {
		changed = false
		for _, file := range g.files {
			if connected[file.pkg] {
				continue
			}
			for _, imported := range file.imports {
				if connected[imported] {
					connected[file.pkg], changed = true, true
					break
				}
			}
		}
	}
	return connected
}

func (g *mapSourceGraph) candidates() ([]mapWriteCandidate, []error) {
	connected := g.sourceDatabasePackages()
	var found []mapWriteCandidate
	var failures []error
	for _, file := range g.files {
		g.environments.root = file.path
		seen := map[string]bool{}
		ast.Inspect(file.syntax, func(node ast.Node) bool {
			expression, ok := node.(ast.Expr)
			if !ok || !file.buildsAString(expression) {
				return true
			}
			// The outer string owns its literal pieces; a borrowed whole statement
			// belongs to its declaration, not to every use of that declaration.
			for parent := g.parents[node]; parent != nil; parent = g.parents[parent] {
				if outer, ok := parent.(ast.Expr); ok && file.buildsAString(outer) {
					return true
				}
				if _, ok := parent.(*ast.CallExpr); ok {
					break
				}
			}
			recordedSource := false
			for _, value := range g.strings(mapSourceRef{file, expression, nil}, map[ast.Expr]bool{}) {
				text := value.text()
				if !recordedSource && mapSQLInterest.MatchString(text) {
					g.sqlSources = append(g.sqlSources, mapSourceRef{file: file, expr: expression})
					recordedSource = true
				}
				for _, write := range mapSQLWrites(text) {
					at := 0
					var origin segment
					for _, piece := range value {
						if write.offset < at+len(piece.text) {
							origin = piece
							break
						}
						at += len(piece.text)
					}
					if origin.borrowed {
						continue
					}
					write.kind, write.file, write.function = "sql", mapSourcePath(file.path), g.inside(file, expression)
					write.line = origin.slice(write.offset-at, write.offset-at).line
					write.position, write.owner = expression.Pos(), g.owners[expression]
					write.sameDatabase = connected[file.pkg] || strings.HasPrefix(file.path, dispatchSourcePrefix)
					write.sql = text
					key := fmt.Sprintf("%d:%d:%d:%s:%s:%s", expression.Pos(), origin.line, write.offset-at, origin.text, write.verb, write.table)
					if seen[key] {
						continue
					}
					seen[key] = true
					if strings.HasPrefix(write.table, "«") && write.sameDatabase {
						failures = append(failures, fmt.Errorf("%s:%d %s: unresolved SQL write table %s", write.file, write.line, write.function, write.table))
						continue
					}
					found = append(found, write)
				}
			}
			return true
		})
	}
	return found, failures
}

// A scalar debt row is positive evidence in addition to range and registered
// queues: a graph-writing pass records and reads back a marker, and a graph-writing
// drain settles that same persisted marker. Fleet and lease reads alone prove none.
func (g *mapSourceGraph) graphQueues(candidates []mapWriteCandidate) (map[string]map[string]bool, []error) {
	queues, failures := g.queues()
	invocationStart := len(g.invocationFailures)
	contexts := map[*mapSourceFunction][]*mapSourceEnv{}
	writingContexts := func(fn *mapSourceFunction) []*mapSourceEnv {
		if fn == nil || !fn.graph && !fn.parametric {
			return nil
		}
		if known, found := contexts[fn]; found {
			return known
		}
		var writing []*mapSourceEnv
		for _, env := range g.sourceContexts(fn, map[*mapSourceFunction]bool{}) {
			if g.writesGraphIn(fn.file, fn.body, env, map[*mapSourceFunction]bool{fn: true}) {
				writing = append(writing, env)
			}
		}
		contexts[fn] = writing
		return writing
	}
	type scalarWriteKey struct {
		position    token.Pos
		verb, table string
	}
	admitted := map[scalarWriteKey]bool{}
	for _, write := range candidates {
		if write.sameDatabase && (write.verb == "insert into" || write.verb == "update") {
			admitted[scalarWriteKey{write.position, write.verb, write.table}] = true
		}
	}
	// SQL and callback evidence must use the same incoming environment. A
	// function's may-write summary does not make its quiet calls into writers.
	var boundWrites []mapWriteCandidate
	var boundReads []string
	for _, source := range g.sqlSources {
		owner := g.owners[source.expr]
		g.environments.root = source.file.path + " " + g.inside(source.file, source.expr)
		for _, env := range writingContexts(owner) {
			for _, value := range g.strings(mapSourceRef{source.file, source.expr, env}, map[ast.Expr]bool{}) {
				text := value.text()
				boundReads = append(boundReads, text)
				for _, write := range mapSQLWrites(text) {
					if admitted[scalarWriteKey{source.expr.Pos(), write.verb, write.table}] {
						write.sql = text
						boundWrites = append(boundWrites, write)
					}
				}
			}
		}
	}
	returned := map[string]map[string]bool{}
	for _, write := range boundWrites {
		if write.verb != "insert into" && write.verb != "update" {
			continue
		}
		tokens := mapSQLTokens(write.sql)
		for i, token := range tokens {
			if token.word != "returning" {
				continue
			}
			if returned[write.table] == nil {
				returned[write.table] = map[string]bool{}
			}
			for _, output := range tokens[i+1:] {
				if output.word == ";" {
					break
				}
				if mapIdentifier.MatchString(output.word) && !mapSQLKeywords[output.word] {
					returned[write.table][output.word] = true
				}
			}
		}
	}
	scalar := map[string]bool{}
	for _, write := range boundWrites {
		if write.verb != "update" {
			continue
		}
		tokens := mapSQLTokens(write.sql)
		for i := 1; i+1 < len(tokens); i++ {
			if tokens[i].word == "=" && tokens[i+1].word == "null" && returned[write.table][tokens[i-1].word] {
				if queues[write.table] == nil {
					queues[write.table] = map[string]bool{}
				}
				queues[write.table][tokens[i-1].word] = true
				scalar[write.table] = true
			}
		}
	}
	for _, query := range boundReads {
		tokens := mapSQLTokens(query)
		for at, token := range tokens {
			if token.word != "from" {
				continue
			}
			table, _ := mapSQLName(tokens, at+1)
			if !scalar[table] {
				continue
			}
			start := at - 1
			for start >= 0 && !(tokens[start].word == "select" && tokens[start].depth == token.depth) {
				start--
			}
			for _, column := range tokens[start+1 : at] {
				if mapIdentifier.MatchString(column.word) && !mapSQLKeywords[column.word] && column.word != table {
					queues[table][column.word] = true
				}
			}
		}
	}
	// A scalar read can supply persisted work even when no range statement
	// surrounds it. An unresolved table there is a finding, not an exclusion.
	unresolved := map[string]bool{}
	for _, fn := range g.functions {
		g.environments.root = fn.file.path + " " + fn.name
		for _, env := range writingContexts(fn) {
			ast.Inspect(fn.body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				selector, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || selector.Sel.Name != "QueryRow" || len(call.Args) < 2 {
					return true
				}
				for _, value := range g.strings(mapSourceRef{fn.file, call.Args[1], env}, map[ast.Expr]bool{}) {
					tokens := mapSQLTokens(value.text())
					for at, token := range tokens {
						if token.word != "from" && token.word != "join" {
							continue
						}
						table, _ := mapSQLName(tokens, at+1)
						if !strings.HasPrefix(table, "«") {
							continue
						}
						where := fmt.Sprintf("%s:%d %s", mapSourcePath(fn.file.path), g.positions.Position(call.Pos()).Line, fn.name)
						if !unresolved[where+table] {
							unresolved[where+table] = true
							failures = append(failures, fmt.Errorf("%s: unresolved scalar read that could supply graph work: %s", where, table))
						}
					}
				}
				return true
			})
		}
	}
	failures = append(failures, g.invocationFailures[invocationStart:]...)
	return queues, failures
}

var mapSQLInterest = regexp.MustCompile(`(?i)\b(?:select|returning|insert|update|delete)\b`)

var mapFunctionHeader = regexp.MustCompile(`(?is)^\s*create\s+(?:or\s+replace\s+)?function\s+((?:"[^"]+"|[a-z_][a-z_0-9]*)(?:\s*\.\s*(?:"[^"]+"|[a-z_][a-z_0-9]*))?)\s*\(`)
var mapDollarBody = regexp.MustCompile(`\$(?:[A-Za-z_][A-Za-z_0-9]*)?\$`)

func mapMigrationWrites(root string, queues map[string]map[string]bool) ([]mapWriteCandidate, error) {
	var found []mapWriteCandidate
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			name := entry.Name()
			if path != root && (name == "vendor" || name == "node_modules" || name == "testdata" ||
				name == "dist" || name == "build" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(entry.Name(), ".up.sql") {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		relative, err := repositoryPath(root, path)
		if err != nil {
			return err
		}
		file := mapSourcePath(relative)
		sameDatabase := strings.HasPrefix(relative, storeMigrations+"/")
		top := false
		for _, statement := range pgmigrate.Statements(string(source)) {
			if header := mapFunctionHeader.FindStringSubmatchIndex(statement); header != nil {
				body, err := mapSQLFunctionBody(statement[header[1]:])
				if err != nil {
					return fmt.Errorf("%s: %w", file, err)
				}
				name := statement[header[2]:header[3]]
				parts := strings.Split(strings.ReplaceAll(name, `"`, ""), ".")
				name = strings.ToLower(strings.TrimSpace(parts[len(parts)-1]))
				for _, write := range mapSQLWrites(body) {
					write.kind, write.file, write.function, write.sameDatabase = "trigger", file, name, sameDatabase
					found = append(found, write)
				}
				continue
			}
			// TouchedTables shares the census's distinction between a definition
			// and the statements the migration itself executes.
			touched := pgmigrate.TouchedTables(statement)
			for _, write := range mapSQLWrites(statement) {
				write.sameDatabase = sameDatabase
				if slices.Contains(touched, write.table) && write.selected(queues) {
					top = true
				}
			}
		}
		if top {
			found = append(found, mapWriteCandidate{kind: "migration", file: file, function: "-", verb: "-", sameDatabase: sameDatabase})
		}
		return nil
	})
	return found, err
}

var mapQuotedFunctionBody = regexp.MustCompile(`(?is)\bas\s+'((?:''|[^'])*)'`)
var mapAtomicFunctionBody = regexp.MustCompile(`(?is)\bbegin\s+atomic\b`)

func mapSQLFunctionBody(statement string) (string, error) {
	if tag := mapDollarBody.FindStringIndex(statement); tag != nil {
		close := strings.LastIndex(statement[tag[1]:], statement[tag[0]:tag[1]])
		if close < 0 {
			return "", fmt.Errorf("unterminated SQL function body")
		}
		return statement[tag[1] : tag[1]+close], nil
	}
	if quoted := mapQuotedFunctionBody.FindStringSubmatch(statement); quoted != nil {
		return strings.ReplaceAll(quoted[1], "''", "'"), nil
	}
	if atomic := mapAtomicFunctionBody.FindStringIndex(statement); atomic != nil {
		return statement[atomic[1]:], nil
	}
	return "", fmt.Errorf("unresolved SQL function body %q", statement)
}

type mapCopyTarget struct {
	table     string
	origin    mapSourceRef
	forwarded bool
	operation *ast.CallExpr
	file      *mapSourceFile
}

func mapCopyTable(g *mapSourceGraph, ref mapSourceRef, origin mapSourceRef, active map[ast.Node]bool) []mapCopyTarget {
	if ref.expr == nil || active[ref.expr] {
		return []mapCopyTarget{{origin: origin}}
	}
	active[ref.expr] = true
	defer delete(active, ref.expr)
	if origin.expr == nil {
		origin = ref
	}
	switch n := ast.Unparen(ref.expr).(type) {
	case *ast.Ident:
		if values, bound := ref.env.lookup(n.Obj); bound {
			var targets []mapCopyTarget
			for _, value := range values {
				targets = append(targets, mapCopyTable(g, value, value, active)...)
			}
			return targets
		}
		if n.Obj != nil {
			if _, parameter := n.Obj.Decl.(*ast.Field); parameter {
				return []mapCopyTarget{{origin: ref, forwarded: true}}
			}
			if values := g.objects[n.Obj]; len(values) > 0 {
				var targets []mapCopyTarget
				for _, value := range sourceRefsWithEnv(values, ref.env) {
					targets = append(targets, mapCopyTable(g, value, origin, active)...)
				}
				return targets
			}
		}
	case *ast.CompositeLit:
		if len(n.Elts) > 0 {
			return mapCopyTable(g, mapSourceRef{ref.file, n.Elts[len(n.Elts)-1], ref.env}, origin, active)
		}
	case *ast.BasicLit:
		if n.Kind == token.STRING {
			if table, err := strconv.Unquote(n.Value); err == nil {
				return []mapCopyTarget{{table: strings.ToLower(table), origin: origin}}
			}
		}
	case *ast.CallExpr, *ast.SelectorExpr, *ast.UnaryExpr:
		var targets []mapCopyTarget
		for _, value := range g.references(ref) {
			if value.expr != ref.expr {
				targets = append(targets, mapCopyTable(g, value, origin, active)...)
			}
		}
		if len(targets) > 0 {
			return targets
		}
	}
	var targets []mapCopyTarget
	for _, value := range g.strings(ref, map[ast.Expr]bool{}) {
		table := value.text()
		if table != "" && !strings.Contains(table, "«") {
			targets = append(targets, mapCopyTarget{table: strings.ToLower(table), origin: origin})
		} else {
			targets = append(targets, mapCopyTarget{origin: origin})
		}
	}
	if len(targets) == 0 {
		targets = append(targets, mapCopyTarget{origin: origin})
	}
	return targets
}

func (g *mapSourceGraph) copyTables(file *mapSourceFile, call *ast.CallExpr, env *mapSourceEnv, active map[ast.Node]bool) []mapCopyTarget {
	if active[call] {
		return nil
	}
	active[call] = true
	defer delete(active, call)
	if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "CopyFrom" && len(call.Args) > 1 {
		targets := mapCopyTable(g, mapSourceRef{file, call.Args[1], env}, mapSourceRef{}, active)
		for at := range targets {
			targets[at].operation, targets[at].file = call, file
		}
		return targets
	}
	var targets []mapCopyTarget
	for _, fn := range g.referenceTargets(file, call, env) {
		if !fn.copies || active[fn.body] {
			continue
		}
		active[fn.body] = true
		bound := g.bind(fn, mapSourceRef{file, call, env}, call)
		ast.Inspect(fn.body, func(node ast.Node) bool {
			if inner, ok := node.(*ast.CallExpr); ok {
				targets = append(targets, g.copyTables(fn.file, inner, bound, active)...)
			}
			return true
		})
		delete(active, fn.body)
	}
	return targets
}

type mapWorkColumn struct {
	table, column string
}

type mapWorkProjection struct {
	columns   map[string][]mapWorkColumn
	order     []string
	ambiguous map[string]bool
	wildcards []mapWorkRelation
	work      map[string]map[string]bool
}

type mapWorkRelation struct {
	alias, table string
	projection   *mapWorkProjection
	work         bool
}

type mapWorkDefinition struct {
	tokens  []mapSQLToken
	columns []string
}

// This is column lineage over the existing token stream, not a SQL interpreter.
// Only a required selector column must resolve; opaque unused projections do
// not conceal another projection's known lineage.
type mapWorkReader struct {
	keys          map[string]map[string]bool
	functions     map[string][]mapWorkFunction
	definitions   map[string][]*mapWorkDefinition
	active        map[*mapWorkDefinition]bool
	completed     map[*mapWorkDefinition]*mapWorkProjection
	functionStack map[string]bool
	functionCache map[string]*mapWorkProjection
}

func mapWorkSelectionsWithFunctions(sql string, keys map[string]map[string]bool, functions map[string][]mapWorkFunction) (map[string]map[string]bool, error) {
	selected, err := mapDirectWorkSelections(sql, keys)
	if err != nil {
		return nil, err
	}
	reader := &mapWorkReader{keys: keys, functions: functions, functionStack: map[string]bool{}, functionCache: map[string]*mapWorkProjection{}}
	projection, err := reader.readSQL(sql)
	if err != nil {
		return nil, err
	}
	mapMergeWork(selected, projection.work)
	return selected, nil
}

func mapMergeWork(into, from map[string]map[string]bool) {
	for table, columns := range from {
		if strings.HasPrefix(table, "graph_") {
			continue
		}
		if into[table] == nil {
			into[table] = map[string]bool{}
		}
		for column := range columns {
			into[table][column] = true
		}
	}
}

func mapSQLClose(tokens []mapSQLToken, open int) int {
	for at := open + 1; at < len(tokens); at++ {
		if tokens[at].word == ")" && tokens[at].depth == tokens[open].depth {
			return at
		}
	}
	return -1
}

func (reader *mapWorkReader) readSQL(sql string) (*mapWorkProjection, error) {
	tokens := mapSQLTokens(sql)
	reader.definitions = map[string][]*mapWorkDefinition{}
	reader.active = map[*mapWorkDefinition]bool{}
	reader.completed = map[*mapWorkDefinition]*mapWorkProjection{}
	for at := 1; at+1 < len(tokens); at++ {
		if tokens[at].word != "as" {
			continue
		}
		open := at + 1
		if tokens[open].word == "not" {
			open++
		}
		if open < len(tokens) && tokens[open].word == "materialized" {
			open++
		}
		if open >= len(tokens) || tokens[open].word != "(" {
			continue
		}
		close := mapSQLClose(tokens, open)
		if close < 0 || open+1 == close || tokens[open+1].word != "select" && tokens[open+1].word != "with" {
			continue
		}
		name := at - 1
		var columns []string
		if tokens[name].word == ")" {
			start := name - 1
			for start >= 0 && !(tokens[start].word == "(" && tokens[start].depth == tokens[name].depth) {
				start--
			}
			if start < 1 {
				continue
			}
			for _, token := range tokens[start+1 : name] {
				if token.word != "," {
					columns = append(columns, token.word)
				}
			}
			name = start - 1
		}
		if mapIdentifier.MatchString(tokens[name].word) {
			definition := &mapWorkDefinition{tokens: tokens[open+1 : close], columns: columns}
			reader.definitions[tokens[name].word] = append(reader.definitions[tokens[name].word], definition)
		}
	}
	return reader.project(tokens)
}

func (projection *mapWorkProjection) rename(names []string) error {
	if len(names) == 0 {
		return nil
	}
	if len(names) != len(projection.order) {
		return fmt.Errorf("unresolved work-column lineage: %d declared columns for %d projections", len(names), len(projection.order))
	}
	columns := map[string][]mapWorkColumn{}
	ambiguous := map[string]bool{}
	for at, name := range names {
		if _, duplicate := columns[name]; duplicate {
			ambiguous[name] = true
		}
		columns[name] = projection.columns[projection.order[at]]
	}
	projection.columns, projection.order, projection.ambiguous = columns, slices.Clone(names), ambiguous
	projection.wildcards = nil
	return nil
}

func (reader *mapWorkReader) definition(name string) (*mapWorkProjection, error) {
	definitions := reader.definitions[name]
	if len(definitions) != 1 {
		return nil, fmt.Errorf("ambiguous work-column lineage for CTE %s", name)
	}
	definition := definitions[0]
	if reader.active[definition] {
		return nil, fmt.Errorf("recursive work-column lineage for CTE %s", name)
	}
	if completed := reader.completed[definition]; completed != nil {
		return completed, nil
	}
	reader.active[definition] = true
	projection, err := reader.project(definition.tokens)
	delete(reader.active, definition)
	if err != nil {
		return nil, err
	}
	if err := projection.rename(definition.columns); err != nil {
		return nil, fmt.Errorf("CTE %s: %w", name, err)
	}
	reader.completed[definition] = projection
	return projection, nil
}

func (reader *mapWorkReader) function(name string, arguments int) (*mapWorkProjection, error) {
	key := fmt.Sprintf("%s/%d", name, arguments)
	if reader.functionStack[key] {
		return nil, fmt.Errorf("recursive SQL work function %s", key)
	}
	if cached := reader.functionCache[key]; cached != nil {
		return cached, nil
	}
	var definitions []mapWorkFunction
	for _, definition := range reader.functions[name] {
		if definition.arguments == arguments {
			definitions = append(definitions, definition)
		}
	}
	if len(definitions) != 1 {
		return nil, fmt.Errorf("ambiguous SQL work function %s: %d matching definitions", key, len(definitions))
	}
	definition := definitions[0]
	reader.functionStack[key] = true
	nested := &mapWorkReader{keys: reader.keys, functions: reader.functions, functionStack: reader.functionStack, functionCache: reader.functionCache}
	projection, err := nested.readSQL(definition.body)
	delete(reader.functionStack, key)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", definition.file, name, err)
	}
	direct, err := mapDirectWorkSelections(definition.body, reader.keys)
	if err != nil {
		return nil, err
	}
	mapMergeWork(projection.work, direct)
	if err := projection.rename(definition.columns); err != nil {
		return nil, fmt.Errorf("%s %s: %w", definition.file, name, err)
	}
	reader.functionCache[key] = projection
	return projection, nil
}

func (relation mapWorkRelation) column(name string) ([]mapWorkColumn, error) {
	if relation.projection == nil {
		return []mapWorkColumn{{relation.table, name}}, nil
	}
	projection := relation.projection
	if projection.ambiguous[name] {
		return nil, fmt.Errorf("ambiguous work-column lineage for %s.%s", relation.alias, name)
	}
	if columns, found := projection.columns[name]; found {
		if len(columns) == 0 {
			return nil, fmt.Errorf("unresolved work-column lineage for %s.%s", relation.alias, name)
		}
		return columns, nil
	}
	if len(projection.wildcards) == 1 {
		return projection.wildcards[0].column(name)
	}
	return nil, fmt.Errorf("unresolved work-column lineage for %s.%s", relation.alias, name)
}

func mapExpressionColumns(tokens []mapSQLToken, relations []mapWorkRelation, required bool) ([]mapWorkColumn, error) {
	var columns []mapWorkColumn
	add := func(values []mapWorkColumn) {
		for _, value := range values {
			if !slices.Contains(columns, value) {
				columns = append(columns, value)
			}
		}
	}
	subquery := slices.ContainsFunc(tokens, func(token mapSQLToken) bool { return token.word == "select" })
	for at := 0; at < len(tokens); at++ {
		word := tokens[at].word
		if !mapIdentifier.MatchString(word) || mapSQLKeywords[word] {
			continue
		}
		if at+2 < len(tokens) && tokens[at+1].word == "." {
			for _, relation := range relations {
				if relation.alias == word || relation.table == word {
					values, err := relation.column(tokens[at+2].word)
					if err != nil && required {
						return nil, err
					}
					add(values)
				}
			}
			at += 2
			continue
		}
		if subquery || at > 0 && (tokens[at-1].word == "." || tokens[at-1].word == ":" || tokens[at-1].word == "$") ||
			at+1 < len(tokens) && tokens[at+1].word == "(" {
			continue
		}
		var matches []mapWorkRelation
		for _, relation := range relations {
			if relation.projection == nil {
				matches = append(matches, relation)
			} else if _, found := relation.projection.columns[word]; found || len(relation.projection.wildcards) > 0 {
				matches = append(matches, relation)
			}
		}
		if len(matches) == 0 && required && len(relations) == 1 && relations[0].projection != nil {
			return nil, fmt.Errorf("unresolved work-column lineage for %s.%s", relations[0].alias, word)
		}
		for _, relation := range matches {
			values, err := relation.column(word)
			if err != nil && required {
				return nil, err
			}
			add(values)
		}
	}
	return columns, nil
}

func (reader *mapWorkReader) project(tokens []mapSQLToken) (*mapWorkProjection, error) {
	projection := &mapWorkProjection{columns: map[string][]mapWorkColumn{}, ambiguous: map[string]bool{}, work: map[string]map[string]bool{}}
	depth := int(^uint(0) >> 1)
	for _, token := range tokens {
		if token.word == "select" && token.depth < depth {
			depth = token.depth
		}
	}
	for start, token := range tokens {
		if token.word != "select" || token.depth != depth {
			continue
		}
		end, from := len(tokens), -1
		for at := start + 1; at < len(tokens); at++ {
			if tokens[at].depth < depth || tokens[at].depth == depth && (tokens[at].word == "union" || tokens[at].word == ";") {
				end = at
				break
			}
			if tokens[at].depth == depth && tokens[at].word == "from" && from < 0 {
				from = at
			}
		}
		if from < 0 {
			continue
		}
		var relations []mapWorkRelation
		for at := from; at < end; at++ {
			if tokens[at].depth != depth || tokens[at].word != "from" && tokens[at].word != "join" {
				continue
			}
			root := tokens[at].word == "from"
			next := at + 1
			if next < end && (tokens[next].word == "only" || tokens[next].word == "lateral") {
				next++
			}
			if next >= end {
				continue
			}
			relation := mapWorkRelation{work: root}
			after := next
			if tokens[next].word == "(" {
				close := mapSQLClose(tokens, next)
				if close < 0 {
					return nil, fmt.Errorf("unresolved derived work relation")
				}
				derived, err := reader.project(tokens[next+1 : close])
				if err != nil {
					return nil, err
				}
				relation.projection, after = derived, close+1
			} else {
				name, nameEnd := mapSQLName(tokens, next)
				if name == "" {
					continue
				}
				if strings.HasPrefix(name, "«") {
					return nil, fmt.Errorf("unresolved graph drain work table %s", name)
				}
				relation.alias, relation.table, after = name, name, nameEnd
				if after < end && tokens[after].word == "(" {
					close := mapSQLClose(tokens, after)
					if close < 0 {
						return nil, fmt.Errorf("unresolved SQL work function %s", name)
					}
					if len(reader.functions[name]) == 0 {
						continue
					}
					arguments := 0
					if close > after+1 {
						arguments = 1
						for _, arg := range tokens[after+1 : close] {
							if arg.word == "," && arg.depth == tokens[after].depth+1 {
								arguments++
							}
						}
					}
					function, err := reader.function(name, arguments)
					if err != nil {
						return nil, err
					}
					relation.projection, relation.table, after = function, "", close+1
				} else if len(reader.definitions[name]) > 0 {
					definition, err := reader.definition(name)
					if err != nil {
						return nil, err
					}
					relation.projection, relation.table = definition, ""
				}
			}
			if after < end && tokens[after].word == "as" {
				after++
			}
			if after < end && tokens[after].depth == depth && mapIdentifier.MatchString(tokens[after].word) && !mapSQLKeywords[tokens[after].word] {
				relation.alias = tokens[after].word
			}
			if !root {
				for at := start + 1; at+2 < from; at++ {
					if tokens[at].word == relation.alias && tokens[at+1].word == "." {
						columns, _ := relation.column(tokens[at+2].word)
						for _, column := range columns {
							relation.work = relation.work || reader.keys[column.table][column.column]
						}
					}
				}
			}
			relations = append(relations, relation)
			if relation.work {
				if relation.projection != nil {
					mapMergeWork(projection.work, relation.projection.work)
				} else if !strings.HasPrefix(relation.table, "graph_") && projection.work[relation.table] == nil {
					projection.work[relation.table] = map[string]bool{}
				}
			}
		}
		parts := [][]mapSQLToken{}
		part := start + 1
		if part < from && (tokens[part].word == "distinct" || tokens[part].word == "all") {
			part++
			if part+1 < from && tokens[part].word == "on" && tokens[part+1].word == "(" {
				part = mapSQLClose(tokens, part+1) + 1
			}
		}
		for at := part; at < from; at++ {
			if tokens[at].word == "," && tokens[at].depth == depth {
				parts = append(parts, tokens[part:at])
				part = at + 1
			}
		}
		parts = append(parts, tokens[part:from])
		var order []string
		for index, expression := range parts {
			if len(expression) == 0 {
				continue
			}
			name := ""
			for at := 0; at+1 < len(expression); at++ {
				if expression[at].word == "as" && expression[at].depth == depth {
					name, expression = expression[at+1].word, expression[:at]
					break
				}
			}
			if name == "" {
				last := len(expression) - 1
				if mapIdentifier.MatchString(expression[last].word) && !mapSQLKeywords[expression[last].word] {
					name = expression[last].word
					if last > 0 && expression[last-1].word != "." && expression[last-1].word != ":" {
						expression = expression[:last]
					}
				} else {
					name = fmt.Sprintf("$column%d", index)
				}
			}
			if len(expression) == 1 && expression[0].word == "*" {
				projection.wildcards = append(projection.wildcards, relations...)
			} else if len(expression) == 3 && expression[1].word == "." && expression[2].word == "*" {
				for _, relation := range relations {
					if relation.alias == expression[0].word {
						projection.wildcards = append(projection.wildcards, relation)
					}
				}
			}
			columns, err := mapExpressionColumns(expression, relations, false)
			if err != nil {
				return nil, err
			}
			if len(projection.order) > 0 && index < len(projection.order) {
				name = projection.order[index]
			}
			if _, duplicate := projection.columns[name]; duplicate && len(projection.order) == 0 {
				projection.ambiguous[name] = true
			}
			for _, column := range columns {
				if !slices.Contains(projection.columns[name], column) {
					projection.columns[name] = append(projection.columns[name], column)
				}
			}
			if _, exists := projection.columns[name]; !exists {
				projection.columns[name] = nil
			}
			order = append(order, name)
		}
		if len(projection.order) == 0 {
			projection.order = order
		}
		predicate := false
		nestedSelect := -1
		for at := from + 1; at < end; at++ {
			if tokens[at].depth == depth {
				switch tokens[at].word {
				case "where", "on", "order", "group", "having":
					predicate = true
					continue
				case "join", "limit", "offset", "for":
					predicate = false
				}
			}
			if !predicate {
				continue
			}
			if tokens[at].word == "select" && tokens[at].depth > depth {
				nestedSelect = tokens[at].depth
			}
			if nestedSelect >= 0 && tokens[at].depth < nestedSelect {
				nestedSelect = -1
			}
			qualified := at+2 < end && tokens[at+1].word == "."
			if nestedSelect >= 0 && !qualified {
				continue
			}
			if at+1 < end && tokens[at+1].word == "(" ||
				at > 0 && (tokens[at-1].word == ":" || tokens[at-1].word == "$") {
				continue
			}
			stop := at + 1
			if stop+1 < end && tokens[stop].word == "." {
				stop += 2
			}
			columns, err := mapExpressionColumns(tokens[at:stop], relations, true)
			if err != nil {
				return nil, err
			}
			for _, column := range columns {
				if projection.work[column.table] != nil {
					projection.work[column.table][column.column] = true
				}
			}
			at = stop - 1
		}
	}
	return projection, nil
}
