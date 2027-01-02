//go:build testhooks

package goingtools

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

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

// LeftOutWritesV2 returns the rows of the tools that the legacy table no longer binds because each
// route's Going.LeftOut declaration leaves it out of the going catalogue (api/going's
// GoingToolsLeftOut), and whose routes the write tests still send by those tools. Do not modify the
// table or its rows.
func LeftOutWritesV2() map[string][]Route { return leftOutRoutesV2 }

var leftOutRoutesV2 = map[string][]Route{
	"dispatch_edit_comment": {{
		Method: http.MethodPatch, Pattern: "/api/v2/comments/{id}",
		Path: map[string]string{"id": "comment"},
	}},
	"dispatch_artifact_restore": {{
		Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/restores",
		Path:    map[string]string{"id": "artifact"},
		Members: map[string]Member{"issue": pathNamed, "project": pathNamed},
	}},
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
