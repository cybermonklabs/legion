package store

import (
	"runtime"
	"strings"
	"sync"
)

type statementOwner struct {
	module   string
	function string
}

type frameResolution struct {
	skip  bool
	owner statementOwner
}

func (t *statementTimer) callerOwner(skip int) statementOwner {
	var pcs [statementStackDepth]uintptr
	n := runtime.Callers(skip, pcs[:])
	for _, pc := range pcs[:n] {
		if resolved := ownerFrames.resolve(pc); !resolved.skip {
			return resolved.owner
		}
	}
	return statementOwner{module: "unknown", function: "unknown"}
}

// ownerOf is the owner of a statement queued for a later send: the function that queued it,
// else the owner a docs ledger saved for the step that queued it, where the function that queued
// it is one the walk skips. False where present is false or neither is a frame the walk keeps,
// and the statement is named by its sender.
func ownerOf(owner queueOwner, present bool) (statementOwner, bool) {
	if !present {
		return statementOwner{}, false
	}
	for _, pc := range [2]uintptr{owner.pc, owner.step} {
		if pc == 0 {
			continue
		}
		if resolved := ownerFrames.resolve(pc); !resolved.skip {
			return resolved.owner, true
		}
	}
	return statementOwner{}, false
}

// CallerOwner is the program counter of the function that owns a statement its caller defers to
// a later step: the first frame above that caller that the statement timer's walk does not skip
// (shouldSkipFunction), zero where it skips every frame. A docs ledger saves it beside each step
// it defers, for the statements that step queues through a helper the walk skips
// (WriteBatch.RunStep).
func CallerOwner() uintptr {
	var pcs [statementStackDepth]uintptr
	n := runtime.Callers(3, pcs[:])
	for _, pc := range pcs[:n] {
		if !ownerFrames.resolve(pc).skip {
			return pc
		}
	}
	return 0
}

// frameCache keeps what each program counter resolves to: the first frame at it, an inlined one
// included, that the walk does not skip, with its owner. Which function a program counter is in
// does not change while the process runs, so one cache serves every timer and every queue.
type frameCache struct {
	mu     sync.RWMutex
	frames map[uintptr]frameResolution
}

var ownerFrames = frameCache{frames: make(map[uintptr]frameResolution, 512)}

func (c *frameCache) resolve(pc uintptr) frameResolution {
	c.mu.RLock()
	resolved, ok := c.frames[pc]
	c.mu.RUnlock()
	if ok {
		return resolved
	}
	frames := runtime.CallersFrames([]uintptr{pc})
	resolved = frameResolution{skip: true}
	for {
		frame, more := frames.Next()
		if frame.Function != "" && !shouldSkipFunction(frame.Function) {
			resolved = frameResolution{owner: ownerOfFunction(frame.Function)}
			break
		}
		if !more {
			break
		}
	}
	c.mu.Lock()
	c.frames[pc] = resolved
	c.mu.Unlock()
	return resolved
}

// skippedStoreReceivers are the receiver types of internal/dispatch/store whose methods (and any
// closures those methods create) forward a caller's SQL or transaction rather than owning SQL of
// their own. Queued is among them because a read at a cut sends a write batch's statement from
// inside the callback Queued's methods install (cutBatchResults.Close runs it); statementTimer and
// poolTracer are the tracer's own frames above every statement.
var skippedStoreReceivers = map[string]bool{
	"Pool":            true,
	"cutTx":           true,
	"cutRow":          true,
	"cutBatchResults": true,
	"trackedTx":       true,
	"trackedRows":     true,
	"WriteBatch":      true,
	"Batch":           true,
	"Queued":          true,
	"statementTimer":  true,
	"poolTracer":      true,
}

// skippedStoreFreeFuncs are the free functions of internal/dispatch/store whose calls forward a
// caller's SQL or batch rather than owning SQL of their own. The cut paths (queryAtCut and the
// rest) are *Pool methods, which the receiver rule skips.
var skippedStoreFreeFuncs = map[string]bool{
	"bindBatch":      true,
	"endRead":        true,
	"QueueExec":      true,
	"QueueExecOwned": true,
	"queueExec":      true,
	"RunWrite":       true,
}

// skippedDocsReceivers and skippedDocsFreeFuncs are docs's write layer: the functions that carry
// a writer's statement to its transaction's write phase, at once or deferred to a step its ledger
// runs later (docs/ledger.go), and own none of it. (*Ledger).Queue and AfterWrites defer a
// caller's step.
var (
	skippedDocsReceivers = map[string]bool{
		"writeStatement": true,
		"appendPlan":     true,
	}
	skippedDocsFreeFuncs = map[string]bool{
		"write":     true,
		"writeExec": true,
		"execStep":  true,
	}
	skippedLedgerMethods = map[string]bool{
		"Queue":       true,
		"AfterWrites": true,
	}
)

// forwardingMethodNames are pgx's querying method names, skipped on any receiver type outside
// internal/dispatch/store whose method forwards its caller's SQL (api.closureBudget,
// refs.taggedQueryer): one whose parameters are a context, the SQL and its arguments. The walk sees
// names alone, so notForwardingMethods names each method outside the store that has such a name
// and other parameters, and owns what it sends.
var forwardingMethodNames = map[string]bool{
	"Query":     true,
	"QueryRow":  true,
	"Exec":      true,
	"SendBatch": true,
	"CopyFrom":  true,
}

