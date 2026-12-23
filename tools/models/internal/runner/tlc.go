package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

// The exhaustive stage transpiles each entry once and then runs TLC for each check on that one
// TLA+ file, with a config of its own. Quint's own TLC backend works this way for its observation
// rounds: one transpile, one config per run (quint/src/verify.ts:123-131 at v0.35.0). The transpile
// is `quint compile --target=tlaplus`, which calls the same Apalache command with the same argument
// as `quint verify --backend=tlc`, so it writes the same TLA+ bytes (quint/src/verify.ts:63-78,
// quint/src/cliCommands.ts:901-922). `--invariant true` leaves quint's `q_inv` out of the module
// (quint/src/cliHelpers.ts:143), which lets each run's wrapper module define the operator its
// config names, as quint would have transpiled it.
const (
	tlcStackSize = "-Xss515m"
	// TLC asks for Java's throughput collector at startup; the default collector left a ci search
	// unfinished at its time limit.
	tlcCollector  = "-XX:+UseParallelGC"
	tlaProperties = "INIT q_init\nNEXT q_step\n"
	// serverHost is the address a transpile dials the run's Apalache server at: an IP literal,
	// which quint's gRPC client connects to without a DNS lookup, where `localhost` sent TXT
	// queries for it through each search domain of the resolver.
	serverHost = "127.0.0.1"
	// statisticsOptInDomain is the name TLC's execution-statistics collector (in TLC and in the
	// Apalache server, which holds it) resolves to learn whether the site opted in
	// (util/ExecutionStatisticsCollector's getOptInDNSRecord, by default
	// tlaplus-execution-stats-collection01 through each search domain of the resolver). `[` is a
	// malformed IPv6 literal, which java.net.InetAddress refuses without a lookup, so the answer is
	// "not opted in", as with no record, and the check reads no network.
	statisticsOptInDomain = "-Dutil.ExecutionStatisticsCollector.domain=["
)

type tlaKey struct{ dir, file, module string }

// tlaCache holds one transpiled module for each entry an exhaustive stage checks.
type tlaCache struct {
	mu      sync.Mutex
	modules map[tlaKey]*tlaModule
}

// A session made outside a model run (as some tests make one) gets its cache on first use.
var tlaCacheInit sync.Mutex

func (s *session) transpiles() *tlaCache {
	tlaCacheInit.Lock()
	defer tlaCacheInit.Unlock()
	if s.tla == nil {
		s.tla = &tlaCache{}
	}
	return s.tla
}

type tlaModule struct {
	mu   sync.Mutex
	done bool
	dir  string
	err  error

	runsMu sync.Mutex
	runs   int
}

// tlcCheck is the one operator a TLC run checks: the name its config gives TLC, and its body.
type tlcCheck struct {
	op, expr string
	temporal bool
}

// check is one search run, as each stage states it.
type check struct {
	flags []string
	tlc   tlcCheck
}

func tlcCheckFor(p manifest.Property) tlcCheck {
	switch searchKind(p) {
	case "witness":
		return tlcCheck{op: "q_noObservation0", expr: "~" + p.Name}
	case "temporal":
		return tlcCheck{op: "q_temporalProps", expr: p.Name, temporal: true}
	}
	return tlcCheck{op: "q_inv", expr: p.Name}
}

// holdCheck is the combined run of every non-temporal hold, as quint's `--invariants` builds it.
func holdCheck(props []manifest.Property) tlcCheck {
	names := make([]string, 0, len(props))
	for _, p := range props {
		names = append(names, p.Name)
	}
	return tlcCheck{op: "q_inv", expr: strings.Join(names, " /\\ ")}
}

func (q *search) jar() string {
	return filepath.Join(q.env["QUINT_HOME"], "apalache-dist-"+q.apalache, "apalache", "lib", "apalache.jar")
}

