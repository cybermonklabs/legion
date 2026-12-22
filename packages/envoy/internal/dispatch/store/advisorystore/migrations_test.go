package advisorystore

//ci:reads packages/envoy/internal/dispatch/store/migrations/* TestEveryMigrationLockNamesARow loads these migrations as the runner does and reads the live SQL functions and other statements of each order it applies them in.

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type migration struct{ name, sql string }

type token struct {
	text string
	kind byte // w word or identifier, s string, d dollar body, n number, p punctuation
}

func sqlTokens(sql string) []token {
	var tokens []token
	for sql = strings.TrimSpace(sql); sql != ""; sql = strings.TrimSpace(sql) {
		switch {
		case strings.HasPrefix(sql, "--"):
			i := strings.IndexAny(sql, "\r\n")
			if i < 0 {
				return tokens
			}
			sql = sql[i:]
		case strings.HasPrefix(sql, "/*"):
			sql = afterBlockComment(sql)
		case sql[0] == '\'' || sql[0] == '"' || len(sql) > 1 && (sql[0] == 'E' || sql[0] == 'e') && sql[1] == '\'':
			escape := sql[0] == 'E' || sql[0] == 'e'
			if escape {
				sql = sql[1:]
			}
			quote := sql[0]
			i := 1
			for i < len(sql) {
				if sql[i] == quote {
					if i+1 < len(sql) && sql[i+1] == quote {
						i += 2
						continue
					}
					break
				}
				if escape && sql[i] == '\\' && i+1 < len(sql) {
					i++
				}
				i++
			}
			text := strings.ReplaceAll(sql[1:i], string([]byte{quote, quote}), string(quote))
			kind := byte('s')
			if quote == '"' {
				kind = 'w'
			}
			tokens = append(tokens, token{text, kind})
			sql = sql[min(i+1, len(sql)):]
		case sql[0] == '$':
			end := 1
			if end < len(sql) && identStart(sql[end]) {
				for end < len(sql) && (identStart(sql[end]) || digit(sql[end])) {
					end++
				}
			}
			if end < len(sql) && sql[end] == '$' {
				tag := sql[:end+1]
				body, rest, _ := strings.Cut(sql[end+1:], tag)
				tokens, sql = append(tokens, token{body, 'd'}), rest
			} else {
				for end < len(sql) && digit(sql[end]) {
					end++
				}
				tokens, sql = append(tokens, token{sql[:end], 'w'}), sql[end:]
			}
		case identStart(sql[0]) || digit(sql[0]):
			i := 1
			for i < len(sql) && (identStart(sql[i]) || digit(sql[i]) || sql[i] == '$') {
				i++
			}
			kind := byte('w')
			if digit(sql[0]) {
				kind = 'n'
			}
			tokens, sql = append(tokens, token{strings.ToLower(sql[:i]), kind}), sql[i:]
		default:
			tokens, sql = append(tokens, token{sql[:1], 'p'}), sql[1:]
		}
	}
	return tokens
}

func digit(b byte) bool { return b >= '0' && b <= '9' }
func identStart(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b == '_' || b >= 0x80
}

func (t token) is(kind byte, text string) bool          { return t.kind == kind && t.text == text }
func wordAt(ts []token, i int, text string) bool        { return i < len(ts) && ts[i].is('w', text) }
func punctuationAt(ts []token, i int, text string) bool { return i < len(ts) && ts[i].is('p', text) }

// arguments returns the comma-separated expressions inside the parenthesis at open.
func arguments(ts []token, open int) ([][]token, int) {
	var result [][]token
	start, depth := open+1, 0
	for i := start; i < len(ts); i++ {
		switch {
		case ts[i].is('p', "(") || ts[i].is('p', "["):
			depth++
		case ts[i].is('p', "]"):
			depth--
		case ts[i].is('p', ")"):
			if depth != 0 {
				depth--
				continue
			}
			if i > start {
				result = append(result, ts[start:i])
			}
			return result, i + 1
		case depth == 0 && ts[i].is('p', ","):
			result = append(result, ts[start:i])
			start = i + 1
		}
	}
	return nil, len(ts)
}

