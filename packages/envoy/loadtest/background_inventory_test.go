package main

import (
	"fmt"
	"go/ast"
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

	"github.com/sjawhar/envoy/internal/gosource"
)

const serverCommand = "../cmd/dispatch"

var serverStartLoops = map[string]string{
	"startPprof: server.Close":                                               "pprof",
	"startPprof: server.Serve":                                               "pprof",
	"startServing: server.Serve":                                             "HTTP server",
	"closeNATSOnExit: closeClient":                                           "shutdown",
	"connectMessageBus: closeNATSOnExit":                                     "shutdown",
	"shutdown: server.Shutdown":                                              "shutdown",
	"closePool: pool.Close":                                                  "shutdown",
	"endCIVerifyWatch: bus.Bounded":                                          "shutdown",
	"healthzHandler: fileStore.Healthy":                                      "/healthz file store probe",
	"serve: processes.RunPrune":                                              "registry prune",
	"startAnnouncer: state.announcer.Run":                                    "startup announcer",
	"connectMessageBus: presence.follow":                                     "NATS stream presence",
	"configureRuntime: receipts.Run":                                         "GitHub call receipts",
	"configureRuntime: commitStampListener().Run":                            "commit stamps",
	"configureRuntime: liveDelivery.SendCommits":                             "commit stamps",
	"startIssuers: state.signIn.Run":                                         "sign-in discovery",
	"startIssuers: state.serviceTokens.Run":                                  "service token discovery",
	"startOutbox: running.Run":                                               "outbox publisher",
	"startOutbox: roles.WatchControllerClaims":                               "outbox publisher",
	"prepareServer: textversions.Run":                                        "keyword fill",
	"prepareServer: embedqueue.RunCounts":                                    "search coverage counts",
	"prepareServer: state.shares.Run":                                        "database time shares",
	"startPush: push.NewSender().Run":                                        "push sender",
	"startEmbeddingQueue: embedqueue.Run":                                    "embedding queue",
	"startSearchIndexBuild: startup.buildSearchIndexesInBackground":          "search index build",
	"startSearchIndexBuildOnceReady: startup.buildSearchIndexesInBackground": "search index build",
	"startStoreLoops: api.RunIndexRetirement":                                "index retirement",
	"startStoreLoops: schemanodes.Installer.Run":                             "schema installer",
	"startStoreLoops: api.RunEmbeddingProjectKeyFill":                        "embedding project-key fill",
	"startStoreLoops: api.RunMeaningVectorsFill":                             "meaning vectors fill",
	"startMeaningVectorIndexBuild: api.RunMeaningVectorIndexBuild":           "meaning vector index build",
	"startStoreLoops: api.RunSearchItemsWorker":                              "search items worker",
	"startStoreLoops: api.RunFileTextExtractor":                              "file text extractor",
	"startStoreLoops: api.RunBM25CountsFill":                                 "search items fill",
	"startStoreLoops: api.RunPriorityMembersFill":                            "priority members fill",
	"startStoreLoops: api.RunIssueResolvedFill":                              "issue_resolved fill",
	"startStoreLoops: api.RunPriorityMembersFieldsFill":                      "priority members fields fill",
	"startStoreLoops: api.RunPriorityMembersOrderFill":                       "priority members order fill",
	"startStoreLoops: mergewindow.RunJournalPrune":                           "merge window journal prune",
	"startStoreLoops: documentService.RunSettlementResumption":               "settlement resumption",
	"startStoreLoops: runRoomSync":                                           "room sync",
	"prepareServer: state.listenerHub.Run":                                   "listener hub",
	"startStoreLoops: documentService.RunSchemaAdmission":                    "schema admission",
	"startStoreLoops: api.RunSearchTermStatsRefresh":                         "term statistics refresh",
	"startStoreLoops: documentService.RunTaskProgressReconciliation":         "task progress reconciliation",
	"startStoreLoops: documentService.RunReferenceExcerptReconciliation":     "reference excerpt reconciliation",
	"startStoreLoops: documentService.RunCompactionSweep":                    "compaction sweep",
	"startTextTreeFill: texttreefill.Run":                                    "display tree fill",
	"startStoreLoops: hnswfreeze.Worker.Run":                                 "HNSW freeze",
	"startStoreLoops: documentService.RunEditNotices":                        "edit notices",
	"startStoreLoops: documentService.RunBlockIndexReconciliation":           "block index reconciliation",
	"startStoreLoops: documentService.RunBlockIndexReconciliationOnWake":     "block index reconciliation",
	"startStoreLoops: documentService.RunRefsFormsReconciliation":            "refs forms reconciliation",
	"startStoreLoops: decisionStep.Run":                                      "decision step",
	"serve: decisionStep.Run":                                                "decision step",
	"startBootRepairs: job.run":                                              "issue ask repair",
	"startBootRepairs: runBootRepairs":                                       "boot repairs",
	"serve: database.MigrateDeferredIndexes":                                 "deferred index build",
	"openStepDatabase: openServerStore":                                      "database open",
	"openDatabase: startup.gate.poll":                                        "readiness gate",
	"startPrivateProjects: privateprojects.Writer.Run":                       "private projects bucket",
	"startGitHubLoops: gitHubReadCopy.Run":                                   "GitHub reads copy",
	"startGitHubLoops: sweeper.Run":                                          "webhook redelivery sweep",
	"startGitHubLoops: startup.runLegacyCIPolling":                           "CI serving mode watch",
	"runLegacyCIPolling: duty.RunLeased(r.Pass)":                             "CI reconcile",
	"runLegacyCIPolling: duty.RunWoken(r.Verify)":                            "CI verify",
	"startCIRecordRevisions: revisions.Run":                                  "CI record revisions",
	"startGitHubLoops: duty.RunWoken(mergeReads)":                            "merge-state reader",
	"startGitHubLoops: window.Run":                                           "merge window reconcile",
	"startGitHubLoops: bot.Run":                                              "merge bot",
	"startGitHubLoops: mergewindow.Run":                                      "merge window",
	"startGitHubLoops: mergecancel.Worker.Run":                               "merge-group cancel",
	"startGitHubLoops: architecture.Run":                                     "architecture import",
	"startGitHubLoops: runRateReading":                                       "GitHub rate reading",
	"startGitHubLoops: githubRatePass().RunEvery":                            "GitHub rate messages",
	"startDelivery: reconcile.Run":                                           "delivery reconcile",
	"startDelivery: delivery.RunDeployFanOut":                                "deploy fan-out",
	"startDelivery: delivery.StartIntakes":                                   "delivery intakes",
	"startDelivery: legion.StartIntake":                                      "Legion state intake",
	"startDelivery: delivery.StartDedicatedCIIntake":                         "CI intake",
	"startLateBackgroundLoops: background.RunGitHubSnippetEvictions":         "GitHub snippet evictions",
	"startLateBackgroundLoops: api.RunSuggestionOutcomeSweep":                "suggestion outcome sweep",
	"startLateBackgroundLoops: background.RunCheckStates":                    "check states settler",
	"startLateBackgroundLoops: legionfacts.Run":                              "Legion facts",
	"startLateBackgroundLoops: api.RunMaintenanceSweep":                      "maintenance sweep",
	"startLateBackgroundLoops: refs.KeptCounts.Run":                          "kept backlink counts",
	"startEventStoreMigrations: runEventStore":                               "ClickHouse event store",
	"joinRegistry: processes.Register":                                       "registry heartbeat",
	"prepareServer: routes.New":                                              "test hook listener",
	"newDocumentService: docs.New":                                           "compaction sweep",
	"gatedDocumentService: docs.New":                                         "compaction sweep",
	"connectMessageBus: bus.Connect":                                         "NATS connection upkeep",
	"connectMessageBus: bus.Dial":                                            "NATS connection upkeep",
	"connectMessageBus: agentstream.NewNATS":                                 "NATS connection upkeep",
	"connectMessageBus: dialOutbox":                                          "NATS connection upkeep",
	"dialOutbox: bus.DialReplyPath":                                          "NATS connection upkeep",
	"startDelivery: bus.Connect":                                             "NATS connection upkeep",
	"startPrivateProjects: envoybus.ConnectPrivateProjects":                  "NATS connection upkeep",
	"redeliverWebhooks: bus.Connect":                                         "NATS connection upkeep",
	"runCIBackfill: bus.Connect":                                             "NATS connection upkeep",
	"ciLaneControl: bus.Connect":                                             "NATS connection upkeep",
	"ciReconciler: cistore.OpenWriter":                                       "NATS connection upkeep",
	"webhookSweeper: redeliver.OpenState":                                    "NATS connection upkeep",
}

