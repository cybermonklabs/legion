package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const stepCheckTolerance = 0.05

const (
	r5BaselineEventsPerS   = 4.0
	r5BaselineRequestsPerS = 60.0
	r5LoopWritesPerS       = 3.5
	r5LoopReadsPerS        = 38.5
	r5LoopUnitStartsPerS   = 1.75
)

const (
	pgStatementsFileName = "pg-statements.json"
	pgSizeFileName       = "pg-size.json"
)

const cloudsqlCPUFileName = "cloudsql-cpu.json"

const cpuProfileFileName = "cpu.pprof"

const listenerRoleMark = "listener"

const (
	dispatchRoleName  = "dispatch"
	authProxyRoleName = "auth-proxy"
	natsRoleName      = "nats"
)

type clauseVerdict string

const (
	clauseOK       clauseVerdict = "ok"
	clauseFail     clauseVerdict = "FAIL"
	clauseNA       clauseVerdict = "n/a"
	clauseSetAside clauseVerdict = setAsideWord
)

type stepClause struct {
	name    string
	reading string
	verdict clauseVerdict
}

func okClause(name, reading string) stepClause {
	return stepClause{name: name, reading: reading, verdict: clauseOK}
}
func failClause(name, reading string) stepClause {
	return stepClause{name: name, reading: reading, verdict: clauseFail}
}
func naClause(name, reading string) stepClause {
	return stepClause{name: name, reading: reading, verdict: clauseNA}
}

func recordedClause(name string, ok bool, reading string) stepClause {
	if ok {
		return okClause(name, reading)
	}
	return failClause(name, reading)
}

func relDelta(want, got float64) float64 {
	if want == 0 {
		if got == 0 {
			return 0
		}
		return math.Inf(1)
	}
	return (got - want) / want
}

func pctDelta(d float64) string {
	if math.IsInf(d, 0) {
		return "against nothing"
	}
	return fmt.Sprintf("%+.2f%%", d*100)
}

func round2(x float64) float64 { return math.Round(x*100) / 100 }

func plural(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return num(float64(n), 0) + " " + thing + "s"
}

func rateClause(name, unit string, target, measured float64, note string) stepClause {
	c := stepClause{name: name}
	d := relDelta(target, measured)
	switch {
	case target == 0 && measured == 0:
		c.verdict, c.reading = clauseNA, "no target"
	case target == 0:
		c.verdict, c.reading = clauseFail, fmt.Sprintf("no target, measured %s%s", num(measured, 2), unit)
	default:
		c.verdict = clauseFail
		if math.Abs(d) <= stepCheckTolerance {
			c.verdict = clauseOK
		}
		c.reading = fmt.Sprintf("target %s%s, measured %s%s (%s)", num(target, 2), unit, num(measured, 2), unit, pctDelta(d))
	}
	if note != "" {
		c.reading += "; " + note
	}
	return c
}

func statReading(s stat, unit string, decimals int) (string, bool) {
	if s.N == 0 {
		return "no sample", false
	}
	return fmt.Sprintf("p50 %s%s, p99 %s%s, max %s%s over %s samples",
		num(s.P50, decimals), unit, num(s.P99, decimals), unit, num(s.Max, decimals), unit, num(float64(s.N), 0)), true
}

type pgLockWait struct {
	LockType     string   `json:"lock_type"`
	Target       string   `json:"target"`
	Mode         string   `json:"mode"`
	WaiterQuery  string   `json:"waiter_query"`
	BlockerQuery string   `json:"blocker_query"`
	Observations int64    `json:"observations"`
	SeenForS     float64  `json:"seen_for_s"`
	WaitMsMax    *float64 `json:"wait_ms_max"`
	WaitMsMean   *float64 `json:"wait_ms_mean"`
}

func longestLockWait(waits []pgLockWait) *float64 {
	var longest *float64
	for _, w := range waits {
		if w.WaitMsMax != nil && (longest == nil || *w.WaitMsMax > *longest) {
			longest = w.WaitMsMax
		}
	}
	return longest
}

type pgStatementsFile struct {
	Statements        *[]rankedStatement `json:"statements"`
	StatementsPartial bool               `json:"statements_partial"`
	LockWaits         *[]pgLockWait      `json:"lock_waits"`
}

type pgSizeFile struct {
	StartBytes int64 `json:"start_bytes"`
	EndBytes   int64 `json:"end_bytes"`
}

type cloudsqlMemory struct {
	MemoryBytesMean       *float64 `json:"memory_bytes_mean"`
	MemoryUtilizationMean *float64 `json:"memory_utilization_mean"`
}

func readStepJSON(dir, name string, v any) (bool, error) {
	b, err := os.ReadFile(filepath.Join(dir, name))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return false, fmt.Errorf("step %s: %s: %w", dir, name, err)
	}
	return true, nil
}

