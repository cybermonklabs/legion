package routing

import (
	"reflect"
	"slices"

	"github.com/danielgtaylor/huma/v2"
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

// SessionParameter is the parameter the document states last for each route that takes session.
func SessionParameter() *huma.Param {
	return &huma.Param{
		Name: "session", In: "query", Schema: &huma.Schema{Type: huma.TypeString},
		Description: "the session the caller's credential acts for, where that " +
			"credential proved none; a credential that proved a session is refused a parameter naming " +
			"another (403 ACTOR_SESSION_MISMATCH)",
	}
}

// QueryParameters are the parameters the document states for the keys of query on a route with
// these list bounds, in the order of the query's struct. Each is made from the field the decoder
// parses the key with, so the document states what the decoder reads.
func QueryParameters(query QuerySchema, bounds ListBounds) []*huma.Param {
	fields := slices.Clone(query.Fields)
	slices.SortFunc(fields, func(left, right QueryField) int { return slices.Compare(left.Index, right.Index) })
	parameters := make([]*huma.Param, len(fields))
	for index, field := range fields {
		parameter := &huma.Param{Name: field.Key, In: "query", Required: field.Required, Schema: queryFieldSchema(field, bounds)}
		if field.Comma {
			parameter.Extensions = map[string]any{"x-comma-list": true}
		}
		if field.Kind == QueryLimit && query.Rendering != nil {
			parameter.Description = IncludedPageText(bounds, query.Rendering.Renders) + RendersEachRowText(query.Rendering.Renders) + "."
		}
		parameters[index] = parameter
	}
	return parameters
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
