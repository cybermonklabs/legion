package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// stepData is one step directory's results.
type stepData struct {
	name string
	sum  summary
	meta *metaFile
	// cgroup is the directory's cgroup.json (loadgen cgroup-merge), nil without one.
	cgroup *cgroupFile
	// failed is set when the directory holds step-failed.json, and failedKinds are its reasons'
	// kinds.
	failed      bool
	failedKinds []string
}

func runTables(args []string) error {
	fs := flag.NewFlagSet("tables", flag.ExitOnError)
	out := fs.String("out", "", "TABLES.md path (default: <dir>/TABLES.md for one step directory, ./TABLES.md for several)")
	bin := fs.String("bin", filepath.Join(loadtestRoot(), "bin", "envoy-dispatch"), "Dispatch binary the profiles came from (omitted when absent)")
	tops := fs.Bool("tops", true, "write each step directory's pprof tops and goroutines.summary.txt")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: loadgen tables [-out TABLES.md] [-bin envoy-dispatch] [-tops=false] <step dir>...")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	dirs := fs.Args()
	if len(dirs) == 0 {
		fs.Usage()
		return fmt.Errorf("name at least one step directory")
	}
	var steps []stepData
	for _, dir := range dirs {
		st, err := readStep(dir)
		if err != nil {
			return err
		}
		steps = append(steps, st)
		if !*tops {
			continue
		}
		pprofTops(dir, *bin)
		if b, err := os.ReadFile(filepath.Join(dir, "goroutines.txt")); err == nil {
			text := goroutineSummary(st.name, string(b))
			if err := os.WriteFile(filepath.Join(dir, "goroutines.summary.txt"), []byte(text), 0o644); err != nil {
				return err
			}
		}
	}
	if *out == "" {
		*out = "TABLES.md"
		if len(dirs) == 1 {
			*out = filepath.Join(dirs[0], "TABLES.md")
		}
	}
	md := renderTables(steps)
	if err := os.WriteFile(*out, []byte(md), 0o644); err != nil {
		return err
	}
	fmt.Print(md)
	return nil
}

func readStep(dir string) (stepData, error) {
	st := stepData{name: filepath.Base(filepath.Clean(dir))}
	b, err := os.ReadFile(filepath.Join(dir, "summary.json"))
	if err != nil {
		return st, fmt.Errorf("step %s: %w", dir, err)
	}
	if err := json.Unmarshal(b, &st.sum); err != nil {
		return st, fmt.Errorf("step %s: summary.json: %w", dir, err)
	}
	if st.sum.Config.Step != "" {
		st.name = st.sum.Config.Step
	}
	st.meta = readMetaFile(dir)
	if st.cgroup, err = readCgroupFile(dir); err != nil {
		return st, err
	}
	st.failedKinds, st.failed = readFailedKinds(dir)
	return st, nil
}

// readMetaFile is the step directory's meta.json, nil when the directory holds none or it is not
// readable as one.
func readMetaFile(dir string) *metaFile {
	b, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		return nil
	}
	var m metaFile
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	return &m
}

// num formats x with d decimals and thousands separators.
func num(x float64, d int) string {
	if !finite(x) {
		return "-"
	}
	s := fmt.Sprintf("%.*f", d, math.Abs(x))
	whole, frac, _ := strings.Cut(s, ".")
	var b strings.Builder
	if x < 0 && strings.Trim(s, "0.") != "" {
		b.WriteByte('-')
	}
	for i, c := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if frac != "" {
		b.WriteString("." + frac)
	}
	return b.String()
}

// numPtr is num of *p, "-" for nil.
func numPtr(p *float64, d int) string {
	if p == nil {
		return "-"
	}
	return num(*p, d)
}

// pair renders "a / b" of a stat, or "-" when it holds no values.
func pair(s stat, a, b func(stat) float64, d int) string {
	if s.N == 0 {
		return "-"
	}
	return num(a(s), d) + " / " + num(b(s), d)
}

// triplet renders "a / b / c" of a stat, or "-" when it holds no values.
func triplet(s stat, a, b, c func(stat) float64, d int) string {
	if s.N == 0 {
		return "-"
	}
	return num(a(s), d) + " / " + num(b(s), d) + " / " + num(c(s), d)
}

func p50(s stat) float64  { return s.P50 }
func p95(s stat) float64  { return s.measuredP95() }
func p99(s stat) float64  { return s.P99 }
func smax(s stat) float64 { return s.Max }

// label is the step's name in a table row, marked setAsideMark when the step is set aside
// (summary.json set_aside), "(<names> exited)" when a stack process exited during the
// step, and failedMark when its directory holds step-failed.json.
func (s stepData) label() string {
	label := s.name
	if s.sum.SetAside != nil {
		label += " " + setAsideMark
	}
	if len(s.sum.StackExits) > 0 {
		names := make([]string, len(s.sum.StackExits))
		for i, x := range s.sum.StackExits {
			names[i] = x.Name
		}
		label += " (" + strings.Join(names, ", ") + " exited)"
	}
	if s.failed {
		label += " " + failedMark(s.failedKinds)
	}
	return label
}

// withFailedReads is label, marked "(1 failed read)" or "(<n> failed reads)" when n reads failed.
func withFailedReads(label string, failedReads int) string {
	switch failedReads {
	case 0:
		return label
	case 1:
		return label + " (1 failed read)"
	}
	return fmt.Sprintf("%s (%d failed reads)", label, failedReads)
}

// commitsUnreadMark marks the step, in a table with cells that depend on the run's commit rows,
// when public.loadtest_event_commits could not be read (events.commits_error).
const commitsUnreadMark = "(commit rows not read)"

// commitsLabel is the step's label in a table with cells that depend on the run's commit rows,
// marked commitsUnreadMark when they were not read.
func (s stepData) commitsLabel() string {
	if !s.sum.Events.commitsUnread() {
		return s.label()
	}
	return s.label() + " " + commitsUnreadMark
}

// commitCount is text, a cell of counts from the run's commit rows, or "-" when they were not read:
// then each count is 0 because nothing was read, not a measured 0. The latencies and the CPU per
// operation that come from the commit rows need no override: with no commit row they hold no value
// (pair shows "-"), and run.go nulls the CPU per operation.
func (s stepData) commitCount(text string) string {
	if s.sum.Events.commitsUnread() {
		return "-"
	}
	return text
}

// commitsUnreadNote defines commitsUnreadMark under a table, when a row has it: subject names the
// table's cells that depend on the commit rows, and verb is "show" or "shows" to agree with it.
func commitsUnreadNote(md *markdown, marked bool, subject, verb string) {
	if marked {
		md.line("\n%s: loadgen could not read the run's rows of public.loadtest_event_commits (summary.json `events.commits_error` says why: a database without commit-trigger.sql, or Postgres not reachable), so %s %s `-`, not a measured 0, and the step failed.",
			commitsUnreadMark, subject, verb)
	}
}

// markdown is TABLES.md as it is written.
type markdown struct {
	strings.Builder
}

func (m *markdown) line(format string, args ...any) { fmt.Fprintf(m, format+"\n", args...) }

func (m *markdown) row(cells ...string) { m.line("| %s |", strings.Join(cells, " | ")) }

func (m *markdown) header(cells ...string) {
	m.row(cells...)
	m.line("|%s", strings.Repeat("---|", len(cells)))
}

// emptyRow is a row of label, then "-" in each of the other columns.
func (m *markdown) emptyRow(label string, columns int) {
	cells := []string{label}
	for range columns - 1 {
		cells = append(cells, "-")
	}
	m.row(cells...)
}

func renderTables(steps []stepData) string {
	var md markdown
	md.line("# Load test tables\n")
	setAsideNote(&md, steps)
	md.line("One row per step. Latencies are ms over the measured window; cores are CPU-seconds per second.\n")
	eventsTable(&md, steps)
	pacingTable(&md, steps)
	populationsTable(&md, steps)
	kindsTable(&md, steps)
	resourcesTable(&md, steps)
	poolsTable(&md, steps)
	sessionDeliveryTable(&md, steps)
	commitOrderLockTable(&md, steps)
	liveTable(&md, steps)
	ungrantedTable(&md, steps)
	xidTable(&md, steps)
	xidHoldsTable(&md, steps)
	reconnectsTable(&md, steps)
	restartTable(&md, steps)
	mentionsTable(&md, steps)
	editorsTable(&md, steps)
	roomsTable(&md, steps)
	holdPartsTable(&md, steps)
	holdCheckTable(&md, steps)
	routesTable(&md, steps)
	recoveryTable(&md, steps)
	recoveryWindowsTable(&md, steps)
	replayTable(&md, steps)
	return md.String()
}

// refusalCells are the three cells of a refusalSummary: the refusal codes in refusalCodes' order,
// the connection failures (connect timeout / refused / reset / response timeout) and the refusal
// latency p50 / p99. Each is "-" in a summary.json that predates refusals.
func refusalCells(r refusalSummary) (codes, conn, ms string) {
	if r.Codes == nil {
		return "-", "-", "-"
	}
	counts := func(m map[string]int, keys []string) string {
		cells := make([]string, len(keys))
		for i, k := range keys {
			cells[i] = num(float64(m[k]), 0)
		}
		return strings.Join(cells, " / ")
	}
	return counts(r.Codes, refusalCodes), counts(r.ConnectionFailures, connFailureClasses), pair(r.RefusalMs, p50, p99, 0)
}

