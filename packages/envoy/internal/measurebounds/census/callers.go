package main

import (
	"fmt"
	"go/ast"
	"go/types"
	"io"
	"path"
	"strings"
)

const busPackage = "github.com/sjawhar/envoy/internal/bus"

type helper struct {
	pkg    string
	recv   string
	name   string
	label  string
	place  bool
	stands string
}

var requestHelpers = []helper{
	{pkg: busPackage, recv: "Client", name: "requestConfirmed", label: "requestConfirmed"},
	{pkg: busPackage, recv: "Client", name: "requestConfirmedOn", label: "requestConfirmedOn"},
	{pkg: busPackage, recv: "Client", name: "requestConfirmedMsg", label: "requestConfirmedMsg"},
	{pkg: busPackage, recv: "Client", name: "requestGated", label: "requestGated"},
	{pkg: busPackage, recv: "Client", name: "request", label: "Client.request"},
	{pkg: busPackage, recv: "Client", name: "RequestCore", label: "RequestCore"},
	{pkg: busPackage, name: "BoundedOn", label: "BoundedOn"},
	{pkg: busPackage, name: "BoundedOnConnection", label: "BoundedOnConnection"},
	{pkg: busPackage, name: "RequestOnConnection", label: "RequestOnConnection"},
	{pkg: busPackage, name: "RequestOnConnectionWithoutWait", label: "RequestOnConnectionWithoutWait"},
	{pkg: busPackage, name: "requestOnConnectionOnce", label: "requestOnConnectionOnce"},
	{pkg: busPackage, name: "RequestConfirmedOnConn", label: "RequestConfirmedOnConn"},
	{pkg: busPackage, name: "RequestConfirmedMsgOnConn", label: "RequestConfirmedMsgOnConn"},
	{pkg: busPackage, recv: "Rooms", name: "Request", label: "Rooms.Request"},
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
	{pkg: busPackage, recv: "KeyWatcher", name: "Stop", label: "KeyWatcher.Stop", place: true, stands: keyOf(natsModule+"/jetstream", "KeyWatcher", "Stop")},
	{pkg: busPackage, recv: "Client", name: "StartRequestStoredTo", label: "Client.StartRequestStoredTo", place: true},
	{pkg: busPackage, recv: "Client", name: "StartRequestStoredWithin", label: "Client.StartRequestStoredWithin", place: true},
	{pkg: busPackage, recv: "PendingForward", name: "Wait", label: "PendingForward.Wait", place: true},
	{pkg: busPackage, name: "wrapKeyValue", label: "wrapKeyValue", place: true},
}

const (
	legacyContext = "JetStreamContext"
	wrappersLabel = "bus.namedRequests"
)

var wrapperTypes = []struct{ pkg, recv string }{
	{busPackage, "namedRequests"},
	{busPackage, "refusalReads"},
}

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

type legacyCall struct {
	site
	function, method, callee string
}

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

func (c *census) legacyRequest(fn *types.Func, requests map[string]string) (string, bool) {
	fn = fn.Origin()
	if fn.Pkg() == nil || fn.Pkg().Path() != natsModule {
		return "", false
	}
	recv, _ := receiverOf(fn)
	label, isRequest := requests[funcKey(fn)]
	return label, isRequest && c.legacy[recv]
}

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

func (h *helper) qualified() string {
	if h.recv != "" {
		return h.recv + "." + h.name
	}
	return h.name
}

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
