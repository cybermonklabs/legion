//go:build !race

package api

import (
	"go/ast"
	"go/types"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/cfg"
)

var transactionExternalExceptions = map[guardSite]string{}

func TestNoCallLeavesPostgresInsideAWriteTransaction(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	checked := s.serverFunctions(t, func(fn *lockFunction) bool { return !s.testPackages[fn.path] })
	s.report(t, s.externalInTransaction(checked, transactionExternalExceptions))
}

func TestTheExternalCallCheckSeesWhatItGuards(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	got := s.externalInTransaction(s.fixtureFunctions(), nil)
	assertGuardFinds(t, got,
		"writeguards.ExternalInTransaction: HTTP client net/http.Get",
		"writeguards.ExternalInTransaction: file store (github.com/sjawhar/envoy/internal/dispatch/files.Store).Put",
		"writeguards.externalReader.Fetch: HTTP client net/http.Get",
		"writeguards.StreamTextInTransaction: model client github.com/grafana/ai-sdk.StreamText inside a write transaction",
		"writeguards.BatchExternalInTransaction: HTTP client (*net/http.Client).Get",
		"writeguards.NATSInTransaction: NATS call (*github.com/nats-io/nats.go.Conn).RequestWithContext",
		"writeguards.NATSInTransaction: NATS call (*github.com/nats-io/nats.go.Conn).Publish",
		"writeguards.unrelatedNATSNames.RequestWait: HTTP client net/http.Get",
		"writeguards.unrelatedNATSNames.PublishAsyncTimeout: HTTP client net/http.Get")
	for _, name := range []string{"RequestWait", "PublishAsyncTimeout"} {
		found := false
		for _, call := range s.calls[s.named["writeguards.SameNamedNATSMethods"]] {
			for _, symbol := range s.symbols(call.Fun) {
				if symbol.Name() != name {
					continue
				}
				found = true
				signature := symbol.Type().(*types.Signature)
				pkg := guardModule + "internal/bus"
				if name == "PublishAsyncTimeout" {
					pkg = "github.com/nats-io/nats.go"
				}
				receiver := types.NewNamed(types.NewTypeName(symbol.Pos(), types.NewPackage(pkg, "other"), "OtherClient", nil), types.NewStruct(nil, nil), nil)
				other := types.NewFunc(symbol.Pos(), receiver.Obj().Pkg(), name, types.NewSignatureType(types.NewVar(symbol.Pos(), receiver.Obj().Pkg(), "", receiver), nil, nil, signature.Params(), signature.Results(), signature.Variadic()))
				if kind := outboundKind(other); kind != "NATS call" {
					t.Errorf("same-named %s on another resolved receiver classified %q, want NATS call", name, kind)
				}
			}
		}
		if !found {
			t.Errorf("same-name fixture did not resolve %s", name)
		}
	}
	for _, d := range got {
		switch d.fn.site {
		case "writeguards.AfterTransaction":
			t.Errorf("a call after Commit was refused: %s", d.why)
		case "writeguards.LocalNATSConfiguration":
			t.Errorf("local NATS configuration was treated as transport work: %s", d.why)
		}
	}
}

func outboundKind(f *types.Func) string {
	pkg, receiver, name := guardPackage(f), guardReceiver(f), f.Name()
	switch {
	case pkg == "net/http":
		if receiver == "net/http.Client" || receiver == "net/http.Transport" && name == "RoundTrip" ||
			receiver == "net/http.RoundTripper" || receiver == "" && (name == "Get" || name == "Head" || name == "Post" || name == "PostForm") {
			return "HTTP client"
		}
	case pkg == guardDispatch+"githubapp" && receiver == pkg+".Client", pkg == guardDispatch+"githubapi" && name == "ProxyREST":
		if f.Exported() && name != "RequestDeadline" {
			return "GitHub client"
		}
	case pkg == guardDispatch+"embed":
		if name == "Embed" && receiver != pkg+".DevClient" || name == "EmbedAfter" {
			return "model client"
		}
	case pkg == guardModule+"going" && name == "Chat":
		return "model client"
	case pkg == "github.com/grafana/ai-sdk" && receiver == "" && takesContext(f):
		return "model client"
	case strings.HasPrefix(pkg, "github.com/aws/aws-sdk-go-v2/service/bedrockruntime"),
		strings.HasPrefix(pkg, "github.com/anthropics/anthropic-sdk-go"),
		strings.HasPrefix(pkg, "github.com/openai/openai-go/"),
		strings.HasPrefix(pkg, "github.com/grafana/ai-sdk"):
		if receiver != "" && takesContext(f) {
			return "model client"
		}
	case pkg == guardDispatch+"files":
		if receiver == pkg+".Store" || (receiver != "" && (name == "Put" || name == "Get" || name == "Healthy")) {
			return "file store"
		}
	case pkg == guardDispatch+"envoy", pkg == guardDispatch+"cipher":
		if f.Exported() && receiver == pkg+".Client" && takesContext(f) {
			return "remote service client"
		}
	case strings.HasPrefix(pkg, "github.com/nats-io/nats.go") || pkg == guardModule+"internal/bus":
		if pkg == guardModule+"internal/bus" && guardMethod(f, pkg+".Client", "RequestWait") ||
			pkg == "github.com/nats-io/nats.go" && receiver == "" && name == "PublishAsyncTimeout" {
			return ""
		}
		if strings.HasPrefix(name, "Publish") || strings.HasPrefix(name, "Request") {
			return "NATS call"
		}
	case pkg == "cloud.google.com/go/storage", pkg == "github.com/aws/aws-sdk-go-v2/service/s3":
		if receiver != "" && takesContext(f) {
			return "object storage"
		}
	}
	return ""
}