func eventsTable(md *markdown, steps []stepData) {
	md.line("## Events, delivery and requests\n")
	md.header("step", "start (UTC)", "sessions", "events/s target / offered / committed", "write errors non-2xx / transport",
		"write refusals OVERLOADED / DATABASE_BUSY / REQUEST_TIMEOUT / EDIT_QUEUE_FULL", "write connect timeout / refused / reset / response timeout",
		"write refusal ms p50 / p99",
		"delivery ms from arrival p50 / p99", "delivery ms from commit p50 / p99", "issue-topic receipts got / expected",
		"req/s target / sent", "req 2xx", "req ms p50 / p99",
		"req refusals OVERLOADED / DATABASE_BUSY / REQUEST_TIMEOUT / EDIT_QUEUE_FULL", "req connect timeout / refused / reset / response timeout",
		"req refusal ms p50 / p99", "requests dropped at the in-flight cap")
	below, exited, unread := false, false, false
	for _, s := range steps {
		c, e, q := s.sum.Config, s.sum.Events, s.sum.Requests
		start := "-"
		if s.meta != nil && !s.meta.WindowStart.IsZero() {
			start = s.meta.WindowStart.UTC().Format("2006-01-02 15:04:05")
		}
		unread = unread || e.commitsUnread()
		// The targets are the 1x rates times the schedule's time-weighted mean factor.
		mean := c.Schedule.meanFactor()
		events := "0"
		if c.EventsPerS > 0 {
			events = fmt.Sprintf("%s / %s / %s", num(c.EventsPerS*mean, 2), num(e.OfferedPerS, 2), s.commitCount(num(e.CommittedPerS, 2)))
		}
		receipts := s.commitCount(fmt.Sprintf("%s / %s", num(float64(e.IssueTopicReceipts), 0), num(float64(e.ExpectedIssueTopicReceipts), 0)))
		reqRate := "0"
		share := "-"
		if c.RequestsPerS > 0 {
			reqRate = num(c.RequestsPerS*mean, 1) + " / " + num(q.SentPerS, 1)
			if q.BelowTarget {
				reqRate += " (below 95%)"
				below = true
			}
		}
		if q.Sent > 0 {
			share = num(100*float64(q.OK2xx)/float64(q.Sent), 1) + "%"
		}
		if len(s.sum.StackExits) > 0 {
			exited = true
		}
		wCodes, wConn, wMs := refusalCells(e.Refusals)
		rCodes, rConn, rMs := refusalCells(q.Refusals)
		md.row(s.commitsLabel(), start, num(float64(c.Sessions), 0), events,
			fmt.Sprintf("%s / %s", num(float64(e.WriteErrors.Non2xx), 0), num(float64(e.WriteErrors.Transport), 0)),
			wCodes, wConn, wMs,
			pair(e.DeliveryMsFromArrival, p50, p99, 0), pair(e.DeliveryMsFromCommit, p50, p99, 0), receipts,
			reqRate, share, pair(q.LatencyMs, p50, p99, 0), rCodes, rConn, rMs, num(float64(q.DroppedInflightCap), 0))
	}
	if below {
		md.line("\n(below 95%%): the step sent fewer than 95%% of its target requests per second, so its request columns describe a lighter load than its name.")
	}
	if exited {
		md.line("\n(<process> exited): that stack process exited during the step (summary.json `stack_exits`), so the step failed and its row, in every table here, does not measure the load.")
	}
	failedNote(md, slices.ContainsFunc(steps, func(s stepData) bool { return s.failed }))
	commitsUnreadNote(md, unread, "the committed events/s, the delivery latencies from arrival and from commit, and the issue-topic receipts", "show")
}

// pacingTable is one row per step: what its generators sent against their schedule in the
// window, how late its latest arrival of each kind was, whether that set it aside (pacing.go),
// and the API listener's accept backlog and the box's TCP opens per second (accept.go). A
// summary.json from before these readings has none, and its cells are `-`.
func pacingTable(md *markdown, steps []stepData) {
	md.line("\n## Generator pacing and accept backlog\n")
	md.line("Sent is when the generator let an arrival go, scheduled when its schedule put it: an arrival counts in its scheduled second unless it was sent more than %s late, and then in the second it was sent. A second is judged against at least %d scheduled arrivals, and a step whose generator sent more than %s over a second's schedule in the window, or recorded nothing scheduled of a kind the step was to send, is set aside. Max lateness is the most any arrival the window's schedule held was sent after its time.\n",
		lateTolerance, minJudgedSchedule, percent(overScheduleLimit))
	md.header("step", "requests sent / scheduled", "requests most over schedule", "requests max lateness ms",
		"events sent / scheduled", "events most over schedule", "events max lateness ms",
		"set aside", "accept backlog max / limit", "seconds above half the limit", "opens max/s active / passive")
	var unmeasured []string
	for _, s := range steps {
		cells := []string{s.label()}
		if p := s.sum.Pacing; p != nil {
			cells = append(cells, p.Requests.sentCell(), overCell(p.Requests.MaxOver, p.Requests.MaxOverSecond), latenessCell(p.Requests.MaxLatenessMs),
				p.Events.sentCell(), overCell(p.Events.MaxOver, p.Events.MaxOverSecond), latenessCell(p.Events.MaxLatenessMs),
				s.sum.SetAside.cell())
		} else {
			cells = append(cells, "-", "-", "-", "-", "-", "-", "-")
		}
		a := s.sum.Accept
		cells = append(cells, a.backlogCell(), a.aboveHalfCell(), a.opensCell())
		md.row(cells...)
		if a == nil {
			continue
		}
		for _, why := range []string{a.BacklogError, a.LimitError, a.OpensError} {
			if why != "" {
				unmeasured = append(unmeasured, fmt.Sprintf("- %s: %s.", s.name, mdEscape(why)))
			}
		}
	}
	if len(unmeasured) > 0 {
		md.line("\nNot measured (summary.json `accept`), so the cells read `-` and not 0:\n")
		md.line("%s", strings.Join(unmeasured, "\n"))
	}
}

// populationsTable is one row per population of each step that drove two (summary.json
// `populations`): production's own load from seed.json beside the spec loop's from the loop
// seed, so the report shows what each carried at every factor. The step's own row in the table
// above counts the two together. It is absent when no step drove two populations.
func populationsTable(md *markdown, steps []stepData) {
	if !slices.ContainsFunc(steps, func(s stepData) bool { return len(s.sum.Populations) > 0 }) {
		return
	}
	md.line("\n## Each population of a two-population step\n")
	md.line("One row per population of a step that drove both (`loadgen run -seed` with `-loop-seed`): the baseline is production's own load, drawn from `seed.json` with its event mix and the production routes loadgen holds embedded, and the loop's is drawn from the loop seed with `-loop-event-mix` and `-route-mix`. The step's row in the table above counts the two together.\n")
	md.header("step", "population", "seed", "event mix", "events/s target / offered / committed",
		"write errors non-2xx / transport", "delivery ms from arrival p50 / p99",
		"issue-topic receipts got / expected", "req/s target / sent", "req 2xx", "req ms p50 / p99")
	unread := false
	for _, s := range steps {
		mean := s.sum.Config.Schedule.meanFactor()
		for _, p := range s.sum.Populations {
			unread = unread || p.Events.commitsUnread()
			events := "0"
			if p.EventsPerS > 0 {
				events = fmt.Sprintf("%s / %s / %s", num(p.EventsPerS*mean, 2), num(p.Events.OfferedPerS, 2), s.commitCount(num(p.Events.CommittedPerS, 2)))
			}
			reqRate := "0"
			share := "-"
			if p.RequestsPerS > 0 {
				reqRate = num(p.RequestsPerS*mean, 1) + " / " + num(p.Requests.SentPerS, 1)
			}
			if p.Requests.Sent > 0 {
				share = num(100*float64(p.Requests.OK2xx)/float64(p.Requests.Sent), 1) + "%"
			}
			md.row(s.commitsLabel(), p.Name, mdCell(p.Seed), mdCell(p.EventMix.Name), events,
				fmt.Sprintf("%s / %s", num(float64(p.Events.WriteErrors.Non2xx), 0), num(float64(p.Events.WriteErrors.Transport), 0)),
				pair(p.Events.DeliveryMsFromArrival, p50, p99, 0),
				s.commitCount(fmt.Sprintf("%s / %s", num(float64(p.Events.IssueTopicReceipts), 0), num(float64(p.Events.ExpectedIssueTopicReceipts), 0))),
				reqRate, share, pair(p.Requests.LatencyMs, p50, p99, 0))
		}
	}
	commitsUnreadNote(md, unread, "each population's committed events/s, its delivery latency from arrival and its issue-topic receipts", "show")
}

func kindsTable(md *markdown, steps []stepData) {
	md.line("\n## Write latency by kind\n")
	md.line("Write ms p50 / p99 over 2xx writes, then committed / offered.\n")
	cells := []string{"step"}
	for _, k := range eventKinds {
		cells = append(cells, k+" ms p50 / p99 (committed / offered)")
	}
	md.header(cells...)
	unread := false
	for _, s := range steps {
		unread = unread || s.sum.Events.commitsUnread()
		cells := []string{s.commitsLabel()}
		for _, k := range eventKinds {
			ks, ok := s.sum.Events.ByKind[k]
			if !ok || ks.Offered == 0 {
				cells = append(cells, "-")
				continue
			}
			committed := s.commitCount(num(float64(ks.Committed), 0))
			cells = append(cells, fmt.Sprintf("%s (%s / %s)", pair(ks.WriteMs, p50, p99, 0), committed, num(float64(ks.Offered), 0)))
		}
		md.row(cells...)
	}
	commitsUnreadNote(md, unread, "the committed counts of each kind", "show")
}

