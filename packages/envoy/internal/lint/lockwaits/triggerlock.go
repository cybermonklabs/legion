package lockwaits

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// TriggerLock is a statement that takes a lock that waits, in the text of a trigger function.
type TriggerLock struct {
	// Statement is the statement in lower case on one line: the whole definition of a function, or
	// one PL/pgSQL statement of a text that is spliced into a function.
	Statement string

	text, code      string
	waits, allWaits int
	readsItsSource  bool
}

var (
	plpgsqlFunction = regexp.MustCompile(`^create (?:or replace )?function ([^(]+)\(.*\blanguage '?plpgsql\b`)
	createdTrigger  = regexp.MustCompile(`\bcreate (?:or replace )?(?:constraint )?trigger ([^;]*?) execute (?:function|procedure) ([^(;]+)\(`)
	afterEachRow    = regexp.MustCompile(`^\S+ after insert or update(?: of .*)? on .* for each row\b`)
	selfRowUpgrade  = regexp.MustCompile(`\bperform 1 from public\.(?:%s|[a-z0-9_]*) ?held where held\.ctid = new\.ctid for update ?;`)
	calledFunction  = regexp.MustCompile(`\b(?:select|perform) (?:public\.)?([a-z_][a-z0-9_]*) ?\(`)
	performs        = regexp.MustCompile(`\bperform\b`)
	sourceRead      = regexp.MustCompile(`^if %s then if %s then with source_rows as materialized \( select %s from public\.%s p where %s order by %s for (?:(?:no key )?update|(?:key )?share) \) select \(select count\(\*\) <> 0 from source_rows\), %s into %s; ((?:[^;]+; )*)else %s end if; end if;$`)
	subqueryVerb    = regexp.MustCompile(`\bfrom \( ?%s ?\)`)
)

const (
	lockBelow = "if %s then perform 1 from public.%s t, (select (%s).*) p where %s order by %s for update of t; end if;"
	lockAbove = "if %s then perform 1 from public.%s p, (select (%s).*) t where %s order by %s for update of p; end if;"
	lockUpper = "if %s then perform 1 from (select t.* from public.%s t, (select (%s).*) p where %s) t, public.%s p where %s order by %s for no key update of p; end if;"
)

// TriggerLocks is the locks that wait in text, one for each statement that takes any, or nothing
// where text is not the text of a trigger function. Text that creates functions is one only where a
// function of it returns trigger and each lock is in the body of a PL/pgSQL function; other text is
// one only where each lock is in a statement with a perform, which Postgres runs nowhere but in
// such a body, or where it is a stamp's read of its source rows (ReadsItsSource), which is one lock
// with all of its text.
func TriggerLocks(text string) []TriggerLock {
	functions := map[string]bool{}
	for _, function := range LockFunctions {
		functions[function] = true
	}
	return triggerLocks(text, functions)
}

func triggerLocks(text string, lockFunctions map[string]bool) []TriggerLock {
	if !takesALockThatWaits(normalSQL(text), lockFunctions) {
		return nil
	}
	uncommented := pgmigrate.WithoutComments(text)
	whole := normalSQL(uncommented)
	creates := strings.Contains(whole, " returns trigger ")
	wholeCode := normalSQL(withoutQuotedStrings(uncommented, creates || strings.Contains(whole, " returns void ")))
	allWaits := waitingLocks(wholeCode, whole, lockFunctions)
	if read := sourceRead.FindStringSubmatch(whole); read != nil && (allWaits > 1 || read[1] == "") {
		return []TriggerLock{{Statement: whole, text: whole, code: wholeCode, waits: allWaits, allWaits: allWaits, readsItsSource: true}}
	}
	var locks []TriggerLock
	for _, raw := range pgmigrate.Statements(text) {
		statement := normalSQL(raw)
		inAFunction := plpgsqlFunction.MatchString(statement)
		code := normalSQL(withoutQuotedStrings(raw, inAFunction))
		waits := waitingLocks(code, statement, lockFunctions)
		if waits == 0 {
			continue
		}
		if creates != inAFunction || !performs.MatchString(code) && !inAFunction || strings.HasPrefix(statement, "do ") {
			return nil
		}
		locks = append(locks, TriggerLock{Statement: statement, text: whole, code: code, waits: waits, allWaits: allWaits})
	}
	return locks
}

func withoutQuotedStrings(text string, preserveDollarBody bool) string {
	var out strings.Builder
	out.Grow(len(text))
	for i := 0; i < len(text); {
		switch {
		case text[i] == '"':
			out.WriteByte('"')
			i++
			for i < len(text) {
				c := text[i]
				out.WriteByte(c)
				i++
				if c == '"' {
					if i < len(text) && text[i] == '"' {
						out.WriteByte('"')
						i++
						continue
					}
					break
				}
			}
		case text[i] == '\'' || ((text[i] == 'e' || text[i] == 'E') && i+1 < len(text) && text[i+1] == '\'' && (i == 0 || !isSQLIdentChar(text[i-1]))):
			escaped := text[i] != '\''
			if escaped {
				out.WriteByte(text[i])
				i++
			}
			out.WriteByte('\'')
			i++
			for i < len(text) {
				c := text[i]
				if escaped && c == '\\' && i+1 < len(text) {
					out.WriteString("  ")
					i += 2
					continue
				}
				if c == '\'' {
					if i+1 < len(text) && text[i+1] == '\'' {
						out.WriteString("  ")
						i += 2
						continue
					}
					out.WriteByte('\'')
					i++
					break
				}
				if c == '\n' || c == '\r' {
					out.WriteByte(c)
				} else {
					out.WriteByte(' ')
				}
				i++
			}
		case text[i] == '$':
			if tag := dollarQuote.FindString(text[i:]); tag != "" {
				if end := strings.Index(text[i+len(tag):], tag); end >= 0 {
					body := text[i+len(tag) : i+len(tag)+end]
					out.WriteString(tag)
					if preserveDollarBody {
						out.WriteString(withoutQuotedStrings(body, false))
					} else {
						for _, c := range []byte(body) {
							if c == '\n' || c == '\r' {
								out.WriteByte(c)
							} else {
								out.WriteByte(' ')
							}
						}
					}
					out.WriteString(tag)
					i += len(tag) + end + len(tag)
					continue
				}
			}
			out.WriteByte('$')
			i++
		default:
			out.WriteByte(text[i])
			i++
		}
	}
	return out.String()
}

