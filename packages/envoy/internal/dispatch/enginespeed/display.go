package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	v8 "github.com/tommie/v8go"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

func init() { v8.SetFlags("--no-turbofan") }

var errNoTurn = errors.New("no turn came in time")

// displayGate lets the calls for display take a part of the engine's instances.
type displayGate struct {
	engine *mdengine.Engine
	wait   time.Duration
	// callBytes is the most Markdown in one call, and begunFirst puts an answer that has had a turn in
	// front of those that had none.
	callBytes  int
	begunFirst bool
	mutex      sync.Mutex
	free       int
	waiting    [2][]chan struct{}
	asked      atomic.Int64
	calls      atomic.Int64
	taken      atomic.Int64
}

// displayAnswer is one answer of the server: its calls share one wait for their turns.
type displayAnswer struct {
	gate   *displayGate
	left   time.Duration
	waited time.Duration
	texts  int
	drawn  int
	slow   time.Duration
}

func (g *displayGate) answer() *displayAnswer {
	g.asked.Add(1)
	return &displayAnswer{gate: g, left: g.wait}
}

func (g *displayGate) take(wait time.Duration, line int) bool {
	g.mutex.Lock()
	if g.free > 0 {
		g.free--
		g.mutex.Unlock()
		return true
	}
	mine := make(chan struct{})
	g.waiting[line] = append(g.waiting[line], mine)
	g.mutex.Unlock()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-mine:
		return true
	case <-timer.C:
	}
	g.mutex.Lock()
	defer g.mutex.Unlock()
	at := slices.Index(g.waiting[line], mine)
	if at < 0 {
		return true
	}
	g.waiting[line] = slices.Delete(g.waiting[line], at, at+1)
	return false
}

func (g *displayGate) give() {
	g.mutex.Lock()
	defer g.mutex.Unlock()
	for line := range g.waiting {
		if len(g.waiting[line]) > 0 {
			close(g.waiting[line][0])
			g.waiting[line] = g.waiting[line][1:]
			return
		}
	}
	g.free++
}

func (a *displayAnswer) turn() error {
	line := 1
	if a.gate.begunFirst && a.drawn > 0 {
		line = 0
	}
	began := time.Now()
	taken := a.gate.take(a.left, line)
	took := time.Since(began)
	a.left, a.waited = max(a.left-took, 0), a.waited+took
	if !taken {
		return errNoTurn
	}
	a.gate.taken.Add(1)
	return nil
}

type displayText struct {
	Markdown string `json:"markdown"`
	Mode     string `json:"mode"`
}

func (a *displayAnswer) ask(op string, texts []string) error {
	a.texts += len(texts)
	for len(texts) > 0 {
		size, count := 0, 0
		for count < len(texts) && (count == 0 || size+len(texts[count]) <= a.gate.callBytes) {
			size += len(texts[count])
			count++
		}
		if err := a.turn(); err != nil {
			return err
		}
		began := time.Now()
		err := a.gate.call(op, texts[:count])
		a.gate.give()
		a.slow = max(a.slow, time.Since(began))
		if err != nil {
			return err
		}
		a.drawn += count
		texts = texts[count:]
	}
	return nil
}

func (g *displayGate) call(op string, texts []string) error {
	g.calls.Add(1)
	request := struct {
		Op    string        `json:"op"`
		Texts []displayText `json:"texts"`
	}{Op: op}
	for _, text := range texts {
		request.Texts = append(request.Texts, displayText{text, "latest"})
	}
	answered, err := g.engine.Call(context.Background(), encode(request))
	if err != nil {
		return err
	}
	var got struct {
		Trees    []string          `json:"trees"`
		Outlines []json.RawMessage `json:"outlines"`
		Error    json.RawMessage   `json:"error"`
	}
	check(json.Unmarshal([]byte(answered), &got))
	if got.Error != nil || len(got.Trees)+len(got.Outlines) != len(texts) {
		return fmt.Errorf("the engine answers %d texts with %d trees and %d outlines: %s", len(texts), len(got.Trees), len(got.Outlines), got.Error)
	}
	return nil
}

// aboutBytes is a length with the given median, as the lengths of real texts spread.
func (w *writer) aboutBytes(median int) int {
	return max(20, min(int(float64(median)*math.Exp(w.random.NormFloat64())), 64<<10))
}

func (w *writer) texts(count, median int) []string {
	texts := make([]string, count)
	for index := range texts {
		size := w.aboutBytes(median)
		if size < 1500 {
			texts[index] = w.paragraph(size)
		} else {
			texts[index], _ = documentAround(w.paragraph(200), size, w)
		}
	}
	return texts
}

type displayKind struct {
	name   string
	make   func(w *writer) []string
	search bool
}