func resourcesTable(md *markdown, steps []stepData) {
	md.line("\n## Resources\n")
	// The working-set column exists only when a step holds cgroup.json.
	withCgroup := slices.ContainsFunc(steps, func(s stepData) bool { return s.cgroup != nil })
	columns := []string{"step", "Dispatch cores mean / peak 5 s", "Postgres cores", "listener cores", "NATS cores", "loadgen cores", "proxy cores",
		"box busy", "box busy before / gate", "Dispatch RSS max MiB"}
	if withCgroup {
		columns = append(columns, cgroupWorkingSetH)
	}
	md.header(append(columns, "heap live MiB p50 / max", "goroutines p50 / max",
		"goroutines waiting for a pool connection p50 / max", "Postgres connections max", "connections waiting on a lock p50",
		"Dispatch CPU-s per operation", podThrottledH)...)
	marked, unread, cgFailed, cgUnmeasured, memStats := false, false, false, false, false
	for _, s := range steps {
		unread = unread || s.sum.Events.commitsUnread()
		busyBefore := boxBusyBeforeCell(s.meta)
		label := s.commitsLabel()
		// With no sampler window every cell is "-" but box busy before / gate, which are meta.json's
		// readings, not the sampler's, and the cells that cgroup.json gives.
		dispatch, pgCores, listener, nats, loadgen, proxy, busy, rss := "-", "-", "-", "-", "-", "-", "-", "-"
		heap, goroutines, pool, pgMax, lockWait, perOp, throttled := "-", "-", "-", "-", "-", "-", "-"
		r := s.sum.Resources
		if r != nil {
			marked = marked || r.failedReads() > 0
			label = withFailedReads(label, r.failedReads())
			cores := func(name string, d int) string {
				v, ok := r.CPUCoresMean[name]
				if !ok {
					return "-"
				}
				return num(v, d)
			}
			if v, ok := r.CPUCoresMean["dispatch"]; ok {
				dispatch = num(v, 2) + " / " + num(r.CPUCoresPeak5s["dispatch"], 2)
			}
			pgCores, listener, nats, loadgen, proxy = cores("postgres", 2), cores("listener", 3), cores("nats", 3), cores("loadgen", 2), cores("proxy", 2)
			busy = num(100*r.SysBusyFrac, 0) + "%"
			if v, ok := r.RSSMiBMax["dispatch"]; ok {
				rss = num(v, 0)
			}
			goroutines, pool = pair(r.Goroutines, p50, smax, 0), pair(r.PoolAcquireGoroutines, p50, smax, 0)
			var old bool
			heap, old = heapCell(r)
			memStats = memStats || old
			if r.DispatchCPUSPerOp != nil {
				perOp = num(*r.DispatchCPUSPerOp, 4)
			}
			if st, ok := r.PGConnsByState["active|Lock"]; ok {
				lockWait = num(st.P50, 0)
			} else if r.PGConnsTotal.N > 0 {
				lockWait = "0"
			}
			if r.PGConnsTotal.N > 0 {
				pgMax = num(r.PGConnsTotal.Max, 0)
			}
			if r.CPUThrottledPeriods != nil && r.CPUThrottledMs != nil {
				throttled = num(float64(*r.CPUThrottledPeriods), 0) + " / " + num(*r.CPUThrottledMs, 0)
			}
		}
		workingSet := "-"
		if s.cgroup != nil {
			c := s.cgroup.resources()
			dispatch, pgCores, listener, nats, loadgen, workingSet = c.dispatch, c.postgres, c.listener, c.nats, c.loadgen, c.workingSet
			// The operations are the ones summary.json's figure counts: committed events and sent
			// requests, unknown when the commit rows were not read.
			ops := s.sum.Events.Committed + s.sum.Requests.Sent
			if (r == nil || r.DispatchCPUSPerOp == nil) && c.dispatchCPUS != nil && !s.sum.Events.commitsUnread() && ops > 0 {
				perOp = num(*c.dispatchCPUS/float64(ops), 4)
			}
			cgFailed = cgFailed || c.failed
			cgUnmeasured = cgUnmeasured || len(c.unmeasured) > 0
			if m := c.mark(); m != "" {
				label += " " + m
			}
		}
		cells := []string{label, dispatch, pgCores, listener, nats, loadgen, proxy, busy, busyBefore, rss}
		if withCgroup {
			cells = append(cells, workingSet)
		}
		md.row(append(cells, heap, goroutines, pool, pgMax, lockWait, perOp, throttled)...)
	}
	failedReadsNote(md, marked, "the 5 s sampler's reads of pg_stat_activity (a failed connect included) and of Dispatch's goroutine and heap profiles",
		"`resources.pg_read_errors` and `resources.pprof_read_errors`")
	md.line("\nheap live: the in-use bytes of Dispatch's heap profile (`/debug/pprof/heap`), read every 15 s by a run given -heap-samples, and `-` in a run without it: a sampled estimate of the live heap, not runtime.MemStats HeapInuse.")
	md.line("\nbox busy before / gate: the box's busy share over 5 s just before the step (`meta.json` `box_busy_before`), then the reading of run-step.sh's quiet-box gate the step started on, at or under `LOADTEST_MAX_BUSY_BEFORE` (`box_busy_gate`); `-` for a reading not taken, as by a step run without the gate.")
	// Dispatch's own throttling on a cluster copy is the cluster sampler's; the note names
	// cgroup.json only in a table that holds one, as a table without it names no cgroup.
	dispatchThrottled := "the cluster sampler's `throttled_s`"
	if withCgroup {
		dispatchThrottled = "`cgroup.json`'s `throttled_s`"
	}
	md.line("\n%s: how often and how long CFS stopped the processes of the pod `loadgen run` ran in over the window, for passing that pod's CPU quota, from its `cpu.stat` at the window's start and end (`resources.cpu_throttled_periods`, `resources.cpu_throttled_ms`); `-` is a step that read no `cpu.stat`. On the local stack that pod is the server's too, and a pinned server is stopped with the rest of it, so a step whose cell is not 0 / 0 ran with its server throttled; on a cluster copy it is the runner pod alone, and Dispatch's throttling is %s.", podThrottledH, dispatchThrottled)
	if memStats {
		md.line("\n%s: the step ran before the sampler read the heap profile, so its heap cell is runtime.MemStats HeapInuse from `/debug/pprof/heap?debug=1` (summary.json `resources.heap_inuse_mib`), a different metric that is not comparable with a heap live cell.", memStatsHeapMark)
	}
	commitsUnreadNote(md, unread, "the Dispatch CPU-s per operation (its operations count the committed writes)", "shows")
	cgroupNotes(md, withCgroup, cgFailed, cgUnmeasured)
}

// podThrottledH is the Resources table's column of the CFS throttling of the pod loadgen run ran
// in, over the window.
const podThrottledH = "pod CPU throttled periods / ms"

// boxBusyBeforeCell is the Resources table's box busy before / gate cell: meta.json's
// box_busy_before, then box_busy_gate, the quiet-box gate's reading the step started on, each "-"
// when not read; "-" alone without meta.json or without either reading.
func boxBusyBeforeCell(m *metaFile) string {
	if m == nil || (m.BoxBusyBefore == nil && m.BoxBusyGate == nil) {
		return "-"
	}
	reading := func(v *float64) string {
		if v == nil {
			return "-"
		}
		return num(100**v, 0) + "%"
	}
	return reading(m.BoxBusyBefore) + " / " + reading(m.BoxBusyGate)
}

// memStatsHeapMark follows the heap cell of an older run's step, whose summary.json holds
// runtime.MemStats HeapInuse in place of the heap profile's in-use bytes.
const memStatsHeapMark = "(MemStats HeapInuse, older run)"

// heapCell is the Resources table's heap cell, p50 / max: the heap profile's in-use MiB, or, for
// an older run's summary (old), its MemStats HeapInuse followed by memStatsHeapMark.
func heapCell(r *resourcesSummary) (cell string, old bool) {
	if r.MemStatsHeapInuseMiB == nil {
		return pair(r.HeapLiveMiB, p50, smax, 0), false
	}
	cell = pair(*r.MemStatsHeapInuseMiB, p50, smax, 0)
	if cell == "-" {
		return cell, false
	}
	return cell + " " + memStatsHeapMark, true
}

// sessionDeliveryTable is how the sessions took their messages (the listener's relay of their
// consumers), the delivery latency from publish, the events lost, and what the listener and
// nats-server spent on it, early and late in the window.
func sessionDeliveryTable(md *markdown, steps []stepData) {
	md.line("\n## Session delivery, listener and NATS\n")
	md.header("step", "sessions on consumer / without one", "delivery ms from publish p50 / p99",
		"delivery ms from arrival p50 / p99", "issue-topic receipts lost", "relay frames / duplicates / redelivered",
		"listener cores first / last third", "listener RSS MiB first / last third (max)", "NATS cores first / last third",
		"NATS RSS MiB first / last third (max)", "ENVOY_NOTIFICATIONS consumers start / end (sessions registered)",
		"JetStream consumers max (server-wide)", "pull requests/s all / session", "JetStream API requests/s")
	unread := false
	for _, s := range steps {
		e, r := s.sum.Events, s.sum.Resources
		unread = unread || e.commitsUnread()
		sessions, frames := "-", "-"
		if d := s.sum.Sessions.Delivery; d != nil {
			sessions = fmt.Sprintf("%d / %d", d.ConsumerSessions, d.NoConsumerSessions+d.Unanswered)
			frames = fmt.Sprintf("%d / %d / %d", d.Frames, d.Duplicates, d.Redelivered)
		}
		lost := s.commitCount(num(float64(e.Missing), 0))
		trendCores, trendRSS := func(string) string { return "-" }, func(string) string { return "-" }
		consumers, pulls, api := "-", "-", "-"
		if r != nil {
			trendCores = func(name string) string {
				t, ok := r.Trends[name]
				if !ok {
					return "-"
				}
				return num(t.CoresFirstThird, 3) + " / " + num(t.CoresLastThird, 3)
			}
			trendRSS = func(name string) string {
				t, ok := r.Trends[name]
				if !ok {
					return "-"
				}
				return fmt.Sprintf("%s / %s (%s)", num(t.RSSMiBFirstThird, 0), num(t.RSSMiBLastThird, 0), num(r.RSSMiBMax[name], 0))
			}
			if r.JSConsumersMax != nil {
				consumers = num(*r.JSConsumersMax, 0)
			}
			if r.PullRequestsPerS != nil && r.SessionPullRequestsPerS != nil {
				pulls = num(*r.PullRequestsPerS, 1) + " / " + num(*r.SessionPullRequestsPerS, 1)
			}
			if r.JSAPIPerS != nil {
				api = num(*r.JSAPIPerS, 1)
			}
		}
		md.row(s.commitsLabel(), sessions, pair(e.DeliveryMsFromPublish, p50, p99, 0), pair(e.DeliveryMsFromArrival, p50, p99, 0), lost, frames,
			trendCores("listener"), trendRSS("listener"), trendCores("nats"), trendRSS("nats"),
			streamConsumersCell(s.sum.Sessions), consumers, pulls, api)
	}
	md.line("\nA relay frame is a session's receipt, and the delivery latency from publish is its receipt time minus the stream's store time of the event (the frame's `Envoy-Stored-At`). Lost is the expected issue-topic receipts minus those got. A step with any session without a consumer measured a path that delivers nothing to it.")
	md.line("\nThe two consumer columns count different things. `ENVOY_NOTIFICATIONS consumers start / end (sessions registered)` is that stream's own `consumer_count`, read before the sessions register and after the load, beside the sessions the step registered; `?` is a count the run did not get, never a measured 0. The step fails when the end count stands more than twice those sessions above the start count. `JetStream consumers max (server-wide)` is the `/jsz` count of every consumer the server holds, the key-value buckets' watchers among them.")
	commitsUnreadNote(md, unread, "the delivery latencies and the receipts lost", "show")
}

