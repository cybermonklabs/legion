package kvwatch_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// rollbackKey is K, the key a rollback takes back to an older value. The rows write the bucket's
	// records 1 to cachedRevision, K at restoredRevision and again at cachedRevision and a filler
	// key at every other revision, then cut the stream back to its restoredRevision-th record: the
	// copy holds K at cachedRevision, and the restored stream holds K at restoredRevision.
	rollbackKey      = "key"
	restoredRevision = 40
	cachedRevision   = 80
	// keptKey is the filler at restoredRevision-1, which the restored stream still holds, and
	// removedKey the one at cachedRevision-1, which the rollback took out of the stream.
	keptKey    = "f39"
	removedKey = "f78"
	// preRollbackRevision is the first revision a row hands the copy through a handle taken before
	// the rollback: above both K's restored and its cached revision, so only the handle's epoch
	// can drop it.
	preRollbackRevision = 90
	// rollbackReconnectWait is nats.go's wait between two rounds of redials of a row's connections
	// (reconnectingConn), short so each redials soon after the cut starts the server again. No
	// verdict reads how long the reconnect took: the row waits for it (awaitReconnected).
	rollbackReconnectWait = 10 * time.Millisecond
)

// revisionValue is the value the rows write at revision. Every key is three characters and every
// value three digits, so every record of the stream is the same size and the cut can keep exactly
// the first restoredRevision of them (rollBack).
func revisionValue(revision uint64) string { return fmt.Sprintf("%03d", revision) }

// streamStateRoute is one way the watcher reads its bucket's stream state, and so one observer that
// can be the first to find the stream back at a lower sequence under the same creation time.
// reader is the production function that reads it (bus.KeyValue.ReadStreamState); caller is the
// function whose call of reader is this route, where reader serves more than one (confirmStream).
// run is the route's behavioral row.
type streamStateRoute struct {
	row, reader, caller string
	run                 func(t *testing.T)
}

// streamStateRoutes is every route by which the watcher reads its bucket's stream state, in the
// order of the rollback route inventory. TestEveryStreamStateReadUsesTheRollbackTransition fails
// for a production read of the stream state, or a caller of confirmStream, that no route names.
var streamStateRoutes = []streamStateRoute{
	{row: "setup-reconnect", reader: "Watcher.watch", run: rollbackSeenBySetup},
	{row: "check", reader: "Watcher.Check", run: rollbackSeenByCheck},
	{row: "probe", reader: "Watcher.confirmStream", caller: "Watcher.probe", run: rollbackSeenByTheProbe},
	{row: "record-gate", reader: "Watcher.confirmStream", caller: "Watcher.applyCurrent", run: rollbackSeenByTheRecordGate},
	{row: "completion", reader: "Watcher.confirmStream", caller: "Watcher.completeRead", run: rollbackSeenByTheCompletion},
	{row: "wait-caught-up", reader: "Watcher.WaitCaughtUp", run: rollbackSeenByWaitCaughtUp},
}

// A KV stream can go back to a lower sequence and keep its creation time: a restore of a snapshot,
// or a server that lost the tail of its store (testnats.Server.CutStream). Any read of the bucket's
// stream state the watcher makes can be the first to see that, and each must take the one rollback
// transition: stop the copy following, schedule exactly one full read, and install that read as the
// first of a new revision-space epoch (Read.Recreated). The copy then takes the restored lower
// revision of a key it held at a newer one, a later write of that key applies, and a result through
// a handle taken before the rollback is dropped, whatever its revision.
//
// The source inventory fails for a production read of the stream state, or a caller of
// confirmStream, that no route names. Each route's row makes its reader the first observer of the
// rollback and holds every other: the stream probes and re-reads are the test's own waits
// (pending), and only the probe row fires a probe before the observation; the record gate waits on
// the test's clock (WithNow), which only the record-gate row moves; the watcher's consumer is held
// lost through the cut (testnats.HoldConsumerLost), so no record reaches the watcher but the one the
// record-gate row injects; only the completion row has a read under way at the cut; and Check,
// WaitCaughtUp and Rewatch each run in their own row alone. A row asserts the transition as soon as
// its observer has answered, and the restored copy only after the repair it scheduled.
func TestEveryStreamStateReadUsesTheRollbackTransition(t *testing.T) {
	readers, confirmers := streamStateReads(t)
	var listedReaders, listedConfirmers []string
	for _, route := range streamStateRoutes {
		if !slices.Contains(listedReaders, route.reader) {
			listedReaders = append(listedReaders, route.reader)
		}
		if route.reader == "Watcher.confirmStream" {
			listedConfirmers = append(listedConfirmers, route.caller)
		}
	}
	slices.Sort(listedReaders)
	slices.Sort(listedConfirmers)
	if !slices.Equal(readers, listedReaders) {
		t.Errorf("the production functions of internal/kvwatch that read the stream state (bus.KeyValue.ReadStreamState) are %v, and the routes name %v: "+
			"give each reader a route whose row makes it the first observer of a rollback, and take out a route whose reader is gone", readers, listedReaders)
	}
	if !slices.Equal(confirmers, listedConfirmers) {
		t.Errorf("the production callers of Watcher.confirmStream are %v, and the routes name %v: "+
			"give each caller a route whose row makes it the first observer of a rollback, and take out a route whose caller is gone", confirmers, listedConfirmers)
	}
	for _, route := range streamStateRoutes {
		t.Run(route.row, route.run)
	}
}

