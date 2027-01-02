package routing

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// PathParameters are the parameters the document states for pattern's path values, in its order.
func PathParameters(pattern string) []*huma.Param {
	names := PatternWildcards(pattern)
	parameters := make([]*huma.Param, len(names))
	for index, name := range names {
		parameters[index] = &huma.Param{Name: name, In: "path", Required: true, Schema: &huma.Schema{Type: huma.TypeString}}
	}
	return parameters
}

// KeyedWriteParameters are the headers the document states, after the query, for an /api/v2 write
// that keeps its answer under a request key. required says that the route refuses a write without
// the key (Policy.RequiresRequestKey).
func KeyedWriteParameters(required bool) []*huma.Param {
	key := strings.TrimSuffix(strings.TrimPrefix(contracts.IdempotencyKeyPattern, "^"), "$")
	use := "Required with invocation headers; otherwise optional."
	if required {
		use = "This route refuses a write without it."
	}
	least, most, digest := 1, contracts.IdempotencyKeyMax, 64
	return []*huma.Param{
		{
			Name: contracts.IdempotencyKeyHeader, In: "header", Required: required,
			Description: "Send once as a bare key or an RFC 9651 String. Quoted and bare spellings name " +
				"the same logical key; replies echo this request's spelling. With invocation headers " +
				"it is a step key, separate from plain keys. " + use,
			Schema: &huma.Schema{Type: huma.TypeString, Pattern: `^[ \t]*(?:` + key + `|"` + key + `")[ \t]*$`},
		},
		{
			Name: contracts.DispatchInvocationIDHeader, In: "header",
			Description: "Opaque, case-sensitive invocation id in the key alphabet. Send once together with " +
				contracts.DispatchInvocationDigestHeader + " and a valid " + contracts.IdempotencyKeyHeader +
				". Omit both invocation headers for a plain keyed write.",
			Schema: &huma.Schema{Type: huma.TypeString, MinLength: &least, MaxLength: &most, Pattern: contracts.IdempotencyKeyPattern},
		},
		{
			Name: contracts.DispatchInvocationDigestHeader, In: "header",
			Description: "The caller's SHA-256 of the invocation's inputs: exactly 64 ASCII hexadecimal digits, " +
				"compared byte-for-byte including case. Send once together with " + contracts.DispatchInvocationIDHeader +
				" and a valid " + contracts.IdempotencyKeyHeader +
				". A different digest for the same live invocation is 422 KEY_REUSED and runs nothing.",
			Schema: &huma.Schema{Type: huma.TypeString, Pattern: "^[0-9A-Fa-f]{64}$", MaxLength: &digest},
		},
	}
}

// SessionParameter is the parameter the document states last for each route that takes session.
// extensions are those of the route's operation: its description names the refusal of another session
// unless the codes that the operation lists leave that refusal out.
func SessionParameter(extensions map[string]any) *huma.Param {
	description := "the session the caller's credential acts for, where that credential proved none"
	codes, lists := extensions["x-refusal-codes"].(map[string]any)
	if _, refuses := codes[apicode.ActorSessionMismatch.Name()]; refuses || !lists {
		description += "; a credential that proved a session is refused a parameter naming another (403 ACTOR_SESSION_MISMATCH)"
	}
	return &huma.Param{Name: "session", In: "query", Schema: &huma.Schema{Type: huma.TypeString}, Description: description}
}

// QueryParameters are the parameters the document states for the keys of query on a route with
// these list bounds, in the order of the query's struct. Each is made from the field the decoder
// parses the key with, so the document states what the decoder reads, and describes the key by the
// field's doc tag.
func QueryParameters(query QuerySchema, bounds ListBounds) []*huma.Param {
	fields := slices.Clone(query.Fields)
	slices.SortFunc(fields, func(left, right QueryField) int { return slices.Compare(left.Index, right.Index) })
	parameters := make([]*huma.Param, len(fields))
	for index, field := range fields {
		parameter := &huma.Param{Name: field.Key, In: "query", Description: field.Doc, Required: field.Required, Schema: queryFieldSchema(field, bounds)}
		if field.Comma {
			parameter.Extensions = map[string]any{"x-comma-list": true}
		}
		if field.Kind == QueryLimit && query.Rendering != nil {
			page := IncludedPageText(bounds, query.Rendering.Renders) + RendersEachRowText(query.Rendering.Renders) + "."
			parameter.Description = strings.TrimSpace(field.Doc + " " + page)
		}
		parameters[index] = parameter
	}
	return parameters
}

