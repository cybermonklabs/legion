package kvwatch_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"math"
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
	"github.com/sjawhar/envoy/internal/bus/bustest"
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
// reader is the production function that reads it (bus.KeyValue.ReadStreamState), one that a
// declaration other than a key scan reaches (streamStateReads); caller is the function whose call
// of reader is this route, where reader serves more than one (confirmStream).
// run is the route's behavioral row.
type streamStateRoute struct {
	row, reader, caller string
	run                 func(t *testing.T)
}

// streamStateRoutes is every route by which the watcher reads its bucket's stream state, in the
// order of the rollback route inventory. TestEveryStreamStateReadUsesTheRollbackTransition fails
// for a production read of the stream state that a declaration other than a key scan reaches, or a
// caller of confirmStream, that no route names. A read that only the key scans reach is their own
// read of the stream for their key listing, which feeds no copy, and has no route.
var streamStateRoutes = []streamStateRoute{
	{row: "setup-reconnect", reader: "Watcher.watch", run: rollbackSeenBySetup},
	{row: "certification-bracket", reader: "Watcher.bracketRead", run: rollbackSeenByBracket},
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
// The source inventory fails for a production read of the stream state that a declaration other
// than a key scan reaches (streamStateReads), or a caller of confirmStream, that no route names.
// Each route's row makes its reader the first observer of the rollback and holds every other: the
// stream probes and re-reads are the test's own waits (pending), and only the probe row fires a
// probe before the observation; the record gate waits on the test's clock (WithNow), which only
// the record-gate row moves; the watcher's consumer is held lost through the cut
// (testnats.HoldConsumerLost), so no record reaches the watcher but the one the record-gate row
// injects; only the completion row has a read under way at the cut; and Check, WaitCaughtUp and
// Rewatch each run in their own row alone. A row asserts the transition as soon as its observer
// has answered, and the restored copy only after the repair it scheduled.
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
		t.Errorf("the production functions of internal/kvwatch that read the stream state (bus.KeyValue.ReadStreamState) and that a declaration other than a key scan reaches are %v, and the routes name %v: "+
			"give each reader a route whose row makes it the first observer of a rollback, and take out a route whose reader is gone", readers, listedReaders)
	}
	if !slices.Equal(confirmers, listedConfirmers) {
		t.Errorf("the production callers of Watcher.confirmStream that a declaration other than a key scan reaches are %v, and the routes name %v: "+
			"give each caller a route whose row makes it the first observer of a rollback, and take out a route whose caller is gone", confirmers, listedConfirmers)
	}
	for _, route := range streamStateRoutes {
		t.Run(route.row, route.run)
	}
}

// streamStateReads is every production function of this package that reads the bucket's stream
// state (a selection of bus.KeyValue.ReadStreamState), and every one that calls
// Watcher.confirmStream, each named Type.method, or by its name for a function, and sorted, but for
// one that only the key scans reach. A key scan is a declaration with a KeyScan among its results,
// chosen by that type and not by name (ScanExistingKeys and its kin, drainScan and
// scanFirstDelivery among them); what only they reach is their own read of the stream for their key
// listing, which feeds no copy. Every other declaration of the package is a root, and a site is
// kept when a root reaches it, itself included, through the functions and methods of this package
// that the declarations it reaches refer to (types.Info.Uses): a call, or a function used as a
// value. So a read that a function value New or an option stores reaches is kept, and so is a
// site in a declaration that is not a function.
//
// It type-checks the package's own source with every import an empty stub but bus, whose stub
// declares KeyValue with the package path, the name and the methods reflect reads from the real
// type (busKeyValueStub). So each selector is resolved against its receiver's declared type,
// whatever the expression that holds it: the watcher's kv field, a parameter, a local copy of
// either, or Watcher.KV's result. A selector named ReadStreamState or confirmStream that the
// checker resolved to any other method, or could not resolve at all, fails the test wherever it
// is, reached or not: a read of the stream state through another path is never missed.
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
	info := &types.Info{
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	config := types.Config{Importer: stubImports{busPackage.Path(): busPackage}, Error: func(error) {}}
	checked, _ := config.Check("github.com/sjawhar/envoy/internal/kvwatch", positions, files, info)
	watcher := checked.Scope().Lookup("Watcher")
	if watcher == nil {
		t.Fatal("internal/kvwatch declares no Watcher")
	}
	keyScan := checked.Scope().Lookup("KeyScan")
	if keyScan == nil {
		t.Fatal("internal/kvwatch declares no KeyScan")
	}
	confirmStream, _, _ := types.LookupFieldOrMethod(types.NewPointer(watcher.Type()), true, checked, "confirmStream")
	if confirmStream == nil {
		t.Fatal("kvwatch.Watcher has no method confirmStream")
	}
	targets := map[string]types.Object{"ReadStreamState": readStreamState, "confirmStream": confirmStream}
	// Each site's declared function, nil for a declaration that is not a function.
	sites := map[string]map[string]*types.Func{"ReadStreamState": {}, "confirmStream": {}}
	// refers holds the functions and methods of this package each function's declaration refers
	// to, and pending the reached functions whose references are not yet followed: at first every
	// root, and what a declaration that is not a function, itself a root, refers to.
	refers := map[*types.Func][]*types.Func{}
	var pending []*types.Func
	for _, file := range files {
		for _, decl := range file.Decls {
			site := declarationName(decl)
			var declared *types.Func
			if function, ok := decl.(*ast.FuncDecl); ok {
				declared, _ = info.Defs[function.Name].(*types.Func)
				if declared != nil && !returns(declared, keyScan) {
					pending = append(pending, declared)
				}
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.Ident:
					used, ok := info.Uses[node].(*types.Func)
					if !ok || used.Pkg() != checked {
						return true
					}
					if declared == nil {
						pending = append(pending, used.Origin())
					} else {
						refers[declared] = append(refers[declared], used.Origin())
					}
				case *ast.SelectorExpr:
					target, ok := targets[node.Sel.Name]
					if !ok {
						return true
					}
					if selection := info.Selections[node]; selection == nil || selection.Obj() != target {
						t.Errorf("%s: %s in %s resolves to no selection of %s: name the receiver here so its read of the stream state has a route",
							positions.Position(node.Pos()), types.ExprString(node), site, target)
						return true
					}
					sites[node.Sel.Name][site] = declared
				}
				return true
			})
		}
	}
	reached := map[*types.Func]bool{}
	for len(pending) > 0 {
		function := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if !reached[function] {
			reached[function] = true
			pending = append(pending, refers[function]...)
		}
	}
	kept := func(found map[string]*types.Func) []string {
		var names []string
		for site, declared := range found {
			if declared == nil || reached[declared] {
				names = append(names, site)
			}
		}
		slices.Sort(names)
		return names
	}
	return kept(sites["ReadStreamState"]), kept(sites["confirmStream"])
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

// returns reports whether one of function's results is typeName's type or a pointer to it.
func returns(function *types.Func, typeName types.Object) bool {
	results := function.Signature().Results()
	for i := range results.Len() {
		result := results.At(i).Type()
		if pointer, ok := result.(*types.Pointer); ok {
			result = pointer.Elem()
		}
		if named, ok := result.(*types.Named); ok && named.Obj() == typeName {
			return true
		}
	}
	return false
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
	if err := r.w.Rewatch(testwait.Context(t), r.watched); err != nil {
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
	progress, err := r.w.WaitCaughtUp(testwait.Context(t), 0)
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
	return newRollbackRigWith(t, rollbackSetup{}, steps...)
}

// rollbackSetup is what a row adds to the rig's watcher: options after the rig's own, a wrap of the
// watcher's first handle (its reads of the stream, say), around the steps' script, and whether the
// watcher starts on the bucket before the rig writes its records (startEmpty): its first read is
// then of a stream that held no message, the read certified complete that a resume needs a proof
// from, and the copy follows the records as they are written.
type rollbackSetup struct {
	options    []kvwatch.Option
	wrap       func(bus.KeyValue) bus.KeyValue
	startEmpty bool
}

// certifyingRollback is setup with the rows' resume age added (kvwatch.WithResumeAge), for a row
// that asserts the repair's resume proof: only a watcher with a resume age certifies its reads,
// and only a certified whole read sets the proof. The rig's own watcher keeps no resume age.
func certifyingRollback(setup rollbackSetup) rollbackSetup {
	setup.options = append([]kvwatch.Option{kvwatch.WithResumeAge(resumeAge)}, setup.options...)
	return setup
}

// newRollbackRigWith is newRollbackRig with setup's options and handle.
func newRollbackRigWith(t *testing.T, setup rollbackSetup, steps ...watchStep) *rollbackRig {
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
	kv, err := bus.EnsureKeyValue(testwait.Context(t), r.admin, jetStream(t, r.admin), &natsgo.KeyValueConfig{Bucket: testBucketName, History: 2})
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	r.kv = kv
	write := func() {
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
	}
	if !setup.startEmpty {
		write()
	}
	watched, err := bus.OpenKeyValue(testwait.Context(t), r.watched, jetStream(t, r.watched), testBucketName)
	if err != nil {
		t.Fatalf("open the bucket on the watcher's connection: %v", err)
	}
	if len(steps) > 0 {
		watched = scripted(watched, steps...).handle()
	}
	if setup.wrap != nil {
		watched = setup.wrap(watched)
	}
	options := append([]kvwatch.Option{kvwatch.WithNow(r.now.Now),
		kvwatch.WithAfterFunc(r.timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(r.timers.idleFunc())}, setup.options...)
	r.w = kvwatch.New("test cache", watched, r.cache, options...)
	t.Cleanup(r.w.Stop)
	r.w.Start()
	if setup.startEmpty {
		eventually(t, "the first read's completion", r.w.Following)
		write()
		eventually(t, "the copy to follow the bucket's records", func() bool {
			through, _, _ := kvwatch.Through(r.w)
			return through == cachedRevision
		})
	}
	return r
}

// reconnectingConn belongs to a bus client named for the test and role. It reconnects forever,
// every rollbackReconnectWait, so the watcher's subscription and the test's own outlive the cut's
// server restart. The client keeps the wall clock and waits for answers until the shared give-up.
// The server is the row's own, so no other test meets the connection.
func reconnectingConn(t *testing.T, uri, role string) *natsgo.Conn {
	t.Helper()
	return bustest.Client(t, uri, bustest.AnsweredOnTheWallClock(t,
		bus.WithName(t.Name()+" "+role), bus.WithReconnectWait(rollbackReconnectWait))...).Connection()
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
	consumers := testConsumers(t, testwait.Context(t), r.kv)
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
// read that began and every read that completed, and the key of every entry its copy stored
// (Rows.Stored).
type valuesCache struct {
	mu        sync.Mutex
	values    kvwatch.Copy[string]
	applied   []kvwatch.Entry
	begun     []kvwatch.Read
	completed []kvwatch.Read
	stored    []string
}

func newValuesCache() *valuesCache {
	c := &valuesCache{}
	c.values = kvwatch.NewCopy(kvwatch.Rows[string]{
		Decode: func(entry kvwatch.Entry) (string, bool, error) {
			return string(entry.Value), true, nil
		},
		// The copy calls it under c.mu, which each of its callers here holds.
		Stored: func(key, _ string) { c.stored = append(c.stored, key) },
	})
	return c
}

// storedCount is how many times the copy stored an entry for key.
func (c *valuesCache) storedCount(key string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, stored := range c.stored {
		if stored == key {
			n++
		}
	}
	return n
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
	c.values.CompleteRead(read)
	c.completed = append(c.completed, read)
}

func (c *valuesCache) CleanupFences(w *kvwatch.Watcher) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.values.CleanupFences(w)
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

// due is every wait and scan idle wait the watcher armed whose delay is at most d: once a row moves
// its clocks d on, each of them it armed before that move has fallen due. A row fires the ones
// still armed.
func (p *pending) due(d time.Duration) []*pendingWait {
	p.mu.Lock()
	defer p.mu.Unlock()
	var due []*pendingWait
	for _, armed := range slices.Concat(p.waits, p.idles) {
		if armed.delay <= d {
			due = append(due, armed)
		}
	}
	return due
}

// resumeAge is the resume age of the resume rows' watchers (kvwatch.WithResumeAge): past every
// outage a row means to resume after, and short enough that a row moves its fake clocks past it.
const resumeAge = 100 * time.Second

// testStream is the stream of the rows' bucket.
const testStream = "KV_" + testBucketName

// monoClock is the injected monotonic clock (kvwatch.WithMonotonic): how long the fake process has
// run, which a row moves apart from the wall clock (clock) to stand for a suspend.
type monoClock struct {
	mu      sync.Mutex
	elapsed time.Duration
}

func (c *monoClock) Elapsed() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.elapsed
}

func (c *monoClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.elapsed += d
}

// resumeRig is one row's watcher, with a resume age, on a bucket of a server of the row's own: every
// wait the watcher arms is the test's (timers), and it measures on the test's wall and monotonic
// clocks (now, mono), so nothing moves an outage but the row. The test reads and writes the bucket
// through its own connection (admin, kv); the watcher reads through another (watched), whose first
// handle is handle, and logs through logs.
type resumeRig struct {
	server  *testnats.Server
	admin   *natsgo.Conn
	watched *natsgo.Conn
	kv      bus.KeyValue
	handle  bus.KeyValue
	cache   *valuesCache
	w       *kvwatch.Watcher
	now     *clock
	mono    *monoClock
	timers  *pending
	logs    func() []map[string]any
}

// newResumeRig starts the row's server and bucket, writes keys to it, each key's value its own name,
// and starts a watcher with resumeAge and options after the rig's own, whose first watches go as
// steps say; it returns once the watcher's first read has completed.
func newResumeRig(t *testing.T, keys []string, options []kvwatch.Option, steps ...watchStep) *resumeRig {
	t.Helper()
	r := startResumeRig(t, keys, append([]kvwatch.Option{kvwatch.WithResumeAge(resumeAge)}, options...), steps...)
	eventually(t, "the first read's completion", r.w.Following)
	return r
}

// startResumeRig is newResumeRig with options alone, no resume age of the rig's own, and no wait for
// the first read.
func startResumeRig(t *testing.T, keys []string, options []kvwatch.Option, steps ...watchStep) *resumeRig {
	t.Helper()
	server, uri := testnats.Start(t)
	return startResumeRigOn(t, server, uri, uri, keys, options, steps...)
}

// startResumeRigOn is startResumeRig on server, whose client URL is uri, with the watcher's
// connection dialled to watcherURI: uri itself, or a proxy in front of the server
// (testnats.StartProxy), which a row cuts to take the watcher alone off NATS.
func startResumeRigOn(t *testing.T, server *testnats.Server, uri, watcherURI string, keys []string, options []kvwatch.Option, steps ...watchStep) *resumeRig {
	t.Helper()
	logger, logs := jsonLogger(t)
	r := &resumeRig{
		server:  server,
		admin:   reconnectingConn(t, uri, "test"),
		watched: reconnectingConn(t, watcherURI, "watcher"),
		cache:   newValuesCache(),
		now:     newClock(),
		mono:    &monoClock{elapsed: time.Hour},
		timers:  &pending{},
		logs:    logs,
	}
	kv, err := bus.EnsureKeyValue(testwait.Context(t), r.admin, jetStream(t, r.admin), &natsgo.KeyValueConfig{Bucket: testBucketName})
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	r.kv = kv
	for _, key := range keys {
		r.put(t, key, key)
	}
	handle, err := bus.OpenKeyValue(testwait.Context(t), r.watched, jetStream(t, r.watched), testBucketName)
	if err != nil {
		t.Fatalf("open the bucket on the watcher's connection: %v", err)
	}
	r.handle = handle
	if len(steps) > 0 {
		handle = scripted(handle, steps...).handle()
	}
	options = append([]kvwatch.Option{kvwatch.WithNow(r.now.Now), kvwatch.WithMonotonic(r.mono.Elapsed), kvwatch.WithLogger(logger),
		kvwatch.WithAfterFunc(r.timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(r.timers.idleFunc())}, options...)
	r.w = kvwatch.New("test cache", handle, r.cache, options...)
	t.Cleanup(r.w.Stop)
	r.w.Start()
	return r
}

// put writes value under key through the test's connection and returns its revision.
func (r *resumeRig) put(t *testing.T, key, value string) uint64 {
	t.Helper()
	revision, err := r.kv.Put(key, []byte(value))
	if err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
	return revision
}

// del deletes key through the test's connection and returns its marker's revision, the stream's
// last sequence once the delete is stored.
func (r *resumeRig) del(t *testing.T, key string) uint64 {
	t.Helper()
	if err := r.kv.Delete(key); err != nil {
		t.Fatalf("delete %s: %v", key, err)
	}
	return r.lastSeq(t)
}

// lastSeq is the bucket stream's last sequence, read through the test's connection.
func (r *resumeRig) lastSeq(t *testing.T) uint64 {
	t.Helper()
	info, err := jetStream(t, r.admin).StreamInfo(testStream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	return info.State.LastSeq
}

// purge purges the bucket's stream through the test's connection as request says: a subject, a
// floor, or the whole stream.
func (r *resumeRig) purge(t *testing.T, request *natsgo.StreamPurgeRequest) {
	t.Helper()
	if err := jetStream(t, r.admin).PurgeStream(testStream, request); err != nil {
		t.Fatalf("purge the stream (%+v): %v", request, err)
	}
}

// holds waits until the copy holds key with value, or holds no key at all when value is empty.
func (r *resumeRig) holds(t *testing.T, key, value string) {
	t.Helper()
	eventually(t, fmt.Sprintf("the copy to hold %s as %q", key, value), func() bool {
		held, ok := r.cache.value(key)
		if value == "" {
			return !ok
		}
		return ok && held == value
	})
}

// outage advances both of the watcher's clocks by d and reports a disconnect (Disconnected), as the
// listener's disconnect hook does when its connection goes down.
func (r *resumeRig) outage(d time.Duration) {
	r.w.Disconnected()
	r.now.advance(d)
	r.mono.advance(d)
}

// rewatch is the reconnect hook's Rewatch on the watcher's own connection, which opens the bucket
// afresh, and returns once the read it installs has completed.
func (r *resumeRig) rewatch(t *testing.T) {
	t.Helper()
	if err := r.w.Rewatch(testwait.Context(t), r.watched); err != nil {
		t.Fatalf("Rewatch: %v", err)
	}
	eventually(t, "the rewatch's read to complete", r.w.Following)
}

// move installs a read as Rewatch does (kvwatch.WatchOn) on the watcher's first handle, whose
// watches go as steps say.
func (r *resumeRig) move(t *testing.T, steps ...watchStep) {
	t.Helper()
	if err := kvwatch.WatchOn(r.w, scripted(r.handle, steps...).handle()); err != nil {
		t.Fatalf("the move of the watcher: %v", err)
	}
}

// lastRead is the read that began last.
func (r *resumeRig) lastRead(t *testing.T) kvwatch.Read {
	t.Helper()
	reads := r.cache.reads()
	if len(reads) == 0 {
		t.Fatal("no read began")
	}
	return reads[len(reads)-1]
}

// warmUps is every warm-up line the watcher logged, in order.
func (r *resumeRig) warmUps() []map[string]any {
	var lines []map[string]any
	for _, line := range r.logs() {
		if line["msg"] == "test cache cache warm-up" {
			lines = append(lines, line)
		}
	}
	return lines
}

// lastWarmUp is the warm-up line the watcher logged last.
func (r *resumeRig) lastWarmUp(t *testing.T) map[string]any {
	t.Helper()
	lines := r.warmUps()
	if len(lines) == 0 {
		t.Fatal("the watcher logged no warm-up line")
	}
	return lines[len(lines)-1]
}

// refusals is the cause of every record a rewatch logs when its continuity check sent it to a whole
// read, in order: the records that carry a cause beside the revision the copy was complete through
// and the stream's first and last sequences the check compared it with.
func (r *resumeRig) refusals() []string {
	var causes []string
	for _, line := range r.logs() {
		cause, named := line["cause"].(string)
		_, through := line["through"].(float64)
		_, first := line["first_seq"].(float64)
		_, last := line["last_seq"].(float64)
		if named && through && first && last {
			causes = append(causes, cause)
		}
	}
	return causes
}

// requireWholeRead fails the test unless the last read began is a whole read, the one create since
// creates began following is a create by last per subject, and the last refusal names cause (none
// when cause is empty).
func (r *resumeRig) requireWholeRead(t *testing.T, what string, creates *testnats.ConsumerCreates, cause string) {
	t.Helper()
	if read := r.lastRead(t); read.Resumed {
		t.Fatalf("%s began %+v, want a whole read", what, read)
	}
	if got := creates.Take(t); len(got) != 1 || got[0].DeliverPolicy != "last_per_subject" {
		t.Fatalf("%s created %+v, want exactly one consumer, a whole read by last per subject", what, got)
	}
	refusals := r.refusals()
	switch {
	case cause == "" && len(refusals) != 0:
		t.Fatalf("%s logged the continuity refusals %v, want none", what, refusals)
	case cause != "" && (len(refusals) == 0 || refusals[len(refusals)-1] != cause):
		t.Fatalf("%s logged the continuity refusals %v, want the last to name %q", what, refusals, cause)
	}
}

// requireResumed fails the test unless the last read began resumed from from, the one create since
// creates began following is a create by start sequence at from, and the last warm-up line says
// resumed from from with entries live keys.
func (r *resumeRig) requireResumed(t *testing.T, what string, creates *testnats.ConsumerCreates, from uint64, entries int) {
	t.Helper()
	if read := r.lastRead(t); !read.Resumed || read.FromRevision != from {
		t.Fatalf("%s began %+v, want a read resumed from revision %d", what, read, from)
	}
	if got := creates.Take(t); len(got) != 1 || got[0].DeliverPolicy != "by_start_sequence" || got[0].OptStartSeq != from {
		t.Fatalf("%s created %+v, want exactly one consumer, by start sequence at %d", what, got, from)
	}
	line := r.lastWarmUp(t)
	if line["outcome"] != "resumed" || line["from_revision"] != float64(from) || line["entries"] != float64(entries) {
		t.Fatalf("%s logged the warm-up %v, want resumed from revision %d with %d entries", what, line, from, entries)
	}
}

// pausing is a watch whose watcher delivers the bucket's records until the test pauses it (stop),
// and then drops every one it is delivered, as a connection that went down drops what the server
// sends it: the copy stays as it was, behind its bucket, while the row writes.
type pausing struct {
	once  sync.Once
	pause chan struct{}
}

func newPausing(t *testing.T) *pausing {
	p := &pausing{pause: make(chan struct{})}
	t.Cleanup(p.stop)
	return p
}

func (p *pausing) stop() { p.once.Do(func() { close(p.pause) }) }

func (p *pausing) step() watchStep {
	return func(ctx context.Context, kv jetstream.KeyValue, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
		watcher, err := kv.WatchAll(ctx, opts...)
		if err != nil {
			return nil, err
		}
		updates := make(chan jetstream.KeyValueEntry)
		go func() {
			defer close(updates)
			for entry := range watcher.Updates() {
				select {
				case <-p.pause:
					continue
				default:
				}
				select {
				case updates <- entry:
				case <-p.pause:
				}
			}
		}()
		return &forwardedWatcher{KeyWatcher: watcher, updates: updates}, nil
	}
}

// paced is a watch whose watcher hands on each record, and its scan's nil, only once the test lets
// one through (let), so a row paces a read's delivery on its fake clocks. A record drop names is
// never handed on, as a marker purged before the consumer reached it.
type paced struct {
	tokens chan struct{}
	drop   func(jetstream.KeyValueEntry) bool
}

func newPaced(drop func(jetstream.KeyValueEntry) bool) *paced {
	return &paced{tokens: make(chan struct{}, 1024), drop: drop}
}

// let lets n more records, or the scan's nil, through.
func (p *paced) let(n int) {
	for range n {
		p.tokens <- struct{}{}
	}
}

func (p *paced) step() watchStep {
	return func(ctx context.Context, kv jetstream.KeyValue, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
		watcher, err := kv.WatchAll(ctx, opts...)
		if err != nil {
			return nil, err
		}
		updates := make(chan jetstream.KeyValueEntry)
		go func() {
			defer close(updates)
			for entry := range watcher.Updates() {
				if entry != nil && p.drop != nil && p.drop(entry) {
					continue
				}
				select {
				case <-p.tokens:
				case <-ctx.Done():
					for range watcher.Updates() {
					}
					return
				}
				updates <- entry
			}
		}()
		return &forwardedWatcher{KeyWatcher: watcher, updates: updates}, nil
	}
}

// relayed is a watch whose watcher hands on nothing the bucket delivers until the test relays it
// (relay): a row decides which of the records the consumer was delivered reach the watcher, its
// scan's nil among them, and when, as a consumer that went on across a cut of its connection
// hands them on once the connection is back. A record a relay drops is never handed on, as one a
// purge removed before the consumer reached it.
type relayed struct {
	orders chan relayOrder
}

// relayOrder is one relay: each entry the watcher was delivered, in order, dropping every record
// below revision from, through the record at revision until, or through the next nil when until
// is 0. done closes once the watcher has handled the last of them.
type relayOrder struct {
	from, until uint64
	done        chan struct{}
}

func newRelayed() *relayed { return &relayed{orders: make(chan relayOrder, 1)} }

// relay relays the entries from revision from through until (relayOrder), whenever the bucket
// delivers them, and returns once the watcher has handled the last one. Past the last it hands on
// one more nil, which the watcher takes only once it has handled the entry before it, and takes as
// nothing more than a late marker once its scan has ended (consume); so a relay ends at or after
// the scan's nil, which the nil after it would otherwise stand in for.
func (r *relayed) relay(t *testing.T, from, until uint64) {
	t.Helper()
	done := make(chan struct{})
	r.orders <- relayOrder{from: from, until: until, done: done}
	last := fmt.Sprintf("revision %d", until)
	if until == 0 {
		last = "the next nil"
	}
	wait(t, done, fmt.Sprintf("the watcher to handle the relay from revision %d through %s", from, last))
}

func (r *relayed) step() watchStep {
	return func(ctx context.Context, kv jetstream.KeyValue, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
		watcher, err := kv.WatchAll(ctx, opts...)
		if err != nil {
			return nil, err
		}
		updates := make(chan jetstream.KeyValueEntry)
		go func() {
			defer close(updates)
			var held []jetstream.KeyValueEntry
			var order *relayOrder
			delivered := watcher.Updates()
			for {
				select {
				case entry, open := <-delivered:
					if !open {
						return
					}
					held = append(held, entry)
				case next := <-r.orders:
					order = &next
				}
				for order != nil && len(held) > 0 {
					entry := held[0]
					held = held[1:]
					if entry != nil && entry.Revision() < order.from {
						continue
					}
					updates <- entry
					if (entry == nil && order.until == 0) || (entry != nil && entry.Revision() == order.until) {
						updates <- nil
						close(order.done)
						order = nil
					}
				}
			}
		}()
		return &forwardedWatcher{KeyWatcher: watcher, updates: updates}, nil
	}
}

// heldAnswers is a JetStream whose reads of the bucket's stream are sent at once and whose answers,
// while the test holds them (hold), are kept from the watcher until the test lets them go: an
// answer that names the stream as it was when the request was sent and arrives after the watcher's
// state moved on. A held answer that the server gave is kept where its reader reads it
// (heldStream.CachedInfo), after the bus's request returned: the bus answers a request still open
// when its connection is lost with that loss (bus.ErrRequestLostWithConnection), and a test that
// cuts the stream while it holds the answer restarts the server.
type heldAnswers struct {
	jetstream.JetStream
	mu       sync.Mutex
	held     chan struct{}
	answered func()
}

func (k *heldAnswers) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := k.JetStream.Stream(ctx, name)
	k.mu.Lock()
	held, answered := k.held, k.answered
	k.held, k.answered = nil, nil
	k.mu.Unlock()
	if held == nil {
		return stream, err
	}
	if err != nil {
		answered()
		<-held
		return stream, err
	}
	return heldStream{Stream: stream, held: held, answered: answered}, nil
}

// heldStream is a stream the server answered, whose information its reader gets once the test
// lets the answer go; answered closes the test's channel when the reader asks for it.
type heldStream struct {
	jetstream.Stream
	held     <-chan struct{}
	answered func()
}

func (s heldStream) CachedInfo() *jetstream.StreamInfo {
	s.answered()
	<-s.held
	return s.Stream.CachedInfo()
}

// hold keeps the answer of the next read of the stream, and of none after it, until the returned
// let is called; answered closes once that answer is in hand.
func (k *heldAnswers) hold(t *testing.T) (answered <-chan struct{}, let func()) {
	k.mu.Lock()
	defer k.mu.Unlock()
	held, first := make(chan struct{}), make(chan struct{})
	var letOnce, answeredOnce sync.Once
	k.held = held
	k.answered = func() { answeredOnce.Do(func() { close(first) }) }
	let = func() { letOnce.Do(func() { close(held) }) }
	t.Cleanup(let)
	return first, let
}

// handle is kv with its stream reads going through k.
func (k *heldAnswers) handle(kv bus.KeyValue) bus.KeyValue {
	return bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), k)
}

// fenceLen is how many keys the copy's fence holds, and fenceFor the revision it holds for key, for
// a handle of epoch.
func (c *valuesCache) fenceLen() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.values.FenceLen()
}

