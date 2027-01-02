package routing

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// decoderQuery is the query of the input in the decoder's own form (CompileQuery), in the order of
// keys. Huma splits a list at its commas unless it has explode, and the decoder does so only where the tag
// says comma. A page's bounds stand in the policy for the decoder (ListBounds), and in the type for Huma.
func (shape *inputShape) decoderQuery(byModule bool) (reflect.Type, error) {
	if len(shape.keys) == 0 {
		return nil, nil
	}
	fields, names := make([]reflect.StructField, len(shape.keys)), map[string]bool{}
	for position, key := range shape.keys {
		given, typ := key.field.Tag, key.field.Type
		tags := []string{"query", key.name}
		if typ.Kind() == reflect.Slice && !key.explode && !byModule {
			tags[1] += ",comma"
		}
		switch {
		case byModule:
		case key.name == "limit" || key.name == "offset":
			tags = append(tags, "default", "")
		case key.name == "sort" && typ.Kind() == reflect.String:
			values := strings.Split(given.Get("enum"), ",")
			sortable := sortNames(values)
			for _, name := range sortable {
				if !slices.Contains(values, name) || !slices.Contains(values, "-"+name) {
					return nil, fmt.Errorf("its sort lists %q: its enum tag names each order twice, as name and as -name, since a list is read in both directions", values)
				}
			}
			typ, tags = querySortType(), append(tags, "enum", strings.Join(sortable, ","))
		default:
			// The order is fixed, since the type of two structs is one only where their tags are.
			for _, bound := range [][2]string{{"minimum", "min"}, {"maximum", "max"}} {
				if stated, bounded := given.Lookup(bound[0]); bounded {
					tags = append(tags, bound[1], stated)
				}
			}
		}
		name := key.field.Name
		if names[name] {
			name += strconv.Itoa(position)
		}
		names[name] = true
		// A tag is looked up by its first place, so these stand before the field's own.
		var tag strings.Builder
		for index := 0; index < len(tags); index += 2 {
			fmt.Fprintf(&tag, "%s:%q ", tags[index], tags[index+1])
		}
		fields[position] = reflect.StructField{Name: name, Type: typ, Tag: reflect.StructTag(tag.String()) + given}
	}
	return reflect.StructOf(fields), nil
}

func sortNames(values []string) []string {
	var names []string
	for _, name := range values {
		if name = strings.TrimPrefix(name, "-"); !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// fill gives input what the chain's decoder read of the request.
func (shape inputShape) fill(input reflect.Value, request *Request) error {
	shape.chain(input, request)
	for _, value := range shape.path {
		input.FieldByIndex(value.index).SetString(request.PathValue(value.name))
	}
	for _, header := range shape.headers {
		given := request.Headers.Values(header.name)
		if len(given) == 0 {
			continue
		}
		into := input.FieldByIndex(header.index)
		if optional, ok := into.Addr().Interface().(optionalParameter); ok {
			set, value := optional.optionalParts()
			*set, into = true, value
		}
		into.SetString(given[0])
	}
	if request.Query != nil {
		read := reflect.ValueOf(request.Query)
		if read.Type() != shape.query {
			panic(fmt.Sprintf("the decoder read a query of %s, and the operation's is %s", read.Type(), shape.query))
		}
		for position, key := range shape.keys {
			into, value := input.FieldByIndex(key.index), read.Field(position)
			if sort, ok := value.Interface().(QuerySort); ok && into.Kind() == reflect.String {
				into.SetString(map[bool]string{true: "-"}[sort.Descending] + sort.Field)
				continue
			}
			into.Set(value)
		}
	}
	if shape.file != nil && request.File != nil {
		input.FieldByIndex(shape.file).Set(reflect.ValueOf(*request.File))
	}
	if shape.body == nil || request.Body == nil {
		return nil
	}
	into, value := input.FieldByIndex(shape.body), reflect.ValueOf(request.Body)
	switch {
	case into.Kind() != reflect.Pointer:
		into.Set(value)
	case len(request.Raw) > 0:
		into.Set(reflect.New(into.Type().Elem()))
		into.Elem().Set(value)
	}
	return nil
}

// textAlone says which path value or header of the input is no text, or nil: fill takes them from the
// request as they stand.
func (shape inputShape) textAlone() error {
	for _, parameter := range slices.Concat(shape.path, shape.headers) {
		if parameterType(parameter.field.Type).Kind() != reflect.String {
			return fmt.Errorf("its parameter %s is a %s, and a path and a header give text alone where Huma does not read them", parameter.name, parameter.field.Type)
		}
	}
	return nil
}

func (shape inputShape) readByDecoder(facts OperationFacts) error {
	if err := shape.textAlone(); err != nil {
		return err
	}
	if shape.query == nil {
		return nil
	}
	query, err := CompileQuery(shape.query)
	if err != nil {
		return fmt.Errorf("its query: %w", err)
	}
	return query.CheckOrders(facts.Policy.Orders)
}
