package graphstore

import (
	"go/ast"
	"slices"
	"testing"
)

func TestWritePathMapReturnedCaptureKeepsWriter(t *testing.T) {
	t.Parallel()
	const path = "packages/envoy/internal/dispatch/example/returned_capture.go"
	graph := plantedWritePathGraph(t, map[string]string{
		path: `package example

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

type cfg struct{ fn func() }

func write() { graphstore.Write(ctx, tx, nil, nil) }
func quiet() {}

func build() (func() *cfg, func()) {
	var c cfg
	c.fn = quiet
	get := func() *cfg { return &c }
	fire := func() { c.fn() }
	return get, fire
}

func drain() {
	get, fire := build()
	get().fn = write
	fire()
}
`,
		"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
	})
	drain := plantedFunction(t, graph, path, "drain")
	names := calleeNames(drain)
	if !drain.graph {
		t.Errorf("drain.graph = false; calls = %v; typed failures = %v; source failures = %v; want the writer stored through get()", names, graph.typed.failures, graph.invocationFailures)
	}
	if !slices.Contains(names, "write") {
		t.Errorf("drain calls %v; want write from the returned capture's updated field", names)
	}
	if !plantedCallGraphAt(t, graph, drain, "fire") {
		t.Error("fire() lost the writer stored through get() into the shared capture")
	}
}

func TestWritePathMapOriginGrowthKeepsLaterWriter(t *testing.T) {
	t.Parallel()
	const path = "packages/envoy/internal/dispatch/example/origin_growth.go"
	graph := plantedWritePathGraph(t, map[string]string{
		path: `package example

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

type S struct{ cb func() }

func write() { graphstore.Write(ctx, tx, nil, nil) }
func quiet() {}

func start() *S {
	var s S
	go func() { s.cb() }()
	return &s
}

func h(cb func()) {
	s := start()
	s.cb = cb
}

func both() { h(quiet); h(write) }
func drain() { both() }
`,
		"packages/envoy/internal/dispatch/example/db.go": plantedDatabase("example"),
	})
	both := plantedFunction(t, graph, path, "both")
	drain := plantedFunction(t, graph, path, "drain")
	for _, fn := range []*mapSourceFunction{both, drain} {
		names := calleeNames(fn)
		if !fn.graph {
			t.Errorf("%s.graph = false; calls = %v; typed failures = %v; source failures = %v; want the later h(write) writer", fn.name, names, graph.typed.failures, graph.invocationFailures)
		}
		if !slices.Contains(names, "write") {
			t.Errorf("%s calls %v; want write from the later h(write) origin", fn.name, names)
		}
	}
	if !plantedCallGraphAt(t, graph, drain, "both") {
		t.Error("both() lost the writer after start's shared frame gained the h(write) origin")
	}

	// Observe the existing call: another caller of h would change VTA's inputs.
	var laterCall *ast.CallExpr
	ast.Inspect(both.body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		callee, ok := call.Fun.(*ast.Ident)
		if !ok || callee.Name != "h" || len(call.Args) != 1 {
			return true
		}
		argument, ok := call.Args[0].(*ast.Ident)
		if !ok || argument.Name != "write" {
			return true
		}
		if laterCall != nil {
			t.Fatal("multiple h(write) calls in both")
		}
		laterCall = call
		return true
	})
	if laterCall == nil {
		t.Fatal("no h(write) call in both")
	}
	if !graph.typed.graphAt[laterCall] {
		t.Error("the existing h(write) call lost its graph writer even when resolved as its own root")
	}
}