func (c *valuesCache) fenceFor(epoch uint64, key string) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.values.FenceFor(epoch, key)
}

// put, apply and evict hand the copy one local result through a handle of epoch, as a store's
// write sites do (kvwatch.Copy.Put, Apply, Evict), and return what became of it.
func (c *valuesCache) put(w *kvwatch.Watcher, epoch uint64, key, value string, revision uint64) kvwatch.Outcome {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.values.Put(w, epoch, key, value, revision)
}

func (c *valuesCache) apply(w *kvwatch.Watcher, epoch uint64, entry kvwatch.Entry) kvwatch.Outcome {
	c.mu.Lock()
	defer c.mu.Unlock()
	outcome, _ := c.values.Apply(w, epoch, entry)
	return outcome
}

func (c *valuesCache) evict(w *kvwatch.Watcher, epoch uint64, key string, revision uint64) kvwatch.Outcome {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.values.Evict(w, epoch, key, revision)
}

// apiRequests follows, on conn, the reads of the rows' stream (STREAM.INFO) and the creates of its
// consumers, in the order the server sent them, from the moment it subscribed.
type apiRequests struct {
	conn     *natsgo.Conn
	requests chan *natsgo.Msg
}

func followRequests(t *testing.T, conn *natsgo.Conn) *apiRequests {
	t.Helper()
	a := &apiRequests{conn: conn, requests: make(chan *natsgo.Msg, 256)}
	for _, subject := range []string{"$JS.API.STREAM.INFO." + testStream, "$JS.API.CONSUMER.CREATE." + testStream + ".>"} {
		sub, err := conn.ChanSubscribe(subject, a.requests)
		if err != nil {
			t.Fatalf("follow %s: %v", subject, err)
		}
		t.Cleanup(func() { _ = sub.Unsubscribe() })
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("follow the stream's requests: %v", err)
	}
	return a
}

// take is every request the server sent before a round trip made now, in order: "info" for a read
// of the stream, and "create <deliver policy> <start sequence>" for a consumer create.
func (a *apiRequests) take(t *testing.T) []string {
	t.Helper()
	if err := a.conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("read the stream's requests: %v", err)
	}
	var taken []string
	for {
		select {
		case msg := <-a.requests:
			if strings.HasPrefix(msg.Subject, "$JS.API.STREAM.INFO.") {
				taken = append(taken, "info")
				continue
			}
			var request struct {
				Config struct {
					DeliverPolicy string `json:"deliver_policy"`
					OptStartSeq   uint64 `json:"opt_start_seq"`
				} `json:"config"`
			}
			if err := json.Unmarshal(msg.Data, &request); err != nil {
				t.Fatalf("read a consumer create (%s): %v", msg.Subject, err)
			}
			taken = append(taken, fmt.Sprintf("create %s %d", request.Config.DeliverPolicy, request.Config.OptStartSeq))
		default:
			return taken
		}
	}
}

// A rewatch of a copy that follows its bucket resumes after the revision the copy is complete
// through: the record it applied last, delivered while it followed. The watcher reads the stream
// (S), its traced handle reads it again directly before the one create (B0), the create starts at
// the next revision, and the bracket's read (B1) follows it; the resumed read delivers nothing the
// copy already holds, and says so in its warm-up line.
func TestARewatchOfAFollowingCopyResumesAfterItsLastAppliedRevision(t *testing.T) {
	r := newResumeRig(t, []string{"a", "b", "c"}, nil)
	revision := r.put(t, "d", "d")
	r.holds(t, "d", "d")
	eventually(t, "the copy to be complete through the record it followed", func() bool {
		through, _, resumable := kvwatch.Through(r.w)
		return through == revision && resumable
	})
	requests := followRequests(t, r.admin)
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	r.outage(30 * time.Second)
	r.move(t)
	eventually(t, "the resumed read to complete", r.w.Following)
	r.requireResumed(t, "the rewatch of a following copy", creates, revision+1, 0)
	got := requests.take(t)
	create := slices.IndexFunc(got, func(request string) bool { return strings.HasPrefix(request, "create ") })
	created := 0
	for _, request := range got {
		if strings.HasPrefix(request, "create ") {
			created++
		}
	}
	if want := fmt.Sprintf("create by_start_sequence %d", revision+1); create != 2 || created != 1 || got[0] != "info" || got[1] != "info" || got[create] != want || !slices.Contains(got[create+1:], "info") {
		t.Fatalf("the rewatch's requests were %v, want the setup's read of the stream, the traced handle's read before the create, exactly one %q, and the bracket's read after it", got, want)
	}
	for _, key := range []string{"a", "b", "c", "d"} {
		if value, _ := r.cache.value(key); value != key {
			t.Fatalf("after the resumed read the copy holds %s = %q, want %q", key, value, key)
		}
	}
}

// A resumed read delivers what changed while the connection was down, a delete among it: a put of
// a new key, an update and a delete made in the outage all reach the copy, and the warm-up counts
// the outage's records alone.
func TestAResumedReadAppliesADeleteMadeWhileTheConnectionWasDown(t *testing.T) {
	paused := newPausing(t)
	r := newResumeRig(t, []string{"kept", "updated", "deleted"}, nil, paused.step())
	through := r.lastSeq(t)
	paused.stop()
	r.outage(30 * time.Second)
	r.put(t, "added", "added")
	r.put(t, "updated", "new")
	r.del(t, "deleted")
	if value, _ := r.cache.value("updated"); value != "updated" {
		t.Fatalf("the copy took %q for the update made while its connection was down, want it to have missed it", value)
	}
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	r.rewatch(t)
	r.requireResumed(t, "the rewatch after the outage", creates, through+1, 2)
	if line := r.lastWarmUp(t); line["delete_markers"] != float64(1) {
		t.Fatalf("the resumed read's warm-up = %v, want the one delete marker of the outage", line)
	}
	r.holds(t, "kept", "kept")
	r.holds(t, "updated", "new")
	r.holds(t, "added", "added")
	r.holds(t, "deleted", "")
}