func isSQLIdentChar(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_' || c == '$'
}

func waitingLocks(code, raw string, lockFunctions map[string]bool) int {
	waits := len(advisoryLockWait.FindAllString(code, -1)) + len(ownerLockFunctionWait.FindAllString(raw, -1)) + len(waitingRowLocks(code))
	for _, match := range waitingTableLockClause.FindAllStringSubmatchIndex(code, -1) {
		if match[2] < 0 {
			waits++
		}
	}
	for _, match := range calledFunction.FindAllStringSubmatch(code, -1) {
		if lockFunctions[match[1]] {
			waits++
		}
	}
	return waits
}

func waitingRowLocks(statement string) []string {
	var locks []string
	for _, match := range waitingRowLockClause.FindAllStringSubmatchIndex(statement, -1) {
		if match[2] < 0 {
			locks = append(locks, statement[match[0]:match[1]])
		}
	}
	return locks
}

const notATriggerText = "it is not the text of a trigger function"

// KeyShareFault says why the lock is not the one lock of its statement, a for key share, or nothing.
func (l TriggerLock) KeyShareFault() string {
	if l.text == "" {
		return notATriggerText
	}
	if l.waits != 1 {
		return fmt.Sprintf("the text takes %d locks that wait", l.waits)
	}
	if locks := waitingRowLocks(l.code); len(locks) != 1 || !strings.HasPrefix(locks[0], "for key share") {
		return "its lock is not a for key share"
	}
	return ""
}

// InATriggerFunction says whether TriggerLocks read the lock.
func (l TriggerLock) InATriggerFunction() bool { return l.text != "" }

// ReadsItsSource says whether the lock is in a stamp's read of its source rows: under the source's
// own condition and the lock's, one materialized read that takes the rows in order, which a count
// of them reads to its end, and the same read with no lock where the lock's condition does not
// hold. Only AssemblyFault says that the text is a trigger function's.
func (l TriggerLock) ReadsItsSource() bool { return l.readsItsSource }

// PropagationFault says why the lock is not the one lock of a text that a propagation takes ahead of
// its updates, or nothing: for update, on the rows below or above the changed row, or for no key
// update, on the rows above the rows below it, each under a condition and in an order.
func (l TriggerLock) PropagationFault() string {
	switch {
	case l.text == "":
		return notATriggerText
	case l.allWaits != 1:
		return fmt.Sprintf("the text takes %d locks that wait", l.allWaits)
	case !slices.Contains([]string{unfilled(lockBelow), unfilled(lockAbove), unfilled(lockUpper)}, unfilled(l.text)):
		return "its lock is not one that a propagation takes on the rows above or below a changed row"
	}
	return ""
}

func unfilled(text string) string { return normalSQL(strings.ReplaceAll(text, "%s", " ")) }

// LockFunctionFault says why the lock is in a text that holds more than the key share forms of a
// lock function (keyShareForm), or nothing. Only UnlistedFault says that the text is such a
// function's.
func (l TriggerLock) LockFunctionFault() string {
	const fault = "its text holds a statement that is neither a perform 1 for key share of one alias nor the loop that locks the sessions of a list"
	statements := bodyStatements(withSampleArguments(l.text))
	if len(statements) == 0 {
		return fault
	}
	for len(statements) > 0 {
		taken := keyShareForm(statements)
		if taken == 0 {
			return fault
		}
		statements = statements[taken:]
	}
	return ""
}

// withSampleArguments fills the verbs of a generator's text, since keyShareForm parses it.
func withSampleArguments(text string) string {
	return strings.NewReplacer("%s", "x", "%d", "1").Replace(subqueryVerb.ReplaceAllString(text, "from (select 1)"))
}

// UpgradeFault says why the lock is not the one lock of its text, a for update of the row that fired
// a generated trigger that the text holds too, after an insert or an update of each row, or nothing.
func (l TriggerLock) UpgradeFault() string {
	switch {
	case l.text == "":
		return notATriggerText
	case l.allWaits != 1:
		return fmt.Sprintf("the text takes %d locks that wait", l.allWaits)
	case !selfRowUpgrade.MatchString(l.Statement):
		return "its lock is not perform 1 from … held where held.ctid = new.ctid for update"
	case !l.firesOnly(afterEachRow):
		return "the same text gives the function no after insert or update trigger for each row"
	}
	return ""
}

func (l TriggerLock) firesOnly(when *regexp.Regexp) bool {
	function := plpgsqlFunction.FindStringSubmatch(l.Statement)
	if function == nil {
		return false
	}
	fires := false
	for _, trigger := range createdTrigger.FindAllStringSubmatch(l.text, -1) {
		if trigger[2] != function[1] {
			continue
		}
		if !when.MatchString(trigger[1]) {
			return false
		}
		fires = true
	}
	return fires
}