type stepCheck struct {
	dir           string
	step          *curveStep
	mem           cloudsqlMemory
	statements    pgStatementsFile
	hasStatements bool
	size          pgSizeFile
	hasSize       bool
	profileB      int64
}

func readStepCheck(dir string) (*stepCheck, error) {
	cs, err := readCurveStep(loopSeries, dir)
	if err != nil {
		return nil, err
	}
	sc := &stepCheck{dir: dir, step: cs}
	if _, err := readStepJSON(dir, cloudsqlCPUFileName, &sc.mem); err != nil {
		return nil, err
	}
	if sc.hasStatements, err = readStepJSON(dir, pgStatementsFileName, &sc.statements); err != nil {
		return nil, err
	}
	if sc.hasSize, err = readStepJSON(dir, pgSizeFileName, &sc.size); err != nil {
		return nil, err
	}
	if st, err := os.Stat(filepath.Join(dir, cpuProfileFileName)); err == nil {
		sc.profileB = st.Size()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return sc, nil
}

func (sc *stepCheck) clauses() []stepClause {
	var out []stepClause
	out = append(out, sc.rateClauses()...)
	out = append(out, sc.capClause())
	out = append(out, sc.r6Clauses()...)
	out = append(out, sc.r8Clauses()...)
	return out
}

func (sc *stepCheck) rateClauses() []stepClause {
	s := sc.step.sum
	mean := s.Config.Schedule.meanFactor()
	out := []stepClause{sc.baselineTargetClause(), sc.loopTargetClause(),
		rateClause("R5 writes offered", "/s", s.Config.EventsPerS*mean, s.Events.OfferedPerS,
			fmt.Sprintf("%s writes over the %s s window", num(float64(s.Events.Offered), 0), num(s.Config.DurationS, 0))),
		rateClause("R5 reads sent", "/s", s.Requests.TargetPerS, s.Requests.SentPerS,
			fmt.Sprintf("%s reads sent, %s dropped at the in-flight cap", num(float64(s.Requests.Sent), 0), num(float64(s.Requests.DroppedInflightCap), 0))),
	}
	for _, p := range s.Populations {
		out = append(out,
			rateClause("R5 writes offered ("+p.Name+")", "/s", p.EventsPerS*mean, p.Events.OfferedPerS, ""),
			rateClause("R5 reads sent ("+p.Name+")", "/s", p.RequestsPerS*mean, p.Requests.SentPerS, ""))
	}
	return append(out, sc.unitStartClause(), sc.concurrentClause())
}

func (sc *stepCheck) population(name string) *populationSummary {
	for i, p := range sc.step.sum.Populations {
		if p.Name == name {
			return &sc.step.sum.Populations[i]
		}
	}
	return nil
}

func (sc *stepCheck) baselineTargetClause() stepClause {
	const name = "R5 baseline target"
	p := sc.population(populationBaseline)
	if p == nil {
		return failClause(name, "the step drove no "+populationBaseline+" population, so it carried none of production's own traffic")
	}
	dw, dr := relDelta(r5BaselineEventsPerS, p.EventsPerS), relDelta(r5BaselineRequestsPerS, p.RequestsPerS)
	reading := fmt.Sprintf("writes %s/s of R5's %s/s (%s), reads %s/s of R5's %s/s (%s)",
		num(p.EventsPerS, 2), num(r5BaselineEventsPerS, 2), pctDelta(dw),
		num(p.RequestsPerS, 2), num(r5BaselineRequestsPerS, 2), pctDelta(dr))
	if math.Abs(dw) > stepCheckTolerance || math.Abs(dr) > stepCheckTolerance {
		return failClause(name, reading)
	}
	return okClause(name, reading)
}

func (sc *stepCheck) loopTargetClause() stepClause {
	const name = "R5 loop target"
	p := sc.population(populationLoop)
	if p == nil {
		return failClause(name, "the step drove no "+populationLoop+" population, so it carried none of the loop's own load")
	}
	var starts float64
	if lp := sc.step.sum.LoopSessions; lp != nil {
		starts = lp.UnitStartsPerS
	}
	rates := []struct {
		what   string
		target float64
		r5At1x float64
	}{
		{"writes", p.EventsPerS, r5LoopWritesPerS},
		{"reads", p.RequestsPerS, r5LoopReadsPerS},
		{"unit starts", starts, r5LoopUnitStartsPerS},
	}
	if p.EventsPerS == 0 && p.RequestsPerS == 0 && starts == 0 {
		return naClause(name, "the step carried no loop load: it is the baseline alone, factor 0")
	}
	factor := sc.step.sum.Config.LoopFactor
	from := "config.loop_factor"
	if factor <= 0 {
		factor, from = p.RequestsPerS/r5LoopReadsPerS, "the step's own read target"
	}
	var read []string
	bad := false
	for _, r := range rates {
		at := r.target / r.r5At1x
		d := relDelta(factor, at)
		bad = bad || math.Abs(d) > stepCheckTolerance
		read = append(read, fmt.Sprintf("%s %s/s = %sx (%s)", r.what, num(r.target, 2), fmtFloat(round2(at)), pctDelta(d)))
	}
	reading := fmt.Sprintf("factor %s from %s: %s", fmtFloat(factor), from, strings.Join(read, ", "))
	if bad {
		return failClause(name, reading)
	}
	return okClause(name, reading)
}

func (sc *stepCheck) unitStartClause() stepClause {
	const name = "R5 unit starts"
	lp := sc.step.sum.LoopSessions
	if lp == nil {
		return naClause(name, "the step ran no unit session")
	}
	span := sc.step.sum.Config.WarmupS + sc.step.sum.Config.DurationS
	if span <= 0 {
		return failClause(name, "the step records no warm-up and no window to read a rate over")
	}
	started := sc.step.sum.Events.ByClass[deliveryClassUnit].Sessions
	return rateClause(name, "/s", lp.UnitStartsPerS, float64(started)/span,
		fmt.Sprintf("%s unit sessions over the %s s the schedule ran, %s refused by their listener",
			num(float64(started), 0), num(span, 0), num(float64(lp.StartErrors), 0)))
}

func (sc *stepCheck) concurrentClause() stepClause {
	const name = "R5 concurrent unit sessions"
	lp := sc.step.sum.LoopSessions
	if lp == nil {
		return naClause(name, "the step ran no unit session")
	}
	if lp.Concurrent.N == 0 && lp.UnitStartsPerS > 0 {
		return failClause(name, "the step sampled no live unit session")
	}
	reading, _ := statReading(lp.Concurrent, "", 0)
	return rateClause(name, "", lp.UnitStartsPerS*lp.UnitLifeS, lp.Concurrent.P50,
		fmt.Sprintf("%s starts a second of sessions living %s s; %s", num(lp.UnitStartsPerS, 2), num(lp.UnitLifeS, 0), reading))
}

func (sc *stepCheck) capClause() stepClause {
	const name = "R5 unit sessions on one proposal"
	lp := sc.step.sum.LoopSessions
	if lp == nil {
		return naClause(name, "the step ran no unit session")
	}
	reading := fmt.Sprintf("most on one proposal %d, bound %d; %s starts went to the next proposal by share",
		lp.MostOnOneProposal, unitCapPerProposal, num(float64(lp.Spilled), 0))
	if lp.MostOnOneProposal > unitCapPerProposal {
		return failClause(name, reading)
	}
	return okClause(name, reading)
}

func (sc *stepCheck) r6Clauses() []stepClause {
	s := sc.step.sum
	loop := s.LoopSessions != nil
	out := []stepClause{
		sc.kindLatencyClause(), sc.routeLatencyClause(),
		deliveryLatencyClause("R6 delivery latency from arrival", s.Events.DeliveryMsFromArrival, s.Events.commitsUnread()),
		deliveryLatencyClause("R6 delivery latency from commit", s.Events.DeliveryMsFromCommit, s.Events.commitsUnread()),
		sc.sessionClassClause(), sc.notificationCountsClause(),
	}
	for _, c := range []struct {
		name string
		st   stat
	}{
		{"R6 session start latency", loopStat(s.LoopSessions, func(l *loopSessionsSummary) stat { return l.StartMs })},
		{"R6 subscribe latency", loopStat(s.LoopSessions, func(l *loopSessionsSummary) stat { return l.SubscribeMs })},
		{"R6 unsubscribe latency", loopStat(s.LoopSessions, func(l *loopSessionsSummary) stat { return l.UnsubscribeMs })},
	} {
		if !loop {
			out = append(out, naClause(c.name, "the step ran no loop session"))
			continue
		}
		reading, ok := statReading(c.st, " ms", 0)
		out = append(out, recordedClause(c.name, ok, reading))
	}
	out = append(out, sc.rateReadingsClause(), sc.concurrentReadingClause())
	if loop {
		out = append(out,
			okClause("R6 most unit sessions on one proposal", num(float64(s.LoopSessions.MostOnOneProposal), 0)))
	} else {
		out = append(out, naClause("R6 most unit sessions on one proposal", "the step ran no unit session"))
	}
	out = append(out, sc.capRefusedClause())
	out = append(out,
		sc.componentClause("Dispatch", dispatchRoleName),
		sc.componentClause("the Auth Proxy", authProxyRoleName),
		sc.listenerClause(),
		sc.componentClause("NATS", natsRoleName),
		sc.generatorClause(),
		sc.postgresCPUMemoryClause(),
		sc.poolWaitersClause(),
		sc.statementsAndLocksClause(),
		sc.profileClause(),
		sc.sizeClause())
	return out
}

func loopStat(lp *loopSessionsSummary, f func(*loopSessionsSummary) stat) stat {
	if lp == nil {
		return stat{}
	}
	return f(lp)
}

func (sc *stepCheck) kindLatencyClause() stepClause {
	const name = "R6 write latency by kind"
	byKind := sc.step.sum.Events.ByKind
	if len(byKind) == 0 {
		return failClause(name, "summary.json holds no write kind")
	}
	var read, missing []string
	for _, kind := range slices.Sorted(maps.Keys(byKind)) {
		k := byKind[kind]
		if k.WriteMs.N == 0 {
			missing = append(missing, kind)
			continue
		}
		read = append(read, fmt.Sprintf("%s %s/%s ms", kind, num(k.WriteMs.P50, 0), num(k.WriteMs.P99, 0)))
	}
	reading := fmt.Sprintf("%d kinds, p50/p99: %s", len(byKind), strings.Join(read, ", "))
	if len(missing) > 0 {
		return failClause(name, reading+"; no latency for "+strings.Join(missing, ", "))
	}
	return okClause(name, reading)
}

func (sc *stepCheck) routeLatencyClause() stepClause {
	const name = "R6 read latency by route"
	routes := sc.step.sum.Requests.Routes
	if len(routes) == 0 {
		if sc.step.sum.Requests.TargetPerS == 0 {
			return naClause(name, "the step sent no read")
		}
		return failClause(name, "summary.json holds no route")
	}
	var missing []string
	for _, route := range slices.Sorted(maps.Keys(routes)) {
		if routes[route].LatencyMs.N == 0 {
			missing = append(missing, route)
		}
	}
	reading := fmt.Sprintf("%d routes, each with p50 and p99 (requests p50 %s ms, p99 %s ms)",
		len(routes), num(sc.step.sum.Requests.LatencyMs.P50, 0), num(sc.step.sum.Requests.LatencyMs.P99, 0))
	if len(missing) > 0 {
		return failClause(name, fmt.Sprintf("%d routes; no latency for %s", len(routes), strings.Join(missing, ", ")))
	}
	return okClause(name, reading)
}

func deliveryLatencyClause(name string, st stat, commitsUnread bool) stepClause {
	if commitsUnread {
		return failClause(name, "the run's commit rows were not read, so the step measured none")
	}
	reading, ok := statReading(st, " ms", 0)
	return recordedClause(name, ok, reading)
}

func (sc *stepCheck) sessionClassClause() stepClause {
	const name = "R6 delivery by session class"
	byClass := sc.step.sum.Events.ByClass
	if sc.step.sum.LoopSessions == nil {
		return naClause(name, "the step ran no loop session")
	}
	var read, missing []string
	for _, class := range []string{deliveryClassUnit, deliveryClassDriver} {
		c, ok := byClass[class]
		if !ok {
			missing = append(missing, class)
			continue
		}
		read = append(read, fmt.Sprintf("%s %s sessions, expected %s, received %s, lost %s, duplicate %s",
			class, num(float64(c.Sessions), 0), num(float64(c.Expected), 0), num(float64(c.Received), 0),
			num(float64(c.Lost), 0), num(float64(c.Duplicate), 0)))
	}
	if len(missing) > 0 {
		return failClause(name, "no class "+strings.Join(missing, " and ")+" in events.by_class")
	}
	return okClause(name, strings.Join(read, "; "))
}

func (sc *stepCheck) notificationCountsClause() stepClause {
	const name = "R6 notifications expected, received, lost and duplicate"
	e := &sc.step.sum.Events
	if e.commitsUnread() {
		return failClause(name, "the run's commit rows were not read, so the step counted none")
	}
	lost, boundary, duplicate := countStepNotifications(e)
	return okClause(name, fmt.Sprintf("expected %s, received %s, lost %s, duplicate %s; %s pairs on the boundary of a session's life, events.missing %s",
		num(float64(e.ExpectedIssueTopicReceipts), 0), num(float64(e.IssueTopicReceipts), 0),
		num(float64(lost), 0), num(float64(duplicate), 0),
		num(float64(boundary), 0), num(float64(e.Missing), 0)))
}

func countStepNotifications(e *eventsSummary) (lost, boundary, duplicate int) {
	for _, c := range e.ByClass {
		lost += c.Lost
		boundary += c.Boundary
		duplicate += c.Duplicate
	}
	if len(e.ByClass) == 0 {
		lost = max(e.Missing, 0)
	}
	return lost, boundary, duplicate
}

func (sc *stepCheck) rateReadingsClause() stepClause {
	const name = "R6 offered and committed rates"
	s := sc.step.sum
	if s.Config.DurationS <= 0 {
		return failClause(name, "the step records no window to read a rate over")
	}
	reading := fmt.Sprintf("writes offered %s/s, committed %s/s; reads sent %s/s",
		num(s.Events.OfferedPerS, 2), num(s.Events.CommittedPerS, 2), num(s.Requests.SentPerS, 2))
	if lp := s.LoopSessions; lp != nil {
		reading += fmt.Sprintf("; unit starts %s/s", num(lp.UnitStartsPerS, 2))
	}
	if s.Events.commitsUnread() {
		return failClause(name, reading+"; the run's commit rows were not read, so the committed rate is no reading")
	}
	return okClause(name, reading)
}

func (sc *stepCheck) concurrentReadingClause() stepClause {
	const name = "R6 unit sessions at the same time"
	lp := sc.step.sum.LoopSessions
	if lp == nil {
		return naClause(name, "the step ran no unit session")
	}
	reading, ok := statReading(lp.Concurrent, "", 0)
	return recordedClause(name, ok, reading)
}

func (sc *stepCheck) capRefusedClause() stepClause {
	const name = "R6 writes a document cap refused"
	lr := sc.step.sum.Loop
	if lr == nil {
		return naClause(name, "the step drove no loop write")
	}
	return okClause(name, fmt.Sprintf("%s refused, %s new part documents opened",
		num(float64(lr.CapExceeded), 0), num(float64(lr.NewParts), 0)))
}

func (sc *stepCheck) componentClause(label, role string) stepClause {
	name := "R6 " + label + " CPU and memory"
	if sc.step.cgroup == nil {
		return failClause(name, "the step has no cgroup.json")
	}
	names := sc.step.cgroup.podRoleNames(role)
	if len(names) == 0 {
		names = []string{role}
	}
	var readings []string
	all := true
	for _, name := range names {
		reading, ok := cgroupReading(sc.step.role(name))
		readings = append(readings, name+": "+reading)
		all = all && ok
	}
	return recordedClause(name, all, strings.Join(readings, "; "))
}

func cgroupReading(r *cgroupRole) (string, bool) {
	if r == nil {
		return "no role of that name in cgroup.json", false
	}
	cores, ws := "none", "none"
	if r.CoresMean != nil {
		cores = num(*r.CoresMean, 3)
	}
	if r.WorkingSetBytesMax != nil {
		ws = num(mib(float64(*r.WorkingSetBytesMax)), 0) + " MiB"
	}
	return fmt.Sprintf("cores mean %s, working set max %s", cores, ws), r.CoresMean != nil && r.WorkingSetBytesMax != nil
}

func roleList(cf *cgroupFile) string {
	if len(cf.Roles) == 0 {
		return "no role at all"
	}
	return strings.Join(slices.Sorted(maps.Keys(cf.Roles)), ", ")
}

func (sc *stepCheck) listenerClause() stepClause {
	const name = "R6 listener CPU and memory"
	if sc.step.cgroup == nil {
		return failClause(name, "the step has no cgroup.json")
	}
	var roles []string
	for _, role := range slices.Sorted(maps.Keys(sc.step.cgroup.Roles)) {
		if strings.Contains(role, listenerRoleMark) {
			roles = append(roles, role)
		}
	}
	if len(roles) == 0 {
		return failClause(name, "cgroup.json holds no role whose name carries "+listenerRoleMark)
	}
	var read, missing []string
	for _, role := range roles {
		r := sc.step.cgroup.Roles[role]
		reading, ok := cgroupReading(&r)
		if !ok {
			missing = append(missing, role+" ("+reading+")")
			continue
		}
		read = append(read, role+" "+reading)
	}
	if len(missing) > 0 {
		return failClause(name, fmt.Sprintf("%d listeners; no reading of %s", len(roles), strings.Join(missing, ", ")))
	}
	return okClause(name, fmt.Sprintf("%d listeners: %s", len(roles), strings.Join(read, "; ")))
}

func (sc *stepCheck) generatorClause() stepClause {
	const name = "R6 the load generator CPU and memory"
	role := sc.step.sum.Config.GeneratorRole
	if role == "" {
		return failClause(name, "the step records no config.generator_role, so no role is its generator's")
	}
	if sc.step.cgroup == nil {
		return failClause(name, "the step has no cgroup.json")
	}
	reading, ok := cgroupReading(sc.step.role(role))
	return recordedClause(name, ok, role+": "+reading)
}

func (sc *stepCheck) postgresCPUMemoryClause() stepClause {
	const name = "R6 Postgres CPU and memory"
	cpu := sc.step.cloudsql
	if cpu == nil {
		return failClause(name, "the step holds no "+cloudsqlCPUFileName)
	}
	cpuReading := fmt.Sprintf("cores mean %s of %s vCPUs", num(cpu.CoresMean, 2), num(cpu.LimitCores, 0))
	switch {
	case sc.mem.MemoryBytesMean == nil:
		return failClause(name, cpuReading+", and no memory: "+cloudsqlCPUFileName+" holds no memory_bytes_mean")
	case *sc.mem.MemoryBytesMean <= 0:
		return failClause(name, fmt.Sprintf("%s, and %s holds memory_bytes_mean %s, which a running instance never has",
			cpuReading, cloudsqlCPUFileName, num(*sc.mem.MemoryBytesMean, 0)))
	}
	return okClause(name, fmt.Sprintf("%s, memory mean %s MiB", cpuReading, num(mib(*sc.mem.MemoryBytesMean), 0)))
}

func (sc *stepCheck) poolWaitersClause() stepClause {
	const name = "R6 requests waiting for a database connection"
	r := sc.step.sum.Resources
	if r == nil {
		return failClause(name, "the step holds no resources")
	}
	if r.PoolAcquireGoroutines.N == 0 {
		return failClause(name, "the sampler measured no pool acquire waiter")
	}
	return okClause(name, fmt.Sprintf("median %s, maximum %s over %s samples",
		num(r.PoolAcquireGoroutines.P50, 0), num(r.PoolAcquireGoroutines.Max, 0), num(float64(r.PoolAcquireGoroutines.N), 0)))
}

func (sc *stepCheck) statementsAndLocksClause() stepClause {
	const name = "R6 Postgres's slowest statements and lock waits"
	lock := sc.step.sum.CommitOrderLock
	switch {
	case !sc.hasStatements:
		return failClause(name, "the step holds no "+pgStatementsFileName+", so nothing read them")
	case sc.statements.Statements == nil:
		return failClause(name, pgStatementsFileName+" holds no statements array")
	case len(*sc.statements.Statements) == 0:
		return failClause(name, pgStatementsFileName+" holds statements: [], so the read found no statement over a window under load")
	case sc.statements.LockWaits == nil:
		return failClause(name, pgStatementsFileName+" holds no lock_waits array")
	}
	statements, waits := *sc.statements.Statements, *sc.statements.LockWaits
	partial := ""
	if sc.statements.StatementsPartial {
		partial = " (partial: pg_stat_statements evicted a statement in the window)"
	}
	top := statements[0]
	reading := fmt.Sprintf("%s, the first growing %s ms over %s calls in the window%s; %s",
		plural(len(statements), "statement"), num(top.TotalExecTimeIncrease, 0), num(float64(top.CallsIncrease), 0),
		partial, plural(len(waits), "lock wait"))
	if longest := longestLockWait(waits); longest != nil {
		reading += fmt.Sprintf(", the longest %s ms", num(*longest, 1))
	}
	if lock.Samples > 0 {
		reading += fmt.Sprintf("; the commit-order lock's own waiters p50 %s, max %s over %s samples",
			num(lock.Waiters.P50, 0), num(lock.Waiters.Max, 0), num(float64(lock.Samples), 0))
	}
	return okClause(name, reading)
}

func (sc *stepCheck) profileClause() stepClause {
	const name = "R6 Dispatch's CPU profile"
	if sc.profileB == 0 {
		return failClause(name, "the step holds no "+cpuProfileFileName)
	}
	return okClause(name, fmt.Sprintf("%s, %s MiB", cpuProfileFileName, num(mib(float64(sc.profileB)), 2)))
}

func (sc *stepCheck) sizeClause() stepClause {
	const name = "R6 the database's size at the start and the end"
	start, end := sc.size.StartBytes, sc.size.EndBytes
	switch {
	case !sc.hasSize:
		return failClause(name, "the step holds no "+pgSizeFileName+", so nothing read it")
	case start <= 0 || end <= 0:
		return failClause(name, fmt.Sprintf("%s holds start_bytes %d and end_bytes %d, and a seeded database is neither empty nor unread",
			pgSizeFileName, start, end))
	case end < start:
		return failClause(name, fmt.Sprintf("%s holds end_bytes %s MiB under start_bytes %s MiB, which no step's writes can do",
			pgSizeFileName, num(mib(float64(end)), 0), num(mib(float64(start)), 0)))
	}
	return okClause(name, fmt.Sprintf("%s MiB at the start, %s MiB at the end, %s MiB added",
		num(mib(float64(start)), 0), num(mib(float64(end)), 0), num(mib(float64(end-start)), 0)))
}

func (sc *stepCheck) r8Clauses() []stepClause {
	out := make([]stepClause, 0, len(loopSeries.crits)+1)
	for _, c := range loopSeries.crits {
		pc := passCriteria[c]
		name := fmt.Sprintf("R8 (%s) %s", pc.id, pc.text)
		switch sc.step.verdicts[c] {
		case verdictOK:
			out = append(out, okClause(name, "pass: "+sc.critReading(c)))
		case verdictFail:
			out = append(out, failClause(name, "fail: "+sc.critReading(c)))
		default:
			if why, ok := sc.naByLoad(c); ok {
				out = append(out, naClause(name, why))
				continue
			}
			out = append(out, failClause(name, "no pass and no fail: "+sc.critReading(c)))
		}
	}
	return append(out, sc.voidClause(), sc.setAsideClause())
}

func (sc *stepCheck) naByLoad(c int) (string, bool) {
	s := sc.step.sum
	switch c {
	case critCommits:
		return "the step offered no write", s.Events.OfferedPerS == 0
	case critRequests:
		return "the step was given no read target", s.Requests.TargetPerS == 0
	case critDelivery:
		return "the step offered no write", s.Config.EventsPerS == 0 && s.Events.Offered == 0
	case critLost:
		return "the step ran no loop session", s.LoopSessions == nil
	}
	return "", false
}

type stepFileState uint8

const (
	filesUsable stepFileState = iota
	filesMarkedFailed
	filesNoCgroup
	filesNoRoles
	filesNoDispatch
)

func stepFiles(step *curveStep) stepFileState {
	switch {
	case step.failed:
		return filesMarkedFailed
	case step.cgroup == nil:
		return filesNoCgroup
	case len(step.cgroup.Roles) == 0:
		return filesNoRoles
	case !step.sampledDispatch():
		return filesNoDispatch
	default:
		return filesUsable
	}
}

func (sc *stepCheck) critReading(c int) string {
	s := sc.step.sum
	switch c {
	case critCommits:
		if s.Events.commitsUnread() {
			return "the run's commit rows were not read"
		}
		return fmt.Sprintf("committed %s/s of %s/s offered", num(s.Events.CommittedPerS, 2), num(s.Events.OfferedPerS, 2))
	case critRequests:
		ok2xx := 0.0
		if s.Requests.Sent > 0 {
			ok2xx = 100 * float64(s.Requests.OK2xx) / float64(s.Requests.Sent)
		}
		return fmt.Sprintf("sent %s/s of %s/s target, %s%% of them 2xx",
			num(s.Requests.SentPerS, 2), num(s.Requests.TargetPerS, 2), num(ok2xx, 2))
	case critDelivery:
		if s.Events.DeliveryMsFromArrival.N == 0 {
			return "no delivery latency measured"
		}
		return fmt.Sprintf("p99 from arrival %s ms over %s receipts",
			num(s.Events.DeliveryMsFromArrival.P99, 0), num(float64(s.Events.DeliveryMsFromArrival.N), 0))
	case critCPULimit:
		switch {
		case sc.step.cgroup == nil:
			return "the step has no cgroup.json"
		case !sc.step.sampledDispatch():
			return fmt.Sprintf("cgroup.json holds no %s role, so nothing read Dispatch's own container; it holds %s",
				dispatchRoleName, roleList(sc.step.cgroup))
		case len(sc.step.overLimit) > 0:
			return "over the limit: " + strings.Join(sc.step.overLimit, ", ")
		}
		return fmt.Sprintf("no container of the %d in cgroup.json reached %s of its limit",
			len(sc.step.cgroup.Roles), num(cpuLimitShare, 2))
	case critPool:
		r := s.Resources
		if r == nil || r.PoolAcquireGoroutines.N == 0 {
			return "the sampler measured no pool acquire waiter"
		}
		return fmt.Sprintf("pool acquire waiters p50 %s over %s samples",
			num(r.PoolAcquireGoroutines.P50, 0), num(float64(r.PoolAcquireGoroutines.N), 0))
	case critFailed:
		switch stepFiles(sc.step) {
		case filesMarkedFailed:
			return "the step failed: " + strings.Join(sc.step.failedKinds, ", ")
		case filesNoCgroup:
			return "the step has no cgroup.json"
		case filesNoRoles, filesNoDispatch:
			return fmt.Sprintf("cgroup.json holds no %s role; it holds %s", dispatchRoleName, roleList(sc.step.cgroup))
		}
		return fmt.Sprintf("no step-failed.json, and cgroup.json is there, not failed and holds the %s role", dispatchRoleName)
	case critLost:
		if len(sc.step.lostClasses) > 0 {
			return "classes that lost a notification: " + strings.Join(sc.step.lostClasses, ", ")
		}
		if len(s.Events.ByClass) == 0 {
			return "the step records no session class"
		}
		return fmt.Sprintf("no class of the %d in events.by_class lost one", len(s.Events.ByClass))
	case critCloudSQLCPU:
		if sc.step.cloudsql == nil {
			return "the step has no " + cloudsqlCPUFileName
		}
		return fmt.Sprintf("cores mean %s of %s vCPUs",
			num(sc.step.cloudsql.CoresMean, 2), num(sc.step.cloudsql.LimitCores, 0))
	}
	return ""
}

func (sc *stepCheck) voidClause() stepClause {
	const name = "R8 void rule: the load generator under 0.7 of its machine"
	if sc.step.void {
		return failClause(name, "void: "+sc.step.voidWhy)
	}
	role := sc.step.sum.Config.GeneratorRole
	share, _ := limitShare(sc.step.role(role))
	return okClause(name, fmt.Sprintf("%s at %s of its processors", role, num(share, 2)))
}

func (sc *stepCheck) setAsideClause() stepClause {
	name := fmt.Sprintf("R8 set-aside rule: every kind the step was to send recorded, and no second of the window over its schedule by more than %s", percent(overScheduleLimit))
	s := sc.step.sum
	switch {
	case s.SetAside != nil:
		return stepClause{name: name, reading: setAsideWord + ": " + s.SetAside.Why, verdict: clauseSetAside}
	case s.Pacing == nil:
		return failClause(name, "summary.json records no pacing, so nothing says the generator kept its schedule")
	}
	return okClause(name, fmt.Sprintf("requests most over schedule %s, events %s",
		overCell(s.Pacing.Requests.MaxOver, s.Pacing.Requests.MaxOverSecond), overCell(s.Pacing.Events.MaxOver, s.Pacing.Events.MaxOverSecond)))
}

func printStepCheck(w io.Writer, sc *stepCheck, clauses []stepClause) int {
	s := sc.step.sum
	fmt.Fprintf(w, "step %s: factor %s, %s s window after a %s s warm-up (%s)\n",
		sc.step.name, fmtFloat(sc.step.factor), num(s.Config.DurationS, 0), num(s.Config.WarmupS, 0), sc.dir)
	failed, na, aside := 0, 0, 0
	for _, c := range clauses {
		switch c.verdict {
		case clauseFail:
			failed++
		case clauseNA:
			na++
		case clauseSetAside:
			aside++
		}
		fmt.Fprintf(w, "%s: %s — %s\n", c.name, c.reading, c.verdict)
	}
	judged := len(clauses) - na - aside
	verdict := fmt.Sprintf("step-check %s: ", sc.step.name)
	if aside > 0 {
		verdict += "SET ASIDE, neither a pass nor a failure: the generator did not deliver the step's schedule; "
	}
	if failed == 0 {
		fmt.Fprintf(w, "%sno clause failed, %d passed, %d n/a\n", verdict, judged, na)
	} else {
		fmt.Fprintf(w, "%s%d of %d clauses failed, %d n/a\n", verdict, failed, judged, na)
	}
	return failed
}

func runStepCheck(args []string) error {
	fs := newCommandFlagSet("step-check", "", "")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen step-check <step dir>")
		_, _ = fmt.Fprintln(fs.Output(), "  One step directory judged against acceptance A3 of dispatch://INFRA-988: every offered")
		_, _ = fmt.Fprintf(fs.Output(), "  rate of R5, the unit starts and the unit sessions at once within %s of the step's own\n", percent(stepCheckTolerance))
		_, _ = fmt.Fprintf(fs.Output(), "  targets, no proposal past %d unit sessions, every measurement of R6 present, and a pass\n", unitCapPerProposal)
		_, _ = fmt.Fprintln(fs.Output(), "  or a fail for each criterion of R8.")
		_, _ = fmt.Fprintln(fs.Output(), "  Prints the step name, factor, window, warm-up and directory. Then it prints one line")
		_, _ = fmt.Fprintln(fs.Output(), "  per clause: <clause>: <reading> — ok|FAIL|n/a|set aside. A verdict line follows.")
		_, _ = fmt.Fprintln(fs.Output(), "  Exits 1 if any clause fails or the step is set aside.")
		_, _ = fmt.Fprintln(fs.Output(), "  A set-aside step is neither a pass nor a failure.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return fmt.Errorf("name one step directory")
	}
	sc, err := readStepCheck(fs.Arg(0))
	if err != nil {
		return err
	}
	clauses := sc.clauses()
	if failed := printStepCheck(os.Stdout, sc, clauses); failed > 0 {
		return fmt.Errorf("%d of %d clauses failed", failed, len(clauses))
	}
	if sc.step.setAside() {
		return fmt.Errorf("the step is set aside, neither a pass nor a failure: %s", sc.step.sum.SetAside.Why)
	}
	return nil
}