// A start reads in full: a new watcher on a bucket another watcher of the same process follows has
// no read of its own to resume from, and its one create delivers each key's last record.
func TestAStartReadsInFull(t *testing.T) {
	r := newResumeRig(t, []string{"a", "b"}, nil)
	r.put(t, "a", "rewritten")
	r.holds(t, "a", "rewritten")
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	second := newValuesCache()
	w := kvwatch.New("second cache", r.handle, second, kvwatch.WithResumeAge(resumeAge), kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the second watcher's first read", w.Following)
	if got := creates.Take(t); len(got) != 1 || got[0].DeliverPolicy != "last_per_subject" {
		t.Fatalf("the second watcher's start created %+v, want one whole read by last per subject", got)
	}
	if reads := second.reads(); len(reads) != 1 || reads[0].Resumed {
		t.Fatalf("the second watcher began %+v, want one whole read", reads)
	}
	for key, want := range map[string]string{"a": "rewritten", "b": "b"} {
		if value, _ := second.value(key); value != want {
			t.Fatalf("the second watcher's copy holds %s = %q, want its last record %q", key, value, want)
		}
	}
}

// A rewatch of a watcher whose every read so far was cut short has no read to resume from, and
// reads in full, naming why.
func TestARewatchReadsInFullWhenNoReadEverCompleted(t *testing.T) {
	r := startResumeRig(t, []string{"a", "b"}, []kvwatch.Option{kvwatch.WithResumeAge(resumeAge)}, stallsAfter(0))
	eventually(t, "the first read to begin", func() bool { return len(r.cache.reads()) == 1 })
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	r.outage(time.Second)
	r.move(t)
	eventually(t, "the rewatch's read to complete", r.w.Following)
	r.requireWholeRead(t, "the rewatch of a watcher whose first read stalled", creates, kvwatch.NoProofCause)
	r.holds(t, "a", "a")
}

// The resume point belongs to the revision space it was read in. A recreated bucket's first read is
// cut short by a disconnect, so no read of the new bucket completed, and the rewatch after it reads
// in full: the old bucket's revision says nothing of the new one's records.
func TestAResumePointBelongsToTheEpochItWasReadIn(t *testing.T) {
	r := newResumeRig(t, []string{"old", "both"}, nil)
	recreate(t, r.admin, "both", "fresh")
	handle, err := bus.OpenKeyValue(testwait.Context(t), r.watched, jetStream(t, r.watched), testBucketName)
	if err != nil {
		t.Fatalf("open the recreated bucket: %v", err)
	}
	end := newHeldEnd(t)
	r.outage(time.Second)
	if err := kvwatch.WatchOn(r.w, scripted(handle, end.step()).handle()); err != nil {
		t.Fatalf("the rewatch onto the recreated bucket: %v", err)
	}
	wait(t, end.reached, "the recreated bucket's first read to deliver every record")
	if read := r.lastRead(t); !read.Recreated || read.Epoch != 1 || read.Resumed {
		t.Fatalf("the rewatch onto the recreated bucket began %+v, want the whole first read of epoch 1", read)
	}
	r.w.Disconnected()
	end.let()
	wait(t, end.handled, "the interrupted read's end to be handled")
	if r.w.Following() {
		t.Fatal("the recreated bucket's first read completed across a disconnect")
	}
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	r.rewatch(t)
	r.requireWholeRead(t, "the rewatch after the new epoch's first read was cut short", creates, kvwatch.NoProofCause)
	r.holds(t, "old", "")
	r.holds(t, "both", "new")
	r.holds(t, "fresh", "new")
	if epoch := r.w.Epoch(); epoch != 1 {
		t.Fatalf("after the rewatch the watcher is at epoch %d, want 1", epoch)
	}
}

// A rewatch onto a bucket deleted and created again reads in full in a new epoch: the creation
// time is not the one the copy followed.
func TestARewatchReadsInFullWhenTheStreamWasRecreated(t *testing.T) {
	r := newResumeRig(t, []string{"old", "both"}, nil)
	recreate(t, r.admin, "both", "fresh")
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	r.outage(time.Second)
	r.rewatch(t)
	r.requireWholeRead(t, "the rewatch onto the recreated bucket", creates, kvwatch.OtherStreamCause)
	if read := r.lastRead(t); !read.Recreated || read.Epoch != 1 {
		t.Fatalf("the rewatch onto the recreated bucket began %+v, want the first read of epoch 1", read)
	}
	r.holds(t, "old", "")
	r.holds(t, "both", "new")
	r.holds(t, "fresh", "new")
}

// A rewatch that finds the stream back at a lower sequence under the same creation time, after a
// restart that lost the stream's tail (testnats.Server.CutStream), reads in full in a new revision
// space: the copy takes the restored lower revision of a key it held at a newer one, a later write
// of it applies, every result through a handle taken before the rollback is dropped, and the one
// consumer created is a whole read. The watcher's resume age would have let it resume.
func TestARewatchReadsInFullWhenTheStreamWentBack(t *testing.T) {
	r := newRollbackRigWith(t, rollbackSetup{options: []kvwatch.Option{kvwatch.WithResumeAge(time.Hour)}})
	eventually(t, "the first read's completion", r.w.Following)
	r.rollBack(t)
	r.w.Disconnected()
	r.observing()
	if err := r.w.Rewatch(testwait.Context(t), r.watched); err != nil {
		t.Fatalf("the reconnect hook's Rewatch after the cut: %v", err)
	}
	r.requireReplacement(t, "the Rewatch")
	eventually(t, "the Rewatch's read to complete", r.w.Following)
	r.requireRolledBack(t)
}

// A rewatch reads in full when messages past the resume point were removed: a purge below a floor
// past it leaves the stream's first sequence above the revision after the resume point, so a
// resumed read could not deliver what the copy missed.
func TestARewatchReadsInFullWhenMessagesPastTheResumePointWereRemoved(t *testing.T) {
	paused := newPausing(t)
	r := newResumeRig(t, []string{"a"}, nil, paused.step())
	paused.stop()
	r.outage(time.Second)
	r.put(t, "b", "b")
	r.put(t, "c", "c")
	last := r.put(t, "d", "d")
	r.purge(t, &natsgo.StreamPurgeRequest{Sequence: last})
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	r.rewatch(t)
	r.requireWholeRead(t, "the rewatch after a purge past the resume point", creates, kvwatch.RemovedCause)
	r.holds(t, "a", "")
	r.holds(t, "b", "")
	r.holds(t, "d", "d")
	if through, _, resumable := kvwatch.Through(r.w); through != last || !resumable {
		t.Fatalf("after the whole read the copy is complete through %d (proof %v), want %d with its proof", through, resumable, last)
	}
}

// An old resumed read that hands on a record after the disconnect moves no resume point past a
// purge made while the connection was down. The copy follows through a resumed read; the outage's
// delete and update are written, and a purge below the update removes the delete's marker before
// the old consumer reached it, so that consumer hands on the update alone. The copy takes it, and
// the rewatch still finds the marker gone past the resume point: it reads in full, once, the key
// the lost marker deleted leaves the copy, the update stays, and a write after the read reaches it.
func TestARewatchReadsInFullWhenAnOldResumedReadHandedOnARecordPastAPurgeAfterTheDisconnect(t *testing.T) {
	r := newResumeRig(t, []string{"stale", "updated"}, nil)
	through := r.lastSeq(t)
	old := newRelayed()
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	r.outage(30 * time.Second)
	r.move(t, old.step())
	old.relay(t, 0, 0)
	r.requireResumed(t, "the move after the first outage", creates, through+1, 0)

	r.outage(time.Second)
	if marker := r.del(t, "stale"); marker != through+1 {
		t.Fatalf("the outage's delete of stale is at revision %d, want %d, the one after the resume point", marker, through+1)
	}
	retained := r.put(t, "updated", "new")
	r.purge(t, &natsgo.StreamPurgeRequest{Sequence: retained})
	old.relay(t, retained, retained)
	if value, _ := r.cache.value("updated"); value != "new" {
		t.Fatalf("after the old read handed on updated at %d the copy holds %q, want %q: the copy takes what it is handed", retained, value, "new")
	}
	reads := len(r.cache.reads())
	r.rewatch(t)
	r.requireWholeRead(t, "the rewatch after the old read handed on the record the purge kept", creates, kvwatch.RemovedCause)
	if begun := r.cache.reads()[reads:]; len(begun) != 1 {
		t.Fatalf("the rewatch began the reads %+v, want one whole read", begun)
	}
	r.holds(t, "stale", "")
	r.holds(t, "updated", "new")
	if complete, _, resumable := kvwatch.Through(r.w); complete != retained || !resumable {
		t.Fatalf("after the whole read the copy is complete through %d (proof %v), want %d with its proof", complete, resumable, retained)
	}
	r.put(t, "added", "added")
	r.holds(t, "added", "added")
}

// The control of the row above, with no purge: the records the old resumed read hands on after the
// disconnect move no resume point either, so the rewatch resumes at the revision after the one the
// copy was complete through as the connection went down, replays the outage's delete and update,
// and the copy converges with no whole read.
func TestARewatchResumesWhereTheConnectionWentDownWhenAnOldResumedReadHandedOnRecordsAfterIt(t *testing.T) {
	r := newResumeRig(t, []string{"stale", "updated"}, nil)
	through := r.lastSeq(t)
	old := newRelayed()
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	r.outage(30 * time.Second)
	r.move(t, old.step())
	old.relay(t, 0, 0)
	r.requireResumed(t, "the move after the first outage", creates, through+1, 0)

	r.outage(time.Second)
	if marker := r.del(t, "stale"); marker != through+1 {
		t.Fatalf("the outage's delete of stale is at revision %d, want %d, the one after the resume point", marker, through+1)
	}
	last := r.put(t, "updated", "new")
	old.relay(t, 0, last)
	if value, held := r.cache.value("stale"); held {
		t.Fatalf("after the old read handed on stale's delete the copy holds stale = %q, want it out: the copy takes what it is handed", value)
	}
	if value, _ := r.cache.value("updated"); value != "new" {
		t.Fatalf("after the old read handed on updated at %d the copy holds %q, want %q: the copy takes what it is handed", last, value, "new")
	}
	r.rewatch(t)
	r.requireResumed(t, "the rewatch after the old read handed on the outage's records", creates, through+1, 1)
	if line := r.lastWarmUp(t); line["delete_markers"] != float64(1) {
		t.Fatalf("the resumed read's warm-up = %v, want the one delete marker of the outage", line)
	}
	r.holds(t, "stale", "")
	r.holds(t, "updated", "new")
	if complete, _, resumable := kvwatch.Through(r.w); complete != last || !resumable {
		t.Fatalf("after the resumed read the copy is complete through %d (proof %v), want %d with its proof", complete, resumable, last)
	}
}

// nats.go hands a disconnect to its callback goroutine (DisconnectedErrCB) and redials without
// waiting for it, so what a read's consumer hands on over the reconnected connection can reach the
// watcher before Disconnected does. Here that callback is held while the watcher's connection is
// cut and made again: a resumed read under way had been delivered the outage's delete and update, a
// purge while the connection was down removed the delete's marker, and once the connection is back
// the read hands on the update, its scan's end and a write made after the reconnect, as its
// consumer would past the purge. The copy takes both records, but the first of them ends the read
// as the disconnect would, before the callback runs: the read completes nothing, moves no resume
// point and leaves the copy in need of a read. The callback's report then changes nothing more, and
// the rewatch after it finds the marker gone and reads in full, once, and the key the lost marker
// deleted leaves the copy.
func TestARewatchReadsInFullWhenAResumedReadHandedOnRecordsPastAPurgeBeforeItsReconnectWasReported(t *testing.T) {
	server, uri := testnats.Start(t)
	proxy := testnats.StartProxy(t, uri)
	paused := newPausing(t)
	r := startResumeRigOn(t, server, uri, proxy.URL(), []string{"stale", "updated"}, []kvwatch.Option{kvwatch.WithResumeAge(resumeAge)}, paused.step())
	eventually(t, "the first read's completion", r.w.Following)
	through := r.lastSeq(t)
	paused.stop()
	r.outage(30 * time.Second)
	if marker := r.del(t, "stale"); marker != through+1 {
		t.Fatalf("the outage's delete of stale is at revision %d, want %d, the one after the resume point", marker, through+1)
	}
	retained := r.put(t, "updated", "new")
	old := newRelayed()
	r.move(t, old.step())
	if read := r.lastRead(t); !read.Resumed || read.FromRevision != through+1 || read.LastSeq != retained {
		t.Fatalf("the move after the first outage began %+v, want a read resumed from revision %d through %d", read, through+1, retained)
	}

	held, release, reported := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var hold, free, report sync.Once
	let := func() { free.Do(func() { close(release) }) }
	t.Cleanup(let)
	// The listener's disconnect hook, which the bus runs inside this callback.
	r.watched.SetDisconnectErrHandler(func(*natsgo.Conn, error) {
		hold.Do(func() {
			close(held)
			<-release
		})
		r.w.Disconnected()
		report.Do(func() { close(reported) })
	})
	before := r.watched.Stats().Reconnects
	proxy.Cut()
	wait(t, held, "the cut's disconnect to reach nats.go's callback")
	r.purge(t, &natsgo.StreamPurgeRequest{Sequence: retained})
	proxy.Restore()
	awaitReconnected(t, []*natsgo.Conn{r.watched}, []uint64{before})
	added := r.put(t, "added", "added")
	old.relay(t, retained, added)
	for key, want := range map[string]string{"updated": "new", "added": "added"} {
		if value, _ := r.cache.value(key); value != want {
			t.Fatalf("after the read handed on %s over the reconnected connection the copy holds %q, want %q: the copy takes what it is handed", key, value, want)
		}
	}
	if r.w.Following() || !r.w.NeedsRead() {
		t.Errorf("after the read handed on records over the reconnected connection, before its disconnect was reported: Following %v, NeedsRead %v; "+
			"want the read ended as a disconnect ends it, its copy in need of a read", r.w.Following(), r.w.NeedsRead())
	}

	let()
	wait(t, reported, "the held callback to report the disconnect")
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	reads := len(r.cache.reads())
	r.rewatch(t)
	r.requireWholeRead(t, "the rewatch after the reconnect was reported", creates, kvwatch.RemovedCause)
	if begun := r.cache.reads()[reads:]; len(begun) != 1 {
		t.Fatalf("the rewatch began the reads %+v, want one whole read", begun)
	}
	r.holds(t, "stale", "")
	r.holds(t, "updated", "new")
	r.holds(t, "added", "added")
	if complete, _, resumable := kvwatch.Through(r.w); complete != added || !resumable {
		t.Fatalf("after the whole read the copy is complete through %d (proof %v), want %d with its proof", complete, resumable, added)
	}
}

// A watcher no disconnect hook reaches, as a Dispatch process's CI verify watch, learns of a
// reconnect from its own consume: the first record its read hands on over the reconnected
// connection, a delete made after the reconnect, ends the read as a reported disconnect would, and
// Disconnected is never called. The copy takes the delete, stops following and needs a read,
// rather than following on while nothing proves it complete and keeping the deleted key's fence
// for good. A Rewatch on the same connection resumes after the revision the copy was complete
// through before the cut, its replay delivers the delete again, and once it completes the fence
// holds the live key alone.
func TestAWatcherNoDisconnectHookReachesStopsFollowingAtAReconnectUntilARewatch(t *testing.T) {
	server, uri := testnats.Start(t)
	proxy := testnats.StartProxy(t, uri)
	first := newRelayed()
	r := startResumeRigOn(t, server, uri, proxy.URL(), []string{"kept", "gone"}, []kvwatch.Option{kvwatch.WithResumeAge(resumeAge)}, first.step())
	first.relay(t, 0, 0)
	if !r.w.Following() {
		t.Fatal("the first read's scan was handled and its copy does not follow its bucket")
	}
	through := r.lastSeq(t)
	before := r.watched.Stats().Reconnects
	proxy.Cut()
	proxy.Restore()
	awaitReconnected(t, []*natsgo.Conn{r.watched}, []uint64{before})
	marker := r.del(t, "gone")
	first.relay(t, marker, marker)
	if value, held := r.cache.value("gone"); held {
		t.Fatalf("after the read handed on gone's delete over the reconnected connection the copy holds gone = %q, want it out: the copy takes what it is handed", value)
	}
	if r.w.Following() || !r.w.NeedsRead() || r.w.Err() != nil {
		t.Fatalf("after the first record over the reconnected connection, with no disconnect reported: Following %v, NeedsRead %v, Err %v; "+
			"want the copy stopped following and in need of a read, with no terminal error", r.w.Following(), r.w.NeedsRead(), r.w.Err())
	}
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	r.rewatch(t)
	r.requireResumed(t, "the Rewatch after the reconnect", creates, through+1, 0)
	if line := r.lastWarmUp(t); line["delete_markers"] != float64(1) {
		t.Fatalf("the resumed read's warm-up = %v, want the one delete marker made after the reconnect", line)
	}
	eventually(t, "the completed resumed read to forget gone's fence", func() bool {
		return r.cache.fenceLen() == 1 && r.cache.fenceFor(r.w.Epoch(), "gone") == 0
	})
	r.holds(t, "kept", "kept")
	if complete, _, resumable := kvwatch.Through(r.w); complete != marker || !resumable {
		t.Fatalf("after the resumed read the copy is complete through %d (proof %v), want %d with its proof", complete, resumable, marker)
	}
}

// A rewatch reads in full when a purge emptied a quiet stream: a bucket with no MaxAge whose whole
// stream was purged, with no write since, leaves its first sequence just past its last, which the
// first-sequence condition lets through, and holds no message.
func TestARewatchReadsInFullWhenAPurgeEmptiedAQuietStream(t *testing.T) {
	r := newResumeRig(t, []string{"a", "b"}, nil)
	r.outage(time.Second)
	r.purge(t, &natsgo.StreamPurgeRequest{})
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	r.rewatch(t)
	r.requireWholeRead(t, "the rewatch after a purge of the whole quiet stream", creates, kvwatch.EmptiedCause)
	r.holds(t, "a", "")
	r.holds(t, "b", "")
}

// A rewatch reads in full after an outage as long as the purge age: a collector may have purged a
// marker the copy never saw. The age alone is no rollback: the whole read begins in the same
// revision space, and no read of a new one.
func TestARewatchReadsInFullAfterAnOutageLongerThanThePurgeAge(t *testing.T) {
	r := newResumeRig(t, []string{"a"}, nil)
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	epoch := r.w.Epoch()
	r.outage(resumeAge)
	r.rewatch(t)
	r.requireWholeRead(t, "the rewatch after an outage of the purge age", creates, kvwatch.OutageCause)
	if read := r.lastRead(t); read.Recreated || read.Epoch != epoch || r.w.Epoch() != epoch {
		t.Fatalf("the whole read after an outage of the purge age began %+v with the watcher at epoch %d, want a read of the same epoch %d, not Recreated",
			read, r.w.Epoch(), epoch)
	}
}

// The outage counts from the last probe that showed the copy complete: a probe whose last sequence
// the copy had applied moves the proof time to its send, and one that found the copy behind moves
// it not.
func TestTheOutageCountsFromTheLastProbeThatShowedTheCopyComplete(t *testing.T) {
	t.Run("a probe that found the copy complete", func(t *testing.T) {
		r := newResumeRig(t, []string{"a"}, nil)
		through := r.lastSeq(t)
		r.now.advance(60 * time.Second)
		r.mono.advance(60 * time.Second)
		r.timers.last(t, probeEvery).fire()
		if shown := kvwatch.ShownAt(r.w); !shown.Equal(r.now.Now()) {
			t.Fatalf("after a probe that found the copy complete the copy is shown complete at %v, want the probe's send at %v", shown, r.now.Now())
		}
		creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
		r.outage(60 * time.Second)
		r.rewatch(t)
		r.requireResumed(t, "the rewatch 60 s after the probe, 120 s after the read", creates, through+1, 0)
	})
	t.Run("a probe that found the copy behind", func(t *testing.T) {
		paused := newPausing(t)
		r := newResumeRig(t, []string{"a"}, nil, paused.step())
		shown := kvwatch.ShownAt(r.w)
		r.now.advance(50 * time.Second)
		r.mono.advance(50 * time.Second)
		paused.stop()
		r.put(t, "b", "b")
		r.timers.last(t, probeEvery).fire()
		if after := kvwatch.ShownAt(r.w); !after.Equal(shown) {
			t.Fatalf("a probe that found the copy behind moved its proof time from %v to %v", shown, after)
		}
		creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
		r.outage(45 * time.Second)
		r.rewatch(t)
		r.requireWholeRead(t, "the rewatch 95 s after the copy was last shown complete", creates, kvwatch.OutageCause)
		r.holds(t, "b", "b")
	})
}

// An outage across a suspend is measured on the wall clock: Go's monotonic clock does not count the
// suspend, so the outage is the larger of the two differences, and either clock alone past the age
// makes the rewatch a whole read.
func TestAnOutageAcrossASuspendIsMeasuredOnTheWallClock(t *testing.T) {
	for _, tc := range []struct {
		name       string
		wall, mono time.Duration
		resumes    bool
	}{
		{name: "the wall clock passes the age across a suspend", wall: resumeAge, mono: time.Second},
		{name: "the monotonic clock passes the age while the wall clock steps back", wall: -time.Hour, mono: resumeAge},
		{name: "both clocks stay inside the age", wall: time.Second, mono: time.Second, resumes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newResumeRig(t, []string{"a"}, nil)
			through := r.lastSeq(t)
			creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
			r.w.Disconnected()
			r.now.advance(tc.wall)
			r.mono.advance(tc.mono)
			r.rewatch(t)
			if tc.resumes {
				r.requireResumed(t, "the rewatch", creates, through+1, 0)
				return
			}
			r.requireWholeRead(t, "the rewatch", creates, kvwatch.OutageCause)
		})
	}
}

// The outage leaves room for one scan: a resumed read's scan may stall for its idle timeout before
// it times out, so an outage shorter than the age by less than that is a whole read, and one
// shorter by more resumes.
func TestTheOutageLeavesRoomForOneScan(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outage  time.Duration
		resumes bool
	}{
		{name: "short of the age by less than one scan", outage: resumeAge - kvwatch.ScanIdleTimeout + time.Second},
		{name: "short of the age by more than one scan", outage: resumeAge - kvwatch.ScanIdleTimeout - time.Second, resumes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newResumeRig(t, []string{"a"}, nil)
			through := r.lastSeq(t)
			creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
			r.outage(tc.outage)
			r.rewatch(t)
			if tc.resumes {
				r.requireResumed(t, "the rewatch", creates, through+1, 0)
				return
			}
			r.requireWholeRead(t, "the rewatch", creates, kvwatch.OutageCause)
		})
	}
}