var displayKinds = []displayKind{
	{name: "a page of 50 comments, 10 not stored", make: func(w *writer) []string { return w.texts(10, 1250) }},
	{name: "an old version of 100 KB", make: func(w *writer) []string {
		text, _ := documentAround(w.paragraph(1000), 100<<10, w)
		return []string{text}
	}},
	{name: "an issue tree of 200 nodes", make: func(w *writer) []string { return w.texts(200, 600) }},
	searchOf(10, 2000),
	searchOf(50, 4000),
}

func searchOf(hits, window int) displayKind {
	return displayKind{name: fmt.Sprintf("a search of %d hits with %d bytes around each", hits, window), search: true, make: func(w *writer) []string {
		texts := make([]string, hits)
		for index := range texts {
			texts[index], _ = documentAround(w.paragraph(300), window, w)
			texts[index] = texts[index][:min(len(texts[index]), window)]
		}
		return texts
	}}
}

func (a *displayAnswer) run(kind displayKind, texts []string) error {
	if !kind.search {
		return a.ask("display-trees", texts)
	}
	if err := a.ask("display-outlines", texts); err != nil {
		return err
	}
	excerpts := make([]string, 0, len(texts))
	for index, text := range texts {
		if index%10 != 0 {
			text = text[:min(len(text), 400)]
		}
		excerpts = append(excerpts, text)
	}
	return a.ask("display-trees", excerpts)
}

type displayTook struct {
	kind         string
	waited, took time.Duration
	slow         time.Duration
	missed       bool
}

type displayTimes struct {
	mutex sync.Mutex
	took  []displayTook
}

func (t *displayTimes) add(one displayTook) {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	t.took = append(t.took, one)
}

func (t *displayTimes) tell(run string) {
	names := []string{}
	byKind := map[string][]displayTook{}
	for _, one := range t.took {
		if byKind[one.kind] == nil {
			names = append(names, one.kind)
		}
		byKind[one.kind] = append(byKind[one.kind], one)
	}
	slices.Sort(names)
	for _, name := range names {
		answers := byKind[name]
		missed := 0
		of := func(pick func(displayTook) time.Duration) string {
			values := make([]time.Duration, len(answers))
			for index, one := range answers {
				values[index] = pick(one)
			}
			slices.Sort(values)
			return fmt.Sprintf("p50 %.0f p95 %.0f p99 %.0f max %.0f", ms(percentile(values, 50)), ms(percentile(values, 95)), ms(percentile(values, 99)), ms(percentile(values, 100)))
		}
		for _, one := range answers {
			if one.missed {
				missed++
			}
		}
		fmt.Printf("DISPLAY %s | %s | n %d | answer %s | wait %s | longest call %s | without trees %.2f%%\n", run, name, len(answers),
			of(func(one displayTook) time.Duration { return one.took }), of(func(one displayTook) time.Duration { return one.waited }),
			of(func(one displayTook) time.Duration { return one.slow }), 100*float64(missed)/float64(len(answers)))
	}
}

func (t *displayTimes) measure(gate *displayGate, kind displayKind, texts []string) {
	answer := gate.answer()
	began := time.Now()
	err := answer.run(kind, texts)
	took := displayTook{kind: kind.name, waited: answer.waited, took: time.Since(began), slow: answer.slow, missed: errors.Is(err, errNoTurn)}
	if !took.missed {
		check(err)
	}
	t.add(took)
}

// writesBeside makes edits and uploads at a steady rate until stop, and answers their times.
func writesBeside(engine *mdengine.Engine, perSecond float64, seed uint64, stop <-chan struct{}) func() []time.Duration {
	var group sync.WaitGroup
	var mutex sync.Mutex
	var took []time.Duration
	group.Add(1)
	go func() {
		defer group.Done()
		if perSecond <= 0 {
			<-stop
			return
		}
		arrivals := &writer{random: rand.New(rand.NewPCG(seed, 7))}
		markdown, _ := documentAround(arrivals.paragraph(1000), 100<<10, arrivals)
		s := newSubject(markdown)
		for turn := 0; ; turn++ {
			select {
			case <-stop:
				return
			case <-time.After(time.Duration(arrivals.random.ExpFloat64() / perSecond * float64(time.Second))):
			}
			w := &writer{random: rand.New(rand.NewPCG(seed, uint64(turn)+100)), plan: true}
			group.Add(1)
			go func() {
				defer group.Done()
				began := time.Now()
				if turn%4 == 3 {
					smallUpload(engine, w, s)
				} else {
					smallEdit(engine, w, s, w.random.IntN(len(s.tops)))
				}
				mutex.Lock()
				took = append(took, time.Since(began))
				mutex.Unlock()
			}()
		}
	}()
	return func() []time.Duration {
		group.Wait()
		slices.Sort(took)
		return took
	}
}

