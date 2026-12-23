package main

import (
	"fmt"
	"go/ast"
	"go/types"
	"io"
	"path"
	"strings"
)

// busPackage is the package of the request helpers.
const busPackage = "github.com/sjawhar/envoy/internal/bus"

// helper is one request helper whose calls -callers prints.
type helper struct {
	// pkg is the import path of the helper's package.
	pkg string
	// recv is the base type of the helper's receiver for a method, and "" for a function.
	recv string
	// name is the helper's name.
	name string
	// label is the helper as a CALL line prints it.
	label string
	// place is whether the helper is one of the places the routed requests go through, whose
	// calls in a function of leftAlone are printed LEFT.
	place bool
	// stands is the interface method, as funcKey keys it, whose calls are calls of the helper: a
	// caller that keeps the helper's receiver as that interface calls the helper through it.
	stands string
}

// requestHelpers are the helpers that bind a request to its connection: each call of one of them
// outside them is a caller whose recovery callers.json gives. The helpers that the routed sites go
// through join the list as they are written, one line each.
var requestHelpers = []helper{
	{pkg: busPackage, recv: "Client", name: "requestConfirmed", label: "requestConfirmed"},
	{pkg: busPackage, recv: "Client", name: "requestConfirmedOn", label: "requestConfirmedOn"},
	// requestConfirmed sends through these, so a call inside them is the helper's own.
	{pkg: busPackage, recv: "Client", name: "requestConfirmedMsg", label: "requestConfirmedMsg"},
	{pkg: busPackage, recv: "Client", name: "requestGated", label: "requestGated"},
	{pkg: busPackage, recv: "Client", name: "request", label: "Client.request"},
	{pkg: busPackage, recv: "Client", name: "RequestCore", label: "RequestCore"},
	{pkg: busPackage, name: "BoundedOn", label: "BoundedOn"},
	{pkg: busPackage, name: "BoundedOnConnection", label: "BoundedOnConnection"},
	{pkg: busPackage, name: "RequestOnConnection", label: "RequestOnConnection"},
	{pkg: busPackage, name: "RequestOnConnectionWithoutWait", label: "RequestOnConnectionWithoutWait"},
	{pkg: busPackage, name: "requestOnConnectionOnce", label: "requestOnConnectionOnce"},
	// The helpers I1's routed sites go through: the form for a connection no bus client owns,
	// which the records copy (internal/bus/kvrecords) and the key list of a KeyValue no client
	// owns ask through, and the room request, whose wait the routing ends at a replacement or a
	// close of its running client's connection.
	{pkg: busPackage, name: "RequestConfirmedOnConn", label: "RequestConfirmedOnConn"},
	{pkg: busPackage, name: "RequestConfirmedMsgOnConn", label: "RequestConfirmedMsgOnConn"},
	{pkg: busPackage, recv: "Rooms", name: "Request", label: "Rooms.Request"},
	// The concrete places of Decision 14, matched by their callee as the helpers above are: the
	// bus.KeyValue methods, through their owner client.
	{pkg: busPackage, recv: "KeyValue", name: "Get", label: "KeyValue.Get", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "GetRevision", label: "KeyValue.GetRevision", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "Put", label: "KeyValue.Put", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "PutString", label: "KeyValue.PutString", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "Create", label: "KeyValue.Create", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "Update", label: "KeyValue.Update", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "Delete", label: "KeyValue.Delete", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "Purge", label: "KeyValue.Purge", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "Status", label: "KeyValue.Status", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "ReadStreamState", label: "KeyValue.ReadStreamState", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "GetWithin", label: "KeyValue.GetWithin", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "CreateWithin", label: "KeyValue.CreateWithin", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "UpdateWithin", label: "KeyValue.UpdateWithin", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "PutWithin", label: "KeyValue.PutWithin", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "DeleteWithin", label: "KeyValue.DeleteWithin", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "tooLarge", label: "KeyValue.tooLarge", place: true},
	// The Stop of the bus's own watcher type, which KeyValue.WatchKeys, WatchFilteredKeys and
	// watchRefused return in place of jetstream.KeyWatcher, and which their callers keep as that.
	{pkg: busPackage, recv: "KeyWatcher", name: "Stop", label: "KeyWatcher.Stop", place: true, stands: keyOf(natsModule+"/jetstream", "KeyWatcher", "Stop")},
	// The role lane's forward: its publish and its reply wait.
	{pkg: busPackage, recv: "Client", name: "StartRequestStoredTo", label: "Client.StartRequestStoredTo", place: true},
	{pkg: busPackage, recv: "Client", name: "StartRequestStoredWithin", label: "Client.StartRequestStoredWithin", place: true},
	{pkg: busPackage, recv: "PendingForward", name: "Wait", label: "PendingForward.Wait", place: true},
	// The KeyValue's open of its bucket.
	{pkg: busPackage, name: "wrapKeyValue", label: "wrapKeyValue", place: true},
}

