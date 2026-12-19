package envoyload

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

// The probe's paced clock (COUNTERS.md, "The probe and its stops (H11)"). The probe's observation
// build runs on a clocktest.Fake whose timers fire only when its control's /test/clock moves it, so
// the pacer moves it at the wall clock's pace: before the probe's first send it seeds the clock to
// the harness's wall clock, then every 100 ms it reads the clock, which must lie within 1 s of the
// wall clock, and moves it forward to the wall clock's reading, never back. Each read and each move
// has a one-second wall-clock deadline. A read outside the bound, or a call that fails, fails the
// pacer and ends it, which fails the run; a stop of the pacer (P4's, or the run's end) is none.
//
// A move waits for the timers it fires, a send and its answer among them, so the record keeps each
// call's request and answer times and the clock it answered: the times of the probe's lines,
// which are on its clock, meet the wall clock through it.
//
// A process generation starts with its sends paused, since the control has no setting that starts
// the probe paused: the probe's clock moves only through the control, so no send timer fires
// before the pause, which comes first. The probe's clock starts at the whole second its process
// starts in, and it arms its first send an interval later once its registrations have answered;
// the seed waits for that arm, so the send grid is the one the process's start set, which a caller
// times by starting the process at a moment of its choosing (ProbeGridStart), as P5 times each
// process it starts; the run's own first process has the grid of the moment the run started it.
// Then the seed, the first read, and the resume. P4 and each of P5's restarts stop and join the
// pacer before they kill the process, so no call reaches a process that is down, and start the
// next generation that way.

// The pacer's cadence, and its bound: the clock's largest offset from the wall clock at a read,
// and each call's deadline.
const (
	pacerInterval = 100 * time.Millisecond
	pacerBound    = time.Second
)

// The kinds of the pacer's calls: the read before the seed, which the bound does not hold, the
// seed, and each read and move after it.
const (
	pacerSeedRead = "seed_read"
	pacerSeed     = "seed"
	pacerRead     = "read"
	pacerMove     = "move"
)

// ProbeStarter starts the probe's observation build as process generation generation, from 1,
// and returns it once its control server is listening. ctx bounds the start and the generation's
// life in the paced probe. In a run it is ProbeStarterOf, on the run's probe control.
type ProbeStarter func(ctx context.Context, generation int) (*ProbeProcess, error)

// ProbePacerRecord is the pacer's record (testdata/comparison-v1.schema.json, $defs.probe.pacer):
// each generation, and the largest offset from the wall clock of any read the bound held, in
// seconds, null before the first.
type ProbePacerRecord struct {
	Generations    []PacerGeneration `json:"generations"`
	LargestOffsetS *float64          `json:"largest_offset_s"`
}

// PacerGeneration is one process generation's pacer: when its seed answered, the zero time where
// none did; its first read within the bound, which the sends resume after; when it stopped, null
// while it runs; what failed it, null where a stop ended it; and each of its calls in order.
type PacerGeneration struct {
	Generation  int         `json:"generation"`
	SeededAt    time.Time   `json:"seeded_at"`
	FirstReadAt *time.Time  `json:"first_read_at"`
	StoppedAt   *time.Time  `json:"stopped_at"`
	Failure     *string     `json:"failure"`
	Moves       []PacerMove `json:"moves"`
}

// PacerMove is one call of the pacer: its kind, when it was made and when it returned on the wall
// clock, the moment a seed or move set, the clock the probe answered, its offset from the wall
// clock at the answer in seconds (negative where the probe's clock is behind), and the error of
// one that failed.
type PacerMove struct {
	Kind       string     `json:"kind"`
	RequestAt  time.Time  `json:"request_at"`
	AnswerAt   *time.Time `json:"answer_at"`
	Target     *time.Time `json:"target"`
	ClockAfter *time.Time `json:"clock_after"`
	OffsetS    *float64   `json:"offset_s"`
	Error      *string    `json:"error"`
}

