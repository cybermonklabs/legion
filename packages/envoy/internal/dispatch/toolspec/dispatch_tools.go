package toolspec

import (
	"cmp"
	"encoding/json"
	"slices"
)

type ToolFieldKind string

const (
	ToolFieldString  ToolFieldKind = "string"
	ToolFieldNumber  ToolFieldKind = "number"
	ToolFieldBoolean ToolFieldKind = "boolean"
	ToolFieldEnum    ToolFieldKind = "enum"
	ToolFieldArray   ToolFieldKind = "array"
	ToolFieldObject  ToolFieldKind = "object"
	ToolFieldAny     ToolFieldKind = "any"
)

type ToolField struct {
	Name        string        `json:"name,omitempty"`
	Kind        ToolFieldKind `json:"kind"`
	Required    bool          `json:"required,omitempty"`
	Nullable    bool          `json:"nullable,omitempty"`
	Description string        `json:"description,omitempty"`
	Values      []string      `json:"values,omitempty"`
	Min         *float64      `json:"min,omitempty"`
	Max         *float64      `json:"max,omitempty"`
	Item        *ToolField    `json:"item,omitempty"`
	Fields      []ToolField   `json:"fields,omitempty"`
}

type DispatchTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Arguments   []ToolField     `json:"arguments"`
	Example     json.RawMessage `json:"example"`
	Nearest     *ToolNearest    `json:"-"`
	Replaces    string          `json:"-"`
	Until       *ToolEnd        `json:"-"`
}

// ToolNearest names the existing tool that is nearest to a new one, and says why that one cannot do its job.
type ToolNearest struct {
	Name, Why string
}

// ToolEnd says what ends a temporary tool, and names the issue that deletes it.
type ToolEnd struct {
	Ends, DeletedBy string
}

// DispatchTools is every dispatch tool, by the order each one declares, then by name: the order
// dispatch-tools.ts states them in. Each generated file declares its own tool, and init sorts them,
// since Go runs init after every package-level variable is set, whatever the order of the files.
var DispatchTools []DispatchTool

type declaredTool struct {
	order int
	tool  DispatchTool
}

var declaredTools []declaredTool

func declareTool(order int, tool DispatchTool) bool {
	declaredTools = append(declaredTools, declaredTool{order: order, tool: tool})
	return true
}

func init() {
	slices.SortFunc(declaredTools, func(left, right declaredTool) int {
		return cmp.Or(cmp.Compare(left.order, right.order), cmp.Compare(left.tool.Name, right.tool.Name))
	})
	DispatchTools = make([]DispatchTool, len(declaredTools))
	for i, declared := range declaredTools {
		DispatchTools[i] = declared.tool
	}
}
