package main

import (
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/gosource"
)

const serverCommand = "../cmd/dispatch"

// loopsOfManyStarts are the loops of which one function starts several of a kind: a connection's
// keepers, and the two queues of log lines.
var loopsOfManyStarts = []string{"NATS connection upkeep", "log lines"}

// serverStartLoops names the loop of each start of background work in the server's package that is
// no job of its job table.
var serverStartLoops = map[string]string{
	"startLines: eventline.Start":                             "event lines",
	"startAccessLines: accesslog.NewLines":                    "access lines",
	"startLogLines: accesslog.NewLines":                       "log lines",
	"startRepackCluster: server.Wait":                         "repack check",
	"startPprof: server.Close":                                "pprof",
	"startPprof: server.Serve":                                "pprof",
	"startServing: server.Serve":                              "HTTP server",
	"serveMetricsUntilExit: server.Serve":                     "HTTP server",
	"closeNATSOnExit: client.close":                           "shutdown",
	"shutdown: plan.server.Shutdown":                          "shutdown",
	"closePool: pool.Close":                                   "shutdown",
	"probe: s.bounds.endOnce":                                 "shutdown",
	"deregisterBeside: sendLast":                              "shutdown",
	"openAgentStream: conn.Close":                             "shutdown",
	"openAgentStream: native.Close":                           "shutdown",
	"agentViews: first.Close":                                 "shutdown",
	"agentViews: native.Close":                                "shutdown",
	"closeTogether: end":                                      "shutdown",
	"endCIVerifyWatch: bus.Bounded":                           "shutdown",
	"startJoins: joins.run":                                   "shutdown",
	"healthzHandler: fileStore.Healthy":                       "/healthz file store probe",
	"startBootRepairs: job.run":                               "issue ask repair",
	"startBootRepairs: runBootRepairs":                        "boot repairs",
	"openStepDatabase: openServerStore":                       "database open",
	"openDatabase: startup.gate.poll":                         "readiness gate",
	"startGitHubLoops: startup.runCIPolling":                  "CI serving mode watch",
	"startCIRecordRevisions: revisions.Run":                   "CI record revisions",
	"runCIPolling: duty.RunLeasedFenced(r.Pass)":              "CI reconcile",
	"runCIPolling: duty.RunWoken(r.Verify)":                   "CI verify",
	"startDelivery: delivery.StartIntakes":                    "delivery intakes",
	"startDelivery: legion.StartIntake":                       "Legion state intake",
	"startDelivery: delivery.StartDedicatedCIIntake":          "CI intake",
	"joinRegistry: processes.Register":                        "registry heartbeat",
	"newDocumentService: docs.New":                            "compaction sweep",
	"connectNATS: bus.Connect":                                "NATS connection upkeep",
	"dialAgentStream: bus.Dial":                               "NATS connection upkeep",
	"openAgentStream: agentstream.NewNATS":                    "NATS connection upkeep",
	"openAgentStream: agentstream.NewPair":                    "NATS connection upkeep",
	"connectRoleService: envoybus.ConnectRoleService":         "NATS connection upkeep",
	"dispatchViews: bus.Dial":                                 "NATS connection upkeep",
	"dispatchViews: bus.WithProcessCredential":                "NATS connection upkeep",
	"agentViews: acpview.OnEachSet":                           "agent views",
	"keepProjects: migrate":                                   "ClickHouse event store",
	"keepProjects: duty.MergeWakes":                           "ClickHouse event store",
	"readAndPublish: r.readHeads":                             "CI backfill reads",
	"connectPrivateProjects: envoybus.ConnectPrivateProjects": "NATS connection upkeep",
	"connectRooms: envoybus.ConnectRooms":                     "NATS connection upkeep",
	"redeliverWebhooks: bus.Connect":                          "NATS connection upkeep",
	"untilClosed: cancel":                                     "NATS connection upkeep",
	"runCIBackfill: bus.Connect":                              "NATS connection upkeep",
	"ciLaneControl: bus.Connect":                              "NATS connection upkeep",
	"ciReconciler: cistore.OpenWriter":                        "NATS connection upkeep",
	"webhookSweeper: redeliver.OpenState":                     "NATS connection upkeep",
	"startOutboxDial: dialOutbox":                             "NATS connection upkeep",
	"dialOutbox: bus.DialReplyPath":                           "NATS connection upkeep",
	"serverBus: bus.WithProcessCredential":                    "NATS connection upkeep",
	"subcommandBusCredential: bus.WithProcessCredential":      "NATS connection upkeep",
	"startOutbox: roleresolution.WatchControllerClaims":       "NATS connection upkeep",
	"mergeStateHolder: duty.TryHold":                          "merge-state reader",
	"mergeStateLoop: mergestate.WatchWrites":                  "merge-state reader",
	"Run: m.watch":                                            "merge-state reader",
}

// serverJobStarters are the methods of the server's job runner, each of which runs its last argument
// as a job of the table jobs.
var serverJobStarters = []string{"startJob", "startTrackedJob"}

// serverJobLoops names the loop of a job that the server's table jobs calls by another name.
var serverJobLoops = map[string]string{
	"caller shares":          "database time shares",
	"GitHub rate publisher":  "GitHub rate messages",
	"private projects":       "private projects bucket",
	"embedder keep-warm":     "embedding keep-warm",
	"merge-state reads":      "merge-state reader",
	"event store migrations": "ClickHouse event store",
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
	"object nodes":                         "object nodes",
	"delivery reconcile":                   "delivery reconcile",
	"maintenance sweep":                    "maintenance sweep",
	"process registry prune":               "registry prune",
	"meaning vectors fill":                 "meaning vectors fill",
	"text tree fill":                       "display tree fill",
	"check states":                         "check states settler",
	"boot repairs":                         "boot repairs",
	"anchor artifact spelling fill":        "anchor artifact spelling fill",
	"key fill":                             "key fill",
	"search counts":                        "search counts",
	"search coverage report":               "search coverage report",
	"delivery resume":                      "delivery resume",
}

