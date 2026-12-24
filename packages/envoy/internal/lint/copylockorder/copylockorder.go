<<<<<<< 2d7c93ed8d2e4d01ef411170c42fc480bc54944a
// Package copylockorder holds the order the copy lock's deadlock freedom rests on
// (lockProjectCopies, internal/dispatch/docs/copied_asks.go): no transaction takes a project's
// copy lock after it has written a doc_settlements_pending row or appended an event. A holder of
// the copy lock goes on to take other documents' pending rows and to append events, each of which
// locks its event owner's row (events.Broker.Append), so a transaction waiting on the copy lock
// while holding a pending row, or an owner row an append of its own took, could close a cycle
// with it.
//
// The rule reads the server program as package program summarises it, in each root pass (a main
// package, a test package), over the non-test files of every package of the module that root's
// closure holds. A lock is read from the SQL that takes it: the copy lock from the statement of
// docs' projectCopiesLock, a pending row from an insert into, an update of or a delete from
// doc_settlements_pending, and an event append from an insert into events. A function takes a
// lock when its own statements do or a function it calls takes it, a call of a go statement left
// out. Each function body, a function literal's included, is read in path order, and a call that
// takes the copy lock is reported when a call before it, on some path that reaches it, took a
// pending row or appended an event.
//
// A call reaches what the type checker says it names, every method of the closure's types that
// implements an interface method it calls, and every function the closure stores in a variable
// or field it calls through (package program). A function passed as an argument runs at the
// call, except to the AfterFunc of a package AfterFuncPackages lists or to a Go method, which run
// it on a goroutine of its own and so in a transaction of its own; a go statement is passed over
// for the same reason, and a deferred call counts toward what a function takes but not toward its
// order. A branch that ends in a return or a panic carries nothing past its if. A call in
// os.Exit's arguments holds nothing after it, in its function or that function's callers, since
// the process ends with its value; the copy lock it takes is still ordered after what came before
// it.
//
// It orders calls, not statements: what a statement takes is read into the function whose body
// holds it and ordered only where that function is called. Nor does it tell transactions apart,
// except across a call of a function OwnTransactionFunctions lists, which runs in a transaction
// of its own and commits it, so what it takes does not order its caller's later calls; a call of
// it that takes the copy lock is still reported after its caller took a pending row or appended
// an event. LockTakers holds the rule to the chains it is about, so it cannot pass by losing
// them: each lock taker must still take what it names. An entry of either census whose function
// is gone, or the copy lock's statement gone, is reported, at the entry's function or its
// package's clause.
=======
>>>>>>> e36c277a255e2c2fb0c60a9d8b67c30dd76f796e
package copylockorder