// streamConsumersCell is ENVOY_NOTIFICATIONS's consumer_count at the step's start and end with
// the sessions the step registered, the denominator the step's health rule uses
// (errStreamConsumers). A count the run did not get shows as "?", so a failed read is never read
// as a stream that held no consumer.
func streamConsumersCell(s sessionsSummary) string {
	count := func(n *int) string {
		if n == nil {
			return "?"
		}
		return num(float64(*n), 0)
	}
	return fmt.Sprintf("%s / %s (%s)", count(s.StreamConsumers.Start), count(s.StreamConsumers.End), num(float64(s.Registered), 0))
}

// failedReadsNote defines the failed-reads mark under a table, when a row has it: what names the
// reads that failed, saying what a failed read covers, and keys the summary.json keys that count
// the failures.
func failedReadsNote(md *markdown, marked bool, what, keys string) {
	if marked {
		md.line("\n(<n> failed reads), or (1 failed read): %s failed n times (summary.json %s); those reads enter no statistic, and a cell with no successful read shows `-`, not 0.", what, keys)
	}
}

func commitOrderLockTable(md *markdown, steps []stepData) {
	md.line("\n## Commit-order lock\n")
	md.line("Sampled every 20 ms from 20 s into the window to its end.\n")
	columns := []string{"step", "time held", "waiters p50 / max", "hold ms p50 / p90 / p99", "holds seen", "what the holder was doing (share of held samples)"}
	md.header(columns...)
	marked := false
	for _, s := range steps {
		l := s.sum.CommitOrderLock
		marked = marked || l.Errors > 0
		if l.Samples == 0 {
			md.emptyRow(withFailedReads(s.label(), l.Errors), len(columns))
			continue
		}
		holds := "-"
		if l.HoldMs.N > 0 {
			holds = fmt.Sprintf("%s / %s / %s", num(l.HoldMs.P50, 0), num(l.HoldMs.P90, 0), num(l.HoldMs.P99, 0))
		}
		var doing []string
		for i, d := range l.HolderDoing {
			if i == 4 {
				break
			}
			what := d.What
			if len(what) > 70 {
				what = what[:70]
			}
			doing = append(doing, fmt.Sprintf("%s %s%%", mdEscape(what), num(100*d.Share, 0)))
		}
		md.row(withFailedReads(s.label(), l.Errors), num(100*l.HeldFraction, 0)+"%", pair(l.Waiters, p50, smax, 0), holds, num(float64(l.HoldsObserved), 0), strings.Join(doing, "; "))
	}
	failedReadsNote(md, marked, "the probe's connect or read of pg_locks", "`commit_order_lock.errors`")
}

// liveTransport is the dashboard stream the step's streams ran on, from summary.json's
// config.dashboard (probeDashboard). A step of a run that wrote live.transport instead (ws, sse
// or none) is read from that field; a step of a run from before either has neither, and every
// one of those followed the live socket.
func (s stepData) liveTransport() string {
	if s.sum.Config.Dashboard != "" {
		return s.sum.Config.Dashboard
	}
	// An older run of this branch wrote live.transport instead: sse for the SSE endpoint, under
	// the name dashboardSSE carries; ws for the live socket; and none for a step with -live 0,
	// which opened no stream and reads here as the live socket, as a step with neither field does.
	if s.sum.Live.Transport == dashboardSSE {
		return dashboardSSE
	}
	return dashboardLive
}

func liveTable(md *markdown, steps []stepData) {
	md.line("\n## Delivery from sending, and live socket frames\n")
	md.line("NATS: every issue-topic receipt of a primary event. Live: the event frames of the dashboard streams that arrived in the window; from write response counts only the frames that carry the primary event of a committed in-window write with a 2xx status.\n")
	columns := []string{"step", "NATS delivery ms from sent p50 / p99", "live frame ms from created_at p50 / p99",
		"live frame ms from write response p50 / p99", "live frames", "live order violations"}
	// The transport is a column only where it is worth one: every step on the dashboard live
	// socket is the table as it was.
	named := slices.ContainsFunc(steps, func(s stepData) bool { return s.liveTransport() != dashboardLive })
	if named {
		columns = append(columns, "transport")
	}
	md.header(columns...)
	unread := false
	for _, s := range steps {
		live, e := s.sum.Live, s.sum.Events
		unread = unread || e.commitsUnread()
		cells := []string{s.commitsLabel(), pair(e.DeliveryMsFromSent, p50, p99, 0), pair(live.FrameMsFromCreatedAt, p50, p99, 0),
			pair(live.FrameMsFromWriteResponse, p50, p99, 0), num(float64(live.Frames), 0), num(float64(live.OrderViolations), 0)}
		if named {
			cells = append(cells, s.liveTransport())
		}
		md.row(cells...)
	}
	if named {
		md.line("\ntransport: how the step's dashboard streams followed the event feed. `%s`: the dashboard live socket, `GET /ws/live`. `%s`: the SSE endpoint `GET /api/v1/events`, which a Dispatch that serves no such socket is followed on instead. A step whose summary.json has no `config.dashboard` is read from the older `live.transport` (`sse` there is this `%s`, `ws` and `none` are `%s`), and a step with neither field reads `%s`.",
			dashboardLive, dashboardSSE, dashboardSSE, dashboardLive, dashboardLive)
	}
	commitsUnreadNote(md, unread, "the NATS delivery latencies from sent and the live frame latencies from write response (both take only committed writes' primary events)", "show")
}

func ungrantedTable(md *markdown, steps []stepData) {
	md.line("\n## Ungranted locks\n")
	md.line("Every ungranted heavyweight lock in pg_locks, sampled once a second from 20 s into the window to its end. Up to four locks per step, most samples with a waiter first.\n")
	columns := []string{"step", "samples with an ungranted lock", "locks waited for: type target mode, samples with a waiter, waiters p50 / max",
		"top waiter query → first blocker query (count), per lock"}
	md.header(columns...)
	marked := false
	for _, s := range steps {
		u := s.sum.UngrantedLocks
		marked = marked || u.Errors > 0
		if u.Samples == 0 {
			md.emptyRow(withFailedReads(s.label(), u.Errors), len(columns))
			continue
		}
		var locks, pairs []string
		for i, g := range u.Groups {
			if i == 4 {
				break
			}
			locks = append(locks, fmt.Sprintf("%s %s %s %s%%, %s / %s", mdCell(g.LockType), mdCell(g.Target), mdCell(g.Mode),
				num(100*g.ShareWithWaiter, 0), num(g.WaitersP50, 0), num(g.WaitersMax, 0)))
			top := "-"
			if len(g.TopPairs) > 0 {
				p := g.TopPairs[0]
				top = fmt.Sprintf("%s → %s (%s)", mdCell(p.WaiterQuery), mdCell(p.BlockerQuery), num(float64(p.Count), 0))
			}
			pairs = append(pairs, top)
		}
		lockText, pairText := "-", "-"
		if len(locks) > 0 {
			lockText, pairText = strings.Join(locks, "; "), strings.Join(pairs, "; ")
		}
		md.row(withFailedReads(s.label(), u.Errors), num(100*u.ShareWithAny, 0)+"%", lockText, pairText)
	}
	failedReadsNote(md, marked, "the sampler's connect or read of pg_locks", "`ungranted_locks.errors`")
}

func xidTable(md *markdown, steps []stepData) {
	md.line("\n## Transaction ids\n")
	md.header("step", "transaction ids per s")
	marked := false
	for _, s := range steps {
		r := s.sum.Resources
		switch {
		case r != nil && r.XIDsPerS != nil:
			md.row(s.label(), num(*r.XIDsPerS, 1))
		case r != nil && r.XIDReadError != "":
			// The probe makes one rate from its connect and two reads: a failure of any is one
			// failed read, which leaves no rate.
			marked = true
			md.emptyRow(withFailedReads(s.label(), 1), 2)
		default:
			md.emptyRow(s.label(), 2)
		}
	}
	if marked {
		md.line("\n(1 failed read): the probe's connect or one of its two reads failed; summary.json `resources.xid_read_error` holds the error.")
	}
}

func xidHoldsTable(md *markdown, steps []stepData) {
	md.line("\n## Transaction-id holds\n")
	md.line("Dispatch's transactions sampled in pg_stat_activity over the whole window, at the interval of each row (off: `-xact-interval 0`). ms p50 / p99 / max over the transactions seen holding a transaction id.\n")
	columns := []string{"step", "interval ms (samples/s)", "xid holders / committed events", "xid hold ms", "transaction ms",
		"idle in transaction with xid ms", "idle in transaction without xid ms", "longest xid holders: hold ms, last statement"}
	md.header(columns...)
	marked := false
	triple := func(s stat) string {
		if s.N == 0 {
			return "-"
		}
		return fmt.Sprintf("%s / %s / %s", num(s.P50, 0), num(s.P99, 0), num(s.Max, 0))
	}
	for _, s := range steps {
		x := s.sum.XIDHolds
		switch {
		case x == nil: // a summary.json from a loadgen without the sampler
			md.emptyRow(s.label(), len(columns))
			continue
		case x.IntervalMs == 0:
			cells := []string{s.label(), "off"}
			for range len(columns) - 2 {
				cells = append(cells, "-")
			}
			md.row(cells...)
			continue
		}
		marked = marked || x.Errors > 0
		if x.Samples == 0 {
			md.emptyRow(withFailedReads(s.label(), x.Errors), len(columns))
			continue
		}
		var longest []string
		for _, h := range x.LongestXIDHolders {
			longest = append(longest, fmt.Sprintf("%s %s", num(h.HoldMs, 0), mdCell(h.Query)))
		}
		longestText := "-"
		if len(longest) > 0 {
			longestText = strings.Join(longest, "; ")
		}
		md.row(withFailedReads(s.label(), x.Errors), fmt.Sprintf("%s (%s)", num(x.IntervalMs, 0), num(x.SamplesPerS, 0)),
			num(float64(x.XIDHolders), 0)+" / "+num(float64(x.CommittedEvents), 0), triple(x.XIDHoldMs), triple(x.XactMs),
			triple(x.IdleInXactWithXIDMs), triple(x.IdleInXactNoXIDMs), longestText)
	}
	failedReadsNote(md, marked, "the sampler's read of pg_stat_activity", "`xid_holds.errors`")
}