func functionID(ts []token, i int) (name, id string, rest []token) {
	if wordAt(ts, i, "if") && wordAt(ts, i+1, "exists") {
		i += 2
	}
	if i >= len(ts) || ts[i].kind != 'w' {
		return "", "", nil
	}
	name = ts[i].text
	i++
	if punctuationAt(ts, i, ".") && i+1 < len(ts) {
		if name == "public" {
			name = ts[i+1].text
		} else {
			name += "." + ts[i+1].text
		}
		i += 2
	}
	if !punctuationAt(ts, i, "(") {
		return name, "", ts[i:]
	}
	args, end := arguments(ts, i)
	types := make([]string, 0, len(args))
	for _, arg := range args {
		if wordAt(arg, 0, "out") {
			continue
		}
		if wordAt(arg, 0, "in") || wordAt(arg, 0, "inout") || wordAt(arg, 0, "variadic") {
			arg = arg[1:]
		}
		for i, tok := range arg {
			if tok.is('w', "default") || tok.is('p', "=") {
				arg = arg[:i]
				break
			}
		}
		// When an argument starts with two words, its first is the argument name, except
		// for PostgreSQL's built-in types whose names are written as several words.
		if len(arg) > 1 && arg[0].kind == 'w' && arg[1].kind == 'w' {
			switch arg[0].text {
			case "double", "character", "bit", "national", "timestamp", "time":
			default:
				arg = arg[1:]
			}
		}
		var typ strings.Builder
		for _, tok := range arg {
			typ.WriteString(tok.text)
		}
		s := strings.TrimPrefix(typ.String(), "pg_catalog.")
		// The aliases used in these migrations are PostgreSQL's built-in type names.
		for _, alias := range [][2]string{{"int", "integer"}, {"int4", "integer"}, {"int8", "bigint"}, {"bool", "boolean"}, {"float8", "doubleprecision"}, {"timestamptz", "timestampwithtimezone"}} {
			if s == alias[0] || s == alias[0]+"[]" {
				s = alias[1] + strings.TrimPrefix(s, alias[0])
				break
			}
		}
		types = append(types, s)
	}
	return name, name + "(" + strings.Join(types, ",") + ")", ts[end:]
}

type sqlUnit struct {
	name, file string
	tokens     []token
	function   bool
}

// liveLockProblems judges the advisory locks of orders, each order in which a database applies the
// migrations' statements (readApplyOrders): every statement an order runs outside a function, and
// every function live once an order has run.
func liveLockProblems(orders [][]migration, functions, files map[string][]*Row) []string {
	var statements []sqlUnit
	for _, migrations := range orders {
		live := make(map[string]sqlUnit)
		for _, migration := range migrations {
			tokens := sqlTokens(migration.sql)
			for len(tokens) > 0 {
				i := slices.Index(tokens, token{";", 'p'})
				if i < 0 {
					i = len(tokens)
				}
				ts := tokens[:i]
				tokens = tokens[min(i+1, len(tokens)):]
				if len(ts) == 0 {
					continue
				}
				create := 1
				if wordAt(ts, 1, "or") && wordAt(ts, 2, "replace") {
					create = 3
				}
				switch {
				case wordAt(ts, 0, "create") && wordAt(ts, create, "function"):
					name, id, rest := functionID(ts, create+1)
					body := rest
					for i := 0; i+1 < len(rest); i++ {
						if rest[i].is('w', "as") && (rest[i+1].kind == 'd' || rest[i+1].kind == 's') {
							body = sqlTokens(rest[i+1].text)
							break
						}
					}
					live[id] = sqlUnit{name, migration.name, body, true}
				case wordAt(ts, 0, "drop") && wordAt(ts, 1, "function"):
					for ts = ts[2:]; len(ts) != 0; {
						name, id, rest := functionID(ts, 0)
						if id != "" {
							delete(live, id)
						} else {
							for k, unit := range live {
								if unit.name == name {
									delete(live, k)
								}
							}
						}
						if !punctuationAt(rest, 0, ",") {
							break
						}
						ts = rest[1:]
					}
				case wordAt(ts, 0, "do"):
					for _, tok := range ts[1:] {
						if tok.kind == 'd' || tok.kind == 's' {
							statements = append(statements, sqlUnit{"DO block", migration.name, sqlTokens(tok.text), false})
							break
						}
					}
				default:
					statements = append(statements, sqlUnit{"top-level " + ts[0].text, migration.name, ts, false})
				}
			}
		}
		for _, unit := range live {
			statements = append(statements, unit)
		}
	}
	// listed is the list that names unit's takes, the key it names them under there, and the rows
	// it gives them: a function's in functions, by its name; any other statement's in files, by
	// its migration's file.
	listed := func(unit sqlUnit) (list, key string, rows []*Row) {
		if unit.function {
			return "SQLFunctions", unit.name, functions[unit.name]
		}
		return "SQLMigrations", unit.file, files[unit.file]
	}
	var problems []string
	seen := make(map[string]bool)
	for _, unit := range statements {
		for i, tok := range unit.tokens {
			if tok.kind != 'w' || !punctuationAt(unit.tokens, i+1, "(") {
				continue
			}
			mode, scope, ok := advisoryFunction(tok.text)
			if !ok {
				continue
			}
			list, key, rows := listed(unit)
			if len(rows) == 0 {
				problems = append(problems, fmt.Sprintf("%s: %s takes %s with no row in %s", unit.file, unit.name, tok.text, list))
				continue
			}
			seen[list+" "+key] = true
			args, _ := arguments(unit.tokens, i+1)
			for _, row := range rows {
				switch {
				case row.Modes&mode == 0:
					problems = append(problems, fmt.Sprintf("%s: %s takes %s in a mode that %s does not list", unit.file, unit.name, tok.text, row.Name))
				case row.Scopes&scope == 0 || !matchesLockKey(unit.name, row.Key, args):
					problems = append(problems, fmt.Sprintf("%s: %s takes %s with scope or key arguments that do not match %s", unit.file, unit.name, tok.text, row.Name))
				}
			}
		}
	}
	// A registry entry with no live lock is a stale name, not an exemption for an unrelated body.
	for name := range functions {
		if !seen["SQLFunctions "+name] {
			problems = append(problems, name+" names rows in SQLFunctions but takes no live lock")
		}
	}
	for file := range files {
		if !seen["SQLMigrations "+file] {
			problems = append(problems, file+" names rows in SQLMigrations but takes no lock outside a function")
		}
	}
	// A statement that both orders run, or a function live in both, is reported once.
	slices.Sort(problems)
	return slices.Compact(problems)
}

