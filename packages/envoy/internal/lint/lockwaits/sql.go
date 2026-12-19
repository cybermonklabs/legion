package lockwaits

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	// tableLockName is a table's name in a table lock statement: schema-qualified or not, each part
	// bare or double-quoted, with or without a * after it.
	tableLockName = `(?:[a-z_][a-z0-9_$]*|"(?:[^"]|"")*")(?:\.(?:[a-z_][a-z0-9_$]*|"(?:[^"]|"")*"))*(?: ?\*)?`
	// tableLockNames is the list of names a table lock statement takes, separated by commas. A name
	// the source builds at runtime renders as a gap (sqltext's Text), so a name of the list may be
	// missing, as in internal/pgmigrate's first lock (`lock table , in share update exclusive
	// mode`), but the list is never empty.
	tableLockNames = `(?:` + tableLockName + `(?: ?, ?(?:` + tableLockName + `)?)*|,(?: ?` + tableLockName + `)?(?: ?, ?(?:` + tableLockName + `)?)*)`
	// tableLockMode is one of Postgres's eight table lock modes.
	tableLockMode = `(?:access share|row share|row exclusive|share update exclusive|share row exclusive|share|exclusive|access exclusive)`
	// tableLockBody is a table lock clause, as Postgres takes it (LOCK [ TABLE ] [ ONLY ] name [,
	// ...] [ IN lockmode MODE ]): lock table and its names, with or without a mode, or lock and its
	// names with a mode, which keeps a short English text such as `lock owners` out. A name the
	// source fills at run time renders as a gap, so lock with a mode may stand with no names
	// (`lock in exclusive mode`).
	tableLockBody = `lock (?:table (?:only )?` + tableLockNames + `(?: in ` + tableLockMode + ` mode\b)?|(?:only )?(?:` + tableLockNames + ` )?in ` + tableLockMode + ` mode\b)`
)

var (
	// lockSQLWord is a word that makes a text read as SQL beside a lock clause.
	lockSQLWord = regexp.MustCompile(`\b(?:select|perform)\b`)
	// advisoryLockWait is an advisory lock that waits; a pg_try_advisory_* waits for nothing.
	advisoryLockWait = regexp.MustCompile(`\bpg_advisory_(?:xact_)?lock(?:_shared)?\s*\(`)
	// ownerLockFunctionWait is the owner lock function at a level that waits.
	ownerLockFunctionWait = regexp.MustCompile(`owner_lock\(\s*'(?:exclusive|shared)'`)
	// tableLockStatement is a whole statement that is a table lock with no nowait, since a lock
	// with nowait waits for nothing. A semicolon may end it, and one that ends it lets lock and its
	// names stand with no mode (`lock issues;`), which no English text reads as.
	tableLockStatement = regexp.MustCompile(`^(?:` + tableLockBody + `;?|lock (?:only )?` + tableLockNames + `;)$`)
	// waitingTableLockClause is a table lock clause inside a larger SQL statement, with the nowait
	// that makes it wait for nothing in its group.
	waitingTableLockClause = regexp.MustCompile(`\b` + tableLockBody + `( nowait\b)?`)
	// waitingRowLockClause is a row-lock clause, with its `of` list and, in its group, the skip
	// locked or nowait that makes it wait for nothing.
	waitingRowLockClause = regexp.MustCompile(`\bfor\s+(?:update|no\s+key\s+update|share|key\s+share)\b(?:\s+of\s+[a-z_"][a-z0-9_."]*(?:\s*,\s*[a-z_"][a-z0-9_."]*)*)?(\s+(?:skip\s+locked|nowait)\b)?`)
	// constantSelect is a select whose one column is a constant, which returns no data.
	constantSelect = regexp.MustCompile(`^select (?:\d+|true|false|null|'[^']*')(?: as [a-z_]+)?(?: (?:from|where|for|limit)\b|$)`)
	// setsLockTimeout is a statement that sets lock_timeout.
	setsLockTimeout = regexp.MustCompile(`\bset(?:_config\(\s*'lock_timeout'| local lock_timeout\b| lock_timeout\b)`)
)

// takesALockThatWaits reports whether statement, normalised (normalSQL), takes a lock that waits
// for its holder: it is a table lock statement with no nowait (tableLockStatement); it holds a
// semicolon and a table lock with no nowait (tableLockWaits), as a lock after another statement of
// the same text does; its only work is to call a lock function of lockFunctions
// (lockFunctionCall); or it reads as SQL, by a select or a perform, and takes an advisory lock but
// a try, the owner lock function at a level that waits, a table lock with no nowait, or a row lock
// with no skip locked or nowait. A text that is only the words `lock table`, as internal/pgmigrate's
// tables of statement kinds hold them, names no table and takes no lock.
func takesALockThatWaits(statement string, lockFunctions map[string]bool) bool {
	if tableLockStatement.MatchString(statement) || lockFunctionCall(statement, lockFunctions) {
		return true
	}
	if strings.Contains(statement, ";") && tableLockWaits(statement) {
		return true
	}
	if !lockSQLWord.MatchString(statement) {
		return false
	}
	return advisoryLockWait.MatchString(statement) || ownerLockFunctionWait.MatchString(statement) || tableLockWaits(statement) || rowLockWaits(statement)
}

// tableLockWaits reports whether statement holds a table lock clause that waits: one with no nowait
// after it.
func tableLockWaits(statement string) bool {
	for _, match := range waitingTableLockClause.FindAllStringSubmatchIndex(statement, -1) {
		if match[2] < 0 {
			return true
		}
	}
	return false
}