// The wrappers, the place of Decision 14 that the bus's legacy JetStream contexts are: every
// such context the bus builds is a namedRequests (JetStreamOn), or a refusalReads over one, and
// sends each JetStream API request of the methods they declare through the connection's watch.
// Their callers call no method of theirs by name: they call a method of nats.go's
// JetStreamContext, or of an interface it embeds (legacyContext), on a context the bus built. So
// -callers prints each REQ line of such a method, in a package the census keeps, as a call of the
// wrappers, wrappersLabel, when a wrapper declares the method; a method neither declares is the
// one the embedded nats.go context promotes, which sends with no watch. The calls in the wrappers'
// own methods are the wrappers' own.
const (
	legacyContext = "JetStreamContext"
	wrappersLabel = "bus.namedRequests"
)

var wrapperTypes = []struct{ pkg, recv string }{
	{busPackage, "namedRequests"},
	{busPackage, "refusalReads"},
}

// leftAlone are the calls of the places that the route leaves alone: a call of a place in a
// function an entry names is printed LEFT with the entry's reason, and has no row of callers.json.
// An entry's pkg is the package's directory relative to the module root, "dir/..." for it and
// each package under it; its function is the function as CALL lines name it, "Recv.*" for each
// method of Recv and "*" for each function of the package. A call of a helper that is no place is
// never left alone: it is a caller with its row.
var leftAlone = []struct{ pkg, function, reason string }{
	{"internal/bus", "bind", "the durable bind's Subscribe, one of R3's five: it answers at its bound, not at the drop"},
	{"internal/bus", "purgeLegacyRoleMessages", streamEnsure},
	{"internal/bus", "migrateLegacyConsumerFilters", streamEnsure},
	{"internal/bus", "ensureStreamWithConfig", streamEnsure},
	{"internal/bus", "contextRequests.*", "the stream ensure's requests at a reconnect (requestsUnder), R3's own: they end at the run's context and at the hang guard"},
	{"internal/bus", "Client.HandoverSuccessors", ownRead},
	{"internal/bus", "Client.TakeoverRecords", ownRead},
	{"internal/bus", "Client.KeptRoleForLaneSubjects", ownRead},
	{"loadtest/...", "*", "a load test, which builds its JetStream contexts outside JetStreamOn: no listener's or relay's request"},
	{"internal/testnats/cmd/refillrig", "*", "a test rig, which builds its JetStream contexts outside JetStreamOn: no listener's or relay's request"},
	{"internal/intake/...", "*", "the intake receiver's stores, which cmd/intake-receiver alone reaches, on a JetStream context it builds outside JetStreamOn with MaxWait 7 s, each call also within the start's 10 s or a webhook route's bound: no listener's or relay's request"},
	{"testnatsstream", "*", "a test fixture, which provisions the stream for a test and closes its client before it returns: no listener's or relay's request"},
}

const (
	streamEnsure = "the stream ensure at the start and at a reconnect, R3's own: its requests end at its caller's context and at the hang guard, and its JetStream context carries the marker"
	ownRead      = "RequestOnConnection's own read, which RequestOnConnection bounds: its context carries the marker the places leave alone"
)

// leftAloneReason is the reason leftAlone gives a call of a place in function, of the package at
// dir, and whether it names one.
func leftAloneReason(dir, function string) (string, bool) {
	recv, _, isMethod := strings.Cut(function, ".")
	for _, entry := range leftAlone {
		inPackage := entry.pkg == dir
		if base, ok := strings.CutSuffix(entry.pkg, "/..."); ok {
			inPackage = dir == base || strings.HasPrefix(dir, base+"/")
		}
		if inPackage && (entry.function == "*" || entry.function == function || isMethod && entry.function == recv+".*") {
			return entry.reason, true
		}
	}
	return "", false
}