import (
	"fmt"
	"iter"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

var Analyzer = &analysis.Analyzer{
	Name:     "copylockorder",
	Doc:      "reports a call that takes the copy lock (docs.projectCopiesLock) after a call that wrote a doc_settlements_pending row or appended an event, on some path of a function of the server program's non-test files, and a stale entry of copylockorder.OwnTransactionFunctions or copylockorder.LockTakers",
	Requires: []*analysis.Analyzer{program.Analyzer},
	Run:      run,
}

const docsPackage = "github.com/sjawhar/envoy/internal/dispatch/docs"

type Effect uint8

const (
	CopyLock Effect = 1 << iota
	PendingRow
	EventAppend
)

func (e Effect) String() string {
	var names []string
	if e&CopyLock != 0 {
		names = append(names, "the copy lock")
	}
	if e&PendingRow != 0 {
		names = append(names, "a pending row")
	}
	if e&EventAppend != 0 {
		names = append(names, "an event append")
	}
	if len(names) == 0 {
		return "nothing"
	}
	return strings.Join(names, ", ")
}

type Function struct {
	File, Name string
}

var OwnTransactionFunctions = []Function{
	{"internal/dispatch/docs/ask_lifecycle.go", "Service.settleOwedNow"},
	{"internal/dispatch/api/issue_ask_lifecycle.go", "server.settleIssueBeforeClose"},
	{"internal/dispatch/api/issue_ask_lifecycle.go", "server.sweepClosedIssueAsks"},
	{"internal/dispatch/api/issue_patch.go", "server.writeIssueAttempt"},
	{"internal/dispatch/api/issue_patch_rank.go", "server.writeIssue"},
	{"internal/dispatch/api/parent_status_repair.go", "server.repairParentStatuses"},
	{"internal/dispatch/docs/decided_wording.go", "Service.RestoreDecidedWordings"},
	{"internal/dispatch/docs/decided_wording.go", "Service.restoreDecidedWording"},
	{"internal/dispatch/api/issue_ask_repair.go", "server.repairIssueAsksOf"},
	{"cmd/dispatch/boot_repairs.go", "tryBootRepair"},
	{"cmd/dispatch/release_passes.go", "releasePass.run"},
	{"cmd/dispatch/startup_database.go", "startupState.openDatabase"},
}

var AfterFuncPackages = []string{
	"time",
	"github.com/sjawhar/envoy/clock",
	"github.com/sjawhar/envoy/clock/clocktest",
}

type LockTaker struct {
	Function
	Takes Effect
}

var LockTakers = []LockTaker{
	{Function{"internal/dispatch/docs/copied_asks.go", "lockProjectCopies"}, CopyLock},
	{Function{"internal/dispatch/docs/copied_asks.go", "Service.SettleCopiesOf"}, CopyLock},
	{Function{"internal/dispatch/docs/ask_blocks.go", "Service.reconcileAskBlocks"}, CopyLock},
	{Function{"internal/dispatch/docs/decided_wording.go", "Service.restoreDecidedWording"}, CopyLock | PendingRow},
	{Function{"internal/dispatch/docs/settlement.go", "Service.settleRoomWithin"}, CopyLock | PendingRow | EventAppend},
	{Function{"internal/dispatch/api/ask_transitions.go", "server.transitionAskTx"}, CopyLock | PendingRow},
	{Function{"internal/dispatch/api/ask_transitions.go", "server.closeAskTx"}, CopyLock | PendingRow | EventAppend},
	{Function{"internal/dispatch/docs/append_writes.go", "PgVersioned.appendUpdateTxClass"}, PendingRow},
	{Function{"internal/dispatch/docs/ledger.go", "Ledger.Commit"}, PendingRow},
	{Function{"internal/dispatch/api/server.go", "server.appendEvent"}, EventAppend},
	{Function{"internal/dispatch/api/artifacts.go", "server.storeArtifact"}, PendingRow | EventAppend},
	{Function{"internal/dispatch/api/issue_create.go", "server.createIssue"}, PendingRow | EventAppend},
}

func Callees(call *program.CallSite) iter.Seq[*program.Func] {
	name := call.Callee.Name[strings.LastIndex(call.Callee.Name, ".")+1:]
	if name == "Go" || (name == "AfterFunc" && slices.Contains(AfterFuncPackages, call.Callee.Path)) {
		return call.Runs()
	}
	return call.Targets()
}

func run(pass *analysis.Pass) (any, error) {
	result := pass.ResultOf[program.Analyzer].(*program.Result)
	if !result.Root {
		return nil, nil
	}
	p := result.Program()
	docs := p.Package(docsPackage)
	if docs == nil {
		return nil, nil
	}
	if docs.CopyLock == "" {
		program.Report(pass, docs.Site(docs.Clause), "docs.projectCopiesLock, the statement the copy lock is taken with, is gone, so the rule cannot tell the copy lock: point the rule at its replacement")
		return nil, nil
	}
	if !strings.Contains(docs.CopyLock, program.AdvisoryLockWord) {
		program.Report(pass, docs.Site(docs.CopyLockAt), "docs.projectCopiesLock, %q, holds no %s, and the program summary keeps the text of an advisory lock's statement alone, so the rule cannot tell the copy lock: teach package program to keep the statement the copy lock is taken with",
			docs.CopyLock, program.AdvisoryLockWord)
		return nil, nil
	}
	own := map[*program.Func]bool{}
	for _, entry := range OwnTransactionFunctions {
		fn, pkg := p.Declaration(entry.File, entry.Name)
		switch {
		case pkg == nil:
		case fn == nil:
			program.Report(pass, program.Stale(fn, pkg), "the rule finds no function %s.%s, which copylockorder.OwnTransactionFunctions lists as running in a transaction of its own: point the list at its replacement, or teach the rule to see it",
				pkg.Name, entry.Name)
		default:
			own[fn] = true
		}
	}
	reach := takes(p, docs.CopyLock)
	for _, taker := range LockTakers {
		fn, pkg := p.Declaration(taker.File, taker.Name)
		switch {
		case pkg == nil:
		case fn == nil:
			program.Report(pass, program.Stale(fn, pkg), "the rule finds no function %s.%s, which copylockorder.LockTakers names as taking %s: point the census at the function that takes it now, or teach the rule to see it",
				pkg.Name, taker.Name, taker.Takes)
		case reach[fn]&taker.Takes != taker.Takes:
			program.Report(pass, program.Stale(fn, pkg), "the rule sees %s take %s, and copylockorder.LockTakers says it takes %s: the rule has lost a chain it is about",
				fn.Name, reach[fn], taker.Takes)
		}
	}
	for _, fn := range p.Functions {
		if reach[fn]&CopyLock == 0 || reach[fn]&(PendingRow|EventAppend) == 0 {
			continue
		}
		reportOffences(pass, fn, reach, own)
	}
	return nil, nil
}

func takes(p *program.Program, copyLock string) map[*program.Func]Effect {
	reach := map[*program.Func]Effect{}
	for _, fn := range p.Functions {
		var effect Effect
		for _, statement := range fn.Function.Statements {
			if statement.Kinds&program.AdvisoryLock != 0 && strings.Contains(statement.Text, copyLock) {
				effect |= CopyLock
			}
			if statement.Kinds&program.PendingRow != 0 {
				effect |= PendingRow
			}
			if statement.Kinds&program.EventInsert != 0 {
				effect |= EventAppend
			}
		}
		if effect != 0 {
			reach[fn] = effect
		}
	}
	for changed := true; changed; {
		changed = false
		for _, fn := range p.Functions {
			effect := reach[fn]
			for _, call := range fn.Calls {
				if call.Call.Flags&program.InGo != 0 {
					continue
				}
				taken := ^Effect(0)
				if call.Call.Flags&program.InExit != 0 {
					taken = CopyLock
				}
				for callee := range Callees(call) {
					effect |= reach[callee] & taken
				}
			}
			if effect != reach[fn] {
				reach[fn], changed = effect, true
			}
		}
	}
	return reach
}

func reportOffences(pass *analysis.Pass, fn *program.Func, reach map[*program.Func]Effect, own map[*program.Func]bool) {
	held := make([]Effect, len(fn.Calls))
	for index, call := range fn.Calls {
		if call.Call.Flags&program.InExit != 0 {
			continue
		}
		for callee := range Callees(call) {
			if !own[callee] {
				held[index] |= reach[callee]
			}
		}
		held[index] &^= CopyLock
	}
	for _, call := range fn.Calls {
		if call.Call.Flags&program.Unordered != 0 {
			continue
		}
		var effect Effect
		for callee := range Callees(call) {
			effect |= reach[callee]
		}
		if effect&CopyLock == 0 {
			continue
		}
		var now Effect
		first := ""
		after := call.Call.After
		for run := 0; run+1 < len(after); run += 2 {
			for index := after[run]; index < after[run+1]; index++ {
				if held[index] == 0 {
					continue
				}
				before := fn.Calls[index]
				if first == "" {
					first = fmt.Sprintf("%s, which takes %s (%s)", called(before), held[index], before.Site())
				}
				now |= held[index]
			}
		}
		if now&(PendingRow|EventAppend) == 0 {
			continue
		}
		program.Report(pass, call.Site(), "%s calls %s, which takes the copy lock, after %s. "+
			"Take the copy lock (lockProjectCopies, through copiedAskSources, owedCopiesOf or SettleCopiesOf) before any doc_settlements_pending row and any event append: "+
			"its holder goes on to take both, so a transaction waiting on it while holding either can deadlock",
			fn.Name, called(call), first)
	}
}

func called(call *program.CallSite) string {
	switch {
	case call.Name != "":
		return call.Name
	case call.Call.Expr != "":
		return call.Call.Expr
	}
	return "a function literal"
}
