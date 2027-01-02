package toolspec

import "encoding/json"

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
	InputSchema json.RawMessage `json:"-"`
	Example     json.RawMessage `json:"example"`
}

type dispatchToolEntry struct {
	next *dispatchToolEntry
	tool DispatchTool
}

func collectDispatchTools(first *dispatchToolEntry) []DispatchTool {
	count := 0
	for entry := first; entry != nil; entry = entry.next {
		count++
	}
	tools := make([]DispatchTool, count)
	for i, entry := 0, first; entry != nil; i, entry = i+1, entry.next {
		tools[i] = entry.tool
	}
	return tools
}