// ProbeStart is the start of a process generation: when its control was listening, the pause of
// its sends, the first send the probe armed, which sets its send grid, when its seed answered and
// the moment it set, its first read, and the resume of its sends.
type ProbeStart struct {
	Generation  int              `json:"generation"`
	StartedAt   time.Time        `json:"started_at"`
	Pause       ProbeControlCall `json:"pause"`
	FirstSendAt time.Time        `json:"first_send_at"`
	SeededAt    time.Time        `json:"seeded_at"`
	SeededTo    time.Time        `json:"seeded_to"`
	FirstReadAt time.Time        `json:"first_read_at"`
	Resume      ProbeControlCall `json:"resume"`
}

// ProbeEnd is P4's end of a process: when its pacer had stopped and joined, and the moment of its
// SIGKILL.
type ProbeEnd struct {
	PacerStoppedAt time.Time `json:"pacer_stopped_at"`
	KilledAt       time.Time `json:"killed_at"`
}

// PacedProbe is the run's probe: its current process, and the pacer of each process generation.
type PacedProbe struct {
	clock clock.Clock
	start ProbeStarter

	mu      sync.Mutex
	process *ProbeProcess
	ended   bool
	pacer   *pacer
	gens    []PacerGeneration
}

// pacer is one generation's loop: its generation's index in gens, its process's control, the
// cancel that stops it, done, closed once it has returned, and err, what failed it, set before
// done closes and nil where a stop ended it.
type pacer struct {
	index   int
	control *ProbeControlClient
	cancel  context.CancelFunc
	done    chan struct{}
	err     error
}

// StartPacedProbe starts the probe's first process generation (Restart's start) on the harness's
// wall clock clk, at the moment at, or at once where at is the zero time. ctx bounds the start and
// the pacer's life. It answers the PacedProbe also when the start fails after its process started,
// so the caller can end it and read the record.
func StartPacedProbe(ctx context.Context, clk clock.Clock, start ProbeStarter, at time.Time) (*PacedProbe, ProbeStart, error) {
	p := &PacedProbe{clock: clk, start: start}
	started, err := p.startGeneration(ctx, at)
	return p, started, err
}

// Current is the current process generation.
func (p *PacedProbe) Current() *ProbeProcess {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.process
}

// Done is closed once the current generation's pacer has returned: failed, or stopped.
func (p *PacedProbe) Done() <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pacer == nil {
		closed := make(chan struct{})
		close(closed)
		return closed
	}
	return p.pacer.done
}

// Err is what failed the current generation's pacer, nil while it runs and where a stop ended it.
func (p *PacedProbe) Err() error {
	p.mu.Lock()
	run := p.pacer
	p.mu.Unlock()
	if run == nil {
		return nil
	}
	select {
	case <-run.done:
		return run.err
	default:
		return nil
	}
}

// Stop stops the current generation's pacer and waits for it to return, at the run's end. The
// process runs on.
func (p *PacedProbe) Stop() { p.stopPacer() }

// End stops the current generation's pacer, waits for it to return, and then kills the process
// with SIGKILL: P4's end, after which no call reaches the process.
func (p *PacedProbe) End() (ProbeEnd, error) {
	stopped := p.stopPacer()
	p.mu.Lock()
	process := p.process
	p.ended = true
	p.mu.Unlock()
	end := ProbeEnd{PacerStoppedAt: stopped, KilledAt: p.clock.Now()}
	if process == nil {
		return end, errors.New("no process of the probe runs: its start failed")
	}
	err := process.Kill()
	process.Control.closeIdle()
	return end, err
}

// Restart starts the next process generation once End has ended the current one, or where none
// started, at the moment at, or at once where at is the zero time: the process starts, its sends
// pause, its clock is seeded to the wall clock once its first send is armed, a new pacer
// generation starts, and its sends resume after the pacer's first read within the bound. ctx
// bounds the start and the new pacer's life.
func (p *PacedProbe) Restart(ctx context.Context, at time.Time) (ProbeStart, error) {
	p.mu.Lock()
	runs := p.process != nil && !p.ended
	p.mu.Unlock()
	if runs {
		return ProbeStart{}, errors.New("the probe's process runs: End it before a restart")
	}
	return p.startGeneration(ctx, at)
}

