package goingapi

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"
)

const schemaDepth = 32

const definitionPrefix = "#/components/schemas/"

func (c Catalogue) definition(ref string) (map[string]any, bool) {
	name, local := strings.CutPrefix(ref, definitionPrefix)
	if !local {
		return nil, false
	}
	raw, held := c.definitions[name]
	if !held {
		return nil, false
	}
	var schema map[string]any
	if json.Unmarshal(raw, &schema) != nil {
		return nil, false
	}
	return schema, true
}

// Schema is the schema at ref, or the schema itself where it names no ref, so a reader of an
// operation's body reads the members it declares.
func (c Catalogue) Schema(schema map[string]any) map[string]any {
	for range schemaDepth {
		ref, named := schema["$ref"].(string)
		if !named {
			return schema
		}
		found, held := c.definition(ref)
		if !held {
			return schema
		}
		schema = found
	}
	return schema
}

func (c Catalogue) check(schema map[string]any, value any, where string, depth int) string {
	if depth > schemaDepth {
		return where + " is nested too deeply to check"
	}
	if ref, named := schema["$ref"].(string); named {
		found, held := c.definition(ref)
		if !held {
			return where + " names a schema this Dispatch does not declare"
		}
		if why := c.check(found, value, where, depth+1); why != "" {
			return why
		}
	}
	if why := c.combined(schema, value, where, depth); why != "" {
		return why
	}
	if types := schemaTypes(schema["type"]); len(types) != 0 && !slices.ContainsFunc(types, func(kind string) bool { return isKind(kind, value) }) {
		return fmt.Sprintf("%s must be %s", where, strings.Join(types, " or "))
	}
	if allowed, enumerated := schema["enum"].([]any); enumerated && !slices.ContainsFunc(allowed, func(option any) bool { return sameJSON(option, value) }) {
		return fmt.Sprintf("%s must be one of %s", where, listed(allowed))
	}
	if fixed, held := schema["const"]; held && !sameJSON(fixed, value) {
		return fmt.Sprintf("%s must be %v", where, fixed)
	}
	switch typed := value.(type) {
	case string:
		return textBounds(schema, typed, where)
	case json.Number:
		return numberBounds(schema, typed, where)
	case float64:
		return numberBounds(schema, json.Number(fmt.Sprint(typed)), where)
	case []any:
		return c.items(schema, typed, where, depth)
	case map[string]any:
		return c.members(schema, typed, where, depth)
	}
	return ""
}

func (c Catalogue) combined(schema map[string]any, value any, where string, depth int) string {
	if all, held := schema["allOf"].([]any); held {
		for _, part := range all {
			if sub, isSchema := part.(map[string]any); isSchema {
				if why := c.check(sub, value, where, depth+1); why != "" {
					return why
				}
			}
		}
	}
	for _, key := range []string{"oneOf", "anyOf"} {
		options, held := schema[key].([]any)
		if !held || len(options) == 0 {
			continue
		}
		first := ""
		matched := false
		for _, option := range options {
			sub, isSchema := option.(map[string]any)
			if !isSchema {
				continue
			}
			why := c.check(sub, value, where, depth+1)
			if why == "" {
				matched = true
				break
			}
			if first == "" {
				first = why
			}
		}
		if !matched {
			return first
		}
	}
	return ""
}

func (c Catalogue) members(schema map[string]any, object map[string]any, where string, depth int) string {
	properties, _ := schema["properties"].(map[string]any)
	if required, held := schema["required"].([]any); held {
		for _, name := range required {
			member, _ := name.(string)
			if _, given := object[member]; member != "" && !given {
				return fmt.Sprintf("%s.%s is required", where, member)
			}
		}
	}
	closed := false
	var extra map[string]any
	switch more := schema["additionalProperties"].(type) {
	case bool:
		closed = !more
	case map[string]any:
		extra = more
	}
	for _, name := range sortedKeys(object) {
		member, declared := properties[name].(map[string]any)
		switch {
		case declared:
			if why := c.check(member, object[name], where+"."+name, depth+1); why != "" {
				return why
			}
		case extra != nil:
			if why := c.check(extra, object[name], where+"."+name, depth+1); why != "" {
				return why
			}
		case closed:
			return fmt.Sprintf("%s.%s is no member this route takes", where, name)
		}
	}
	return ""
}

func (c Catalogue) items(schema map[string]any, list []any, where string, depth int) string {
	if least, held := wholeNumber(schema["minItems"]); held && float64(len(list)) < least {
		return fmt.Sprintf("%s holds at least %v items", where, least)
	}
	if most, held := wholeNumber(schema["maxItems"]); held && float64(len(list)) > most {
		return fmt.Sprintf("%s holds at most %v items", where, most)
	}
	item, held := schema["items"].(map[string]any)
	if !held {
		return ""
	}
	for at, value := range list {
		if why := c.check(item, value, fmt.Sprintf("%s[%d]", where, at), depth+1); why != "" {
			return why
		}
	}
	return ""
}