// transpiled returns the directory holding the TLA+ of one entry, transpiling it on first use
// within limit, the entry's own bound, so the check that reaches it first decides nothing for the
// others. The entry is keyed by its tree, so a fault's patched tree is transpiled on its own. The
// output of the transpile goes to the one check that ran it, whose time includes it; its result,
// including a transpile that reached the bound, is the result of every check of the entry.
func (s *session) transpiled(ctx context.Context, q *search, dir, file, module string, limit time.Duration) (*tlaModule, checker.Output, error) {
	key, cache := tlaKey{dir, file, module}, s.transpiles()
	cache.mu.Lock()
	m, ok := cache.modules[key]
	if !ok {
		m = &tlaModule{}
		if cache.modules == nil {
			cache.modules = make(map[tlaKey]*tlaModule)
		}
		cache.modules[key] = m
	}
	cache.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.done {
		return m, checker.Output{}, m.err
	}
	target, ran, err := q.transpile(ctx, dir, file, module, limit)
	if ran.TimedOut() {
		// The entry's bound, not this check's: name the field that raises it.
		err = fmt.Errorf("%s; raise depths.%s.exhaustive.timeouts.transpile", err, s.options.Depth)
	}
	m.done, m.dir, m.err = true, target, err
	return m, ran, err
}

// removeTree removes a scratch tree and the TLA+ transpiled from it. Every check on the tree has
// ended by then, and a later tree that reuses the path must transpile its own text. A stage that
// ran no check has no tree, and removes nothing.
func (s *session) removeTree(tree string) {
	if tree == "" {
		return
	}
	cache := s.transpiles()
	cache.mu.Lock()
	for key, m := range cache.modules {
		if key.dir == tree || strings.HasPrefix(key.dir, tree+string(filepath.Separator)) {
			delete(cache.modules, key)
			if m.dir != "" {
				os.RemoveAll(m.dir)
			}
		}
	}
	cache.mu.Unlock()
	os.RemoveAll(tree)
}

// transpile runs `quint compile --target=tlaplus` against the run's one Apalache server, which it
// starts first where none runs, on the port the server's own process listens on. The transpile
// holds one slot of the --jobs pool throughout, and its one deadline, limit from when it holds that
// slot, covers all that follows: the wait for the server's lock, the server's start and its looks
// at the server's own sockets and connections, the command, which ends at the deadline, and after
// a failed command the wait for the lock and the looks that tell whether the server still serves.
// So a transpile takes at most one `transpile` bound, also the first of a run and the first after a
// restart, as the deep budget and the Job deadline count it; a deadline passed gives that bound and
// its field. The wait for the slot is outside the bound: it is time other checks spend inside their
// own bounds, so counting it would make a verdict depend on the machine's load without making the
// budget any tighter. While a checker waits for slots another holds them, and every holder is
// bounded, so the sum of the bounds still bounds the run. The TLA+ is stdout, which begins with its
// `---- MODULE` line; `--out` would write quint's JSON.
func (q *search) transpile(ctx context.Context, dir, file, module string, limit time.Duration) (string, checker.Output, error) {
	if ctx.Err() != nil {
		return "", checker.Output{}, fmt.Errorf("%s", limitDetail(ctx, "interrupted"))
	}
	release, out := q.session.holdSlots(ctx, 1)
	if release == nil {
		return "", out, fmt.Errorf("quint compile --target=tlaplus %s: %s", module, out.Problem)
	}
	defer release()
	deadline := time.Now().Add(limit)
	server := q.session.apalacheServer()
	proc, err := server.endpoint(ctx, q, deadline, limit)
	if err != nil {
		out := checker.Output{Code: -1, Problem: manifest.OneLine(err.Error())}
		if errors.As(err, new(lateServer)) {
			out.Timeout = limit
		}
		return "", out, fmt.Errorf("quint compile --target=tlaplus %s: %s", module, out.Problem)
	}
	if !time.Now().Before(deadline) {
		out := checker.Output{Code: -1, Problem: checker.TimedOutAfter(limit), Timeout: limit}
		return "", out, fmt.Errorf("quint compile --target=tlaplus %s: %s", module, out.Problem)
	}
	args := []string{q.env["QUINT"], "compile", "--target=tlaplus", "--main", module,
		"--invariant", "true", "--apalache-version", q.apalache, fmt.Sprintf("--server-endpoint=%s:%d", serverHost, proc.Port()), "--verbosity=0", file}
	out = q.session.captureHeld(ctx, checker.Command{Args: args, Dir: dir, Env: q.env, Timeout: limit, Deadline: deadline, SplitStderr: true})
	// Quint writes this notice to stdout at any verbosity, before the TLA+.
	if tool := verdict.Fetched(out); tool != "" {
		return "", out, fmt.Errorf("quint compile --target=tlaplus %s: Quint tried to fetch %s", module, tool)
	}
	if out.Problem != "" || out.Code != 0 || !strings.HasPrefix(out.Text, "----") {
		detail := out.Problem
		if detail == "" {
			detail = manifest.OneLine(cmp.Or(strings.TrimSpace(out.Stderr), strings.TrimSpace(out.Text), "no TLA+ on stdout"))
		}
		// A command that failed while the server went away failed for the server, not the model.
		// Learning which waits for the server's lock and looks at the server, both within the bound.
		if out.Problem == "" {
			gone, err := server.gone(ctx, deadline, proc)
			if err != nil {
				gone = limitDetail(ctx, "interrupted")
				if ctx.Err() == nil {
					gone, out.Timeout = fmt.Sprintf("%s waiting to check %s", checker.TimedOutAfter(limit), serverName(proc)), limit
				}
			}
			if gone != "" {
				out.Code, out.Problem = -1, manifest.OneLine(gone+"; quint: "+detail)
				detail = out.Problem
			}
		}
		return "", out, fmt.Errorf("quint compile --target=tlaplus %s: %s", module, detail)
	}
	target, err := os.MkdirTemp(q.work, "tla-")
	if err != nil {
		return "", out, err
	}
	return target, out, os.WriteFile(filepath.Join(target, module+".tla"), []byte(out.Text), 0o644)
}

