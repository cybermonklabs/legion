package routing

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// PageQuery is the part of a list's query that names a page of it.
type PageQuery struct {
	Limit  int `query:"limit"`
	Offset int `query:"offset"`
}

// ListQuery is the part of a list's query that names a page of it by the token that the page before it gave.
type ListQuery struct {
	Limit     int     `query:"limit"`
	PageToken *string `query:"page_token"`
}

// QuerySort is the order that a list's query names.
type QuerySort struct {
	Field      string
	Descending bool
}

// QueryFilter is a member of a list's query that names a value, or that names none.
type QueryFilter[T any] struct {
	Set   bool
	None  bool
	Value T
}

// FilterParts hands a decoder the parts to fill, whatever type the value has.
func (filter *QueryFilter[T]) FilterParts() (set, none *bool, value reflect.Value) {
	return &filter.Set, &filter.None, reflect.ValueOf(&filter.Value).Elem()
}

// NewPage is the page that query names, holding items of a list of total. No items answer as an
// empty list, never as null.
func NewPage[T any](items []T, total int, query PageQuery) dispatchwire.Page[T] {
	if items == nil {
		items = []T{}
	}
	return dispatchwire.Page[T]{Items: items, Total: total, Limit: query.Limit, Offset: query.Offset}
}

// PageOf cuts the page that query names out of a whole list. A limit of 0 is the whole list.
func PageOf[T any](items []T, query PageQuery) dispatchwire.Page[T] {
	total := len(items)
	limit := query.Limit
	if limit == 0 {
		limit = total
	}
	start := min(query.Offset, total)
	end := start + min(limit, total-start)
	return NewPage(items[start:end:end], total, PageQuery{Limit: limit, Offset: query.Offset})
}

type QueryField struct {
	Key         string
	Index       []int
	Kind        QueryFieldKind
	Required    bool
	Scalar      reflect.Type
	Comma       bool
	Enum        []string
	Fallback    reflect.Value
	HasFallback bool
	Min, Max    *int64
	Renders     []string
	// RefusesEmpty is set by the tag allowEmptyValue:"false", for a key that an address gains while the
	// decoder reads it: the decoder takes an empty value of a key that says nothing.
	RefusesEmpty bool
}

type QueryFieldKind int

type QueryKeyUnknownBody struct {
	Code     string   `json:"code"`
	Error    string   `json:"error"`
	Key      string   `json:"key"`
	Declared []string `json:"declared"`
}

// QueryRefusal is a query the query model refuses: the code and the message the decoder answers
// it with (ReadQuery), the refusal errorf makes of them.
type QueryRefusal struct {
	Code    apicode.Code
	Message string
}

// QueryKeyUnknownError refuses a query key that the route does not declare. Declared are the keys that
// it does, in order.
type QueryKeyUnknownError struct {
	Key      string   `json:"-" dispatch:"private"`
	Declared []string `json:"-" dispatch:"private"`
}

func (e *QueryKeyUnknownError) Error() string {
	return fmt.Sprintf("this route does not declare the query key %q; it declares %s", e.Key, strings.Join(e.Declared, ", "))
}

type QuerySchema struct {
	Type      reflect.Type
	Fields    []QueryField
	Rendering *QueryField
}

// ClosedSets holds the values of each set that a field's closedset tag names. The /api/v2 decoder
// takes these values alone in a query key with the tag. The /api/v2 OpenAPI document lists them for
// each tagged field, without null for a field tagged `required:"true"`, and the /api/v1 document lists them
// where the tag ends in ",v1". This package reaches no model, so api/core
// fills it as it loads.
var ClosedSets = map[string][]string{}

type queryFilterParts interface {
	FilterParts() (set, none *bool, value reflect.Value)
}