// A watcher with no resume age, whose bucket a program outside this code may purge, reads in full
// after every outage, however short, and names no failed condition.
func TestAWatcherWithNoResumeAgeReadsInFullAfterEachOutage(t *testing.T) {
	r := startResumeRig(t, []string{"a", "b"}, nil)
	eventually(t, "the first read's completion", r.w.Following)
	for outage := range 2 {
		creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
		r.outage(time.Second)
		r.rewatch(t)
		r.requireWholeRead(t, fmt.Sprintf("the rewatch after outage %d", outage+1), creates, "")
		if line := r.lastWarmUp(t); line["outcome"] != "completed" || line["entries"] != float64(2) {
			t.Fatalf("the rewatch after outage %d logged the warm-up %v, want a completed read of both keys", outage+1, line)
		}
	}
}

// A resumed watch whose create the server refuses falls back, in the same watch, to one whole read.
func TestAResumeWhoseWatchCannotBeCreatedFallsBackToAFullRead(t *testing.T) {
	r := newResumeRig(t, []string{"a", "b"}, nil)
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	r.outage(time.Second)
	r.move(t, fails(errors.New("the resumed create is refused")))
	eventually(t, "the whole read the refused create fell back to", r.w.Following)
	r.requireWholeRead(t, "the rewatch whose resumed create was refused", creates, "")
	if reads := r.cache.reads(); len(reads) != 2 {
		t.Fatalf("reads begun %+v, want the start's and the one fallback's", reads)
	}
	r.holds(t, "a", "a")
	r.holds(t, "b", "b")
}

// A stream found back at a lower sequence keeps the resume proof cleared until a whole read begun
// after it completes, whatever the stream shows by then. The copy is complete through 80 and the
// stream is restored to 40 with its creation time; Check finds it and the one repair begins, and a
// disconnect cuts that repair short before it reaches a restored key; unrelated writes then take
// the stream's last sequence past 80. The rewatch after that reads in full: the restored keys below
// 80 are back at their restored values, and the keys the restore removed are out.
func TestARollbackStillForcesAFullReadAfterAnInterruptedReadAndTheSequenceCatchesUp(t *testing.T) {
	r := newRollbackRigWith(t, rollbackSetup{options: []kvwatch.Option{kvwatch.WithResumeAge(time.Hour)}}, nil, stallsAfter(0))
	eventually(t, "the first read's completion", r.w.Following)
	r.rollBack(t)
	r.observing()
	if err := r.w.Check(); err != nil {
		t.Fatalf("Check after the cut: %v", err)
	}
	r.requireRepairDue(t, "Check")
	r.fireArmed()
	eventually(t, "the repair read to begin", func() bool { return len(r.cache.reads()) == r.reads+1 })
	r.w.Disconnected()
	for revision := restoredRevision + 1; revision <= cachedRevision+10; revision++ {
		if _, err := r.kv.Put(fmt.Sprintf("u%02d", revision), []byte(revisionValue(uint64(revision)))); err != nil {
			t.Fatalf("put an unrelated key at %d: %v", revision, err)
		}
	}
	r.creates.Take(t)
	if err := r.w.Rewatch(testwait.Context(t), r.watched); err != nil {
		t.Fatalf("the rewatch after the interrupted repair: %v", err)
	}
	eventually(t, "the rewatch's read to complete", r.w.Following)
	if got := r.creates.Take(t); len(got) != 1 || got[0].DeliverPolicy != "last_per_subject" {
		t.Fatalf("the rewatch after the interrupted repair created %+v, want one whole read", got)
	}
	value, _ := r.cache.value(rollbackKey)
	_, removed := r.cache.value(removedKey)
	_, kept := r.cache.value(keptKey)
	if value != revisionValue(restoredRevision) || removed || !kept {
		t.Fatalf("after the rewatch K = %q, %s held %v, %s held %v: want K's restored value %q, the removed key out and the kept one in",
			value, removedKey, removed, keptKey, kept, revisionValue(restoredRevision))
	}
}

// A probe that finds the stream back at a lower sequence under the same identity starts one whole
// read, which repairs the copy in a new revision space.
func TestAProbeThatFindsTheStreamWentBackStartsOneFullRead(t *testing.T) {
	r := newRollbackRig(t)
	eventually(t, "the first read's completion", r.w.Following)
	r.rollBack(t)
	r.observing()
	r.timers.last(t, probeEvery).fire()
	r.requireRepairDue(t, "the stream probe")
	r.repair(t)
	r.requireRolledBack(t)
}

// A stream read is compared with what the copy was complete through when the read was sent: a
// record the copy applied while the answer was on its way, past the last sequence the answer names,
// is no rollback, and clears no proof.
func TestAStreamReadSentBeforeANewerRecordIsNoRollback(t *testing.T) {
	r := newResumeRig(t, []string{"a"}, nil)
	answers := &heldAnswers{JetStream: r.handle.Streams()}
	r.outage(time.Second)
	if err := kvwatch.WatchOn(r.w, answers.handle(r.handle)); err != nil {
		t.Fatalf("move the watcher onto the handle whose answers the test holds: %v", err)
	}
	eventually(t, "the move's read to complete", r.w.Following)
	epoch := r.w.Epoch()
	rereads := len(r.timers.armed(rereadNow))
	answered, let := answers.hold(t)
	probe := r.timers.last(t, probeEvery)
	probed := make(chan struct{})
	go func() {
		defer close(probed)
		probe.fire()
	}()
	wait(t, answered, "the probe's read of the stream to be answered")
	revision := r.put(t, "newer", "newer")
	r.holds(t, "newer", "newer")
	eventually(t, "the copy to be complete through the newer record", func() bool {
		through, _, _ := kvwatch.Through(r.w)
		return through == revision
	})
	let()
	wait(t, probed, "the probe to act on its answer")
	through, _, resumable := kvwatch.Through(r.w)
	if !resumable || through != revision || !r.w.Following() || r.w.NeedsRead() || r.w.Epoch() != epoch || len(r.timers.armed(rereadNow)) != rereads {
		t.Fatalf("after an answer below a record applied since its send: through %d (proof %v), Following %v, NeedsRead %v, epoch %d, re-reads armed %d; "+
			"want the proof kept through %d, following, no read due and epoch %d",
			through, resumable, r.w.Following(), r.w.NeedsRead(), r.w.Epoch(), len(r.timers.armed(rereadNow)), revision, epoch)
	}
}

// A failed continuity check clears the resume proof until a whole read completes: a whole read the
// failure started is cut short, and a rewatch after it reads in full though the stream would now
// pass the check.
func TestAFailedContinuityCheckClearsTheProofUntilAFullReadCompletes(t *testing.T) {
	r := newResumeRig(t, []string{"a", "b"}, nil)
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	r.outage(time.Second)
	r.purge(t, &natsgo.StreamPurgeRequest{})
	end := newHeldEnd(t)
	r.move(t, end.step())
	wait(t, end.reached, "the whole read the failed check started to deliver every record")
	r.w.Disconnected()
	end.let()
	wait(t, end.handled, "the cut-short read's end to be handled")
	if _, _, resumable := kvwatch.Through(r.w); resumable || r.w.Following() {
		t.Fatalf("after the failed check's whole read was cut short: proof %v, Following %v; want no proof and not following", resumable, r.w.Following())
	}
	creates.Take(t)
	// The stream holds a message again, its first sequence the one after the resume point.
	r.put(t, "c", "c")
	r.rewatch(t)
	r.requireWholeRead(t, "the rewatch after the cut-short read", creates, kvwatch.NoProofCause)
	r.holds(t, "a", "")
	r.holds(t, "c", "c")
	through := r.lastSeq(t)
	r.outage(time.Second)
	r.rewatch(t)
	r.requireResumed(t, "the rewatch after the whole read completed", creates, through+1, 0)
}

// A rollback with no later write is repaired by exactly one whole read: the copy is complete through
// 80, the stream is restored to 40 and nothing is written. The repair's own probes compare with the
// repair's starting sequence, 40, and find nothing; the repair completes, the copy is complete
// through 40 with its proof set, and no second read began.
func TestARollbackWithNoLaterWriteIsRepairedByExactlyOneFullRead(t *testing.T) {
	end := newHeldEnd(t)
	r := newRollbackRigWith(t, certifyingRollback(rollbackSetup{}), nil, end.step())
	eventually(t, "the first read's completion", r.w.Following)
	r.rollBack(t)
	r.observing()
	if err := r.w.Check(); err != nil {
		t.Fatalf("Check after the cut: %v", err)
	}
	r.requireRepairDue(t, "Check")
	r.fireArmed()
	wait(t, end.reached, "the repair read to deliver every record")
	r.timers.last(t, probeEvery).fire()
	if reads := r.cache.reads(); len(reads) != r.reads+1 || r.w.NeedsRead() {
		t.Fatalf("after a probe during the repair: reads begun since the rollback %+v, NeedsRead %v; want the repair alone, under way",
			reads[r.reads:], r.w.NeedsRead())
	}
	end.let()
	eventually(t, "the repair to complete", r.w.Following)
	if through, epoch, resumable := kvwatch.Through(r.w); through != restoredRevision || epoch != r.epoch+1 || !resumable {
		t.Fatalf("after the repair the copy is complete through %d in epoch %d (proof %v), want %d in epoch %d with its proof",
			through, epoch, resumable, restoredRevision, r.epoch+1)
	}
	r.requireRolledBack(t)
}

// A rollback that lands while a whole read's scan runs takes that read's right to complete: the
// read's probe finds the stream below the read's own starting sequence, the read completes nothing
// at its end, and one new whole read repairs the copy.
func TestARollbackDuringAFullReadsScanCompletesThatReadNothing(t *testing.T) {
	held := newHeldEnd(t)
	r := newRollbackRig(t, held.step())
	wait(t, held.reached, "the first read to deliver every record")
	eventually(t, "the first read's scan to apply K at its newer revision", func() bool {
		value, _ := r.cache.value(rollbackKey)
		return value == revisionValue(cachedRevision)
	})
	r.rollBack(t)
	r.observing()
	r.timers.last(t, probeEvery).fire()
	r.requireRepairDue(t, "the probe during the scan")
	held.let()
	wait(t, held.handled, "the first read's end to be handled")
	if done := r.cache.completions(); len(done) != 0 {
		t.Fatalf("the read whose scan the rollback landed in completed %+v, want nothing", done)
	}
	r.repair(t)
	r.requireRolledBack(t)
}

// A rollback replaces newer cached values in a new epoch: the copy held K at 80, and the repair
// returns K's restored value at 40; the bucket's later writes, at 41 to 79, each apply, K's among
// them, and so does the key the restore removed, written again.
func TestARollbackReplacesNewerCachedValuesInANewEpoch(t *testing.T) {
	r := newRollbackRig(t)
	eventually(t, "the first read's completion", r.w.Following)
	r.rollBack(t)
	r.observing()
	if err := r.w.Check(); err != nil {
		t.Fatalf("Check after the cut: %v", err)
	}
	r.repair(t)
	r.requireRolledBack(t)
	// requireRolledBack wrote K at 41; the rest of the old space's revisions are written again.
	for revision := uint64(restoredRevision + 2); revision < cachedRevision; revision++ {
		key := fmt.Sprintf("g%02d", revision)
		switch revision {
		case restoredRevision + 2:
			key = removedKey
		case cachedRevision - 1:
			key = rollbackKey
		}
		written, err := r.kv.Put(key, []byte(revisionValue(revision)))
		if err != nil || written != revision {
			t.Fatalf("put %s at %d: revision %d, %v", key, revision, written, err)
		}
	}
	eventually(t, "every write at 41 to 79 to reach the copy", func() bool {
		k, _ := r.cache.value(rollbackKey)
		removed, _ := r.cache.value(removedKey)
		last, _ := r.cache.value(fmt.Sprintf("g%02d", cachedRevision-2))
		return k == revisionValue(cachedRevision-1) && removed == revisionValue(restoredRevision+2) && last == revisionValue(cachedRevision-2)
	})
}

// Results through a handle taken before a rollback are dropped in the new epoch, above the restored
// last sequence too: a Put, an Apply and an Evict at revisions past both of K's leave K's restored
// value, its fence and the fence's size as the repair left them.
func TestPreRollbackHandlesAreDroppedInTheNewEpoch(t *testing.T) {
	r := newRollbackRig(t)
	eventually(t, "the first read's completion", r.w.Following)
	r.rollBack(t)
	r.observing()
	progress, err := r.w.WaitCaughtUp(testwait.Context(t), 0)
	if err != nil || progress.CaughtUp {
		t.Fatalf("WaitCaughtUp after the cut = %+v, %v; want no catch-up and the rollback taken", progress, err)
	}
	r.repair(t)
	epoch := r.w.Epoch()
	fences, fence := r.cache.fenceLen(), r.cache.fenceFor(epoch, rollbackKey)
	put, apply, evict := r.cache.preRollbackResults(r.w, r.epoch)
	value, _ := r.cache.value(rollbackKey)
	if put != kvwatch.Dropped || apply != kvwatch.Dropped || evict != kvwatch.Dropped {
		t.Fatalf("through a handle of epoch %d, at %d to %d: Put %d, Apply %d, Evict %d; want each Dropped (%d)",
			r.epoch, preRollbackRevision, preRollbackRevision+2, put, apply, evict, kvwatch.Dropped)
	}
	if value != revisionValue(restoredRevision) || r.cache.fenceLen() != fences || r.cache.fenceFor(epoch, rollbackKey) != fence || fence != restoredRevision {
		t.Fatalf("after the dropped results K = %q, the fence holds %d keys and %d for K; want %q, %d keys and %d",
			value, r.cache.fenceLen(), r.cache.fenceFor(epoch, rollbackKey), revisionValue(restoredRevision), fences, restoredRevision)
	}
	r.requireRolledBack(t)
}