func tellWrites(run string, took []time.Duration) {
	fmt.Printf("WRITES %s | n %d | p50 %.1f | p95 %.1f | p99 %.1f | max %.1f\n", run, len(took), ms(percentile(took, 50)), ms(percentile(took, 95)), ms(percentile(took, 99)), ms(percentile(took, 100)))
}

// shareOf takes the kind of one reader by the weights of the flag -shares.
func shareOf(random *rand.Rand, shares []float64) displayKind {
	all := 0.0
	for _, share := range shares {
		all += share
	}
	at := random.Float64() * all
	for index, share := range shares {
		if at -= share; at < 0 {
			return displayKinds[index]
		}
	}
	return displayKinds[0]
}

type displayPlan struct {
	instances, turns, rounds int
	wait, duration           time.Duration
	readers, searches        int
	shares                   []float64
	readRate, searchRate     float64
	writeRate                float64
	callBytes                int
	begunFirst               bool
	quiet                    time.Duration
}

func measureDisplay(engine *mdengine.Engine, p displayPlan) {
	gate := &displayGate{engine: engine, free: p.turns, wait: p.wait, callBytes: p.callBytes, begunFirst: p.begunFirst}
	w := &writer{random: rand.New(rand.NewPCG(8402, 1)), plan: true}
	for _, kind := range displayKinds {
		for range 6 * p.instances {
			check(gate.answer().run(kind, kind.make(w)))
		}
		var alone displayTimes
		for range 50 {
			alone.measure(gate, displayKind{name: kind.name + ", alone", make: kind.make, search: kind.search}, kind.make(w))
		}
		alone.tell("alone")
	}
	name := fmt.Sprintf("%d instances, %d turns, %v, calls of %d KB, begun first %t", p.instances, p.turns, p.wait, p.callBytes>>10, p.begunFirst)
	stop := make(chan struct{})
	quiet := writesBeside(engine, p.writeRate, 11, stop)
	time.Sleep(p.quiet)
	close(stop)
	tellWrites(name+", without readers", quiet())

	stop = make(chan struct{})
	beside := writesBeside(engine, p.writeRate, 12, stop)
	gate.asked.Store(0)
	gate.calls.Store(0)
	gate.taken.Store(0)
	var atOnce displayTimes
	for range p.rounds {
		var group sync.WaitGroup
		start := make(chan struct{})
		for index := range p.readers + p.searches {
			kind := displayKinds[len(displayKinds)-1]
			if index < p.readers {
				kind = shareOf(w.random, p.shares)
			}
			texts := kind.make(w)
			group.Add(1)
			go func() {
				defer group.Done()
				<-start
				atOnce.measure(gate, kind, texts)
			}()
		}
		close(start)
		group.Wait()
	}
	close(stop)
	atOnce.tell(name + ", at once")
	tellWrites(name+", at once", beside())
	fmt.Printf("COUNTS %s, at once | answers %d | calls %d | turns %d\n", name, gate.asked.Load(), gate.calls.Load(), gate.taken.Load())
	if p.readRate <= 0 {
		return
	}

	stop = make(chan struct{})
	beside = writesBeside(engine, p.writeRate, 13, stop)
	var apart displayTimes
	var group sync.WaitGroup
	usual := displayKinds[len(displayKinds)-2]
	gate.calls.Store(0)
	gate.taken.Store(0)
	gate.asked.Store(0)
	for end := time.Now().Add(p.duration); time.Now().Before(end); {
		time.Sleep(time.Duration(w.random.ExpFloat64() / (p.readRate + p.searchRate) * float64(time.Second)))
		kind := usual
		if w.random.Float64()*(p.readRate+p.searchRate) >= p.searchRate {
			kind = shareOf(w.random, p.shares)
		}
		texts := kind.make(w)
		group.Add(1)
		go func() {
			defer group.Done()
			apart.measure(gate, kind, texts)
		}()
	}
	group.Wait()
	close(stop)
	arrived := fmt.Sprintf("%s, %.1f readers and %.1f searches each second", name, p.readRate, p.searchRate)
	apart.tell(arrived)
	tellWrites(arrived, beside())
	missed := 0
	for _, one := range apart.took {
		if one.missed {
			missed++
		}
	}
	fmt.Printf("COUNTS %s | answers %d | calls %d | turns %d | without trees %.2f%%\n", arrived, gate.asked.Load(), gate.calls.Load(), gate.taken.Load(), 100*float64(missed)/float64(len(apart.took)))
}

func sharesOf(text string) []float64 {
	var shares []float64
	for _, part := range strings.Split(text, ",") {
		var share float64
		_, err := fmt.Sscan(part, &share)
		check(err)
		shares = append(shares, share)
	}
	return shares
}
