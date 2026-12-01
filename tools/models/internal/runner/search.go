package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/buildjob"
	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

type search struct {
	*session
	model                                manifest.Model
	bounds                               manifest.Search
	file, module, stage, backend, limits string
	args                                 []string
	workers                              int
}

func (s *session) apalacheVersion(ctx context.Context) (string, error) {
	if s.apalache == "" {
		out := s.Capture(ctx, checker.Command{Args: []string{"bash", "-c", `source "$1"; ci_tools_field apalache version`, "ci-tools", filepath.Join(s.Root, ".github/scripts/ci-tools.sh")}, Dir: s.Root, Env: s.env})
		if out.Problem != "" {
			return "", fmt.Errorf("%s", out.Problem)
		}
		if out.Incomplete() || out.Code != 0 || strings.TrimSpace(out.Text) == "" {
			return "", fmt.Errorf("cannot read apalache.version from %s", manifest.ToolRows)
		}
		s.apalache = strings.TrimSpace(out.Text)
	}
	return s.apalache, nil
}

func (s *session) newSearch(ctx context.Context, m manifest.Model, stage string, b manifest.Search) (*search, error) {
	entry := b.Entry(m.Quint, stage, manifest.Property{Kind: "hold"})
	q := &search{session: s, model: m, bounds: b, stage: stage, file: entry.Main, module: entry.Module}
	if !q.tlc() {
		q.backend = s.rustBackend()
		q.limits = fmt.Sprintf("samples=%s steps=%s threads=1", b.Samples, b.Steps)
		q.args = []string{s.env["QUINT"], "run", "--backend=rust", "--n-threads=1", "--max-samples=" + b.Samples.String(), "--max-steps=" + b.Steps.String()}
		return q, nil
	}
	apalache, err := s.apalacheVersion(ctx)
	if err != nil {
		return nil, err
	}
	if b.Workers == "" {
		b.Workers = "1"
	}
	// Workers is a validated positive integer. Atoi saturates on overflow,
	// which still limits the fault pool to one worker.
	q.workers, _ = strconv.Atoi(b.Workers.String())
	if b.Heap == "" {
		b.Heap = "1G"
	}
	q.bounds = b
	q.backend = fmt.Sprintf("TLC (Apalache %s, quint %s)", apalache, s.env["QUINT_VERSION"])
	q.limits = fmt.Sprintf("workers=%s heap=%s", b.Workers, b.Heap)
	if !q.unavailable() && ctx.Err() == nil {
		config, err := os.CreateTemp(s.work, "tlc-config-*.json")
		if err != nil {
			return nil, err
		}
		err = json.NewEncoder(config).Encode(struct {
			Workers json.Number `json:"workers"`
			MaxHeap string      `json:"maxHeap"`
		}{b.Workers, "-Xmx" + b.Heap})
		if closeErr := config.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return nil, err
		}
		q.args = []string{s.env["QUINT"], "verify", "--backend=tlc", "--apalache-version", apalache, "--tlc-config", config.Name()}
	}
	return q, nil
}

func (q *search) tlc() bool         { return q.stage == "exhaustive" }
func (q *search) unavailable() bool { return q.tlc() && !q.java }

func (q *search) timeout(kind string) string {
	if timeout := q.bounds.Timeouts[kind]; timeout != "" {
		return timeout
	}
	return manifest.DefaultTLCTimeout
}

func (q *search) row(prop, kind string, v verdict.Verdict) report.Row {
	limits := q.limits
	if q.tlc() {
		limits += " timeout=" + q.timeout(kind)
	}
	return report.Row{Model: q.model.ID, Property: prop, Stage: q.stage, Verdict: v, Backend: q.backend, Bounds: limits + " main=" + q.file + " module=" + q.module}
}

func (q *search) capture(ctx context.Context, cwd, file, module string, flags []string, timeout string) (checker.Output, string) {
	if ctx.Err() != nil {
		return checker.Output{Code: -1, Problem: limitDetail(ctx, "interrupted")}, ""
	}
	args := slices.Clone(q.args)
	seed := ""
	limit := checker.Timeout
	if q.tlc() {
		limit, _ = time.ParseDuration(timeout)
		endpoint, release, err := tlcPorts.reserve(ctx)
		if err != nil {
			return checker.Output{Code: -1, Problem: limitDetail(ctx, err.Error())}, seed
		}
		defer release()
		args = append(args, endpoint)
	} else {
		seed = q.simulationSeed(q.bounds.Seed)
		args = append(args, "--seed="+seed)
	}
	args = append(args, "--verbosity=3", file)
	if module != "" {
		args = append(args, "--main", module)
	}
	args = append(args, flags...)
	return q.session.capture(ctx, checker.Command{Args: args, Dir: cwd, Env: q.env, Timeout: limit}), seed
}