// callers writes the CALL, LEFT and UNWATCHED lines: each call of a request helper in a non-test
// file of any package of the module, and each REQ call of a method of legacyContext in one of a
// package the census keeps. It returns how many UNWATCHED lines it wrote.
func (c *census) callers(stdout, stderr io.Writer) int {
	requests := c.requestSet()
	if _, ok := c.exports[natsModule]; ok && len(c.legacy) == 0 {
		c.unknownf("%s: declares no interface %s, whose methods are the wrappers' calls", natsModule, legacyContext)
	}
	leftOut := c.leftOut()
	var calls []site
	var legacy []legacyCall
	scanned := 0
	found := map[*helper]bool{}
	foundWrappers := map[string]bool{}
	wrapped := map[string]bool{}
	world := c.newWorld(c.fset, nil)
	for _, p := range c.packages {
		checked := c.typeCheck(world.fset, p, p.ImportPath, nonTestFiles(p), world.importer(p.ImportMap, nil))
		if checked == nil {
			continue
		}
		scanned += len(checked.files)
		c.declaredHelpers(p.ImportPath, checked.pkg, found, foundWrappers, wrapped)
		helpers, legacyCalls := c.helperCalls(checked, requests, !leftOut[p.ImportPath])
		calls = append(calls, helpers...)
		legacy = append(legacy, legacyCalls...)
	}
	for i := range requestHelpers {
		if h := &requestHelpers[i]; !found[h] {
			c.unknownf("%s: declares no request helper %s", h.pkg, h.qualified())
		}
	}
	for _, w := range wrapperTypes {
		if !foundWrappers[w.pkg+"."+w.recv] {
			c.unknownf("%s: declares no type %s, one of the wrappers", w.pkg, w.recv)
		}
	}
	if scanned == 0 {
		c.unknownf("scanned no non-test file")
	}
	calls = append(calls, wrapperLines(legacy, wrapped)...)
	writeSites(stdout, calls)
	left, unwatched := 0, 0
	for _, s := range calls {
		switch {
		case strings.HasPrefix(s.text, "LEFT "):
			left++
		case strings.HasPrefix(s.text, "UNWATCHED "):
			unwatched++
		}
	}
	_, _ = fmt.Fprintf(stderr, "census: %d calls of the request helpers and of nats.go's legacy JetStream context, %d of them left alone and %d unwatched, in %d non-test files of %d packages of %s\n", len(calls), left, unwatched, scanned, len(c.packages), c.module)
	return unwatched
}

// helperCalls are the CALL and LEFT lines of checked's calls of the request helpers, each a call
// or a value of one, but for those in a helper's or a wrapper's own body: a call of a place in a
// function leftAlone names is printed LEFT with its reason. When kept, it also gives the REQ calls
// of a method of legacyContext, whose lines wait for the wrappers' declared methods. Each use of a
// function names it by an identifier, so the identifiers are the calls.
func (c *census) helperCalls(checked *checked, requests map[string]string, kept bool) ([]site, []legacyCall) {
	var sites []site
	var legacy []legacyCall
	for _, file := range checked.files {
		for _, decl := range file.Decls {
			function := "init"
			if decl, ok := decl.(*ast.FuncDecl); ok {
				if fn, ok := checked.info.Defs[decl.Name].(*types.Func); ok && (helperOf(fn) != nil || isWrapperMethod(fn)) {
					continue
				}
				function = declName(decl)
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				name, ok := node.(*ast.Ident)
				if !ok {
					return true
				}
				callee, ok := checked.info.Uses[name].(*types.Func)
				if !ok {
					return true
				}
				h := helperOf(callee)
				label, isLegacy := c.legacyRequest(callee, requests)
				if h == nil && (!kept || !isLegacy) {
					return true
				}
				file, line := c.position(checked.fset, name.Pos())
				reason, left := leftAloneReason(path.Dir(file), function)
				if h != nil {
					text := fmt.Sprintf("CALL %s:%d %s %s", file, line, function, h.label)
					if h.place && left {
						text = fmt.Sprintf("LEFT %s:%d %s %s", file, line, function, reason)
					}
					sites = append(sites, site{file: file, line: line, text: text})
					return true
				}
				call := legacyCall{site: site{file: file, line: line}, function: function, method: callee.Name(), callee: label}
				if left {
					call.text = fmt.Sprintf("LEFT %s:%d %s %s", file, line, function, reason)
				}
				legacy = append(legacy, call)
				return true
			})
		}
	}
	return sites, legacy
}

// legacyCall is a REQ call of a method of legacyContext in a package the census keeps. Its text
// is its LEFT line when leftAlone names its function; else it waits for wrapperLines.
type legacyCall struct {
	site
	function, method, callee string
}

// wrapperLines are calls' lines: a call of a method that one of wrapperTypes declares, in wrapped,
// is a call of the wrappers; a call of any other method reaches the method that the wrapper's
// embedded nats.go context promotes, which no watch ends at the drop, and prints UNWATCHED.
func wrapperLines(calls []legacyCall, wrapped map[string]bool) []site {
	sites := make([]site, 0, len(calls))
	for _, call := range calls {
		switch {
		case call.text != "":
		case wrapped[call.method]:
			call.text = fmt.Sprintf("CALL %s:%d %s %s", call.file, call.line, call.function, wrappersLabel)
		default:
			call.text = fmt.Sprintf("UNWATCHED %s:%d %s %s", call.file, call.line, call.function, call.callee)
		}
		sites = append(sites, call.site)
	}
	return sites
}

