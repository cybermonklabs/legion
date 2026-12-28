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
	tableLockName  = `(?:[a-z_][a-z0-9_$]*|"(?:[^"]|"")*")(?:\.(?:[a-z_][a-z0-9_$]*|"(?:[^"]|"")*"))*(?: ?\*)?`
	tableLockNames = `(?:` + tableLockName + `(?: ?, ?(?:` + tableLockName + `)?)*|,(?: ?` + tableLockName + `)?(?: ?, ?(?:` + tableLockName + `)?)*)`
	tableLockMode  = `(?:access share|row share|row exclusive|share update exclusive|share row exclusive|share|exclusive|access exclusive)`
	tableLockBody  = `lock (?:table (?:only )?` + tableLockNames + `(?: in ` + tableLockMode + ` mode\b)?|(?:only )?(?:` + tableLockNames + ` )?in ` + tableLockMode + ` mode\b)`
)

var (
	lockSQLWord            = regexp.MustCompile(`\b(?:select|perform)\b`)
	advisoryLockWait       = regexp.MustCompile(`\bpg_advisory_(?:xact_)?lock(?:_shared)?\s*\(`)
	ownerLockFunctionWait  = regexp.MustCompile(`owner_lock\(\s*'(?:exclusive|shared)'`)
	tableLockStatement     = regexp.MustCompile(`^(?:` + tableLockBody + `;?|lock (?:only )?` + tableLockNames + `;)$`)
	waitingTableLockClause = regexp.MustCompile(`\b` + tableLockBody + `( nowait\b)?`)
	waitingRowLockClause   = regexp.MustCompile(`\bfor\s+(?:update|no\s+key\s+update|share|key\s+share)\b(?:\s+of\s+[a-z_"][a-z0-9_."]*(?:\s*,\s*[a-z_"][a-z0-9_."]*)*)?(\s+(?:skip\s+locked|nowait)\b)?`)
	constantSelect         = regexp.MustCompile(`^select (?:\d+|true|false|null|'[^']*')(?: as [a-z_]+)?(?: (?:from|where|for|limit)\b|$)`)
	setsLockTimeout        = regexp.MustCompile(`\bset(?:_config\(\s*'lock_timeout'| local lock_timeout\b| lock_timeout\b)`)
)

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

func tableLockWaits(statement string) bool {
	for _, match := range waitingTableLockClause.FindAllStringSubmatchIndex(statement, -1) {
		if match[2] < 0 {
			return true
		}
	}
	return false
}

func rowLockWaits(statement string) bool {
	for _, match := range waitingRowLockClause.FindAllStringSubmatchIndex(statement, -1) {
		if match[2] < 0 {
			return true
		}
	}
	return false
}

func normalSQL(text string) string {
	return strings.TrimSpace(sqltext.Collapse(text))
}

var (
	createFunction       = regexp.MustCompile(`(?i)^create\s+(?:or\s+replace\s+)?function\s+(?:public\.)?([a-z_][a-z0-9_]*)\s*\(`)
	dollarQuote          = regexp.MustCompile(`^\$(?:[A-Za-z_][A-Za-z0-9_]*)?\$`)
	functionLanguage     = regexp.MustCompile(`(?i)\blanguage\s+'?(?:plpgsql|sql)\b`)
	returnsVoid          = regexp.MustCompile(`(?i)\breturns\s+void\b`)
	callOnlyStatement    = regexp.MustCompile(`^(?:select|perform) ((?:[a-z_][a-z0-9_]*\.)?[a-z_][a-z0-9_]*) ?\((.*)\)(?: as [a-z_][a-z0-9_]*)?;?$`)
	advisoryLockFunction = regexp.MustCompile(`^(?:[a-z_][a-z0-9_]*\.)?pg_advisory_(?:xact_)?lock(?:_shared)?$`)
	declaresText         = regexp.MustCompile(`^declare [a-z_][a-z0-9_]* text$`)
	keyShareGuard        = regexp.MustCompile(`^if (exists .+?) then ((?:perform 1 from|for [a-z_][a-z0-9_]* in) .+)$`)
	keyShareRows         = regexp.MustCompile(`^perform 1 (from .+) for key share of [a-z_][a-z0-9_]*$`)
	keyShareSessions     = regexp.MustCompile(`^for ([a-z_][a-z0-9_]*) in (select .+) loop perform 1 from public\.agent_sessions named where named\.id = ([a-z_][a-z0-9_]*) for key share; ` +
		`if not found then perform pg_advisory_xact_lock_shared\(\d+, hashtext\(([a-z_][a-z0-9_]*)\)\); end if; end loop$`)
	quotedText    = regexp.MustCompile(`'[^']*'`)
	columnAliases = regexp.MustCompile(`\bas [a-z_][a-z0-9_]* ?\(`)
	writesOrLocks = regexp.MustCompile(`\b(?:insert|update|delete|merge|into|for)\b|\be'`)
	beforeBracket = regexp.MustCompile(`([a-z0-9_$."]+) ?\(`)
)