var notForwardingMethods = map[string]bool{
	pgmigratePkgPath + ".(Locking).Exec":                                             true,
	envoyModPrefix + "internal/dispatch/mergewindow/mergewindowtest.(*Harness).Exec": true,
}

// parseFunctionName splits a runtime.Frame.Function string into its package path, normalized
// receiver type name (without leading "*" or parentheses, empty for free functions), method or
// function name, and display name (with closures folded into their enclosing function and value
// receivers formatted as (T).Method, pointer receivers as (*T).Method).
func parseFunctionName(fn string) (pkg, recv, method, display string) {
	slash := strings.LastIndexByte(fn, '/')
	searchFrom := 0
	if slash >= 0 {
		searchFrom = slash + 1
	}
	dot := strings.IndexByte(fn[searchFrom:], '.')
	if dot < 0 {
		return "", "", fn, fn
	}
	dot += searchFrom
	pkg = fn[:dot]
	symbol := fn[dot+1:]
	symbol = strings.TrimSuffix(symbol, "-fm")

	parts := splitSymbolParts(symbol)
	for len(parts) > 1 && isClosurePart(parts[len(parts)-1]) {
		parts = parts[:len(parts)-1]
	}
	if len(parts) == 0 {
		return pkg, "", symbol, symbol
	}
	if len(parts) == 1 {
		method = parts[0]
		return pkg, "", method, method
	}
	rawRecv := parts[0]
	method = parts[1]
	if strings.HasPrefix(rawRecv, "(*") && strings.HasSuffix(rawRecv, ")") {
		recv = rawRecv[2 : len(rawRecv)-1]
		display = rawRecv + "." + method
	} else if strings.HasPrefix(rawRecv, "(") && strings.HasSuffix(rawRecv, ")") {
		recv = rawRecv[1 : len(rawRecv)-1]
		display = rawRecv + "." + method
	} else {
		recv = rawRecv
		display = "(" + rawRecv + ")." + method
	}
	if idx := strings.IndexByte(recv, '['); idx >= 0 {
		recv = recv[:idx]
	}
	return pkg, recv, method, display
}

func splitSymbolParts(symbol string) []string {
	var parts []string
	depthParen := 0
	depthBracket := 0
	start := 0
	for i := range len(symbol) {
		switch symbol[i] {
		case '(':
			depthParen++
		case ')':
			if depthParen > 0 {
				depthParen--
			}
		case '[':
			depthBracket++
		case ']':
			if depthBracket > 0 {
				depthBracket--
			}
		case '.':
			if depthParen == 0 && depthBracket == 0 {
				parts = append(parts, symbol[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, symbol[start:])
	return parts
}

func isClosurePart(part string) bool {
	if part == "" {
		return false
	}
	for _, prefix := range []string{"func", "deferwrap", "gowrap"} {
		if rest, ok := strings.CutPrefix(part, prefix); ok && isAllDigits(rest) {
			return true
		}
	}
	return isAllDigits(part)
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func shouldSkipFunction(fn string) bool {
	if fn == "" {
		return true
	}
	pkg, recv, method, display := parseFunctionName(fn)
	if pkg == "" || pkg == "runtime" || strings.HasPrefix(pkg, "runtime/") {
		return true
	}
	if pkg == pgxPkgPath || strings.HasPrefix(pkg, pgxPkgPath+"/") {
		return true
	}
	if pkg == pgtracePkgPath && recv == "" && method == "Untraced" {
		return true
	}
	if pkg == apiPkgPath && recv == "" && method == "queueExec" {
		return true
	}
	switch pkg {
	case storePkgPath:
		if recv != "" {
			return skippedStoreReceivers[recv]
		}
		return skippedStoreFreeFuncs[method]
	case docsPkgPath:
		if skippedDocsReceivers[recv] || (recv == "Ledger" && skippedLedgerMethods[method]) {
			return true
		}
		if recv == "" && skippedDocsFreeFuncs[method] {
			return true
		}
	}
	return recv != "" && forwardingMethodNames[method] && !notForwardingMethods[pkg+"."+display]
}

func ownerOfFunction(fn string) statementOwner {
	pkg, _, _, display := parseFunctionName(fn)
	return statementOwner{
		module:   moduleOfPackage(pkg),
		function: display,
	}
}

// moduleOfPackage is the module of the function's package pkg. In a built binary Go names every
// function of the main package main.<name>, and only the Dispatch server turns this timer on
// (ObservingStatements), so main is cmd/dispatch.
func moduleOfPackage(pkg string) string {
	if mod, ok := strings.CutPrefix(pkg, dispatchPkgPrefix); ok {
		return mod
	}
	if mod, ok := strings.CutPrefix(pkg, envoyModPrefix); ok {
		return mod
	}
	switch pkg {
	case "":
		return "unknown"
	case "main":
		return "cmd/dispatch"
	}
	return pkg
}
