// Package goingtools describes Dispatch tools without granting access to any route.
package goingtools

import (
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

// CallerSession binds a route placeholder to the caller's session, not a tool argument.
const CallerSession = "@session"

// Route describes one installed API route a tool can call. API owns translation and admission.
type Route struct {
	Method     string
	Pattern    string
	Path       map[string]string
	Relations  []string
	UndoRoutes []string
}

// Tool pairs the generated specification with the routes this registry binds to it.
// Treat the specification and routes as read-only.
type Tool struct {
	Spec   toolspec.DispatchTool
	Routes []Route
	Class  WriteClass
	Undo   UndoKind
	Event  string
}

// Lookup returns a bound write tool.
func Lookup(name string) (Tool, bool) {
	index, found := specIndex[name]
	if !found {
		return Tool{}, false
	}
	spec := toolspec.DispatchTools[index]
	if write, bound := fieldWrites[name]; bound {
		return write.tool(spec), true
	}
	return Tool{}, false
}

var specIndex = func() map[string]int {
	index := make(map[string]int, len(toolspec.DispatchTools))
	for i, spec := range toolspec.DispatchTools {
		index[spec.Name] = i
	}
	return index
}()
