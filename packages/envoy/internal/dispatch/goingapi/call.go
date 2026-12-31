package goingapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
)

// Call is one call of the command bar's dispatch tool: a method and a path of this Dispatch, the
// query it sends, and the JSON body of a write.
type Call struct {
	Method string            `json:"method"`
	Path   string            `json:"path"`
	Query  map[string]string `json:"query,omitempty"`
	Body   map[string]any    `json:"body,omitempty"`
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
// key kept only where the operation's route declares it.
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
	for key, value := range c.Query {
		if takes(key) {
			values.Set(key, value)
		}
	}
	if len(values) == 0 {
		return c.Path
	}
	return c.Path + "?" + values.Encode()
}

// Resolve matches the call to the catalogue's operation, and checks its body against the schema
// that operation declares. The answer names what is wrong in words Dispatch writes, never in an
// upstream's.
func (c Catalogue) Resolve(call Call) (Operation, map[string]string, error) {
	operation, values, held := c.Match(call.Method, call.Path, call.Body)
	if !held {
		return Operation{}, nil, fmt.Errorf("%s %s is no operation of this Dispatch", call.Method, call.Path)
	}
	for key := range call.Query {
		if !slices.ContainsFunc(operation.Query, func(parameter Parameter) bool { return parameter.Name == key }) {
			return Operation{}, nil, fmt.Errorf("%s takes no query key %q", operation.Name, key)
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
	for _, member := range operation.Needs {
		if _, named := call.Body[member]; !named {
			return Operation{}, nil, fmt.Errorf("%s: body.%s is required", operation.Name, member)
		}
	}
	return operation, values, nil
}
