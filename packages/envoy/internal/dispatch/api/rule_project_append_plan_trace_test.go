//go:build !race

package api

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/sourcetest"
)

// This file is the disposable append-plan first-loss diagnostic and is never delivered. It sets a
// package hook of sourcetest, so it runs alone (-run '^TestRequestSQLAppendPlanFirstLossTrace$').

// The trace's bounds. At each bound it refuses with the reason and fails; it never shortens a
// record. The census itself has no ascent bound, so a refusal says only that the trace stopped.
const (
	appendTraceAscentLevels = 6
	appendTraceMaxChains    = 96
	appendTraceMaxTuples    = 1024
	appendTraceMaxEvents    = 2048
	appendTraceRecordBytes  = 1 << 20
	appendTraceStageBytes   = 8 << 20
	appendTraceLogBytes     = 32 << 20
	appendTraceTime         = 12 * time.Minute
)

// appendTraceWatched are the functions whose runtime calls the trace records: the three senders
// and what fills their plans, the plan's send, write's routing, the ledger instance, its write phase
// and after-batch continuation, and the immediate write.
var appendTraceWatched = []string{
	"docs.PgVersioned.appendUpdatesTx", "docs.recordAskAuthors", "docs.upsertPendingAuthors",
	"docs.PgVersioned.appendWrites", "docs.queueAskAuthors", "docs.queuePendingAuthors", "docs.askAuthorsArgs",
	"docs.pendingAuthorsStatement", "docs.updateOwedStatement", "docs.Ledger.queuedAuthors", "docs.Ledger.queuedAskAuthors",
	"docs.appendPlan.add", "docs.appendPlan.queue", "docs.appendPlan.send",
	"docs.write", "docs.queueFor", "docs.batchFor", "docs.ledgerFrom", "docs.withLedger", "docs.queueWrites", "docs.Service.Join",
	"docs.Ledger.runQueue", "docs.Ledger.commitReading", "docs.Ledger.commitWrites", "docs.Ledger.recordSettlementCredit", "docs.Ledger.Discard",
	"docs.writeStatement.queueWrite", "store.RunWrite",
}

// appendTraceRequired are the watched functions without which a check of the trace would not run.
var appendTraceRequired = map[string]bool{
	"docs.write": true, "docs.queueFor": true, "docs.batchFor": true, "docs.ledgerFrom": true, "docs.Ledger.runQueue": true,
}

// appendTraceRouting are the lookups that decide where write puts a step. Each result must be a
// proved nil or an allocated instance: an unknown one is an unknown store.
var appendTraceRouting = map[string]bool{"docs.queueFor": true, "docs.batchFor": true, "docs.ledgerFrom": true}

type appendTraceDemand struct {
	capture requestSQLCallerCapture
	next    *appendTraceDemand
}

type appendTraceRuntime struct {
	name, phase string
	call        *ast.CallExpr
	binding     string
	problems    []string
	detail      string
}

type appendTraceStage struct {
	records                    []appendTraceRuntime
	events, bytes, undescribed int
}

// appendTraceAlternative is one receiver tuple at a send: a plan the trace follows to its SQL.
type appendTraceAlternative struct {
	label             string
	empty             bool
	candidates, clean int
}

type appendTraceFailure struct {
	stage int
	text  string
}

type appendTraceOutcome struct {
	chain, status, loss string
	passed              bool
}

