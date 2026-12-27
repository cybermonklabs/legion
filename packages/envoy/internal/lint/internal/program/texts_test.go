package program_test

import (
	"bytes"
	"encoding/gob"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

func TestACallInAFunctionLiteralKeepsItsStatementText(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/literalcalls"
	pkg := collectionSummary(t, path, `package literalcalls

type server struct{}

const fallback = "select 1"

func (s *server) send(count int, statement string) string { return statement }
func queue(first string, rest ...string) string { return first }

func (s *server) read(captured string) {
	func(own string) {
		_ = s.send(1, fallback)
		_ = s.send(2, captured)
		_ = s.send(3, own)
		_ = (*server).send(s, 4, fallback)
		_ = queue("a", "b", fallback)
	}("select 2")
}
`)
	calls := textFunc(t, pkg, path+".server.read").Calls
	if len(calls) != 5 {
		t.Fatalf("the function keeps %d calls its literal makes, want 5: %#v", len(calls), calls)
	}
	for index, called := range calls {
		if len(called.Of) != 2 {
			t.Fatalf("call %d has %d operands, want one for each of its function's 2 parameters: %#v", index+1, len(called.Of), called)
		}
	}
	if !names(calls[0].Of[1:], program.TextDecl, path+".fallback", calls[0].Nodes) {
		t.Errorf("a method's statement operand reads as %#v, want fallback", calls[0].Of[1])
	}
	if captured := program.ResolveText(calls[1].Of[1], calls[1].Nodes); captured.Kind != program.TextParam || captured.Value != 0 {
		t.Errorf("the literal's captured parameter reads as %#v, want parameter 0 of the function that declares it", captured)
	}
	if own := program.ResolveText(calls[2].Of[1], calls[2].Nodes); own.Kind != program.TextOther {
		t.Errorf("the literal's own parameter reads as %#v, want text no call gives", own)
	}
	if !names(calls[3].Of[1:], program.TextDecl, path+".fallback", calls[3].Nodes) {
		t.Errorf("a method expression's statement operand reads as %#v, want fallback", calls[3].Of[1])
	}
	if !names(calls[4].Of[1:], program.TextDecl, path+".fallback", calls[4].Nodes) {
		t.Errorf("a variadic call's last argument reads as %#v, want fallback among the parameter's elements", calls[4].Of[1])
	}
}

func TestAStatementKeepsEachAlternativeOfItsText(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/alternatives"
	pkg := collectionSummary(t, path, `package alternatives

import "cmp"

type state struct { statement string }
type server struct { *state }

const fallback = "select 1"

func (s *server) statementOf() string { return cmp.Or(s.statement, fallback) }
func set(s *server) { s.statement = "select 2" }
`)
	if returns := textFunc(t, pkg, path+".server.statementOf").Returns; !names(returns, program.TextField, path+".state.statement") || !names(returns, program.TextDecl, path+".fallback") {
		t.Errorf("cmp.Or of a promoted field and a constant keeps %#v, want both alternatives", returns)
	}
	if !slices.Contains(pkg.FieldStores, path+".state.statement") {
		t.Errorf("a store through the promoted field leaves %q, want the field of the type that declares it", pkg.FieldStores)
	}
}

func TestAnOpaqueCallKeepsTheTextOfItsOperands(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/opaquecalls"
	pkg := collectionSummary(t, path, `package opaquecalls

import "strings"

const active = "root.active"

func filter() string { return active }

func replaced() string {
	return strings.NewReplacer("$1", active).Replace(filter())
}

func dynamic() string {
	arm := func(relation, where string) string { return relation + " where " + where }
	return arm(filter(), active)
}

func counted(rows []string) string {
	return strings.Repeat("?", len(rows))
}
`)
	for _, row := range []struct{ name, leaf string }{
		{"replaced", `the call strings.NewReplacer("$1", active).Replace`},
		{"dynamic", "the call arm"},
	} {
		returns := textFunc(t, pkg, path+"."+row.name).Returns
		if !names(returns, program.TextOther, row.leaf) {
			t.Errorf("%s returns %#v, want the leaf %q", row.name, returns, row.leaf)
		}
		if !names(returns, program.TextCall, path+".filter") || !names(returns, program.TextDecl, path+".active") {
			t.Errorf("%s returns %#v, want the text of both operands of its opaque call", row.name, returns)
		}
	}
	visit(textFunc(t, pkg, path+".counted").Returns, func(text program.Text) {
		if text.Name == "the call len" && len(text.Of) > 0 {
			t.Errorf("a length keeps the text of what it counts: %#v", text)
		}
	})
}

func TestAStatementNamesTheFunctionVariableItCalls(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/functionvariables"
	const source = `package functionvariables

import (
	"context"
	"sync"
)

type queryer interface { Exec(context.Context, string) (int, error) }

func kinds() []string { return []string{"ask"} }

var definition = sync.OnceValue(func() string { return "one" })
var admitted = sync.OnceValues(func() ([]string, string) { return kinds(), "one" })

func readDefinition(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select '" + definition() + "'") }
func readAdmitted(ctx context.Context, q queryer) {
	_, listed := admitted()
	_, _ = q.Exec(ctx, "select '" + listed + "'")
}
`
	before := collectionSummary(t, path, source)
	after := collectionSummary(t, path, strings.ReplaceAll(source, `"one"`, `"two"`))
	for _, row := range []struct{ reader, variable string }{{"readDefinition", "definition"}, {"readAdmitted", "admitted"}} {
		var codes []string
		for _, pkg := range []*program.Package{before, after} {
			reader := textFunc(t, pkg, path+"."+row.reader)
			if len(reader.Sent) != 1 || !names([]program.Text{reader.Sent[0].Text}, program.TextDecl, path+"."+row.variable) || !slices.Contains(reader.Names, path+"."+row.variable) {
				t.Fatalf("%s names %q and sends %#v, want the variable %s it calls", row.reader, reader.Names, reader.Sent, row.variable)
			}
			declared := textDecl(t, pkg, path+"."+row.variable)
			codes = append(codes, declared.Code)
			if names([]program.Text{declared.Value}, program.TextCall, path+".kinds") {
				t.Errorf("%s follows what its function reads: %#v", row.variable, declared.Value)
			}
		}
		if codes[0] == "" || codes[0] == codes[1] {
			t.Errorf("an edit of the text %s returns moves its code from %q to %q, want another hash", row.variable, codes[0], codes[1])
		}
	}
}

func TestAFunctionThatReturnsAnIntegerKeepsItsText(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/integers"
	pkg := collectionSummary(t, path, `package integers

import "strconv"

const current = 7

func version() int { return current }
func listed() ([]string, int) { return []string{"a"}, current }
func partition() string { return "p" + strconv.Itoa(version()) }
`)
	if returns := textFunc(t, pkg, path+".version").Returns; !names(returns, program.TextDecl, path+".current") {
		t.Errorf("a function that returns an integer keeps %#v, want the constant it returns", returns)
	}
	if returns := textFunc(t, pkg, path+".listed").Returns; !names(returns, program.TextConst, "a") {
		t.Errorf("a function that returns strings and an integer keeps %#v, want its strings", returns)
	}
	if returns := textFunc(t, pkg, path+".partition").Returns; !names(returns, program.TextCall, path+".version") {
		t.Errorf("a name built from the integer keeps %#v, want the call that supplies it", returns)
	}
}

func TestAnOrdinaryCallsOtherResultsStayNamedLeaves(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/ordinaryresults"
	pkg := collectionSummary(t, path, `package ordinaryresults

func clauses() (counted, keyed string) {
	counted = "part.item"
	return counted, counted + " = $1"
}

func statement() string {
	_, keyed := clauses()
	return "select 1 where " + keyed
}
`)
	if returns := textFunc(t, pkg, path+".clauses").Returns; !names(returns, program.TextOther, "the variable counted") {
		t.Errorf("a named result a function returns reads as %#v, want a named leaf", returns)
	}
	returns := textFunc(t, pkg, path+".statement").Returns
	if !names(returns, program.TextOther, "the local keyed, which a result of a call gives") || names(returns, program.TextCall, path+".clauses") {
		t.Errorf("a local of a call's second result reads as %#v, want a named leaf that follows no call", returns)
	}
}

func TestATupleCallKeepsTheCancelPackageContextAnswers(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/tuplecontext"
	pkg := collectionSummary(t, path, `package tuplecontext

import "context"

func accept(_ context.Context, cancel context.CancelFunc) { defer cancel() }
func pair(ctx context.Context) (context.Context, context.CancelFunc) { return ctx, func() {} }
func known(ctx context.Context) { accept(context.WithCancel(ctx)) }
func unknown(ctx context.Context) { accept(pair(ctx)) }
`)
	for _, row := range []struct {
		name string
		kind program.ReadKind
	}{{"known", program.ReadOutside}, {"unknown", program.ReadUnread}} {
		var cancels []program.Read
		for _, fn := range pkg.Functions {
			for _, call := range fn.Calls {
				for _, argument := range call.Funcs {
					if fn.Name == row.name && call.TupleArgs && argument.Index == 1 {
						cancels = append(cancels, argument.From...)
					}
				}
			}
		}
		if len(cancels) != 1 || cancels[0].Kind != row.kind {
			t.Errorf("%s hands on a cancel read as %#v, want one of kind %d", row.name, cancels, row.kind)
			continue
		}
		if name := pkg.Strings[cancels[0].Name]; row.kind == program.ReadOutside && (name != "context.WithCancel" || cancels[0].Result != 1) {
			t.Errorf("%s hands on result %d of %s, want result 1 of context.WithCancel", row.name, cancels[0].Result, name)
		}
	}
}

func TestRepeatedCollectionCallsStayCompactWhenEncoded(t *testing.T) {
	const path = "github.com/sjawhar/envoy/internal/compactcalls"
	pkg := collectionSummary(t, path, `package compactcalls

type batch struct { args []any }

func (b *batch) Queue(statement string, args ...any) { b.args = args }

func queue(b *batch) {
	first := []string{"first"}
	second := []string{"second"}
	third := []string{"third"}
	fourth := []string{"fourth"}
	b.Queue("select 1", first, second, third, fourth)
	b.Queue("select 2", first, second, third, fourth)
	b.Queue("select 3", first, second, third, fourth)
}
`)
	calls := textFunc(t, pkg, path+".queue").Calls
	if len(calls) != 3 {
		t.Fatalf("the summary keeps %d calls, want 3", len(calls))
	}
	var encoded bytes.Buffer
	if err := gob.NewEncoder(&encoded).Encode(calls); err != nil {
		t.Fatal(err)
	}
	if size := encoded.Len(); size > 512<<10 {
		t.Errorf("three calls sharing four collections encode to %d bytes, want at most 512 KiB", size)
	}
	var decoded program.TextFunc
	if err := gob.NewDecoder(&encoded).Decode(&decoded.Calls); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Calls) != 3 {
		t.Errorf("the imported summary keeps %d calls, want 3", len(decoded.Calls))
	}
	for index, call := range decoded.Calls {
		if !names(call.Of, program.TextConst, "first", call.Nodes) || !names(call.Of, program.TextConst, "fourth", call.Nodes) {
			t.Errorf("imported call %d loses its collection contents", index+1)
		}
	}
}

func textFunc(t *testing.T, pkg *program.Package, name string) program.TextFunc {
	t.Helper()
	index := slices.IndexFunc(pkg.Texts, func(fn program.TextFunc) bool { return fn.Name == name })
	if index < 0 {
		t.Fatalf("the summary keeps no text of %s", name)
	}
	return pkg.Texts[index]
}

func textDecl(t *testing.T, pkg *program.Package, name string) program.TextDeclaration {
	t.Helper()
	index := slices.IndexFunc(pkg.Declarations, func(declared program.TextDeclaration) bool { return declared.Name == name })
	if index < 0 {
		t.Fatalf("the summary keeps no declaration of %s", name)
	}
	return pkg.Declarations[index]
}

func names(texts []program.Text, kind program.TextKind, name string, nodes ...[]program.Text) bool {
	found := false
	visit(texts, func(text program.Text) { found = found || text.Kind == kind && text.Name == name }, nodes...)
	return found
}

func visit(texts []program.Text, read func(program.Text), nodes ...[]program.Text) {
	for _, text := range texts {
		if len(nodes) > 0 {
			text = program.ResolveText(text, nodes[0])
		}
		read(text)
		visit(text.Of, read, nodes...)
	}
}
