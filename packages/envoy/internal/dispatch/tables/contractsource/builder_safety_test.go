package contractsource

import (
	"strings"
	"testing"

	"golang.org/x/tools/go/ssa"
)

func TestBuilderFragmentsSafety(t *testing.T) {
	root := writeFixtureModule(t, map[string]string{
		"go.mod": "module example.com/buildersafety\n\ngo 1.27\n",
		"main.go": `package main
import (
	"context"
	"slices"
)

type receiver struct{}
func (*receiver) QueryRow(ctx context.Context, query string, args ...any) {}
type holder struct { sql string }
func (h *holder) unsupported() string { h.sql = "select label from entries"; return "" }
var globalSQL = "select id from entries"
func changeGlobal() { globalSQL = "select label from entries" }
var states = [...]string{"id", "label"}

func choose(flag bool, a, b string) string { if flag { return a }; return b }
func stableGlobal(conn *receiver) { conn.QueryRow(context.Background(), "select " + states[1] + " from entries") }
func mutableGlobal(conn *receiver) { conn.QueryRow(context.Background(), globalSQL) }
var sorted = [...]string{"id", "label"}
func reorder(xs []string) { xs[0] = "label" }
func indexedGlobal(conn *receiver) { conn.QueryRow(context.Background(), "select " + states[slices.Index(states[:], "label")] + " from entries") }
func escapedIndexedGlobal(conn *receiver) { reorder(sorted[:]); conn.QueryRow(context.Background(), "select " + sorted[slices.Index(sorted[:], "id")] + " from entries") }
func loopTarget(conn *receiver) { for _, column := range []string{"id", "label"} { conn.QueryRow(context.Background(), "select " + column + " from entries") } }
func countedLoopTarget(conn *receiver) { for i := 0; i < 2; i++ { conn.QueryRow(context.Background(), choose(i == 0, "select id from entries", "select label from entries")) } }
func helperLoopTarget(conn *receiver) { for _, column := range []string{"id", "label"} { helperExecute(conn, "select " + column + " from entries") } }
func helperExecute(conn *receiver, query string) { conn.QueryRow(context.Background(), query) }
func detachedField(conn *receiver) { h := holder{sql:"select id from entries"}; p := &h.sql; *p = "select label from entries"; conn.QueryRow(context.Background(), h.sql) }
func ignoredDetachedField(conn *receiver) { h := holder{sql:"select id from entries"}; _ = &h.sql; conn.QueryRow(context.Background(), h.sql) }
func detachedIndex(conn *receiver) { xs := []string{"select id from entries"}; p := &xs[0]; *p = "select label from entries"; conn.QueryRow(context.Background(), xs[0]) }
func localArraySlice(conn *receiver) { xs := [...]string{"select id from entries"}; ys := xs[:]; ys[0] = "select label from entries"; conn.QueryRow(context.Background(), xs[0]) }
func appendOther(conn *receiver) { a := make([]string, 0, 2); b := append(a, "select label from entries"); q := "select id from entries"; if len(a) == 0 { q = b[0] }; conn.QueryRow(context.Background(), q) }
func appendDiscard(conn *receiver) { a := make([]string, 0, 2); _ = append(a, "select label from entries"); q := "select label from entries"; if len(a) != 0 { q = "select id from entries" }; conn.QueryRow(context.Background(), q) }
func appendSelf(conn *receiver) { a := make([]string,0,2); a = append(a,"select label from entries"); conn.QueryRow(context.Background(),a[0]) }
func capturedReturns(conn *receiver, flag bool) { q := "select id from entries"; f := func() string { if flag { q = "select label from entries"; return "" } else { q = "select id from entries"; return "" } }; _ = f(); conn.QueryRow(context.Background(),q) }
func unrelatedReceiver(conn *receiver, flag bool) { q := "select id from entries"; if flag { q = "select label from entries" }; conn.QueryRow(context.Background(),q) }
func perCall(conn *receiver, flag bool) { q := "select " + choose(flag,"id","label") + " from entries"; conn.QueryRow(context.Background(),q) }
func ignoredPointerMethod(conn *receiver) { h := holder{sql:"select id from entries"}; _ = h.unsupported(); conn.QueryRow(context.Background(),h.sql) }
func unknownThenEffect(conn *receiver, external func() string) { q := "select id from entries"; f := func() string { x := external(); q = "select label from entries"; return x }; _ = f(); conn.QueryRow(context.Background(),q) }
func rewrite(q *string) int { *q = "select label from entries"; return 0 }
func sideArgument(conn *receiver) { q := "select id from entries"; conn.QueryRow(context.Background(),q,rewrite(&q)) }
func sideReceiver(conn *receiver) { q := "select id from entries"; f := func() *receiver { q = "select label from entries"; return conn }; f().QueryRow(context.Background(),q) }
func sideContext(conn *receiver) { q := "select id from entries"; f := func() context.Context { q = "select label from entries"; return context.Background() }; conn.QueryRow(f(),q) }
func shortAnd(conn *receiver, flag bool) { q := "select label from entries"; f := func() bool { q = "select id from entries"; return true }; _ = flag && f(); conn.QueryRow(context.Background(),q) }
func shortOr(conn *receiver, flag bool) { q := "select label from entries"; f := func() bool { q = "select id from entries"; return true }; _ = flag || f(); conn.QueryRow(context.Background(),q) }
func knownShortCircuit(conn *receiver) { q := "select label from entries"; f := func() bool { q = "select id from entries"; return true }; _ = false && f(); conn.QueryRow(context.Background(),q) }
func unknownRecord(conn *receiver, external func() holder, flag bool) { h := holder{sql:"select id from entries"}; if flag { h = external() }; conn.QueryRow(context.Background(),h.sql) }
func mapCorrelation(conn *receiver) { a := map[string]holder{"q":{sql:"select label from entries"}}; b := map[string]holder{"q":{sql:"select id from other"}}; _ = b; conn.QueryRow(context.Background(),a["q"].sql) }
func main() {}
`,
	})
	program := semanticProgram(t, root)
	inventory, err := BuildInventory(program)
	if err != nil {
		t.Fatal(err)
	}
	flow, err := newValueFlow(program, inventory)
	if err != nil {
		t.Fatal(err)
	}
	a := &analyzer{program: program, flow: flow}
	for _, row := range []struct {
		name    string
		unknown bool
		label   bool
		id      bool
	}{
		{"stableGlobal", false, true, false},
		{"mutableGlobal", true, false, false},
		{"indexedGlobal", false, true, false},
		{"escapedIndexedGlobal", true, false, false},
		{"loopTarget", true, false, false},
		{"countedLoopTarget", true, false, false},
		{"helperExecute", true, false, false},
		{"detachedField", true, false, false},
		{"ignoredDetachedField", true, false, false},
		{"detachedIndex", true, false, false},
		{"localArraySlice", true, false, false},
		{"appendOther", true, false, false},
		{"appendDiscard", true, false, false},
		{"appendSelf", false, true, false},
		{"capturedReturns", false, true, true},
		{"unrelatedReceiver", false, true, true},
		{"perCall", false, true, true},
		{"ignoredPointerMethod", false, true, false},
		{"unknownThenEffect", true, false, false},
		{"sideArgument", true, false, false},
		{"sideReceiver", true, false, false},
		{"sideContext", true, false, false},
		{"shortAnd", true, false, false},
		{"shortOr", true, false, false},
		{"knownShortCircuit", false, true, false},
		{"unknownRecord", true, false, false},
		{"mapCorrelation", false, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			var target ssa.CallInstruction
			for _, call := range flow.calls {
				callee := call.Common().StaticCallee()
				if call.Parent().Name() == row.name && callee != nil && callee.Name() == "QueryRow" {
					if target != nil {
						t.Fatal("fixture has multiple execution targets")
					}
					target = call
				}
			}
			if target == nil || len(target.Common().Args) < 3 {
				t.Fatal("fixture execution target is missing")
			}
			fragment, unknown := a.builderFragments(target.Common().Args[2], target)
			if (len(unknown) != 0) != row.unknown {
				t.Fatalf("unknown = %v; want refusal=%t; fragment=%+v", unknown, row.unknown, fragment)
			}
			if row.unknown {
				return
			}
			var text strings.Builder
			var visit func(BuilderFragment)
			visit = func(part BuilderFragment) {
				if part.Kind == builderText {
					text.WriteString(part.Text)
					text.WriteByte('\n')
				}
				for _, child := range part.Parts {
					visit(child)
				}
			}
			visit(fragment)
			if strings.Contains(text.String(), "label") != row.label || strings.Contains(text.String(), "id") != row.id {
				t.Fatalf("fragment lost or invented a selected column: %s; want label=%t id=%t", text.String(), row.label, row.id)
			}
		})
	}
}
