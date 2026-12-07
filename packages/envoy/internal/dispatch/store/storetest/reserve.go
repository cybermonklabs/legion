package storetest

import (
	"flag"
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

// reserve is databases made ahead of the tests that open them: one maker, a goroutine of the
// binary's own, keeps up to size databases made from a template and ready, so a test whose Open
// finds one takes it at once and waits for no admin connection, no create and no JIT statement of
// its own. In seven merge-group runs of envoy-go-race-api (2026-12-07) those cost each test 0.15
// to 0.22 s of its own time, 4,671 clones a run. Open's is opens; a test of this package makes one
// of its own where it must know who takes what.
//
// The maker makes each database as a test makes its own (makeDatabase: cloneStatement, then
// testdb.WithoutJIT), names it as a test's own is named (dispatch_test_ and 16 random hex), and
// runs one create at a time. Its admin waits end by the connect end of the test whose Open started
// it (adminExecUntil, with that end), no later than the binary's deadline less testwait's margin;
// its statements, once they have a connection, have no bound of this package's, as each admin
// statement has none. It runs as one of the drops Run waits for (shared.drops), and keeps the
// database it is making in shared.making while it makes it, so Run's one wait under the
// teardown's bound covers it too, and at that bound names the database it was still making
// (awaitDrops).
//
// The maker holds xidMeasuring while it makes each database. A test that takes a database has
// the maker start a replacement at once, beside that test, and the xid rig's Measure needs its
// test to run alone in the process (XidTracer.Measure): so no Measure runs beside a make, and no
// make starts while a Measure runs.
//
// The maker stops for the rest of the binary at its first error, SQLSTATE 3D000 (the template
// gone) among them, and writes one line to stderr naming it: `storetest: Open's maker stopped on
// its first error, so each later Open makes its own database: <error>`. Each database it made
// before stays ready for the tests to take. The tests then make their own, as they do whenever
// none is ready, and the first whose create finds Open's template gone resolves it again
// (createFrom), as a test's create always has.
//
// A database a test takes is its own from then on: dropped once its test ends, as one it made
// itself is (dropDatabase). stop ends the maker and drops each database no test took.
type reserve struct {
	mu sync.Mutex
	// room wakes the maker, which waits on it while size databases are ready: once each time a
	// test takes one, and once stop has stopped the reserve.
	room sync.Cond
	once sync.Once
	// started is set once start has started the maker, of template, keeping up to size ready.
	started  bool
	template string
	size     int
	// ready is each database the maker made that no test has taken, oldest first.
	ready []string
	// stopped is set by stop: the maker makes no more, and no test takes another.
	stopped bool
	// err is the maker's first error, after which it made no more.
	err error
	// made, taken and left count the databases the maker made ready, those tests took, and those
	// stop dropped; create is the time the maker's create and JIT statements ran.
	made, taken, left int
	create            time.Duration
}

// opens is Open's reserve, of Open's template, which Run stops once the tests return.
var opens reserve

// testParallel is the binary's -test.parallel, how many of its tests run at once: the size of
// Open's reserve, so the maker has a database ready for each test that runs beside the others.
func testParallel() int {
	if parallel := flag.Lookup("test.parallel"); parallel != nil {
		if n, ok := parallel.Value.(flag.Getter).Get().(int); ok && n > 0 {
			return n
		}
	}
	return 1
}

// start starts r's maker, where none has started: it makes databases of template, up to size
// ready at once, each admin wait bounded by end (adminExecUntil).
func (r *reserve) start(template string, end time.Time, bounded bool, size int) {
	r.once.Do(func() {
		r.mu.Lock()
		r.room.L = &r.mu
		r.started, r.template, r.size = true, template, size
		r.mu.Unlock()
		shared.drops.Go(func() { r.makeAhead(end, bounded) })
	})
}

// makeAhead is the maker: it makes one database at a time while fewer than size are ready, waits
// for a test to take one while size are, and returns once r is stopped or a database could not be
// made.
func (r *reserve) makeAhead(end time.Time, bounded bool) {
	for {
		r.mu.Lock()
		for !r.stopped && len(r.ready) >= r.size {
			r.room.Wait()
		}
		stopped := r.stopped
		r.mu.Unlock()
		if stopped || !r.makeOne(end, bounded) {
			return
		}
	}
}

// makeOne makes one database for r, and answers whether the maker goes on: false where it could
// not be made, after the line that names the error, and where stop stopped r while the database
// was being made. Such a database the maker drops itself, once made, and r counts none of its
// statements' time.
func (r *reserve) makeOne(end time.Time, bounded bool) bool {
	suffix, err := randomSuffix()
	if err != nil {
		r.fail(err)
		return false
	}
	name := "dispatch_test_" + suffix
	shared.dropMu.Lock()
	if shared.making == nil {
		shared.making = map[string]string{}
	}
	shared.making[name] = r.template
	shared.dropMu.Unlock()
	var timing cloneTiming
	xidMeasuring.Lock()
	created, err := makeDatabase(name, r.template, end, bounded, &timing)
	xidMeasuring.Unlock()
	r.mu.Lock()
	stopped := r.stopped
	if !stopped {
		r.create += timing.create
		if err == nil {
			r.ready = append(r.ready, name)
			r.made++
		}
	}
	r.mu.Unlock()
	if created && (err != nil || stopped) {
		dropDatabase(name)
	}
	// Forgotten only once its drop, where it has one, is in shared.dropping, so at Run's bound the
	// database is in one of the two until its drop has ended.
	shared.dropMu.Lock()
	delete(shared.making, name)
	shared.dropMu.Unlock()
	if err != nil {
		r.fail(fmt.Errorf("make %s, a copy of %s: %w", name, r.template, err))
		return false
	}
	return !stopped
}

// fail keeps err, the maker's first error, after which it makes no more, and writes its line.
func (r *reserve) fail(err error) {
	r.mu.Lock()
	r.err = err
	r.mu.Unlock()
	fmt.Fprintf(os.Stderr, "storetest: Open's maker stopped on its first error, so each later Open makes its own database: %v\n", err)
}

// take answers a database r's maker made, and the template it copies, and removes it from r, for
// the test that takes it, which drops it once it ends; ok is false where none is ready or r is
// stopped.
func (r *reserve) take() (name, template string, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped || len(r.ready) == 0 {
		return "", "", false
	}
	name, r.ready = r.ready[0], r.ready[1:]
	r.taken++
	r.room.Signal()
	return name, r.template, true
}

// stop stops r: its maker makes no database after the one it is making, which it drops once made,
// and returns; no test takes another; and each database it made that no test took is dropped
// (dropDatabase), as one of the drops Run waits for.
func (r *reserve) stop() {
	r.mu.Lock()
	left := r.ready
	r.ready = nil
	r.left += len(left)
	r.stopped = true
	r.room.Broadcast()
	r.mu.Unlock()
	for _, name := range left {
		dropDatabase(name)
	}
}

// print writes r's line where its maker started: `storetest reserve: made=<n> taken=<n> left=<n>
// create_s=<seconds>`, the databases the maker made ready, those tests took, those stop dropped,
// and the seconds its create and JIT statements ran. A database the maker was still making when
// stop stopped r counts in none of them, and its statements' seconds count nowhere.
func (r *reserve) print(w io.Writer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.started {
		return
	}
	fmt.Fprintf(w, "storetest reserve: made=%d taken=%d left=%d create_s=%.3f\n", r.made, r.taken, r.left, r.create.Seconds())
}
