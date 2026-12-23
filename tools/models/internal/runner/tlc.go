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

const (
	tlcStackSize  = "-Xss515m"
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

type tlaCache struct {
	mu      sync.Mutex
	modules map[tlaKey]*tlaModule
}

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
	// ready closes once the entry is transpiled. The checks that reach the entry meanwhile wait on
	// it, not on a lock the transpile holds: a goroutine waiting for a lock is not durably blocked,
	// so a synctest fake clock would not advance past the transpile.
	ready chan struct{}
	dir   string
	err   error

	runsMu sync.Mutex
	runs   int
}

type tlcCheck struct {
	op, expr string
	temporal bool
}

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

func (s *session) transpiled(ctx context.Context, q *search, dir, file, module string, limit time.Duration) (*tlaModule, checker.Output, error) {
	key, cache := tlaKey{dir, file, module}, s.transpiles()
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
		<-m.ready
		return m, checker.Output{}, m.err
	}
	target, ran, err := q.transpile(ctx, dir, file, module, limit)
	if ran.TimedOut() {
		err = fmt.Errorf("%s; raise depths.%s.exhaustive.timeouts.transpile", err, s.options.Depth)
	}
	m.dir, m.err = target, err
	close(m.ready)
	return m, ran, err
}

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

// The transpile deadline starts after slot acquisition and also covers server startup and observation.
func (q *search) transpile(ctx context.Context, dir, file, module string, limit time.Duration) (string, checker.Output, error) {
	if ctx.Err() != nil {
		return "", checker.Output{}, fmt.Errorf("%s", limitDetail(ctx, "interrupted"))
	}
	release, out := q.session.holdSlots(ctx, 1, true)
	if release == nil {
		return "", out, fmt.Errorf("quint compile --target=tlaplus %s: %s", module, out.Problem)
	}
	defer release()
	deadline := time.Now().Add(limit)
	server := q.session.apalacheServer()
	if q.session.isolateJava {
		log := server.log
		server = newApalacheServer()
		server.log = log
		defer server.stop()
	}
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
	if tool := verdict.Fetched(out); tool != "" {
		return "", out, fmt.Errorf("quint compile --target=tlaplus %s: Quint tried to fetch %s", module, tool)
	}
	if out.Problem != "" || out.Code != 0 || !strings.HasPrefix(out.Text, "----") {
		detail := out.Problem
		if detail == "" {
			detail = manifest.OneLine(cmp.Or(strings.TrimSpace(out.Stderr), strings.TrimSpace(out.Text), "no TLA+ on stdout"))
		}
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

func (q *search) runTLC(ctx context.Context, m *tlaModule, module string, c tlcCheck, limit time.Duration) checker.Output {
	m.runsMu.Lock()
	m.runs++
	name := fmt.Sprintf("%d_run", m.runs)
	m.runsMu.Unlock()
	meta := filepath.Join(m.dir, name)
	wrapper := fmt.Sprintf("---- MODULE %s ----\nEXTENDS %s\n%s == %s\n====\n", name, module, c.op, c.expr)
	cfg := tlaProperties + "INVARIANT " + c.op + "\n"
	if c.temporal {
		cfg = tlaProperties + "PROPERTY " + c.op + "\n"
	} else if q.bounds.View != "" {
		cfg += "VIEW " + q.bounds.View + "\n"
	}
	main, config := filepath.Join(m.dir, name+".tla"), filepath.Join(m.dir, name+".cfg")
	defer func() {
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
	args := []string{filepath.Join(q.env["JAVA_HOME"], "bin", "java"),
		"-Xmx" + cmp.Or(q.bounds.Heap, "1G"), tlcStackSize, tlcCollector, "-Djava.io.tmpdir=" + meta, statisticsOptInDomain,
		"-cp", q.jar(), "tlc2.TLC", "-deadlock", "-workers", cmp.Or(q.bounds.Workers.String(), "1"),
		"-metadir", meta, main}
	release, out := q.session.holdSlots(ctx, q.workers, true)
	if release == nil {
		return out
	}
	defer release()
	return q.session.captureHeld(ctx, checker.Command{Args: args, Dir: m.dir, Env: q.env, Timeout: limit})
}
