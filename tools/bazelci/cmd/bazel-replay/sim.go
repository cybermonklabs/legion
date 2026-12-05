package main

import (
	"container/heap"
	"fmt"
	"hash/fnv"
	"math"
	"slices"
	"time"
)

// writePath is how a run's results reach the cache.
type writePath int

const (
	// pathCold is no cache: every run executes every target it requests.
	pathCold writePath = iota
	// pathUpload is the upload job: a run's results become readable when the run and its
	// upload end. The cache starts warm, with main's head at the window's start.
	pathUpload
	// pathPerTest is writes as each test ends: a result becomes readable when its test ends.
	pathPerTest
)

var pathNames = [...]string{pathCold: "cold", pathUpload: "upload job", pathPerTest: "writes as each test ends"}

func (p writePath) String() string { return pathNames[p] }

// Replay is what one replay reads.
type Replay struct {
	// Runs are the recorded runs, ordered by start; only the mapped ones are replayed.
	Runs  []Run
	Graph *Graph
	// Jobs are the shard and browser jobs, each with its fixed cost and cores.
	Jobs []Job
	// HeldBack are the targets a pull-request run does not request.
	HeldBack map[string]bool
	Times    Times
	// Changes is the changes job's seconds; Upload, the seconds from a run's end to its
	// upload's end.
	Changes, Upload float64
}

// RunResult is one run under one write path.
type RunResult struct {
	Run *Run
	// Wall is from the run's start to its last job's end; Runner, the runner-seconds of its
	// jobs, the changes job's included.
	Wall, Runner float64
	// TestSeconds is the seconds of the tests the run requests, what a cold run executes.
	TestSeconds float64
	// Executed is the seconds of the targets the run executed.
	Executed float64
	// RanAgain is, for a merge-group build, the seconds it executed of a target and shard that a
	// build ahead had begun to execute with the same key.
	RanAgain float64
	// Longest is the job that ended last.
	Longest string
}

// PathResult is the replay under one write path.
type PathResult struct {
	Path writePath
	// Runs has one entry per replayed run, in start order.
	Runs []RunResult
	// Executed is each requested target's executed seconds over every run.
	Executed []float64
}

// Result is a replay.
type Result struct {
	// Targets are the requested targets, in the plan's order.
	Targets []string
	Paths   [3]PathResult
	// Merged counts the merge-group builds whose head main took.
	Merged int
	// Skipped counts the runs with no tree, which no path replays.
	Skipped int
	// Untimed counts the requested targets the build events give no time for.
	Untimed int
	index   *readIndex
}

// Path returns the result under p.
func (r *Result) Path(p writePath) *PathResult { return &r.Paths[p] }

// Run returns run id's result, or nil.
func (p *PathResult) Run(id int64) *RunResult {
	for i := range p.Runs {
		if p.Runs[i].Run.ID == id {
			return &p.Runs[i]
		}
	}
	return nil
}

type unit struct {
	target, shard int32
	seconds       float64
	exclusive     bool
}

type key [2]uint64

type cacheKey struct {
	target, shard int32
	key           key
}

// Run replays the runs under each write path.
func (rp *Replay) Run() (*Result, error) {
	res := &Result{}
	pos := map[string]int32{}
	for _, j := range rp.Jobs {
		for _, t := range j.Targets {
			if _, dup := pos[t]; dup {
				return nil, fmt.Errorf("%s is in two jobs", t)
			}
			pos[t] = int32(len(res.Targets))
			res.Targets = append(res.Targets, t)
		}
	}
	x, err := rp.Graph.index(res.Targets)
	if err != nil {
		return nil, err
	}
	res.index = x
	units := make([][]unit, len(res.Targets))
	for i, t := range res.Targets {
		_, tags, _ := rp.Graph.Rule(t)
		exclusive := slices.Contains(tags, "exclusive")
		shards, ok := rp.Times[t]
		if !ok {
			res.Untimed++
			shards = []float64{0}
		}
		for s, secs := range shards {
			units[i] = append(units[i], unit{target: int32(i), shard: int32(s + 1), seconds: secs, exclusive: exclusive})
		}
	}
	var runs []*Run
	for i := range rp.Runs {
		r := &rp.Runs[i]
		if r.Event == eventMergeGroup && r.Merged {
			res.Merged++
		}
		if !r.Mapped {
			res.Skipped++
			continue
		}
		runs = append(runs, r)
	}
	k := &keyer{index: x, n: len(res.Targets), bases: map[*Tree][]key{}}
	for _, p := range []writePath{pathCold, pathUpload, pathPerTest} {
		s := &sim{rp: rp, path: p, keyer: k, pos: pos, units: units, cache: map[cacheKey]float64{}, firstMG: map[cacheKey]float64{}}
		res.Paths[p] = s.run(runs, len(res.Targets))
	}
	return res, nil
}

// requested returns the targets run r requests: a merge-group build every one, a pull-request
// run every one but the held-back suites'.
func (rp *Replay) requested(r *Run) []string {
	var out []string
	for _, j := range rp.Jobs {
		for _, t := range j.Targets {
			if r.Event == eventPullRequest && rp.HeldBack[t] {
				continue
			}
			out = append(out, t)
		}
	}
	return out
}

