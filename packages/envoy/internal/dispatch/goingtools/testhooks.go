//go:build testhooks

package goingtools

import "github.com/sjawhar/envoy/internal/dispatch/toolspec"

// Lookup returns a bound tool.
func Lookup(name string) (Tool, bool) {
	index, found := specIndex[name]
	if !found {
		return Tool{}, false
	}
	spec := toolspec.DispatchTools[index]
	if write, bound := fieldWrites[name]; bound {
		return write.tool(spec), true
	}
	if rows, bound := writeRoutesV2[name]; bound {
		return Tool{Spec: spec, Routes: rows}, true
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

func (write fieldWrite) tool(spec toolspec.DispatchTool) Tool {
	return Tool{Spec: spec, Routes: write.routes, Class: write.class}
}