func (q *search) run(ctx context.Context, tree string, flags []string, kind string, fault bool) (checker.Output, string) {
	dir := filepath.Join(tree, q.model.Dir)
	out, seed := q.capture(ctx, dir, filepath.Join(dir, q.file), q.module, flags, q.timeout(kind))
	if !fault {
		q.results.Time(q.model.ID, q.stage, kind+" "+q.limits, out.Elapsed)
	}
	return out, seed
}

func (q *search) forProperty(p manifest.Property) *search {
	entry := q.bounds.Entry(q.model.Quint, q.stage, p)
	if q.file == entry.Main && q.module == entry.Module {
		return q
	}
	effective := *q
	effective.file, effective.module = entry.Main, entry.Module
	return &effective
}

func searchKind(p manifest.Property) string {
	if p.Temporal {
		return "temporal"
	}
	return p.Kind
}

func flagsFor(p manifest.Property) []string {
	switch searchKind(p) {
	case "witness":
		return []string{"--no-invariant", "--observation=" + p.Name}
	case "temporal":
		return []string{"--no-invariant", "--temporal=" + p.Name}
	}
	return []string{"--invariant=" + p.Name}
}

func sampledMiss(detail string) verdict.Verdict {
	return verdict.Verdict{Status: verdict.NotRun, Detail: detail, Searched: true}
}

func deferSample(row report.Row) report.Row {
	if row.Verdict.Status == verdict.NotRun {
		row.Verdict.Status = verdict.Deferred
		row.Verdict.Detail += "; TLC decides"
	}
	return row
}

func (q *search) javaRequired() verdict.Verdict {
	if selection.HasFamilyAt(q.model, q.options.Depth) {
		return familyJavaRequired()
	}
	return verdict.Verdict{Status: verdict.NotRun, Detail: buildjob.Instructions(q.model.ID, q.options.Depth)}
}

func (q *search) one(ctx context.Context, tree string, p manifest.Property, kind, fault string, deferAbsence bool) report.Row {
	q = q.forProperty(p)
	row := q.row(p.Name, kind, verdict.Verdict{})
	row.Fault = fault
	if detail := limitDetail(ctx, ""); detail != "" {
		row.Verdict = noResult(detail)
		return row
	}
	if q.unavailable() {
		row.Verdict = q.javaRequired()
		return row
	}
	out, seed := q.run(ctx, tree, flagsFor(p), kind, fault != "")
	v := verdict.QuintSearch(out, p, q.module, q.tlc(), deferAbsence, q.bounds.Samples)
	if v.Status == "" {
		explored := v.Exploration
		v = sampledMiss("sampling found no deciding trace")
		v.Exploration = explored
	}
	if fault != "" {
		v = verdict.Fault(v)
	}
	row.Verdict, row.Seed, row.Elapsed = v, seed, out.Elapsed
	return row
}

func groupedFlags(flags []string, props []manifest.Property) []string {
	for _, p := range props {
		flags = append(flags, p.Name)
	}
	return flags
}

func (q *search) baseline(ctx context.Context, tree string, props []manifest.Property, follows bool) map[string]report.Row {
	var holds, witnesses []manifest.Property
	for _, p := range props {
		switch {
		case p.Kind == "hold" && !p.Temporal:
			holds = append(holds, p)
		case searchKind(p) == "witness":
			witnesses = append(witnesses, p)
		}
	}
	rows := make(map[string]report.Row, len(props))
	if len(holds) != 0 && !q.unavailable() && limitDetail(ctx, "") == "" {
		out, seed := q.run(ctx, tree, groupedFlags([]string{"--invariants"}, holds), "hold", false)
		verdicts := verdict.QuintHolds(out, holds, q.tlc(), q.bounds.Samples)
		var unresolved verdict.Exploration
		if len(verdicts) < len(holds) {
			unresolved = verdict.QuintExplored(out, q.tlc(), q.bounds.Samples)
		}
		for _, p := range holds {
			v, ok := verdicts[p.Name]
			if !ok {
				if !follows || !p.ChecksStage("exhaustive") {
					continue
				}
				v = sampledMiss("simulation stopped at a violation")
				v.Exploration = unresolved
			}
			row := q.row(p.Name, "hold", v)
			row.Seed, row.Elapsed = seed, out.Elapsed
			rows[p.Name] = row
		}
	}
	if len(witnesses) != 0 && !q.tlc() && limitDetail(ctx, "") == "" {
		searched := q.forProperty(witnesses[0])
		out, seed := searched.run(ctx, tree, groupedFlags([]string{"--no-invariant", "--witnesses"}, witnesses), "witness", false)
		verdicts := verdict.QuintWitnesses(out, witnesses, q.bounds.Samples)
		var unresolved verdict.Exploration
		if len(verdicts) < len(witnesses) {
			unresolved = verdict.QuintExplored(out, false, q.bounds.Samples)
		}
		for _, p := range witnesses {
			v, ok := verdicts[p.Name]
			if !ok {
				v = sampledMiss("sampling found no deciding trace")
				v.Exploration = unresolved
			}
			row := searched.row(p.Name, "witness", v)
			row.Seed, row.Elapsed = seed, out.Elapsed
			rows[p.Name] = row
		}
	}
	for _, p := range props {
		row, ok := rows[p.Name]
		if !ok {
			row = q.one(ctx, tree, p, searchKind(p), "", !q.tlc() && p.Kind != "hold")
		}
		if follows && p.ChecksStage("exhaustive") {
			row = deferSample(row)
		}
		rows[p.Name] = row
		q.record(row)
	}
	return rows
}