func CompileQuery(typ reflect.Type) (QuerySchema, error) {
	if typ.Kind() != reflect.Struct {
		return QuerySchema{}, fmt.Errorf("%s is no struct: a query is a zero value of a struct whose fields carry query tags", typ)
	}
	schema := QuerySchema{Type: typ}
	if err := schema.collect(typ, nil); err != nil {
		return QuerySchema{}, fmt.Errorf("%s: %w", typ, err)
	}
	slices.SortFunc(schema.Fields, func(left, right QueryField) int { return strings.Compare(left.Key, right.Key) })
	for index := 1; index < len(schema.Fields); index++ {
		if schema.Fields[index].Key == schema.Fields[index-1].Key {
			return QuerySchema{}, fmt.Errorf("%s declares the query key %q twice", typ, schema.Fields[index].Key)
		}
	}
	for index := range schema.Fields {
		field := &schema.Fields[index]
		if len(field.Renders) == 0 {
			continue
		}
		if schema.Rendering != nil {
			return QuerySchema{}, fmt.Errorf("%s declares renders on the query keys %q and %q: one include names the members that render each listed row", typ, schema.Rendering.Key, field.Key)
		}
		schema.Rendering = field
	}
	if _, pages := schema.Field("limit"); schema.Rendering != nil && !pages {
		return QuerySchema{}, fmt.Errorf("%s declares renders on the query key %q and takes no limit: only a list (pageQuery) holds its page to includedPageMax", typ, schema.Rendering.Key)
	}
	return schema, nil
}

// QueryKeys is the keys of typ, the type of an operation's query (OperationFacts.Query), where Huma reads
// it. The decoder does not compile that query, and Huma takes types that the decoder does not, so this
// holds of each key its name, its place, its values where they are listed, and whether commas split it.
func QueryKeys(typ reflect.Type) QuerySchema {
	schema := QuerySchema{Type: typ}
	if typ == nil {
		return schema
	}
	for position := range typ.NumField() {
		field := typ.Field(position)
		name, option, _ := strings.Cut(field.Tag.Get("query"), ",")
		key := QueryField{Key: name, Index: []int{position}, Comma: option == "comma"}
		if values := field.Tag.Get("enum"); values != "" {
			key.Enum = strings.Split(values, ",")
		}
		if values, listed := listedSet(field, 2); listed {
			key.Enum = values
		}
		schema.Fields = append(schema.Fields, key)
	}
	slices.SortFunc(schema.Fields, func(left, right QueryField) int { return strings.Compare(left.Key, right.Key) })
	return schema
}

func PatternNames(pattern, name string) bool {
	return slices.Contains(PatternWildcards(pattern), name)
}

func SoleValue(values []string) string {
	if len(values) != 1 {
		return ""
	}
	return values[0]
}

// TimeType is the type a query value is read into as an RFC3339 time.
func TimeType() reflect.Type { return reflect.TypeFor[time.Time]() }

