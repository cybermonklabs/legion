package graphstore

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"go/ast"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const writePathMapFile = "packages/envoy/internal/dispatch/graphstore/write-path-map.md"
const writePathMapIndex = "packages/envoy/internal/dispatch/graphstore/write-path-map-index.txt"

type mappedGraphWrite struct {
	kind, file, function, write string
	line                        int
}

func (w mappedGraphWrite) key() string { return w.file + "\t" + w.function + "\t" + w.write }
func (w mappedGraphWrite) String() string {
	return fmt.Sprintf("%s:%d %s: %s %s", w.file, w.line, w.function, w.kind, w.write)
}

// TestEveryGraphWriteHasAWritePathMapRow discovers writes before opening either
// inventory file. The index supplies evidence for a discovered write, never the
// set of files, writers, tables or queues that discovery visits.
func TestEveryGraphWriteHasAWritePathMapRow(t *testing.T) {
	t.Parallel()
	root := goWorkRoot(t)
	graph, err := readMapSources(root, true)
	if err != nil {
		t.Fatal(err)
	}
	writes, queues, failures := discoverMapWrites(root, graph)
	for _, failure := range failures {
		t.Error(failure)
	}
	if len(writes) == 0 {
		t.Fatal("source discovery found no graph writes")
	}
	for _, table := range slices.Sorted(maps.Keys(queues)) {
		t.Logf("graph-writing queue %s; work-selecting columns: %s", table, strings.Join(slices.Sorted(maps.Keys(queues[table])), ", "))
	}
	text, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(writePathMapFile)))
	if err != nil {
		t.Fatal(err)
	}
	index, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(writePathMapIndex)))
	if err != nil {
		t.Fatal(err)
	}
	lines, failures := validateWritePathMap(writes, text, index)
	t.Logf("discovered writes=%d; index lines=%d; map SHA256=%x", len(writes), lines, sha256.Sum256(text))
	for _, failure := range failures {
		t.Error(failure)
	}
}