// streamStateReads is every production function of this package that reads the bucket's stream
// state (a selection of bus.KeyValue.ReadStreamState), and every one that calls Watcher.confirmStream,
// each named Type.method, or by its name for a function, and sorted. It type-checks the package's
// own source with every import an empty stub but bus, whose stub declares KeyValue with the package
// path, the name and the methods reflect reads from the real type (busKeyValueStub). So each
// selector is resolved against its receiver's declared type, whatever the expression that holds it:
// the watcher's kv field, a parameter, a local copy of either, or Watcher.KV's result. A selector
// named ReadStreamState or confirmStream that the checker resolved to any other method, or could not
// resolve at all, fails the test: a read of the stream state through another path is never missed.
func streamStateReads(t *testing.T) (readers, confirmers []string) {
	t.Helper()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("list the package's Go files: %v", err)
	}
	positions := token.NewFileSet()
	var files []*ast.File
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(positions, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		files = append(files, file)
	}
	if len(files) == 0 {
		t.Fatal("found no production Go file of internal/kvwatch in the test's directory")
	}
	busPackage, readStreamState := busKeyValueStub(t)
	info := &types.Info{Selections: map[*ast.SelectorExpr]*types.Selection{}}
	config := types.Config{Importer: stubImports{busPackage.Path(): busPackage}, Error: func(error) {}}
	checked, _ := config.Check("github.com/sjawhar/envoy/internal/kvwatch", positions, files, info)
	watcher := checked.Scope().Lookup("Watcher")
	if watcher == nil {
		t.Fatal("internal/kvwatch declares no Watcher")
	}
	confirmStream, _, _ := types.LookupFieldOrMethod(types.NewPointer(watcher.Type()), true, checked, "confirmStream")
	if confirmStream == nil {
		t.Fatal("kvwatch.Watcher has no method confirmStream")
	}
	targets := map[string]types.Object{"ReadStreamState": readStreamState, "confirmStream": confirmStream}
	sites := map[string]map[string]bool{"ReadStreamState": {}, "confirmStream": {}}
	for _, file := range files {
		for _, decl := range file.Decls {
			site := declarationName(decl)
			ast.Inspect(decl, func(node ast.Node) bool {
				selector, ok := node.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				target, ok := targets[selector.Sel.Name]
				if !ok {
					return true
				}
				if selection := info.Selections[selector]; selection == nil || selection.Obj() != target {
					t.Errorf("%s: %s in %s resolves to no selection of %s: name the receiver here so its read of the stream state has a route",
						positions.Position(selector.Pos()), types.ExprString(selector), site, target)
					return true
				}
				sites[selector.Sel.Name][site] = true
				return true
			})
		}
	}
	return slices.Sorted(maps.Keys(sites["ReadStreamState"])), slices.Sorted(maps.Keys(sites["confirmStream"]))
}

