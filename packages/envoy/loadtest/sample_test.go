package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestProcAliveSeesAZombieAndAReapedProcessAsGone(t *testing.T) {
	if !procAlive(os.Getpid()) {
		t.Fatal("this test's own process reads as gone")
	}
	cmd := exec.Command("true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	// Until Wait reaps it, the exited child stays in /proc as a zombie.
	testwait.Until(t, fmt.Sprintf("the exited, unreaped child %d to read as gone", pid), func() (bool, bool) {
		alive := procAlive(pid)
		return alive, !alive
	})
	_ = cmd.Wait()
	if procAlive(pid) {
		t.Fatalf("reaped child %d reads as alive", pid)
	}
}

func TestSamplerRecordsAStackExitOnceAndFailsTheStep(t *testing.T) {
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	gone := cmd.Process.Pid
	s := newSampler(endpoints{pids: map[string]int{"dispatch": gone, "postgres": os.Getpid()}})
	first := time.Date(2026, 10, 27, 9, 0, 15, 0, time.UTC)
	s.checkAlive(first)
	s.checkAlive(first.Add(5 * time.Second))
	exits := s.stackExits()
	if len(exits) != 1 || exits[0].Name != "dispatch" || exits[0].PID != gone || !exits[0].FirstSeenGone.Equal(first) {
		t.Fatalf("stack exits %+v, want dispatch once, first seen gone at %s", exits, first)
	}
	err := errStackExits(exits)
	if err == nil {
		t.Fatal("a step in which dispatch exited does not fail")
	}
	if msg := err.Error(); !strings.Contains(msg, "dispatch") || !strings.Contains(msg, "pid "+strconv.Itoa(gone)) {
		t.Fatalf("error %q does not name dispatch and pid %d", msg, gone)
	}
	if errStackExits(nil) != nil {
		t.Fatal("a step with no stack exit fails")
	}
}

func TestSamplerChecksNothingWithoutPIDs(t *testing.T) {
	s := newSampler(endpoints{pids: map[string]int{}})
	s.checkAlive(time.Now())
	if exits := s.stackExits(); len(exits) != 0 {
		t.Fatalf("stack exits %+v under -allow-foreign, want none", exits)
	}
}

// fakeSample is an in-window sample at second at, with pgTotal connections ("idle|" state),
// goroutines and heap in MiB (0: not read), and the reads named in failed marked as failed. A heap
// read, one that worked or failed, ended at the sample's time.
func fakeSample(at, pgTotal, goroutines int, heapMiB float64, failed ...string) sample {
	t0 := time.Date(2026, 10, 27, 9, 0, 0, 0, time.UTC)
	s := sample{
		At: t0.Add(time.Duration(at) * time.Second), InWindow: true,
		CPUTicks: map[string]float64{"dispatch": float64(at) * 50}, RSSKiB: map[string]float64{"dispatch": 1024},
		PGConns: map[string]int{"idle|": pgTotal}, PGTotal: pgTotal, Goroutines: goroutines, PoolWait: goroutines / 10,
		HeapLiveBytes: heapMiB * 1048576, FailedReads: failed,
	}
	if heapMiB > 0 || slices.Contains(failed, readHeap) {
		s.HeapAt, s.HeapInWindow = s.At, true
	}
	return s
}

func TestSummarizeResourcesLeavesFailedReadsOutOfTheStats(t *testing.T) {
	// Every Postgres and goroutine read failed, and the one heap read.
	none := summarizeResources([]sample{
		fakeSample(0, 0, 0, 0, readPostgres, readGoroutines, readHeap),
		fakeSample(5, 0, 0, 0, readPostgres, readGoroutines),
		fakeSample(10, 0, 0, 0, readPostgres, readGoroutines),
	}, 0, 10)
	if none.PGConnsTotal.N != 0 || len(none.PGConnsByState) != 0 || none.Goroutines.N != 0 || none.PoolAcquireGoroutines.N != 0 || none.HeapLiveMiB.N != 0 {
		t.Fatalf("failed reads entered the stats: %+v", none)
	}
	if none.PGReadErrors != 3 || none.PprofReadErrors != 4 {
		t.Fatalf("pg_read_errors %d, pprof_read_errors %d; want 3 and 4", none.PGReadErrors, none.PprofReadErrors)
	}

	// Some reads failed: their zeros would pull each p50 down to 0.
	some := summarizeResources([]sample{
		fakeSample(0, 0, 0, 0, readPostgres, readGoroutines, readHeap),
		fakeSample(5, 0, 100, 0, readPostgres),
		fakeSample(10, 10, 120, 0),
		fakeSample(15, 12, 140, 30),
	}, 0, 15)
	if some.PGConnsTotal.N != 2 || some.PGConnsTotal.P50 != 10 || some.PGConnsByState["idle|"].N != 2 {
		t.Fatalf("Postgres connections %+v by state %+v: want the 2 reads that succeeded, p50 10", some.PGConnsTotal, some.PGConnsByState)
	}
	if some.Goroutines.N != 3 || some.Goroutines.P50 != 120 || some.PoolAcquireGoroutines.N != 3 {
		t.Fatalf("goroutines %+v, pool waiters %+v: want the 3 reads that succeeded, p50 120", some.Goroutines, some.PoolAcquireGoroutines)
	}
	if some.HeapLiveMiB.N != 1 || some.HeapLiveMiB.Max != 30 {
		t.Fatalf("heap %+v, want the one read that succeeded", some.HeapLiveMiB)
	}
	if some.PGReadErrors != 2 || some.PprofReadErrors != 2 {
		t.Fatalf("pg_read_errors %d, pprof_read_errors %d; want 2 and 2", some.PGReadErrors, some.PprofReadErrors)
	}
}

// TestSummarizeResourcesTakesHeapReadsByWhenTheyEnded: a heap read enters the window by when it
// ended, not by the sample that carries it: a read that ended before the window, carried by the
// window's first sample, is left out; one that ended in the window, carried by the first sample
// past it, counts.
func TestSummarizeResourcesTakesHeapReadsByWhenTheyEnded(t *testing.T) {
	early := fakeSample(0, 1, 1, 0)
	early.HeapLiveBytes, early.HeapAt, early.HeapInWindow = 50*1048576, early.At.Add(-time.Second), false
	late := fakeSample(15, 1, 1, 0)
	late.InWindow = false
	late.HeapLiveBytes, late.HeapAt, late.HeapInWindow = 70*1048576, late.At.Add(-2*time.Second), true
	failedLate := fakeSample(20, 1, 1, 0, readHeap)
	failedLate.InWindow = false
	res := summarizeResources([]sample{early, fakeSample(5, 1, 1, 0), fakeSample(10, 1, 1, 0), late, failedLate}, 0, 10)
	if res.HeapLiveMiB.N != 1 || res.HeapLiveMiB.Max != 70 || res.PprofReadErrors != 1 {
		t.Fatalf("heap %+v, pprof_read_errors %d; want the one read that worked and ended in the window (70 MiB), and the failed one counted",
			res.HeapLiveMiB, res.PprofReadErrors)
	}
}

func TestGoroutineCountsFailsWithoutAProfile(t *testing.T) {
	const profile = "goroutine profile: total 7\n" +
		"3 @ 0x1 0x2\n#\t0x1\tgithub.com/jackc/puddle/v2.(*Pool[...]).Acquire+0x1\tpool.go:1\n\n" +
		"4 @ 0x3\n#\t0x3\truntime.gopark+0x1\tproc.go:1\n\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/ok/"):
			fmt.Fprint(w, profile)
		case strings.HasPrefix(r.URL.Path, "/empty/"):
		default:
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	if total, pool, err := goroutineCounts(srv.URL + "/ok"); err != nil || total != 7 || pool != 3 {
		t.Fatalf("goroutineCounts = %d, %d, %v; want 7 goroutines, 3 in the pool's Acquire", total, pool, err)
	}
	for _, base := range []string{srv.URL + "/down", srv.URL + "/empty", "http://127.0.0.1:1"} {
		if _, _, err := goroutineCounts(base); err == nil {
			t.Errorf("goroutineCounts(%s) read no profile and no error", base)
		}
		if _, _, err := heapLive(context.Background(), base); err == nil {
			t.Errorf("heapLive(%s) read no profile and no error", base)
		}
	}
}