// serverJobs reads the server's table jobs: where each job stands, by its name, and where each lease
// caller that a row lists stands. A row that takes its lease callers from a function lists none here.
func serverJobs(dir string) (named map[string]string, leases map[string][]string, err error) {
	fset := token.NewFileSet()
	files, err := gosource.ParseDir(fset, dir, gosource.BuildSelected)
	if err != nil {
		return nil, nil, err
	}
	named, leases = map[string]string{}, map[string][]string{}
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			spec, ok := node.(*ast.ValueSpec)
			if !ok || err != nil || len(spec.Names) != 1 || spec.Names[0].Name != "jobs" || len(spec.Values) != 1 {
				return err == nil
			}
			table, ok := spec.Values[0].(*ast.CompositeLit)
			if !ok {
				return true
			}
			for _, element := range table.Elts {
				p := fset.Position(element.Pos())
				at := filepath.Base(p.Filename) + ":" + strconv.Itoa(p.Line)
				entry, keyed := element.(*ast.KeyValueExpr)
				var job *ast.CompositeLit
				if keyed {
					job, _ = entry.Value.(*ast.CompositeLit)
				}
				if job == nil || len(job.Elts) != 4 {
					err = fmt.Errorf("%s: a row of jobs is not a job with its name, roles, lease callers and duties", at)
					return false
				}
				var name string
				if name, err = literalString(job.Elts[0]); err != nil {
					err = fmt.Errorf("%s: the name of a job: %w", at, err)
					return false
				}
				if was, twice := named[name]; twice {
					err = fmt.Errorf("%s: the job %q stands at %s too", at, name, was)
					return false
				}
				named[name] = at
				callers, listed := job.Elts[2].(*ast.CompositeLit)
				if !listed {
					continue
				}
				for _, caller := range callers.Elts {
					if name, err = literalString(caller); err != nil {
						err = fmt.Errorf("%s: a lease caller of a job: %w", at, err)
						return false
					}
					leases[name] = append(leases[name], at)
				}
			}
			return true
		})
	}
	return named, leases, err
}

func literalString(expr ast.Expr) (string, error) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", fmt.Errorf("%T is no string literal", expr)
	}
	return strconv.Unquote(lit.Value)
}

const graphCopyLoop = "graph copy"

const graphCopyMigration = "migrations/20270101054000_table_copies.up.sql"

func graphCopyIsOfThisTree(t *testing.T) bool {
	t.Helper()
	_, err := fs.Stat(store.Migrations(), graphCopyMigration)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

var backgroundDrains = []struct {
	name, loop, pkg, function string
}{
	{name: "document compaction queue", loop: "compaction sweep", pkg: "internal/dispatch/docs", function: "compactionQueue.run"},
	{name: "settlement of a written document", loop: "settlement resumption", pkg: "internal/dispatch/docs", function: "Service.scheduleSettle"},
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
	starts, err := gosource.BackgroundStarts("..", envoyModule, serverCommand, serverJobStarters...)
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
		if len(at) > 1 && !slices.Contains(loopsOfManyStarts, serverStartLoops[key]) {
			t.Errorf("%s starts at %v: one key for two starts, which the inventory cannot tell apart", key, at)
		}
	}
	for key, loop := range serverStartLoops {
		if byKey[key] == nil {
			t.Errorf("serverStartLoops names %s (%s), which no start of %s holds", key, loop, serverCommand)
		}
	}
	jobs, leases, err := serverJobs(serverCommand)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) < 50 {
		t.Fatalf("UNKNOWN: %s holds %d jobs by this reading, so the reading missed its table jobs", serverCommand, len(jobs))
	}
	for name, at := range jobs {
		loop := cmp.Or(serverJobLoops[name], name)
		started[loop] = append(started[loop], at)
	}
	for name, loop := range serverJobLoops {
		if jobs[name] == "" {
			t.Errorf("serverJobLoops names the job %q (%s), which the table jobs of %s does not hold", name, loop, serverCommand)
		}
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
	texts := backgroundTexts()
	if !graphCopyIsOfThisTree(t) {
		t.Logf("this tree is older than the loop %s: it holds no %s", graphCopyLoop, graphCopyMigration)
		if started[graphCopyLoop] != nil {
			t.Errorf("%s is started or leased at %v in a tree with no %s: correct the migration that brought the loop", graphCopyLoop, started[graphCopyLoop], graphCopyMigration)
		}
		delete(classes, graphCopyLoop)
		delete(texts, graphCopyLoop+" out")
	}
	for _, loop := range slices.Sorted(maps.Keys(classes)) {
		if started[loop] == nil {
			t.Errorf("background_loops.go classes %s, which no start or lease of %s names", loop, serverCommand)
		}
	}
	reasons := map[string]string{}
	for _, def := range backgroundLoops {
		if def.class == classOut || def.class == classUngated || def.class == classRecorded {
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
	for _, problem := range citationProblems(texts, "..") {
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
	starter.Mount(starter.Start)
	starter.Mount(starter.Read)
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

func Mount(serve func()) { serve() }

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
	want := []string{"main: drain", "main: pump", "main: serve", "main: starter.Indirect", "main: starter.Mount", "main: starter.Start"}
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