func takesContext(f *types.Func) bool {
	params := f.Signature().Params()
	return params.Len() != 0 && guardType(params.At(0).Type()) == "context.Context"
}

func (s *writeGuardGraph) outboundAt(call *ast.CallExpr) []string {
	var out []string
	add := func(f *types.Func) {
		if f != nil {
			if kind := outboundKind(f); kind != "" {
				out = append(out, kind+" "+f.FullName())
			}
		}
	}
	for _, f := range s.symbols(call.Fun) {
		add(f)
	}
	if len(out) == 0 {
		for _, target := range s.direct(call) {
			add(target.object)
		}
	}
	return out
}

func isTransactionType(t types.Type) bool {
	switch guardType(t) {
	case guardPGX + ".Tx", guardStore + ".classedTx":
		return true
	}
	return false
}

func (s *writeGuardGraph) opensWrite(call *ast.CallExpr) bool {
	if s.readOnlyOptions(call) {
		return false
	}
	for _, f := range s.symbols(call.Fun) {
		if guardPackage(f) == guardStore && (f.Name() == "Snapshot" || f.Name() == "SnapshotOn") {
			continue
		}
		result := f.Signature().Results()
		if result.Len() != 0 && isTransactionType(result.At(0).Type()) {
			return true
		}
	}
	return false
}

func (s *writeGuardGraph) externalInTransaction(checked []*lockFunction, reasons map[guardSite]string) []guardDiagnostic {
	var out []guardDiagnostic
	seen := map[guardCall]bool{}
	fixture := len(checked) != 0 && checked[0].path == guardFixtures
	var walkCall func(*lockFunction, *ast.CallExpr, []string)
	walkCall = func(fn *lockFunction, call *ast.CallExpr, path []string) {
		point := guardCall{fn, call}
		if seen[point] || fn.path == guardFixtures && !fixture {
			return
		}
		seen[point] = true
		if effects := s.outboundAt(call); len(effects) != 0 {
			if strings.TrimSpace(reasons[fn.guardSite()]) == "" {
				for _, effect := range effects {
					out = append(out, guardDiagnostic{fn, call, effect + " inside a write transaction (reached from " + strings.Join(path, " -> ") + ")"})
				}
			}
			return
		}
		for _, callee := range s.callees(call) {
			childPath := append(path, callee.site)
			for _, nested := range s.calls[callee] {
				walkCall(callee, nested, childPath)
			}
		}
	}
	for _, fn := range checked {
		from := func(site *lockFunction, call *ast.CallExpr) { walkCall(site, call, []string{site.site}) }
		var parameters []*types.Var
		if sig := fn.sig; sig != nil {
			if recv := sig.Recv(); recv != nil && isTransactionType(recv.Type()) {
				parameters = append(parameters, recv)
			}
			for i := range sig.Params().Len() {
				if p := sig.Params().At(i); isTransactionType(p.Type()) {
					parameters = append(parameters, p)
				}
			}
		}
		for _, tx := range parameters {
			s.inTransaction(fn, tx, nil, from)
		}
		for _, call := range s.calls[fn] {
			if s.opensWrite(call) {
				s.inTransaction(fn, nil, call, from)
			}
			for _, f := range s.symbols(call.Fun) {
				if _, _, callback := s.beginCall(call, f); callback && !s.readOnlyOptions(call) {
					from(fn, call)
				}
			}
		}
	}
	return out
}

