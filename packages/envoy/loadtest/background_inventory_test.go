package main

//ci:reads packages/envoy/cmd/dispatch/*.go TestEveryBackgroundLoopOfTheServerHasOneClass parses each start of background work in the server's command
//ci:reads packages/envoy/internal/dispatch/docs/*.go TestEveryBackgroundLoopOfTheServerHasOneClass parses the document service for the in-process drains the inventory names
//ci:reads packages/envoy/internal/dispatch/api/*.go TestEveryBackgroundLoopOfTheServerHasOneClass parses the API server for the in-process drains the inventory names

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// serverCommand is the server's command. At this head its non-test Go is the registry of the
// server's background loops: each start is a go statement, a goroutine of a sync.WaitGroup's Go,
// or a statement whose start comment names a class that keeps running (main.go's header).
const serverCommand = "../cmd/dispatch"

// serverStartLoops names the loop each start in serverCommand starts, by backgroundStarts' key
// (the function that starts it, then the call it starts, with the pass a duty runner runs:
// startKey).
var serverStartLoops = map[string]string{
	"startPprof: server.Close":                                           "pprof",
	"startPprof: server.Serve":                                           "pprof",
	"serveUntilStopped: server.Serve":                                    "HTTP server",
	"closeNATSOnExit: closeClient":                                       "shutdown",
	"shutdown: server.Shutdown":                                          "shutdown",
	"closePool: pool.Close":                                              "shutdown",
	"healthzHandler: fileStore.Healthy":                                  "/healthz file store probe",
	"joinRegistry: processes.RunPrune":                                   "registry prune",
	"joinRegistry: announcer.Run":                                        "startup announcer",
	"connectMessageBus: presence.follow":                                 "NATS stream presence",
	"configureRuntime: receipts.Run":                                     "GitHub call receipts",
	"configureRuntime: commitStampListener().Run":                        "commit stamps",
	"configureRuntime: liveDelivery.SendCommits":                         "commit stamps",
	"prepareServices: signIn.Run":                                        "sign-in discovery",
	"startServiceTokens: serviceTokens.Run":                              "service token discovery",
	"startOutbox: outboxPublisher.Run":                                   "outbox publisher",
	"prepareServer: textversions.Run":                                    "keyword fill",
	"prepareServer: embedqueue.RunCounts":                                "search coverage counts",
	"startEmbeddingQueue: embedqueue.Run":                                "embedding queue",
	"startSearchIndexBuild: api.RunSearchIndexBuild":                     "search index build",
	"startStoreLoops: api.RunIndexRetirement":                            "index retirement",
	"startStoreLoops: schemanodes.Installer.Run":                         "schema installer",
	"startStoreLoops: api.RunEmbeddingProjectKeyFill":                    "embedding project-key fill",
	"startStoreLoops: api.RunMeaningVectorsFill":                         "meaning vectors fill",
	"startStoreLoops: api.RunMeaningVectorIndexBuild":                    "meaning vector index build",
	"startStoreLoops: api.RunSearchItemsWorker":                          "search items worker",
	"startStoreLoops: api.RunSearchItemsFill":                            "search items fill",
	"startStoreLoops: api.RunPriorityMembersFill":                        "priority members fill",
	"startStoreLoops: api.RunIssueResolvedFill":                          "issue_resolved fill",
	"startStoreLoops: api.RunPriorityMembersFieldsFill":                  "priority members fields fill",
	"startStoreLoops: api.RunPriorityMembersOrderFill":                   "priority members order fill",
	"startStoreLoops: mergewindow.RunJournalPrune":                       "merge window journal prune",
	"startStoreLoops: documentService.RunSettlementResumption":           "settlement resumption",
	"startStoreLoops: runRoomSync":                                       "room sync",
	"startStoreLoops: listenerHub.Run":                                   "listener hub",
	"startStoreLoops: documentService.RunSchemaAdmission":                "schema admission",
	"startStoreLoops: api.RunSearchTermStatsRefresh":                     "term statistics refresh",
	"startStoreLoops: documentService.RunTaskProgressReconciliation":     "task progress reconciliation",
	"startStoreLoops: documentService.RunReferenceExcerptReconciliation": "reference excerpt reconciliation",
	"startStoreLoops: documentService.RunCompactionSweep":                "compaction sweep",
	"startStoreLoops: texttreefill.Run":                                  "display tree fill",
	"startStoreLoops: hnswfreeze.Worker.Run":                             "HNSW freeze",
	"startStoreLoops: documentService.RunEditNotices":                    "edit notices",
	"startStoreLoops: documentService.RunBlockIndexReconciliation":       "block index reconciliation",
	"startStoreLoops: documentService.RunRefsFormsReconciliation":        "refs forms reconciliation",
	"startStoreLoops: decisionStep.Run":                                  "decision step",
	"startStoreLoops: api.RunIssueAskRepair":                             "issue ask repair",
	"startGitHubLoops: gitHubReadCopy.Run":                               "GitHub reads copy",
	"startGitHubLoops: sweeper.Run":                                      "webhook redelivery sweep",
	"startGitHubLoops: duty.RunLeased(reconciler.Pass)":                  "CI reconcile",
	"startGitHubLoops: duty.RunWoken(reconciler.Verify)":                 "CI verify",
	"startGitHubLoops: duty.RunWoken(mergeReads)":                        "merge-state reader",
	"startGitHubLoops: window.Run":                                       "merge window reconcile",
	"startGitHubLoops: bot.Run":                                          "merge bot",
	"startGitHubLoops: mergewindow.Run":                                  "merge window",
	"startGitHubLoops: mergecancel.Worker.Run":                           "merge-group cancel",
	"startGitHubLoops: architecture.Run":                                 "architecture import",
	"startGitHubLoops: runRateReading":                                   "GitHub rate reading",
	"startDelivery: reconcile.Run":                                       "delivery reconcile",
	"startDelivery: delivery.RunDeployFanOut":                            "deploy fan-out",
	"startDelivery: delivery.StartIntakes":                               "delivery intakes",
	"startDelivery: legion.StartIntake":                                  "Legion state intake",
	"startLateBackgroundLoops: background.RunGitHubSnippetEvictions":     "GitHub snippet evictions",
	"startLateBackgroundLoops: api.RunSuggestionOutcomeSweep":            "suggestion outcome sweep",
	"startLateBackgroundLoops: background.RunCheckStates":                "check states settler",
	"startLateBackgroundLoops: legionfacts.Run":                          "Legion facts",
	"startLateBackgroundLoops: api.RunMaintenanceSweep":                  "maintenance sweep",
	"startLateBackgroundLoops: refs.KeptCounts.Run":                      "kept backlink counts",
	"startLateBackgroundLoops: telemetry.Run":                            "ClickHouse migrations",
}