func editorsTable(md *markdown, steps []stepData) {
	md.line("\n## Editors\n")
	md.line("Browser editors on document websockets. Updates, latencies and markers count the updates scheduled in the window; connects, connect failures and closes count the whole step. Relay: one editor's send to another editor's receipt of that update on the same document. Durable: send to the commit of the marker's row in doc_updates.\n")
	columns := []string{"step", "editors on documents (with one editor)", "updates/s target / sent", "updates sent / acknowledged / refused",
		"updates not sent", "relay ms p50 / p95 / p99", "durable ms p50 / p99 / max (found / markers)", "connects / connect failures", "closes by code"}
	md.header(columns...)
	var single, notes []string
	// counted is a count map as "<total> (<key> <n>, ...)", most frequent first, or "0".
	counted := func(m map[string]int) string {
		total := 0
		var parts []string
		for _, kv := range byCount(m) {
			total += kv.v
			parts = append(parts, fmt.Sprintf("%s %s", mdCell(kv.k), num(float64(kv.v), 0)))
		}
		if total == 0 {
			return "0"
		}
		return num(float64(total), 0) + " (" + strings.Join(parts, ", ") + ")"
	}
	for _, s := range steps {
		e := s.sum.Editors
		if e == nil {
			md.emptyRow(s.label(), len(columns))
			continue
		}
		if len(e.SingleEditorDocs) > 0 {
			single = append(single, fmt.Sprintf("%s: %s", s.label(), strings.Join(e.SingleEditorDocs, ", ")))
		}
		durable := "-"
		if e.DurableNote == "" {
			max := "-"
			if e.DurableMs.Count > 0 {
				max = num(e.DurableMs.Max, 0)
			}
			durable = fmt.Sprintf("%s / %s (%s / %s)", pair(e.DurableMs, p50, p99, 0), max, num(float64(e.MarkersFound), 0), num(float64(e.Markers), 0))
		} else {
			notes = append(notes, fmt.Sprintf("%s: durable latency %s", s.label(), e.DurableNote))
		}
		var closes []string
		for _, kv := range byCount(e.Closes) {
			closes = append(closes, fmt.Sprintf("%s: %s", mdCell(kv.k), num(float64(kv.v), 0)))
		}
		closeText := "0"
		if len(closes) > 0 {
			closeText = strings.Join(closes, "; ")
		}
		md.row(s.label(), fmt.Sprintf("%s on %s (%s)", num(float64(e.Editors), 0), num(float64(e.Docs), 0), num(float64(len(e.SingleEditorDocs)), 0)),
			num(e.TargetPerS, 1)+" / "+num(e.SentPerS, 1),
			fmt.Sprintf("%s / %s / %s", num(float64(e.Sent), 0), num(float64(e.Acknowledged), 0), num(float64(e.Refused), 0)),
			counted(e.NotSent), triplet(e.RelayMs, p50, p95, p99, 0), durable,
			num(float64(e.Connects), 0)+" / "+counted(e.ConnectFailures), closeText)
	}
	if len(single) > 0 {
		md.line("\nDocuments with one editor, which have no relay latency: %s.", strings.Join(single, "; "))
	}
	for _, n := range notes {
		md.line("\n%s.", strings.TrimSuffix(n, "."))
	}
}

// holdParts are the store wait's parts a build serves in dispatch_rooms.hold_ms, in order.
var holdParts = []string{"queued", "locked", "committed", "released", "held"}

// holdMs is the step's store wait parts (dispatch_rooms.hold_ms), nil on a build that serves none.
func (s stepData) holdMs() map[string]map[string]uint64 {
	if s.sum.Rooms == nil || s.sum.Rooms.Batches == nil {
		return nil
	}
	return s.sum.Rooms.Batches.HoldMs
}

// holdPartsTable is each part of the store wait (dispatch_rooms.hold_ms) in the window, on a build
// that serves them.
func holdPartsTable(md *markdown, steps []stepData) {
	served := false
	for _, s := range steps {
		served = served || s.holdMs() != nil
	}
	if !served {
		return
	}
	md.line("\n## Store wait parts\n")
	md.line("Each browser update a room append stored, from dispatch_rooms.hold_ms in the window: queued, from its classification to the start of the append that stored it; locked, from that start (or the classification, if later) to the answer of the append's opening pipeline (a room-appends connection, the document's advisory lock, begin, the gate's read); committed, from there to the commit's answer. Released: once per releaser wait that ends in a release, for the oldest held commit position it waited for, from the last commit that position waited for to the end of the wait (the positions let go with it add none). Held: once per held commit position let go, from the offer of its first message to its release. Each cell is p50 / p95 / p99 as the upper bound of the bucket it falls in (1, 2, 5, 10, 20, 50 ... 10,000 ms, then more), with the count.\n")
	columns := append([]string{"step"}, holdParts...)
	md.header(columns...)
	for _, s := range steps {
		parts := s.holdMs()
		if parts == nil {
			md.emptyRow(s.label(), len(columns))
			continue
		}
		cells := []string{s.label()}
		for _, part := range holdParts {
			cells = append(cells, holdPartText(parts[part]))
		}
		md.row(cells...)
	}
}

// holdPartText is one part's histogram as "p50 / p95 / p99 (n)", each the upper bound of the bucket
// the quantile falls in, "> 10,000" past the last; "-" for none.
func holdPartText(buckets map[string]uint64) string {
	n := holdCount(buckets)
	if n == 0 {
		return "-"
	}
	text := func(q float64) string { return holdBoundText(holdQuantile(buckets, q)) }
	return fmt.Sprintf("%s / %s / %s (%s)", text(0.50), text(0.95), text(0.99), num(float64(n), 0))
}

// holdCount is how many durations a part's histogram counted.
func holdCount(buckets map[string]uint64) (n uint64) {
	for _, count := range buckets {
		n += count
	}
	return n
}

// holdQuantile is the upper bound, in milliseconds, of the bucket of a part's histogram the q-th
// quantile falls in, +Inf past the last bound; NaN for a histogram that counted nothing.
func holdQuantile(buckets map[string]uint64, q float64) float64 {
	type bucket struct {
		upper float64
		count uint64
	}
	var all []bucket
	var n uint64
	for label, count := range buckets {
		upper := math.Inf(1)
		if label != "inf" {
			parsed, err := strconv.ParseFloat(label, 64)
			if err != nil {
				continue
			}
			upper = parsed
		}
		all = append(all, bucket{upper, count})
		n += count
	}
	if n == 0 {
		return math.NaN()
	}
	sort.Slice(all, func(i, j int) bool { return all[i].upper < all[j].upper })
	var cum uint64
	for _, b := range all {
		cum += b.count
		if float64(cum) >= q*float64(n) {
			return b.upper
		}
	}
	return all[len(all)-1].upper
}

// holdBoundText is a bucket's upper bound as a cell reads it: "> 10,000" past the last bound.
func holdBoundText(upper float64) string {
	if math.IsInf(upper, 1) {
		return "> 10,000"
	}
	return num(upper, 0)
}

// holdMinSentShare is the share of their target rate a step's editors must send for the hold check
// to pass it: under it the editors measured a fraction of the load, so a judgment it passes is
// UNKNOWN, while one it fails on what was measured is FAIL.
const holdMinSentShare = 0.9

// holdMinPairedMarkers is how many marker edits with both a delivery and a store wait a step needs
// to pass the delivery beyond the store: under it judgment 2 passed reads UNKNOWN, while one it
// fails on what was measured is FAIL.
const holdMinPairedMarkers = 1000

