package eventidtest

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var walkProfile = newSQLWalkProfiler()

func init() {
	parserObserver = walkProfile.observeParser
}

type sqlwalkKey struct {
	side, kind string
}

func (k sqlwalkKey) name() string {
	if k.side == "" {
		return k.kind
	}
	return k.side + " " + k.kind
}

type sqlwalkPhase struct {
	Seconds float64 `json:"seconds"`
	Calls   int64   `json:"calls"`
	In      int64   `json:"in"`
	Out     int64   `json:"out"`
	Longest float64 `json:"longest_seconds"`
}

type sqlwalkFrame struct {
	key   sqlwalkKey
	in    int
	start time.Time
}

type sqlwalkRecord struct {
	Subtest            string                   `json:"subtest"`
	WallSeconds        float64                  `json:"wall_seconds"`
	Texts              int                      `json:"texts"`
	DistinctTexts      int                      `json:"distinct_texts"`
	TextBytes          int64                    `json:"text_bytes"`
	DuplicateTextBytes int64                    `json:"duplicate_text_bytes"`
	Events             int64                    `json:"profiler_events"`
	Counts             int64                    `json:"profiler_counts"`
	AllocBytes         uint64                   `json:"alloc_bytes"`
	Mallocs            uint64                   `json:"mallocs"`
	GCCycles           uint32                   `json:"gc_cycles"`
	GCPauseSeconds     float64                  `json:"gc_pause_seconds"`
	Phases             map[string]*sqlwalkPhase `json:"phases"`
	phases             map[sqlwalkKey]*sqlwalkPhase
	seen               map[string]bool
}

type sqlwalkCase struct {
	Test                     string                   `json:"test"`
	WallSeconds              float64                  `json:"wall_seconds"`
	SetupSeconds             float64                  `json:"setup_seconds"`
	GOMAXPROCS               int                      `json:"gomaxprocs"`
	NumCPU                   int                      `json:"num_cpu"`
	CPUProfile               string                   `json:"cpu_profile"`
	EventSeconds             float64                  `json:"seconds_per_profiler_event"`
	CountSeconds             float64                  `json:"seconds_per_profiler_count"`
	EstimatedOverheadSeconds float64                  `json:"estimated_overhead_seconds"`
	AllocBytes               uint64                   `json:"alloc_bytes"`
	GCCycles                 uint32                   `json:"gc_cycles"`
	GCPauseSeconds           float64                  `json:"gc_pause_seconds"`
	Totals                   map[string]*sqlwalkPhase `json:"totals"`
	Subtests                 []*sqlwalkRecord         `json:"subtests"`
}

type sqlwalkProfiler struct {
	mu        sync.Mutex
	active    atomic.Bool
	walker    atomic.Pointer[ParseCache]
	reference atomic.Pointer[ParseCache]
	base      string
	since     time.Time
	stack     []sqlwalkFrame
	record    *sqlwalkRecord
	records   []*sqlwalkRecord
	done      func(int)
}

func newSQLWalkProfiler() *sqlwalkProfiler {
	p := &sqlwalkProfiler{}
	p.done = p.leave
	return p
}

func sqlwalkNothing(int) {}