// TestWritePathMapDiagnostic measures the analysis of the repository without
// comparing its inventory with the map: it runs only when
// WRITE_PATH_MAP_DIAGNOSTIC names the JSON report to write, and it ends once
// the source layer has found the writes and queues. At the end of each phase it
// collects garbage and reads the heap while the phase's structures are still
// reachable, so a heap profile the run takes sees them too.
func TestWritePathMapDiagnostic(t *testing.T) {
	// Not parallel: it reads the process's heap after each phase, which other tests would add to.
	report := os.Getenv("WRITE_PATH_MAP_DIAGNOSTIC")
	if report == "" {
		t.Skip("WRITE_PATH_MAP_DIAGNOSTIC names no report file")
	}
	type phaseRecord struct {
		Name      string  `json:"name"`
		Seconds   float64 `json:"seconds"`
		HeapAlloc uint64  `json:"heap_alloc_bytes"`
		HeapInuse uint64  `json:"heap_inuse_bytes"`
		Sys       uint64  `json:"sys_bytes"`
	}
	var phases []phaseRecord
	last := time.Now()
	measure := func(name string, keep ...any) {
		elapsed := time.Since(last)
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		phases = append(phases, phaseRecord{name, elapsed.Seconds(), stats.HeapAlloc, stats.HeapInuse, stats.Sys})
		t.Logf("phase %s: %.1fs, heap in use %d bytes", name, elapsed.Seconds(), stats.HeapInuse)
		runtime.KeepAlive(keep)
		last = time.Now()
	}
	root := goWorkRoot(t)
	graph, err := readMapSourcesInPhases(root, true, measure)
	if err != nil {
		t.Fatal(err)
	}
	writes, queues, failures := discoverMapWrites(root, graph)
	measure("discovery", graph, writes, queues)
	environments := graph.environments
	largest, largestRoot := 0, ""
	for name, count := range environments.perRoot {
		if count > largest || count == largest && name < largestRoot {
			largest, largestRoot = count, name
		}
	}
	gcPercent := debug.SetGCPercent(100)
	debug.SetGCPercent(gcPercent)
	counts := graph.typed.counts
	var shown []string
	for _, failure := range failures {
		if len(shown) == 200 {
			break
		}
		shown = append(shown, failure.Error())
	}
	body, err := json.MarshalIndent(map[string]any{
		"gogc_env": os.Getenv("GOGC"), "gc_percent": gcPercent, "memory_limit_bytes": debug.SetMemoryLimit(-1),
		"gomaxprocs": runtime.GOMAXPROCS(0), "phases": phases,
		"summaries": map[string]int{
			"functions": counts.summaries, "instructions": counts.instructions, "program_points": counts.programPoints,
			"facts": counts.facts, "fact_sets": counts.sets, "populated": counts.populated, "updates": counts.updates,
			"passes": counts.passes, "stores": counts.storesHeld, "call_records": counts.callsHeld,
			"residual_effects": counts.residuals, "unknown_failures": counts.unknowns, "roots": counts.roots,
			"projected_invocations": counts.invocations,
			"prune_dropped":         counts.pruneDropped, "prune_kept": counts.pruneKept, "taint_sweeps": counts.sweeps,
		},
		"source_environments": map[string]any{
			"bind_target": environments.bindTarget, "callback_graph": environments.callbackGraph,
			"source_contexts": environments.sourceContexts, "queue_visits": environments.queueVisits,
			"largest_root": largestRoot, "largest_root_count": largest,
		},
		"discovered_writes": len(writes), "queues": len(queues), "failures": len(failures), "failures_shown": shown,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(report, append(body, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func discoverMapWrites(root string, graph *mapSourceGraph) ([]mappedGraphWrite, map[string]map[string]bool, []error) {
	schema, err := mapReadSchema(root)
	if err != nil {
		return nil, nil, []error{err}
	}
	graph.primaryKeys, graph.workFunctions = schema.keys, schema.functions
	candidates, failures := graph.candidates()
	queues, queueFailures := graph.graphQueues(candidates)
	failures = append(failures, queueFailures...)
	migrations, err := mapMigrationWrites(root, queues)
	if err != nil {
		failures = append(failures, err)
	}
	candidates = append(candidates, migrations...)
	connected := graph.sourceDatabasePackages()
	copyOperations := map[*ast.CallExpr]mapCopyTarget{}
	attributedCopies := map[*ast.CallExpr]bool{}
	for _, file := range graph.files {
		ast.Inspect(file.syntax, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			if writer, yes := graph.writer(file, call); yes {
				candidates = append(candidates, mapWriteCandidate{
					kind: "call", file: mapSourcePath(file.path), function: graph.inside(file, call),
					verb: writer, position: call.Pos(), line: graph.positions.Position(call.Pos()).Line,
				})
			}
			// Attribute the operation where its table value is supplied. A
			// getter is a source value too; its literal need not be in this
			// function. Unbound forwarding declarations wait for their callers.
			seenTables := map[string]bool{}
			for _, target := range graph.copyTables(file, call, nil, map[ast.Node]bool{}) {
				copyOperations[target.operation] = target
				if target.forwarded || target.origin.file != file ||
					graph.owners[target.origin.expr] != graph.owners[call] {
					continue
				}
				attributedCopies[target.operation] = true
				relevant := connected[file.pkg] || strings.HasPrefix(file.path, dispatchSourcePrefix)
				if target.table == "" {
					if relevant {
						failures = append(failures, fmt.Errorf("%s:%d %s: unresolved graph/queue COPY table from %s",
							mapSourcePath(file.path), graph.positions.Position(call.Pos()).Line,
							graph.inside(file, call), unseenName(target.origin.expr)))
					}
					continue
				}
				if seenTables[target.table] {
					continue
				}
				seenTables[target.table] = true
				write := mapWriteCandidate{
					kind: "copy", file: mapSourcePath(file.path), function: graph.inside(file, call),
					verb: "copy into", table: target.table, position: call.Pos(),
					line: graph.positions.Position(call.Pos()).Line, sameDatabase: relevant,
				}
				if write.selected(queues) {
					candidates = append(candidates, write)
				}
			}
			return true
		})
	}
	for operation, target := range copyOperations {
		if !attributedCopies[operation] &&
			(connected[target.file.pkg] || strings.HasPrefix(target.file.path, dispatchSourcePrefix)) {
			failures = append(failures, fmt.Errorf("%s:%d %s: unresolved graph/queue COPY table; no caller resolves the forwarded value",
				mapSourcePath(target.file.path), graph.positions.Position(operation.Pos()).Line,
				graph.inside(target.file, operation)))
		}
	}
	slices.SortStableFunc(candidates, func(a, b mapWriteCandidate) int {
		if a.file != b.file {
			return strings.Compare(a.file, b.file)
		}
		if a.function != b.function {
			return strings.Compare(a.function, b.function)
		}
		if a.position != b.position {
			if a.position < b.position {
				return -1
			}
			return 1
		}
		return a.offset - b.offset
	})
	counts := map[string]int{}
	var writes []mappedGraphWrite
	for _, candidate := range candidates {
		write := candidate.verb
		if candidate.kind != "call" && candidate.kind != "migration" {
			write += " " + candidate.table
		}
		if candidate.kind != "migration" {
			key := candidate.file + "\t" + candidate.function + "\t" + write
			counts[key]++
			write += "#" + strconv.Itoa(counts[key])
		}
		if candidate.kind != "call" && candidate.kind != "migration" && !candidate.selected(queues) {
			continue
		}
		writes = append(writes, mappedGraphWrite{candidate.kind, candidate.file, candidate.function, write, candidate.line})
	}
	slices.SortFunc(writes, func(a, b mappedGraphWrite) int { return strings.Compare(a.key(), b.key()) })
	failures = append(failures, graph.typed.failures...)
	return writes, queues, failures
}

var mapRowStart = regexp.MustCompile(`^\|\s*(W[0-9]+)\s*\|`)
var mapRowID = regexp.MustCompile(`^W[1-9][0-9]*$`)
var mapOccurrence = regexp.MustCompile(`^.+#[1-9][0-9]*$`)
var mapNonWriter = regexp.MustCompile(`(?i)^\s*(?:none\b|no (?:database |graph )?writes?\b|(?:this (?:path|row) )?writes? nothing\b|does not write\b)|\bexplicit non[- ]writer\b`)

func validateWritePathMap(writes []mappedGraphWrite, text, index []byte) (int, []error) {
	var failures []error
	if !utf8.Valid(text) || !utf8.Valid(index) {
		return 0, []error{fmt.Errorf("write-path map and index must be UTF-8")}
	}
	rows := map[string]string{}
	for line, row := range strings.Split(string(text), "\n") {
		if match := mapRowStart.FindStringSubmatch(row); match != nil {
			if _, duplicate := rows[match[1]]; duplicate {
				failures = append(failures, fmt.Errorf("%s:%d: duplicate row %s", writePathMapFile, line+1, match[1]))
			}
			rows[match[1]] = row
		}
	}
	found := map[string]mappedGraphWrite{}
	for _, write := range writes {
		if prior, duplicate := found[write.key()]; duplicate {
			failures = append(failures, fmt.Errorf("source discovery names two writes %s and %s with the same identity", prior, write))
		}
		found[write.key()] = write
	}
	listed := map[string]int{}
	previous := ""
	count := 0
	for offset, line := range strings.Split(string(index), "\n") {
		number := offset + 1
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		count++
		at := fmt.Sprintf("%s:%d", writePathMapIndex, number)
		fields := strings.Split(line, "\t")
		if len(fields) != 6 {
			failures = append(failures, fmt.Errorf("%s: want six tab-separated fields, got %d", at, len(fields)))
			continue
		}
		kind, file, function, write, row, quote := fields[0], fields[1], fields[2], fields[3], fields[4], fields[5]
		key := file + "\t" + function + "\t" + write
		if previous != "" && previous >= key {
			failures = append(failures, fmt.Errorf("%s: index is not strictly ordered by file, function, write: %q after %q", at, key, previous))
		}
		previous = key
		if prior := listed[key]; prior != 0 {
			failures = append(failures, fmt.Errorf("%s: duplicate write also named on line %d", at, prior))
		}
		listed[key] = number
		if file == "" || filepath.ToSlash(filepath.Clean(file)) != file || strings.HasPrefix(file, "/") || strings.HasPrefix(file, "../") || function == "" {
			failures = append(failures, fmt.Errorf("%s: invalid source path or function", at))
		}
		switch kind {
		case "call", "sql", "copy", "trigger":
			if !mapOccurrence.MatchString(write) || function == "-" {
				failures = append(failures, fmt.Errorf("%s: %s needs a function and a write occurrence numbered from 1", at, kind))
			}
		case "migration":
			if function != "-" || write != "-" {
				failures = append(failures, fmt.Errorf("%s: migration function and write must both be -", at))
			}
		default:
			failures = append(failures, fmt.Errorf("%s: unknown write kind %q", at, kind))
		}
		if actual, ok := found[key]; !ok {
			failures = append(failures, fmt.Errorf("%s: stale index line: no source write holds %s %s %s %s", at, kind, file, function, write))
		} else if actual.kind != kind {
			failures = append(failures, fmt.Errorf("%s: kind %s disagrees with source write %s", at, kind, actual))
		}
		words, exists := rows[row]
		if !mapRowID.MatchString(row) || !exists {
			failures = append(failures, fmt.Errorf("%s: row %q is not a writing row of %s", at, row, writePathMapFile))
			continue
		}
		cells := strings.SplitN(words, "|", 4)
		if len(cells) == 4 && mapNonWriter.MatchString(cells[3]) {
			failures = append(failures, fmt.Errorf("%s: row %s says its path writes nothing", at, row))
		}
		if quote == "" || !strings.Contains(words, quote) {
			failures = append(failures, fmt.Errorf("%s: quote does not occur byte-for-byte in row %s", at, row))
		}
		fileNamed := regexp.MustCompile(`(?:^|[^A-Za-z0-9_./-])` + regexp.QuoteMeta(file) + `(?:$|[^A-Za-z0-9_./-])`).MatchString(quote)
		functionNamed := kind == "migration"
		if !functionNamed {
			// Methods may be cited by the method alone, and functions by a
			// package-qualified spelling, as the map's six-field contract allows.
			name := function
			if dot := strings.LastIndex(name, "."); dot >= 0 {
				name = name[dot+1:]
			}
			functionNamed = regexp.MustCompile(`(?:^|[^A-Za-z0-9_])` + regexp.QuoteMeta(name) + `(?:$|[^A-Za-z0-9_])`).MatchString(quote)
		}
		if !fileNamed || !functionNamed {
			failures = append(failures, fmt.Errorf("%s: quote must name its writer's file %s and function/migration %s", at, file, function))
		}
	}
	for _, write := range writes {
		if listed[write.key()] == 0 {
			failures = append(failures, fmt.Errorf("unmapped graph write %s; add its row to %s and its six-field line to %s", write, writePathMapFile, writePathMapIndex))
		}
	}
	return count, failures
}