var serverLeaseLoops = map[string]string{
	"settlement resumption":                "settlement resumption",
	"search term statistics":               "term statistics refresh",
	"reference excerpts":                   "reference excerpt reconciliation",
	"document compaction":                  "compaction sweep",
	"edit notices":                         "edit notices",
	"HNSW freeze":                          "HNSW freeze",
	"block index":                          "block index reconciliation",
	"refs forms":                           "refs forms reconciliation",
	"issue ask repair":                     "issue ask repair",
	"webhook redelivery":                   "webhook redelivery sweep",
	"CI reconcile":                         "CI reconcile",
	"merge window reconcile":               "merge window reconcile",
	"merge window GitHub readiness repair": "merge window GitHub readiness repair",
	"merge window GitHub readiness sweep":  "merge window GitHub readiness sweep",
	"merge window":                         "merge window",
	"CI verify":                            "CI verify",
	"architecture import":                  "architecture import",
	"delivery reconcile":                   "delivery reconcile",
	"maintenance sweep":                    "maintenance sweep",
	"process registry prune":               "registry prune",
	"embeddings project key fill":          "embedding project-key fill",
	"meaning vectors fill":                 "meaning vectors fill",
	"search items fill":                    "search items fill",
	"text tree fill":                       "display tree fill",
	"check states":                         "check states settler",
	"boot repairs":                         "boot repairs",
	"Legion facts":                         "Legion facts",
}

