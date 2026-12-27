package program

import (
	"go/ast"
	"go/types"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// TextCallGraph holds one recorded TextCall and its argument subtrees. Nodes contains each
// distinct subtree once; TextRef values in Text and Nodes index Nodes, with a node referring
// only to earlier nodes. The pool belongs to this call alone and is not expanded on import.
// Literal binding precedes compaction, and consumers retain the pool of each argument's caller.
type TextCallGraph struct {
	Text
	Nodes []Text
}

// ResolveText reads a logical text node from its recorded call's pool. A reference has no
// traversal cost or call depth of its own; each occurrence still reads the referenced subtree.
// A TextRef requires its owning TextCallGraph's Nodes and a valid node index.
func ResolveText(text Text, nodes []Text) Text {
	if text.Kind == TextRef {
		return nodes[text.Value]
	}
	return text
}

type callNodeKey struct {
	kind                    TextKind
	name                    string
	value, result, of, when int
}

type callEdgeKey struct {
	node, next int
}

type callGuardKey struct {
	guard TextGuard
	next  int
}

func compactTextCall(text Text) TextCallGraph {
	call := TextCallGraph{Text: text}
	nodes := map[callNodeKey]int{}
	edges := map[callEdgeKey]int{}
	edgeValues := []callEdgeKey{{}}
	guards := map[callGuardKey]int{}
	var intern func(Text) int
	intern = func(text Text) int {
		of := 0
		for index := len(text.Of) - 1; index >= 0; index-- {
			node := intern(text.Of[index])
			edge := callEdgeKey{node: node, next: of}
			if _, found := edges[edge]; !found {
				edges[edge] = len(edgeValues)
				edgeValues = append(edgeValues, edge)
			}
			of = edges[edge]
		}
		when := 0
		for index := len(text.When) - 1; index >= 0; index-- {
			guard := callGuardKey{guard: text.When[index], next: when}
			if _, found := guards[guard]; !found {
				guards[guard] = len(guards) + 1
			}
			when = guards[guard]
		}
		key := callNodeKey{kind: text.Kind, name: text.Name, value: text.Value, result: text.Result, of: of, when: when}
		if node, found := nodes[key]; found {
			return node
		}
		if text.Of != nil {
			text.Of = make([]Text, len(text.Of))
			for index, next := 0, of; next != 0; index++ {
				edge := edgeValues[next]
				text.Of[index] = Text{Kind: TextRef, Value: edge.node}
				next = edge.next
			}
		}
		node := len(call.Nodes)
		call.Nodes = append(call.Nodes, text)
		nodes[key] = node
		return node
	}
	if text.Of != nil {
		call.Of = make([]Text, len(text.Of))
		for index, operand := range text.Of {
			call.Of[index] = Text{Kind: TextRef, Value: intern(operand)}
		}
	}
	return call
}

// TextCalls is each call of the body of a function of the module that has a string or an integer
// parameter, with argument subtrees shared only within that recorded call. A call its function
// literals make reads what they capture in the body, and their own parameters as unread text.
func (s *Sink) TextCalls() []TextCallGraph {
	var calls []TextCallGraph
	s.textCalls(nil, func(text Text) { calls = append(calls, compactTextCall(text)) })
	return calls
}

func (s *Sink) textCalls(bind func(Text) Text, record func(Text)) {
	ast.Inspect(s.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			s.literalSink(x).textCalls(func(text Text) Text {
				text = s.bindLiteralText(x, text)
				if bind != nil {
					text = bind(text)
				}
				return text
			}, record)
			return false
		case *ast.CallExpr:
			fn := calledFunc(s.info, x)
			if fn == nil || fn.Pkg() == nil || !report.InModule(fn.Pkg().Path()) || !textParameters(fn.Signature()) {
				return true
			}
			if called := s.callText(x, map[*types.Var]bool{}); called.Kind == TextCall {
				if bind != nil {
					called = bind(called)
				}
				record(called)
			}
		}
		return true
	})
}