// holdCheckTable judges each step with editors on the hold check's three judgments: 1, the hold's
// own part (commit to release, dispatch_rooms.hold_ms "released") p95 at most 50 ms and p99 at
// most 200 ms; 2, for each marker edit, its delivery delay minus its own store wait
// (editorsSummary.DeliveryOverStoreMs) p95 at most 50 ms and p99 at most 200 ms; 3, delivery p95
// at most 500 ms and p99 at most 2 s, with the longest store wait under 10 s. Which step each
// judgment is read at is the check's (10x for the first two, 5x for the third); the table judges
// every step on all three. A floor - the editors' rate, judgment 2's paired markers, judgment 3's
// store wait, and judgments 2 and 3's markers never found whose delivery cannot be told - only
// keeps a judgment from passing: under it a pass reads UNKNOWN and a failure on what was measured
// reads FAIL. A marker delivered to an editor but never found fails judgments 2 and 3 (markerCheck).
// A judgment with nothing measured reads UNKNOWN.
func holdCheckTable(md *markdown, steps []stepData) {
	withEditors := false
	for _, s := range steps {
		withEditors = withEditors || s.sum.Editors != nil
	}
	if !withEditors {
		return
	}
	md.line("\n## Hold check\n")
	md.line("The hold check's judgments for each step with editors. 1: the hold's own part (Store wait parts, released) p95 at most 50 ms and p99 at most 200 ms, by the upper bound of each one's bucket. 2: for each marker edit, its delivery delay to another editor minus its own store wait (from its send to the commit of its row, which the durable probe reads), p95 at most 50 ms and p99 at most 200 ms over a step's paired markers. 3: delivery p95 at most 500 ms and p99 at most 2 s, and the longest store wait under 10 s. A step whose editors sent under %s of their target rate, judgment 2 under %s paired markers, judgment 3 with no store wait measured, and judgments 2 and 3 with a marker the probe never found whose delivery cannot be told cannot pass: a judgment that would pass reads UNKNOWN, and one that fails on what was measured reads FAIL. A marker delivered to another editor but never found fails judgments 2 and 3: an editor read an edit the store never held. A marker neither found nor delivered measures neither judgment; the cell counts it after the verdict. A judgment with nothing measured (no parts served, no paired marker, no delivery) reads UNKNOWN.\n", num(100*holdMinSentShare, 0)+"%", num(holdMinPairedMarkers, 0))
	columns := []string{"step", "editors sent of target", "1: hold's own part p95 ≤ 50, p99 ≤ 200 ms", "2: delivery − own store wait p95 ≤ 50, p99 ≤ 200 ms", "3: delivery p95 ≤ 500 ms, p99 ≤ 2 s, longest store wait < 10 s"}
	md.header(columns...)
	for _, s := range steps {
		e := s.sum.Editors
		if e == nil {
			continue
		}
		share := 0.0
		if e.TargetPerS > 0 {
			share = e.SentPerS / e.TargetPerS
		}
		sent := num(100*share, 0) + "%"
		// A floor only keeps a judgment from passing (holdCheckTable): the editors' rate holds for
		// every judgment of the step, and floors names the judgment's own.
		short := share < holdMinSentShare
		verdict := func(pass bool, detail string, floors ...string) string {
			if short {
				floors = append([]string{"editors sent " + sent + " of target"}, floors...)
			}
			switch {
			case pass && len(floors) > 0:
				return "UNKNOWN (" + strings.Join(floors, "; ") + ")"
			case pass:
				return "PASS (" + detail + ")"
			case short:
				return "FAIL (" + detail + "; editors sent " + sent + ")"
			}
			return "FAIL (" + detail + ")"
		}
		own := "UNKNOWN (no parts served)"
		if parts := s.holdMs(); parts != nil {
			released := parts["released"]
			if holdCount(released) == 0 {
				own = "UNKNOWN (no message held)"
			} else {
				p95, p99 := holdQuantile(released, 0.95), holdQuantile(released, 0.99)
				own = verdict(p95 <= 50 && p99 <= 200, "≤ "+holdBoundText(p95)+" / ≤ "+holdBoundText(p99))
			}
		}
		failed, unfound, neither := markerCheck(e)
		relative := "UNKNOWN (no paired markers)"
		if over, paired := e.DeliveryOverStoreMs, e.PairedMarkers; paired > 0 {
			floors := slices.Clone(unfound)
			if paired < holdMinPairedMarkers {
				floors = append(floors, num(float64(paired), 0)+" paired markers")
			}
			// A summary.json written before stats held a p95 has none for it: what was measured
			// can still fail the judgment, but it cannot pass.
			if over.noP95 {
				floors = append(floors, "p95 not recorded")
			}
			relative = verdict((over.noP95 || over.P95 <= 50) && over.P99 <= 200 && failed == "", num(over.measuredP95(), 0)+" / "+num(over.P99, 0)+" ("+num(float64(paired), 0)+")"+failed, floors...)
		} else if failed != "" {
			relative = verdict(false, "no paired markers"+failed)
		}
		relative += neither
		relayPass := (e.RelayMs.noP95 || e.RelayMs.P95 <= 500) && e.RelayMs.P99 <= 2000
		relay := num(e.RelayMs.measuredP95(), 0) + " / " + num(e.RelayMs.P99, 0)
		var relayFloor []string
		if e.RelayMs.noP95 {
			relayFloor = []string{"delivery p95 not recorded"}
		}
		var absolute string
		switch {
		case e.RelayMs.N == 0:
			// The delivery limits are unmeasured, but a store wait at or past 10 s fails the
			// judgment on its own.
			absolute = "UNKNOWN (no delivery measured)"
			if e.MarkersFound > 0 && e.DurableMs.Max >= 10000 {
				absolute = verdict(false, "no delivery measured, store max "+num(e.DurableMs.Max, 0))
			}
		case e.MarkersFound == 0:
			absolute = verdict(relayPass && failed == "", relay+", store not measured"+failed, append([]string{"no store wait measured"}, relayFloor...)...)
		default:
			absolute = verdict(relayPass && e.DurableMs.Max < 10000 && failed == "", relay+", store max "+num(e.DurableMs.Max, 0)+failed, append(slices.Clone(unfound), relayFloor...)...)
		}
		absolute += neither
		md.row(s.label(), sent, own, relative, absolute)
	}
}

// markerCheck reads, for judgments 2 and 3, the markers the probe never found by their delivery
// (editorsSummary.MarkerDeliveries). failed is "; <n> markers delivered, never stored" when an
// editor received one: an editor received an edit Postgres never stored, and both judgments fail.
// unfound floors them for markers whose delivery cannot be told, and for markers not found that
// the summary gives no delivery (one written before deliveries were recorded). neither is ", <n>
// markers neither stored nor delivered": such a marker measures no delivery beyond the store and
// floors nothing, and the cell prints its count. Each is empty when it counts nothing.
func markerCheck(e *editorsSummary) (failed string, unfound []string, neither string) {
	markers := func(n int) string {
		if n == 1 {
			return "1 marker"
		}
		return num(float64(n), 0) + " markers"
	}
	if n := e.MarkersDeliveredNotFound; n > 0 {
		failed = "; " + markers(n) + " delivered, never stored"
	}
	if n := e.MarkersDeliveryUnknownNotFound; n > 0 {
		unfound = append(unfound, markers(n)+" not found, delivery not told")
	}
	told := e.MarkersDeliveredNotFound + e.MarkersDeliveryUnknownNotFound + e.MarkersNeitherStoredNorDelivered
	if n := e.Markers - e.MarkersFound - told; n > 0 {
		unfound = append(unfound, num(float64(n), 0)+" of "+num(float64(e.Markers), 0)+" markers not found, delivery not recorded")
	}
	if n := e.MarkersNeitherStoredNorDelivered; n > 0 {
		neither = ", " + markers(n) + " neither stored nor delivered"
	}
	return failed, unfound, neither
}

func roomsTable(md *markdown, steps []stepData) {
	md.line("\n## Document rooms\n")
	md.line("Round trips: the latency proxy's count of Dispatch's round trips (each Sync and simple Query) from the window's start to its end; room work names a room table or the document's advisory lock. Connections held by rooms: backends holding or waiting for a document advisory lock, or running a statement on doc_updates, every 100 ms in a step with editors. Batches: dispatch_rooms on /debug/vars. Versions: artifact_versions' growth, and the proxy's timing of its inserts.\n")
	columns := []string{"step", "round trips room / all", "room round trips per update", "connections held by rooms p50 / p99 / max",
		"shared-pool share", "append batches / updates / round trips", "batch sizes (updates: batches)", "artifact_versions KiB/s",
		"versions written", "version insert ms p50 / p99 (count, total ms)"}
	md.header(columns...)
	var notes []string
	marked := false
	for _, s := range steps {
		r := s.sum.Rooms
		if r == nil {
			md.emptyRow(s.label(), len(columns))
			continue
		}
		trips, perUpdate := "-", "-"
		if rt := r.RoundTrips; rt != nil {
			trips = num(float64(rt.Room), 0) + " / " + num(float64(rt.All), 0)
			if rt.RoomPerUpdate != nil {
				perUpdate = num(*rt.RoomPerUpdate, 2)
			}
			if rt.UnparsedConnections > 0 {
				notes = append(notes, fmt.Sprintf("%s: the proxy could not follow %s connections, whose round trips are not counted", s.label(), num(float64(rt.UnparsedConnections), 0)))
			}
		} else {
			notes = append(notes, fmt.Sprintf("%s: round trips not measured: %s", s.label(), r.RoundTripsNote))
		}
		// The room sampler's failed reads mark the row, as the other probes' tables do.
		failedReads := 0
		held, share := "-", "-"
		if c := r.Connections; c != nil {
			failedReads = c.Errors
			if c.Held.N > 0 {
				held = fmt.Sprintf("%s / %s / %s", num(c.Held.P50, 0), num(c.Held.P99, 0), num(c.Held.Max, 0))
				if c.SharedPoolShare != nil {
					share = num(100**c.SharedPoolShare, 0) + "%"
				}
			}
		}
		marked = marked || failedReads > 0
		batches, sizes := r.BatchesNote, r.BatchesNote
		if b := r.Batches; b != nil {
			batches = fmt.Sprintf("%s / %s / %s", num(float64(b.AppendBatches), 0), num(float64(b.AppendedUpdates), 0), num(float64(b.AppendRoundTrips), 0))
			sizes = batchSizesText(b.BatchSizes)
		}
		v := r.Versions
		kibPerS, written := "-", "-"
		if v.BytesPerS != nil {
			kibPerS = num(*v.BytesPerS/1024, 1)
		}
		if v.Written != nil {
			written = num(float64(*v.Written), 0)
		}
		if v.Note != "" {
			notes = append(notes, fmt.Sprintf("%s: artifact_versions not read: %s", s.label(), v.Note))
		}
		inserts := "-"
		if v.InsertCount != nil && v.InsertTotalMs != nil {
			inserts = fmt.Sprintf("%s (%s, %s)", pair(v.InsertMs, p50, p99, 1), num(float64(*v.InsertCount), 0), num(*v.InsertTotalMs, 0))
		}
		md.row(withFailedReads(s.label(), failedReads), trips, perUpdate, held, share, mdCell(batches), mdCell(sizes), kibPerS, written, inserts)
	}
	failedReadsNote(md, marked, "the room sampler's read of pg_locks and pg_stat_activity", "`rooms.connections.errors`")
	for _, n := range notes {
		md.line("\n%s.", strings.TrimSuffix(n, "."))
	}
}

func routesTable(md *markdown, steps []stepData) {
	md.line("\n## Requests by route\n")
	md.line("p50 / p99 ms (failures, non-2xx or transport, / count; then the refusals among the failures, by code, when there were any).\n")
	cells := []string{"route"}
	routes := map[string]bool{}
	for _, s := range steps {
		cells = append(cells, s.label())
		for name := range s.sum.Requests.Routes {
			routes[name] = true
		}
	}
	md.header(cells...)
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		cells := []string{mdEscape(name)}
		for _, s := range steps {
			r, ok := s.sum.Requests.Routes[name]
			if !ok {
				cells = append(cells, "-")
				continue
			}
			var refused []string
			for _, code := range refusalCodes {
				if n := r.Refusals[code]; n > 0 {
					refused = append(refused, code+" "+num(float64(n), 0))
				}
			}
			counts := num(float64(r.Failures), 0) + "/" + num(float64(r.Count), 0)
			if len(refused) > 0 {
				counts += "; " + strings.Join(refused, ", ")
			}
			cells = append(cells, fmt.Sprintf("%s (%s)", pair(r.LatencyMs, p50, p99, 0), counts))
		}
		md.row(cells...)
	}
}