// UndecodedQueryParameters are the parameters the document states for the query of an operation
// that the decoder does not read, one for each field of the struct params: Huma's schema of the
// field, with the bounds of its min and max tags and without the null and the integer width, which
// no query value has. Only an integer field may carry min, max or default, since the module's own
// reader applies them and the document can state no other kind of bound for it.
func UndecodedQueryParameters(registry huma.Registry, params any) ([]*huma.Param, error) {
	structure := reflect.TypeOf(params)
	if structure.Kind() != reflect.Struct {
		return nil, fmt.Errorf("query parameters of %T are not a struct", params)
	}
	parameters := make([]*huma.Param, 0, structure.NumField())
	for field := range structure.Fields() {
		key, tagged := field.Tag.Lookup("query")
		if !tagged {
			return nil, fmt.Errorf("%s.%s carries no query tag", structure.Name(), field.Name)
		}
		schema := huma.SchemaFromField(registry, field, structure.Name()+field.Name)
		schema.Nullable = false
		if schema.Type == huma.TypeInteger {
			schema.Format = ""
		}
		if raw, tagged := field.Tag.Lookup("default"); tagged && schema.Type != huma.TypeInteger {
			return nil, fmt.Errorf("%s.%s: default:%q requires an integer field", structure.Name(), field.Name, raw)
		}
		for tag, into := range map[string]**float64{"min": &schema.Minimum, "max": &schema.Maximum} {
			raw, tagged := field.Tag.Lookup(tag)
			if !tagged {
				continue
			}
			bound, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || schema.Type != huma.TypeInteger {
				return nil, fmt.Errorf("%s.%s: %s:%q requires an integer field and value", structure.Name(), field.Name, tag, raw)
			}
			*into = schemaBound(bound)
		}
		parameters = append(parameters, &huma.Param{Name: key, In: "query", Required: field.Tag.Get("required") == "true", Schema: schema})
	}
	return parameters, nil
}

func queryFieldSchema(field QueryField, bounds ListBounds) *huma.Schema {
	switch field.Kind {
	case QueryLimit:
		least, fallback, most := bounds.Limits()
		schema := &huma.Schema{Type: huma.TypeInteger, Minimum: schemaBound(int64(least))}
		if !bounds.Whole {
			schema.Maximum, schema.Default = schemaBound(int64(most)), fallback
		}
		return schema
	case QueryOffset:
		return &huma.Schema{Type: huma.TypeInteger, Minimum: schemaBound(0), Default: 0}
	case QuerySortValue:
		values := make([]any, 0, 2*len(field.Enum))
		for _, sortable := range field.Enum {
			values = append(values, sortable, "-"+sortable)
		}
		order := field.Fallback.Interface().(QuerySort)
		fallback := order.Field
		if order.Descending {
			fallback = "-" + fallback
		}
		return &huma.Schema{Type: huma.TypeString, Enum: values, Default: fallback}
	}
	scalar := queryScalarSchema(field)
	switch field.Kind {
	case QueryList:
		return &huma.Schema{Type: huma.TypeArray, Items: scalar}
	case QueryFilterValue:
		return &huma.Schema{AnyOf: []*huma.Schema{scalar, {Const: QueryNone}}}
	case QueryOne:
		if field.HasFallback {
			scalar.Default = field.Fallback.Interface()
		}
	}
	return scalar
}

func queryScalarSchema(field QueryField) *huma.Schema {
	switch {
	case field.Scalar == TimeType():
		return &huma.Schema{Type: huma.TypeString, Format: "date-time"}
	case field.Scalar.Kind() == reflect.String:
		schema := &huma.Schema{Type: huma.TypeString}
		for _, value := range field.Enum {
			schema.Enum = append(schema.Enum, value)
		}
		return schema
	case field.Scalar.Kind() == reflect.Bool:
		return &huma.Schema{Type: huma.TypeBoolean}
	}
	schema := &huma.Schema{Type: huma.TypeInteger}
	if field.Min != nil {
		schema.Minimum = schemaBound(*field.Min)
	}
	if field.Max != nil {
		schema.Maximum = schemaBound(*field.Max)
	}
	return schema
}

func schemaBound(value int64) *float64 {
	bound := float64(value)
	return &bound
}