type sim struct {
	rp    *Replay
	path  writePath
	keyer *keyer
	pos   map[string]int32
	units [][]unit
	// cache holds each written result and the time it becomes readable.
	cache map[cacheKey]float64
	// firstMG holds, for each result a merge-group build began to execute, the earliest start of
	// such a build.
	firstMG map[cacheKey]float64
	events  eventQueue
	seq     int
	out     PathResult
}

type jobRun struct {
	job *Job
	// units are the job's requested units (shared, see jobUnits); next is the first not taken.
	units []unit
	next  int
	// busy counts the workers running a unit; active, those not retired.
	busy, active int
	start, end   float64
}

type runState struct {
	run        *Run
	res        *RunResult
	start, cut float64
	// left counts the jobs not ended; lastEnd is the latest end so far.
	left    int
	lastEnd float64
	// keys are the requested targets' keys while the run runs.
	keys []key
	// pending are the results the upload job writes at the run's end.
	pending []cacheKey
	writes  bool
}

type event struct {
	t     float64
	done  bool
	seq   int
	run   *runState
	job   *jobRun
	unit  unit
	ck    cacheKey
	began float64
	cut   bool
	again bool
}

type eventQueue []*event

func (q eventQueue) Len() int { return len(q) }
func (q eventQueue) Less(i, j int) bool {
	a, b := q[i], q[j]
	if a.t != b.t {
		return a.t < b.t
	}
	if a.done != b.done {
		return a.done
	}
	return a.seq < b.seq
}
func (q eventQueue) Swap(i, j int) { q[i], q[j] = q[j], q[i] }
func (q *eventQueue) Push(x any)   { *q = append(*q, x.(*event)) }
func (q *eventQueue) Pop() any {
	old := *q
	e := old[len(old)-1]
	*q = old[:len(old)-1]
	return e
}

func (s *sim) push(e *event) {
	s.seq++
	e.seq = s.seq
	heap.Push(&s.events, e)
}

func seconds(t time.Time) float64 { return float64(t.UnixMilli()) / 1000 }

// jobUnits is a job's requested units for one kind of run: those of plain targets in the plan's
// order, then those tagged exclusive, which Bazel runs one at a time after the others. The runs of
// one event share them.
type jobUnits struct {
	job   *Job
	units []unit
}

// plan returns the jobs a run of event starts, and the seconds of the tests it requests.
func (s *sim) plan(event string) (jobs []jobUnits, testSeconds float64) {
	for ji := range s.rp.Jobs {
		job := &s.rp.Jobs[ji]
		var plain, exclusive []unit
		for _, t := range job.Targets {
			if event == eventPullRequest && s.rp.HeldBack[t] {
				continue
			}
			for _, u := range s.units[s.pos[t]] {
				testSeconds += u.seconds
				if u.exclusive {
					exclusive = append(exclusive, u)
				} else {
					plain = append(plain, u)
				}
			}
		}
		if units := append(plain, exclusive...); len(units) > 0 {
			jobs = append(jobs, jobUnits{job, units})
		}
	}
	return jobs, testSeconds
}

func (s *sim) run(runs []*Run, targets int) PathResult {
	s.out = PathResult{Path: s.path, Runs: make([]RunResult, len(runs)), Executed: make([]float64, targets)}
	type eventPlan struct {
		jobs        []jobUnits
		testSeconds float64
	}
	plans := map[string]eventPlan{}
	for _, ev := range []string{eventMergeGroup, eventPullRequest} {
		jobs, secs := s.plan(ev)
		plans[ev] = eventPlan{jobs, secs}
	}
	for i, r := range runs {
		rs := &runState{run: r, res: &s.out.Runs[i], start: seconds(r.Start), cut: math.Inf(1), writes: !r.Fork}
		rs.res.Run = r
		if r.Cancelled() {
			rs.cut = seconds(r.End)
		}
		rs.res.Runner = max(0, min(s.rp.Changes, rs.cut-rs.start))
		rs.lastEnd = rs.start + s.rp.Changes
		p := plans[r.Event]
		rs.res.TestSeconds = p.testSeconds
		for _, ju := range p.jobs {
			jr := &jobRun{job: ju.job, units: ju.units, start: rs.start + s.rp.Changes, active: max(ju.job.Cores, 1)}
			rs.left++
			for range jr.active {
				s.push(&event{t: jr.start + ju.job.Fixed, run: rs, job: jr})
			}
		}
		if rs.left == 0 {
			s.runEnded(rs)
		}
	}
	for s.events.Len() > 0 {
		e := heap.Pop(&s.events).(*event)
		if e.done {
			s.done(e)
		} else {
			s.pick(e)
		}
	}
	return s.out
}

// keyer computes the requested targets' keys in a run's tree. A target's key is the sum, over the
// files it reads whose content differs from the window's base, of a hash of the path and the
// content (each half modulo 2^64). Two trees that hold the same content in every file a target
// reads give it one key; the window's base gives it 0. It keeps each main commit's keys; a run's
// are its main commit's, with the difference of each of its own files added.
type keyer struct {
	index *readIndex
	n     int
	bases map[*Tree][]key
}