func serverLeases(dir string) (map[string][]string, error) {
	fset := token.NewFileSet()
	files, err := gosource.ParseDir(fset, dir, gosource.BuildSelected)
	if err != nil {
		return nil, err
	}
	leases := map[string][]string{}
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || err != nil {
				return err == nil
			}
			if fn, named := call.Fun.(*ast.Ident); !named || fn.Name != "reserve" {
				return true
			}
			p := fset.Position(call.Pos())
			at := filepath.Base(p.Filename) + ":" + strconv.Itoa(p.Line)
			var lit *ast.BasicLit
			if len(call.Args) == 1 {
				lit, _ = call.Args[0].(*ast.BasicLit)
			}
			if lit == nil || lit.Kind != token.STRING {
				err = fmt.Errorf("%s: reserve takes a lease named by something other than one string literal", at)
				return false
			}
			var name string
			if name, err = strconv.Unquote(lit.Value); err != nil {
				return false
			}
			leases[name] = append(leases[name], at)
			return true
		})
	}
	return leases, err
}

var backgroundDrains = []struct {
	name, loop, pkg, function string
}{
	{name: "document compaction queue", loop: "compaction sweep", pkg: "internal/dispatch/docs", function: "compactionQueue.run"},
	{name: "settlement of a written document", loop: "settlement resumption", pkg: "internal/dispatch/docs", function: "Service.scheduleSettle"},
	{name: "the related check's term statistics rebuild", loop: "term statistics refresh", pkg: "internal/dispatch/api", function: "server.ensureSearchTermStats"},
}

