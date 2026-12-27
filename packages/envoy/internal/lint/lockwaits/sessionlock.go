package lockwaits

import (
	"fmt"
	"go/ast"
	"go/types"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ast/edge"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const sessionLockClass = "SessionLockNamespace"

var (
	sharedSessionLock = regexp.MustCompile(`^(?:if not found then )?perform pg_advisory_xact_lock_shared\([^,()]+, hashtext\([^,()]+\)\)$`)
	lookThenShare     = regexp.MustCompile(`\bperform 1 from public\.agent_sessions named where named\.id = (\S+) for key share; if not found then perform pg_advisory_xact_lock_shared\(([^,()]+), hashtext\(([^,()]+)\)\);`)
	firstUseLock      = regexp.MustCompile(`\bbegin if not exists \(select from public\.agent_sessions held where held\.id = new\.id\) then perform pg_advisory_xact_lock\(([^,()]+), hashtext\(new\.id\)\); end if;`)
	firstUseTrigger   = regexp.MustCompile(`^\S+ before insert on public\.agent_sessions for each row$`)
	numberedVerb      = regexp.MustCompile(`^%\[(\d+)\][a-z]$`)
)

// absentSessionFault says why the lock is not the shared one on the id of a session whose row a for
// key share look ahead of it did not find, with no other lock in the text, or nothing.
func (s *scan) absentSessionFault(lock TriggerLock, spelled []ast.Expr) string {
	switch {
	case !lock.InATriggerFunction():
		return notATriggerText
	case lock.allWaits > 2:
		return fmt.Sprintf("the text takes %d locks that wait", lock.allWaits)
	case !sharedSessionLock.MatchString(lock.Statement):
		return "its lock is not the shared one on a class and a session's id"
	}
	for _, expression := range spelled {
		format := s.formatOf(expression)
		found := lookThenShare.FindStringSubmatch(format.text)
		switch {
		case found == nil:
			return "it does not follow a for key share look that found no agent_sessions row"
		case format.spelling(found[1]) != format.spelling(found[3]):
			return "it locks another id than the one it looked for"
		case !s.isSessionLockClass(format, found[2]):
			return "its lock is not in the class " + sessionLockClass
		}
	}
	return ""
}

func (s *scan) firstUseFault(lock TriggerLock, spelled []ast.Expr) string {
	switch {
	case !lock.InATriggerFunction():
		return notATriggerText
	case lock.allWaits != 1:
		return fmt.Sprintf("the text takes %d locks that wait", lock.allWaits)
	}
	for _, expression := range spelled {
		format := s.formatOf(expression)
		found := firstUseLock.FindStringSubmatch(format.text)
		switch {
		case found == nil:
			return "its lock is not the one on a class and new.id, only where agent_sessions holds no row of it"
		case !lock.firesOnly(firstUseTrigger):
			return "the same text does not fire the function only before an insert into agent_sessions"
		case !s.isSessionLockClass(format, found[1]):
			return "its lock is not in the class " + sessionLockClass
		}
	}
	return ""
}

// format is a text whose every verb carries the number of its argument, as %[1]s does.
type format struct {
	text      string
	arguments []ast.Expr
}

func (s *scan) formatOf(expression ast.Expr) format {
	text, _ := s.folded.Text(expression)
	arguments := s.triggers.argumentsAfter(expression)
	reading := sqltext.NewPrintf(len(arguments))
	var numbered strings.Builder
	for at := 0; at < len(text); {
		if text[at] != '%' {
			numbered.WriteByte(text[at])
			at++
			continue
		}
		verb, end, argument := reading.Directive(text, at)
		if argument < 0 {
			numbered.WriteString(text[at:end])
		} else {
			fmt.Fprintf(&numbered, "%%[%d]%c", argument+1, verb)
		}
		at = end
	}
	return format{text: normalSQL(pgmigrate.WithoutComments(numbered.String())), arguments: arguments}
}

func (f format) argument(text string) ast.Expr {
	verb := numberedVerb.FindStringSubmatch(text)
	if verb == nil {
		return nil
	}
	number, err := strconv.Atoi(verb[1])
	if err != nil || number > len(f.arguments) {
		return nil
	}
	return f.arguments[number-1]
}

func (f format) spelling(text string) string {
	if argument := f.argument(text); argument != nil {
		return types.ExprString(argument)
	}
	return text
}

func (s *scan) isSessionLockClass(f format, text string) bool {
	var name *ast.Ident
	switch argument := ast.Unparen(f.argument(text)).(type) {
	case *ast.Ident:
		name = argument
	case *ast.SelectorExpr:
		name = argument.Sel
	default:
		return false
	}
	class, ok := s.pass.TypesInfo.ObjectOf(name).(*types.Const)
	return ok && class.Name() == sessionLockClass && class.Pkg().Path() == report.ModulePath+"/internal/dispatch/store" && class.Parent() == class.Pkg().Scope()
}

func (t *Triggers) argumentsAfter(expression ast.Expr) []ast.Expr {
	at, ok := t.index().root.FindNode(expression)
	if !ok {
		return nil
	}
	kind, index := at.ParentEdge()
	if kind != edge.CallExpr_Args {
		return nil
	}
	return at.Parent().Node().(*ast.CallExpr).Args[index+1:]
}