// declarationName names decl as streamStateReads reports a site: Type.method for a method, its name
// for a function, and "a package-level declaration" for any other.
func declarationName(decl ast.Decl) string {
	function, ok := decl.(*ast.FuncDecl)
	if !ok {
		return "a package-level declaration"
	}
	if function.Recv == nil || len(function.Recv.List) == 0 {
		return function.Name.Name
	}
	receiver := function.Recv.List[0].Type
	if star, ok := receiver.(*ast.StarExpr); ok {
		receiver = star.X
	}
	switch generic := receiver.(type) {
	case *ast.IndexExpr:
		receiver = generic.X
	case *ast.IndexListExpr:
		receiver = generic.X
	}
	return types.ExprString(receiver) + "." + function.Name.Name
}

// busKeyValueStub is a stub of package bus that declares KeyValue alone, with the package path, the
// name and every method reflect reads from the real bus.KeyValue, each with no parameters, since no
// row reads a signature. It returns the stub and its ReadStreamState method.
func busKeyValueStub(t *testing.T) (*types.Package, types.Object) {
	t.Helper()
	keyValue := reflect.TypeFor[bus.KeyValue]()
	stub := types.NewPackage(keyValue.PkgPath(), path.Base(keyValue.PkgPath()))
	name := types.NewTypeName(token.NoPos, stub, keyValue.Name(), nil)
	named := types.NewNamed(name, types.NewStruct(nil, nil), nil)
	stub.Scope().Insert(name)
	var readStreamState types.Object
	for i := range keyValue.NumMethod() {
		receiver := types.NewParam(token.NoPos, stub, "kv", named)
		method := types.NewFunc(token.NoPos, stub, keyValue.Method(i).Name, types.NewSignatureType(receiver, nil, nil, nil, nil, false))
		named.AddMethod(method)
		if method.Name() == "ReadStreamState" {
			readStreamState = method
		}
	}
	stub.MarkComplete()
	if readStreamState == nil {
		t.Fatalf("%s.%s has no method ReadStreamState: the inventory reads the stream state through it", keyValue.PkgPath(), keyValue.Name())
	}
	return stub, readStreamState
}

// stubImports imports each package as an empty one but those it holds, so streamStateReads
// type-checks this package's own source with nothing built for its imports.
type stubImports map[string]*types.Package

func (s stubImports) Import(importPath string) (*types.Package, error) {
	if stub, ok := s[importPath]; ok {
		return stub, nil
	}
	stub := types.NewPackage(importPath, path.Base(importPath))
	stub.MarkComplete()
	s[importPath] = stub
	return stub, nil
}

// The watcher's own watch reads the stream before it creates its watcher. After the listener's
// disconnect hook (Disconnected) and its reconnect hook's Rewatch, as a NATS restart that lost the
// stream's tail makes them, that read is the first to find the stream back at a lower sequence, and
// it finds it while the copy does not follow its bucket. It takes the transition there: the read it
// installs is already the first of a new revision-space epoch, its one consumer is a full read, and
// it schedules no second.
func rollbackSeenBySetup(t *testing.T) {
	r := newRollbackRig(t)
	eventually(t, "the first read's completion", r.w.Following)
	r.rollBack(t)
	r.w.Disconnected()
	r.observing()
	if err := r.w.Rewatch(testContext(t), r.watched); err != nil {
		t.Fatalf("the reconnect hook's Rewatch after the cut: %v", err)
	}
	r.requireReplacement(t, "the Rewatch")
	eventually(t, "the Rewatch's read to complete", r.w.Following)
	r.requireRolledBack(t)
}

// Check, the stores' health probe, can be the first to read the stream back at a lower sequence. It
// takes the transition and starts one repair, rather than only recording an error for the
// self-health rebuild, and a second Check of the same rollback joins that repair.
func rollbackSeenByCheck(t *testing.T) {
	r := newRollbackRig(t)
	eventually(t, "the first read's completion", r.w.Following)
	r.rollBack(t)
	r.observing()
	for range 2 {
		if err := r.w.Check(); err != nil {
			t.Fatalf("Check after the cut: %v", err)
		}
		r.requireRepairDue(t, "Check")
	}
	r.repair(t)
	r.requireRolledBack(t)
}

