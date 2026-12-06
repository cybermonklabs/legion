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
	tlcStackSize  = "-Xss515m"
	tlaProperties = "INIT q_init\nNEXT q_step\n"
)

// tlaKey is one translation: the tree, the main file and module, and the initializer and step
// action the transpile compiles into q_init and q_step, so two checks of one file from different
// selectors never read one another's TLA+.
type tlaKey struct{ dir, file, module, init, step string }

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
	ready chan struct{} // Closed once the transpile has ended, with dir and err its result.
	dir   string
	err   error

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
// others. The entry is keyed by its tree, so a fault's patched tree is transpiled on its own, and
// by q's initializer and step. The output of the transpile goes to the one check that ran it,
// whose time includes it; its result, including a transpile that reached the bound, is the result
// of every check of the entry. A check that reaches the entry while another check transpiles it
// waits for that transpile having given its turn of its pool back (idle), so its pool starts
// another task meanwhile; only the transpile holds a slot.
func (s *session) transpiled(ctx context.Context, q *search, dir, file, module string, limit time.Duration) (*tlaModule, checker.Output, error) {
	m, ran, held, err := s.transpiledHeld(ctx, q, dir, file, module, limit)
	if held != nil {
		held()
	}
	return m, ran, err
}

// transpiledHeld is transpiled that, where this call ran the transpile and it succeeded, returns
// the slot the transpile ran in still held, with what frees it, for the check's own TLC run to
// take over (captureTLC).
func (s *session) transpiledHeld(ctx context.Context, q *search, dir, file, module string, limit time.Duration) (*tlaModule, checker.Output, func(), error) {
	key, cache := tlaKey{dir, file, module, q.init, q.step}, s.transpiles()
	cache.mu.Lock()
	m, ok := cache.modules[key]
	if !ok {
		m = &tlaModule{ready: make(chan struct{})}
		if cache.modules == nil {
			cache.modules = make(map[tlaKey]*tlaModule)
		}
		cache.modules[key] = m
	}
	cache.mu.Unlock()
	if ok {
		idle(ctx, m.ready)
		return m, checker.Output{}, nil, m.err
	}
	defer close(m.ready)
	target, ran, held, err := q.transpileHeld(ctx, dir, file, module, limit)
	if ran.TimedOut() {
		// The entry's bound, not this check's: name the field that raises it.
		err = fmt.Errorf("%s; raise depths.%s.exhaustive.timeouts.transpile", err, s.options.Depth)
	}
	m.dir, m.err = target, err
	return m, ran, held, err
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
	if ck := s.options.Checkpoints; ck != nil {
		ck.forget(tree)
	}
	os.RemoveAll(tree)
}

// transpile runs `quint compile --target=tlaplus` against the run's one Apalache server, which it
// starts first where none runs. The transpile holds one slot of the --jobs pool throughout, and its
// one deadline, limit from when it holds that slot, covers all that follows: the wait for the
// server's lock, the server's start and its probes, the command, which ends at the deadline, and
// after a failed command the wait for the lock and the probe that tell whether the server still
// serves. So a transpile takes at most one `transpile` bound, also the first of a run and the first
// after a restart, as the deep budget and the Job deadline count it; a deadline passed gives that
// bound and its field. The wait for the slot is outside the bound: it is time other checks spend
// inside their own bounds, so counting it would make a verdict depend on the machine's load without
// making the budget any tighter. While a checker waits for slots another holds them, and every
// holder is bounded, so the sum of the bounds still bounds the run. The TLA+ is stdout, which
// begins with its `---- MODULE` line; `--out` would write quint's JSON.
func (q *search) transpile(ctx context.Context, dir, file, module string, limit time.Duration) (string, checker.Output, error) {
	target, out, held, err := q.transpileHeld(ctx, dir, file, module, limit)
	if held != nil {
		held()
	}
	return target, out, err
}

// transpileHeld is transpile that, where it succeeds, returns its slot still held, with what frees
// it, so the check that ran it goes on to its TLC run in that slot (captureTLC). A transpile that
// failed frees its slot.
func (q *search) transpileHeld(ctx context.Context, dir, file, module string, limit time.Duration) (string, checker.Output, func(), error) {
	if ctx.Err() != nil {
		return "", checker.Output{}, nil, fmt.Errorf("%s", limitDetail(ctx, "interrupted"))
	}
	release, out := q.session.holdSlotsFor(ctx, 1, slotTranspile, nil)
	if release == nil {
		return "", out, nil, fmt.Errorf("quint compile --target=tlaplus %s: %s", module, out.Problem)
	}
	target, out, err := q.transpileInSlot(ctx, dir, file, module, limit)
	if err != nil {
		release()
		return target, out, nil, err
	}
	return target, out, sync.OnceFunc(release), nil
}

// transpileInSlot runs the transpile in the slot its caller holds, within limit from now.
func (q *search) transpileInSlot(ctx context.Context, dir, file, module string, limit time.Duration) (string, checker.Output, error) {
	deadline := time.Now().Add(limit)
	server := q.session.apalacheServer()
	port, proc, err := server.endpoint(ctx, q, deadline, limit)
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
	args := []string{q.env["QUINT"], "compile", "--target=tlaplus", "--main", module, "--init", q.init, "--step", q.step,
		"--invariant", "true", "--apalache-version", q.apalache, fmt.Sprintf("--server-endpoint=localhost:%d", port), "--verbosity=0", file}
	out := q.session.captureHeld(ctx, checker.Command{Args: args, Dir: dir, Env: q.env, Timeout: limit, Deadline: deadline, SplitStderr: true})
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
		// Learning which waits for the server's lock and probes it, both within the bound.
		if out.Problem == "" {
			gone, err := server.gone(ctx, deadline, port, proc)
			if err != nil {
				gone = limitDetail(ctx, "interrupted")
				if ctx.Err() == nil {
					gone, out.Timeout = fmt.Sprintf("%s waiting to check %s", checker.TimedOutAfter(limit), serverName(port, proc)), limit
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

// runTLC runs one check against an already transpiled entry, within limit. held, where set, is the
// slot of the transpile this check ran, which the run takes over once it is in line (captureTLC);
// a run that ends before it asks for slots frees it.
func (q *search) runTLC(ctx context.Context, m *tlaModule, module string, c tlcCheck, limit time.Duration, held func()) checker.Output {
	if held != nil {
		defer held()
	}
	m.runsMu.Lock()
	m.runs++
	// A TLA+ module name may begin with a digit and a Quint module name may not, so no transpiled
	// module in the directory has a wrapper's name.
	name := fmt.Sprintf("%d_run", m.runs)
	m.runsMu.Unlock()
	meta := filepath.Join(m.dir, name)
	wrapper := fmt.Sprintf("---- MODULE %s ----\nEXTENDS %s\n%s == %s\n====\n", name, module, c.op, c.expr)
	// The config names the check's one operator and nothing else, and TLC runs with -deadlock, so
	// every violation the run reports is that check's (verdict.TLCAlone).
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
		"-Xmx" + cmp.Or(q.bounds.Heap, "1G"), tlcStackSize, "-Djava.io.tmpdir=" + meta,
		"-cp", q.jar(), "tlc2.TLC", "-deadlock", "-workers", cmp.Or(q.bounds.Workers.String(), "1")}
	if ck := q.options.Checkpoints; ck != nil {
		return q.continued(ctx, ck, m, module, c, cfg, args, meta, main, limit, held)
	}
	args = append(args, "-metadir", meta, main)
	return q.session.captureTLC(ctx, checker.Command{Args: args, Dir: m.dir, Env: q.env, Timeout: limit}, q.workers, held)
}