// generation is the current process's generation, from 1, and 0 before any started.
func (p *PacedProbe) generation() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.gens)
}

// Record is the pacer's record as it stands: a copy that later calls leave alone.
func (p *PacedProbe) Record() ProbePacerRecord {
	p.mu.Lock()
	defer p.mu.Unlock()
	record := ProbePacerRecord{Generations: make([]PacerGeneration, 0, len(p.gens))}
	for _, g := range p.gens {
		g.Moves = slices.Clone(g.Moves)
		record.Generations = append(record.Generations, g)
		for _, move := range g.Moves {
			if move.Kind != pacerRead || move.OffsetS == nil {
				continue
			}
			if offset := math.Abs(*move.OffsetS); record.LargestOffsetS == nil || offset > *record.LargestOffsetS {
				record.LargestOffsetS = &offset
			}
		}
	}
	return record
}

// callsBetween counts the pacer's calls, of every generation, made after after and before before.
func (p *PacedProbe) callsBetween(after, before time.Time) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, g := range p.gens {
		for _, move := range g.Moves {
			if move.RequestAt.After(after) && move.RequestAt.Before(before) {
				n++
			}
		}
	}
	return n
}

// startGeneration starts a process generation at the moment at, or at once where at is the zero
// time: the process, the pause of its sends, the reads before the seed until the probe has armed
// its first send, the seed, the first read, the resume, and the pacer's loop.
func (p *PacedProbe) startGeneration(ctx context.Context, at time.Time) (ProbeStart, error) {
	p.mu.Lock()
	generation := len(p.gens) + 1
	p.mu.Unlock()
	started := ProbeStart{Generation: generation}
	if wait := at.Sub(p.clock.Now()); !at.IsZero() && wait > 0 {
		if err := p.clock.Sleep(ctx, wait); err != nil {
			return started, fmt.Errorf("start the probe's generation %d at %s: %w", generation, at, err)
		}
	}
	process, err := p.start(ctx, generation)
	if err != nil {
		return started, fmt.Errorf("start the probe's generation %d: %w", generation, err)
	}
	started.StartedAt = p.clock.Now()
	p.mu.Lock()
	p.process, p.ended, p.pacer = process, false, nil
	p.gens = append(p.gens, PacerGeneration{Generation: generation, Moves: []PacerMove{}})
	index := len(p.gens) - 1
	p.mu.Unlock()
	control := process.Control
	fail := func(err error) (ProbeStart, error) {
		err = fmt.Errorf("start the probe's generation %d: %w", generation, err)
		p.finish(index, err)
		return started, err
	}

	if started.Pause, err = controlCall(ctx, func(ctx context.Context) (ProbeControlCall, error) { return control.PauseSends(ctx, true) }); err != nil {
		return fail(err)
	}
	// The probe arms its first send, beyond its overdue scan a second on, once its registrations
	// have answered, on the clock its start set; the seed waits for that arm, so the send grid is
	// the start's.
	var before ProbeClock
	for {
		if _, before, err = p.call(ctx, index, control, pacerSeedRead, nil); err != nil {
			return fail(err)
		}
		if n := len(before.Armed); n > 0 && before.Armed[n-1].After(before.Now.Add(probeOverdueScan)) {
			started.FirstSendAt = before.Armed[n-1]
			break
		}
		if err := p.clock.Sleep(ctx, pacerInterval); err != nil {
			return fail(fmt.Errorf("the probe armed no first send: %w", err))
		}
	}
	target := p.clock.Now()
	if before.Now.After(target) {
		if ahead := before.Now.Sub(target); ahead > pacerBound {
			return fail(fmt.Errorf("the probe's clock reads %s, %s ahead of the wall clock: a seed would move it back", before.Now, ahead))
		}
		target = before.Now
	}
	seed, _, err := p.call(ctx, index, control, pacerSeed, &target)
	if err != nil {
		return fail(err)
	}
	started.SeededAt, started.SeededTo = *seed.AnswerAt, *seed.ClockAfter
	p.mu.Lock()
	p.gens[index].SeededAt = started.SeededAt
	p.mu.Unlock()
	first, _, err := p.call(ctx, index, control, pacerRead, nil)
	if err != nil {
		return fail(err)
	}
	started.FirstReadAt = *first.AnswerAt
	p.mu.Lock()
	p.gens[index].FirstReadAt = first.AnswerAt
	p.mu.Unlock()
	if started.Resume, err = controlCall(ctx, func(ctx context.Context) (ProbeControlCall, error) { return control.PauseSends(ctx, false) }); err != nil {
		return fail(err)
	}

	paceCtx, cancel := context.WithCancel(ctx)
	run := &pacer{index: index, control: control, cancel: cancel, done: make(chan struct{})}
	p.mu.Lock()
	p.pacer = run
	p.mu.Unlock()
	go p.pace(paceCtx, run)
	return started, nil
}

