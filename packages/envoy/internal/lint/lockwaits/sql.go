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
	parentPerform          = regexp.MustCompile(`^perform\s+1\s+from\b`)
	conditionalPerform     = regexp.MustCompile(`^if\b.*\b(?:then|else) (perform 1 from\b)`)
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

func generatedParentWaits(statement string) (int, bool) {
	text := normalSQL(statement)
	if advisoryLockWait.MatchString(text) || ownerLockFunctionWait.MatchString(text) || tableLockWaits(text) {
		return 0, false
	}
	count := 0
	for _, match := range waitingRowLockClause.FindAllStringSubmatchIndex(text, -1) {
		if match[2] >= 0 {
			continue
		}
		if !strings.HasPrefix(text[match[0]:match[1]], "for key share") {
			return 0, false
		}
		count++
	}
	found, ok := generatedParentContext(statement, false)
	return count, ok && count > 0 && found == count
}

func generatedParentContext(text string, body bool) (int, bool) {
	count := 0
	for _, statement := range pgmigrate.Statements(text) {
		code, bodies, ok := parentSQLCode(statement)
		if !ok {
			return 0, false
		}
		code = normalSQL(code)
		if createFunction.MatchString(code) {
			_, definition, defined := functionDefinition(statement)
			if !defined || len(bodies) != 1 || definition != bodies[0] ||
				!strings.Contains(code, "language plpgsql") {
				return 0, false
			}
			nested, ok := generatedParentContext(definition, true)
			if !ok {
				return 0, false
			}
			count += nested
			continue
		}
		if !body && len(bodies) != 0 {
			return 0, false
		}
		matches := waitingRowLockClause.FindAllStringSubmatchIndex(code, -1)
		if !body {
			perform := -1
			if parentPerform.MatchString(code) {
				perform = 0
			} else if match := conditionalPerform.FindStringSubmatchIndex(code); match != nil {
				perform = match[2]
			}
			if len(matches) > 0 && perform < 0 {
				return 0, false
			}
			for _, match := range matches {
				if match[2] < 0 && match[0] < perform {
					return 0, false
				}
			}
			if len(matches) == 0 && perform < 0 && !strings.HasPrefix(code, "if ") &&
				!strings.HasPrefix(code, "end if") && !strings.HasPrefix(code, "raise exception ") &&
				!strings.HasPrefix(code, "revoke ") {
				return 0, false
			}
		}
		for _, match := range matches {
			if match[2] >= 0 {
				continue
			}
			if !strings.HasPrefix(code[match[0]:match[1]], "for key share") {
				return 0, false
			}
			count++
		}
	}
	return count, true
}

func parentSQLCode(text string) (string, []string, bool) {
	code := []byte(text)
	var bodies []string
	for at := 0; at < len(text); {
		start, end := at, at+1
		switch text[at] {
		case '\'', '"':
			quote := text[at]
			closed := false
			for end < len(text) {
				if text[end] == '\\' && quote == '\'' {
					end += 2
					continue
				}
				if text[end] == quote {
					end++
					if end < len(text) && text[end] == quote {
						end++
						continue
					}
					closed = true
					break
				}
				end++
			}
			if !closed || end > len(text) {
				return "", nil, false
			}
		case '$':
			tag := dollarQuote.FindString(text[at:])
			if tag == "" {
				at++
				continue
			}
			length := strings.Index(text[at+len(tag):], tag)
			if length < 0 {
				return "", nil, false
			}
			bodies = append(bodies, text[at+len(tag):][:length])
			end = at + 2*len(tag) + length
		default:
			at++
			continue
		}
		for index := start; index < end; index++ {
			code[index] = ' '
		}
		at = end
	}
	return string(code), bodies, true
}

func normalSQL(text string) string {
	return strings.TrimSpace(sqltext.Collapse(text))
}

var (
	createFunction       = regexp.MustCompile(`(?i)^create\s+(?:or\s+replace\s+)?function\s+(?:public\.)?([a-z_][a-z0-9_]*)\s*\(`)
	dollarQuote          = regexp.MustCompile(`^\$(?:[A-Za-z_][A-Za-z0-9_]*)?\$`)
	functionLanguage     = regexp.MustCompile(`(?i)\blanguage\s+'?(?:plpgsql|sql)\b`)
	callOnlyStatement    = regexp.MustCompile(`^(?:select|perform) ((?:[a-z_][a-z0-9_]*\.)?[a-z_][a-z0-9_]*) ?\((.*)\)(?: as [a-z_][a-z0-9_]*)?;?$`)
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