func (s *writeGuardGraph) inTransaction(fn *lockFunction, tx *types.Var, opener *ast.CallExpr, visit func(*lockFunction, *ast.CallExpr)) {
	flow := s.flow(fn)
	if opener != nil {
		for _, block := range flow.Blocks {
			for _, node := range block.Nodes {
				if assigned := s.guardIsAssign(node, opener); assigned != nil {
					tx = assigned
				}
			}
		}
	}
	aliases := map[*types.Var]bool{}
	if tx != nil {
		aliases[tx] = true
	}
	for changed := true; changed; {
		changed = false
		for _, block := range flow.Blocks {
			for _, node := range block.Nodes {
				a, ok := node.(*ast.AssignStmt)
				if !ok {
					continue
				}
				for i, rhs := range a.Rhs {
					var lhs *types.Var
					switch rhs := ast.Unparen(rhs).(type) {
					case *ast.CallExpr:
						method := s.called(rhs.Fun)
						if i == 0 && len(a.Lhs) == 2 && len(rhs.Args) == 2 && aliases[s.variable(rhs.Args[1])] &&
							method != nil && guardPackage(method) == guardDispatch+"docs" && method.Name() == "Join" {
							lhs = s.variable(a.Lhs[1])
						}
					default:
						if aliases[s.variable(rhs)] && i < len(a.Lhs) {
							lhs = s.variable(a.Lhs[i])
						}
					}
					if lhs != nil && !aliases[lhs] {
						aliases[lhs], changed = true, true
					}
				}
			}
		}
	}
	type state struct {
		block  *cfg.Block
		active bool
	}
	seen := map[state]bool{}
	var walk func(*cfg.Block, bool)
	walk = func(block *cfg.Block, active bool) {
		point := state{block, active}
		if seen[point] {
			return
		}
		seen[point] = true
		for _, node := range block.Nodes {
			var deferred *ast.CallExpr
			if d, ok := node.(*ast.DeferStmt); ok {
				deferred = d.Call
			}
			guardDescend(node, func(call *ast.CallExpr) {
				if active {
					visit(fn, call)
				}
				if call == opener {
					active = true
					return
				}
				if call == deferred || !aliases[s.variable(s.receiver(call.Fun))] {
					return
				}
				if f := s.called(call.Fun); f != nil {
					switch f.Name() {
					case "Commit", "Rollback", "CommitReading", "Discard", "DiscardErr":
						active = false
					}
				}
			})
		}
		for _, next := range block.Succs {
			walk(next, active)
		}
	}
	walk(flow.Blocks[0], opener == nil)
}

type guardTxOptions struct{ readOnly, snapshot bool }

func (s *writeGuardGraph) beginCall(call *ast.CallExpr, f *types.Func) (receiver ast.Expr, begin, callback bool) {
	if guardPackage(f) == guardPGX && (f.Name() == "BeginFunc" || f.Name() == "BeginTxFunc") && len(call.Args) >= 2 {
		return call.Args[1], true, true
	}
	if f.Signature().Recv() == nil || (f.Name() != "Begin" && f.Name() != "BeginTx") {
		return nil, false, false
	}
	if s.argumentOffset(call) == 1 {
		return call.Args[0], true, false
	}
	s.functionValues(call.Fun, func(e ast.Expr, obj *types.Func) {
		if f == obj {
			receiver = s.receiver(e)
		}
	})
	return receiver, true, false
}

func (s *writeGuardGraph) readOnlyOptions(call *ast.CallExpr) bool {
	for _, arg := range call.Args {
		modes := s.txOptions(arg, nil)
		if len(modes) != 0 {
			return !slices.ContainsFunc(modes, func(mode guardTxOptions) bool { return !mode.readOnly })
		}
	}
	return false
}

func (s *writeGuardGraph) txOptions(expr ast.Expr, seen map[*types.Var]bool) []guardTxOptions {
	if guardType(s.info.TypeOf(expr)) != guardPGX+".TxOptions" {
		return nil
	}
	if lit, ok := ast.Unparen(expr).(*ast.CompositeLit); ok {
		var repeatable, readOnly, customSQL bool
		fields := [...]string{"IsoLevel", "AccessMode", "DeferrableMode", "BeginQuery", "CommitQuery"}
		for i, elt := range lit.Elts {
			field := fields[i]
			if pair, ok := elt.(*ast.KeyValueExpr); ok {
				field, elt = pair.Key.(*ast.Ident).Name, pair.Value
			}
			value, known := s.text(elt)
			switch field {
			case "IsoLevel":
				repeatable = known && value == "repeatable read"
			case "AccessMode":
				readOnly = known && value == "read only"
			case "BeginQuery", "CommitQuery":
				customSQL = customSQL || !known || value != ""
			}
		}
		return []guardTxOptions{{readOnly && !customSQL, readOnly && repeatable}}
	}
	v := s.variable(expr)
	if v == nil {
		return []guardTxOptions{{}}
	}
	if seen[v] {
		return nil
	}
	if seen == nil {
		seen = map[*types.Var]bool{}
	}
	seen[v] = true
	defer delete(seen, v)
	var out []guardTxOptions
	if s.takeOpaque[v] || len(s.results[v]) != 0 {
		out = append(out, guardTxOptions{})
	}
	for _, value := range s.values[v] {
		out = append(out, s.txOptions(value, seen)...)
	}
	for _, arg := range s.incoming[v] {
		if arg.value == nil {
			out = append(out, guardTxOptions{})
			continue
		}
		out = append(out, s.txOptions(arg.value, seen)...)
	}
	return out
}

func (s *writeGuardGraph) guardIsAssign(n ast.Node, call *ast.CallExpr) *types.Var {
	switch a := n.(type) {
	case *ast.AssignStmt:
		for i, value := range a.Rhs {
			if value == call && i < len(a.Lhs) {
				return s.variable(a.Lhs[i])
			}
		}
	case *ast.ValueSpec:
		for i, value := range a.Values {
			if value == call && i < len(a.Names) {
				return s.variable(a.Names[i])
			}
		}
	}
	return nil
}