// rowLockWaits reports whether statement takes a row lock that waits: one with no skip locked or
// nowait after it.
func rowLockWaits(statement string) bool {
	for _, match := range waitingRowLockClause.FindAllStringSubmatchIndex(statement, -1) {
		if match[2] < 0 {
			return true
		}
	}
	return false
}

// normalSQL is text as the rule reads a statement: lower-cased with each run of whitespace one
// space (sqltext.Collapse), and trimmed.
func normalSQL(text string) string {
	return strings.TrimSpace(sqltext.Collapse(text))
}

var (
	// createFunction is the head of a statement that defines a SQL function: create, or create or
	// replace, function, its name in schema public or with no schema, and the parenthesis that
	// opens its arguments.
	createFunction = regexp.MustCompile(`(?i)^create\s+(?:or\s+replace\s+)?function\s+(?:public\.)?([a-z_][a-z0-9_]*)\s*\(`)
	// dollarQuote is the delimiter of a dollar-quoted string, with a tag or none, at the start of
	// a text.
	dollarQuote = regexp.MustCompile(`^\$(?:[A-Za-z_][A-Za-z0-9_]*)?\$`)
	// functionLanguage is the language clause of a function the scan reads: plpgsql or sql.
	functionLanguage = regexp.MustCompile(`(?i)\blanguage\s+'?(?:plpgsql|sql)\b`)
	// callOnlyStatement is a normalised select or perform whose only work is one call, with an
	// alias or none: the name it calls, schema-qualified or not, and the text inside its
	// parentheses.
	callOnlyStatement = regexp.MustCompile(`^(?:select|perform) ((?:[a-z_][a-z0-9_]*\.)?[a-z_][a-z0-9_]*) ?\((.*)\)(?: as [a-z_][a-z0-9_]*)?;?$`)
	// advisoryLockFunction is the name of an advisory lock function that waits, with any schema
	// before it or none.
	advisoryLockFunction = regexp.MustCompile(`^(?:[a-z_][a-z0-9_]*\.)?pg_advisory_(?:xact_)?lock(?:_shared)?$`)
)

// LockFunctionsIn is the lock functions that migrations, the texts of forward migrations in the
// order a runner applies them, define, sorted: each SQL function in plpgsql or sql whose
// dollar-quoted body takes a lock that waits and does no other work (lockOnlyBody), each migration
// split with pgmigrate.Statements. A later definition of a name replaces the earlier one. api's
// TestTheLockFunctionsAreTheLockWaitsAnalyzersList (internal/dispatch/api/lock_wait_functions_test.go)
// holds LockFunctions to LockFunctionsIn of the store's migrations.
func LockFunctionsIn(migrations []string) []string {
	functions := map[string]bool{}
	for _, migration := range migrations {
		for _, statement := range pgmigrate.Statements(migration) {
			name, body, ok := functionDefinition(statement)
			switch {
			case !ok:
			case lockOnlyBody(body, functions):
				functions[name] = true
			default:
				delete(functions, name)
			}
		}
	}
	return slices.Sorted(maps.Keys(functions))
}

// functionDefinition answers the name, lowercased, and the body of statement where it defines a
// SQL function (createFunction): the text of its first dollar-quoted string, or none where the
// function is in neither plpgsql nor sql or its body is not dollar-quoted.
func functionDefinition(statement string) (string, string, bool) {
	head := createFunction.FindStringSubmatch(statement)
	if head == nil {
		return "", "", false
	}
	name, rest := strings.ToLower(head[1]), statement[len(head[0]):]
	for at := range len(rest) {
		tag := ""
		if rest[at] == '$' {
			tag = dollarQuote.FindString(rest[at:])
		}
		if tag == "" {
			continue
		}
		length := strings.Index(rest[at+len(tag):], tag)
		if length < 0 || !functionLanguage.MatchString(rest[:at]+" "+rest[at+2*len(tag)+length:]) {
			break
		}
		return name, rest[at+len(tag) : at+len(tag)+length], true
	}
	return name, "", true
}

// lockOnlyBody reports whether body, a SQL function's, takes a lock that waits and does no other
// work: beside its begin and its end, each of its statements is a perform or a select of an
// advisory lock that waits (advisoryLockFunction), or of a lock function of known
// (lockFunctionCall), or a table lock with no nowait (tableLockStatement).
func lockOnlyBody(body string, known map[string]bool) bool {
	locks := 0
	for _, statement := range pgmigrate.Statements(body) {
		statement = strings.TrimPrefix(normalSQL(statement), "begin ")
		if statement == "end" {
			continue
		}
		name, call := callOnly(statement)
		if (!call || !advisoryLockFunction.MatchString(name)) && !lockFunctionCall(statement, known) && !tableLockStatement.MatchString(statement) {
			return false
		}
		locks++
	}
	return locks > 0
}

// callOnly answers the name statement, normalised, calls where its only work is that one call
// (callOnlyStatement) and the parentheses of the call's arguments balance, so `select f(a), g(b)`
// is no such statement.
func callOnly(statement string) (string, bool) {
	match := callOnlyStatement.FindStringSubmatch(statement)
	if match == nil {
		return "", false
	}
	depth := 0
	for _, char := range match[2] {
		switch char {
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 {
				return "", false
			}
		}
	}
	return match[1], depth == 0
}

// lockFunctionCall reports whether statement, normalised, does no work but call a lock function of
// lockFunctions, named in schema public or with no schema.
func lockFunctionCall(statement string, lockFunctions map[string]bool) bool {
	name, ok := callOnly(statement)
	return ok && lockFunctions[strings.TrimPrefix(name, "public.")]
}