func compileQueryField(field reflect.StructField, tag string) (QueryField, error) {
	key, option, _ := strings.Cut(tag, ",")
	compiled := QueryField{
		Key: key, Comma: option == "comma", Required: field.Tag.Get("required") == "true", RefusesEmpty: field.Tag.Get("allowEmptyValue") == "false",
	}
	switch {
	case key == "" || key == "-":
		return QueryField{}, errors.New("its query tag names no key")
	case key == "session":
		return QueryField{}, errors.New("session is declared once for every /api/v2 route the decoder reads, and the /api/v1 path of a row it reads, beside the row's own keys; a row's query does not declare it")
	case option != "" && option != "comma":
		return QueryField{}, fmt.Errorf("its query tag's option %q is none the decoder reads (comma)", option)
	}
	if values, ok := field.Tag.Lookup("enum"); ok {
		compiled.Enum = strings.Split(values, ",")
	}
	if name, ok := field.Tag.Lookup("closedset"); ok {
		values, known := ClosedSets[name]
		switch {
		case compiled.Enum != nil:
			return QueryField{}, errors.New("a query key lists its values in an enum tag or names their set in a closedset tag, and this one has both")
		case !known:
			return QueryField{}, fmt.Errorf("its closedset tag names %q, which is no set of ClosedSets", name)
		}
		compiled.Enum = values
	}
	if members, ok := field.Tag.Lookup("renders"); ok {
		if field.Type.Kind() != reflect.Slice {
			return QueryField{}, errors.New("renders names the include members that render each listed row, and this field is no list (a slice)")
		}
		compiled.Renders = strings.Split(members, ",")
		for _, member := range compiled.Renders {
			if !slices.Contains(compiled.Enum, member) {
				return QueryField{}, fmt.Errorf("renders names %q, which its enum %q does not hold", member, strings.Join(compiled.Enum, ","))
			}
		}
	}
	typ := field.Type
	switch {
	case key == "limit" || key == "offset":
		if typ.Kind() != reflect.Int || field.Tag.Get("default") != "" || field.Tag.Get("min") != "" || field.Tag.Get("max") != "" || compiled.Enum != nil {
			return QueryField{}, fmt.Errorf("%s is an int with no tags of its own: the row's List bounds hold it (pageQuery)", key)
		}
		compiled.Kind, compiled.Scalar = QueryLimit, typ
		if key == "offset" {
			compiled.Kind = QueryOffset
		}
		return compiled, nil
	case typ == querySortType() || key == "sort":
		return compileQuerySort(compiled, field)
	case reflect.PointerTo(typ).Implements(reflect.TypeFor[optionalParameter]()):
		compiled.Kind, compiled.Scalar = QueryOptional, parameterType(typ)
	case reflect.PointerTo(typ).Implements(queryFilterPartsType()):
		compiled.Kind = QueryFilterValue
		_, _, value := reflect.New(typ).Interface().(queryFilterParts).FilterParts()
		compiled.Scalar = value.Type()
	case typ.Kind() == reflect.Pointer:
		compiled.Kind, compiled.Scalar = QueryOptional, typ.Elem()
	case typ.Kind() == reflect.Slice:
		compiled.Kind, compiled.Scalar = QueryList, typ.Elem()
	default:
		compiled.Kind, compiled.Scalar = QueryOne, typ
	}
	if compiled.Comma && compiled.Kind != QueryList {
		return QueryField{}, errors.New("only a slice is a comma list")
	}
	if !queryScalar(compiled.Scalar) {
		return QueryField{}, fmt.Errorf("its values are %s: the decoder reads string, bool, int, int64 and time.Time", compiled.Scalar)
	}
	if compiled.Enum != nil && compiled.Scalar.Kind() != reflect.String {
		return QueryField{}, errors.New("an enum holds a string, and its values are no string")
	}
	for _, bound := range []struct {
		tag  string
		into **int64
	}{{"min", &compiled.Min}, {"max", &compiled.Max}} {
		raw, ok := field.Tag.Lookup(bound.tag)
		if !ok {
			continue
		}
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || compiled.Scalar.Kind() == reflect.String || compiled.Scalar.Kind() == reflect.Bool || compiled.Scalar == TimeType() {
			return QueryField{}, fmt.Errorf("%s:%q bounds an integer, and this one is no integer or bounds none", bound.tag, raw)
		}
		*bound.into = &parsed
	}
	if fallback, ok := field.Tag.Lookup("default"); ok {
		if compiled.Kind != QueryOne {
			return QueryField{}, errors.New("only a field of one value takes a default: a pointer, a slice and a filter are absent where the query leaves them out")
		}
		value := reflect.New(compiled.Scalar).Elem()
		if err := compiled.parse(fallback, value); err != nil {
			return QueryField{}, fmt.Errorf("its default %q is none of its values: %w", fallback, err)
		}
		compiled.Fallback, compiled.HasFallback = value, true
	}
	return compiled, nil
}

func compileQuerySort(compiled QueryField, field reflect.StructField) (QueryField, error) {
	switch {
	case field.Type != querySortType() || compiled.Key != "sort":
		return QueryField{}, errors.New("a list's order is a QuerySort under the one key sort (R1.6)")
	case compiled.Comma:
		return QueryField{}, errors.New("a sort names one field")
	case len(compiled.Enum) == 0:
		return QueryField{}, errors.New("a sort lists the fields it orders by in an enum tag")
	}
	compiled.Kind, compiled.Scalar = QuerySortValue, querySortType()
	fallback, ok := field.Tag.Lookup("default")
	if !ok {
		return QueryField{}, errors.New("a sort names the order a query that names none is answered in, in a default tag (R1.6)")
	}
	value := reflect.New(querySortType()).Elem()
	if err := compiled.parse(fallback, value); err != nil {
		return QueryField{}, fmt.Errorf("its default %q: %w", fallback, err)
	}
	compiled.Fallback, compiled.HasFallback = value, true
	return compiled, nil
}

func queryFilterPartsType() reflect.Type { return reflect.TypeFor[queryFilterParts]() }

func queryRefusalf(code apicode.Code, format string, args ...any) *QueryRefusal {
	return &QueryRefusal{Code: code, Message: fmt.Sprintf(format, args...)}
}

func queryScalar(typ reflect.Type) bool {
	if typ == TimeType() {
		return true
	}
	switch typ.Kind() {
	case reflect.String, reflect.Bool, reflect.Int, reflect.Int64:
		return true
	}
	return false
}

func querySortType() reflect.Type { return reflect.TypeFor[QuerySort]() }

const (
	DefaultListLimit = 50
	MaxListLimit     = 200
)