func (p *sqlwalkProfiler) observeParser(cache *ParseCache, kind string, in int) func(int) {
	if cache == nil || !p.active.Load() {
		return sqlwalkNothing
	}
	side := ""
	switch cache {
	case p.reference.Load():
		side = "reference"
	case p.walker.Load():
		side = "walker"
	default:
		return sqlwalkNothing
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.push(sqlwalkKey{side, kind}, in)
}

func (p *sqlwalkProfiler) enterBase(kind string, in int) func(int) {
	if !p.active.Load() {
		return sqlwalkNothing
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.push(sqlwalkKey{p.baseSide(), kind}, in)
}

func (p *sqlwalkProfiler) push(key sqlwalkKey, in int) func(int) {
	if p.record == nil {
		return sqlwalkNothing
	}
	now := time.Now()
	p.charge(now)
	p.stack = append(p.stack, sqlwalkFrame{key, in, now})
	p.record.Events++
	return p.done
}

func (p *sqlwalkProfiler) leave(out int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.record == nil || len(p.stack) == 0 {
		return
	}
	now := time.Now()
	p.charge(now)
	frame := p.stack[len(p.stack)-1]
	p.stack = p.stack[:len(p.stack)-1]
	phase := p.phase(frame.key)
	phase.Calls++
	phase.In += int64(frame.in)
	phase.Out += int64(out)
	phase.Longest = max(phase.Longest, now.Sub(frame.start).Seconds())
}

func (p *sqlwalkProfiler) count(kind string, n int) {
	if !p.active.Load() {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.record == nil {
		return
	}
	phase := p.phase(sqlwalkKey{p.baseSide(), kind})
	phase.Calls++
	phase.In += int64(n)
	p.record.Counts++
}

func (p *sqlwalkProfiler) at(base string) {
	if !p.active.Load() {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.record == nil {
		return
	}
	p.charge(time.Now())
	p.base = base
	p.phase(sqlwalkKey{"", base}).Calls++
}

func (p *sqlwalkProfiler) own(walker, reference *ParseCache, inputs []walkInput) {
	if !p.active.Load() {
		return
	}
	p.at("profiler")
	p.walker.Store(walker)
	p.reference.Store(reference)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.record == nil {
		return
	}
	for _, input := range inputs {
		p.record.Texts++
		p.record.TextBytes += int64(len(input.sql))
		if p.record.seen[input.sql] {
			p.record.DuplicateTextBytes += int64(len(input.sql))
			continue
		}
		p.record.seen[input.sql] = true
		p.record.DistinctTexts++
	}
}

func (p *sqlwalkProfiler) baseSide() string {
	switch p.base {
	case "reference walk":
		return "reference"
	case "walker walk", "walker named walk":
		return "walker"
	}
	return p.base
}

func (p *sqlwalkProfiler) charge(now time.Time) {
	key := sqlwalkKey{"", p.base}
	if len(p.stack) > 0 {
		key = p.stack[len(p.stack)-1].key
	}
	p.phase(key).Seconds += now.Sub(p.since).Seconds()
	p.since = now
}

func (p *sqlwalkProfiler) phase(key sqlwalkKey) *sqlwalkPhase {
	phase, ok := p.record.phases[key]
	if !ok {
		phase = &sqlwalkPhase{}
		p.record.phases[key] = phase
	}
	return phase
}

func (p *sqlwalkProfiler) subtest(t *testing.T) func() {
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	p.mu.Lock()
	p.record = &sqlwalkRecord{Subtest: t.Name(), phases: map[sqlwalkKey]*sqlwalkPhase{}, seen: map[string]bool{}}
	p.base = "setup"
	p.since = start
	p.stack = p.stack[:0]
	p.mu.Unlock()
	p.active.Store(true)
	pprof.SetGoroutineLabels(pprof.WithLabels(context.Background(), pprof.Labels("sqlwalk", t.Name())))
	return func() {
		end := time.Now()
		p.active.Store(false)
		p.walker.Store(nil)
		p.reference.Store(nil)
		pprof.SetGoroutineLabels(context.Background())
		var after runtime.MemStats
		runtime.ReadMemStats(&after)
		p.mu.Lock()
		p.charge(end)
		record := p.record
		p.record = nil
		p.stack = p.stack[:0]
		record.WallSeconds = end.Sub(start).Seconds()
		record.AllocBytes = after.TotalAlloc - before.TotalAlloc
		record.Mallocs = after.Mallocs - before.Mallocs
		record.GCCycles = after.NumGC - before.NumGC
		record.GCPauseSeconds = time.Duration(after.PauseTotalNs - before.PauseTotalNs).Seconds()
		record.Phases = make(map[string]*sqlwalkPhase, len(record.phases))
		for key, phase := range record.phases {
			record.Phases[key.name()] = phase
		}
		record.seen = nil
		p.records = append(p.records, record)
		p.mu.Unlock()
		line, err := json.Marshal(record)
		if err != nil {
			t.Logf("sqlwalk-profile: encode %s: %v", record.Subtest, err)
			return
		}
		t.Logf("sqlwalk-profile %s", line)
	}
}

func (p *sqlwalkProfiler) whole(t *testing.T) func() {
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	var cpu *os.File
	cpuPath := ""
	if dir == "" {
		t.Logf("sqlwalk-profile: TEST_UNDECLARED_OUTPUTS_DIR is unset, so no CPU profile is written")
	} else if file, err := os.Create(filepath.Join(dir, "sqlwalk.cpu.pprof")); err != nil {
		t.Logf("sqlwalk-profile: no CPU profile: %v", err)
	} else if err := pprof.StartCPUProfile(file); err != nil {
		t.Logf("sqlwalk-profile: no CPU profile: %v", err)
		_ = file.Close()
	} else {
		cpu = file
		cpuPath = file.Name()
	}
	pprof.SetGoroutineLabels(pprof.WithLabels(context.Background(), pprof.Labels("sqlwalk", t.Name()+" setup")))
	return func() {
		pprof.SetGoroutineLabels(context.Background())
		if cpu != nil {
			pprof.StopCPUProfile()
			if err := cpu.Close(); err != nil {
				t.Logf("sqlwalk-profile: close CPU profile: %v", err)
			}
		}
		end := time.Now()
		var after runtime.MemStats
		runtime.ReadMemStats(&after)
		event, count := sqlwalkCalibrate()
		p.mu.Lock()
		summary := sqlwalkCase{
			Test:           t.Name(),
			WallSeconds:    end.Sub(start).Seconds(),
			GOMAXPROCS:     runtime.GOMAXPROCS(0),
			NumCPU:         runtime.NumCPU(),
			CPUProfile:     cpuPath,
			EventSeconds:   event.Seconds(),
			CountSeconds:   count.Seconds(),
			AllocBytes:     after.TotalAlloc - before.TotalAlloc,
			GCCycles:       after.NumGC - before.NumGC,
			GCPauseSeconds: time.Duration(after.PauseTotalNs - before.PauseTotalNs).Seconds(),
			Totals:         map[string]*sqlwalkPhase{},
			Subtests:       p.records,
		}
		p.mu.Unlock()
		summary.SetupSeconds = summary.WallSeconds
		for _, record := range summary.Subtests {
			summary.SetupSeconds -= record.WallSeconds
			summary.EstimatedOverheadSeconds += float64(record.Events)*event.Seconds() + float64(record.Counts)*count.Seconds()
			for name, phase := range record.Phases {
				total, ok := summary.Totals[name]
				if !ok {
					total = &sqlwalkPhase{}
					summary.Totals[name] = total
				}
				total.Seconds += phase.Seconds
				total.Calls += phase.Calls
				total.In += phase.In
				total.Out += phase.Out
				total.Longest = max(total.Longest, phase.Longest)
			}
		}
		line, err := json.Marshal(summary)
		if err != nil {
			t.Logf("sqlwalk-profile: encode the case: %v", err)
			return
		}
		if dir != "" {
			if err := os.WriteFile(filepath.Join(dir, "sqlwalk.phases.json"), line, 0o644); err != nil {
				t.Logf("sqlwalk-profile: write phases: %v", err)
			}
		}
		t.Logf("sqlwalk-profile-case %s", line)
	}
}

func sqlwalkCalibrate() (event, count time.Duration) {
	const rounds = 200000
	probe := newSQLWalkProfiler()
	var cache ParseCache
	probe.walker.Store(&cache)
	probe.record = &sqlwalkRecord{phases: map[sqlwalkKey]*sqlwalkPhase{}, seen: map[string]bool{}}
	probe.base = "walker walk"
	probe.since = time.Now()
	probe.active.Store(true)
	start := time.Now()
	for range rounds {
		probe.observeParser(&cache, "calibration", 1)(1)
	}
	event = time.Since(start) / rounds
	start = time.Now()
	for range rounds {
		probe.count("calibration", 1)
	}
	count = time.Since(start) / rounds
	return event, count
}

func fullFieldCount(fields []fullJSONField) int {
	count := len(fields)
	for _, field := range fields {
		count += fullFieldCount(field.fields)
	}
	return count
}