// readFunctions are the functions of pg_catalog that the reads of a key share form may call. A call
// of any other makes the function that holds it no lock function, since it can write.
var readFunctions = []string{"split_part", "substring", "unnest", "upper"}

// readKeywords are the words of SQL that may stand before a bracket in those reads.
var readKeywords = []string{"and", "any", "coalesce", "exists", "from", "in", "join", "not", "nullif", "on", "or", "select", "then", "using", "when", "where"}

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
			name, body, void, ok := functionDefinition(statement)
			switch {
			case !ok:
			case lockOnlyBody(body, void, functions):
				functions[name] = true
			default:
				delete(functions, name)
			}
		}
	}
	return slices.Sorted(maps.Keys(functions))
}

func functionDefinition(statement string) (name, body string, void, ok bool) {
	head := createFunction.FindStringSubmatch(statement)
	if head == nil {
		return "", "", false, false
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
		if length < 0 {
			break
		}
		attributes := rest[:at] + " " + rest[at+2*len(tag)+length:]
		if !functionLanguage.MatchString(attributes) {
			break
		}
		return name, rest[at+len(tag) : at+len(tag)+length], returnsVoid.MatchString(attributes), true
	}
	return name, "", false, true
}

func lockOnlyBody(body string, void bool, known map[string]bool) bool {
	statements := pgmigrate.Statements(body)
	for index, statement := range statements {
		statements[index] = strings.TrimPrefix(normalSQL(statement), "begin ")
	}
	locks := 0
	for len(statements) > 0 {
		statement, taken := statements[0], 1
		name, call := callOnly(statement)
		switch held := keyShareForm(statements); {
		case void && held > 0:
			taken = held
			locks++
		case statement == "end", void && declaresText.MatchString(statement):
		case call && advisoryLockFunction.MatchString(name), lockFunctionCall(statement, known), tableLockStatement.MatchString(statement):
			locks++
		default:
			return false
		}
		statements = statements[taken:]
	}
	return locks > 0
}

// keyShareForm is how many of the first statements are one of the two forms that
// store.RowSecurityLockBodySQL writes, each alone or inside an if exists: a perform of 1 that takes
// the rows of one alias for key share, or the loop over session ids that takes each session's row
// for key share or, where it has none, the shared lock on its id.
func keyShareForm(statements []string) int {
	if guard := keyShareGuard.FindStringSubmatch(statements[0]); guard != nil && onlyReads(guard[1]) {
		held := keyShareForm(slices.Concat([]string{guard[2]}, statements[1:]))
		if held > 0 && held < len(statements) && statements[held] == "end if" {
			return held + 1
		}
		return 0
	}
	if rows := keyShareRows.FindStringSubmatch(statements[0]); rows != nil && onlyReads(rows[1]) {
		return 1
	}
	const loop = 4
	if len(statements) < loop {
		return 0
	}
	sessions := keyShareSessions.FindStringSubmatch(strings.Join(statements[:loop], "; "))
	if sessions != nil && sessions[1] == sessions[3] && sessions[1] == sessions[4] && onlyReads(sessions[2]) {
		return loop
	}
	return 0
}

func onlyReads(query string) bool {
	query = columnAliases.ReplaceAllString(quotedText.ReplaceAllString(query, "''"), "")
	if writesOrLocks.MatchString(query) {
		return false
	}
	for _, before := range beforeBracket.FindAllStringSubmatch(query, -1) {
		word := strings.TrimPrefix(before[1], "pg_catalog.")
		if !slices.Contains(readFunctions, word) && !slices.Contains(readKeywords, word) {
			return false
		}
	}
	return true
}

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

func lockFunctionCall(statement string, lockFunctions map[string]bool) bool {
	name, ok := callOnly(statement)
	return ok && lockFunctions[strings.TrimPrefix(name, "public.")]
}
