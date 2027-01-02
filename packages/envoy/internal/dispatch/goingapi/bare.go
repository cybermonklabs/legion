package goingapi

import (
	"bytes"
	"encoding/json"
	"regexp"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
)

var wordlessFormats = []string{"date", "date-time", "email", "uuid"}

var projectKeyShape = regexp.MustCompile(contracts.ProjectKeyPattern)

// Bare is the call with every string of its query and its body replaced by hidden, except a string
// that the operation's own schema or declaration makes a key, an id or one of a fixed set: a body
// member the arm picks or that Records or People names, the project a KeptMade route makes its
// issue in where the value has the shape of a project's key, a value the schema fixes with an enum
// or a const or gives a format that holds no words (a date, a time, an email or a uuid), a query
// value the schema makes no text, and a reference to an earlier row's record. The place of a string
// decides, never its member's name: a member the schema does not declare holds words wherever it
// stands. The method and the path stay, since the path names the records the row shows as its
// item. A call the catalogue does not hold keeps no string of its query or its body.
func (c Catalogue) Bare(call Call, hidden string) Call {
	operation, _, _ := c.Match(call.Method, call.Path, call.Body)
	bare := Call{Method: call.Method, Path: call.Path}
	if call.Query != nil {
		bare.Query = make(map[string]QueryValues, len(call.Query))
		for key, sent := range call.Query {
			kept := make(QueryValues, len(sent))
			for at, value := range sent {
				kept[at] = c.BareQuery(operation, key, value, hidden)
			}
			bare.Query[key] = kept
		}
	}
	if call.Body != nil {
		bare.Body = c.bareBody(operation, call.Body, hidden)
	}
	return bare
}

// BareObject is a JSON object of the operation's body members, such as what a row shows before
// and after its change, with each string Bare would hide replaced by hidden. A value that is no
// object keeps no string; an empty value stays empty, and one that is no JSON becomes nil.
func (c Catalogue) BareObject(operation Operation, raw json.RawMessage, hidden string) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		return nil
	}
	if members, isObject := value.(map[string]any); isObject {
		value = c.bareBody(operation, members, hidden)
	} else {
		value = c.bare(nil, value, hidden, 0)
	}
	kept, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	return kept
}

// BareQuery is the value of one query key without its words: kept where the operation's schema
// for the key takes no text or fixes it, hidden otherwise.
func (c Catalogue) BareQuery(operation Operation, key, value, hidden string) string {
	var schemas []map[string]any
	for _, parameter := range operation.Query {
		var schema map[string]any
		if parameter.Name == key && json.Unmarshal(parameter.Schema, &schema) == nil && schema != nil {
			schemas = append(schemas, schema)
		}
	}
	var leaves []map[string]any
	for _, schema := range schemas {
		leaves = c.leaves(schema, leaves, 0)
	}
	if len(leaves) != 0 && !slices.ContainsFunc(leaves, takesText) || fixedText(leaves) {
		return value
	}
	return hidden
}

// BareValue is one value of a row without its words, judged where it goes as Bare judges it. A
// path value stays, as the path does; what a read calls the value's record is words.
func (c Catalogue) BareValue(operation Operation, value Value, hidden string) Value {
	if value.Shown != "" {
		value.Shown = hidden
	}
	switch value.In {
	case "path":
		return value
	case "query":
		var text string
		if json.Unmarshal(value.Value, &text) == nil {
			value.Value, _ = json.Marshal(c.BareQuery(operation, value.Name, text, hidden))
		}
		return value
	}
	var held any
	decoder := json.NewDecoder(bytes.NewReader(value.Value))
	decoder.UseNumber()
	if decoder.Decode(&held) != nil {
		value.Value = nil
		return value
	}
	if value.In == "body" {
		member := operation.Member(value.Name)
		held = c.bareMembers(operation, map[string]any{member: held}, hidden)[member]
	} else {
		held = c.bare(nil, held, hidden, 0)
	}
	value.Value, _ = json.Marshal(held)
	return value
}

func (c Catalogue) bareBody(operation Operation, body map[string]any, hidden string) map[string]any {
	if inner, object := body[operation.Within].(map[string]any); operation.Within != "" && object {
		return map[string]any{operation.Within: c.bareMembers(operation, inner, hidden)}
	}
	return c.bareMembers(operation, body, hidden)
}

func (c Catalogue) bareMembers(operation Operation, body map[string]any, hidden string) map[string]any {
	var schemas []map[string]any
	var schema map[string]any
	if json.Unmarshal(operation.Body, &schema) == nil && schema != nil {
		schemas = append(schemas, schema)
	}
	bare, _ := c.bare(schemas, body, hidden, 0).(map[string]any)
	for name, value := range body {
		if operation.namesRecord(name) || operation.madeIn(name, value) {
			bare[name] = value
		}
	}
	return bare
}

func (o Operation) namesRecord(member string) bool {
	_, picked := o.Picks[member]
	_, record := o.Records[member]
	return picked || record || slices.Contains(o.People, member)
}

func (o Operation) madeIn(member string, value any) bool {
	key, _ := value.(string)
	return o.Kept == KeptMade && member == KeptMadeProject && projectKeyShape.MatchString(key)
}

func (c Catalogue) bare(schemas []map[string]any, value any, hidden string, depth int) any {
	var leaves []map[string]any
	if depth <= schemaDepth {
		for _, schema := range schemas {
			leaves = c.leaves(schema, leaves, depth)
		}
	}
	switch typed := value.(type) {
	case string:
		if _, shaped := symbolic(typed); shaped || fixedText(leaves) {
			return typed
		}
		return hidden
	case []any:
		var items []map[string]any
		for _, leaf := range leaves {
			if item, held := leaf["items"].(map[string]any); held {
				items = append(items, item)
			}
		}
		bare := make([]any, len(typed))
		for at, item := range typed {
			bare[at] = c.bare(items, item, hidden, depth+1)
		}
		return bare
	case map[string]any:
		bare := make(map[string]any, len(typed))
		for name, member := range typed {
			var places []map[string]any
			for _, leaf := range leaves {
				properties, _ := leaf["properties"].(map[string]any)
				if declared, held := properties[name].(map[string]any); held {
					places = append(places, declared)
				} else if extra, held := leaf["additionalProperties"].(map[string]any); held {
					places = append(places, extra)
				}
			}
			bare[name] = c.bare(places, member, hidden, depth+1)
		}
		return bare
	}
	return value
}

func takesText(leaf map[string]any) bool {
	types := schemaTypes(leaf["type"])
	return len(types) == 0 || slices.Contains(types, "string")
}

func fixedText(leaves []map[string]any) bool {
	texts := 0
	for _, leaf := range leaves {
		if !takesText(leaf) {
			continue
		}
		texts++
		_, constant := leaf["const"]
		_, listed := leaf["enum"].([]any)
		format, _ := leaf["format"].(string)
		if !constant && !listed && !slices.Contains(wordlessFormats, format) {
			return false
		}
	}
	return texts != 0
}