// The stream probe can be the first to read the stream back at a lower sequence (probe, through
// confirmStream). It takes the transition and schedules one repair, and the next probe of the same
// rollback joins it.
func rollbackSeenByTheProbe(t *testing.T) {
	r := newRollbackRig(t)
	eventually(t, "the first read's completion", r.w.Following)
	r.rollBack(t)
	r.observing()
	for range 2 {
		r.timers.last(t, probeEvery).fire()
		r.requireRepairDue(t, "the stream probe")
	}
	r.repair(t)
	r.requireRolledBack(t)
}

// The gate on a record delivered while the copy follows, on a confirmation older than 4 s, can be
// the first to read the stream back at a lower sequence (applyCurrent, when confirmation sends a
// read through confirmStream). The record that waited, one of the revision space before the
// rollback (K's own record at its newer revision), never reaches the copy, and the watcher repairs
// the copy with one full read.
func rollbackSeenByTheRecordGate(t *testing.T) {
	records := make(chan jetstream.KeyValueEntry)
	r := newRollbackRig(t, injecting(records))
	eventually(t, "the first read's completion", r.w.Following)
	old := jetStreamEntry(t, r.kv, rollbackKey)
	r.rollBack(t)
	r.observing()
	applied := r.cache.appliedCount()
	r.now.advance(staleConfirmation)
	records <- old
	testwait.Until(t, "the gate's read of the stream to stop the copy following, or the old record to reach the copy", func() (string, bool) {
		crossed, following := r.cache.appliedSince(applied), r.w.Following()
		return fmt.Sprintf("records applied since the injection %+v, Following %v", crossed, following), len(crossed) > 0 || !following
	})
	if crossed := r.cache.appliedSince(applied); len(crossed) != 0 {
		t.Fatalf("the record of K at %d, delivered on a %v-old confirmation after the stream went back to %d, reached the copy (%+v): "+
			"want the gate's read of the stream to find the rollback and hold the record out of the copy", cachedRevision, staleConfirmation, restoredRevision, crossed)
	}
	r.requireRepairDue(t, "the record gate")
	r.repair(t)
	r.requireRolledBack(t)
	for _, entry := range r.cache.appliedSince(applied) {
		if entry.Key == rollbackKey && entry.Revision == cachedRevision {
			t.Fatalf("the record of K at %d that waited at the gate reached the copy after the repair began: want it dropped with the revision space it came from", cachedRevision)
		}
	}
}

// The check before a read completes can be the first to read the stream back at a lower sequence
// (completeRead, through confirmStream): the first read's end is held while the stream goes back
// under it. That read completes nothing, and one replacement read completes.
func rollbackSeenByTheCompletion(t *testing.T) {
	held := newHeldEnd(t)
	r := newRollbackRig(t, held.step())
	wait(t, held.reached, "the first read to deliver every record")
	eventually(t, "the first read's scan to apply K at its newer revision", func() bool {
		value, _ := r.cache.value(rollbackKey)
		return value == revisionValue(cachedRevision)
	})
	r.rollBack(t)
	r.observing()
	held.let()
	wait(t, held.handled, "the first read's end to be handled")
	if done := r.cache.completions(); len(done) != 0 {
		t.Fatalf("the read under way when the stream went back to %d completed %+v: want the completion check to find the rollback and complete nothing", restoredRevision, done)
	}
	r.requireRepairDue(t, "the completion check")
	r.repair(t)
	r.requireRolledBack(t)
}

// WaitCaughtUp, the barrier before a chunk collection, can be the first to read the stream back at
// a lower sequence. Its answer is no proof of catch-up, though the copy has applied past the
// restored last sequence, and it takes the transition and schedules one repair.
func rollbackSeenByWaitCaughtUp(t *testing.T) {
	r := newRollbackRig(t)
	eventually(t, "the first read's completion", r.w.Following)
	r.rollBack(t)
	r.observing()
	progress, err := r.w.WaitCaughtUp(testContext(t), heldBarrierBound)
	if err != nil {
		t.Fatalf("WaitCaughtUp after the cut: %v", err)
	}
	if progress.CaughtUp {
		t.Fatalf("WaitCaughtUp = %+v on a stream back at %d under a copy that applied K at %d: want no catch-up proof from the answer that found the rollback",
			progress, restoredRevision, cachedRevision)
	}
	r.requireRepairDue(t, "WaitCaughtUp")
	r.repair(t)
	r.requireRolledBack(t)
}