// poolNames is the pools of a step's metrics in table order: requests first, then by name.
func poolNames(pools map[string]poolMetrics) []string {
	names := slices.Sorted(maps.Keys(pools))
	slices.SortStableFunc(names, func(a, b string) int {
		switch {
		case a == b:
			return 0
		case a == "requests":
			return -1
		case b == "requests":
			return 1
		}
		return 0
	})
	return names
}

// optNum is *v with d decimals, "-" when v is nil.
func optNum(v *float64, d int) string {
	if v == nil {
		return "-"
	}
	return num(*v, d)
}

// keyedPair is "m[a] / m[b]", each "-" when absent, or "-" alone when m is empty.
func keyedPair(m map[string]float64, a, b string, d int) string {
	if len(m) == 0 {
		return "-"
	}
	cell := func(k string) string {
		if v, ok := m[k]; ok {
			return num(v, d)
		}
		return "-"
	}
	return cell(a) + " / " + cell(b)
}

func poolsTable(md *markdown, steps []stepData) {
	md.line("\n## Pools and admission\n")
	md.line("From Dispatch's /metrics, scraped with each 5 s sample in the window: maxima over the samples, deltas from the first to the last. A step whose Dispatch serves no /metrics has every metrics sample skipped.\n")
	columns := []string{"step", "metrics samples scraped / skipped", "pool waiting max", "pool in use max", "pool acquire p99 ms",
		"checkouts per request", "HTTP queued max read / write", "HTTP in flight max read / write",
		"HTTP refused queue_full / wait_exceeded", "doc writer queued max", "settlements running / waiting max", "log records dropped"}
	md.header(columns...)
	for _, s := range steps {
		m := s.sum.Metrics
		scraped := num(float64(m.Scraped), 0) + " / " + num(float64(m.Skipped), 0)
		if m.Scraped == 0 {
			cells := []string{s.label(), scraped}
			for range len(columns) - 2 {
				cells = append(cells, "-")
			}
			md.row(cells...)
			continue
		}
		var waiting, inUse, acquire []string
		for _, p := range poolNames(m.Pools) {
			pm := m.Pools[p]
			waiting = append(waiting, p+" "+optNum(pm.WaitingMax, 0))
			inUse = append(inUse, p+" "+optNum(pm.InUseMax, 0))
			p99 := optNum(pm.AcquireP99Ms, 0)
			if pm.AcquireP99AboveMs != nil {
				p99 = ">" + num(*pm.AcquireP99AboveMs, 0)
			}
			acquire = append(acquire, p+" "+p99)
		}
		list := func(xs []string) string {
			if len(xs) == 0 {
				return "-"
			}
			return strings.Join(xs, ", ")
		}
		settlements := "-"
		if m.SettlementsRunningMax != nil || m.SettlementsWaitingMax != nil {
			settlements = optNum(m.SettlementsRunningMax, 0) + " / " + optNum(m.SettlementsWaitingMax, 0)
		}
		md.row(s.label(), scraped, list(waiting), list(inUse), list(acquire), optNum(m.CheckoutsPerRequest, 2),
			keyedPair(m.HTTPQueuedMax, "read", "write", 0), keyedPair(m.HTTPInFlightMax, "read", "write", 0),
			keyedPair(m.HTTPRefused, "queue_full", "wait_exceeded", 0), optNum(m.DocWriterQueuedMax, 0), settlements, optNum(m.LogDropped, 0))
	}
}

// factorText is a load factor as -schedule writes it.
func factorText(f float64) string { return fmt.Sprintf("%gx", f) }

func recoveryTable(md *markdown, steps []stepData) {
	md.line("\n## Recovery\n")
	md.line("The drop is the start of the last segment whose factor is lower than the preceding segment's. Recovery is the time from the drop to the first 10 s window from which every window in that segment is recovered (at least 99%% of requests 2xx, at least 95%% of offered events committed, request p99 at most 2x the reference).\n")
	columns := []string{"step", "schedule", "drop s into the window (factor before -> after)", "reference p99 ms (source)", "recovery s"}
	md.header(columns...)
	unread := false
	for _, s := range steps {
		r := s.sum.Recovery
		if r == nil {
			sched := "-"
			if len(s.sum.Config.Schedule) > 0 {
				sched = s.sum.Config.Schedule.String()
			}
			md.row(s.label(), sched, "-", "-", "-")
			continue
		}
		ref := "-"
		if r.RefP99Ms != nil {
			ref = num(*r.RefP99Ms, 0)
		}
		ref += " (" + r.RefSource + ")"
		// Whether a window recovered depends on its committed events, so with no commit row read
		// there is no verdict.
		label, recovered := s.label(), "not recovered"
		switch {
		case s.sum.Events.commitsUnread():
			label, recovered, unread = s.commitsLabel(), "-", true
		case len(r.Windows) == 0:
			recovered = "-"
		case r.RecoverySeconds != nil:
			recovered = num(*r.RecoverySeconds, 0)
		}
		md.row(label, r.Schedule, fmt.Sprintf("%s (%s -> %s)", num(r.DropS, 0), factorText(r.FactorBefore), factorText(r.FactorAfter)), ref, recovered)
	}
	commitsUnreadNote(md, unread, "the recovery seconds", "shows")
}

func recoveryWindowsTable(md *markdown, steps []stepData) {
	md.line("\n## Recovery windows\n")
	md.line("Each whole 10 s window from the drop to the end of that segment. Requests count by their start, events by their scheduled arrival.\n")
	columns := []string{"step", "s after the drop", "req success", "events committed / offered", "req p99 ms", "recovered"}
	md.header(columns...)
	unread := false
	for _, s := range steps {
		r := s.sum.Recovery
		if r == nil || len(r.Windows) == 0 {
			md.emptyRow(s.label(), len(columns))
			continue
		}
		if s.sum.Events.commitsUnread() {
			unread = true
		}
		for _, w := range r.Windows {
			success := "-"
			if w.Requests > 0 {
				success = num(100*float64(w.RequestsOK)/float64(w.Requests), 1) + "%"
			}
			p99 := "-"
			if w.ReqMs.N > 0 {
				p99 = num(w.ReqMs.P99, 0)
			}
			recovered := "no"
			if w.Recovered {
				recovered = "yes"
			}
			md.row(s.commitsLabel(), fmt.Sprintf("%s-%s", num(w.StartS, 0), num(w.StartS+r.WindowS, 0)), success,
				s.commitCount(num(float64(w.Committed), 0))+" / "+num(float64(w.Offered), 0), p99, s.commitCount(recovered))
		}
	}
	commitsUnreadNote(md, unread, "the committed events and whether the window recovered", "show")
}

// kib renders bytes as KiB.
func kib(bytes float64) string { return num(bytes/1024, 0) }

// scaled is st with every value divided by d, for a column in a larger unit.
func scaled(st stat, d float64) stat {
	return stat{N: st.N, P50: st.P50 / d, P90: st.P90 / d, P99: st.P99 / d, Max: st.Max / d}
}

// reconnectsTable is the live reconnects table: one row per step and reconnect kind.
func reconnectsTable(md *markdown, steps []stepData) {
	md.line("\n## Live reconnects\n")
	md.line("The reconnects of the resuming dashboard live sockets (-live-resume) whose dial started in the window, by the resume they subscribed with: all, last_id (the last event id received), stale (max(id) - %d, at the restart), no_id (none). Replayed: the frames at or below the event log's max(id) read just before the dial. A reconnect whose events_start says `replay_complete: false` refetches the dashboard's routes once.\n", staleBacklog)
	cells := []string{"step", "kind", "reconnects (complete)", "after restart", "failed attempts", "gap s p50 / max",
		"events_start ms p50 / max", "replayed frames per reconnect p50 / max", "replayed KiB per reconnect p50 / max",
		"replayed KiB total", "replay ms p50 / max", "refetches", "refetch requests (failures)", "refetch KiB", "refetch ms p50 / p99"}
	md.header(cells...)
	for _, s := range steps {
		r := s.sum.LiveReconnects
		if r == nil {
			md.emptyRow(s.label(), len(cells))
			continue
		}
		for _, kind := range append([]string{"all"}, reconnectKinds...) {
			g, ok := r.Groups[kind]
			if !ok && kind != "all" {
				continue
			}
			md.row(s.label(), kind, fmt.Sprintf("%s (%s)", num(float64(g.Reconnects), 0), num(float64(g.Complete), 0)),
				num(float64(g.AfterRestart), 0), num(float64(g.FailedAttempts), 0), pair(scaled(g.GapMs, 1000), p50, smax, 1),
				pair(g.StartMs, p50, smax, 0), pair(g.ReplayFrames, p50, smax, 0), pair(scaled(g.ReplayBytes, 1024), p50, smax, 0),
				kib(float64(g.ReplayBytesTotal)), pair(g.ReplayMs, p50, smax, 0), num(float64(g.Refetches), 0),
				fmt.Sprintf("%s (%s)", num(float64(g.RefetchRequests), 0), num(float64(g.RefetchFailures), 0)),
				kib(float64(g.RefetchBytes)), pair(g.RefetchMs, p50, p99, 0))
		}
	}
}

