package lockwaits

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	tableLockPart  = `(?:[a-z_][a-z0-9_$]*|"(?:[^"]|"")*"|%(?:\[\d+\])?[sqv])`
	tableLockName  = tableLockPart + `(?:\.` + tableLockPart + `)*(?: ?\*)?`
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
	keyShareRows         = regexp.MustCompile(`^perform (1 from .+ for key share of [a-z_][a-z0-9_]*)$`)
	keyShareSessions     = regexp.MustCompile(`^for ([a-z_][a-z0-9_]*) in (select .+) loop perform 1 from public\.agent_sessions named where named\.id = ([a-z_][a-z0-9_]*) for key share; ` +
		`if not found then perform pg_advisory_xact_lock_shared\(\d+, hashtext\(([a-z_][a-z0-9_]*)\)\); end if; end loop$`)
)

// readFunctions are the functions of pg_catalog that the reads of a key share form may call. A call
// of any other makes the function that holds it no lock function, since it can write.
var readFunctions = []string{"split_part", "substring", "unnest", "upper"}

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
	locks := 0
	for statements := bodyStatements(body); len(statements) > 0; {
		statement, taken := statements[0], 0
		if void {
			taken = keyShareForm(statements)
		}
		switch name, call := callOnly(statement); {
		case taken > 0:
			locks++
		case statement == "end", void && declaresText.MatchString(statement):
			taken = 1
		case call && advisoryLockFunction.MatchString(name), lockFunctionCall(statement, known), tableLockStatement.MatchString(statement):
			taken = 1
			locks++
		default:
			return false
		}
		statements = statements[taken:]
	}
	return locks > 0
}

func bodyStatements(body string) []string {
	statements := pgmigrate.Statements(body)
	for index, statement := range statements {
		statements[index] = strings.TrimPrefix(normalSQL(statement), "begin ")
	}
	return statements
}

// keyShareForm is how many of the first statements are one key share form, which only a function
// that returns void may hold: a perform of 1 that takes the rows of one alias for key share, or the
// loop over session ids that takes each session's row for key share or, where it has none, the
// shared lock on its id. What either reads calls only readFunctions and takes no other lock.
func keyShareForm(statements []string) int {
	if rows := keyShareRows.FindStringSubmatch(statements[0]); rows != nil && onlyReads("select "+rows[1], 1) {
		return 1
	}
	const loop = 4
	if len(statements) < loop {
		return 0
	}
	sessions := keyShareSessions.FindStringSubmatch(strings.Join(statements[:loop], "; "))
	if sessions != nil && sessions[1] == sessions[3] && sessions[1] == sessions[4] && onlyReads(sessions[2], 0) {
		return loop
	}
	return 0
}

func onlyReads(query string, keyShares int) (reads bool) {
	defer func() {
		if recover() != nil {
			reads = false
		}
	}()
	// The parser stops at a NUL, so what follows one is unread.
	if strings.Contains(query, "\x00") {
		return false
	}
	tree, err := pgquery.Parse(query)
	if err != nil || len(tree.GetStmts()) != 1 {
		return false
	}
	locks := 0
	return visitReads(tree.ProtoReflect(), &locks) && locks == keyShares
}

func visitReads(message protoreflect.Message, locks *int) bool {
	switch node := message.Interface().(type) {
	case *pg_query.InsertStmt, *pg_query.UpdateStmt, *pg_query.DeleteStmt, *pg_query.MergeStmt, *pg_query.IntoClause:
		return false
	case *pg_query.LockingClause:
		*locks++
		if node.GetStrength() != pg_query.LockClauseStrength_LCS_FORKEYSHARE {
			return false
		}
	case *pg_query.FuncCall:
		names := node.GetFuncname()
		if len(names) == 2 && names[0].GetString_().GetSval() == "pg_catalog" {
			names = names[1:]
		}
		if len(names) != 1 || !slices.Contains(readFunctions, names[0].GetString_().GetSval()) {
			return false
		}
	}
	reads := true
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		switch {
		case field.Kind() != protoreflect.MessageKind:
		case field.IsList():
			list := value.List()
			for index := 0; reads && index < list.Len(); index++ {
				reads = visitReads(list.Get(index).Message(), locks)
			}
		default:
			reads = visitReads(value.Message(), locks)
		}
		return reads
	})
	return reads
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