// rollbackRig is one row's watcher on a bucket of a server of its own, which the row cuts back from
// cachedRevision records to restoredRevision under the same creation time (rollBack). Every wait the
// watcher arms is the test's (timers), its record gate measures on the test's clock (now), and the
// test reads and writes the bucket through its own connection (admin, kv).
type rollbackRig struct {
	server  *testnats.Server
	admin   *natsgo.Conn
	watched *natsgo.Conn
	kv      bus.KeyValue
	cache   *valuesCache
	w       *kvwatch.Watcher
	now     *clock
	timers  *pending
	// creates follows every consumer create on the bucket's stream from just before the cut.
	creates *testnats.ConsumerCreates
	// epoch is the watcher's epoch before the rollback, the epoch every handle taken before it
	// carries; created is the stream's creation time, which the rollback keeps.
	epoch   uint64
	created time.Time
	// mark is how many waits the watcher had armed, reads how many reads had begun and completed how
	// many had completed, as the row's observer was about to read the stream (observing). fired is
	// every wait fireArmed fired.
	mark, reads, completed int
	fired                  map[*pendingWait]bool
}

// newRollbackRig starts a server of the row's own, writes the bucket's records 1 to cachedRevision
// (K at restoredRevision and at cachedRevision, a filler key at every other revision), and starts a
// watcher on its own connection, whose first watches go as steps say.
func newRollbackRig(t *testing.T, steps ...watchStep) *rollbackRig {
	t.Helper()
	server, uri := testnats.Start(t)
	r := &rollbackRig{
		server:  server,
		admin:   reconnectingConn(t, uri, "test"),
		watched: reconnectingConn(t, uri, "watcher"),
		cache:   newValuesCache(),
		now:     newClock(),
		timers:  &pending{},
		fired:   map[*pendingWait]bool{},
	}
	// Two revisions of each key are kept, so K's record at restoredRevision is still in the stream
	// once K is written again at cachedRevision, and the cut leaves it K's last.
	kv, err := bus.EnsureKeyValue(testContext(t), r.admin, jetStream(t, r.admin), &natsgo.KeyValueConfig{Bucket: testBucketName, History: 2})
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	r.kv = kv
	filler := 0
	for revision := uint64(1); revision <= cachedRevision; revision++ {
		key := rollbackKey
		if revision != restoredRevision && revision != cachedRevision {
			filler++
			key = fmt.Sprintf("f%02d", filler)
		}
		written, err := kv.Put(key, []byte(revisionValue(revision)))
		if err != nil || written != revision {
			t.Fatalf("put %s as the bucket's record %d: revision %d, %v", key, revision, written, err)
		}
	}
	watched, err := bus.OpenKeyValue(testContext(t), r.watched, jetStream(t, r.watched), testBucketName)
	if err != nil {
		t.Fatalf("open the bucket on the watcher's connection: %v", err)
	}
	if len(steps) > 0 {
		watched = scripted(watched, steps...).handle()
	}
	r.w = kvwatch.New("test cache", watched, r.cache, kvwatch.WithNow(r.now.Now),
		kvwatch.WithAfterFunc(r.timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(r.timers.idleFunc()))
	t.Cleanup(r.w.Stop)
	r.w.Start()
	return r
}

// reconnectingConn is a connection named for the test and role that reconnects forever, every
// rollbackReconnectWait: testnats.Connect's never reconnects, and the cut restarts the server,
// which the watcher's subscription and the test's own must outlive, as the listener's connection
// outlives it (bus.Connect). The server is the row's own, so no other test meets the connection.
func reconnectingConn(t *testing.T, uri, role string) *natsgo.Conn {
	t.Helper()
	conn, err := natsgo.Connect(uri, natsgo.Name(t.Name()+" "+role), natsgo.MaxReconnects(-1), natsgo.ReconnectWait(rollbackReconnectWait))
	if err != nil {
		t.Fatalf("connect the %s connection: %v", role, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// rollBack takes the bucket's stream back to its restoredRevision-th record under the same creation
// time, while the copy holds K at cachedRevision. The watcher's consumer is held lost from before the
// cut (testnats.HoldConsumerLost), as the restart loses it, so nats.go puts no consumer in its place
// and the watcher is delivered nothing more; every consumer create from just before the cut is
// followed (creates). The cut (testnats.Server.CutStream) keeps the first restoredRevision records of
// the stream's first message block, which are all the same size, and restarts the server, and the
// row's connections reconnect. rollBack returns once the test's own reads find the stream, with its
// creation time, back at restoredRevision and K's value back at that revision.
func (r *rollbackRig) rollBack(t *testing.T) {
	t.Helper()
	if value, _ := r.cache.value(rollbackKey); value != revisionValue(cachedRevision) {
		t.Fatalf("before the cut the copy holds K = %q, want %q: the rollback must take back a newer cached value", value, revisionValue(cachedRevision))
	}
	const stream = "KV_" + testBucketName
	js := jetStream(t, r.admin)
	info, err := js.StreamInfo(stream)
	if err != nil || info.State.LastSeq != cachedRevision {
		t.Fatalf("before the cut the stream reads %+v, %v: want its last sequence %d", info, err, cachedRevision)
	}
	r.epoch, r.created = r.w.Epoch(), info.Created
	consumers := testConsumers(t, r.admin)
	if len(consumers) != 1 {
		t.Fatalf("before the cut the stream's consumers are %v, want the watcher's one", consumers)
	}
	testnats.HoldConsumerLost(t, r.admin, stream, consumers[0])
	r.creates = testnats.FollowConsumerCreates(t, r.admin, stream)
	conns := []*natsgo.Conn{r.admin, r.watched}
	before := []uint64{r.admin.Stats().Reconnects, r.watched.Stats().Reconnects}
	size, kept := r.server.CutStream(t, stream, func(size int64) int64 { return size / cachedRevision * restoredRevision })
	t.Logf("cut the stream's first message block from %d bytes to %d and removed the stream's index", size, kept)
	awaitReconnected(t, conns, before)
	cut := testwait.Until(t, "the cut stream and K to answer the test's reads", func() (cutState, bool) {
		info, err := js.StreamInfo(stream)
		if err != nil {
			return cutState{Err: fmt.Sprintf("read the stream: %v", err)}, false
		}
		entry, err := r.kv.Legacy().Get(rollbackKey)
		if err != nil {
			return cutState{Err: fmt.Sprintf("get K: %v", err)}, false
		}
		return cutState{LastSeq: info.State.LastSeq, Created: info.Created, Revision: entry.Revision(), Value: string(entry.Value())}, true
	})
	if cut.LastSeq != restoredRevision || !cut.Created.Equal(r.created) || cut.Revision != restoredRevision || cut.Value != revisionValue(restoredRevision) {
		t.Fatalf("after the cut the stream and K read %+v: want the last sequence %d under the creation time %v, and K at %d = %q",
			cut, restoredRevision, r.created, restoredRevision, revisionValue(restoredRevision))
	}
}

// cutState is what the test's own reads found of the stream and of K once the cut server answered.
type cutState struct {
	LastSeq  uint64
	Created  time.Time
	Revision uint64
	Value    string
	Err      string
}

// awaitReconnected waits until each of conns has reconnected more times than before says it had
// before the cut, is CONNECTED and answers a flush, as the bus's own cut rows wait
// (awaitReconnectsAfterCut): the count is read before the status, so a CONNECTED read from before
// an attempt that failed cannot pass.
func awaitReconnected(t *testing.T, conns []*natsgo.Conn, before []uint64) {
	t.Helper()
	testwait.Until(t, "the test's and the watcher's connections to reconnect after the cut", func() (string, bool) {
		for i, conn := range conns {
			reconnects := conn.Stats().Reconnects
			if status := conn.Status(); status != natsgo.CONNECTED || reconnects <= before[i] {
				return fmt.Sprintf("%s: status %v, %d reconnects since the cut", conn.Opts.Name, status, reconnects-before[i]), false
			}
			if err := conn.Flush(); err != nil {
				return fmt.Sprintf("%s: flush: %v", conn.Opts.Name, err), false
			}
		}
		return "every connection reconnected", true
	})
}

// observing records, as the row's observer is about to read the stream, the waits the watcher has
// armed, the reads begun and the reads completed, which the repair's checks count from.
func (r *rollbackRig) observing() {
	r.mark = r.timers.count()
	r.reads, r.completed = len(r.cache.reads()), len(r.cache.completions())
}

// requireRepairDue fails the test unless observer's read of the stream took the rollback transition
// at once: the copy no longer follows its bucket, and its one repair is due or under way, so the
// copy needs no read beyond it (NeedsRead, which the listener's self-health rebuild reads).
func (r *rollbackRig) requireRepairDue(t *testing.T, observer string) {
	t.Helper()
	if following, needsRead := r.w.Following(), r.w.NeedsRead(); following || needsRead {
		t.Fatalf("after %s read the stream back at %d under the same creation time, with the copy at K's revision %d: Following %v, NeedsRead %v; "+
			"want the rollback transition to have stopped the copy following and scheduled its one repair", observer, restoredRevision, cachedRevision, following, needsRead)
	}
}

// repair fires the repair the observation scheduled (fireArmed) until a read completes.
func (r *rollbackRig) repair(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the rollback's one repair read to complete", func() (string, bool) {
		r.fireArmed()
		following := r.w.Following()
		return fmt.Sprintf("Following %v, reads begun %+v", following, r.cache.reads()), following
	})
}

// fireArmed fires each wait the watcher armed since the observation that is still armed and that
// fireArmed has not fired, but the stream probes and the report of a stop nobody repaired: the
// re-read a rollback transition schedules is one of them, whatever its delay.
func (r *rollbackRig) fireArmed() {
	for _, armed := range r.timers.since(r.mark) {
		if r.fired[armed] || armed.stopped.Load() || armed.delay == probeEvery || armed.delay == bus.RepairGrace {
			continue
		}
		r.fired[armed] = true
		armed.fire()
	}
}

// requireReplacement fails the test unless the one read begun since the observation, by what, is
// the first of a new revision-space epoch, at the restored last sequence, and the watcher's epoch.
func (r *rollbackRig) requireReplacement(t *testing.T, what string) {
	t.Helper()
	reads := r.cache.reads()
	if len(reads) != r.reads+1 {
		t.Fatalf("%d reads began since the rollback was observed (%+v), want exactly one: its repair", len(reads)-r.reads, reads[r.reads:])
	}
	replacement, epoch := reads[len(reads)-1], r.epoch+1
	if !replacement.Recreated || replacement.Epoch != epoch || replacement.LastSeq != restoredRevision || r.w.Epoch() != epoch {
		t.Fatalf("%s began the read %+v, with the watcher at epoch %d: want the first read of the new revision-space epoch %d (Recreated) at the restored last sequence %d",
			what, replacement, r.w.Epoch(), epoch, restoredRevision)
	}
}

// requireRolledBack fails the test unless the repair of the rollback holds, once its read has
// completed: that read was the first of the new epoch and the one read completed since the
// observation; the copy holds K's restored value, and the stream's key the rollback removed is out
// of it; a write of K after the rollback reaches the copy; a Put, an Apply and an Evict through a
// handle taken before the rollback are each Dropped, at revisions above both of K's; and the one
// consumer created since the cut is a full read, with no resumed read and no second repair, even
// once every wait armed since the observation has fired.
func (r *rollbackRig) requireRolledBack(t *testing.T) {
	t.Helper()
	r.requireReplacement(t, "the repair")
	if done := r.cache.completions(); len(done) != r.completed+1 || done[len(done)-1].Epoch != r.epoch+1 {
		t.Fatalf("reads completed since the rollback was observed %+v, want exactly one, of the new epoch %d", done[r.completed:], r.epoch+1)
	}
	value, _ := r.cache.value(rollbackKey)
	_, removed := r.cache.value(removedKey)
	_, kept := r.cache.value(keptKey)
	if value != revisionValue(restoredRevision) || removed || !kept {
		t.Fatalf("after the repair K = %q, %s held %v, %s held %v: want K's restored value %q, the key the rollback removed out and the one it kept in",
			value, removedKey, removed, keptKey, kept, revisionValue(restoredRevision))
	}

	later := uint64(restoredRevision + 1)
	written, err := r.kv.Put(rollbackKey, []byte(revisionValue(later)))
	if err != nil || written != later {
		t.Fatalf("put K after the rollback: revision %d, %v; want %d", written, err, later)
	}
	eventually(t, "the write of K after the rollback to reach the copy", func() bool {
		value, _ := r.cache.value(rollbackKey)
		return value == revisionValue(later)
	})

	put, apply, evict := r.cache.preRollbackResults(r.w, r.epoch)
	if held, _ := r.cache.value(rollbackKey); put != kvwatch.Dropped || apply != kvwatch.Dropped || evict != kvwatch.Dropped || held != revisionValue(later) {
		t.Fatalf("through a handle of the epoch %d before the rollback, at revisions %d to %d: Put %d, Apply %d, Evict %d, and K = %q; want each Dropped (%d) and K still %q",
			r.epoch, preRollbackRevision, preRollbackRevision+2, put, apply, evict, held, kvwatch.Dropped, revisionValue(later))
	}

	r.fireArmed()
	if creates := r.creates.Take(t); len(creates) != 1 || creates[0].DeliverPolicy != "last_per_subject" {
		t.Fatalf("the consumer creates since the cut are %+v: want exactly one, a full read by last per subject, and no resumed read by start sequence nor second repair "+
			"(nats.go's own replacement of the held-lost consumer reads as a create by start sequence too, should a stall outlast the hold's heartbeats)", creates)
	}
}

// valuesCache is a recording Cache, as seen is, whose copy keeps each record's value, so a row reads
// which of a key's revisions the copy holds. It records every record it was handed (Apply), every
// read that began and every read that completed.
type valuesCache struct {
	mu        sync.Mutex
	values    kvwatch.Copy[string]
	applied   []kvwatch.Entry
	begun     []kvwatch.Read
	completed []kvwatch.Read
}

func newValuesCache() *valuesCache {
	return &valuesCache{values: kvwatch.NewCopy(kvwatch.Rows[string]{Decode: func(entry kvwatch.Entry) (string, bool, error) {
		return string(entry.Value), true, nil
	}})}
}

func (c *valuesCache) Apply(entry kvwatch.Entry, _ kvwatch.Read) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.applied = append(c.applied, entry)
	_ = c.values.Delivered(entry)
}

func (c *valuesCache) BeginRead(read kvwatch.Read) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.values.BeginRead(read)
	c.begun = append(c.begun, read)
}