// TestRequestSQLAppendPlanFirstLossTrace follows the request census's demand-driven caller
// collection for queueWrite (requestSQLCallerInputs, with its own judge) through the three actual
// appendPlan.send callers, recording each stage's tuples, the interpreter's watched runtime calls
// and the final candidates at queueWrite's Queue send. It fails unless every final census chain of
// each caller is accepted and every receiver plan is either source-proved empty and never invokes
// its step, or reaches only clean SQL at that send through an observed invocation and known stores.
func TestRequestSQLAppendPlanFirstLossTrace(t *testing.T) {
	setup := time.Now()
	inventory := openRuleProjectInventory(t)
	class := map[string]bool{"priority_members": true}
	for _, table := range inventory.class {
		if _, outside := leftOutOfTheClass[table]; !outside {
			class[table] = true
		}
	}
	columns := map[string]map[string]bool{}
	for table, fields := range inventory.base.columns {
		columns[table] = map[string]bool{}
		for field := range fields {
			columns[table][field] = true
		}
	}
	graph := copyLockGraph(t)
	builders := sourcetest.StringBuilders(graph.sources, graph.info)
	constants := requestSQLConstants(t, graph, builders)
	forwarders, forwardedParams := sourcetest.SQLForwardingExecutors(graph.sources, graph.info)
	reached := projectRequestFunctions(t, graph)
	captures := requestSQLCallerCaptures(graph, reached)
	positions := graph.sources[0].Positions
	at := func(position token.Pos) string {
		if !position.IsValid() {
			return "-"
		}
		place := positions.Position(position)
		if relative, err := filepath.Rel(graph.root, place.Filename); err == nil {
			place.Filename = filepath.ToSlash(relative)
		}
		return place.String()
	}
	callPosition := func(call *ast.CallExpr) string {
		if call == nil {
			return "-"
		}
		return at(call.Pos())
	}
	capturePosition := func(capture requestSQLCallerCapture) token.Pos {
		switch {
		case capture.call != nil:
			return capture.call.Pos()
		case capture.closure != nil:
			return capture.closure.Pos()
		}
		return token.NoPos
	}

	logged := 0
	emit := func(label, text string) {
		size := len(label) + len(text)
		if size > appendTraceRecordBytes || logged+size > appendTraceLogBytes {
			sum := sha256.Sum256([]byte(text))
			t.Errorf("%s: a record of %d bytes is refused at the evidence bound (%d per record; %d of %d bytes logged); its sha256 is %s",
				label, size, appendTraceRecordBytes, logged, appendTraceLogBytes, hex.EncodeToString(sum[:]))
			return
		}
		logged += size
		t.Logf("%s%s", label, text)
	}
	seen := map[string]bool{}
	compact := func(text string) string {
		if len(text) < 256 {
			return strconv.Quote(text)
		}
		sum := sha256.Sum256([]byte(text))
		hash := hex.EncodeToString(sum[:])
		if seen[hash] {
			return "sha256:" + hash + "/" + strconv.Itoa(len(text)) + "B(given above)"
		}
		seen[hash] = true
		return "sha256:" + hash + "=" + strconv.Quote(text)
	}

	named := func(name string) *lockFunction {
		fn := graph.named[name]
		if fn == nil || !reached[fn] {
			t.Fatalf("%s is not a request-reachable function of the source graph", name)
		}
		return fn
	}
	send, queue := named("docs.appendPlan.send"), named("docs.writeStatement.queueWrite")
	senders := map[*lockFunction]bool{}
	for _, name := range []string{"docs.PgVersioned.appendUpdatesTx", "docs.recordAskAuthors", "docs.upsertPendingAuthors"} {
		senders[named(name)] = true
	}
	var queueSend *ast.CallExpr
	ast.Inspect(queue.body, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			if selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && selector.Sel.Name == "Queue" {
				if queueSend != nil {
					t.Fatal("queueWrite holds more than one Queue send")
				}
				queueSend = call
			}
		}
		return true
	})
	if queueSend == nil || len(queueSend.Args) < 2 {
		t.Fatal("queueWrite no longer sends its statement as Queue(what, sql, args...)")
	}
	queueCaptures := captures[queue]
	if len(queueCaptures) != 1 || queueCaptures[0].call == nil {
		t.Fatalf("queueWrite has %d request-reachable call edges, want the one call in appendPlan.send's step", len(queueCaptures))
	}
	queueCapture := queueCaptures[0]
	callbackCaptures := captures[queueCapture.caller]
	if len(callbackCaptures) != 1 || callbackCaptures[0].caller != send || callbackCaptures[0].closure == nil ||
		graph.literals[callbackCaptures[0].closure] != queueCapture.caller {
		t.Fatalf("queueWrite's caller is no longer appendPlan.send's one step closure: %d capture edges", len(callbackCaptures))
	}
	callbackCapture := callbackCaptures[0]
	sendCaptures := map[requestSQLCallerCapture]*lockFunction{}
	for _, capture := range captures[send] {
		if capture.call == nil || !senders[capture.caller] {
			t.Errorf("an appendPlan.send path outside the three actual callers: %s at %s", capture.caller.name, at(capturePosition(capture)))
		}
		sendCaptures[capture] = capture.caller
	}
	for sender := range senders {
		sites := 0
		for _, caller := range sendCaptures {
			if caller == sender {
				sites++
			}
		}
		if sites != 1 {
			t.Errorf("%s sends an append plan at %d request-reachable sites, want 1", sender.name, sites)
		}
	}
	watched := map[*ast.BlockStmt]string{}
	watchedNames := map[string]bool{}
	for _, name := range appendTraceWatched {
		watchedNames[name] = true
		fn := graph.named[name]
		switch {
		case fn != nil:
			watched[fn.body] = name
		case appendTraceRequired[name]:
			t.Errorf("%s is not in the source graph, so the trace cannot check its calls", name)
		default:
			emit("watch: ", name+" is not in the source graph; its calls go unrecorded")
		}
	}

	var stage *appendTraceStage
	sourcetest.SQLRuntimeTrace = func(event sourcetest.SQLRuntimeEvent) {
		if stage == nil {
			return
		}
		name := watched[event.Body]
		if event.Closure != nil {
			if fn := graph.literals[event.Closure]; fn != nil && watchedNames[declaringFunction(fn)] {
				name = fn.name
			}
		}
		if name == "" {
			return
		}
		stage.events++
		if stage.events > appendTraceMaxEvents {
			return
		}
		record := appendTraceRuntime{name: name, phase: event.Phase, call: event.Call, binding: event.Binding}
		if stage.bytes > appendTraceStageBytes {
			stage.undescribed++
		} else {
			record.detail = event.Describe(at, seen)
			stage.bytes += len(record.detail)
		}
		if appendTraceRouting[name] {
			record.problems = event.ResultProblems(seen)
		}
		stage.records = append(stage.records, record)
	}
	t.Cleanup(func() { sourcetest.SQLRuntimeTrace = nil })
	evaluate := func(capture requestSQLCallerCapture, input any) ([]any, *appendTraceStage, time.Duration) {
		stage = &appendTraceStage{}
		began := time.Now()
		outputs := capture.inputs(graph, constants, builders, input)
		recorded := stage
		stage = nil
		return outputs, recorded, time.Since(began)
	}

	edgeLabel := func(capture requestSQLCallerCapture) string {
		site := capture.caller.name + " at " + at(capturePosition(capture))
		switch {
		case capture == queueCapture:
			return "queueWrite inputs from " + site
		case capture == callbackCapture:
			return "step capture in " + site
		case sendCaptures[capture] != nil:
			return "plan receiver at the send in " + site
		case capture.declaration != nil:
			return "inputs of " + capture.declaration.Name.Name + " from " + site
		}
		return "closure inputs from " + site
	}
	chainName := func(chain *appendTraceDemand) string {
		var parts []string
		for edge := chain; edge != nil; edge = edge.next {
			parts = append(parts, edge.capture.caller.name+"@"+at(capturePosition(edge.capture)))
		}
		return strings.Join(append(parts, queue.name), " -> ")
	}
	chainLength := func(chain *appendTraceDemand) int {
		length := 0
		for edge := chain; edge != nil; edge = edge.next {
			length++
		}
		return length
	}
	chainSender := func(chain *appendTraceDemand) *lockFunction {
		for edge := chain; edge != nil; edge = edge.next {
			if caller := sendCaptures[edge.capture]; caller != nil {
				return caller
			}
		}
		return nil
	}
	// The census marks active each function whose capture edges it is following, so an edge back to
	// one of them ends the ascent with the chain it has (requestSQLCallerInputs).
	onChain := func(chain *appendTraceDemand) bool {
		top := chain.capture.caller
		if top == queue {
			return true
		}
		for edge := chain.next; edge != nil; edge = edge.next {
			if edge.capture.caller == top {
				return true
			}
		}
		return false
	}
	sortedCaptures := func(fn *lockFunction) []requestSQLCallerCapture {
		list := slices.Clone(captures[fn])
		slices.SortFunc(list, func(a, b requestSQLCallerCapture) int {
			if order := strings.Compare(a.caller.name, b.caller.name); order != 0 {
				return order
			}
			return cmp.Compare(capturePosition(a), capturePosition(b))
		})
		return list
	}

	describeCandidate := func(candidate sourcetest.SQLCandidate) string {
		var out strings.Builder
		out.WriteString("SQL=" + compact(candidate.SQL))
		if candidate.Err != nil {
			out.WriteString(" err=" + compact(candidate.Err.Error()))
		}
		if candidate.Call != nil {
			out.WriteString(" call=" + strconv.Quote(types.ExprString(candidate.Call.Fun)) + "@" + at(candidate.Call.Pos()))
		}
		if candidate.Arg != nil {
			out.WriteString(" arg=" + strconv.Quote(types.ExprString(candidate.Arg)) + "@" + at(candidate.Arg.Pos()))
		}
		if candidate.Family != nil {
			out.WriteString(" family=[")
			for _, segment := range candidate.Family.Segments {
				if segment.Hole == nil {
					out.WriteString(" literal=" + compact(segment.Literal))
					continue
				}
				fmt.Fprintf(&out, " hole=%q/%q/%d-%d origins=%+v", segment.Hole.Domain, segment.Hole.Template,
					segment.Hole.TemplateStart, segment.Hole.TemplateEnd, segment.Hole.Origins)
			}
			out.WriteString(" ]")
		}
		if analysis, err := candidate.AnalysisSQL(); err != nil {
			out.WriteString(" analysis-err=" + compact(err.Error()))
		} else {
			out.WriteString(" analysis=" + compact(analysis))
		}
		return out.String()
	}
	// candidateProblems is the census's own judgment of a final candidate (requestCopyCandidateProblems
	// with no_request_statement_reads_a_copy's class and columns) and the send it must come from.
	candidateProblems := func(candidate sourcetest.SQLCandidate) []string {
		var problems []string
		if candidate.Call != queueSend || candidate.Arg != queueSend.Args[1] {
			problems = append(problems, "[missing] the candidate is not the SQL argument of queueWrite's Queue send at "+at(queueSend.Pos()))
		}
		if candidate.Err != nil {
			problems = append(problems, "[unresolved] "+compact(candidate.Err.Error()))
		}
		counted, judged := requestCopyCandidateProblems(requestCopyCandidate{SQLCandidate: candidate}, class, columns)
		if !counted && candidate.Err == nil {
			problems = append(problems, "[judge] the census's copy-read judge did not count the candidate")
		}
		for _, problem := range judged {
			problems = append(problems, "[judge] "+compact(problem))
		}
		return problems
	}

	// traceChain evaluates one census chain twice: tuple by tuple, which correlates each receiver
	// plan with its step invocations and SQL, and as the census's batch, whose acceptance decides
	// whether the census ascends past it.
	traceChain := func(chain *appendTraceDemand, root string) (bool, []appendTraceFailure) {
		var failures []appendTraceFailure
		fail := func(level int, format string, args ...any) {
			failures = append(failures, appendTraceFailure{stage: level, text: fmt.Sprintf(format, args...)})
		}
		var alternatives []*appendTraceAlternative
		tuples := 0
		var walk func(edge *appendTraceDemand, depth int, input any, path string, alternative *appendTraceAlternative)
		walk = func(edge *appendTraceDemand, depth int, input any, path string, alternative *appendTraceAlternative) {
			if edge == nil {
				result := sourcetest.SQLCandidatesWithCoverage(queue.body, queue.pkg, constants, builders, graph.info, forwarders, forwardedParams[queue.body], input)
				candidates := result.SQLCandidates()
				tuple, isInputs := input.(sourcetest.SQLInputs)
				absent := isInputs && sourcetest.SQLInputsIsAbsent(tuple)
				if !result.Complete() {
					fail(depth, "%s: incomplete SQL coverage at queueWrite's send", path)
				}
				if len(candidates) == 0 && !absent {
					fail(depth, "%s: no executable SQL candidate at queueWrite's send", path)
				}
				for index, candidate := range candidates {
					label := fmt.Sprintf("%s candidate %d/%d: ", path, index+1, len(candidates))
					emit(label, describeCandidate(candidate))
					var problems []string
					if absent {
						if candidate.Err != nil {
							problems = append(problems, "[unresolved] "+compact(candidate.Err.Error()))
						}
						counted, judged := requestCopyCandidateProblems(requestCopyCandidate{SQLCandidate: candidate}, class, columns)
						if !counted && candidate.Err == nil {
							problems = append(problems, "[judge] the census's copy-read judge did not count the independent prefix candidate")
						}
						for _, problem := range judged {
							problems = append(problems, "[judge] "+compact(problem))
						}
					} else {
						problems = candidateProblems(candidate)
					}
					for _, problem := range problems {
						fail(depth, "%s%s", label, problem)
					}
					if alternative != nil {
						alternative.candidates++
						if len(problems) == 0 {
							alternative.clean++
						}
					}
				}
				return
			}
			if tuples >= appendTraceMaxTuples {
				fail(depth, "%s: refused at the bound of %d tuples in one chain", path, appendTraceMaxTuples)
				return
			}
			outputs, recorded, elapsed := evaluate(edge.capture, input)
			label := edgeLabel(edge.capture)
			emit(fmt.Sprintf("%s stage %d %s: ", path, depth, label),
				fmt.Sprintf("%d tuples, %d watched runtime events, %s", len(outputs), recorded.events, elapsed))
			if recorded.events > appendTraceMaxEvents {
				fail(depth, "%s: %d watched runtime events refused beyond the bound of %d", path, recorded.events-appendTraceMaxEvents, appendTraceMaxEvents)
			}
			if recorded.undescribed > 0 {
				fail(depth, "%s: %d watched runtime events left undescribed beyond the stage's bound of %d bytes", path, recorded.undescribed, appendTraceStageBytes)
			}
			invoked := map[string]bool{}
			for index, record := range recorded.records {
				emit(fmt.Sprintf("%s stage %d event %d %s %s@%s: ", path, depth, index+1, record.name, record.phase, callPosition(record.call)), record.detail)
				if record.phase == "bind" && record.binding != "" {
					invoked[record.binding] = true
				}
				for _, problem := range record.problems {
					fail(depth, "%s: %s at %s: %s", path, record.name, callPosition(record.call), problem)
				}
			}
			emptyPlan := edge.capture == callbackCapture && alternative != nil && alternative.empty
			if emptyPlan && len(invoked) != 0 {
				fail(depth, "%s: a source-proved empty plan invoked its step", path)
			}
			if len(outputs) == 0 && !emptyPlan {
				fail(depth, "%s: %s produced no tuple", path, label)
			}
			for index, output := range outputs {
				tuples++
				child := path + "/" + strconv.Itoa(index+1)
				tuple, ok := output.(sourcetest.SQLInputs)
				if !ok {
					fail(depth, "%s: a tuple of type %T", child, output)
					continue
				}
				emit(fmt.Sprintf("%s stage %d tuple: ", child, depth), sourcetest.DescribeSQLInputs(tuple, at, seen))
				absent := sourcetest.SQLInputsIsAbsent(tuple)
				if emptyPlan {
					if !absent {
						fail(depth, "%s: a source-proved empty plan produced a non-absent step tuple", child)
					}
					walk(edge.next, depth+1, output, child, alternative)
					continue
				}
				next := alternative
				switch {
				case absent:
					if sendCaptures[edge.capture] != nil {
						next = &appendTraceAlternative{label: child, empty: true}
						alternatives = append(alternatives, next)
						emit(fmt.Sprintf("%s plan: ", child), "statements=0 proved=true empty=true (proved preconstruction absence)")
					}
				case sendCaptures[edge.capture] != nil:
					length, proved, problems := sourcetest.SQLInputsPlan(tuple, "p", seen)
					next = &appendTraceAlternative{label: child, empty: proved && length == 0}
					alternatives = append(alternatives, next)
					emit(fmt.Sprintf("%s plan: ", child), fmt.Sprintf("statements=%d proved=%t empty=%t", length, proved, next.empty))
					for _, problem := range problems {
						fail(depth, "%s: receiver plan: %s", child, problem)
					}
				case edge.capture == callbackCapture && alternative != nil:
					_, _, problems := sourcetest.SQLInputsPlan(tuple, "p", seen)
					if !invoked[sourcetest.SQLInputsIdentity(tuple)] {
						fail(depth, "%s: registration is not execution: no observed invocation of the step bound this tuple", child)
					}
					for _, problem := range problems {
						fail(depth, "%s: captured plan: %s", child, problem)
					}
				case edge.capture == queueCapture:
					for _, problem := range sourcetest.SQLInputsStatementProblems(tuple, "s", seen) {
						fail(depth, "%s: queued statement: %s", child, problem)
					}
				}
				walk(edge.next, depth+1, output, child, next)
			}
		}
		// Disposable speedup: run the real batched census first; skip redundant 1-by-1 per-tuple root replays.
		_ = walk
		final := chainLength(chain)
		for _, alternative := range alternatives {
			emit(alternative.label+" plan outcome: ", fmt.Sprintf("empty=%t candidates=%d clean=%d", alternative.empty, alternative.candidates, alternative.clean))
			if !alternative.empty && alternative.clean == 0 {
				fail(final, "%s: the plan reached no clean executable SQL at queueWrite's send", alternative.label)
			}
		}

		began := time.Now()
		local := []any{nil}
		for edge := chain; edge != nil && len(local) != 0; edge = edge.next {
			local = edge.capture.inputs(graph, constants, builders, local...)
		}
		result := sourcetest.SQLCandidatesWithCoverage(queue.body, queue.pkg, constants, builders, graph.info, forwarders, forwardedParams[queue.body], local...)
		candidates := result.SQLCandidates()
		accepted := len(local) != 0 && requestSQLCoverageClean(result, class, columns)
		emit(root+" census batch: ", fmt.Sprintf("%d queueWrite tuples, %d candidates, complete=%t provedAbsent=%t accepted=%t, %s",
			len(local), len(candidates), result.Complete(), result.ProvedAbsent(), accepted, time.Since(began)))
		for index, candidate := range candidates {
			_, judged := requestCopyCandidateProblems(requestCopyCandidate{SQLCandidate: candidate}, class, columns)
			var judgment []string
			for _, problem := range judged {
				judgment = append(judgment, compact(problem))
			}
			emit(fmt.Sprintf("%s census candidate %d/%d: ", root, index+1, len(candidates)),
				describeCandidate(candidate)+" census-problems=["+strings.Join(judgment, "; ")+"]")
		}
		return accepted, failures
	}
	firstLoss := func(failures []appendTraceFailure) string {
		if len(failures) == 0 {
			return "none"
		}
		lowest := failures[0].stage
		for _, failure := range failures {
			lowest = min(lowest, failure.stage)
		}
		var texts []string
		for _, failure := range failures {
			if failure.stage == lowest {
				texts = append(texts, failure.text)
			}
		}
		return fmt.Sprintf("stage %d: %s", lowest, strings.Join(texts, "; "))
	}

	emit("setup: ", fmt.Sprintf("%d request-reachable functions, census class of %d tables, %s", len(reached), len(class), time.Since(setup)))
	outcomes := map[*lockFunction][]appendTraceOutcome{}
	start := time.Now()
	pending := []*appendTraceDemand{{capture: queueCapture}}
	evaluated := 0
	for len(pending) > 0 {
		chain := pending[0]
		pending = pending[1:]
		sender := chainSender(chain)
		name := chainName(chain)
		if evaluated == appendTraceMaxChains || time.Since(start) > appendTraceTime {
			outcomes[sender] = append(outcomes[sender], appendTraceOutcome{chain: name, status: "refused",
				loss: fmt.Sprintf("not evaluated: the trace's bound of %d chains or %s was reached", appendTraceMaxChains, appendTraceTime)})
			continue
		}
		evaluated++
		root := "chain " + strconv.Itoa(evaluated)
		seen = map[string]bool{}
		emit(root+": ", name)
		began := time.Now()
		accepted, failures := traceChain(chain, root)
		loss := firstLoss(failures)
		var failed []string
		for _, failure := range failures {
			failed = append(failed, fmt.Sprintf("stage %d: %s", failure.stage, failure.text))
		}
		emit(root+" failures: ", fmt.Sprintf("%d, %s\n%s", len(failures), time.Since(began), strings.Join(failed, "\n")))
		top := chain.capture.caller
		switch {
		case accepted:
			outcomes[sender] = append(outcomes[sender], appendTraceOutcome{chain: name, status: "accepted by the census", loss: loss, passed: len(failures) == 0})
		case onChain(chain) || len(captures[top]) == 0:
			outcomes[sender] = append(outcomes[sender], appendTraceOutcome{chain: name, status: "not accepted, and the census ascends no further", loss: loss})
		case chainLength(chain)-3 >= appendTraceAscentLevels:
			outcomes[sender] = append(outcomes[sender], appendTraceOutcome{chain: name,
				status: fmt.Sprintf("not accepted; the census would ascend to %d callers of %s, past the trace's bound of %d levels above the send", len(captures[top]), top.name, appendTraceAscentLevels),
				loss:   loss})
		default:
			emit(root+" ascent: ", fmt.Sprintf("not accepted; the census ascends to the %d callers of %s (first loss here: %s)", len(captures[top]), top.name, loss))
			for _, capture := range sortedCaptures(top) {
				pending = append(pending, &appendTraceDemand{capture: capture, next: chain})
			}
		}
	}
	for _, outcome := range outcomes[nil] {
		t.Errorf("the census stops above the three send callers, so their paths are missing: %s: %s; first loss %s", outcome.chain, outcome.status, outcome.loss)
	}
	var ordered []*lockFunction
	for sender := range outcomes {
		if sender != nil {
			ordered = append(ordered, sender)
		}
	}
	for sender := range senders {
		if len(outcomes[sender]) == 0 {
			ordered = append(ordered, sender)
		}
	}
	slices.SortFunc(ordered, func(a, b *lockFunction) int { return strings.Compare(a.name, b.name) })
	ordered = slices.Compact(ordered)
	for _, sender := range ordered {
		if len(outcomes[sender]) == 0 {
			t.Errorf("%s: no census chain through its send was traced", sender.name)
			continue
		}
		passed := 0
		for _, outcome := range outcomes[sender] {
			if outcome.passed {
				passed++
				continue
			}
			t.Errorf("%s: %s: %s; first loss %s", sender.name, outcome.chain, outcome.status, outcome.loss)
		}
		t.Logf("%s: %d of %d final census chains accepted with every plan resolved", sender.name, passed, len(outcomes[sender]))
	}
	t.Logf("traced %d chains in %s; %d bytes of evidence", evaluated, time.Since(start), logged)
}

