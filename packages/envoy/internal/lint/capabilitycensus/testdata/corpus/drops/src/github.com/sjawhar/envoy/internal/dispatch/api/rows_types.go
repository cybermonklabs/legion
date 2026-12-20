package api

import (
	"go/ast"
	"go/token"
)

// A value of an interface type that error is not assignable to holds no error.

// lastNode is the last node a count read.
var lastNode ast.Node

// corpus: drops/admitted-interface-holding-no-error
func countNode(text string) int {
	count, err := parseCount(text)
	if err != nil {
		return 0
	}
	lastNode = &ast.BasicLit{Kind: token.INT, Value: text}
	return count
}