// backgroundDrains are the in-process drains of covered loops: work a serving process does
// itself, outside the loop's own job, on the loop's owed work. Each names the function of the
// server that drains, by package and receiver.name, and the loop whose class it takes.
var backgroundDrains = []struct {
	name, loop, pkg, function string
}{
	{name: "document compaction queue", loop: "compaction sweep", pkg: "internal/dispatch/docs", function: "compactionQueue.run"},
	{name: "settlement of a written document", loop: "settlement resumption", pkg: "internal/dispatch/docs", function: "Service.scheduleSettle"},
	{name: "the related check's term statistics rebuild", loop: "term statistics refresh", pkg: "internal/dispatch/api", function: "server.ensureSearchTermStats"},
}

// inventoryClasses is each loop's classes in background.go: one entry for each listing of it, its
// class (backgroundClass's name), and "" for a listing that gives none or a class with no reason
// where its class needs one. A re-mark loop with no raise, or a raise on another class, is no class.
func inventoryClasses() map[string][]string {
	classes := map[string][]string{}
	for _, def := range backgroundLoops {
		class := def.class.String()
		switch {
		case (def.class == classReMark) != (def.raise != nil):
			class = ""
		case def.class != classReMark && strings.TrimSpace(def.why) == "":
			class = ""
		}
		classes[def.name] = append(classes[def.name], class)
	}
	for _, out := range backgroundOutLoops {
		class := "out"
		if out.Reason == "" {
			class = ""
		}
		classes[out.Loop] = append(classes[out.Loop], class)
	}
	return classes
}

