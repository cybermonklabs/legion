package goingapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"
	"strings"
)

// Call is one call of the command bar's dispatch tool: a method and a path of this Dispatch, the
// query it sends, and the JSON body of a write.
type Call struct {
	Method string                 `json:"method"`
	Path   string                 `json:"path"`
	Query  map[string]QueryValues `json:"query,omitempty"`
	Body   map[string]any         `json:"body,omitempty"`
}

// QueryValues are the values a call sends for one query key, in order: one value, or each value
// of a key whose route's schema takes a list. One value is written as a JSON string and several as
// a JSON list of strings, so a call of one value reads as it always has.
type QueryValues []string

// MarshalJSON writes one value as a string and any other count as a list.
func (v QueryValues) MarshalJSON() ([]byte, error) {
	if len(v) == 1 {
		return json.Marshal(v[0])
	}
	return json.Marshal(append([]string{}, v...))
}

// UnmarshalJSON reads a string as one value and a list of strings as each of its values.
func (v *QueryValues) UnmarshalJSON(raw []byte) error {
	var one string
	if raw = bytes.TrimSpace(raw); len(raw) != 0 && raw[0] == '"' {
		if err := json.Unmarshal(raw, &one); err != nil {
			return err
		}
		*v = QueryValues{one}
		return nil
	}
	var each []string
	if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &each) != nil {
		return errors.New("a query value is a string or a list of strings")
	}
	*v = each
	return nil
}

// ParseCall reads one call from the arguments of a dispatch tool call or a plan row. Numbers in
// the body stay as written, so a version or a count is never rounded on its way to the route.
func ParseCall(raw json.RawMessage) (Call, error) {
	var call Call
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&call); err != nil || decoder.Decode(new(any)) != io.EOF {
		return Call{}, errors.New("a dispatch call is one JSON object of method, path, query and body")
	}
	call.Method = strings.ToUpper(call.Method)
	switch {
	case call.Method == "" || !strings.HasPrefix(call.Path, "/"):
		return Call{}, errors.New("a dispatch call names a method and a path of this Dispatch")
	case strings.ContainsAny(call.Path, "?#"):
		return Call{}, errors.New("a dispatch call's path carries no query: send the query of its own")
	}
	return call, nil
}

// Raw is the call as a plan row stores it.
func (c Call) Raw() (json.RawMessage, error) { return json.Marshal(c) }

// Target is the path the call sends, with the operation's default query and the call's own, each
// key kept only where the operation's route declares it, and each value of a key sent in order.
func (c Call) Target(operation Operation) string {
	values := url.Values{}
	takes := func(key string) bool {
		return slices.ContainsFunc(operation.Query, func(parameter Parameter) bool { return parameter.Name == key })
	}
	for key, value := range operation.QueryDefaults {
		if takes(key) {
			values.Set(key, value)
		}
	}
	for key, sent := range c.Query {
		if takes(key) {
			values[key] = slices.Clone(sent)
		}
	}
	if len(values) == 0 {
		return c.Path
	}
	return c.Path + "?" + values.Encode()
}

// Resolve matches the call to the catalogue's operation, and checks its query and its body against
// what that operation declares: a query key sends one value, or more than one where its schema
// takes a list. The answer names what is wrong in words Dispatch writes, never in an upstream's.
func (c Catalogue) Resolve(call Call) (Operation, map[string]string, error) {
	operation, values, held := c.Match(call.Method, call.Path, call.Body)
	if !held {
		return Operation{}, nil, fmt.Errorf("%s %s is no operation of this Dispatch", call.Method, call.Path)
	}
	for key, sent := range call.Query {
		at := slices.IndexFunc(operation.Query, func(parameter Parameter) bool { return parameter.Name == key })
		switch {
		case at < 0:
			return Operation{}, nil, fmt.Errorf("%s takes no query key %q", operation.Name, key)
		case len(sent) == 0:
			return Operation{}, nil, fmt.Errorf("%s: the call gives the query key %q no value", operation.Name, key)
		case len(sent) > 1 && !c.TakesList(operation.Query[at]):
			return Operation{}, nil, fmt.Errorf("%s takes one value of the query key %q, and the call sends it %d times", operation.Name, key, len(sent))
		}
	}
	if !operation.Writes() {
		if len(call.Body) != 0 {
			return Operation{}, nil, fmt.Errorf("%s is a read and takes no body", operation.Name)
		}
		return operation, values, nil
	}
	switch {
	case len(operation.Body) == 0 && len(call.Body) != 0:
		return Operation{}, nil, fmt.Errorf("%s takes no body", operation.Name)
	case len(operation.Body) == 0:
		return operation, values, nil
	case call.Body == nil && !operation.BodyRequired:
		return operation, values, nil
	}
	var schema map[string]any
	if err := json.Unmarshal(operation.Body, &schema); err != nil {
		return Operation{}, nil, fmt.Errorf("the body schema of %s does not read", operation.Name)
	}
	checked := make(map[string]any, len(call.Body))
	for member, value := range call.Body {
		checked[member] = value
	}
	declared, _ := c.Schema(schema)["properties"].(map[string]any)
	for member := range operation.Picks {
		if _, own := declared[member]; !own {
			delete(checked, member)
		}
	}
	var body any = checked
	if why := c.check(schema, body, "body", 0); why != "" {
		return Operation{}, nil, fmt.Errorf("%s: %s", operation.Name, why)
	}
	if why := c.undeclared([]map[string]any{schema}, body, "body", 0); why != "" {
		return Operation{}, nil, fmt.Errorf("%s: %s", operation.Name, why)
	}
	for _, member := range slices.Sorted(maps.Keys(operation.Since.Sends)) {
		if _, given := call.Body[member]; given {
			return Operation{}, nil, fmt.Errorf("%s: body.%s is no member a plan gives: the write sends the one its row shows", operation.Name, member)
		}
	}
	for _, member := range operation.Needs {
		if _, named := call.Body[member]; !named {
			return Operation{}, nil, fmt.Errorf("%s: body.%s is required", operation.Name, member)
		}
	}
	return operation, values, nil
}