func advisoryFunction(name string) (mode Mode, scope Scope, ok bool) {
	name = strings.ToLower(name)
	mode, scope = Exclusive, Session
	if strings.HasPrefix(name, "pg_try_") {
		mode = Tried
		name = "pg_" + strings.TrimPrefix(name, "pg_try_")
	}
	name, ok = strings.CutPrefix(name, "pg_advisory_")
	if !ok {
		return 0, 0, false
	}
	if rest, transaction := strings.CutPrefix(name, "xact_"); transaction {
		scope, name = Transaction, rest
	}
	if name == "lock_shared" && mode == Exclusive {
		mode = Shared
	}
	return mode, scope, name == "lock" || name == "lock_shared"
}

func matchesLockKey(function string, key Key, args [][]token) bool {
	if key.Second.Form == 0 && len(args) != 1 || key.Second.Form != 0 && len(args) != 2 {
		return false
	}
	if function == "owner_lock" && len(args) == 2 {
		// The Go constructor supplies the namespace; the function sets key_hash from
		// hashtext of the requested prefixed keys and hashes the tried key directly.
		first := constantPartMatches(key.First, args[0]) || len(args[0]) == 1 && wordAt(args[0], 0, "lock_namespace")
		second := len(args[1]) == 1 && wordAt(args[1], 0, "key_hash") ||
			slices.Equal(args[1], []token{{"pg_catalog", 'w'}, {".", 'p'}, {"hashtext", 'w'}, {"(", 'p'}, {"locked_key", 'w'}, {")", 'p'}})
		return first && second
	}
	return constantPartMatches(key.First, args[0]) && (len(args) == 1 || constantPartMatches(key.Second, args[1]))
}

func constantPartMatches(key KeyPart, args []token) bool {
	switch key.Form {
	case Literal:
		n := ""
		if punctuationAt(args, 0, "-") {
			n, args = "-", args[1:]
		}
		if len(args) != 1 || args[0].kind != 'n' {
			return false
		}
		value, err := strconv.ParseInt(n+args[0].text, 0, 64)
		return err == nil && value == key.Number
	case HashLiteral:
		if wordAt(args, 0, "pg_catalog") && punctuationAt(args, 1, ".") {
			args = args[2:]
		}
		return slices.Equal(args, []token{{"hashtext", 'w'}, {"(", 'p'}, {key.Text, 's'}, {")", 'p'}})
	case ExtendedHashInput:
		// hashtextextended(<prefix> || <the entity's text>, 0): the prefix is the key's constant part.
		if wordAt(args, 0, "pg_catalog") && punctuationAt(args, 1, ".") {
			args = args[2:]
		}
		if key.Text == "" || !wordAt(args, 0, "hashtextextended") || !punctuationAt(args, 1, "(") {
			return false
		}
		inner, end := arguments(args, 1)
		return end == len(args) && len(inner) == 2 && slices.Equal(inner[1], []token{{"0", 'n'}}) &&
			len(inner[0]) > 3 && inner[0][0].is('s', key.Text) && punctuationAt(inner[0], 1, "|") && punctuationAt(inner[0], 2, "|")
	}
	return false
}

