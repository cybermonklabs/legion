package lockwaits

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// TriggerLock is a statement that takes a lock that waits, in the text of a trigger function.
type TriggerLock struct {
	// Statement is the statement in lower case on one line: the whole definition of a function, or
	// one PL/pgSQL statement of a text that is spliced into a function.
	Statement string

	text            string
	waits, allWaits int
}

var (
	plpgsqlFunction = regexp.MustCompile(`^create (?:or replace )?function ([^(]+)\(.*\blanguage '?plpgsql\b`)
	createdTrigger  = regexp.MustCompile(`\bcreate (?:or replace )?(?:constraint )?trigger ([^;]*?) execute (?:function|procedure) ([^(;]+)\(`)
	afterEachRow    = regexp.MustCompile(`^\S+ after insert or update(?: of .*)? on .* for each row\b`)
	selfRowUpgrade  = regexp.MustCompile(`\bperform 1 from public\.(?:%s|[a-z0-9_]*) ?held where held\.ctid = new\.ctid for update ?;`)
	calledFunction  = regexp.MustCompile(`\b(?:select|perform) (?:public\.)?([a-z_][a-z0-9_]*) ?\(`)
	performs        = regexp.MustCompile(`\bperform\b`)
)

// TriggerLocks is the locks that wait in text, one for each statement that takes any, or nothing
// where text is not the text of a trigger function. Text that creates functions is one only where a
// function of it returns trigger and each lock is in the body of a PL/pgSQL function; other text is
// one only where each lock is in a statement with a perform, which Postgres runs nowhere but in
// such a body.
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
	whole := normalSQL(pgmigrate.WithoutComments(text))
	creates := strings.Contains(whole, " returns trigger ")
	allWaits := waitingLocks(whole, lockFunctions)
	var locks []TriggerLock
	for _, statement := range pgmigrate.Statements(text) {
		statement = normalSQL(statement)
		waits := waitingLocks(statement, lockFunctions)
		if waits == 0 {
			continue
		}
		inAFunction := plpgsqlFunction.MatchString(statement)
		if creates != inAFunction || !performs.MatchString(statement) && !inAFunction || strings.HasPrefix(statement, "do ") {
			return nil
		}
		locks = append(locks, TriggerLock{Statement: statement, text: whole, waits: waits, allWaits: allWaits})
	}
	return locks
}

func waitingLocks(statement string, lockFunctions map[string]bool) int {
	waits := len(advisoryLockWait.FindAllString(statement, -1)) + len(ownerLockFunctionWait.FindAllString(statement, -1)) + len(waitingRowLocks(statement))
	for _, match := range waitingTableLockClause.FindAllStringSubmatchIndex(statement, -1) {
		if match[2] < 0 {
			waits++
		}
	}
	for _, match := range calledFunction.FindAllStringSubmatch(statement, -1) {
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
	if locks := waitingRowLocks(l.Statement); len(locks) != 1 || !strings.HasPrefix(locks[0], "for key share") {
		return "its lock is not a for key share"
	}
	return ""
}

// InATriggerFunction says whether TriggerLocks read the lock.
func (l TriggerLock) InATriggerFunction() bool { return l.text != "" }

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
