package contractsource

import (
	"strings"
	"testing"

	"golang.org/x/tools/go/ssa"
)

func TestBuilderSearchTransfers(t *testing.T) {
	root := writeFixtureModule(t, map[string]string{
		"go.mod": "module example.com/buildersearch\n\ngo 1.27\n",
		"main.go": `package main
import (
 "context"
 "fmt"
 "slices"
 "strconv"
 "strings"
 "sync"
)
type receiver struct{}
func (*receiver) QueryRow(context.Context, string, ...any) {}
type statements struct { once sync.Once; sql string; reads [2]string; nested struct { sql string } }
func (s *statements) build() { s.sql = "select label from entries"; s.reads[1] = "select id from other"; s.nested.sql = "select name from projects" }
func pointerEffects(c *receiver) { s := statements{}; s.build(); c.QueryRow(context.Background(), s.sql + s.reads[1] + s.nested.sql) }
func pointerAlias(c *receiver) { s := statements{sql:"select id from entries"}; p := &s; p.build(); c.QueryRow(context.Background(), s.sql) }
func valueCopy(c *receiver) { s := statements{sql:"select id from entries"}; other := s; other.build(); c.QueryRow(context.Background(), s.sql) }
func (s statements) localBuild() { s.sql = "select label from other" }
func pointerValueReceiver(c *receiver) { s := statements{sql:"select id from entries"}; p := &s; p.localBuild(); c.QueryRow(context.Background(), s.sql) }
func arrayCopy(c *receiver) { s := statements{reads:[2]string{"", "select label from entries"}}; other := s; other.reads[1] = "select id from other"; c.QueryRow(context.Background(), s.reads[1]) }
func unknownStatements() statements
func unknownPointer(*statements)
func pointerWholeUnknown(c *receiver) { s := statements{sql:"select id from entries"}; p := &s; *p = unknownStatements(); p.build(); c.QueryRow(context.Background(), s.sql) }
func pointerWholeLocal(c *receiver) { s := statements{sql:"select id from entries"}; p := &s; *p = statements{sql:"select label from entries"}; c.QueryRow(context.Background(), s.sql) }
func pointerEscape(c *receiver) { s := statements{sql:"select id from entries"}; unknownPointer(&s); s.build(); c.QueryRow(context.Background(), s.sql) }
func builderWrites(c *receiver) { var b strings.Builder; b.WriteString("select "); fmt.Fprintf(&b, "%[2]s from %[1]s where id = %[3]d", "entries", "label", 1); c.QueryRow(context.Background(), b.String()) }
func builderIdentity(c *receiver) { var a, b strings.Builder; a.WriteString("select label from entries"); b.WriteString("select id from other"); c.QueryRow(context.Background(), a.String()) }
func mutateBuilder(*strings.Builder)
func builderEscape(c *receiver) { var b strings.Builder; b.WriteString("select id from entries"); mutateBuilder(&b); b.WriteString("select label from other"); c.QueryRow(context.Background(), b.String()) }
func builderCopy(c *receiver) { var b strings.Builder; b.WriteString("select id from entries"); other := b; other.WriteString("select label from other"); c.QueryRow(context.Background(), b.String()) }
func nilBuilder(c *receiver) { var b *strings.Builder; b.WriteString("select label from entries"); c.QueryRow(context.Background(), b.String()) }
type formatted string
func (formatted) String() string { return "id" }
func customFormat(c *receiver) { c.QueryRow(context.Background(), fmt.Sprintf("select %s from entries", formatted("label"))) }
func literalTrimFloat(c *receiver) { c.QueryRow(context.Background(), fmt.Sprintf("select label from %s where 1 = %g", strings.TrimSuffix(strings.TrimPrefix("^entries$", "^"), "$"), 1.0)) }
func onceLocal(c *receiver) { var once sync.Once; q := "select id from entries"; once.Do(func() { q = "select label from entries" }); once.Do(func() { q = "select id from other" }); c.QueryRow(context.Background(), q) }
func onceField(c *receiver) { s := statements{}; s.once.Do(func() { s.build() }); s.once.Do(func() { s.sql = "select id from other" }); c.QueryRow(context.Background(), s.sql) }
func escapeOnce(*sync.Once)
func onceEscape(c *receiver) { var once sync.Once; q := "select id from entries"; escapeOnce(&once); once.Do(func() { q = "select label from entries" }); c.QueryRow(context.Background(), q) }
func mapOK(c *receiver) { a := map[string]string{"q":"select label from entries"}; b := map[string]string{"q":"select id from other"}; _ = b; q, ok := a["q"]; if !ok { q = "select id from other" }; c.QueryRow(context.Background(), q) }
func mapMissing(c *receiver) { a := map[string]string{"q":"select id from other"}; q, ok := a["absent"]; if !ok { q = "select label from entries" }; c.QueryRow(context.Background(), q) }
func mapKeyOnce(c *receiver) { at := 0; key := func() string { at++; if at == 1 { return "q" }; return "other" }; a := map[string]string{"q":"select label from entries", "other":"select id from other"}; q, ok := a[key()]; if !ok { q = "select id from other" }; c.QueryRow(context.Background(), q + strconv.Itoa(at)) }
func assertion(c *receiver) { s := &statements{sql:"select label from entries"}; var boxed any = s; p, ok := boxed.(*statements); if !ok { return }; c.QueryRow(context.Background(), p.sql) }
func assertionUnknown(c *receiver, boxed any) { p, ok := boxed.(*statements); if !ok { return }; c.QueryRow(context.Background(), p.sql) }
type statementPointer *statements
func assertionNamedPointer(c *receiver) { var p statementPointer = &statements{sql:"select id from other"}; var boxed any = p; q := "select label from entries"; if s, ok := boxed.(*statements); ok { q = s.sql }; c.QueryRow(context.Background(), q) }
func switchRange(c *receiver) { q := ""; for i := range 2 { switch i { case 0: q += "select label"; case 1: q += " from entries"; default: q += " from other" } }; c.QueryRow(context.Background(), q) }
func cloneIdentity(c *receiver) { a := []string{"select label from entries"}; b := slices.Clone(a); b[0] = "select id from other"; c.QueryRow(context.Background(), a[0]) }
func callbackIndex(c *receiver) { a := []struct{ name string }{{"id"},{"label"}}; at := slices.IndexFunc(a, func(x struct{ name string }) bool { return x.name == "label" }); c.QueryRow(context.Background(), "select " + a[at].name + " from entries") }
func symbolicBuilder(c *receiver, flag bool) { column := "id"; if flag { column = "label" }; var b strings.Builder; b.WriteString("select "); b.WriteString(column); b.WriteString(" from entries"); c.QueryRow(context.Background(), b.String()) }
func failedAssertionIgnored(c *receiver) { s := &statements{sql:"select label from entries"}; var boxed any = s; _ = boxed.(*receiver); c.QueryRow(context.Background(), s.sql) }
var indices = []string{"id", "label"}
func reasonIndex(c *receiver, column string) { _ = slices.Index(indices, column); c.QueryRow(context.Background(), "select label from entries") }
func reasonItoa(c *receiver, n int) { c.QueryRow(context.Background(), "select " + strconv.Itoa(n)) }
func reasonSplit(c *receiver, text string) { c.QueryRow(context.Background(), strings.Join(strings.Split(text, ","), " ")) }
func reasonJoin(c *receiver, values []string) { c.QueryRow(context.Background(), strings.Join(values, " ")) }
var initialized string
func init() { initialized = "select label from entries" }
func explicitInit(c *receiver) { c.QueryRow(context.Background(), initialized) }
var cache sync.Map
func unknownCacheWrite(value any) { cache.Store("q", value) }
func packageCache(c *receiver) { value, ok := cache.Load("q"); if !ok { value, _ = cache.LoadOrStore("q", &statements{sql:"select label from entries"}) }; c.QueryRow(context.Background(), value.(*statements).sql) }
func symbolicMask(c *receiver, mask uint32) { var parts []string; for i, column := range []string{"id", "label"} { if mask & (1 << i) != 0 { parts = append(parts, column) } }; c.QueryRow(context.Background(), "select " + strings.Join(parts, ",") + " from entries") }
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
		want    []string
		absent  []string
		reason  string
	}{
		{name: "pointerEffects", want: []string{"label", "other", "projects"}},
		{name: "pointerAlias", want: []string{"label"}, absent: []string{"select id from entries"}},
		{name: "valueCopy", want: []string{"select id from entries"}, absent: []string{"label"}},
		{name: "pointerValueReceiver", want: []string{"select id from entries"}, absent: []string{"label"}},
		{name: "arrayCopy", want: []string{"select label from entries"}, absent: []string{"other"}},
		{name: "pointerWholeUnknown", unknown: true},
		{name: "pointerEscape", unknown: true},
		{name: "pointerWholeLocal", want: []string{"select label from entries"}, absent: []string{"select id from entries"}},
		{name: "builderWrites", want: []string{"select label from entries where id = 1"}},
		{name: "builderIdentity", want: []string{"select label from entries"}, absent: []string{"other"}},
		{name: "builderEscape", unknown: true},
		{name: "builderCopy", unknown: true},
		{name: "nilBuilder", unknown: true},
		{name: "customFormat", unknown: true},
		{name: "literalTrimFloat", want: []string{"select label from entries where 1 = 1"}},
		{name: "onceLocal", want: []string{"select label from entries"}, absent: []string{"other"}},
		{name: "onceField", want: []string{"select label from entries"}, absent: []string{"other"}},
		{name: "onceEscape", unknown: true},
		{name: "mapOK", want: []string{"select label from entries"}, absent: []string{"other"}},
		{name: "mapMissing", want: []string{"select label from entries"}, absent: []string{"other"}},
		{name: "mapKeyOnce", want: []string{"select label from entries1"}, absent: []string{"other", "entries2"}},
		{name: "assertion", want: []string{"select label from entries"}},
		{name: "assertionUnknown", unknown: true},
		{name: "assertionNamedPointer", want: []string{"select label from entries"}, absent: []string{"other"}},
		{name: "switchRange", want: []string{"select label from entries"}, absent: []string{"other"}},
		{name: "cloneIdentity", want: []string{"select label from entries"}, absent: []string{"other"}},
		{name: "callbackIndex", want: []string{"select label from entries"}},
		{name: "symbolicBuilder", want: []string{"select ", "id", "label", " from entries"}},
		{name: "failedAssertionIgnored", unknown: true},
		{name: "reasonIndex", unknown: true, reason: "unbound caller input: column"},
		{name: "reasonItoa", unknown: true, reason: "unbound caller input: n"},
		{name: "reasonSplit", unknown: true, reason: "unbound caller input: text"},
		{name: "reasonJoin", unknown: true, reason: "unbound caller input: values"},
		{name: "explicitInit", unknown: true},
		{name: "packageCache", unknown: true},
		{name: "symbolicMask", unknown: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var target ssa.CallInstruction
			for _, call := range flow.calls {
				callee := call.Common().StaticCallee()
				if call.Parent().Name() == row.name && callee != nil && callee.Name() == "QueryRow" {
					if target != nil {
						t.Fatal("multiple fixture executions")
					}
					target = call
				}
			}
			if target == nil {
				t.Fatal("fixture execution missing")
			}
			fragment, unknown := a.builderFragments(target.Common().Args[2], target)
			if (len(unknown) != 0) != row.unknown {
				t.Fatalf("unknown=%v; want refusal=%t; fragment=%+v", unknown, row.unknown, fragment)
			}
			if row.reason != "" && !strings.Contains(strings.Join(unknown, "\n"), row.reason) {
				t.Fatalf("argument reason missing: %q in %v", row.reason, unknown)
			}
			if row.unknown {
				return
			}
			var text strings.Builder
			var visit func(BuilderFragment)
			visit = func(part BuilderFragment) {
				if part.Kind == builderText {
					text.WriteString(part.Text)
				}
				for _, child := range part.Parts {
					visit(child)
				}
			}
			visit(fragment)
			if row.name == "symbolicBuilder" {
				choices := 0
				var count func(BuilderFragment)
				count = func(part BuilderFragment) {
					if part.Kind == builderChoice {
						choices++
						if part.Identity == "" || len(part.Parts) != 2 {
							t.Fatalf("builder choice lost its correlated alternatives: %+v", part)
						}
					}
					for _, child := range part.Parts {
						count(child)
					}
				}
				count(fragment)
				if choices != 1 {
					t.Fatalf("builder choices=%d, want 1", choices)
				}
			}
			for _, want := range row.want {
				if !strings.Contains(text.String(), want) {
					t.Errorf("fragment lacks %q: %s", want, text.String())
				}
			}
			for _, absent := range row.absent {
				if strings.Contains(text.String(), absent) {
					t.Errorf("fragment invented %q: %s", absent, text.String())
				}
			}
		})
	}
}