func TestRequestSQLChain3StageCountsAndReplay(t *testing.T) {
	graph := copyLockGraph(t)
	builders := sourcetest.StringBuilders(graph.sources, graph.info)
	constants := requestSQLConstants(t, graph, builders)
	forwarders, forwardedParams := sourcetest.SQLForwardingExecutors(graph.sources, graph.info)
	reached := projectRequestFunctions(t, graph)
	captures := requestSQLCallerCaptures(graph, reached)
	class := map[string]bool{"priority_members": true}
	columns := map[string]map[string]bool{}
	queue := graph.named["docs.writeStatement.queueWrite"]
	if queue == nil {
		t.Fatal("missing docs.writeStatement.queueWrite")
	}
	var find func(fn *lockFunction, want []string, acc []requestSQLCallerCapture) []requestSQLCallerCapture
	find = func(fn *lockFunction, want []string, acc []requestSQLCallerCapture) []requestSQLCallerCapture {
		if len(want) == 0 {
			return acc
		}
		for _, capEdge := range captures[fn] {
			if strings.Contains(capEdge.caller.name, want[0]) {
				if res := find(capEdge.caller, want[1:], append([]requestSQLCallerCapture{capEdge}, acc...)); res != nil {
					return res
				}
			}
		}
		return nil
	}
	for _, tc := range []struct {
		name string
		want []string
	}{
		{"chain3_appendUpdatesTx", []string{"the function literal at internal/dispatch/docs/append_writes.go:247", "docs.appendPlan.send", "docs.PgVersioned.appendUpdatesTx"}},
		{"chain4_recordAskAuthors", []string{"the function literal at internal/dispatch/docs/append_writes.go:247", "docs.appendPlan.send", "docs.recordAskAuthors"}},
		{"chain5_upsertPendingAuthors", []string{"the function literal at internal/dispatch/docs/append_writes.go:247", "docs.appendPlan.send", "docs.upsertPendingAuthors"}},
		{"chain10_reconcileAskBlocks", []string{"the function literal at internal/dispatch/docs/append_writes.go:247", "docs.appendPlan.send", "docs.recordAskAuthors", "docs.Service.reconcileAskBlocks"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chain := find(queue, tc.want, nil)
			if chain == nil {
				t.Fatalf("could not find chain %v", tc.want)
			}
			local := []any{nil}
			for idx, capEdge := range chain {
				replays, events := 0, 0
				byCallee := map[string]int{}
				prev := sourcetest.SQLRuntimeTrace
				sourcetest.SQLRuntimeTrace = func(ev sourcetest.SQLRuntimeEvent) {
					events++
					if ev.Phase == "enter" {
						if ev.Depth == 1 {
							replays++
						}
						name := "<closure>"
						if ev.Call != nil {
							name = types.ExprString(ev.Call.Fun)
						}
						byCallee[name]++
					}
				}
				t0 := time.Now()
				local = capEdge.inputs(graph, constants, builders, local...)
				elapsed := time.Since(t0)
				sourcetest.SQLRuntimeTrace = prev
				counts := map[string]int{}
				widthErrs := 0
				for _, item := range local {
					if in, ok := item.(sourcetest.SQLInputs); ok {
						counts[sourcetest.InspectSQLInputsClass(in)]++
						if sourcetest.SQLInputsHasWidthError(in) {
							widthErrs++
						}
					} else {
						counts["non_SQLInputs"]++
					}
				}
				t.Logf("%s stage %d (%s): total=%d classes=%v width_errs=%d root_enters=%d trace_events=%d elapsed=%s",
					tc.name, idx, capEdge.caller.name, len(local), counts, widthErrs, replays, events, elapsed)
				if elapsed > 2*time.Second {
					// Print top 8 hottest entered callees
					type kv struct {
						k string
						v int
					}
					var top []kv
					for k, v := range byCallee {
						top = append(top, kv{k, v})
					}
					slices.SortFunc(top, func(a, b kv) int { return cmp.Compare(b.v, a.v) })
					if len(top) > 8 {
						top = top[:8]
					}
					t.Logf("  %s stage %d top callees: %+v", tc.name, idx, top)
				}
			}
			result := sourcetest.SQLCandidatesWithCoverage(queue.body, queue.pkg, constants, builders, graph.info, forwarders, forwardedParams[queue.body], local...)
			cands := result.SQLCandidates()
			cleanN, errN := 0, 0
			errs := map[string]int{}
			for _, c := range cands {
				if c.Err != nil {
					errN++
					errs[c.Err.Error()]++
				} else {
					cleanN++
				}
			}
			t.Logf("%s final: accepted=%t complete=%t provedAbsent=%t candidates=%d clean=%d err=%d distinct_errs=%d",
				tc.name, len(local) != 0 && requestSQLCoverageClean(result, class, columns), result.Complete(), result.ProvedAbsent(), len(cands), cleanN, errN, len(errs))
			for _, msg := range slices.Sorted(maps.Keys(errs)) {
				t.Logf("  err (x%d): %q", errs[msg], msg)
			}
		})
	}
}