// pace is a generation's loop: every pacerInterval, a read within the bound and a move to the wall
// clock's reading, never back, until ctx ends or a call fails.
func (p *PacedProbe) pace(ctx context.Context, run *pacer) {
	defer close(run.done)
	for {
		timer := p.clock.NewTimer(pacerInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C():
		}
		_, read, err := p.call(ctx, run.index, run.control, pacerRead, nil)
		if err == nil {
			target := p.clock.Now()
			if !target.After(read.Now) {
				target = read.Now
			}
			_, _, err = p.call(ctx, run.index, run.control, pacerMove, &target)
		}
		if err != nil {
			// A call a stop cut short is the stop's, not a failure.
			if ctx.Err() == nil {
				run.err = err
				p.finish(run.index, err)
				run.cancel()
			}
			return
		}
	}
}

// finish records generation index's end at the wall clock's moment now, with err, what failed it,
// where it has none yet.
func (p *PacedProbe) finish(index int, err error) {
	at := p.clock.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	g := &p.gens[index]
	if g.StoppedAt == nil {
		g.StoppedAt = &at
	}
	if err != nil && g.Failure == nil {
		text := err.Error()
		g.Failure = &text
	}
}

// stopPacer stops the current generation's pacer, waits for it to return, and answers when its
// generation stopped.
func (p *PacedProbe) stopPacer() time.Time {
	p.mu.Lock()
	run := p.pacer
	p.mu.Unlock()
	if run == nil {
		return p.clock.Now()
	}
	run.cancel()
	<-run.done
	p.finish(run.index, nil)
	p.mu.Lock()
	defer p.mu.Unlock()
	return *p.gens[run.index].StoppedAt
}

// call makes one call of the pacer under its one-second deadline, a read where target is nil and
// else a set of the clock to target, records it in generation index and answers it with the clock
// the probe answered. A read after the seed fails where the clock it answered lies more than
// pacerBound from the wall clock at any moment between its request and its answer.
func (p *PacedProbe) call(ctx context.Context, index int, control *ProbeControlClient, kind string, target *time.Time) (PacerMove, ProbeClock, error) {
	ctx, cancel := context.WithTimeout(ctx, pacerBound)
	defer cancel()
	var read ProbeClock
	var call ProbeControlCall
	var err error
	if target == nil {
		read, call, err = control.ReadClock(ctx)
	} else {
		read, call, err = control.SetClock(ctx, *target)
	}
	move := PacerMove{Kind: kind, RequestAt: call.RequestAt, AnswerAt: &call.AnswerAt, Target: target}
	if err == nil {
		offset := read.Now.Sub(call.AnswerAt).Seconds()
		move.ClockAfter, move.OffsetS = &read.Now, &offset
		if kind == pacerRead && (read.Now.Sub(call.RequestAt) > pacerBound || call.AnswerAt.Sub(read.Now) > pacerBound) {
			err = fmt.Errorf("the probe's clock read %s between %s and %s on the wall clock, past the %s bound", read.Now, call.RequestAt, call.AnswerAt, pacerBound)
		}
	}
	if err != nil {
		text := err.Error()
		move.Error = &text
	}
	p.mu.Lock()
	p.gens[index].Moves = append(p.gens[index].Moves, move)
	p.mu.Unlock()
	return move, read, err
}