func textBounds(schema map[string]any, text, where string) string {
	length := float64(utf8.RuneCountInString(text))
	if least, held := wholeNumber(schema["minLength"]); held && length < least {
		return fmt.Sprintf("%s holds at least %v characters", where, least)
	}
	if most, held := wholeNumber(schema["maxLength"]); held && length > most {
		return fmt.Sprintf("%s holds at most %v characters", where, most)
	}
	return ""
}

func numberBounds(schema map[string]any, number json.Number, where string) string {
	value, err := number.Float64()
	if err != nil {
		return where + " is no number"
	}
	if least, held := wholeNumber(schema["minimum"]); held && value < least {
		return fmt.Sprintf("%s is at least %v", where, least)
	}
	if most, held := wholeNumber(schema["maximum"]); held && value > most {
		return fmt.Sprintf("%s is at most %v", where, most)
	}
	return ""
}

func wholeNumber(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case json.Number:
		number, err := typed.Float64()
		return number, err == nil
	}
	return 0, false
}

func schemaTypes(value any) []string {
	switch typed := value.(type) {
	case string:
		return []string{typed}
	case []any:
		var kinds []string
		for _, kind := range typed {
			if name, isText := kind.(string); isText {
				kinds = append(kinds, name)
			}
		}
		return kinds
	}
	return nil
}

func isKind(kind string, value any) bool {
	switch kind {
	case "null":
		return value == nil
	case "boolean":
		_, is := value.(bool)
		return is
	case "string":
		_, is := value.(string)
		return is
	case "object":
		_, is := value.(map[string]any)
		return is
	case "array":
		_, is := value.([]any)
		return is
	case "number":
		_, number := value.(json.Number)
		_, float := value.(float64)
		return number || float
	case "integer":
		var whole float64
		switch typed := value.(type) {
		case json.Number:
			parsed, err := typed.Float64()
			if err != nil {
				return false
			}
			whole = parsed
		case float64:
			whole = typed
		default:
			return false
		}
		return whole == math.Trunc(whole)
	}
	return true
}

func sameJSON(a, b any) bool {
	left, errLeft := json.Marshal(a)
	right, errRight := json.Marshal(b)
	if errLeft != nil || errRight != nil {
		return false
	}
	var x, y any
	if json.Unmarshal(left, &x) != nil || json.Unmarshal(right, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

func listed(options []any) string {
	words := make([]string, len(options))
	for at, option := range options {
		raw, _ := json.Marshal(option)
		words[at] = string(raw)
	}
	return strings.Join(words, ", ")
}

func sortedKeys(object map[string]any) []string {
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func (c Catalogue) undeclared(schemas []map[string]any, value any, where string, depth int) string {
	if depth > schemaDepth {
		return ""
	}
	var leaves []map[string]any
	for _, schema := range schemas {
		leaves = c.leaves(schema, leaves, depth)
	}
	switch typed := value.(type) {
	case map[string]any:
		members, open := map[string][]map[string]any{}, false
		for _, leaf := range leaves {
			properties, _ := leaf["properties"].(map[string]any)
			for name, member := range properties {
				if sub, isSchema := member.(map[string]any); isSchema {
					members[name] = append(members[name], sub)
				}
			}
			open = open || leavesExtras(leaf)
		}
		for _, name := range sortedKeys(typed) {
			options, declared := members[name]
			switch {
			case declared:
				if why := c.undeclared(options, typed[name], where+"."+name, depth+1); why != "" {
					return why
				}
			case !open:
				return fmt.Sprintf("%s.%s is no member this route takes", where, name)
			}
		}
	case []any:
		var items []map[string]any
		for _, leaf := range leaves {
			if item, held := leaf["items"].(map[string]any); held {
				items = append(items, item)
			}
		}
		if len(items) == 0 {
			return ""
		}
		for at, item := range typed {
			if why := c.undeclared(items, item, fmt.Sprintf("%s[%d]", where, at), depth+1); why != "" {
				return why
			}
		}
	}
	return ""
}

func (c Catalogue) leaves(schema map[string]any, into []map[string]any, depth int) []map[string]any {
	if depth > schemaDepth {
		return append(into, map[string]any{})
	}
	composed := false
	if ref, named := schema["$ref"].(string); named {
		composed = true
		found, held := c.definition(ref)
		if !held {
			found = map[string]any{}
		}
		into = c.leaves(found, into, depth+1)
	}
	for _, key := range []string{"allOf", "oneOf", "anyOf"} {
		parts, held := schema[key].([]any)
		if !held {
			continue
		}
		composed = true
		for _, part := range parts {
			if sub, isSchema := part.(map[string]any); isSchema {
				into = c.leaves(sub, into, depth+1)
			}
		}
	}
	if _, members := schema["properties"]; members || !composed {
		into = append(into, schema)
	}
	return into
}

func leavesExtras(schema map[string]any) bool {
	switch more := schema["additionalProperties"].(type) {
	case bool:
		return more
	case map[string]any:
		return true
	}
	if _, members := schema["properties"]; members {
		return false
	}
	types := schemaTypes(schema["type"])
	return len(types) == 0 || slices.Contains(types, "object")
}
