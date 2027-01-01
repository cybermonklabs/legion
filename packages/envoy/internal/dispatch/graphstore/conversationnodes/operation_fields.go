package conversationnodes

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/swaggest/jsonschema-go"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody/lineending"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func nodeText(words string) (string, error) {
	words = lineending.ToLF(words)
	if strings.TrimSpace(words) == "" {
		return "", refuse(apicode.NodeOperationInput, "a requirement or a check needs text that is not blank")
	}
	return words, nil
}

func checkFields(kind string, supplied, held map[string]string, create bool) (map[string]string, error) {
	if kind != graphstore.KindCheck {
		if len(supplied) > 0 {
			return nil, refuse(apicode.NodeOperationInput, "only a check takes fields")
		}
		return nil, nil
	}
	attributes, _ := pmdoc.BlockTypeAttributes(graphstore.KindCheck)
	fields := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(supplied)) {
		value := supplied[name]
		attribute, known := attributes.Lookup(name)
		if !known || name == "serves" || attribute.Server {
			return nil, refuse(apicode.NodeOperationInput, "a check takes no field %q: its fields are %s", name, strings.Join(FieldNames(), ", "))
		}
		switch {
		case value == "":
		case attribute.Kind == "enum" && !slices.Contains(attribute.Choices, value):
			return nil, refuse(apicode.InvalidAttributeValue, "the check field %s takes %s, not %q", name, strings.Join(attribute.Choices, ", "), value)
		case attribute.Kind == "bool" && value != "true" && value != "false":
			return nil, refuse(apicode.InvalidAttributeValue, "the check field %s takes true or false, not %q", name, value)
		}
		fields[name] = lineending.ToLF(value)
	}
	value := func(name string) string {
		if set, given := fields[name]; given {
			return set
		}
		return held[name]
	}
	if create && fields["when"] == "" {
		fields["when"] = "before_merge"
	}
	if !create && value("when") == "" {
		return nil, refuse(apicode.NodeOperationInput, "a check keeps its when: set it to before_merge, after_merge or default_branch")
	}
	if value("when") == "before_merge" && strings.TrimSpace(value("negative_control")) == "" {
		return nil, refuse(apicode.NegativeControlRequired, "a before_merge check needs a negative_control: how its run is shown able to fail")
	}
	return fields, nil
}

// FieldNames is the fields a check takes, in the order the check block declares them: every
// attribute of the check block but serves, which a check states by its serves tuples.
func FieldNames() []string {
	attributes, _ := pmdoc.BlockTypeAttributes(graphstore.KindCheck)
	var names []string
	for _, attribute := range attributes {
		if attribute.Name != "serves" && !attribute.Server {
			names = append(names, attribute.Name)
		}
	}
	return names
}

// PrepareJSONSchema names, in the API's schema, the fields a check takes: the check block's own
// declaration (FieldNames), which is what checkFields holds a write to. A client reads there which
// names it may send, and no other name.
func (NodeOperation) PrepareJSONSchema(schema *jsonschema.Schema) error {
	fields := (&jsonschema.Schema{}).WithType(jsonschema.Object.Type())
	for _, name := range FieldNames() {
		field := (&jsonschema.Schema{}).WithType(jsonschema.String.Type())
		fields.WithPropertiesItem(name, field.ToSchemaOrBool())
	}
	none := false
	fields.WithAdditionalProperties(jsonschema.SchemaOrBool{TypeBoolean: &none})
	schema.Properties["fields"] = fields.ToSchemaOrBool()
	return nil
}

func currentValues(ctx context.Context, q store.Queryer, key nodeKey) (map[string]string, error) {
	rows, err := q.Query(ctx, graphstore.CurrentValuesSQL, key.kind, key.id)
	if err != nil {
		return nil, fmt.Errorf("read the values of %s %s: %w", key.kind, key.id, err)
	}
	values := map[string]string{}
	var name, value string
	if _, err := pgx.ForEachRow(rows, []any{&name, &value}, func() error {
		values[name] = value
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the values of %s %s: %w", key.kind, key.id, err)
	}
	return values, nil
}