// runTLC runs one check against an already transpiled entry, within limit.
func (q *search) runTLC(ctx context.Context, m *tlaModule, module string, c tlcCheck, limit time.Duration) checker.Output {
	m.runsMu.Lock()
	m.runs++
	// A TLA+ module name may begin with a digit and a Quint module name may not, so no transpiled
	// module in the directory has a wrapper's name.
	name := fmt.Sprintf("%d_run", m.runs)
	m.runsMu.Unlock()
	meta := filepath.Join(m.dir, name)
	wrapper := fmt.Sprintf("---- MODULE %s ----\nEXTENDS %s\n%s == %s\n====\n", name, module, c.op, c.expr)
	cfg := tlaProperties + "INVARIANT " + c.op + "\n"
	if c.temporal {
		cfg = tlaProperties + "PROPERTY " + c.op + "\n"
	}
	main, config := filepath.Join(m.dir, name+".tla"), filepath.Join(m.dir, name+".cfg")
	defer func() { // TLC's states can be large; the output holds what the verdict reads.
		os.RemoveAll(meta)
		os.Remove(main)
		os.Remove(config)
	}()
	err := os.Mkdir(meta, 0o755)
	if err == nil {
		err = os.WriteFile(main, []byte(wrapper), 0o644)
	}
	if err == nil {
		err = os.WriteFile(config, []byte(cfg), 0o644)
	}
	if err != nil {
		return checker.Output{Code: -1, Problem: manifest.OneLine(err.Error())}
	}
	// TLC reads <module>.cfg beside its main file, so the config is not an argument
	// (quint/src/tlc.ts:139-152 runs the same command line).
	args := []string{filepath.Join(q.env["JAVA_HOME"], "bin", "java"),
		"-Xmx" + cmp.Or(q.bounds.Heap, "1G"), tlcStackSize, tlcCollector, "-Djava.io.tmpdir=" + meta, statisticsOptInDomain,
		"-cp", q.jar(), "tlc2.TLC", "-deadlock", "-workers", cmp.Or(q.bounds.Workers.String(), "1"),
		"-metadir", meta, main}
	return q.session.captureSlots(ctx, checker.Command{Args: args, Dir: m.dir, Env: q.env, Timeout: limit}, q.workers)
}