// TestEveryBackgroundLoopOfTheServerHasOneClass: every start of background work in the server's
// command names a loop of the inventory, every loop it names has exactly one class in background.go
// (covered by a raise, covered by the pre-window phase, or out of R20 with its reason), every loop
// the inventory classes is one the server starts, and each reason a loop is out cites a file of
// the module. Each in-process drain the inventory names is a function the server holds, and the
// loop it drains is covered.
func TestEveryBackgroundLoopOfTheServerHasOneClass(t *testing.T) {
	starts, err := backgroundStarts(serverCommand)
	if err != nil {
		t.Fatal(err)
	}
	if len(starts) < len(serverStartLoops)/2 {
		t.Fatalf("UNKNOWN: %s holds %d starts of background work by this reading, under half of the %d serverStartLoops names, so the reading missed them", serverCommand, len(starts), len(serverStartLoops))
	}
	classes := inventoryClasses()
	started := map[string][]string{}
	byKey := map[string][]string{}
	for _, s := range starts {
		byKey[s.key] = append(byKey[s.key], s.at)
		loop, ok := serverStartLoops[s.key]
		if !ok {
			t.Errorf("%s: %s starts background work that serverStartLoops names no loop of: name its loop there, and class the loop in background.go", s.at, s.key)
			continue
		}
		started[loop] = append(started[loop], s.at)
	}
	for key, at := range byKey {
		if len(at) > 1 {
			t.Errorf("%s starts at %v: one key for two starts, which the inventory cannot tell apart", key, at)
		}
	}
	for key, loop := range serverStartLoops {
		if byKey[key] == nil {
			t.Errorf("serverStartLoops names %s (%s), which no start of %s holds", key, loop, serverCommand)
		}
	}
	for _, loop := range slices.Sorted(maps.Keys(started)) {
		switch of := classes[loop]; {
		case len(of) == 0 || len(of) == 1 && of[0] == "":
			t.Errorf("%s, started at %v, has no class: give it a raise, the phase that raises it, or why it is out of R20 (background.go)", loop, started[loop])
		case len(of) > 1:
			t.Errorf("%s has %d classes in background.go, %q: a loop has exactly one", loop, len(of), of)
		}
	}
	for _, loop := range slices.Sorted(maps.Keys(classes)) {
		if started[loop] == nil {
			t.Errorf("background.go classes %s, which no start of %s starts", loop, serverCommand)
		}
	}
	reasons := map[string]string{}
	for _, def := range backgroundLoops {
		if def.class == classOut || def.class == classUngated {
			reasons[def.name] = def.why
		}
	}
	for _, out := range backgroundOutLoops {
		reasons[out.Loop] = out.Reason
	}
	for _, loop := range slices.Sorted(maps.Keys(reasons)) {
		cited := codeCited.FindAllString(reasons[loop], -1)
		if len(cited) == 0 {
			t.Errorf("%s is out of R20 with a reason that cites no code: %q", loop, reasons[loop])
		}
		for _, path := range cited {
			if _, err := os.Stat(filepath.Join("..", path)); err != nil {
				t.Errorf("%s is out of R20 with a reason that cites %s, which the module does not hold", loop, path)
			}
		}
	}
	for _, drain := range backgroundDrains {
		found, err := packageDeclares(filepath.Join("..", drain.pkg), drain.function)
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			t.Errorf("the in-process drain %q names %s.%s, which the server does not declare", drain.name, drain.pkg, drain.function)
		}
		if i := slices.IndexFunc(backgroundLoops, func(def backgroundLoopDef) bool { return def.name == drain.loop }); i < 0 || !backgroundLoops[i].class.covered() {
			of := classes[drain.loop]
			t.Errorf("the in-process drain %q drains %s, classed %q, which is no covered loop", drain.name, drain.loop, of)
		}
	}
}

// codeCited matches a Go file a reason cites, by its path under the module.
var codeCited = regexp.MustCompile(`(?:cmd|internal)/[a-z0-9_/]+\.go`)

// serverStart is one start of background work: its key (the function that starts it, then the
// call it starts, startKey) and where it is.
type serverStart struct {
	key, at string
}

// keepsRunning reports whether a start comment names a class of background work that runs on
// past its start (main.go's header): a woken loop, a timer that stays, a held duty or a
// per-process worker. A boot pass or fill marked on a statement that is no go statement ends before
// the process serves.
func keepsRunning(comment string) bool {
	for _, class := range []string{"Woken loop", "Timer that stays", "Held dut", "Per-process worker"} {
		if strings.HasPrefix(comment, class) {
			return true
		}
	}
	return false
}

// backgroundStarts reads every start of background work in dir's non-test Go, each file as go
// build compiles it for this platform: each go statement, each func literal handed to a method Go
// (sync.WaitGroup's), and each other statement whose start comment keepsRunning, unless it holds a
// go statement of its own.
func backgroundStarts(dir string) ([]serverStart, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	var starts []serverStart
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		if built, err := build.Default.MatchFile(dir, name); err != nil || !built {
			if err != nil {
				return nil, fmt.Errorf("read the build constraints of %s: %w", name, err)
			}
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		comments := map[int]string{}
		for _, group := range file.Comments {
			lines := strings.Split(strings.TrimSpace(group.Text()), "\n")
			comments[fset.Position(group.End()).Line] = lines[len(lines)-1]
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			add := func(call string, pos token.Pos) {
				p := fset.Position(pos)
				starts = append(starts, serverStart{key: fn.Name.Name + ": " + call, at: name + ":" + strconv.Itoa(p.Line)})
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.GoStmt:
					add(startKey(node.Call), node.Pos())
				case *ast.CallExpr:
					if selector, ok := node.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Go" && len(node.Args) == 1 {
						if literal, ok := node.Args[0].(*ast.FuncLit); ok {
							add(calleeOf(literal), node.Pos())
						}
					}
				case *ast.BlockStmt:
					for _, stmt := range node.List {
						if _, isGo := stmt.(*ast.GoStmt); isGo || holdsGo(stmt) {
							continue
						}
						if keepsRunning(comments[fset.Position(stmt.Pos()).Line-1]) {
							if call := firstCall(stmt); call != nil {
								add(startKey(call), stmt.Pos())
							}
						}
					}
				}
				return true
			})
		}
	}
	return starts, nil
}

