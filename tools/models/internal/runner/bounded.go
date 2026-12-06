package runner

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

// A property whose Quint call names `backend: apalache` is checked by Apalache within its own step
// bound, not by TLC: `quint verify --backend=apalache` of the property alone, from its entry,
// initializer and step, with `--max-steps` its bound. It reads no transpile.
//
// Each such check runs alone on the --jobs pool and on an Apalache server of its own. It takes
// every slot of the pool in one request, so it waits for the transpiles and checkers that hold a
// slot and, as the pool serves its waiters in arrival order, keeps every later checker waiting
// behind it. With the slots held it stops the run's transpile server and waits for it to exit,
// starts a server of its own at the stage's heap, runs the check against it, and stops that server
// and waits for it to exit before it frees the slots, however the check ended. So the check's JVM
// is the only JVM the model runs while it runs, at any --jobs, and the transpile after it starts
// the run's server again rather than reach the check's.
//
// The property's `timeout` bounds the whole check from when it holds the slots: the stop of the
// run's server, the start of its own, the command, which ends at that deadline, and the stop of its
// own server. A fault's own `timeout` replaces its property's.

// apalacheConfig turns Apalache's deadlock check off. A step that is disabled in a state, as a
// step of one part is outside that part, is no counterexample to an invariant, and Apalache checks
// for deadlocks unless the checker's `no-deadlock` is true: Apalache 0.62.4 names the option
// `check --no-deadlock`, and its JSON config the checker key `no-deadlock`, which it negates into
// its checkDeadlocks (at.forsyte.apalache.io.config.ApalacheConfigJsonParser). `quint verify
// --apalache-config` merges the file's checker keys into the config it sends
// (quint/src/apalache.ts, createConfig).
const apalacheConfig = `{"checker":{"no-deadlock":true}}` + "\n"

// byApalache reports a check that Apalache runs within its own bound, not TLC.
func (q *search) byApalache(p manifest.Property) bool { return q.tlc() && p.Quint.Bounded() }

// apalacheCheck runs the bounded check of invariant in tree, within limit, and returns quint's
// output and the result it wrote. The check's time runs from when it holds the slots to its
// server's exit.
func (q *search) apalacheCheck(ctx context.Context, tree, invariant string, limit time.Duration) (checker.Output, []byte) {
	if ctx.Err() != nil {
		return checker.Output{Code: -1, Problem: limitDetail(ctx, checker.Interrupted)}, nil
	}
	release, out := q.session.holdAllSlots(ctx)
	if release == nil {
		return out, nil
	}
	defer release()
	return q.apalacheCheckHeld(ctx, tree, invariant, limit)
}

// apalacheCheckHeld times a check whose caller already holds all checker slots.
func (q *search) apalacheCheckHeld(ctx context.Context, tree, invariant string, limit time.Duration) (checker.Output, []byte) {
	began := time.Now()
	out, result := q.apalacheCheckAlone(ctx, tree, invariant, began.Add(limit), limit)
	elapsed := time.Since(began)
	out.Elapsed = &elapsed
	return out, result
}

// apalacheCheckAlone runs the check with every slot held: it stops the run's transpile server,
// starts the check's own server, runs the check, and stops that server and waits for it to exit
// before it returns, whatever the check gave.
func (q *search) apalacheCheckAlone(ctx context.Context, tree, invariant string, deadline time.Time, limit time.Duration) (checker.Output, []byte) {
	transpiles := q.session.apalacheServer()
	transpiles.stop()
	failed := func(problem string) (checker.Output, []byte) {
		return checker.Output{Code: -1, Problem: limitDetail(ctx, manifest.OneLine(problem))}, nil
	}
	port, releasePort, err := tlcPorts.reserve(ctx)
	if err != nil {
		return failed(err.Error())
	}
	defer releasePort()
	work, err := os.MkdirTemp(q.work, "apalache-") // The launcher writes tmp/ and _apalache-out/ here.
	if err != nil {
		return failed(err.Error())
	}
	defer os.RemoveAll(work)
	config, result := filepath.Join(work, "apalache.json"), filepath.Join(work, "result.json")
	if err := os.WriteFile(config, []byte(apalacheConfig), 0o600); err != nil {
		return failed(err.Error())
	}
	// The launcher's own default heap is 4096m; the check's server takes its property's, else the
	// stage's (forProperty).
	env := maps.Clone(q.env)
	env["JVM_ARGS"] = "-Xmx" + q.bounds.Heap
	launcher := filepath.Join(q.env["QUINT_HOME"], "apalache-dist-"+q.apalache, "apalache", "bin", "apalache-mc")
	start := q.StartServer
	if start == nil {
		start = startApalache
	}
	waited, cancel := context.WithDeadline(ctx, deadline)
	began := time.Now()
	proc, err := start(waited, checker.Command{Args: []string{launcher, "server", "--port=" + strconv.Itoa(port)}, Dir: work, Env: env}, port)
	late := waited.Err() != nil
	cancel()
	if err != nil {
		name := fmt.Sprintf("the Apalache server on localhost:%d", port)
		switch {
		case ctx.Err() != nil:
			return failed(checker.Interrupted)
		case late:
			return checker.Output{Code: -1, Problem: checker.TimedOutAfter(limit) + " before " + name + " accepted a connection", Timeout: limit}, nil
		}
		return failed(name + ": " + err.Error())
	}
	server := serverName(port, proc)
	logf(transpiles.log, "models: %s for %s accepts connections after %.1fs\n", server, invariant, time.Since(began).Seconds())
	defer func() {
		cpu := proc.Stop()
		addCPU(ctx, cpu)
		used := "; its CPU is unknown: " + proc.Exit() // The wait for it failed.
		if cpu != nil {
			used = fmt.Sprintf(" with %.1fs of CPU", cpu.Seconds())
		}
		logf(transpiles.log, "models: %s for %s stopped%s\n", server, invariant, used)
	}()
	dir := filepath.Join(tree, q.model.Dir)
	args := []string{q.env["QUINT"], "verify", "--backend=apalache", "--main", q.module, "--init", q.init, "--step", q.step,
		"--max-steps", q.call.Steps.String(), "--apalache-config", config, "--apalache-version", q.apalache,
		fmt.Sprintf("--server-endpoint=localhost:%d", port), "--out", result, filepath.Join(dir, q.file), "--invariant=" + invariant}
	out := q.session.captureHeld(ctx, checker.Command{Args: args, Dir: dir, Env: q.env, Timeout: limit, Deadline: deadline, SplitStderr: true})
	if out.Problem == "" && out.Code != 0 && proc.Exited() {
		// A check that failed while its server went away failed for the server, not the model.
		quint := cmp.Or(strings.TrimSpace(out.Stderr), strings.TrimSpace(out.Text), "no output")
		out.Code, out.Problem = -1, manifest.OneLine(fmt.Sprintf("%s exited (%s): %s; quint: %s", server, proc.Exit(), proc.Tail(), quint))
	}
	data, _ := os.ReadFile(result) // A check that wrote nothing decides nothing.
	return out, data
}