// readApplyOrders reads the migrations as the orders a database applies their statements in
// (pgmigrate.PlanRun). A database whose version table records a version applies every file but
// the baselines, which record themselves and run none of their statements, in version order. An
// empty one runs the newest baseline's statements, then each file the baseline neither covers nor
// is, in version order. The two can leave different functions live: a file merged after a
// baseline's cut, below its version, replaces a body the baseline restates only in the second.
func readApplyOrders(t *testing.T) [][]migration {
	t.Helper()
	set, err := pgmigrate.Load(os.DirFS(".."), "migrations")
	if err != nil {
		t.Fatalf("load the migrations: %v", err)
	}
	var recorded []migration
	for _, m := range set {
		if m.Baseline == nil {
			recorded = append(recorded, migration{m.Name, m.SQL})
		}
	}
	orders := [][]migration{recorded}
	if plan := pgmigrate.PlanRun(set, nil, func(int) bool { return true }); plan.Baseline != nil {
		empty := []migration{{plan.Baseline.Name, plan.Baseline.SQL}}
		for _, m := range plan.Steps {
			empty = append(empty, migration{m.Name, m.SQL})
		}
		orders = append(orders, empty)
	}
	return orders
}

// TestEveryMigrationLockNamesARow refuses an advisory lock in a migration's SQL that the registry
// does not name (liveLockProblems): each live function that takes one is listed in SQLFunctions
// with its rows, and each migration that takes one outside a function, in a top-level statement or
// a DO block, is listed in SQLMigrations with its rows; each take is in a mode each of its rows
// lists and with a scope and key arguments that match it. A function SQLFunctions lists that takes
// no live lock, and a migration SQLMigrations lists that takes none outside a function, is refused
// as stale.
func TestEveryMigrationLockNamesARow(t *testing.T) {
	t.Parallel()
	for _, problem := range liveLockProblems(readApplyOrders(t), SQLFunctions, SQLMigrations) {
		t.Error(problem)
	}
}