// restartTable is the restart table: one row per step.
func restartTable(md *markdown, steps []stepData) {
	md.line("\n## Restart\n")
	md.line("Dispatch restarted by stack.sh restart-dispatch at -restart-at into the window. CPU-seconds from the restart's start (Dispatch stopping) to 60 s after it, Dispatch's across its old and new pid; per 5 s from the restart's start.\n")
	cells := []string{"step", "restart at s", "restart s (stop to /healthz)", "pid old → new", "Dispatch CPU-s in 60 s",
		"Dispatch CPU-s per 5 s", "Postgres CPU-s in 60 s", "Postgres CPU-s per 5 s", "error"}
	md.header(cells...)
	for _, s := range steps {
		r := s.sum.Restart
		if r == nil {
			md.emptyRow(s.label(), len(cells))
			continue
		}
		opt := func(v *float64) string {
			if v == nil {
				return "-"
			}
			return num(*v, 2)
		}
		list := func(vs []float64) string {
			if len(vs) == 0 {
				return "-"
			}
			out := make([]string, len(vs))
			for i, v := range vs {
				out[i] = num(v, 2)
			}
			return strings.Join(out, " ")
		}
		errText := "-"
		if r.Error != "" {
			errText = mdCell(r.Error)
		}
		md.row(s.label(), num(r.AtS, 0), num(r.DurationS, 1), fmt.Sprintf("%d → %d", r.OldPID, r.NewPID),
			opt(r.DispatchCPUS), list(r.DispatchCPUSPer5s), opt(r.PostgresCPUS), list(r.PostgresCPUSPer5s), errText)
	}
}

// mentionsTable is the comment mentions table: one row per step.
func mentionsTable(md *markdown, steps []stepData) {
	md.line("\n## Comment mentions\n")
	md.line("Comment writes (comment, anchored, reply) with -mention-frac: write ms p50 / p99 over the 2xx ones, then 2xx / offered. Window: the writes scheduled in the window. After restart: the writes sent from the restart's start to 60 s after it.\n")
	cells := []string{"step", "mention share / sessions per comment", "window with mentions", "window without mentions",
		"after restart with mentions", "after restart without mentions"}
	md.header(cells...)
	group := func(g mentionGroup) string {
		if g.Offered == 0 {
			return "-"
		}
		return fmt.Sprintf("%s (%s / %s)", pair(g.WriteMs, p50, p99, 0), num(float64(g.OK2xx), 0), num(float64(g.Offered), 0))
	}
	for _, s := range steps {
		m := s.sum.CommentMentions
		if m == nil {
			md.emptyRow(s.label(), len(cells))
			continue
		}
		after := []string{"-", "-"}
		if m.AfterRestart != nil {
			after = []string{group(m.AfterRestart.With), group(m.AfterRestart.Without)}
		}
		md.row(s.label(), fmt.Sprintf("%s%% / %d", num(100*m.Frac, 0), m.PerComment), group(m.Window.With), group(m.Window.Without), after[0], after[1])
	}
}

// replayTable is one row per replay step (summary.json `replay`); absent when no step replayed.
func replayTable(md *markdown, steps []stepData) {
	var rows []stepData
	for _, s := range steps {
		if s.sum.Replay != nil {
			rows = append(rows, s)
		}
	}
	if len(rows) == 0 {
		return
	}
	md.line("\n## Replay\n")
	md.line("F is the rate factor, rho the read actions per write, U the share of diff versions re-sent as uploads. Cores at full rate are Dispatch's CPU-seconds over the window divided by the window and by F; idle-corrected takes Dispatch's cores over the 30 s before the window off first. Substitutes are anchored quotes / version contents the client could not take from the log.\n")
	md.header("step", "F", "rho", "U", "window s", "Dispatch CPU s", "cores at full rate", "idle-corrected", "saturated",
		"writes sent / planned", "failures", "substitutes quote / edit")
	opt := func(p *float64, d int) string {
		if p == nil {
			return "-"
		}
		return num(*p, d)
	}
	for _, s := range rows {
		r := s.sum.Replay
		sent, planned, failed := 0, 0, 0
		for _, w := range r.Writes {
			sent, planned, failed = sent+w.Sent, planned+w.Planned, failed+w.Failed
		}
		saturated := "no"
		if r.Saturated {
			saturated = "yes (" + strings.Join(r.SaturatedReasons, ", ") + ")"
		}
		md.row(s.label(), num(r.Inputs.RateFactor, 3), num(r.Inputs.ReadsPerWrite, 2), num(r.Inputs.UploadShare, 2), num(r.WindowS, 0),
			opt(r.DispatchCPUS, 1), opt(r.CoresFullRate, 2), opt(r.CoresFullRateIdleCorrected, 2), saturated,
			fmt.Sprintf("%s / %s", num(float64(sent), 0), num(float64(planned), 0)), num(float64(failed), 0),
			fmt.Sprintf("%s / %s", num(float64(r.Substitutes.Quote), 0), num(float64(r.Substitutes.Edit), 0)))
	}
}

// pprofTops writes cpu.top.txt, cpu.cum.txt and heap.top.txt beside each profile with go tool
// pprof. Go profiles carry their symbols, so the binary is passed only when it exists.
func pprofTops(dir, bin string) {
	runs := []struct {
		profile, out string
		args         []string
	}{
		{"cpu.pprof", "cpu.top.txt", []string{"-top", "-nodecount=40"}},
		{"cpu.pprof", "cpu.cum.txt", []string{"-top", "-cum", "-nodecount=80"}},
		{"heap.pprof", "heap.top.txt", []string{"-top", "-nodecount=40", "-sample_index=inuse_space"}},
	}
	for _, r := range runs {
		profile := filepath.Join(dir, r.profile)
		if fi, err := os.Stat(profile); err != nil || fi.Size() == 0 {
			continue
		}
		args := append([]string{"tool", "pprof"}, r.args...)
		if fi, err := os.Stat(bin); err == nil && !fi.IsDir() {
			args = append(args, bin)
		}
		args = append(args, profile)
		top, err := exec.Command("go", args...).Output()
		if err != nil {
			fmt.Fprintf(os.Stderr, "loadgen tables: go %s: %v\n", strings.Join(args, " "), err)
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, r.out), top, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "loadgen tables: %v\n", err)
		}
	}
}

var frameArgs = regexp.MustCompile(`\([^()]*\)$`)

// goroutineSummary summarizes a goroutine dump (/debug/pprof/goroutine?debug=2): the
// goroutines waiting for a shared-pool connection (pgx pool Acquire), those in
// events.(*Broker).Append (waiting for or holding the commit-order lock), other request and
// document goroutines, and the top states.
func goroutineSummary(step, dump string) string {
	const pkg = "github.com/sjawhar/envoy/internal/dispatch/"
	acq, lock, other, states := map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}
	total := 0
	for block := range strings.SplitSeq(dump, "\n\n") {
		lines := strings.Split(strings.TrimLeft(block, "\n"), "\n")
		hdr := lines[0]
		if !strings.HasPrefix(hdr, "goroutine ") {
			continue
		}
		total++
		state := "?"
		if _, rest, ok := strings.Cut(hdr, "["); ok {
			state, _, _ = strings.Cut(rest, ",")
			state = strings.TrimRight(state, "]:")
		}
		states[state]++
		var frames, mine []string
		for _, l := range lines[1:] {
			if strings.TrimSpace(l) == "" || strings.HasPrefix(l, "\t") {
				continue
			}
			f := frameArgs.ReplaceAllString(strings.TrimSpace(l), "")
			frames = append(frames, f)
			if strings.Contains(f, "sjawhar") {
				mine = append(mine, strings.ReplaceAll(f, pkg, ""))
			}
		}
		head := func(xs []string, from, to int) string {
			from, to = min(from, len(xs)), min(to, len(xs))
			return strings.Join(xs[from:to], " <- ")
		}
		joined := strings.Join(mine, " ")
		switch {
		case strings.Contains(block, "Pool[...]).Acquire"):
			acq[head(mine, 0, 4)]++
		case strings.Contains(joined, "events.(*Broker).Append"):
			lock["["+state+"] "+head(mine, 1, 4)]++
		case strings.Contains(joined, "api.") || strings.Contains(joined, "docs."):
			first := ""
			if len(frames) > 0 {
				first = frames[0]
				if len(first) > 45 {
					first = first[:45]
				}
			}
			other["["+state+"] "+first+" | "+head(mine, 0, 4)]++
		}
	}
	var b strings.Builder
	var top []string
	for i, kv := range byCount(states) {
		if i == 8 {
			break
		}
		top = append(top, fmt.Sprintf("%s %d", kv.k, kv.v))
	}
	fmt.Fprintf(&b, "# %s: %d goroutines; states: %s\n", step, total, strings.Join(top, ", "))
	section := func(title string, m map[string]int, limit int) {
		sum := 0
		for _, v := range m {
			sum += v
		}
		if title != "" {
			fmt.Fprintf(&b, "\n## %s: %d\n", title, sum)
		}
		for i, kv := range byCount(m) {
			if i == limit {
				break
			}
			fmt.Fprintf(&b, "%6d  %s\n", kv.v, kv.k)
		}
	}
	section("waiting for a shared-pool connection (puddle Acquire)", acq, 15)
	section("in events.(*Broker).Append (waiting for or holding the commit-order lock)", lock, 8)
	b.WriteString("\n## other request/document goroutines (top)\n")
	section("", other, 15)
	return b.String()
}

type countKV struct {
	k string
	v int
}

func byCount(m map[string]int) []countKV {
	out := make([]countKV, 0, len(m))
	for k, v := range m {
		out = append(out, countKV{k, v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].v > out[j].v || (out[i].v == out[j].v && out[i].k < out[j].k) })
	return out
}

// mdCell is s as text in a markdown table cell: on one line, its runs of white space (newlines
// included) collapsed to one space, "|" escaped, "(none)" when empty.
func mdCell(s string) string {
	if s = strings.Join(strings.Fields(s), " "); s == "" {
		return "(none)"
	}
	return mdEscape(s)
}

// mdEscape escapes "|" in s, so s stays inside one markdown table cell.
func mdEscape(s string) string { return strings.ReplaceAll(s, "|", `\|`) }

// batchSizesText is dispatch_rooms' batch-size histogram as "<updates>: <batches>" for each
// bucket that holds a batch, smallest bucket first; "0" when none does.
func batchSizesText(sizes map[string]uint64) string {
	lower := func(label string) int {
		n, _ := strconv.Atoi(strings.SplitN(label, "-", 2)[0])
		return n
	}
	labels := slices.SortedFunc(maps.Keys(sizes), func(a, b string) int { return lower(a) - lower(b) })
	var parts []string
	for _, label := range labels {
		if n := sizes[label]; n > 0 {
			parts = append(parts, label+": "+num(float64(n), 0))
		}
	}
	if len(parts) == 0 {
		return "0"
	}
	return strings.Join(parts, ", ")
}