func fileHash(p, blob string) key {
	h := fnv.New128a()
	h.Write([]byte(p))
	h.Write([]byte{0})
	h.Write([]byte(blob))
	var sum [16]byte
	h.Sum(sum[:0])
	var d key
	for i := range 8 {
		d[0] = d[0]<<8 | uint64(sum[i])
		d[1] = d[1]<<8 | uint64(sum[8+i])
	}
	return d
}

// spread adds d to the key of each target that reads p.
func (k *keyer) spread(keys []key, p string, d key) {
	readers, global := k.index.readers(p)
	if global {
		for t := range keys {
			keys[t][0] += d[0]
			keys[t][1] += d[1]
		}
		return
	}
	for _, t := range readers {
		keys[t][0] += d[0]
		keys[t][1] += d[1]
	}
}

func (k *keyer) baseKeys(t *Tree) []key {
	if keys, ok := k.bases[t]; ok {
		return keys
	}
	keys := make([]key, k.n)
	for p, blob := range t.Files {
		k.spread(keys, p, fileHash(p, blob))
	}
	k.bases[t] = keys
	return keys
}

func (k *keyer) keys(r *Run) []key {
	keys := make([]key, k.n)
	if r.Base != nil {
		copy(keys, k.baseKeys(r.Base))
	}
	for p, blob := range r.Tree {
		if readers, global := k.index.readers(p); len(readers) == 0 && !global {
			continue
		}
		d := fileHash(p, blob)
		if r.Base != nil {
			if old, ok := r.Base.Files[p]; ok {
				o := fileHash(p, old)
				d[0] -= o[0]
				d[1] -= o[1]
			}
		}
		k.spread(keys, p, d)
	}
	return keys
}

func (s *sim) hit(ck cacheKey, t float64) bool {
	if s.path == pathCold {
		return false
	}
	if ck.key == (key{}) {
		return true
	}
	at, ok := s.cache[ck]
	return ok && at <= t
}

// pick gives the free worker of pick event e its job's next unit at e's time; on a miss, e
// becomes the unit's done event.
func (s *sim) pick(e *event) {
	rs, j, t := e.run, e.job, e.t
	for {
		if t >= rs.cut {
			s.retire(rs, j, rs.cut)
			return
		}
		if j.next >= len(j.units) {
			s.retire(rs, j, t)
			return
		}
		u := j.units[j.next]
		if u.exclusive && j.busy > 0 {
			// The worker still running a plain unit takes the exclusive ones when it ends.
			s.retire(rs, j, t)
			return
		}
		j.next++
		ck := cacheKey{target: u.target, shard: u.shard}
		if s.path != pathCold {
			if rs.keys == nil {
				rs.keys = s.keyer.keys(rs.run)
			}
			ck.key = rs.keys[u.target]
		}
		if s.hit(ck, t) {
			continue
		}
		*e = event{done: true, run: rs, job: j, unit: u, ck: ck, began: t, t: t + u.seconds}
		if rs.run.Event == eventMergeGroup && s.path != pathCold {
			first, ok := s.firstMG[ck]
			e.again = ok && first < rs.start
			if !ok || rs.start < first {
				s.firstMG[ck] = rs.start
			}
		}
		if e.t > rs.cut {
			e.t, e.cut = rs.cut, true
		}
		j.busy++
		s.push(e)
		return
	}
}

// done ends done event e's unit; e becomes its worker's next pick event.
func (s *sim) done(e *event) {
	rs, j := e.run, e.job
	j.busy--
	secs := e.t - e.began
	rs.res.Executed += secs
	s.out.Executed[e.unit.target] += secs
	if e.again {
		rs.res.RanAgain += secs
	}
	if !e.cut && rs.writes {
		switch s.path {
		case pathPerTest:
			s.write(e.ck, e.t)
		case pathUpload:
			rs.pending = append(rs.pending, e.ck)
		}
	}
	*e = event{t: e.t, run: rs, job: j}
	s.push(e)
}

func (s *sim) write(ck cacheKey, at float64) {
	if old, ok := s.cache[ck]; !ok || at < old {
		s.cache[ck] = at
	}
}

// retire stops a worker of job j at time t; the job ends with its last worker.
func (s *sim) retire(rs *runState, j *jobRun, t float64) {
	j.active--
	j.end = max(j.end, t)
	if j.active > 0 {
		return
	}
	rs.res.Runner += max(0, j.end-j.start)
	if j.end > rs.lastEnd || rs.res.Longest == "" {
		rs.res.Longest = j.job.Name
	}
	rs.lastEnd = max(rs.lastEnd, j.end)
	rs.left--
	if rs.left == 0 {
		s.runEnded(rs)
	}
}

func (s *sim) runEnded(rs *runState) {
	end := min(rs.lastEnd, max(rs.cut, rs.start))
	rs.res.Wall = end - rs.start
	if s.path == pathUpload {
		for _, ck := range rs.pending {
			s.write(ck, end+s.rp.Upload)
		}
	}
	rs.keys, rs.pending = nil, nil
}