func TestTheMigrationScanSeesAPlantedFunction(t *testing.T) {
	t.Parallel()
	orders := readApplyOrders(t)
	const planted = `create function public.planted() returns void as $tag$ select pg_advisory_xact_lock(4242, 0); $tag$ language sql;`
	observations := `select pg_advisory_xact_lock(` + strconv.FormatInt(int64(ObservationsLockKey), 10) + `, 0);`
	for _, tc := range []struct {
		name, sql, want string
		listed          *Row // the row SQLFunctions lists planted under, in a clone; nil lists none
		file            *Row // the row SQLMigrations lists planted.up.sql under, in a clone; nil lists none
	}{
		{"unlisted function", planted, "planted takes pg_advisory_xact_lock with no row", nil, nil},
		{"wrong key", `create or replace function public.owner_lock_fleet(legacy_window_secs double precision, mark_window_secs double precision) returns boolean language sql as $$ select pg_try_advisory_xact_lock_shared(4242, 0); $$;`, "owner_lock_fleet takes pg_try_advisory_xact_lock_shared with scope or key arguments that do not match owner-lock-gate", nil, nil},
		{"wrong prefix", `create function public.planted(p_id text) returns void as $$ select pg_advisory_xact_lock_shared(hashtextextended('meaning_vector:' || p_id, 0)); $$ language sql;`, "planted takes pg_advisory_xact_lock_shared with scope or key arguments that do not match meaning-vectors-owner", &MeaningVectorsOwner, nil},
		{"listed prefix", `create function public.planted(p_id text) returns void as $$ select pg_advisory_xact_lock_shared(hashtextextended('meaning_vectors:' || p_id, 0)); $$ language sql;`, "", &MeaningVectorsOwner, nil},
		{"mode the row does not list", `create function public.planted(p_project text) returns void as $$ select pg_advisory_xact_lock_shared(hashtext('issue-rank:' || p_project)); $$ language sql;`, "planted takes pg_advisory_xact_lock_shared in a mode that issue-rank does not list", &IssueRank, nil},
		{"dropped function", planted + `drop function public.planted();`, "", nil, nil},
		{"replaced function", planted + `create or replace function public.planted() returns void as $$ begin end; $$ language plpgsql;`, "", nil, nil},
		{"overload stays live", planted + `create function public.planted(n integer) returns void as $$ begin end; $$ language plpgsql; drop function public.planted(integer);`, "planted takes pg_advisory_xact_lock with no row", nil, nil},
		{"comments and strings", "-- select pg_advisory_lock(0);\n/* /* x */ pg_advisory_lock(1); */ select 'pg_advisory_lock(2)', $tag$pg_advisory_lock(3)$tag$;", "", nil, nil},
		{"top level", `select pg_catalog.pg_advisory_xact_lock(4242, 0);`, "top-level select takes pg_advisory_xact_lock with no row", nil, nil},
		{"anonymous block", `do $tag$ begin perform pg_advisory_xact_lock(4242, 0); end; $tag$;`, "DO block takes pg_advisory_xact_lock with no row", nil, nil},
		{"listed top level", observations, "", nil, &LegionObservations},
		{"listed top level, wrong key", `select pg_advisory_xact_lock(4242, 0);`, "top-level select takes pg_advisory_xact_lock with scope or key arguments that do not match legion-observations", nil, &LegionObservations},
		{"listed top level, wrong scope", `select pg_advisory_lock(` + strconv.FormatInt(int64(ObservationsLockKey), 10) + `, 0);`, "top-level select takes pg_advisory_lock with scope or key arguments that do not match legion-observations", nil, &LegionObservations},
		{"listed anonymous block", `do $tag$ begin perform ` + strings.TrimPrefix(observations, "select ") + ` end; $tag$;`, "", nil, &LegionObservations},
		{"listed migration whose take is a function's", `create function public.planted() returns void as $tag$ ` + observations + ` $tag$ language sql;`, "planted.up.sql names rows in SQLMigrations but takes no lock outside a function", &LegionObservations, &LegionObservations},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A planted entry goes in a clone: the package's lists are shared by parallel tests.
			functions, files := SQLFunctions, SQLMigrations
			if tc.listed != nil {
				functions = maps.Clone(SQLFunctions)
				functions["planted"] = []*Row{tc.listed}
			}
			if tc.file != nil {
				files = maps.Clone(SQLMigrations)
				files["planted.up.sql"] = []*Row{tc.file}
			}
			input := make([][]migration, len(orders))
			for i, order := range orders {
				input[i] = append(slices.Clone(order), migration{"planted.up.sql", tc.sql})
			}
			problems := liveLockProblems(input, functions, files)
			if tc.want == "" && len(problems) == 0 || tc.want != "" && len(problems) == 1 && strings.Contains(problems[0], tc.want) {
				return
			}
			t.Fatalf("scan returned %v; want %q", problems, tc.want)
		})
	}
}

// TestTheMigrationScanReadsEachApplyOrder holds the scan to the functions live in each order a
// database applies the migrations in (readApplyOrders): a body a baseline restates with a lock,
// which a file below the baseline's version replaces in both orders, takes no live lock, and a
// body that takes one once either order has run is reported in the file that defined it.
func TestTheMigrationScanReadsEachApplyOrder(t *testing.T) {
	t.Parallel()
	const locking = `create function public.planted() returns trigger as $$ begin perform pg_advisory_xact_lock(4242, 0); return new; end $$ language plpgsql;`
	first := migration{"1_planted.up.sql", locking}
	retired := migration{"2_retired.up.sql", `create or replace function public.planted() returns trigger as $$ begin raise exception 'retired'; end $$ language plpgsql;`}
	baseline := migration{"3_baseline.up.sql", locking}
	for _, tc := range []struct {
		name   string
		orders [][]migration
		want   string
	}{
		{"replaced in each order", [][]migration{{first, retired}, {baseline, retired}}, ""},
		{"live in the empty table's order", [][]migration{{first, retired}, {baseline}}, "3_baseline.up.sql: planted takes pg_advisory_xact_lock with no row"},
		{"live in the recorded table's order", [][]migration{{first}, {baseline, retired}}, "1_planted.up.sql: planted takes pg_advisory_xact_lock with no row"},
		{"one order in version order", [][]migration{{first, retired, baseline}}, "3_baseline.up.sql: planted takes pg_advisory_xact_lock with no row"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			problems := liveLockProblems(tc.orders, nil, nil)
			if tc.want == "" && len(problems) == 0 || tc.want != "" && len(problems) == 1 && strings.Contains(problems[0], tc.want) {
				return
			}
			t.Fatalf("scan returned %v; want %q", problems, tc.want)
		})
	}
}