const (
	QueryOne QueryFieldKind = iota
	QueryOptional
	QueryList
	QueryFilterValue
	QuerySortValue
	QueryLimit
	QueryOffset
)

const QueryNone = "none"

func (schema *QuerySchema) collect(typ reflect.Type, index []int) error {
	for position := range typ.NumField() {
		field := typ.Field(position)
		at := append(slices.Clone(index), position)
		tag, tagged := field.Tag.Lookup("query")
		if field.Anonymous && !tagged && field.Type.Kind() == reflect.Struct {
			if err := schema.collect(field.Type, at); err != nil {
				return err
			}
			continue
		}
		if !OnWire(field) {
			continue
		}
		if !tagged {
			return fmt.Errorf("field %s carries no query tag", field.Name)
		}
		compiled, err := compileQueryField(field, tag)
		if err != nil {
			return fmt.Errorf("field %s: %w", field.Name, err)
		}
		compiled.Index = at
		schema.Fields = append(schema.Fields, compiled)
	}
	return nil
}

func (schema QuerySchema) Declared() []string {
	keys := []string{"session"}
	for _, field := range schema.Fields {
		keys = append(keys, field.Key)
	}
	slices.Sort(keys)
	return keys
}

// Untaken is each part of query that the route does not take: a key that it does not declare, or a key
// with a value outside its closed set. A value in braces, as in a line of routes/v2, stands for any.
func (schema QuerySchema) Untaken(query string) []string {
	var untaken []string
	for part := range strings.FieldsFuncSeq(query, func(char rune) bool { return char == '&' }) {
		key, value, _ := strings.Cut(part, "=")
		if field, declared := schema.Field(key); !declared {
			untaken = append(untaken, key)
		} else if !strings.Contains(value, "{") && !field.lists(value) {
			untaken = append(untaken, part)
		}
	}
	return untaken
}

func (field QueryField) lists(value string) bool {
	if field.Kind == QuerySortValue {
		value = strings.TrimPrefix(value, "-")
	}
	values := []string{value}
	if field.Comma {
		values = strings.Split(value, ",")
	}
	return field.Enum == nil || !slices.ContainsFunc(values, func(value string) bool { return !slices.Contains(field.Enum, value) })
}

func (schema QuerySchema) Field(key string) (QueryField, bool) {
	at, found := slices.BinarySearchFunc(schema.Fields, key, func(field QueryField, key string) int {
		return strings.Compare(field.Key, key)
	})
	if !found {
		return QueryField{}, false
	}
	return schema.Fields[at], true
}

func (refusal *QueryRefusal) Error() string { return refusal.Message }

func (field QueryField) Decode(values []string, present bool, into reflect.Value, bounds ListBounds) ([]string, *QueryRefusal) {
	if field.RefusesEmpty && present && slices.Contains(values, "") {
		return nil, queryRefusalf(apicode.InvalidQuery, "%s is given with no value", field.Key)
	}
	switch field.Kind {
	case QueryLimit:
		return values, field.decodeLimit(values, present, into, bounds)
	case QueryOffset:
		if !present {
			return nil, nil
		}
		offset, err := strconv.ParseInt(SoleValue(values), 10, 0)
		if len(values) != 1 || err != nil || offset < 0 {
			return nil, queryRefusalf(apicode.InvalidOffset, "offset must be one integer of 0 or more")
		}
		into.SetInt(offset)
		return values, nil
	case QueryList:
		if !present {
			return nil, nil
		}
		var members []string
		for _, value := range values {
			if field.Comma {
				members = append(members, strings.Split(value, ",")...)
			} else {
				members = append(members, value)
			}
		}
		list := reflect.MakeSlice(into.Type(), len(members), len(members))
		for index, member := range members {
			if err := field.parse(member, list.Index(index)); err != nil {
				return nil, err
			}
		}
		into.Set(list)
		return members, nil
	}
	if !present {
		if field.HasFallback {
			into.Set(field.Fallback)
		}
		return nil, nil
	}
	if len(values) != 1 {
		return nil, queryRefusalf(apicode.InvalidQuery, "%s is given %d times; it takes one value", field.Key, len(values))
	}
	switch field.Kind {
	case QueryOptional:
		if optional, ok := into.Addr().Interface().(optionalParameter); ok {
			set, value := optional.optionalParts()
			*set = true
			if err := field.parse(values[0], value); err != nil {
				return nil, err
			}
			break
		}
		value := reflect.New(field.Scalar)
		if err := field.parse(values[0], value.Elem()); err != nil {
			return nil, err
		}
		into.Set(value)
	case QueryFilterValue:
		set, none, value := into.Addr().Interface().(queryFilterParts).FilterParts()
		*set = true
		if values[0] == QueryNone {
			*none = true
		} else if err := field.parse(values[0], value); err != nil {
			return nil, err
		}
	default:
		if err := field.parse(values[0], into); err != nil {
			return nil, err
		}
	}
	return values, nil
}