func (s *session) quintSearch(ctx context.Context, m selection.Model, d manifest.Depth, tasks faultTasks) (*search, error) {
	var props []manifest.Property
	for _, p := range m.Properties {
		if p.GoTest == "" && p.ChecksAt(s.options.Depth) {
			props = append(props, p)
		}
	}
	if len(props) == 0 {
		return nil, nil
	}
	var sim, tlc *search
	var err error
	if d.Simulate != nil && slices.Contains(m.Stages, "simulate") {
		sim, err = s.newSearch(ctx, m.Model, "simulate", *d.Simulate)
		if err != nil {
			return nil, err
		}
	}
	if d.Exhaustive != nil && slices.Contains(m.Stages, "exhaustive") {
		tlc, err = s.newSearch(ctx, m.Model, "exhaustive", *d.Exhaustive)
		if err != nil {
			return nil, err
		}
	}
	if sim == nil && tlc == nil {
		return nil, nil
	}
	tree, err := s.quintTree(ctx, m.Model, treeOptions{})
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tree)
	backed := func(p manifest.Property) bool { return manifest.SimulationBacked(m.Quint, d, m.Stages, p) }
	var simulated, exhaustive map[string]report.Row
	if sim != nil {
		checks := slices.DeleteFunc(slices.Clone(props), func(p manifest.Property) bool { return !p.ChecksStage("simulate") })
		simulated = sim.baseline(ctx, tree, checks, tlc != nil)
	}
	if tlc != nil {
		checks := slices.DeleteFunc(slices.Clone(props), func(p manifest.Property) bool {
			return !p.ChecksStage("exhaustive") || backed(p) && p.Stage == "" && p.Kind != "hold" && simulated[p.Name].Verdict.Status == verdict.Pass
		})
		exhaustive = tlc.baseline(ctx, tree, checks, false)
		for _, p := range props {
			if backed(p) && p.Stage == "" && p.ChecksStage("exhaustive") && p.Kind != "hold" && simulated[p.Name].Verdict.Status == verdict.Pass {
				exhaustive[p.Name] = simulated[p.Name]
			}
		}
	} else {
		for _, p := range props {
			if p.Temporal {
				v := verdict.Verdict{Status: verdict.NotRun, Detail: "temporal properties require exhaustive"}
				if detail := limitDetail(ctx, ""); detail != "" {
					v = noResult(detail)
				}
				s.record(report.Row{Model: m.ID, Property: p.Name, Stage: "exhaustive", Backend: report.Pipeline, Verdict: v})
			}
		}
	}
	for _, f := range m.Faults {
		i := slices.IndexFunc(props, func(p manifest.Property) bool { return p.Name == f.Violates })
		if i < 0 {
			continue
		}
		p := props[i]
		var eligible []faultSearch
		if sim != nil && p.ChecksStage("simulate") && f.Stage != "exhaustive" && (p.Kind != "witness" || f.Stage == "simulate") {
			eligible = append(eligible, faultSearch{sim.forProperty(p), simulated[p.Name].Verdict})
		}
		if tlc != nil && p.ChecksStage("exhaustive") && f.Stage != "simulate" {
			eligible = append(eligible, faultSearch{tlc.forProperty(p), exhaustive[p.Name].Verdict})
		}
		tasks[f.Name] = func(ctx context.Context) []report.Row { return s.quintFault(ctx, m.Model, p, f, eligible, backed(p)) }
	}
	return tlc, nil
}