// epochBeginGate holds the cache's BeginRead of a new revision space's first read (Read.Recreated)
// until the test lets it go: the watch has installed the new epoch and created its consumer, and
// the copy has not begun that read.
type epochBeginGate struct {
	kvwatch.Cache
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func newEpochBeginGate(t *testing.T) *epochBeginGate {
	gate := &epochBeginGate{entered: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(gate.let)
	return gate
}

// wrap is the gate as the watcher's cache, over the rig's own (kvwatch.WithCacheWrapper).
func (g *epochBeginGate) wrap(cache kvwatch.Cache) kvwatch.Cache {
	g.Cache = cache
	return g
}

func (g *epochBeginGate) let() { g.once.Do(func() { close(g.release) }) }

func (g *epochBeginGate) BeginRead(read kvwatch.Read) {
	if read.Recreated {
		close(g.entered)
		<-g.release
	}
	g.Cache.BeginRead(read)
}

// A result through a new revision space's handle that reaches the copy after the watch installed
// that epoch, and before the cache begins the space's first read, is the new space's own: the copy
// takes it, a key the old space fenced at a higher revision too, and the space's first whole read
// keeps both although its snapshot holds no record of either and the watch's later deliveries are
// still held. That read sweeps the key only the old bucket held, and a result through the old
// space's handle in the same gap is Dropped.
func TestProbeANewEpochWriteBeforeBeginReadSurvivesTheSnapshot(t *testing.T) {
	gate := newEpochBeginGate(t)
	r := newResumeRig(t, []string{"old", "fenced"}, []kvwatch.Option{kvwatch.WithCacheWrapper(gate.wrap)})
	oldEpoch := r.w.Epoch()
	var oldFence uint64
	for i := range 3 {
		oldFence = r.put(t, "fenced", fmt.Sprintf("old space %d", i))
	}
	r.holds(t, "fenced", "old space 2")
	if fence := r.cache.fenceFor(oldEpoch, "fenced"); fence != oldFence {
		t.Fatalf("before the recreate the fence holds %d for fenced, want the old space's %d", fence, oldFence)
	}

	recreate(t, r.admin, "snapshot")
	r.outage(time.Second)
	replay := newPaced(nil)
	moved := make(chan error, 1)
	go func() { moved <- kvwatch.WatchOn(r.w, scripted(r.handle, replay.step()).handle()) }()
	wait(t, gate.entered, "the new epoch's install, before the cache begins its first read")
	epoch := r.w.Epoch()
	if epoch != oldEpoch+1 {
		t.Fatalf("the watch onto the recreated bucket installed epoch %d, want %d", epoch, oldEpoch+1)
	}
	fresh := r.put(t, "after-snapshot", "new space")
	fenced := r.put(t, "fenced", "new space")
	if fenced >= oldFence {
		t.Fatalf("the new space wrote fenced at %d, want below the old space's fence %d", fenced, oldFence)
	}
	if outcome := r.cache.put(r.w, epoch, "after-snapshot", "new space", fresh); outcome != kvwatch.Applied {
		t.Fatalf("the put of after-snapshot at %d through epoch %d came to outcome %d, want Applied (%d)", fresh, epoch, outcome, kvwatch.Applied)
	}
	if outcome := r.cache.put(r.w, epoch, "fenced", "new space", fenced); outcome != kvwatch.Applied {
		t.Fatalf("the put of fenced at %d through epoch %d, below the old space's fence %d, came to outcome %d, want Applied (%d)",
			fenced, epoch, oldFence, outcome, kvwatch.Applied)
	}
	if outcome := r.cache.put(r.w, oldEpoch, "stale", "old space", oldFence+1); outcome != kvwatch.Dropped {
		t.Fatalf("the put of stale through the old epoch %d came to outcome %d, want Dropped (%d)", oldEpoch, outcome, kvwatch.Dropped)
	}
	if outcome := r.cache.apply(r.w, oldEpoch, kvwatch.Entry{
		Key: "after-snapshot", Op: kvwatch.OpPut, Value: []byte("old space"), Revision: oldFence + 2,
	}); outcome != kvwatch.Dropped {
		t.Fatalf("the Apply through the old epoch %d came to outcome %d, want Dropped (%d)", oldEpoch, outcome, kvwatch.Dropped)
	}
	if outcome := r.cache.evict(r.w, oldEpoch, "fenced", oldFence+3); outcome != kvwatch.Dropped {
		t.Fatalf("the Evict through the old epoch %d came to outcome %d, want Dropped (%d)", oldEpoch, outcome, kvwatch.Dropped)
	}

	gate.let()
	if err := testwait.Receive(t, "the watch onto the recreated bucket to return", moved); err != nil {
		t.Fatal(err)
	}
	if read := r.lastRead(t); !read.Recreated || read.Resumed || read.Epoch != epoch || read.LastSeq >= fresh {
		t.Fatalf("the watch began %+v, want the whole first read of epoch %d, its snapshot before revision %d", read, epoch, fresh)
	}
	// The snapshot's one record, then its end; the records written in the gap stay held.
	replay.let(1)
	r.holds(t, "snapshot", "new")
	replay.let(1)
	eventually(t, "the new space's first read to complete", r.w.Following)
	r.holds(t, "old", "")
	for key, revision := range map[string]uint64{"after-snapshot": fresh, "fenced": fenced} {
		value, held := r.cache.value(key)
		if fence := r.cache.fenceFor(epoch, key); !held || value != "new space" || fence != revision {
			t.Fatalf("after the new space's first read %s = %q (%v) at the fence %d, want %q at %d, with the watch's delivery of it still held",
				key, value, held, fence, "new space", revision)
		}
	}
	if value, held := r.cache.value("stale"); held {
		t.Fatalf("the old epoch's dropped put left stale = %q in the copy", value)
	}
}

// A read that began before an invalidation cannot establish a proof after it, whichever kind it is:
// a whole read, and a resumed read, each held at its end while a rewatch's continuity check fails
// and invalidates the proof, completes nothing once let go. The rewatch's own whole read, begun
// after the invalidation, completes and sets the proof. A role comparison's point taken before the
// invalidation publishes no freshness after it (PublishWhileCurrent) and asks for no read
// (ReadAgain), while one taken after the rewatch's read completed publishes.
func TestAPreInvalidationReadCannotReestablishProof(t *testing.T) {
	for _, tc := range []struct {
		name string
		// before begins the read that predates the invalidation, held at its end.
		before func(t *testing.T, r *resumeRig, end *heldEnd)
	}{
		{name: "a whole read", before: func(t *testing.T, r *resumeRig, end *heldEnd) {
			askRead(t, r.w)
			r.timers.last(t, rereadNow).fire()
		}},
		{name: "a resumed read", before: func(t *testing.T, r *resumeRig, end *heldEnd) {
			r.outage(time.Second)
			r.move(t, end.step())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			end := newHeldEnd(t)
			r := newResumeRig(t, []string{"a"}, nil, nil, end.step())
			tc.before(t, r, end)
			wait(t, end.reached, "the earlier read to deliver every record")
			completed := len(r.cache.completions())
			// The rewatch comes 95 s after the copy was last shown complete, with no disconnect that
			// would take the earlier read's right to complete itself: its check fails, which
			// invalidates the proof, and its create is held until the earlier read has ended.
			r.now.advance(95 * time.Second)
			r.mono.advance(95 * time.Second)
			create := newHeldCreate(t)
			moved := make(chan error, 1)
			go func() { moved <- kvwatch.WatchOn(r.w, scripted(r.handle, create.step()).handle()) }()
			wait(t, create.created, "the rewatch to create its watcher")
			if _, _, resumable := kvwatch.Through(r.w); resumable {
				t.Fatal("the rewatch's failed check left the proof set")
			}
			end.let()
			wait(t, end.handled, "the earlier read's end to be handled")
			if done := r.cache.completions(); len(done) != completed || r.w.Following() {
				t.Fatalf("%s begun before the invalidation completed %+v (Following %v), want nothing", tc.name, done[completed:], r.w.Following())
			}
			create.let()
			if err := testwait.Receive(t, "the rewatch to return", moved); err != nil {
				t.Fatalf("the rewatch: %v", err)
			}
			eventually(t, "the rewatch's whole read to complete", r.w.Following)
			if through, _, resumable := kvwatch.Through(r.w); !resumable || through != r.lastSeq(t) {
				t.Fatalf("after the rewatch's whole read: through %d, proof %v; want the proof set through %d", through, resumable, r.lastSeq(t))
			}
		})
	}
	t.Run("a role comparison", func(t *testing.T) {
		r := newResumeRig(t, []string{"a"}, nil)
		point := r.w.ReadPoint()
		if !point.Following {
			t.Fatalf("the comparison's point %+v does not follow the bucket", point)
		}
		// The rewatch comes 95 s after the copy was last shown complete: its check fails, which
		// invalidates the proof the comparison's point was taken in, and it reads in full.
		r.now.advance(95 * time.Second)
		r.mono.advance(95 * time.Second)
		r.rewatch(t)
		published := false
		if r.w.PublishWhileCurrent(point, func() { published = true }) || published {
			t.Fatalf("a comparison whose point %+v predates the invalidation published its freshness", point)
		}
		if r.w.ReadAgain(point, "a comparison begun before the invalidation") {
			t.Fatalf("a comparison whose point %+v predates the invalidation asked for a read", point)
		}
		if through, _, resumable := kvwatch.Through(r.w); !resumable || through != r.lastSeq(t) {
			t.Fatalf("after the stale comparison: through %d, proof %v; want the rewatch's proof through %d", through, resumable, r.lastSeq(t))
		}
		if fresh := r.w.ReadPoint(); !r.w.PublishWhileCurrent(fresh, func() { published = true }) || !published {
			t.Fatalf("a comparison whose point %+v was taken after the rewatch's whole read completed published nothing", fresh)
		}
	})
}

// A probe's answer held across a newer repair invalidates nothing: the probe was sent before a
// Check found the rollback and before the repair that Check armed installed and completed, and its
// answer, the restored stream below the copy's old reference, changes nothing once it arrives.
func TestAStaleProbeAnswerCannotInvalidateANewerRepair(t *testing.T) {
	answers := &heldAnswers{}
	r := newRollbackRigWith(t, certifyingRollback(rollbackSetup{wrap: answers.wrap}))
	eventually(t, "the first read's completion", r.w.Following)
	r.rollBack(t)
	answered, let := answers.hold(t)
	probe := r.timers.last(t, probeEvery)
	probed := make(chan struct{})
	go func() {
		defer close(probed)
		probe.fire()
	}()
	wait(t, answered, "the probe's read of the restored stream to be answered")
	r.observing()
	if err := r.w.Check(); err != nil {
		t.Fatalf("Check after the cut: %v", err)
	}
	r.repair(t)
	r.requireStaleAnswerChangesNothing(t, "the probe's", let, probed)
}

// A Check's answer held across a newer repair invalidates nothing, as a probe's does not: the probe
// finds the rollback first and its repair completes before the Check's answer arrives.
func TestAStaleCheckAnswerCannotInvalidateANewerRepair(t *testing.T) {
	answers := &heldAnswers{}
	r := newRollbackRigWith(t, certifyingRollback(rollbackSetup{wrap: answers.wrap}))
	eventually(t, "the first read's completion", r.w.Following)
	r.rollBack(t)
	answered, let := answers.hold(t)
	checked := make(chan struct{})
	go func() {
		defer close(checked)
		if err := r.w.Check(); err != nil {
			t.Errorf("the held Check: %v", err)
		}
	}()
	wait(t, answered, "the Check's read of the restored stream to be answered")
	r.observing()
	r.timers.last(t, probeEvery).fire()
	r.repair(t)
	r.requireStaleAnswerChangesNothing(t, "the Check's", let, checked)
}

// WaitCaughtUp rejects an answer whose proof generation an invalidation passed: its read of the
// stream is answered before the cut, at the copy's own last sequence, and held while a Check finds
// the rollback; once let go it proves no catch-up, though the copy applied that sequence.
func TestWaitCaughtUpRejectsAnInvalidatedProofGeneration(t *testing.T) {
	answers := &heldAnswers{}
	r := newRollbackRigWith(t, rollbackSetup{wrap: answers.wrap})
	eventually(t, "the first read's completion", r.w.Following)
	answered, let := answers.hold(t)
	type barrier struct {
		progress kvwatch.Progress
		err      error
	}
	barriers := make(chan barrier, 1)
	go func() {
		progress, err := r.w.WaitCaughtUp(testwait.Context(t), math.MaxInt64)
		barriers <- barrier{progress, err}
	}()
	wait(t, answered, "the barrier's read of the stream to be answered")
	r.rollBack(t)
	r.observing()
	if err := r.w.Check(); err != nil {
		t.Fatalf("Check after the cut: %v", err)
	}
	let()
	got := testwait.Receive(t, "the held barrier to answer", barriers)
	if got.err != nil || got.progress.CaughtUp || got.progress.LastSeq != cachedRevision {
		t.Fatalf("the barrier whose answer named %d, held across the rollback's invalidation, = %+v, %v; want no catch-up proof",
			cachedRevision, got.progress, got.err)
	}
	r.repair(t)
	r.requireRolledBack(t)
}

// A rollback observation through a stale point invalidates nothing: a point taken before the
// rollback, handed to ObserveRollback with the restored stream once Check's repair completed,
// leaves the repair's proof, epoch and copy as they were, and arms no read.
func TestAStaleRollbackObservationCannotInvalidateANewerRepair(t *testing.T) {
	r := newRollbackRigWith(t, certifyingRollback(rollbackSetup{}))
	eventually(t, "the first read's completion", r.w.Following)
	point := r.w.ReadPoint()
	r.rollBack(t)
	r.observing()
	if err := r.w.Check(); err != nil {
		t.Fatalf("Check after the cut: %v", err)
	}
	r.repair(t)
	state, err := r.kv.ReadStreamState(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the restored stream: %v", err)
	}
	if r.w.ObserveRollback(point, state) {
		t.Fatalf("ObserveRollback took the rollback on a point from before it (%+v) with %+v", point, state)
	}
	if fresh := r.w.ReadPoint(); r.w.ObserveRollback(fresh, state) {
		t.Fatalf("ObserveRollback took a rollback on the repair's own point (%+v) with a stream at its last sequence (%+v)", fresh, state)
	}
	r.requireStaleAnswerChangesNothing(t, "ObserveRollback's", func() {}, closedChannel())
}

// closedChannel is a channel already closed.
func closedChannel() <-chan struct{} {
	done := make(chan struct{})
	close(done)
	return done
}

// wrap is kv with its stream reads going through k, for a rig's watcher handle
// (rollbackSetup.wrap).
func (k *heldAnswers) wrap(kv bus.KeyValue) bus.KeyValue {
	k.JetStream = kv.Streams()
	return k.handle(kv)
}

// requireStaleAnswerChangesNothing lets a held answer go (let), waits for its reader to act on it
// (acted), and fails the test unless the repair that completed meanwhile still stands: its proof
// through the restored last sequence, its epoch, following, no read due, the one read begun since
// the rollback, and the rollback's three results (requireRolledBack).
func (r *rollbackRig) requireStaleAnswerChangesNothing(t *testing.T, what string, let func(), acted <-chan struct{}) {
	t.Helper()
	epoch := r.w.Epoch()
	let()
	wait(t, acted, what+" stale answer to be acted on")
	through, _, resumable := kvwatch.Through(r.w)
	if !resumable || through != restoredRevision || r.w.Epoch() != epoch || !r.w.Following() || r.w.NeedsRead() {
		t.Fatalf("after %s stale answer: through %d, proof %v, epoch %d, Following %v, NeedsRead %v; "+
			"want the repair's proof through %d in epoch %d, following, with no read due",
			what, through, resumable, r.w.Epoch(), r.w.Following(), r.w.NeedsRead(), restoredRevision, epoch)
	}
	r.requireRolledBack(t)
}

// replayRig is a resumed read whose replay the test paces: the copy follows a bucket of keep,
// doomed and nothing else, misses six puts and doomed's delete while its connection is down, and
// resumes 1 s into the outage through a paced watch (paced) that never hands on what drop names.
// It returns the rig and the paced replay, once the resumed read has installed.
func replayRig(t *testing.T, puts int, drop func(jetstream.KeyValueEntry) bool) (*resumeRig, *paced) {
	t.Helper()
	paused := newPausing(t)
	r := newResumeRig(t, []string{"keep", "doomed"}, nil, paused.step())
	paused.stop()
	r.outage(time.Second)
	for i := range puts {
		r.put(t, fmt.Sprintf("p%02d", i), "p")
	}
	r.del(t, "doomed")
	replay := newPaced(drop)
	r.move(t, replay.step())
	if read := r.lastRead(t); !read.Resumed {
		t.Fatalf("the move after the outage began %+v, want a resumed read", read)
	}
	return r, replay
}

// A resumed read that does not end before its deadline completes nothing and reads in full. Its
// replay is paced one record every 9 fake seconds, so no idle gap reaches the 10 s scan timeout,
// and passes the copy's proof time plus the resume age before its end; the marker of a key it
// deleted was purged before the replay reached it. The deadline, fixed when the read began, ends
// it; one whole read follows, and the deleted key is out of the copy.
func TestAResumedReadPastItsDeadlineCompletesNothingAndReadsInFull(t *testing.T) {
	const puts = 12
	r, replay := replayRig(t, puts, func(entry jetstream.KeyValueEntry) bool { return entry.Key() == "doomed" })
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	deadline := r.timers.last(t, resumeAge-time.Second)
	r.purge(t, &natsgo.StreamPurgeRequest{Subject: "$KV." + testBucketName + ".doomed"})
	for i := range puts {
		replay.let(1)
		r.holds(t, fmt.Sprintf("p%02d", i), "p")
		r.now.advance(9 * time.Second)
		r.mono.advance(9 * time.Second)
	}
	deadline.fire()
	replay.let(1)
	if r.w.Following() {
		t.Fatal("the resumed read past its deadline completed")
	}
	for _, done := range r.cache.completions() {
		if done.Resumed {
			t.Fatalf("the resumed read past its deadline completed %+v", done)
		}
	}
	if lines := causing(r.logs(), kvwatch.DeadlineCause); len(lines) == 0 {
		t.Fatal("no line names the missed resume deadline")
	}
	r.timers.last(t, rereadNow).fire()
	eventually(t, "the whole read the deadline started to complete", r.w.Following)
	if got := creates.Take(t); len(got) != 1 || got[0].DeliverPolicy != "last_per_subject" {
		t.Fatalf("after the deadline the watcher created %+v, want one whole read", got)
	}
	r.holds(t, "doomed", "")
	r.holds(t, "keep", "keep")
}

// A resumed read whose paced replay ends before its deadline completes, resumed, and its delete
// reaches the copy.
func TestAResumedReadInsideItsDeadlineCompletes(t *testing.T) {
	const puts = 6
	r, replay := replayRig(t, puts, nil)
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	for range puts + 1 {
		replay.let(1)
		r.now.advance(9 * time.Second)
		r.mono.advance(9 * time.Second)
	}
	replay.let(1)
	eventually(t, "the resumed read to complete", r.w.Following)
	done := r.cache.completions()
	if last := done[len(done)-1]; !last.Resumed {
		t.Fatalf("the read that completed was %+v, want the resumed one", last)
	}
	if got := creates.Take(t); len(got) != 0 {
		t.Fatalf("the resumed read inside its deadline was followed by the creates %+v, want none", got)
	}
	r.holds(t, "doomed", "")
	r.holds(t, "keep", "keep")
}

// The watcher's own re-reads stay whole reads, whichever cause armed them, though the watcher has a
// resume age and its copy a proof.
func TestTheWatchersOwnReReadsStayFullReads(t *testing.T) {
	requireWholeReRead := func(t *testing.T, r *resumeRig, creates *testnats.ConsumerCreates, fire func()) {
		t.Helper()
		before := len(r.cache.reads())
		fire()
		eventually(t, "the re-read to complete", r.w.Following)
		reads := r.cache.reads()
		if len(reads) != before+1 || reads[before].Resumed {
			t.Fatalf("the re-read began %+v, want one whole read", reads[before:])
		}
		got := creates.Take(t)
		if len(got) == 0 || got[len(got)-1].DeliverPolicy != "last_per_subject" {
			t.Fatalf("the re-read created %+v, want a whole read last", got)
		}
	}
	t.Run("a timed-out scan", func(t *testing.T) {
		r := newResumeRig(t, []string{"a"}, nil)
		creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
		r.outage(time.Second)
		r.move(t, stallsAfter(0))
		r.now.advance(kvwatch.ScanIdleTimeout)
		r.timers.lastIdle(t).fire()
		eventually(t, "the timed-out scan's re-read to be armed", func() bool { return len(r.timers.armed(5*time.Second)) > 0 })
		requireWholeReRead(t, r, creates, r.timers.last(t, 5*time.Second).fire)
	})
	t.Run("a recreated bucket", func(t *testing.T) {
		r := newResumeRig(t, []string{"a"}, nil)
		creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
		recreate(t, r.admin, "a")
		r.timers.last(t, probeEvery).fire()
		requireWholeReRead(t, r, creates, r.timers.last(t, rereadNow).fire)
	})
	t.Run("a stream it could not confirm", func(t *testing.T) {
		r := newResumeRig(t, []string{"a"}, nil)
		streams := &heldStreams{JetStream: r.handle.Streams()}
		end := newHeldEnd(t)
		r.outage(time.Second)
		if err := kvwatch.WatchOn(r.w, streams.handle(scripted(r.handle, end.step()).handle())); err != nil {
			t.Fatalf("the move: %v", err)
		}
		wait(t, end.reached, "the resumed read to deliver every record")
		creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
		streams.refuse(errors.New("the stream read is refused"))
		end.let()
		wait(t, end.handled, "the read's end to be handled")
		streams.refuse(nil)
		requireWholeReRead(t, r, creates, r.timers.last(t, 5*time.Second).fire)
	})
	t.Run("a stream that went back", func(t *testing.T) {
		r := newRollbackRigWith(t, rollbackSetup{options: []kvwatch.Option{kvwatch.WithResumeAge(time.Hour)}})
		eventually(t, "the first read's completion", r.w.Following)
		r.rollBack(t)
		r.observing()
		if err := r.w.Check(); err != nil {
			t.Fatalf("Check after the cut: %v", err)
		}
		r.repair(t)
		r.requireRolledBack(t)
	})
	t.Run("a missed resume deadline", func(t *testing.T) {
		r, _ := replayRig(t, 1, nil)
		creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
		deadline := r.timers.last(t, resumeAge-time.Second)
		r.now.advance(resumeAge)
		r.mono.advance(resumeAge)
		deadline.fire()
		requireWholeReRead(t, r, creates, r.timers.last(t, rereadNow).fire)
	})
	t.Run("a read the caller asks for", func(t *testing.T) {
		r := newResumeRig(t, []string{"a"}, nil)
		creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
		if !r.w.ReadAgain(r.w.ReadPoint(), "a caller's read") {
			t.Fatal("ReadAgain refused the watcher's own current point")
		}
		requireWholeReRead(t, r, creates, r.timers.last(t, rereadNow).fire)
	})
	t.Run("a missed change", func(t *testing.T) {
		delivery := newPaced(nil)
		r := startResumeRig(t, []string{"a"}, []kvwatch.Option{kvwatch.WithResumeAge(resumeAge), kvwatch.WithMissedChangeRead(missedChangeBound)}, delivery.step())
		delivery.let(2)
		eventually(t, "the first read's completion", r.w.Following)
		creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
		r.put(t, "b", "b")
		r.timers.last(t, probeEvery).fire()
		r.now.advance(missedChangeBound)
		r.mono.advance(missedChangeBound)
		r.timers.last(t, missedChangeBound).fire()
		requireWholeReRead(t, r, creates, r.timers.last(t, rereadNow).fire)
		r.holds(t, "b", "b")
	})
}

// ReadAgain of a point a rewatch has since replaced reads nothing: it reports false and arms no
// read, so a caller that compared one generation repairs nothing into the next.
func TestReadAgainOfAReplacedGenerationReadsNothing(t *testing.T) {
	r := newResumeRig(t, []string{"a"}, nil)
	point := r.w.ReadPoint()
	r.outage(time.Second)
	r.rewatch(t)
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	armed := r.timers.count()
	if r.w.ReadAgain(point, "a caller's read") {
		t.Fatalf("ReadAgain took a point of a replaced generation (%+v)", point)
	}
	if waits := r.timers.since(armed); len(waits) != 0 {
		t.Fatalf("ReadAgain of a replaced generation armed a wait of %v", waits[0].delay)
	}
	if got := creates.Take(t); len(got) != 0 {
		t.Fatalf("ReadAgain of a replaced generation created %+v, want nothing", got)
	}
}

// missedChangeBound is the missed-change bound of the rows that give one (WithMissedChangeRead):
// the role claim watcher's, 30 s.
const missedChangeBound = 30 * time.Second

// A copy that stays a few seconds behind its bucket under steady writes still advances its proof
// time, and a missed change is measured from the oldest probe that found it behind. The copy's
// delivery is held (paced) and let go 3 s after each write, with a probe 2 s apart: each probe that
// finds the copy behind is kept in send order, the oldest arms the one missed-change wait at its
// send plus the bound, and a newer probe arms no wait of its own. Each record delivered applies the
// oldest kept probe, whose send moves the proof time, and the wait moves to the next oldest. Once
// delivery stops, a wait that fires early arms again for what remains, and the one whole read
// starts at the oldest pending send plus the bound, not the newest. A watcher without the bound
// keeps one probe, so its proof time advances less under the same lag, and it starts no read.
func TestSteadyLagAdvancesTheProofAndKeepsTheOldestMissedChangeDeadline(t *testing.T) {
	// lag runs the steady lag on r, whose delivery is held, and returns the send of each probe it
	// fired, in order.
	lag := func(t *testing.T, r *resumeRig, delivery *paced, missed func(t *testing.T, step string)) []time.Time {
		t.Helper()
		advance := func(d time.Duration) {
			r.now.advance(d)
			r.mono.advance(d)
		}
		probe := func() time.Time {
			sent := r.now.Now()
			r.timers.last(t, probeEvery).fire()
			return sent
		}
		deliver := func(key string, revision uint64) {
			delivery.let(1)
			eventually(t, "the copy to apply "+key, func() bool {
				through, _, _ := kvwatch.Through(r.w)
				return through >= revision
			})
		}
		b := r.put(t, "b", "b")
		sent := []time.Time{probe()}
		missed(t, "the first probe that found the copy behind")
		advance(2 * time.Second)
		c := r.put(t, "c", "c")
		sent = append(sent, probe())
		missed(t, "a newer probe")
		advance(time.Second)
		deliver("b", b)
		missed(t, "the oldest probe's sequence applied")
		advance(time.Second)
		r.put(t, "d", "d")
		sent = append(sent, probe())
		advance(time.Second)
		deliver("c", c)
		missed(t, "the next oldest probe's sequence applied")
		return sent
	}
	// missedWaits is every wait r armed since mark that is neither a probe's nor a re-read's: the
	// missed-change waits, and the resume deadline of no read here.
	missedWaits := func(r *resumeRig, mark int) []*pendingWait {
		var waits []*pendingWait
		for _, wait := range r.timers.since(mark) {
			if wait.delay != probeEvery && wait.delay != rereadNow && wait.delay != bus.RepairGrace {
				waits = append(waits, wait)
			}
		}
		return waits
	}

	t.Run("a watcher with a missed-change bound", func(t *testing.T) {
		delivery := newPaced(nil)
		r := startResumeRig(t, []string{"a"}, []kvwatch.Option{kvwatch.WithResumeAge(resumeAge), kvwatch.WithMissedChangeRead(missedChangeBound)}, delivery.step())
		delivery.let(2)
		eventually(t, "the first read's completion", r.w.Following)
		mark := r.timers.count()
		// want is the delay each missed-change wait the rows arm in order is armed for.
		var want []time.Duration
		requireMissed := func(t *testing.T, step string, delay time.Duration) {
			t.Helper()
			if delay > 0 {
				want = append(want, delay)
			}
			waits := missedWaits(r, mark)
			got := make([]time.Duration, len(waits))
			for i, wait := range waits {
				got[i] = wait.delay
			}
			if !slices.Equal(got, want) {
				t.Fatalf("after %s the watcher armed the missed-change waits %v, want %v", step, got, want)
			}
			for _, wait := range waits[:max(len(waits)-1, 0)] {
				if !wait.stopped.Load() {
					t.Fatalf("after %s an earlier missed-change wait of %v is still armed beside the newest", step, wait.delay)
				}
			}
		}
		var sent []time.Time
		step := 0
		sent = lag(t, r, delivery, func(t *testing.T, what string) {
			t.Helper()
			step++
			switch step {
			case 1:
				requireMissed(t, what, missedChangeBound)
			case 2:
				requireMissed(t, what, 0)
			case 3:
				// The probe sent 2 s after the first is the oldest now, 1 s ago.
				requireMissed(t, what, missedChangeBound-time.Second)
				if shown := kvwatch.ShownAt(r.w); !shown.Equal(r.now.Now().Add(-3 * time.Second)) {
					t.Fatalf("with the first probe's sequence applied the proof time is %s, want that probe's send %s", shown, r.now.Now().Add(-3*time.Second))
				}
			case 4:
				requireMissed(t, what, missedChangeBound-time.Second)
			}
		})
		if shown := kvwatch.ShownAt(r.w); !shown.Equal(sent[1]) {
			t.Fatalf("under a steady 3 s lag the proof time is %s, want the send of the second probe %s: the proof did not advance", shown, sent[1])
		}
		oldest := sent[2]

		// Delivery stops. A probe that finds the copy behind again arms nothing, and a wait that
		// fires before the oldest pending send plus the bound arms again for what remains.
		r.now.advance(time.Second)
		r.mono.advance(time.Second)
		r.timers.last(t, probeEvery).fire()
		requireMissed(t, "a probe after delivery stopped", 0)
		if kept := kvwatch.Candidates(r.w); kept != 2 {
			t.Fatalf("with delivery stopped the watcher keeps %d answered probes, want the 2 the copy has not applied", kept)
		}
		reads := len(r.cache.reads())
		r.timers.last(t, missedChangeBound-time.Second).fire()
		requireMissed(t, "a missed-change wait that fired early", missedChangeBound-2*time.Second)
		if waits := r.timers.armed(rereadNow); len(waits) != 0 {
			t.Fatalf("a missed-change wait that fired %s after the oldest pending probe armed a read", r.now.Now().Sub(oldest))
		}
		r.now.advance(oldest.Add(missedChangeBound).Sub(r.now.Now()))
		r.mono.advance(missedChangeBound - 2*time.Second)
		r.timers.last(t, missedChangeBound-2*time.Second).fire()
		if lines := causing(r.logs(), kvwatch.MissedChangeCause); len(lines) != 1 {
			t.Fatalf("at the oldest pending probe's send plus the bound the watcher logged %d lines naming the missed change, want one", len(lines))
		}
		r.timers.last(t, rereadNow).fire()
		eventually(t, "the missed change's whole read to complete", r.w.Following)
		if begun := r.cache.reads()[reads:]; len(begun) != 1 || begun[0].Resumed {
			t.Fatalf("the missed change began %+v, want one whole read", begun)
		}
		r.holds(t, "d", "d")
		if kept := kvwatch.Candidates(r.w); kept != 0 {
			t.Fatalf("after the whole read the watcher keeps %d answered probes, want none of the old generation", kept)
		}
	})

	t.Run("control: a watcher with no missed-change bound", func(t *testing.T) {
		delivery := newPaced(nil)
		r := startResumeRig(t, []string{"a"}, []kvwatch.Option{kvwatch.WithResumeAge(resumeAge)}, delivery.step())
		delivery.let(2)
		eventually(t, "the first read's completion", r.w.Following)
		mark := r.timers.count()
		sent := lag(t, r, delivery, func(t *testing.T, what string) {
			t.Helper()
			if waits := missedWaits(r, mark); len(waits) != 0 {
				t.Fatalf("after %s a watcher with no missed-change bound armed a wait of %v", what, waits[0].delay)
			}
			if kept := kvwatch.Candidates(r.w); kept > 1 {
				t.Fatalf("after %s a watcher with no missed-change bound keeps %d answered probes, want one at most", what, kept)
			}
		})
		if shown := kvwatch.ShownAt(r.w); !shown.Equal(sent[0]) {
			t.Fatalf("under the same lag the proof time of a watcher that keeps one probe is %s, want the first probe's send %s", shown, sent[0])
		}
		reads := len(r.cache.reads())
		r.now.advance(2 * missedChangeBound)
		r.mono.advance(2 * missedChangeBound)
		r.timers.last(t, probeEvery).fire()
		if waits := r.timers.armed(rereadNow); len(waits) != 0 || len(r.cache.reads()) != reads || !r.w.Following() {
			t.Fatalf("a watcher with no missed-change bound, behind for %s, armed %d reads and began %d (Following %v), want none and still following",
				2*missedChangeBound, len(waits), len(r.cache.reads())-reads, r.w.Following())
		}
	})
}

// A whole read's scan does not move the resume point: it delivers each key's last record in no
// stream order, so the copy is complete through nothing until the read completes, and then through
// the read's own last sequence.
func TestAFullReadsScanDoesNotMoveTheResumePoint(t *testing.T) {
	held := newHeldEnd(t)
	r := startResumeRig(t, []string{"a", "b", "c"}, []kvwatch.Option{kvwatch.WithResumeAge(resumeAge)}, held.step())
	wait(t, held.reached, "the first read to deliver every record")
	r.holds(t, "c", "c")
	if through, _, resumable := kvwatch.Through(r.w); through != 0 || resumable {
		t.Fatalf("while the first read's scan runs the copy is complete through %d (proof %v), want nothing", through, resumable)
	}
	held.let()
	eventually(t, "the first read's completion", r.w.Following)
	if through, _, resumable := kvwatch.Through(r.w); through != r.lastSeq(t) || !resumable {
		t.Fatalf("after the first read the copy is complete through %d (proof %v), want %d", through, resumable, r.lastSeq(t))
	}
}

// A copy that follows its bucket moves its resume point with each record it applies.
func TestAFollowingCopyMovesItsResumePointWithEachRecord(t *testing.T) {
	r := newResumeRig(t, []string{"a"}, nil)
	for _, key := range []string{"b", "c", "a"} {
		revision := r.put(t, key, key+"2")
		r.holds(t, key, key+"2")
		eventually(t, fmt.Sprintf("the copy to be complete through %s's record at %d", key, revision), func() bool {
			through, _, _ := kvwatch.Through(r.w)
			return through == revision
		})
	}
}

// A resumed read moves the resume point with each record of its replay, which comes in stream order.
func TestAResumedReadMovesTheResumePointWithEachRecord(t *testing.T) {
	const puts = 3
	r, replay := replayRig(t, puts, nil)
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	from := r.lastRead(t).FromRevision
	for i := range puts + 1 {
		replay.let(1)
		revision := from + uint64(i)
		eventually(t, fmt.Sprintf("the copy to be complete through the replay's record at %d", revision), func() bool {
			through, _, _ := kvwatch.Through(r.w)
			return through == revision
		})
	}
	replay.let(1)
	eventually(t, "the resumed read to complete", r.w.Following)
	if got := creates.Take(t); len(got) != 0 {
		t.Fatalf("the resumed read was followed by the creates %+v, want none", got)
	}
}

// A resumed read that completes advances its proof without sweeping: after a 60 s outage with no
// backlog, the copy is complete through the stream's last sequence and shown complete at the
// resumed read's stream read, and a key the bucket lost by a purge of its subject, which sends a
// watch nothing, is still held. A whole read of the same copy removes it.
func TestACompletedResumedReadAdvancesItsProofWithoutSweeping(t *testing.T) {
	r := newResumeRig(t, []string{"a", "hidden"}, nil)
	r.purge(t, &natsgo.StreamPurgeRequest{Subject: "$KV." + testBucketName + ".hidden"})
	before := kvwatch.ShownAt(r.w)
	r.outage(60 * time.Second)
	r.rewatch(t)
	if read := r.lastRead(t); !read.Resumed {
		t.Fatalf("the rewatch began %+v, want a resumed read", read)
	}
	through, _, resumable := kvwatch.Through(r.w)
	if shown := kvwatch.ShownAt(r.w); through != r.lastSeq(t) || !resumable || !shown.Equal(r.now.Now()) || !shown.After(before) {
		t.Fatalf("after the resumed read: through %d (proof %v), shown complete at %v; want through %d, the proof kept, shown at the read's send %v",
			through, resumable, shown, r.lastSeq(t), r.now.Now())
	}
	if value, held := r.cache.value("hidden"); !held || value != "hidden" {
		t.Fatalf("after the resumed read the copy holds hidden = %q (%v), want it kept: a resumed read sweeps nothing", value, held)
	}
	r.outage(resumeAge)
	r.rewatch(t)
	r.holds(t, "hidden", "")
	r.holds(t, "a", "a")
}

// A second outage during a resumed read counts from the first: the resumed read the first outage's
// rewatch began is cut short by another disconnect before it completes, so the copy is still shown
// complete as of before the first, and a rewatch past the resume age since then reads in full.
func TestASecondOutageDuringAResumedReadCountsFromTheFirst(t *testing.T) {
	r, _ := replayRig(t, 2, nil)
	shown := kvwatch.ShownAt(r.w)
	r.outage(40 * time.Second)
	if after := kvwatch.ShownAt(r.w); !after.Equal(shown) {
		t.Fatalf("the second outage moved the proof time from %v to %v", shown, after)
	}
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	r.outage(60 * time.Second)
	r.rewatch(t)
	r.requireWholeRead(t, "the rewatch 101 s after the copy was last shown complete", creates, kvwatch.OutageCause)
	r.holds(t, "doomed", "")
}

// A rollback that kept the stream's identity is reported as the sequence loss it is, never as a
// recreated bucket: the line that finds it and the line that installs its repair carry the rollback's
// cause, the stream's unchanged identity and the sequences compared, and no line carries a recreate's
// cause.
func TestRollbackReportsSequenceLossWithoutClaimingBucketRecreation(t *testing.T) {
	logger, records := jsonLogger(t)
	r := newRollbackRigWith(t, rollbackSetup{options: []kvwatch.Option{kvwatch.WithLogger(logger)}})
	eventually(t, "the first read's completion", r.w.Following)
	r.rollBack(t)
	r.observing()
	if err := r.w.Check(); err != nil {
		t.Fatalf("Check after the cut: %v", err)
	}
	r.repair(t)
	lines := causing(records(), kvwatch.WentBackCause)
	found := slices.IndexFunc(lines, func(line map[string]any) bool { return line["reference"] != nil })
	if found < 0 || len(lines) < 2 {
		t.Fatalf("the lines naming the rollback are %v, want the finding and the repair's install", lines)
	}
	finding := lines[found]
	created, err := time.Parse(time.RFC3339Nano, fmt.Sprint(finding["created"]))
	if err != nil || !created.Equal(r.created) || finding["raft_group"] != "" ||
		finding["last_seq"] != float64(restoredRevision) || finding["reference"] != float64(cachedRevision) || finding["level"] != "INFO" {
		t.Fatalf("the rollback's finding = %v, want INFO naming the kept creation time %v, no Raft group, the last sequence %d and the reference %d",
			finding, r.created, restoredRevision, cachedRevision)
	}
	if recreated := causing(records(), kvwatch.RecreatedCause); len(recreated) != 0 {
		t.Fatalf("a rollback that kept the stream's identity logged a recreate: %v", recreated)
	}
	r.requireRolledBack(t)
}

// A resumed copy's fence stays bounded as the bucket deletes keys: 1,000 keys written and deleted
// while the copy follows leave the fence at the live keys' count, each deleted key forgotten once
// the copy is complete through its marker, with no whole read to sweep them. It stays so, and no
// read begins, once both fake clocks have moved the resume age on and every wait due by then has
// fired.
func TestAResumedCopysFenceStaysBoundedAsTheBucketDeletesKeys(t *testing.T) {
	r := newResumeRig(t, []string{"live-1", "live-2"}, nil)
	r.outage(time.Second)
	r.rewatch(t)
	if read := r.lastRead(t); !read.Resumed {
		t.Fatalf("the rewatch began %+v, want a resumed read", read)
	}
	reads := len(r.cache.reads())
	for i := range 1000 {
		key := fmt.Sprintf("churn-%04d", i)
		r.put(t, key, key)
		if err := r.kv.Delete(key); err != nil {
			t.Fatalf("delete %s: %v", key, err)
		}
	}
	last := r.lastSeq(t)
	eventually(t, "the copy to be complete through the last marker", func() bool {
		through, _, _ := kvwatch.Through(r.w)
		return through == last
	})
	eventually(t, "the fence to hold the 2 live keys alone", func() bool { return r.cache.fenceLen() == 2 })
	r.now.advance(resumeAge)
	r.mono.advance(resumeAge)
	for _, armed := range r.timers.due(resumeAge) {
		if !armed.stopped.Load() {
			armed.fire()
		}
	}
	if fences, begun := r.cache.fenceLen(), len(r.cache.reads()); fences != 2 || begun != reads {
		t.Fatalf("100 fake seconds after the last marker, with every wait due by then fired, the fence holds %d keys and %d reads began, want the 2 live keys and no read",
			fences, begun-reads)
	}
}

// A completed whole read forgets the fence of each key it found deleted: the scan delivers the
// marker each deleted key's last record is, and the completion, complete through the read's last
// sequence, forgets them all.
func TestACompletedFullReadForgetsTheFenceOfEachDeletedKey(t *testing.T) {
	paused := newPausing(t)
	r := newResumeRig(t, []string{"live", "gone-1", "gone-2"}, nil, paused.step())
	paused.stop()
	r.outage(resumeAge)
	r.del(t, "gone-1")
	r.del(t, "gone-2")
	r.rewatch(t)
	if read := r.lastRead(t); read.Resumed {
		t.Fatalf("the rewatch past the resume age began %+v, want a whole read", read)
	}
	r.holds(t, "gone-1", "")
	eventually(t, "the fence to hold the live key alone", func() bool { return r.cache.fenceLen() == 1 })
}

// A whole read keeps the fence of a key it found deleted until it completes: while its end is held,
// the marker its scan delivered is still fenced, and the completion forgets it.
func TestAFullReadKeepsTheFenceOfADeletedKeyUntilItCompletes(t *testing.T) {
	paused := newPausing(t)
	r := newResumeRig(t, []string{"live", "gone"}, nil, paused.step())
	paused.stop()
	r.outage(resumeAge)
	marker := r.del(t, "gone")
	end := newHeldEnd(t)
	r.move(t, end.step())
	wait(t, end.reached, "the whole read to deliver every record")
	r.holds(t, "gone", "")
	if fence := r.cache.fenceFor(r.w.Epoch(), "gone"); fence != marker || r.cache.fenceLen() != 2 {
		t.Fatalf("while the whole read runs the fence holds %d for gone and %d keys, want its marker %d and both keys", fence, r.cache.fenceLen(), marker)
	}
	end.let()
	eventually(t, "the whole read to complete", r.w.Following)
	eventually(t, "the completion to forget gone's fence", func() bool {
		return r.cache.fenceFor(r.w.Epoch(), "gone") == 0 && r.cache.fenceLen() == 1
	})
}

// A resume after an interrupted whole read ends that read's marks and forgets what they held back,
// with no sweep: a caller-requested whole read is cut short by a disconnect while a local delete
// lands in it, and the rewatch resumes from the retained proof. The resumed replay delivers the
// delete's marker and its fence is forgotten, later deletes are forgotten as they arrive, the fence
// ends at
// the live keys, and a key the bucket lost by a purge of its subject is still held.
func TestAResumeAfterAnInterruptedFullReadDrainsDeferredFences(t *testing.T) {
	end := newHeldEnd(t)
	r := newResumeRig(t, []string{"live", "local", "later", "hidden"}, nil, nil, end.step())
	r.purge(t, &natsgo.StreamPurgeRequest{Subject: "$KV." + testBucketName + ".hidden"})
	askRead(t, r.w)
	r.timers.last(t, rereadNow).fire()
	wait(t, end.reached, "the whole re-read to deliver every record")
	if err := r.kv.Delete("local"); err != nil {
		t.Fatalf("delete local: %v", err)
	}
	marker := r.lastSeq(t)
	if outcome := r.cache.evict(r.w, r.w.Epoch(), "local", marker); outcome != kvwatch.Applied {
		t.Fatalf("the local delete reached the copy as %d, want Applied (%d)", outcome, kvwatch.Applied)
	}
	r.w.Disconnected()
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	r.rewatch(t)
	if read := r.lastRead(t); !read.Resumed {
		t.Fatalf("the rewatch after the interrupted whole read began %+v, want a resumed read from the retained proof", read)
	}
	if got := creates.Take(t); len(got) != 1 || got[0].DeliverPolicy != "by_start_sequence" {
		t.Fatalf("the rewatch created %+v, want one resumed read", got)
	}
	eventually(t, "the local delete's fence to be forgotten once the replay delivered its marker", func() bool {
		return r.cache.fenceFor(r.w.Epoch(), "local") == 0
	})
	later := r.del(t, "later")
	eventually(t, "the later delete's fence to be forgotten", func() bool {
		through, _, _ := kvwatch.Through(r.w)
		return through == later && r.cache.fenceFor(r.w.Epoch(), "later") == 0
	})
	if fences := r.cache.fenceLen(); fences != 2 {
		t.Fatalf("after the resume the fence holds %d keys, want live and hidden alone", fences)
	}
	if value, held := r.cache.value("hidden"); !held || value != "hidden" {
		t.Fatalf("after the resume the copy holds hidden = %q (%v), want it kept: no sweep ran", value, held)
	}
}

// TestFenceForRejectsAPreRollbackEpoch: after a rollback's repair, a handle of the space before the
// rollback reads no fence, and a handle of the new space reads the new space's fence alone: K's
// restored revision, and then the revision of K's next write.
func TestFenceForRejectsAPreRollbackEpoch(t *testing.T) {
	r := newRollbackRig(t)
	eventually(t, "the first read's completion", r.w.Following)
	r.rollBack(t)
	r.observing()
	if err := r.w.Check(); err != nil {
		t.Fatalf("Check after the cut: %v", err)
	}
	r.repair(t)
	epoch := r.w.Epoch()
	if old, current := r.cache.fenceFor(r.epoch, rollbackKey), r.cache.fenceFor(epoch, rollbackKey); old != 0 || current != restoredRevision {
		t.Fatalf("after the repair FenceFor(K) = %d for a pre-rollback handle and %d for a current one, want 0 and %d", old, current, restoredRevision)
	}
	r.requireRolledBack(t)
	if old, current := r.cache.fenceFor(r.epoch, rollbackKey), r.cache.fenceFor(epoch, rollbackKey); old != 0 || current != restoredRevision+1 {
		t.Fatalf("after K's next write FenceFor(K) = %d for a pre-rollback handle and %d for a current one, want 0 and %d", old, current, restoredRevision+1)
	}
}

// groupAs is a bucket's jetstream context whose every stream read reports the stream's Raft group as
// group once the test sets one, as a stream restored through the cluster reports a new group; the
// rest of what the read reports is the server's.
type groupAs struct {
	jetstream.JetStream
	mu    sync.Mutex
	group string
}

func (s *groupAs) set(group string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.group = group
}

func (s *groupAs) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := s.JetStream.Stream(ctx, name)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	group := s.group
	s.mu.Unlock()
	if group == "" {
		return stream, nil
	}
	return groupedStream{Stream: stream, group: group}, nil
}

// groupedStream is a stream read whose cached information names group as its Raft group.
type groupedStream struct {
	jetstream.Stream
	group string
}

func (s groupedStream) CachedInfo() *jetstream.StreamInfo {
	info := *s.Stream.CachedInfo()
	info.Cluster = &jetstream.ClusterInfo{Name: "restored", RaftGroup: s.group}
	return &info
}

// clusterBucket starts a three-server cluster, creates the rows' bucket on it with three copies and
// keys, each key's value its own name, and returns the cluster, a connection to it and the bucket's
// handle on that connection.
func clusterBucket(t *testing.T, keys ...string) (*testnats.Cluster, *natsgo.Conn, bus.KeyValue) {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	conn := bustest.Client(t, cluster.URL(), bustest.AnsweredOnTheWallClock(t)...).Connection()
	kv := wrap(t, conn, cluster.CreateKeyValue(t, conn, &natsgo.KeyValueConfig{Bucket: testBucketName, Replicas: 3}))
	for _, key := range keys {
		if _, err := kv.Put(key, []byte(key)); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	return cluster, conn, kv
}

// warmCertifiedAnchor waits for a certified whole read before a row's observation. A completed
// uncertified read may be followed by another real full read, under the same test give-up, without
// moving the watcher's clock or changing its bucket handle.
func warmCertifiedAnchor(t *testing.T, w *kvwatch.Watcher, kv bus.KeyValue) {
	t.Helper()
	run := testwait.Context(t)
	eventually(t, "a completed read with a genuine certified anchor", func() bool {
		if !w.Following() {
			return false
		}
		if _, valid, _, _ := kvwatch.Certification(w); valid {
			return true
		}
		if err := kvwatch.RereadUnder(w, run, kv, kvwatch.Generation(w)); err != nil {
			t.Fatalf("the R3 warm-up's full read: %v", err)
		}
		return false
	})
}

// A restore through a cluster can keep a stream's creation time and gives it a new Raft group, and a
// new group forces a whole read in a new epoch: the bucket is deleted and created again on a
// three-server cluster, and its stream read through the creation-time fixture (createdAs) reports the
// old creation time; the rewatch reads in full, and the old bucket's keys are out of the copy.
func TestARaftGroupChangeWithTheSameCreatedTimeForcesAFullRead(t *testing.T) {
	cluster, conn, kv := clusterBucket(t, "old", "both")
	info, err := jetStream(t, conn).StreamInfo(testStream)
	if err != nil || info.Cluster == nil || info.Cluster.RaftGroup == "" {
		t.Fatalf("the bucket's stream reads %+v, %v: want a stream with a Raft group", info, err)
	}
	cache := newValuesCache()
	w := kvwatch.New("test cache", kv, cache, kvwatch.WithResumeAge(time.Hour), kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(w.Stop)
	w.Start()
	warmCertifiedAnchor(t, w, kv)
	if _, valid, _, _ := kvwatch.Certification(w); !valid {
		t.Fatal("the R3 warm-up did not establish a genuine certified anchor")
	}
	deleteTestBucket(t, jetStream(t, conn))
	recreated := wrap(t, conn, cluster.CreateKeyValue(t, conn, &natsgo.KeyValueConfig{Bucket: testBucketName, Replicas: 3}))
	for _, key := range []string{"both", "fresh"} {
		if _, err := recreated.Put(key, []byte("new")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	again, err := jetStream(t, conn).StreamInfo(testStream)
	if err != nil || again.Cluster == nil || again.Cluster.RaftGroup == "" || again.Cluster.RaftGroup == info.Cluster.RaftGroup {
		t.Fatalf("the recreated stream reads %+v, %v: want a Raft group other than %q", again, err, info.Cluster.RaftGroup)
	}
	restored := bus.NewKeyValue(recreated.Legacy(), scripted(recreated, disqualifiedWatch).handle().WatchHandle(), createdAs{JetStream: recreated.Streams(), created: info.Created})
	creates := testnats.FollowConsumerCreates(t, conn, testStream)
	w.Disconnected()
	if err := kvwatch.WatchOn(w, restored); err != nil {
		t.Fatalf("the rewatch onto the restored bucket: %v", err)
	}
	eventually(t, "the rewatch's read to complete", w.Following)
	if got := creates.Take(t); len(got) != 1 || got[0].DeliverPolicy != "last_per_subject" {
		t.Fatalf("the rewatch onto a new Raft group created %+v, want one whole read", got)
	}
	reads := cache.reads()
	if last := reads[len(reads)-1]; !last.Recreated || last.Resumed || last.Epoch != 1 || last.RaftGroup != again.Cluster.RaftGroup || !last.Stream.Equal(info.Created) {
		t.Fatalf("the rewatch began %+v, want the whole first read of epoch 1 on the new group %q under the old creation time", last, again.Cluster.RaftGroup)
	}
	if _, held := cache.value("old"); held {
		t.Fatal("the old bucket's key is still in the copy after the new group's whole read")
	}
	if value, _ := cache.value("fresh"); value != "new" {
		t.Fatalf("after the new group's whole read the copy holds fresh = %q, want %q", value, "new")
	}
}

// A stable Raft group resumes across a leader change: the group keeps its name when another member
// leads it, so a rewatch after the move resumes.
func TestAStableRaftGroupResumesAcrossALeaderChange(t *testing.T) {
	cluster, conn, kv := clusterBucket(t, "a", "b")
	cache := newValuesCache()
	w := kvwatch.New("test cache", kv, cache, kvwatch.WithResumeAge(time.Hour), kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(w.Stop)
	w.Start()
	warmCertifiedAnchor(t, w, kv)
	if _, valid, _, _ := kvwatch.Certification(w); !valid {
		t.Fatal("the R3 warm-up did not establish a genuine certified anchor")
	}
	info, err := jetStream(t, conn).StreamInfo(testStream)
	if err != nil || info.Cluster == nil {
		t.Fatalf("read the stream: %+v, %v", info, err)
	}
	next := slices.IndexFunc(cluster.Servers, func(server *testnats.Server) bool { return server.Name() != info.Cluster.Leader })
	cluster.MoveStreamLeader(t, testStream, next)
	moved, err := jetStream(t, conn).StreamInfo(testStream)
	if err != nil || moved.Cluster == nil || moved.Cluster.Leader == info.Cluster.Leader || moved.Cluster.RaftGroup != info.Cluster.RaftGroup {
		t.Fatalf("after the move the stream reads %+v, %v: want another leader of the group %q", moved, err, info.Cluster.RaftGroup)
	}
	creates := testnats.FollowConsumerCreates(t, conn, testStream)
	w.Disconnected()
	if err := kvwatch.WatchOn(w, scripted(kv, disqualifiedWatch).handle()); err != nil {
		t.Fatalf("the rewatch after the leader change: %v", err)
	}
	eventually(t, "the rewatch's read to complete", w.Following)
	if got := creates.Take(t); len(got) != 1 || got[0].DeliverPolicy != "by_start_sequence" || got[0].OptStartSeq != info.State.LastSeq+1 {
		t.Fatalf("the rewatch after the leader change created %+v, want one resumed read from %d", got, info.State.LastSeq+1)
	}
}

// WaitCaughtUp rejects a stream read that names another Raft group: the copy applied the stream's
// last sequence, and a read under the watcher's own group proves the catch-up, while one under
// another group, the same creation time and sequences, proves none.
func TestWaitCaughtUpRejectsARaftGroupChange(t *testing.T) {
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	putKeys(t, kv, "a", "b")
	streams := &groupAs{JetStream: kv.Streams()}
	w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), streams), newSeen(), kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the first read's completion", w.Following)
	if progress, err := w.WaitCaughtUp(testwait.Context(t), math.MaxInt64); err != nil || !progress.CaughtUp {
		t.Fatalf("WaitCaughtUp under the watcher's own stream = %+v, %v; want caught up", progress, err)
	}
	streams.set("restored-group")
	if progress, err := w.WaitCaughtUp(testwait.Context(t), 0); err != nil || progress.CaughtUp {
		t.Fatalf("WaitCaughtUp under another Raft group = %+v, %v; want no catch-up proof", progress, err)
	}
}

// A failed whole-read setup leaves what the stream is known to hold. A rewatch after an outage
// of 95 s, past what a resume age of 100 s leaves room for, reads in full and invalidates the
// proof, and its consumer create fails; the stream is then cut back to 40 and the reconnect's
// Rewatch reads it. The copy is still known complete through 80 in its revision space, so that
// Rewatch's own read of the stream finds the rollback: one whole read of a new revision space
// repairs the copy, with K's restored value, a later write applied and every pre-rollback handle's
// result Dropped (requireRolledBack).
func TestProbeAFailedFullReadSetupKeepsRollbackDetection(t *testing.T) {
	r := newRollbackRigWith(t, rollbackSetup{options: []kvwatch.Option{kvwatch.WithResumeAge(100 * time.Second)}})
	eventually(t, "the first read's completion", r.w.Following)
	r.now.advance(95 * time.Second)
	refused := errors.New("the whole read's consumer create failed")
	if err := kvwatch.WatchOn(r.w, scripted(r.kv, fails(refused)).handle()); !errors.Is(err, refused) {
		t.Fatalf("the whole-read setup after the outage = %v, want the planted create failure", err)
	}
	if _, _, resumable := kvwatch.Through(r.w); resumable {
		t.Fatal("the continuity check that refused the outage left the resume proof set")
	}
	r.rollBack(t)
	r.w.Disconnected()
	r.observing()
	if err := r.w.Rewatch(testwait.Context(t), r.watched); err != nil {
		t.Fatalf("the reconnect's Rewatch after the failed setup: %v", err)
	}
	r.requireReplacement(t, "the reconnect's Rewatch after the failed setup")
	eventually(t, "the repair read to complete", r.w.Following)
	r.requireRolledBack(t)
}

// A Check's answer held across a recreate and the Rewatch that follows the new stream flags
// nothing: it names the old stream, which the replacement no longer reads, and is compared only
// with the generation whose point it took, so the replacement keeps following with no error.
func TestAStaleNativeCheckCannotRejectAReplacement(t *testing.T) {
	answers := &heldAnswers{}
	r := newRollbackRigWith(t, rollbackSetup{wrap: answers.wrap})
	eventually(t, "the first read's completion", r.w.Following)
	answered, let := answers.hold(t)
	checked := make(chan error, 1)
	go func() { checked <- r.w.Check() }()
	wait(t, answered, "the Check's read of the old stream to be answered")
	recreate(t, r.admin, "fresh")
	if err := r.w.Rewatch(testwait.Context(t), r.watched); err != nil {
		t.Fatalf("the Rewatch after the recreate: %v", err)
	}
	eventually(t, "the replacement to follow the new stream", r.w.Following)
	let()
	if err := testwait.Receive(t, "the held Check to return", checked); err != nil {
		t.Fatalf("the held Check: %v", err)
	}
	if err := r.w.Err(); err != nil || !r.w.Following() {
		t.Fatalf("after the held Check of the old stream: Err %v, Following %v; want no error and the replacement following", err, r.w.Following())
	}
}

// A barrier whose answer is held across a disconnect, or a Stop, proves no catch-up: the point it
// took before its read no longer holds, though the copy had applied the answer's last sequence.
func TestACapturedBarrierRejectsDisconnectAndStop(t *testing.T) {
	for _, action := range []string{"a disconnect", "a stop"} {
		t.Run(action, func(t *testing.T) {
			answers := &heldAnswers{}
			r := newRollbackRigWith(t, rollbackSetup{wrap: answers.wrap})
			eventually(t, "the first read's completion", r.w.Following)
			answered, let := answers.hold(t)
			type result struct {
				progress kvwatch.Progress
				err      error
			}
			barrier := make(chan result, 1)
			go func() {
				progress, err := r.w.WaitCaughtUp(testwait.Context(t), math.MaxInt64)
				barrier <- result{progress, err}
			}()
			wait(t, answered, "the barrier's read of the stream to be answered")
			if action == "a disconnect" {
				r.w.Disconnected()
			} else {
				r.w.Stop()
			}
			let()
			got := testwait.Receive(t, "the barrier to return", barrier)
			if got.err != nil || got.progress.CaughtUp {
				t.Fatalf("the barrier held across %s = %+v, %v; want no catch-up proof and no error", action, got.progress, got.err)
			}
		})
	}
}

// A resume whose window passes while its setup's read of the stream is in flight creates no resumed
// consumer. The read is sent 70 s after the copy was last shown complete, inside a resume age of
// 100 s, and its answer is held while the wall clock moves 40 s on: decided on at 110 s, past the
// fixed deadline, the setup reads in full, and its one create is by last per subject.
func TestAnExpiredSetupCreatesNoResumedConsumer(t *testing.T) {
	r := newRollbackRigWith(t, rollbackSetup{options: []kvwatch.Option{kvwatch.WithResumeAge(100 * time.Second)}})
	eventually(t, "the first read's completion", r.w.Following)
	r.now.advance(70 * time.Second)
	r.w.Disconnected()
	answers := &heldAnswers{JetStream: r.kv.Streams()}
	answered, let := answers.hold(t)
	creates := testnats.FollowConsumerCreates(t, r.admin, "KV_"+testBucketName)
	moved := make(chan error, 1)
	go func() { moved <- kvwatch.WatchOn(r.w, answers.handle(r.kv)) }()
	wait(t, answered, "the setup's read of the stream to be answered")
	r.now.advance(40 * time.Second)
	let()
	if err := testwait.Receive(t, "the setup to finish", moved); err != nil {
		t.Fatalf("the setup decided past its deadline: %v", err)
	}
	if observed := creates.Take(t); len(observed) == 0 || observed[0].DeliverPolicy != "last_per_subject" {
		t.Fatalf("the setup decided past its deadline created %+v, want its first consumer a whole read by last per subject", observed)
	}
	if reads := r.cache.reads(); len(reads) == 0 || reads[len(reads)-1].Resumed {
		t.Fatalf("the setup decided past its deadline began the reads %+v, want the last a whole read", reads)
	}
}

// A resume deadline that passes while the resumed consumer's create is in flight cancels that
// create. The create is sent 70 s after the copy was last shown complete, inside a resume age of
// 100 s, and held while the wall clock moves 40 s on and every wait the watcher armed since fires:
// the create's context ends, the proof no longer holds, and the watch reads in full instead.
func TestAResumeDeadlineCancelsAnInFlightConsumerCreate(t *testing.T) {
	entered := make(chan context.Context, 1)
	release := make(chan struct{})
	held := func(ctx context.Context, kv jetstream.KeyValue, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
		entered <- ctx
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-release:
			return kv.WatchAll(ctx, opts...)
		}
	}
	r := newRollbackRigWith(t, rollbackSetup{options: []kvwatch.Option{kvwatch.WithResumeAge(100 * time.Second)}})
	eventually(t, "the first read's completion", r.w.Following)
	r.now.advance(70 * time.Second)
	r.w.Disconnected()
	mark, before := r.timers.count(), len(r.cache.reads())
	end := newHeldEnd(t)
	moved := make(chan error, 1)
	go func() { moved <- kvwatch.WatchOn(r.w, scripted(r.kv, held, end.step()).handle()) }()
	t.Cleanup(func() {
		close(release)
		_ = testwait.Receive(t, "the watch to return", moved)
	})
	created := testwait.Receive(t, "the resumed consumer's create to be sent", entered)
	r.now.advance(40 * time.Second)
	for _, armed := range r.timers.since(mark) {
		armed.fire()
	}
	select {
	case <-created.Done():
	default:
		t.Fatal("the resumed consumer's create in flight still has a live context past its fixed resume deadline")
	}
	eventually(t, "the watch to read in full instead", func() bool {
		reads := r.cache.reads()
		return len(reads) > before && !reads[len(reads)-1].Resumed
	})
	wait(t, end.reached, "the fallback full read to reach its end")
	if _, _, resumable := kvwatch.Through(r.w); resumable {
		t.Fatal("after the resume deadline passed during the resumed create the resume proof is still set")
	}
}

// A failed age fallback is not rollback evidence. Its successful later whole read uses the same
// revision space, although the failure left resume forbidden.
func TestAFailedAgeFallbackKeepsItsEpochWithoutARollback(t *testing.T) {
	r := newResumeRig(t, []string{"a", "b"}, nil)
	epoch := r.w.Epoch()
	r.outage(resumeAge)
	refused := errors.New("the age fallback's full consumer create failed")
	if err := kvwatch.WatchOn(r.w, scripted(r.handle, fails(refused)).handle()); !errors.Is(err, refused) {
		t.Fatalf("the failed full setup = %v, want the planted refusal", err)
	}
	if _, _, resumable := kvwatch.Through(r.w); resumable {
		t.Fatal("the failed age fallback restored resume eligibility")
	}
	r.rewatch(t)
	if read := r.lastRead(t); read.Resumed || read.Recreated || read.Epoch != epoch || r.w.Epoch() != epoch {
		t.Fatalf("the later whole read is %+v at epoch %d, want a whole read in unchanged epoch %d", read, r.w.Epoch(), epoch)
	}
	r.holds(t, "a", "a")
	r.holds(t, "b", "b")
}

// setupMetadataHold holds one metadata request, the one after the first skip it answers, honoring
// its real context, so an expired setup can obtain fresh metadata for its whole-read fallback
// through the same handle.
type setupMetadataHold struct {
	jetstream.JetStream
	skip    int
	mu      sync.Mutex
	sent    int
	entered chan context.Context
	release <-chan struct{}
}

func (h *setupMetadataHold) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	h.mu.Lock()
	held := h.sent == h.skip
	h.sent++
	h.mu.Unlock()
	if held {
		h.entered <- ctx
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-h.release:
		}
	}
	return h.JetStream.Stream(ctx, name)
}

func TestAResumeDeadlineCancelsInFlightMetadataSetup(t *testing.T) {
	r := newRollbackRigWith(t, rollbackSetup{options: []kvwatch.Option{kvwatch.WithResumeAge(100 * time.Second)}})
	eventually(t, "the initial full read", r.w.Following)
	r.now.advance(70 * time.Second)
	r.w.Disconnected()
	end := newHeldEnd(t)
	handle := scripted(r.kv, end.step()).handle()
	release := make(chan struct{})
	metadata := &setupMetadataHold{JetStream: handle.Streams(), entered: make(chan context.Context, 1), release: release}
	wrapped := bus.NewKeyValue(handle.Legacy(), handle.WatchHandle(), metadata)
	mark := r.timers.count()
	moved := make(chan error, 1)
	go func() { moved <- kvwatch.WatchOn(r.w, wrapped) }()
	t.Cleanup(func() {
		close(release)
		if err := testwait.Receive(t, "the setup to return", moved); err != nil {
			t.Errorf("the whole-read fallback: %v", err)
		}
	})
	ctx := testwait.Receive(t, "the held metadata request", metadata.entered)
	r.now.advance(40 * time.Second)
	for _, timer := range r.timers.since(mark) {
		timer.fire()
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("metadata setup retained a live request context past its fixed resume deadline")
	}
	wait(t, end.reached, "the post-invalidation whole read to reach its end")
	if _, _, resumable := kvwatch.Through(r.w); resumable {
		t.Fatal("the expired metadata attempt retained resume eligibility")
	}
	end.let()
	eventually(t, "the fresh whole read to restore proof", r.w.Following)
	if reads := r.cache.reads(); len(reads) != 2 || reads[1].Resumed || reads[1].Recreated {
		t.Fatalf("the setup's reads are %+v, want the initial and one same-epoch whole-read fallback", reads)
	}
}

// A Rewatch's setup can take the rollback transition itself and then meet the resume deadline it
// armed: its first read of the stream finds the stream back at a lower sequence, which invalidates
// the proof its deadline was armed for, and its second read is held past that deadline. No resume
// is left for the deadline to bound, so the second read keeps none: once it answers, the watch
// creates the one whole read that repairs the copy in a new revision space, where a missed deadline
// judged against the point the watch began at would return with no consumer, no re-read armed and
// the copy frozen.
func TestASetupsOwnRollbackLeavesNoResumeDeadlineToFreezeTheCopy(t *testing.T) {
	r := newRollbackRigWith(t, rollbackSetup{options: []kvwatch.Option{kvwatch.WithResumeAge(100 * time.Second)}, startEmpty: true})
	r.rollBack(t)
	r.now.advance(70 * time.Second)
	r.w.Disconnected()
	r.observing()
	end := newHeldEnd(t)
	handle := scripted(r.kv, end.step()).handle()
	release := make(chan struct{})
	var releaseOnce sync.Once
	let := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(let)
	metadata := &setupMetadataHold{JetStream: handle.Streams(), skip: 1, entered: make(chan context.Context, 1), release: release}
	wrapped := bus.NewKeyValue(handle.Legacy(), handle.WatchHandle(), metadata)
	mark := r.timers.count()
	moved := make(chan error, 1)
	go func() { moved <- kvwatch.WatchOn(r.w, wrapped) }()
	testwait.Receive(t, "the setup's second read of the stream, after its first found the stream back", metadata.entered)
	r.now.advance(40 * time.Second)
	for _, timer := range r.timers.since(mark) {
		timer.fire()
	}
	let()
	if err := testwait.Receive(t, "the setup to return", moved); err != nil {
		t.Fatalf("the setup after its own rollback transition: %v", err)
	}
	r.requireReplacement(t, "the setup after its own rollback transition")
	wait(t, end.reached, "the repair to deliver every record")
	end.let()
	eventually(t, "the repair to complete", r.w.Following)
	r.requireRolledBack(t)
}

// A Rewatch of a copy that still follows its bucket, as the listener's self-health rebuild makes,
// resumes after the revision the copy was complete through when its continuity check passed, while
// the replaced generation goes on applying records until the install: here a new key's put and its
// delete land while the resumed consumer's create is held. At the install the copy is complete
// through the revision the replay starts after, so the cleanup at the setup's end forgets no fence
// the replay still meets: the replay's put of the deleted key, below the fence of its delete, is
// fenced out, the key stays out of the copy, and no store of it follows the old generation's own.
func TestAResumedInstallKeepsOutAKeyTheOldGenerationDeletedDuringItsSetup(t *testing.T) {
	const key = "fresh"
	r := newRollbackRigWith(t, rollbackSetup{options: []kvwatch.Option{kvwatch.WithResumeAge(time.Hour)}, startEmpty: true})
	from, _, resumable := kvwatch.Through(r.w)
	if from != cachedRevision || !resumable {
		t.Fatalf("before the move the copy is complete through %d (proof %v), want %d with its proof", from, resumable, cachedRevision)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	let := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(let)
	heldCreate := func(ctx context.Context, kv jetstream.KeyValue, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return kv.WatchAll(ctx, opts...)
	}
	moved := make(chan error, 1)
	go func() { moved <- kvwatch.WatchOn(r.w, scripted(r.kv, heldCreate).handle()) }()
	wait(t, entered, "the resumed consumer's create to be sent")
	put, err := r.kv.Put(key, []byte(key))
	if err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
	if err := r.kv.Delete(key); err != nil {
		t.Fatalf("delete %s: %v", key, err)
	}
	deleted := put + 1
	eventually(t, "the replaced generation to apply the delete", func() bool {
		through, _, _ := kvwatch.Through(r.w)
		return through == deleted
	})
	if stored := r.cache.storedCount(key); stored != 1 {
		t.Fatalf("the replaced generation stored %s %d times, want once", key, stored)
	}
	applied := r.cache.appliedCount()
	let()
	if err := testwait.Receive(t, "the move to install", moved); err != nil {
		t.Fatalf("the move: %v", err)
	}
	if reads := r.cache.reads(); !reads[len(reads)-1].Resumed || reads[len(reads)-1].FromRevision != from+1 {
		t.Fatalf("the move began %+v, want a read resumed from revision %d", reads[len(reads)-1], from+1)
	}
	eventually(t, "the replay to deliver the delete again", func() bool {
		for _, entry := range r.cache.appliedSince(applied) {
			if entry.Key == key && entry.Revision == deleted {
				return true
			}
		}
		return false
	})
	if value, held := r.cache.value(key); held || r.cache.storedCount(key) != 1 {
		t.Fatalf("after the replay the copy holds %s = %q (%v), stored %d times; want it out, stored only by the replaced generation",
			key, value, held, r.cache.storedCount(key))
	}
}

// A Rewatch of a copy that still follows its bucket compares the answer of its stream read with
// what the copy was complete through when the read was sent, not when the answer is decided on: the
// replaced generation applies a record stored after the server took the answer's last sequence,
// before the setup decides, and that record is no rollback. The read resumes after the record, with
// no whole read and no line naming a stream that went back.
func TestAContinuityCheckComparesItsStreamReadWithTheCopyAtTheSend(t *testing.T) {
	r := newResumeRig(t, nil, nil)
	r.put(t, "a", "a")
	r.holds(t, "a", "a")
	answers := &heldAnswers{JetStream: r.handle.Streams()}
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	answered, let := answers.hold(t)
	moved := make(chan error, 1)
	go func() { moved <- kvwatch.WatchOn(r.w, answers.handle(r.handle)) }()
	wait(t, answered, "the setup's read of the stream to be answered")
	revision := r.put(t, "newer", "newer")
	eventually(t, "the replaced generation to apply the newer record", func() bool {
		through, _, _ := kvwatch.Through(r.w)
		return through == revision
	})
	let()
	if err := testwait.Receive(t, "the setup to finish", moved); err != nil {
		t.Fatalf("the move: %v", err)
	}
	if read := r.lastRead(t); !read.Resumed || read.FromRevision != revision+1 || read.LastSeq != revision-1 {
		t.Fatalf("the move began %+v, want a read resumed from revision %d on an answer whose last sequence is %d", read, revision+1, revision-1)
	}
	if got := creates.Take(t); len(got) != 1 || got[0].DeliverPolicy != "by_start_sequence" || got[0].OptStartSeq != revision+1 {
		t.Fatalf("the move created %+v, want one consumer by start sequence at %d", got, revision+1)
	}
	if refusals, wentBack := r.refusals(), causing(r.logs(), kvwatch.WentBackCause); len(refusals) != 0 || len(wentBack) != 0 {
		t.Fatalf("the move logged the continuity refusals %v and the stream-went-back lines %v, want none", refusals, wentBack)
	}
	eventually(t, "the resumed read to complete", r.w.Following)
	r.holds(t, "newer", "newer")
}

// lagging is a watch whose consumer stands for one on a copy of the stream behind its leader, as
// nats-server may place a watch's consumer (createGroupForConsumer): until the test lets the copy
// catch up (catchUp), its watcher hands on the records at or below stored, the last revision that
// copy has stored, and holds every later one; at its scan's end it hands on first each record the
// test says that copy still holds of a key whose later record it has not stored (holdsOlder), then
// the scan's nil. Once caught up it hands on what it held, in order, and every record after.
// Its wrapper removes certificate eligibility; it never supplies trusted placement evidence.
type lagging struct {
	stored uint64
	caught chan struct{}
	once   sync.Once
	mu     sync.Mutex
	older  []jetstream.KeyValueEntry
}

func newLagging(t *testing.T, stored uint64) *lagging {
	l := &lagging{stored: stored, caught: make(chan struct{})}
	t.Cleanup(l.catchUp)
	return l
}

// catchUp lets the copy behind catch up.
func (l *lagging) catchUp() { l.once.Do(func() { close(l.caught) }) }

// holdsOlder says the copy behind still holds entry, an older record of a key whose later record
// it has not stored.
func (l *lagging) holdsOlder(entry jetstream.KeyValueEntry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.older = append(l.older, entry)
}

func (l *lagging) step() watchStep {
	return func(ctx context.Context, kv jetstream.KeyValue, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
		bus.DisqualifySnapshot(ctx)
		watcher, err := kv.WatchAll(ctx, opts...)
		if err != nil {
			return nil, err
		}
		updates := make(chan jetstream.KeyValueEntry)
		go func() {
			defer close(updates)
			var held []jetstream.KeyValueEntry
			caught, scanning := l.caught, true
			delivered := watcher.Updates()
			for {
				select {
				case entry, open := <-delivered:
					switch {
					case !open:
						return
					case entry == nil && scanning:
						scanning = false
						l.mu.Lock()
						older := slices.Clone(l.older)
						l.mu.Unlock()
						for _, kept := range older {
							updates <- kept
						}
						updates <- nil
					case entry != nil && caught != nil && entry.Revision() > l.stored:
						held = append(held, entry)
					default:
						updates <- entry
					}
				case <-caught:
					caught = nil
					for _, entry := range held {
						updates <- entry
					}
					held = nil
				}
			}
		}()
		return &forwardedWatcher{KeyWatcher: watcher, updates: updates}, nil
	}
}

// A whole read's consumer runs on the copy of the stream nats-server places it on, which can be
// behind the stream's leader that answered the read's stream read, so its scan can end before
// records at or below that read's LastSeq. Here the copy follows four records from an empty start,
// and a whole read it asks for (ReadAgain) runs on a copy of the stream that has stored the first
// two (lagging): uncertified, it leaves the copy complete through its prefix, the second, alone,
// moves neither the proof nor its time, and keeps its stream read as an open answer; its sweep takes
// out the two records it did not deliver. After a disconnect the rewatch resumes from the revision
// after the prefix, and the copy gets those two back.
func TestAWholeReadWhoseDeliveryStopsBelowItsLastSequenceResumesAfterItsPrefix(t *testing.T) {
	const prefix = 2
	behind := newLagging(t, prefix)
	r := newResumeRig(t, nil, nil, nil, behind.step())
	for _, key := range []string{"a", "b", "c", "d"} {
		r.put(t, key, key)
	}
	last := r.lastSeq(t)
	eventually(t, "the copy to follow the bucket's records", func() bool {
		through, _, _ := kvwatch.Through(r.w)
		return through == last
	})
	shown := kvwatch.ShownAt(r.w)
	completions := len(r.cache.completions())
	if !r.w.ReadAgain(r.w.ReadPoint(), "a read the test asks for") {
		t.Fatal("ReadAgain refused the watcher's own current point")
	}
	r.timers.last(t, rereadNow).fire()
	eventually(t, "the whole read to complete", func() bool { return len(r.cache.completions()) > completions && r.w.Following() })
	read := r.lastRead(t)
	through, _, resumable := kvwatch.Through(r.w)
	if read.Resumed || read.LastSeq != last || through != prefix || !resumable || !kvwatch.ShownAt(r.w).Equal(shown) || kvwatch.Candidates(r.w) != 1 {
		t.Fatalf("after the whole read %+v: through %d (proof %v), shown at %v, %d open answers; want through its prefix %d, the proof and its time %v kept, and its stream read open",
			read, through, resumable, kvwatch.ShownAt(r.w), kvwatch.Candidates(r.w), prefix, shown)
	}
	r.holds(t, "c", "")
	r.outage(time.Second)
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	r.rewatch(t)
	r.requireResumed(t, "the rewatch after the whole read that stopped below its last sequence", creates, prefix+1, 2)
	r.holds(t, "c", "c")
	r.holds(t, "d", "d")
}

// A resumed read whose delivery stops below its stream read's LastSeq leaves the copy complete
// through its prefix alone: its consumer's copy of the stream has stored the first of the three
// records written during the outage (lagging). Uncertified, it keeps the proof time it resumed on
// and its stream read as an open answer. After a second disconnect the rewatch resumes from the
// revision after that prefix.
func TestAResumedReadWhoseDeliveryStopsBelowItsLastSequenceResumesAfterItsPrefix(t *testing.T) {
	r := newResumeRig(t, nil, nil)
	r.put(t, "a", "a")
	from := r.put(t, "b", "b")
	eventually(t, "the copy to follow the bucket's records", func() bool {
		through, _, _ := kvwatch.Through(r.w)
		return through == from
	})
	shown := kvwatch.ShownAt(r.w)
	r.outage(time.Second)
	prefix := r.put(t, "c", "c")
	r.put(t, "d", "d")
	last := r.put(t, "e", "e")
	behind := newLagging(t, prefix)
	r.move(t, behind.step())
	eventually(t, "the resumed read to complete", r.w.Following)
	read := r.lastRead(t)
	through, _, resumable := kvwatch.Through(r.w)
	if !read.Resumed || read.FromRevision != from+1 || read.LastSeq != last || through != prefix || !resumable || !kvwatch.ShownAt(r.w).Equal(shown) || kvwatch.Candidates(r.w) != 1 {
		t.Fatalf("after the resumed read %+v: through %d (proof %v), shown at %v, %d open answers; want a read from %d complete through its prefix %d, the proof and its time %v kept, and its stream read open",
			read, through, resumable, kvwatch.ShownAt(r.w), kvwatch.Candidates(r.w), from+1, prefix, shown)
	}
	r.outage(time.Second)
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	r.rewatch(t)
	r.requireResumed(t, "the rewatch after the resumed read that stopped below its last sequence", creates, prefix+1, 2)
	r.holds(t, "d", "d")
	r.holds(t, "e", "e")
}

// An uncertified whole read shows the copy complete at no moment of its own, so an old marker it
// left undelivered stays inside the outage the next continuity check measures. The copy follows
// three keys from an empty start, and c is deleted at once. A minute later a whole read runs on a
// copy of the stream that has stored c's put and not its delete (lagging): it hands the copy c again
// and leaves it complete through c's put alone, with the proof time still the empty start's. 45 s
// later the marker is past the purge age and a collector purges it; after a disconnect the rewatch,
// 106 s past the proof time, reads in full and takes c out, where a proof time at the read's own
// send would have let it resume past the purged marker and keep c.
func TestAnOldMarkerAnUncertifiedReadLeftUndeliveredStaysInsideTheOutage(t *testing.T) {
	const stored = 3
	behind := newLagging(t, stored)
	r := newResumeRig(t, nil, nil, nil, behind.step())
	r.put(t, "a", "a")
	r.put(t, "b", "b")
	if revision := r.put(t, "c", "c"); revision != stored {
		t.Fatalf("c's put is at %d, want %d", revision, stored)
	}
	older, err := r.kv.WatchHandle().Get(testwait.Context(t), "c")
	if err != nil {
		t.Fatalf("read c's put: %v", err)
	}
	marker := r.del(t, "c")
	eventually(t, "the copy to follow the delete", func() bool {
		through, _, _ := kvwatch.Through(r.w)
		return through == marker
	})
	r.holds(t, "c", "")
	shown := kvwatch.ShownAt(r.w)
	behind.holdsOlder(older)
	r.now.advance(time.Minute)
	r.mono.advance(time.Minute)
	completions := len(r.cache.completions())
	if !r.w.ReadAgain(r.w.ReadPoint(), "a read the test asks for") {
		t.Fatal("ReadAgain refused the watcher's own current point")
	}
	r.timers.last(t, rereadNow).fire()
	eventually(t, "the whole read to complete", func() bool { return len(r.cache.completions()) > completions && r.w.Following() })
	r.holds(t, "c", "c")
	if through, _, _ := kvwatch.Through(r.w); through != stored || !kvwatch.ShownAt(r.w).Equal(shown) {
		t.Fatalf("after the whole read the copy is complete through %d, shown at %v; want through c's put %d, still shown at %v", through, kvwatch.ShownAt(r.w), stored, shown)
	}
	r.now.advance(45 * time.Second)
	r.mono.advance(45 * time.Second)
	r.purge(t, &natsgo.StreamPurgeRequest{Subject: "$KV." + testBucketName + ".c"})
	r.outage(time.Second)
	creates := testnats.FollowConsumerCreates(t, r.admin, testStream)
	r.rewatch(t)
	r.requireWholeRead(t, "the rewatch past the purge age since the proof time", creates, kvwatch.OutageCause)
	r.holds(t, "c", "")
}