func (field QueryField) decodeLimit(values []string, present bool, into reflect.Value, bounds ListBounds) *QueryRefusal {
	least, fallback, most := bounds.Limits()
	if !present {
		into.SetInt(int64(fallback))
		return nil
	}
	limit, err := strconv.ParseInt(SoleValue(values), 10, 0)
	switch {
	case bounds.Whole && (len(values) != 1 || err != nil || limit < int64(least)):
		return queryRefusalf(apicode.InvalidLimit, "limit must be one integer of 1 or more")
	case !bounds.Whole && (len(values) != 1 || err != nil || limit < int64(least) || limit > int64(most)):
		return queryRefusalf(apicode.InvalidLimit, "limit must be one integer from %d to %d", least, most)
	}
	into.SetInt(limit)
	return nil
}

func (schema QuerySchema) HoldIncludedPage(query reflect.Value, values map[string][]string, bounds ListBounds) *QueryRefusal {
	if schema.Rendering == nil {
		return nil
	}
	var named []string
	for _, member := range schema.Rendering.Renders {
		if slices.Contains(values[schema.Rendering.Key], member) {
			named = append(named, member)
		}
	}
	if len(named) == 0 {
		return nil
	}
	field, _ := schema.Field("limit")
	limit := query.FieldByIndex(field.Index)
	switch _, given := values["limit"]; {
	case given && limit.Int() > IncludedPageMax:
		least, _, _ := bounds.Limits()
		return queryRefusalf(apicode.InvalidLimit, "limit must be one integer from %d to %d with %s%s",
			least, IncludedPageMax, includeMembersText(named, "and"), RendersEachRowText(named))
	case !given:
		limit.SetInt(int64(IncludedPageDefault(bounds)))
	}
	return nil
}

func (field QueryField) parse(raw string, into reflect.Value) *QueryRefusal {
	switch {
	case into.Type() == querySortType():
		name, descending := strings.CutPrefix(raw, "-")
		if !slices.Contains(field.Enum, name) {
			return queryRefusalf(apicode.InvalidQuery, "sort takes one of %s, each ascending, or descending after a -", strings.Join(field.Enum, ", "))
		}
		into.Set(reflect.ValueOf(QuerySort{Field: name, Descending: descending}))
	case into.Type() == TimeType():
		at, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return queryRefusalf(apicode.InvalidQuery, "%s must be an RFC3339 time, such as 2026-11-17T09:00:00Z", field.Key)
		}
		if at = at.UTC(); at.Year() < 0 || at.Year() > 9999 {
			return queryRefusalf(apicode.InvalidQuery, "%s must lie in the years 0 to 9999 in UTC", field.Key)
		}
		into.Set(reflect.ValueOf(at))
	case into.Kind() == reflect.String:
		if field.Enum != nil && !slices.Contains(field.Enum, raw) {
			return queryRefusalf(apicode.InvalidQuery, "%s takes %s; %q is none of them", field.Key, strings.Join(field.Enum, ", "), raw)
		}
		into.SetString(raw)
	case into.Kind() == reflect.Bool:
		switch raw {
		case "true", "false":
			into.SetBool(raw == "true")
		default:
			return queryRefusalf(apicode.InvalidQuery, "%s takes true or false", field.Key)
		}
	default:
		number, err := strconv.ParseInt(raw, 10, into.Type().Bits())
		if err != nil || (field.Min != nil && number < *field.Min) || (field.Max != nil && number > *field.Max) {
			return queryRefusalf(apicode.InvalidQuery, "%s must be %s", field.Key, field.integerRange())
		}
		into.SetInt(number)
	}
	return nil
}

func (field QueryField) integerRange() string {
	switch {
	case field.Min != nil && field.Max != nil:
		return fmt.Sprintf("an integer from %d to %d", *field.Min, *field.Max)
	case field.Min != nil:
		return fmt.Sprintf("an integer of %d or more", *field.Min)
	case field.Max != nil:
		return fmt.Sprintf("an integer of %d or less", *field.Max)
	}
	return "an integer"
}