func (c *valuesCache) CompleteRead(read kvwatch.Read) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.values.CompleteRead()
	c.completed = append(c.completed, read)
}

// value is the value the copy holds for key.
func (c *valuesCache) value(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.values.Get(key)
}

// reads is every read that began, and completions every read that completed, in order.
func (c *valuesCache) reads() []kvwatch.Read {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.begun)
}

func (c *valuesCache) completions() []kvwatch.Read {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.completed)
}

// appliedCount is how many records the cache has been handed, and appliedSince each record it was
// handed after the first n.
func (c *valuesCache) appliedCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.applied)
}

func (c *valuesCache) appliedSince(n int) []kvwatch.Entry {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.applied[n:])
}

// preRollbackResults hands the copy K's three local results, each through a handle of epoch, as a
// store's write sites do once a KV call answered (kvwatch.Copy.Put, Apply and Evict), at revisions
// from preRollbackRevision up, and returns what became of each.
func (c *valuesCache) preRollbackResults(w *kvwatch.Watcher, epoch uint64) (put, apply, evict kvwatch.Outcome) {
	c.mu.Lock()
	defer c.mu.Unlock()
	put = c.values.Put(w, epoch, rollbackKey, "a put through a pre-rollback handle", preRollbackRevision)
	apply, _ = c.values.Apply(w, epoch, kvwatch.Entry{Key: rollbackKey, Op: kvwatch.OpPut, Value: []byte("an apply through a pre-rollback handle"), Revision: preRollbackRevision + 1})
	evict = c.values.Evict(w, epoch, rollbackKey, preRollbackRevision+2)
	return put, apply, evict
}

// count is how many waits the watcher has armed through afterFunc.
func (p *pending) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.waits)
}

// since is every wait the watcher armed through afterFunc from the mark-th on, in order.
func (p *pending) since(mark int) []*pendingWait {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.waits[mark:])
}
