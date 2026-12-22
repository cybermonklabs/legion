package creationhold

import (
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"strings"
	"testing"
	"time"
)

// contractOrder is the daemon's contract order stamp (github.com/sjawhar/legion/daemon/internal/api
// .contractOrder's form: "v1:" and the entries' ids in main's first-parent order), which only a
// stamped build links in: creationhold_merge_order_test through x_defs, or a run by hand with
// -ldflags "-X github.com/sjawhar/envoy/internal/dispatch/creationhold.contractOrder=<stamp>".
var contractOrder string

// gateBlocksFromDispatchEntry is the id of the contract entry gate-blocks-from-dispatch
// (packages/daemon/internal/api/contract_20261221072851_gate-blocks-from-dispatch.go).
const gateBlocksFromDispatchEntry = "20261221072851"

// The daemon's files the rows read, each a data dependency of the test.
const (
	daemonCredentialsPath = "../../../../daemon/internal/daemon/daemon_credentials.go"
	daemonContractsPath   = "../../../../daemon/internal/api/contracts.go"
)

// constExpr parses path and answers the expression of its top-level constant name.
func constExpr(t *testing.T, path, name string) ast.Expr {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			value := spec.(*ast.ValueSpec)
			for i, ident := range value.Names {
				if ident.Name == name && i < len(value.Values) {
					return value.Values[i]
				}
			}
		}
	}
	t.Fatalf("%s declares no constant %s", path, name)
	return nil
}

// timeUnits are the time package's duration constants a constant expression of the daemon names.
var timeUnits = map[string]time.Duration{
	"Nanosecond": time.Nanosecond, "Microsecond": time.Microsecond, "Millisecond": time.Millisecond,
	"Second": time.Second, "Minute": time.Minute, "Hour": time.Hour,
}

// constantValue evaluates expr, a constant expression of literals, the time package's units,
// parentheses and arithmetic, as the compiler does.
func constantValue(t *testing.T, expr ast.Expr) constant.Value {
	t.Helper()
	switch e := expr.(type) {
	case *ast.BasicLit:
		return constant.MakeFromLiteral(e.Value, e.Kind, 0)
	case *ast.ParenExpr:
		return constantValue(t, e.X)
	case *ast.SelectorExpr:
		if pkg, ok := e.X.(*ast.Ident); ok && pkg.Name == "time" {
			if unit, ok := timeUnits[e.Sel.Name]; ok {
				return constant.MakeInt64(int64(unit))
			}
		}
	case *ast.BinaryExpr:
		return constant.BinaryOp(constantValue(t, e.X), e.Op, constantValue(t, e.Y))
	}
	t.Fatalf("the constant expression %T is none this row evaluates", expr)
	return nil
}

// The lease is two of the daemon's periods, so the period Dispatch holds must be the one the daemon
// repeats its whoami at.
func TestTheDeclarationPeriodIsTheDaemonsPeriod(t *testing.T) {
	t.Parallel()
	every := constantValue(t, constExpr(t, daemonCredentialsPath, "contractDeclarationEvery"))
	if period, exact := constant.Int64Val(every); !exact || time.Duration(period) != DeclarationPeriod {
		t.Fatalf("the daemon declares its contract every %s (contractDeclarationEvery, %s), and DeclarationPeriod is %s",
			time.Duration(period), daemonCredentialsPath, DeclarationPeriod)
	}
}

// N is the daemon's own number of gate-blocks-from-dispatch: LastNumberedContract plus the entry's
// 1-based place in the stamp's order.
func TestTheContractConstantIsGateBlocksFromDispatchsNumber(t *testing.T) {
	t.Parallel()
	if contractOrder == "" {
		t.Fatalf("no contract order stamp is linked in: run creationhold_merge_order_test, or run this test with " +
			`-ldflags "-X github.com/sjawhar/envoy/internal/dispatch/creationhold.contractOrder=$(bash scripts/daemon-contract-order.sh --stamp HEAD)" ` +
			"on a clone that holds main's history")
	}
	ids, ofTheForm := strings.CutPrefix(contractOrder, "v1:")
	if !ofTheForm {
		t.Fatalf("the contract order stamp %q does not start \"v1:\", the one form this row reads", contractOrder)
	}
	last, exact := constant.Int64Val(constantValue(t, constExpr(t, daemonContractsPath, "LastNumberedContract")))
	if !exact {
		t.Fatalf("LastNumberedContract (%s) is no integer", daemonContractsPath)
	}
	place := -1
	if ids != "" {
		for i, id := range strings.Split(ids, ",") {
			if id == gateBlocksFromDispatchEntry {
				place = i + 1
			}
		}
	}
	if place < 0 {
		t.Fatalf("the contract order stamp %q holds no entry %s (gate-blocks-from-dispatch)", contractOrder, gateBlocksFromDispatchEntry)
	}
	if want := int(last) + place; GateBlocksFromDispatch != want {
		t.Fatalf("GateBlocksFromDispatch is %d, and the daemon numbers gate-blocks-from-dispatch %d: LastNumberedContract %d and its place %d in main's order",
			GateBlocksFromDispatch, want, last, place)
	}
}
