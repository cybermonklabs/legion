//go:build !race

package api

import (
	"go/ast"
	"go/types"
	"strings"
	"testing"

	"golang.org/x/tools/go/cfg"
)

var transactionExternalExceptions = map[guardSite]string{}

// TestNoCallLeavesPostgresInsideAWriteTransaction rejects HTTP, GitHub and model calls
// inside write transactions.
func TestNoCallLeavesPostgresInsideAWriteTransaction(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	var checked []*lockFunction
	for _, fn := range s.functions {
		if fn.path != guardFixtures && !s.testPackages[fn.path] && (strings.HasPrefix(fn.path, guardDispatch) || fn.path == guardModule+"cmd/dispatch") {
			checked = append(checked, fn)
		}
	}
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
		"writeguards.BatchExternalInTransaction: HTTP client (*net/http.Client).Get")
	for _, d := range got {
		if d.fn.site == "writeguards.AfterTransaction" {
			t.Errorf("a call after Commit was refused: %s", d.why)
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
		// Start at the Store interface even if its implementation is supplied by a caller.
		// Count reads as well: an object store read also waits for the network.
		if receiver == pkg+".Store" || (receiver != "" && (name == "Put" || name == "Get" || name == "Healthy")) {
			return "file store"
		}
	case pkg == guardDispatch+"envoy", pkg == guardDispatch+"cipher":
		if f.Exported() && receiver == pkg+".Client" && takesContext(f) {
			return "remote service client"
		}
	case strings.HasPrefix(pkg, "github.com/nats-io/nats.go") || pkg == guardModule+"internal/bus":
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
			// For the driver helpers the callback runs after Begin and before Commit. Taking the
			// transaction as a parameter also seeds direct callbacks; this covers function values.
			for _, f := range s.symbols(call.Fun) {
				if _, _, callback := s.beginCall(call, f); callback && !s.readOnlyOptions(call) {
					from(fn, call)
				}
			}
		}
	}
	return out
}

// Follow the paths on which this transaction may remain open. A deferred rollback does not
// close it at registration, and an end on one branch cannot close it on another branch.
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
	// The document ledger takes ownership of the exact transaction passed to Join. Its Commit
	// and Discard end that transaction, not a different transaction held by the caller.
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