// heapProfileBody is a gzipped binary heap profile, as /debug/pprof/heap serves it, of two stacks:
// in use, 3 MiB in 5 objects and 1 MiB in 2 objects, so 4 MiB in 7 objects; allocated, far more.
func heapProfileBody(t *testing.T) []byte {
	t.Helper()
	p := cpProfile(heapTypes,
		cpStack{frames: []string{"main.main", "main.a"}, values: []int64{50, 300 * mib1, 5, 3 * mib1}},
		cpStack{frames: []string{"main.main", "main.b"}, values: []int64{20, 100 * mib1, 2, 1 * mib1}})
	var b bytes.Buffer
	if err := p.Write(&b); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestHeapLiveSumsTheBinaryProfilesInuse: the heap read takes /debug/pprof/heap, the binary
// profile, never its ?debug=1 text, and records the sums of its inuse_space and inuse_objects; a
// profile with no inuse_space is a failed read, not 0.
func TestHeapLiveSumsTheBinaryProfilesInuse(t *testing.T) {
	body := heapProfileBody(t)
	noInuse := cpProfile(cpuTypes, cpuStack(10, "main.main"))
	var cpu bytes.Buffer
	if err := noInuse.Write(&cpu); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries = append(queries, r.URL.RawQuery)
		mu.Unlock()
		switch r.URL.Path {
		case "/ok/debug/pprof/heap":
			w.Write(body)
		case "/cpu/debug/pprof/heap":
			w.Write(cpu.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	b, o, err := heapLive(context.Background(), srv.URL+"/ok")
	if err != nil || b != 4*mib1 || o != 7 {
		t.Fatalf("heapLive = %v bytes, %v objects, %v; want the profile's 4 MiB in 7 objects in use", b, o, err)
	}
	if _, _, err := heapLive(context.Background(), srv.URL+"/cpu"); err == nil || !strings.Contains(err.Error(), "inuse_space") {
		t.Errorf("a profile with no inuse_space read as %v, want an error naming inuse_space", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, q := range queries {
		if q != "" {
			t.Errorf("the heap read asked with query %q, want the binary profile, no ?debug", q)
		}
	}
}

// fixedWindow is the knownWindow of a window known from the start.
func fixedWindow(winStart, winEnd time.Time) knownWindow {
	return func(t time.Time) (time.Time, time.Time, bool) {
		if t.Before(winStart) {
			return time.Time{}, time.Time{}, false
		}
		return winStart, winEnd, true
	}
}

// samplerRun runs a sampler for run on a clocktest.Fake (sampler.clock), with the periodic heap
// read on or off, against a Dispatch that serves its goroutine profile and its binary heap
// profile, and returns the request URIs Dispatch was asked for and the samples the run took. The
// sampler runs production's sampleInterval and heapReadEvery, from the fake's start, on a context
// that ends once the fake reaches run. drive moves the fake through the run, each move only once
// the code has armed what it moves past, given the fake, its start and a channel that receives the
// URI of each heap request as Dispatch is asked it; samplerRun then moves the fake to the run's
// end and waits for the loop to return.
func samplerRun(t *testing.T, heapSamples bool, run time.Duration, drive func(fake *clocktest.Fake, start time.Time, heapAsked <-chan string)) ([]string, []sample) {
	t.Helper()
	start := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	heapBody := heapProfileBody(t)
	var mu sync.Mutex
	var asked []string
	heapAsked := make(chan string, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.RequestURI())
		mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/debug/pprof/heap") {
			select {
			case heapAsked <- r.URL.RequestURI():
			default:
			}
		}
		switch {
		case r.URL.Path == "/debug/pprof/heap" && r.URL.RawQuery == "":
			w.Write(heapBody)
		case strings.HasPrefix(r.URL.Path, "/debug/pprof/goroutine"):
			fmt.Fprint(w, "goroutine profile: total 7\n")
		default:
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()

	s := newSampler(endpoints{pprof: srv.URL, natsMon: "http://127.0.0.1:1", pg: unreachablePG, pids: map[string]int{}})
	s.heapSamples = heapSamples
	s.clock = fake
	ctx, cancel := fake.WithTimeout(context.Background(), run)
	defer cancel()
	looped := make(chan struct{})
	go func() {
		defer close(looped)
		s.loop(ctx, fixedWindow(start, start.Add(time.Minute)), log.New(io.Discard, "", 0))
	}()
	drive(fake, start, heapAsked)
	fake.Set(start.Add(run))
	testwait.Receive(t, "the sampler's loop to return once its run has ended", looped)

	mu.Lock()
	defer mu.Unlock()
	return slices.Clone(asked), s.all()
}

// TestSamplerAsksDispatchForNoHeapProfile: Dispatch writes any heap profile itself, so a heap read
// in the window is charged to the CPU the harness measures for Dispatch - the text form this
// sampler once read was about half of it (46-51% over six runs) - and measures the harness's own
// sampling (dispatch://INFRA-514/artifact/loadtest-historical-readings-2026-10-md). Without
// -heap-samples the sampler must ask Dispatch for its goroutine profile and for no form of
// /debug/pprof/heap. Only the sampler is driven here: the binary profiles at the window's edges
// (heap-start.pprof and heap-end.pprof in runReplay, heap.pprof and heap.txt in step.profile)
// stay, and driving them needs a whole run.
//
// The sampler runs for 3 s on a clocktest.Fake (samplerRun), so it takes sample 0 alone. Once the
// loop has stored that sample, the row holds Dispatch's heap endpoint quiet for heapQuiet before it
// ends the run: readHeaps, the one reader of the heap, would start its first read at once on a
// goroutine of its own, and nothing the row can read or wait for is ordered after that read.
func TestSamplerAsksDispatchForNoHeapProfile(t *testing.T) {
	// heapQuiet is how long the heap endpoint must stay quiet once sample 0 is stored: a loopback
	// request readHeaps would have started before or beside that sample lands well within it.
	const heapQuiet = 250 * time.Millisecond
	asked, _ := samplerRun(t, false, 3*time.Second, func(fake *clocktest.Fake, start time.Time, heapAsked <-chan string) {
		fake.AwaitArmedAt(t, "the loop's tick for sample 1, armed once sample 0 is stored", start.Add(sampleInterval))
		testwait.Quiet(t, "Dispatch's heap endpoint", heapAsked, heapQuiet,
			"readHeaps, the one reader of the heap, would start its first read at once on a goroutine of its own, before it arms "+
				"anything on the clock: no state of the sampler or the fake shows that it started, the read is real HTTP over "+
				"loopback, which synctest cannot hold, and no action of the loop or the row is ordered after it")
	})
	goroutines := 0
	for _, uri := range asked {
		if strings.HasPrefix(uri, "/debug/pprof/heap") {
			t.Errorf("the sampler asked Dispatch for %q; without -heap-samples its window must hold no heap read", uri)
		}
		if strings.HasPrefix(uri, "/debug/pprof/goroutine") {
			goroutines++
		}
	}
	if goroutines == 0 {
		t.Fatalf("the sampler read no goroutine profile (it asked for %v), so it proves nothing about the heap", asked)
	}
}

// TestSamplerUnderHeapSamplesReadsTheBinaryHeapProfile: with -heap-samples on, the sampler does
// read Dispatch's heap, and reads the binary profile alone, never ?debug=1, the text form no
// sampler reads now. The read lands in a sample, as heap_live_bytes and heap_live_objects.
//
// The sampler runs for 7 s on a clocktest.Fake (samplerRun), so it takes samples 0 and 1. The row
// moves the fake to sample 1 only once readHeaps has armed its next slot, which it does once it has
// handed its first read to the loop, so sample 0 or sample 1 takes that read.
func TestSamplerUnderHeapSamplesReadsTheBinaryHeapProfile(t *testing.T) {
	asked, samples := samplerRun(t, true, 7*time.Second, func(fake *clocktest.Fake, start time.Time, _ <-chan string) {
		fake.AwaitArmedAt(t, "the loop's tick for sample 1, armed once sample 0 is stored", start.Add(sampleInterval))
		fake.AwaitArmedAt(t, "readHeaps' next slot, armed once it has handed its first read to the loop", start.Add(heapReadEvery))
		fake.Set(start.Add(sampleInterval))
		fake.AwaitArmedAt(t, "the loop's tick for sample 2, armed once sample 1 is stored", start.Add(2*sampleInterval))
	})
	heaps := 0
	for _, uri := range asked {
		switch {
		case uri == "/debug/pprof/heap":
			heaps++
		case strings.HasPrefix(uri, "/debug/pprof/heap"):
			t.Errorf("the sampler asked Dispatch for %q, want the binary profile alone", uri)
		}
	}
	if heaps == 0 {
		t.Fatalf("the sampler read no heap profile under -heap-samples; it asked Dispatch for %v", asked)
	}
	carries := slices.ContainsFunc(samples, func(s sample) bool {
		return s.HeapLiveBytes == 4*mib1 && s.HeapLiveObjects == 7 && s.HeapInWindow
	})
	if !carries {
		t.Fatalf("no sample carries the heap read (the profile's 4 MiB in 7 objects): %+v", samples)
	}
}

// natsSample is fakeSample at second at with the NATS /varz counts in and out, or, when ok is
// false, with its NATS read marked as failed.
func natsSample(at int, in, out float64, ok bool) sample {
	s := fakeSample(at, 1, 1, 0)
	s.NATS = map[string]float64{}
	if !ok {
		s.FailedReads = append(s.FailedReads, readNATS)
		return s
	}
	s.NATS["in_msgs"], s.NATS["out_msgs"], s.NATS["slow_consumers"] = in, out, 2
	return s
}

// TestSummarizeResourcesTakesNATSRatesFromTheReadsThatWorked: a failed /varz read is counted and
// enters no rate: the NATS rates come from the first and last reads that worked, and are null when
// fewer than two worked.
func TestSummarizeResourcesTakesNATSRatesFromTheReadsThatWorked(t *testing.T) {
	// The first and the last reads failed: the rates are over the reads at 5 s and 15 s.
	some := summarizeResources([]sample{
		natsSample(0, 0, 0, false), natsSample(5, 1000, 3000, true), natsSample(10, 1500, 4500, true),
		natsSample(15, 2000, 6000, true), natsSample(20, 0, 0, false),
	}, 0, 20)
	if some.NATSInMsgsPerS == nil || some.NATSOutMsgsPerS == nil || *some.NATSInMsgsPerS != 100 || *some.NATSOutMsgsPerS != 300 {
		t.Fatalf("NATS in %v, out %v per s; want 100 and 300, from the reads that worked", some.NATSInMsgsPerS, some.NATSOutMsgsPerS)
	}
	if some.NATSSlowConsumers == nil || *some.NATSSlowConsumers != 2 || some.NATSReadErrors != 2 {
		t.Fatalf("NATS slow consumers %v, nats_read_errors %d; want 2 and 2", some.NATSSlowConsumers, some.NATSReadErrors)
	}
	one := summarizeResources([]sample{natsSample(0, 0, 0, false), natsSample(5, 1000, 3000, true), natsSample(10, 0, 0, false)}, 0, 10)
	if one.NATSInMsgsPerS != nil || one.NATSOutMsgsPerS != nil || one.NATSSlowConsumers == nil || one.NATSReadErrors != 2 {
		t.Fatalf("one read worked: NATS in %v, out %v, slow consumers %v, nats_read_errors %d; want no rate, the read's slow consumers, 2 errors",
			one.NATSInMsgsPerS, one.NATSOutMsgsPerS, one.NATSSlowConsumers, one.NATSReadErrors)
	}
	none := summarizeResources([]sample{natsSample(0, 0, 0, false), natsSample(5, 0, 0, false)}, 0, 5)
	if none.NATSInMsgsPerS != nil || none.NATSOutMsgsPerS != nil || none.NATSSlowConsumers != nil || none.NATSReadErrors != 2 {
		t.Fatalf("no read worked: NATS in %v, out %v, slow consumers %v, nats_read_errors %d; want none and 2 errors",
			none.NATSInMsgsPerS, none.NATSOutMsgsPerS, none.NATSSlowConsumers, none.NATSReadErrors)
	}
}

// TestSamplerMarksNoReadThatFailedOnceTheStepEnded: a read that fails while the step runs is
// marked in its sample and logged; a sample taken once ctx has ended is not kept at all, and its
// failed reads are neither counted nor logged, as poll does. The heap read runs on its own (under
// -heap-samples, which this sampler is given), so its failure lands in the first or the second
// sample.
//
// The running sampler takes production's sampleInterval and heapReadEvery on a clocktest.Fake
// (sampler.clock), on a context that ends once the fake reaches 7 s. The row moves the fake to the
// earliest deadline pending on it, again and again until it has reached the run's end, and makes
// each move only once three are pending: the run's end, readHeaps' next slot, which it arms once it
// has handed its failed read to the loop, and the loop's next tick, which it arms once the sample
// before it is stored. The row names no interval of the sampler's, so the samples a 7 s run holds
// are the sampler's own cadence's, as they were on the wall clock.
func TestSamplerMarksNoReadThatFailedOnceTheStepEnded(t *testing.T) {
	const run = 7 * time.Second
	down := endpoints{pprof: "http://127.0.0.1:1", metrics: "http://127.0.0.1:1", natsMon: "http://127.0.0.1:1", pg: unreachablePG, pids: map[string]int{}}
	start := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)

	var logged markedLog
	running := newSampler(down)
	running.heapSamples = true
	running.clock = fake
	ctx, cancel := fake.WithTimeout(context.Background(), run)
	defer cancel()
	looped := make(chan struct{})
	go func() {
		defer close(looped)
		running.loop(ctx, fixedWindow(start, start.Add(time.Minute)), log.New(&logged, "", 0))
	}()
	for end := start.Add(run); ; {
		next := fake.AwaitArmed(t, "the run's end, readHeaps' next slot and the loop's next tick", 3)[0]
		fake.Set(next)
		if !next.Before(end) {
			break
		}
	}
	testwait.Receive(t, "the sampler's loop to return once its run has ended", looped)
	ss := running.all()
	if len(ss) != 2 {
		t.Fatalf("%d samples in 7 s, want 2", len(ss))
	}
	heaps := 0
	for _, s := range ss {
		others := slices.DeleteFunc(slices.Clone(s.FailedReads), func(r string) bool { return r == readHeap })
		heaps += len(s.FailedReads) - len(others)
		if !slices.Equal(others, []string{readPostgres, readGoroutines, readMetrics, readNATS}) {
			t.Errorf("sample at %s marks %v, want postgres, goroutines, metrics and nats", s.At, s.FailedReads)
		}
	}
	if heaps != 1 {
		t.Errorf("samples mark %v and %v, want the one heap read marked once", ss[0].FailedReads, ss[1].FailedReads)
	}
	for _, name := range []string{"sampler: postgres", "sampler: pprof", "sampler: metrics", "sampler: nats"} {
		if !strings.Contains(logged.String(), name) {
			t.Errorf("run.log does not log the failed %s read:\n%s", name, logged.String())
		}
	}

	logged.Reset()
	ended := newSampler(down)
	endedCtx, end := context.WithCancel(context.Background())
	end()
	ended.loop(endedCtx, fixedWindow(start, start.Add(time.Minute)), log.New(&logged, "", 0))
	if ss := ended.all(); len(ss) != 0 || logged.Len() != 0 {
		t.Fatalf("reads that failed once ctx had ended: samples %+v, log %q; want no sample and no log line", ss, logged.String())
	}
}

// TestSamplerHeapReadDelaysNoSample: under -heap-samples, Dispatch's heap endpoint answers 7 s
// after it is asked, past the 5 s sample interval, and the goroutine reads keep their 5 s cadence
// meanwhile. The heap read lands in the first sample after it ended, with its own end time, and no
// second heap read starts before the next 15 s slot, past the 12 s run.
//
// The sampler runs production's sampleInterval and heapReadEvery on a clocktest.Fake
// (sampler.clock), its run's context ends at 12 s on the same fake, and the heap endpoint answers
// once the fake has passed 7 s from the ask, or once the row ends, which releases it. The row moves
// the fake one deadline at a time, each only once the code has armed it: the loop's next tick,
// which its clock.Ticker arms once the sample before it is stored; the heap endpoint's answer;
// readHeaps' next slot, which it arms once it has handed the ended read to the loop; and the run's
// end. The fake stands still while the loop works, so each sample's time is its tick's exactly. A
// loop that waited for the heap read would arm its next tick only once the read had ended, which
// nothing but the row's move to 7 s ends, so the row's wait for that tick fails naming it.
func TestSamplerHeapReadDelaysNoSample(t *testing.T) {
	const (
		heapDelay = 7 * time.Second  // how long the heap endpoint takes to answer
		run       = 12 * time.Second // the sampler's run
	)
	start := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	heapBody := heapProfileBody(t)
	// release ends a heap request the fake never answered once the row ends, so that srv.Close,
	// which waits for every handler, waits for none that a row which failed early left on the fake.
	release := make(chan struct{})
	var mu sync.Mutex
	var heapAsked []time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/debug/pprof/goroutine":
			fmt.Fprint(w, "goroutine profile: total 7\n")
		case "/debug/pprof/heap":
			mu.Lock()
			heapAsked = append(heapAsked, fake.Now())
			mu.Unlock()
			if r.URL.RawQuery != "" {
				http.Error(w, "the sampler reads the binary profile only", http.StatusBadRequest)
				return
			}
			select {
			case <-fake.After(heapDelay):
				w.Write(heapBody)
			case <-release:
			case <-r.Context().Done():
			}
		case "/varz":
			fmt.Fprint(w, `{"in_msgs": 1}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	defer close(release)

	s := newSampler(endpoints{pprof: srv.URL, natsMon: srv.URL, pg: unreachablePG, pids: map[string]int{}})
	s.heapSamples = true
	s.clock = fake
	ctx, cancel := fake.WithTimeout(context.Background(), run)
	defer cancel()
	looped := make(chan struct{})
	go func() {
		defer close(looped)
		s.loop(ctx, fixedWindow(start, start.Add(time.Minute)), log.New(io.Discard, "", 0))
	}()

	// Sample 0 is taken at once, and readHeaps starts its first read at once beside it. The loop
	// arms each tick once the sample before it is stored.
	fake.AwaitArmedAt(t, "the loop's tick for sample 1", start.Add(sampleInterval))
	fake.AwaitArmedAt(t, "the heap endpoint's answer to the read readHeaps started at once", start.Add(heapDelay))
	fake.Set(start.Add(sampleInterval))
	fake.AwaitArmedAt(t, "the loop's tick for sample 2", start.Add(2*sampleInterval))
	// The endpoint answers between samples 1 and 2. readHeaps hands the ended read to the loop and
	// then arms its next slot, one heapReadEvery after its first read began: past the run's end.
	fake.Set(start.Add(heapDelay))
	fake.AwaitArmedAt(t, "readHeaps' next slot", start.Add(heapReadEvery))
	fake.Set(start.Add(2 * sampleInterval))
	// The tick after sample 2 falls at 15 s too, beside readHeaps' slot: both armed there is the
	// read that sample 2 is stored, so the run's end cannot drop it.
	fake.AwaitArmedCountAt(t, "the loop's tick after sample 2 and readHeaps' next slot", start.Add(3*sampleInterval), 2)
	fake.Set(start.Add(run))
	testwait.Receive(t, "the sampler's loop to return once its run has ended", looped)

	ss := s.all()
	if len(ss) != 3 {
		t.Fatalf("%d samples in the %s run, want 3: one each %s while the heap read is in flight", len(ss), run, sampleInterval)
	}
	for i, x := range ss {
		want := time.Duration(i) * sampleInterval
		if late := x.At.Sub(start) - want; late != 0 {
			t.Errorf("sample %d at %s past the start, %s late; want %s exactly, the moment of its tick, where the fake stood while the loop took it", i, x.At.Sub(start), late, want)
		}
		if x.Goroutines != 7 || slices.Contains(x.FailedReads, readGoroutines) || slices.Contains(x.FailedReads, readHeap) {
			t.Errorf("sample %d: goroutines %d, failed reads %v; want 7 goroutines, no failed goroutine or heap read", i, x.Goroutines, x.FailedReads)
		}
	}
	for i, x := range ss[:2] {
		if !x.HeapAt.IsZero() || x.HeapLiveBytes != 0 {
			t.Errorf("sample %d carries a heap read (ended %s, %v bytes) before the read could end", i, x.HeapAt, x.HeapLiveBytes)
		}
	}
	got := ss[2]
	if got.HeapLiveBytes != 4*mib1 || got.HeapLiveObjects != 7 || !got.HeapInWindow {
		t.Errorf("sample 2 heap live %v bytes, %v objects, in window %v; want the profile's 4 MiB in 7 objects, in the window",
			got.HeapLiveBytes, got.HeapLiveObjects, got.HeapInWindow)
	}
	if ended := got.HeapAt.Sub(start); ended < heapDelay || got.HeapAt.After(got.At) || !got.HeapAt.After(ss[1].At) {
		t.Errorf("sample 2 (at %s) carries a heap read that ended %s past the start, want its own end, after %s, after sample 1 and not after sample 2",
			got.At.Sub(start), ended, heapDelay)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(heapAsked) != 1 {
		t.Errorf("heap asked at %v, want once: the next %s slot is past the %s run", heapAsked, heapReadEvery, run)
	}
}

// TestXIDRateReturnsAFailedRead: given a Postgres it cannot reach, the transaction-id probe
// returns no rate and the error, which run.log holds.
func TestXIDRateReturnsAFailedRead(t *testing.T) {
	var logged logtest.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	now := time.Now()
	rate, err := xidRate(ctx, unreachablePG, now, now, sleepUntil, log.New(&logged, "", 0))
	if rate != nil || err == nil {
		t.Fatalf("xidRate on an unreachable Postgres = %v, %v; want no rate and an error", rate, err)
	}
	if !strings.Contains(logged.String(), err.Error()) {
		t.Fatalf("run.log does not hold the error %q:\n%s", err, logged.String())
	}
}