func inventoryClasses() map[string][]string {
	classes := map[string][]string{}
	for _, def := range backgroundLoops {
		class := def.class.String()
		switch {
		case (def.class == classReMark) != def.raises():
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

func TestEveryBackgroundLoopOfTheServerHasOneClass(t *testing.T) {
	t.Parallel()
	starts, err := gosource.BackgroundStarts("..", envoyModule, serverCommand)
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
		byKey[s.Key] = append(byKey[s.Key], s.At)
		loop, ok := serverStartLoops[s.Key]
		if !ok {
			reaches := ""
			if s.Via != "" {
				reaches = ", reaching " + s.Via + ","
			}
			t.Errorf("%s: %s%s starts background work that serverStartLoops names no loop of: name its loop there, and class the loop in background_loops.go", s.At, s.Key, reaches)
			continue
		}
		started[loop] = append(started[loop], s.At)
	}
	for key, at := range byKey {
		if len(at) > 1 && serverStartLoops[key] != "NATS connection upkeep" {
			t.Errorf("%s starts at %v: one key for two starts, which the inventory cannot tell apart", key, at)
		}
	}
	for key, loop := range serverStartLoops {
		if byKey[key] == nil {
			t.Errorf("serverStartLoops names %s (%s), which no start of %s holds", key, loop, serverCommand)
		}
	}
	leases, err := serverLeases(serverCommand)
	if err != nil {
		t.Fatal(err)
	}
	if len(leases) < len(serverLeaseLoops)/2 {
		t.Fatalf("UNKNOWN: %s reserves %d leases by this reading, under half of the %d serverLeaseLoops names, so the reading missed them", serverCommand, len(leases), len(serverLeaseLoops))
	}
	for _, name := range slices.Sorted(maps.Keys(leases)) {
		loop, ok := serverLeaseLoops[name]
		if !ok {
			t.Errorf("%v: %s reserves the lease %q, which serverLeaseLoops names no loop of: name its loop there, and class the loop in background_loops.go", leases[name], serverCommand, name)
			continue
		}
		started[loop] = append(started[loop], leases[name]...)
	}
	for name, loop := range serverLeaseLoops {
		if leases[name] == nil {
			t.Errorf("serverLeaseLoops names the lease %q (%s), which %s does not reserve", name, loop, serverCommand)
		}
	}
	for _, loop := range slices.Sorted(maps.Keys(started)) {
		switch of := classes[loop]; {
		case len(of) == 0 || len(of) == 1 && of[0] == "":
			t.Errorf("%s, started or leased at %v, has no class: give it a raise, the phase that raises it, or why it is out of R20 (background_loops.go)", loop, started[loop])
		case len(of) > 1:
			t.Errorf("%s has %d classes in background_loops.go, %q: a loop has exactly one", loop, len(of), of)
		}
	}
	for _, loop := range slices.Sorted(maps.Keys(classes)) {
		if started[loop] == nil {
			t.Errorf("background_loops.go classes %s, which no start or lease of %s names", loop, serverCommand)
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
		if len(codeCited.FindAllString(reasons[loop], -1)) == 0 {
			t.Errorf("%s is out of R20 with a reason that cites no code: %q", loop, reasons[loop])
		}
	}
	for _, problem := range citationProblems(backgroundTexts(), "..") {
		t.Error(problem)
	}
	for _, drain := range backgroundDrains {
		found, err := gosource.Declares(filepath.Join("..", drain.pkg), drain.function)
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

func TestTheStartReadingFindsEachStartOfACommand(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for path, src := range map[string]string{
		"cmd/server/main.go": `package main

import (
	"sync"

	"github.com/sjawhar/envoy/internal/starter"
)

func main() {
	var wg sync.WaitGroup
	wg.Go(pump)
	wg.Go(func() { drain() })
	go serve()
	starter.Start()
	starter.Indirect()
	starter.Read()
}

func pump()  {}
func drain() {}
func serve() {}
`,
		"internal/starter/starter.go": `package starter

func Start() { go loop() }

func Indirect() { begin() }

func begin() { go loop() }

func Read() {
	done := make(chan struct{})
	go func() { close(done) }()
	<-done
}

func loop() {}
`,
	} {
		if err := os.MkdirAll(filepath.Join(root, filepath.Dir(path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, path), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	starts, err := gosource.BackgroundStarts(root, envoyModule, filepath.Join(root, "cmd", "server"))
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, s := range starts {
		keys = append(keys, s.Key)
	}
	slices.Sort(keys)
	want := []string{"main: drain", "main: pump", "main: serve", "main: starter.Indirect", "main: starter.Start"}
	if !slices.Equal(keys, want) {
		t.Errorf("the reading found the starts %q, want %q", keys, want)
	}
}

// The push sender is out of R20 because the copy owes it no delivery: it owes one only to a browser
// push_subscriptions holds, and the copy omits that table and the replay writes no subscription.
func TestThePushSenderOwesTheCopyNoDelivery(t *testing.T) {
	t.Parallel()
	if rule := copyRules["push_subscriptions"]; rule.Table != copyRuleOmit {
		t.Errorf("the copy's rule of push_subscriptions is %q, and the push sender is out of R20 because the copy holds no subscription", rule.Table)
	}
	for route := range mixBodyGens {
		if strings.Contains(route, "/push-subscriptions") {
			t.Errorf("the replay writes %s, and the push sender is out of R20 because the replay writes no subscription", route)
		}
	}
}

var codeCited = regexp.MustCompile(`((?:cmd|internal)/[a-z0-9_/]+\.go)(?:'s ([A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)?)|(:[0-9]))?`)

func backgroundTexts() map[string]string {
	texts := map[string]string{}
	for _, def := range backgroundLoops {
		texts[def.name+" why"] = def.why
		texts[def.name+" uncounted"] = def.uncounted
		texts[def.name+" unmeasured"] = def.unmeasuredWhy
		if def.lane != nil {
			texts[def.name+" lane"] = def.lane.why
		}
		if def.drain != nil {
			texts[def.name+" drain"] = def.drain.how
		}
	}
	for _, out := range backgroundOutLoops {
		texts[out.Loop+" out"] = out.Reason
	}
	return texts
}

func citationProblems(texts map[string]string, module string) []string {
	var problems []string
	declared := map[string]map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(texts)) {
		for _, m := range codeCited.FindAllStringSubmatch(texts[name], -1) {
			path, symbol := m[1], m[2]
			switch {
			case m[3] != "":
				problems = append(problems, name+" cites "+path+" by a line, which no test holds to the code: cite it as "+path+"'s <symbol>")
				continue
			case symbol == "":
				problems = append(problems, name+" cites "+path+" with no symbol: cite it as "+path+"'s <symbol>")
				continue
			}
			if declared[path] == nil {
				declared[path] = fileDeclarations(filepath.Join(module, path))
			}
			if !declared[path][symbol] {
				problems = append(problems, name+" cites "+path+"'s "+symbol+", which that file does not declare")
			}
		}
	}
	return problems
}

func fileDeclarations(path string) map[string]bool {
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		return map[string]bool{}
	}
	out := map[string]bool{}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			out[d.Name.Name] = true
			if d.Recv != nil && len(d.Recv.List) == 1 {
				recv := d.Recv.List[0].Type
				if star, ok := recv.(*ast.StarExpr); ok {
					recv = star.X
				}
				if index, ok := recv.(*ast.IndexExpr); ok {
					recv = index.X
				}
				if ident, ok := recv.(*ast.Ident); ok {
					out[ident.Name+"."+d.Name.Name] = true
				}
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					out[s.Name.Name] = true
				case *ast.ValueSpec:
					for _, n := range s.Names {
						out[n.Name] = true
					}
				}
			}
		}
	}
	return out
}

const envoyModule = "github.com/sjawhar/envoy"