// legacyRequest is fn's REQ name when fn, a call's callee, is a method of legacyContext, or of an
// interface it embeds, that is in the REQ set.
func (c *census) legacyRequest(fn *types.Func, requests map[string]string) (string, bool) {
	fn = fn.Origin()
	if fn.Pkg() == nil || fn.Pkg().Path() != natsModule {
		return "", false
	}
	recv, _ := receiverOf(fn)
	label, isRequest := requests[funcKey(fn)]
	return label, isRequest && c.legacy[recv]
}

// isWrapperMethod reports whether fn is a method of one of wrapperTypes.
func isWrapperMethod(fn *types.Func) bool {
	fn = fn.Origin()
	if fn.Pkg() == nil {
		return false
	}
	recv, _ := receiverOf(fn)
	for _, w := range wrapperTypes {
		if w.pkg == fn.Pkg().Path() && w.recv == recv {
			return true
		}
	}
	return false
}

// legacyInterfaces are the names of legacyContext, an interface of nats, the package of
// natsModule's root, and of each interface of nats it embeds, at any depth: the interfaces whose
// methods a legacy JetStream context of nats.go answers.
func legacyInterfaces(nats *types.Package) map[string]bool {
	names := map[string]bool{}
	var add func(t types.Type)
	add = func(t types.Type) {
		named, ok := types.Unalias(t).(*types.Named)
		if !ok || named.Obj().Pkg() != nats || names[named.Obj().Name()] {
			return
		}
		iface, ok := named.Underlying().(*types.Interface)
		if !ok {
			return
		}
		names[named.Obj().Name()] = true
		for i := range iface.NumEmbeddeds() {
			add(iface.EmbeddedType(i))
		}
	}
	if typeName, ok := nats.Scope().Lookup(legacyContext).(*types.TypeName); ok {
		add(typeName.Type())
	}
	return names
}

// declaredHelpers marks found each request helper that pkg, the package at path, declares, and
// foundWrappers each of wrapperTypes, by its package and name, and adds to wrapped the name of
// each method a wrapper declares itself, not one its embedded context promotes.
func (c *census) declaredHelpers(path string, pkg *types.Package, found map[*helper]bool, foundWrappers, wrapped map[string]bool) {
	if pkg == nil {
		return
	}
	for i := range requestHelpers {
		h := &requestHelpers[i]
		if h.pkg != path {
			continue
		}
		object := pkg.Scope().Lookup(h.name)
		if h.recv != "" {
			object = nil
			if typeName, ok := pkg.Scope().Lookup(h.recv).(*types.TypeName); ok {
				object, _, _ = types.LookupFieldOrMethod(types.NewPointer(typeName.Type()), false, pkg, h.name)
			}
		}
		if fn, ok := object.(*types.Func); ok && helperOf(fn) == h {
			found[h] = true
		}
	}
	for _, w := range wrapperTypes {
		typeName, ok := pkg.Scope().Lookup(w.recv).(*types.TypeName)
		if !ok || w.pkg != path {
			continue
		}
		foundWrappers[w.pkg+"."+w.recv] = true
		if named, ok := typeName.Type().(*types.Named); ok {
			for i := range named.NumMethods() {
				wrapped[named.Method(i).Name()] = true
			}
		}
	}
}

// helperOf is the request helper fn is, or stands for (helper.stands), or nil.
func helperOf(fn *types.Func) *helper {
	fn = fn.Origin()
	if fn.Pkg() == nil {
		return nil
	}
	recv, _ := receiverOf(fn)
	key := keyOf(fn.Pkg().Path(), recv, fn.Name())
	for i := range requestHelpers {
		if h := &requestHelpers[i]; h.pkg == fn.Pkg().Path() && h.recv == recv && h.name == fn.Name() || h.stands == key {
			return h
		}
	}
	return nil
}

// qualified is h's name with its receiver's type, Recv.Name, or its name for a function.
func (h *helper) qualified() string {
	if h.recv != "" {
		return h.recv + "." + h.name
	}
	return h.name
}

// declName is the name of decl as a CALL line prints it: Recv.Method for a method, the base
// type of its receiver without pointer or type parameters, and the function's name otherwise.
func declName(decl *ast.FuncDecl) string {
	if decl.Recv == nil || len(decl.Recv.List) == 0 {
		return decl.Name.Name
	}
	recv := decl.Recv.List[0].Type
	for {
		switch x := recv.(type) {
		case *ast.StarExpr:
			recv = x.X
			continue
		case *ast.ParenExpr:
			recv = x.X
			continue
		case *ast.IndexExpr:
			recv = x.X
			continue
		case *ast.IndexListExpr:
			recv = x.X
			continue
		}
		break
	}
	if ident, ok := recv.(*ast.Ident); ok {
		return ident.Name + "." + decl.Name.Name
	}
	return decl.Name.Name
}