// holdsGo reports whether node holds a go statement.
func holdsGo(node ast.Node) bool {
	found := false
	ast.Inspect(node, func(n ast.Node) bool {
		if _, ok := n.(*ast.GoStmt); ok {
			found = true
		}
		return !found
	})
	return found
}

// firstCall is the first call node holds, in source order.
func firstCall(node ast.Node) *ast.CallExpr {
	var call *ast.CallExpr
	ast.Inspect(node, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && call == nil {
			call = c
		}
		return call == nil
	})
	return call
}

// startKey names what call starts: its callee (calleeOf) and, for a runner of the duty package,
// which starts many loops, the pass it runs: a woken loop's Pass, or the loop value it is given
// where that is no literal, and a leased run's pass, its last argument.
func startKey(call *ast.CallExpr) string {
	callee := calleeOf(call.Fun)
	switch {
	case strings.HasPrefix(callee, "duty.RunWoken") && len(call.Args) > 1:
		return callee + "(" + wokenPass(call.Args[1]) + ")"
	case strings.HasPrefix(callee, "duty.RunLeased") && len(call.Args) > 0:
		return callee + "(" + calleeOf(call.Args[len(call.Args)-1]) + ")"
	}
	return callee
}

// wokenPass names the pass of loop, a duty.WokenLoop: its Pass field where loop is a literal, else
// the value loop names.
func wokenPass(loop ast.Expr) string {
	if literal, ok := loop.(*ast.CompositeLit); ok {
		for _, element := range literal.Elts {
			if field, ok := element.(*ast.KeyValueExpr); ok {
				if key, ok := field.Key.(*ast.Ident); ok && key.Name == "Pass" {
					return calleeOf(field.Value)
				}
			}
		}
	}
	return calleeOf(loop)
}

// calleeOf names what a start calls: a function or method by its selector, a value made by a
// composite literal by its type, a call's result by the call, and a func literal by the last call
// among its statements that is no deferred call and no builtin (startKey).
func calleeOf(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return calleeOf(e.X) + "." + e.Sel.Name
	case *ast.ParenExpr:
		return calleeOf(e.X)
	case *ast.UnaryExpr:
		return calleeOf(e.X)
	case *ast.StarExpr:
		return calleeOf(e.X)
	case *ast.IndexExpr:
		return calleeOf(e.X)
	case *ast.CompositeLit:
		return calleeOf(e.Type)
	case *ast.CallExpr:
		return calleeOf(e.Fun) + "()"
	case *ast.FuncLit:
		last := "func literal"
		for _, stmt := range e.Body.List {
			var call *ast.CallExpr
			switch s := stmt.(type) {
			case *ast.ExprStmt:
				call, _ = s.X.(*ast.CallExpr)
			case *ast.AssignStmt:
				if len(s.Rhs) == 1 {
					call, _ = s.Rhs[0].(*ast.CallExpr)
				}
			case *ast.IfStmt:
				if init, ok := s.Init.(*ast.AssignStmt); ok && len(init.Rhs) == 1 {
					call, _ = init.Rhs[0].(*ast.CallExpr)
				}
			}
			if call == nil {
				continue
			}
			if id, ok := call.Fun.(*ast.Ident); ok && (id.Name == "close" || id.Name == "panic") {
				continue
			}
			last = startKey(call)
		}
		return last
	}
	return fmt.Sprintf("%T", expr)
}

// packageDeclares reports whether the package in dir declares function, a func's name or a
// method's receiver type and name (receiver.name).
func packageDeclares(dir, function string) (bool, error) {
	receiver, name, isMethod := strings.Cut(function, ".")
	if !isMethod {
		name, receiver = receiver, ""
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, entry.Name()), nil, parser.SkipObjectResolution)
		if err != nil {
			return false, err
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != name {
				continue
			}
			if receiver == "" && fn.Recv == nil {
				return true, nil
			}
			if receiver != "" && fn.Recv != nil && len(fn.Recv.List) == 1 && calleeOf(fn.Recv.List[0].Type) == receiver {
				return true, nil
			}
		}
	}
	return false, nil
}
