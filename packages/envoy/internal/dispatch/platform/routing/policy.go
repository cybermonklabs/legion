package routing

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	contracts "github.com/sjawhar/envoy/internal/contracts"
	apicode "github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	absent "github.com/sjawhar/envoy/internal/dispatch/platform/absent"
)

// String names what the rule holds a request to, for its refusal: `state answered`, `the member
// asked_of`, `waiting_on=me`.
func (rule AuthorityRule) String() string {
	switch {
	case rule.Where.In == PartQuery && rule.Absent:
		return "a read with no " + rule.Where.Name
	case rule.Where.In == PartQuery && rule.Value != "":
		return rule.Where.Name + "=" + rule.Value
	case rule.Where.In == PartQuery:
		return "the query key " + rule.Where.Name
	case rule.Value != "":
		return rule.Where.Name + " " + rule.Value
	}
	return "the member " + rule.Where.Name
}

type CLIInput struct {
	In   RequestPart `json:"in"`
	Name string      `json:"name"`
}

type CLIFixed struct {
	CLIInput
	Value any `json:"value"`
}

type CLIBind struct {
	CLIInput
	Item bool   `json:"item,omitempty"`
	Flag string `json:"flag,omitempty"`
}

type CLIVariant struct {
	TargetFlag string   `json:"target_flag"`
	Flags      []string `json:"flags"`
	Output     string   `json:"output"`
}

type CLICompletion struct {
	Flag      string `json:"flag"`
	Operation string `json:"operation"`
}

type CLIBinding struct {
	Path     string          `json:"path"`
	Fixed    []CLIFixed      `json:"fixed,omitempty"`
	Bind     []CLIBind       `json:"bind,omitempty"`
	Variant  *CLIVariant     `json:"variant,omitempty"`
	Examples []string        `json:"examples"`
	Text     []string        `json:"text,omitempty"`
	Complete []CLICompletion `json:"complete,omitempty"`
}

type DataCheck struct {
	Check string   `json:"check"`
	Input CLIInput `json:"input"`
	Code  string   `json:"code"`
}

const (
	DefaultListLimit = 50
	MaxListLimit     = 200
)

type QueryFilter[T any] struct {
	Set   bool
	None  bool
	Value T
}

const QueryNone = "none"

func (filter *QueryFilter[T]) FilterParts() (set, none *bool, value reflect.Value) {
	return &filter.Set, &filter.None, reflect.ValueOf(&filter.Value).Elem()
}

type queryFilterParts interface {
	FilterParts() (set, none *bool, value reflect.Value)
}

type QuerySort struct {
	Field      string
	Descending bool
}

type QueryKeyUnknownBody struct {
	Code     string   `json:"code"`
	Error    string   `json:"error"`
	Key      string   `json:"key"`
	Declared []string `json:"declared"`
}

type QueryFieldKind int

const (
	QueryOne QueryFieldKind = iota
	QueryOptional
	QueryList
	QueryFilterValue
	QuerySortValue
	QueryLimit
	QueryOffset
)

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
}

type QuerySchema struct {
	Type      reflect.Type
	Fields    []QueryField
	Rendering *QueryField
}

// TimeType is the type a query value is read into as an RFC3339 time.
func TimeType() reflect.Type { return reflect.TypeFor[time.Time]() }

func querySortType() reflect.Type { return reflect.TypeFor[QuerySort]() }

func queryFilterPartsType() reflect.Type { return reflect.TypeFor[queryFilterParts]() }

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
		if !field.IsExported() {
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

func compileQueryField(field reflect.StructField, tag string) (QueryField, error) {
	key, option, _ := strings.Cut(tag, ",")
	compiled := QueryField{Key: key, Comma: option == "comma", Required: field.Tag.Get("required") == "true"}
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
	if members, ok := field.Tag.Lookup("renders"); ok {
		if field.Type.Kind() != reflect.Slice {
			return QueryField{}, errors.New("renders names the include members that render each listed row, and this field is no list (a slice)")
		}
		compiled.Renders = strings.Split(members, ",")
		for _, member := range compiled.Renders {
			if !slices.Contains(compiled.Enum, member) {
				return QueryField{}, fmt.Errorf("renders names %q, which its enum %q does not hold", member, field.Tag.Get("enum"))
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

func (schema QuerySchema) Declared() []string {
	keys := []string{"session"}
	for _, field := range schema.Fields {
		keys = append(keys, field.Key)
	}
	slices.Sort(keys)
	return keys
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

// QueryRefusal is a query the query model refuses: the code and the message the decoder answers
// it with (readQuery), the refusal errorf makes of them.
type QueryRefusal struct {
	Code    apicode.Code
	Message string
}

func (refusal *QueryRefusal) Error() string { return refusal.Message }

func queryRefusalf(code apicode.Code, format string, args ...any) *QueryRefusal {
	return &QueryRefusal{Code: code, Message: fmt.Sprintf(format, args...)}
}

func (field QueryField) Decode(values []string, present bool, into reflect.Value, bounds ListBounds) ([]string, *QueryRefusal) {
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
		return queryRefusalf(apicode.InvalidLimit, "limit must be one integer from 1 to %d with %s%s",
			IncludedPageMax, includeMembersText(named, "and"), RendersEachRowText(named))
	case !given:
		limit.SetInt(int64(includedPageDefault(bounds)))
	}
	return nil
}

func SoleValue(values []string) string {
	if len(values) != 1 {
		return ""
	}
	return values[0]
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
		into.Set(reflect.ValueOf(at.UTC()))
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

func PatternNames(pattern, name string) bool {
	return slices.Contains(PatternWildcards(pattern), name)
}

type DelegationWrite string

const (
	DelegationIssueComment    DelegationWrite = "issue-comment"
	DelegationDocumentComment DelegationWrite = "document-comment"
	DelegationCommentReply    DelegationWrite = "comment-reply"
	DelegationIssueMessage    DelegationWrite = "issue-message"
	DelegationMessageReply    DelegationWrite = "message-reply"
	DelegationResolve         DelegationWrite = "resolve"
)

const IncludedPageMax = 20

func includedPageDefault(bounds ListBounds) int {
	_, fallback, _ := bounds.Limits()
	if fallback == 0 || fallback > IncludedPageMax {
		return IncludedPageMax
	}
	return fallback
}

func includeMembersText(members []string, conjunction string) string {
	words := make([]string, len(members))
	for index, member := range members {
		words[index] = "include=" + member
	}
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " " + conjunction + " " + words[len(words)-1]
}

func RendersEachRowText(members []string) string {
	if len(members) > 1 {
		return ", which render each listed row"
	}
	return ", which renders each listed row"
}

func IncludedPageText(bounds ListBounds, members []string) string {
	return fmt.Sprintf("1 to %d (default %d) with %s", IncludedPageMax, includedPageDefault(bounds), includeMembersText(members, "or"))
}

const SchemaPrefix = "#/components/schemas/"

// SchemaName is the schema name of one Go type, which is the name its TypeScript export carries.
// An instance of a generic type is named for the type and its arguments, since its Go name is no
// identifier (GenericName).
func SchemaName(t reflect.Type) string {
	name := t.Name()
	if name == "" {
		return ""
	}
	if strings.Contains(name, "[") {
		return GenericName(name)
	}
	return strings.ToUpper(name[:1]) + name[1:]
}

func openAPIQualifier() *regexp.Regexp {
	return regexp.MustCompile(`[\w./-]*\.(\w+)`)
}

func GenericName(name string) string {
	base, arguments, _ := strings.Cut(name, "[")
	arguments = openAPIQualifier().ReplaceAllString(arguments, "$1")
	var named strings.Builder
	named.WriteString(Camel(base))
	named.WriteString("Of")
	named.WriteString(Camel(arguments))
	return named.String()
}

func GoTypeName(t reflect.Type) string {
	if path := t.PkgPath(); path != "" {
		return path[strings.LastIndexByte(path, '/')+1:] + "." + t.Name()
	}
	return t.String()
}

func CodeStatus(code apicode.Code) any {
	if code.StatusFromCall() {
		return "*"
	}
	return code.Status()
}

func OperationID(method, pattern string) string {
	id := strings.ToLower(method)
	for _, segment := range strings.Split(strings.TrimPrefix(pattern, "/"), "/") {
		if segment == "" {
			continue
		}
		if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") {
			id += "By" + Camel(segment[1:len(segment)-1])
			continue
		}
		id += Camel(segment)
	}
	return id
}

func Camel(segment string) string {
	var word strings.Builder
	upper := true
	for _, letter := range segment {
		switch {
		case letter >= 'a' && letter <= 'z', letter >= 'A' && letter <= 'Z', letter >= '0' && letter <= '9':
			if upper {
				word.WriteString(strings.ToUpper(string(letter)))
				upper = false
				continue
			}
			word.WriteRune(letter)
		default:
			upper = true
		}
	}
	return word.String()
}

type UnionArm struct {
	Ref   map[string]any
	Picks []string
}

func UnionSchema(arms []UnionArm, mapping map[string]any, key string, keyInPath bool) map[string]any {
	if !keyInPath {
		return map[string]any{
			"oneOf":         KeyedMembers(arms, key),
			"discriminator": map[string]any{"propertyName": key, "mapping": mapping},
		}
	}
	members := make([]any, 0, len(arms))
	for _, arm := range arms {
		members = append(members, arm.Ref)
	}
	return map[string]any{
		"anyOf":           members,
		"x-discriminator": map[string]any{"in": "path", "name": key, "mapping": mapping},
	}
}

func GroupArms(values []string, typeOf func(string) reflect.Type, schemaOf func(string) (map[string]any, error)) ([]UnionArm, map[string]any, error) {
	var arms []UnionArm
	index := map[reflect.Type]int{}
	mapping := map[string]any{}
	for _, value := range values {
		schema, err := schemaOf(value)
		if err != nil {
			return nil, nil, err
		}
		goType := typeOf(value)
		reference, named := schema["$ref"].(string)
		if !named {
			return nil, nil, fmt.Errorf("the %s arm %s is no named struct, and a union's arm is a schema of its own", value, goType)
		}
		mapping[value] = reference
		at, seen := index[goType]
		if !seen {
			at = len(arms)
			index[goType] = at
			arms = append(arms, UnionArm{Ref: schema})
		}
		arms[at].Picks = append(arms[at].Picks, value)
	}
	return arms, mapping, nil
}

func KeyedMembers(arms []UnionArm, key string) []any {
	members := make([]any, 0, len(arms))
	for _, arm := range arms {
		members = append(members, map[string]any{"allOf": []any{
			arm.Ref,
			map[string]any{
				"type":       "object",
				"required":   []any{key},
				"properties": map[string]any{key: map[string]any{"enum": arm.Picks}},
			},
		}})
	}
	return members
}

type AnswerSet struct {
	Status             int
	Response           any
	Headers            map[string]string
	Nullable           bool
	Advice             any
	OtherAdvice        []any
	Also, Refusals     []StatusBody
	Opaque             string
	OpaqueContentTypes []string
	NoETag, TaggedAtV1 string
}

type ResponseEntry struct {
	Status       int
	Bodies       []StatusBody
	Plain        bool
	PlainAt      int
	Nullable     bool
	Recipients   bool
	Description  string
	ContentTypes []string
	Headers      map[string]string
}

const DefaultRefusalDescription = "A refusal: its code and its message, which every refusal this route does " +
	"not give a richer body writes (writeError)."

// StatusResponse is the response object of one status as JSON, from its entry, the schema of
// each of its bodies and errorBody's schema (plain): the shape it answers, or one of the shapes it
// answers, beside every content type its bytes are served as, with the headers its success sets.
// A status answers each shape once, since two of its bodies can name one shape (two rows of Also,
// a refusal beside errorBody), and errorBody comes at its place among the bodies (PlainAt).
func StatusResponse(entry ResponseEntry, bodies []map[string]any, plain map[string]any) (map[string]any, error) {
	var schemas []map[string]any
	hold := func(schema map[string]any) error {
		held, err := json.Marshal(schema)
		if err != nil {
			return fmt.Errorf("compare the schemas of one status: %w", err)
		}
		for _, existing := range schemas {
			encoded, err := json.Marshal(existing)
			if err != nil {
				return fmt.Errorf("compare the schemas of one status: %w", err)
			}
			if string(encoded) == string(held) {
				return nil
			}
		}
		schemas = append(schemas, schema)
		return nil
	}
	for index, schema := range bodies {
		if entry.Plain && index == entry.PlainAt {
			if err := hold(plain); err != nil {
				return nil, err
			}
		}
		if err := hold(schema); err != nil {
			return nil, err
		}
	}
	if entry.Plain && entry.PlainAt >= len(bodies) {
		if err := hold(plain); err != nil {
			return nil, err
		}
	}

	description := http.StatusText(entry.Status)
	if entry.Description != "" {
		description = entry.Description
	}
	response := map[string]any{"description": description}
	content := map[string]any{}
	switch {
	case len(schemas) == 1:
		content["application/json"] = map[string]any{"schema": schemas[0]}
	case len(schemas) > 1:
		shapes := make([]any, 0, len(schemas))
		for _, schema := range schemas {
			shapes = append(shapes, schema)
		}
		combinator := "oneOf"
		if entry.Plain {
			combinator = "anyOf"
		}
		content["application/json"] = map[string]any{"schema": map[string]any{combinator: shapes}}
	}
	for _, contentType := range entry.ContentTypes {
		if _, modelled := content[contentType]; modelled {
			return nil, fmt.Errorf("%d answers %s both as a schema and as bytes", entry.Status, contentType)
		}
		content[contentType] = map[string]any{}
	}
	if len(content) > 0 {
		response["content"] = content
	}
	if len(entry.Headers) != 0 {
		headers := map[string]any{}
		for name, description := range entry.Headers {
			headers[name] = map[string]any{"description": description, "style": "simple", "schema": map[string]any{"type": "string"}}
		}
		response["headers"] = headers
	}
	return response, nil
}

func AdviceSchema(advices []map[string]any) map[string]any {
	if len(advices) == 1 {
		return advices[0]
	}
	arms := make([]any, 0, len(advices))
	for _, arm := range advices {
		arms = append(arms, arm)
	}
	return map[string]any{"anyOf": arms}
}

func AdvisedV1(payload, advice map[string]any) map[string]any {
	return map[string]any{"allOf": []any{
		payload,
		map[string]any{
			"type":       "object",
			"properties": map[string]any{"advice": advice},
		},
	}}
}

// AdvisedName is the name of the /api/v2 schema of an advised answer: the payload's schema name,
// `With` and its first advice shape's name, and `Or` and each other advice shape's name
// (routeShape.OtherAdvice).
func AdvisedName(payload string, advice []string) string {
	var name strings.Builder
	name.WriteString(payload)
	for index, each := range advice {
		if index == 0 {
			name.WriteString("With")
		} else {
			name.WriteString("Or")
		}
		name.WriteString(each)
	}
	return name.String()
}

// AdvisedV2 is the /api/v2 schema of an advised answer, a schema of its own: a copy of the
// payload's schema with an `advice` member beside the payload's own members. AdvisedV1's allOf
// cannot serve there: the payload's schema is closed (closeObject), so it would refuse the
// `advice` member its sibling declares.
func AdvisedV2(payload, advice map[string]any) (map[string]any, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("copy the payload's schema: %w", err)
	}
	var advised map[string]any
	if err := json.Unmarshal(encoded, &advised); err != nil {
		return nil, fmt.Errorf("copy the payload's schema: %w", err)
	}
	properties, isObject := advised["properties"].(map[string]any)
	if _, clash := properties["advice"]; !isObject || clash {
		return nil, errors.New("the payload's schema is no object with room for an advice member beside its own")
	}
	properties["advice"] = advice
	return advised, nil
}

func NullableSchema(schema map[string]any) map[string]any {
	return map[string]any{"anyOf": []any{schema, map[string]any{"type": "null"}}}
}

func MultipartSchema(writesContent bool) map[string]any {
	properties := map[string]any{
		"file": map[string]any{
			"type": "string", "format": "binary",
			"description": "the uploaded bytes; its kind is read from them, whatever the part declares",
		},
		"name": map[string]any{
			"type":        "string",
			"description": "the artifact's name, trimmed",
		},
		"summary": map[string]any{
			"type":        "string",
			"description": "what this version changed, trimmed",
		},
		"actor": map[string]any{
			"type":        "string",
			"description": "the acting session as one JSON object, as the JSON body's `actor` field",
		},
		"precondition": map[string]any{
			"type": "string",
			"description": "the base this upload replaces as one JSON object, as the JSON body's " +
				"`precondition` field",
		},
		contracts.DispatchUploadSourceField: map[string]any{
			"type": "string",
			"description": "Only POST /api/v1/agents/{session_id}/artifacts uses this field for access log attribution. " +
				"Send exactly one value equal to `" + contracts.DispatchFilePickerUploadSource + "` to mark a file picker upload.",
		},
	}
	if writesContent {
		properties["delete_count"] = map[string]any{
			"type": "integer", "minimum": 0,
			"description": "the document's count of deletes the file was made at, as the JSON body's " +
				"`delete_count` field",
		}
	}
	return map[string]any{
		"type":       "object",
		"properties": properties,
		"required":   []any{"file"},
	}
}

// RecipientAnswer adds the optional write field, recipients, to shared object components without
// renaming them, so a route that answers a component, or an allOf or a union over components,
// keeps its schema. Non-object writes also describe the negotiated value wrapper. component is a
// component's schema by its name, and declareInPlace answers whether the component of a name is an
// object, adding the field to it where it lacks one.
func RecipientAnswer(schema, recipients map[string]any, component func(name string) map[string]any, declareInPlace func(name string) bool) (map[string]any, error) {
	if reference, ok := schema["$ref"].(string); ok {
		name := strings.TrimPrefix(reference, SchemaPrefix)
		if declareInPlace(name) {
			return schema, nil
		}
		schema = component(name)
	}
	if members, ok := schema["allOf"].([]any); ok {
		for _, member := range members {
			branch, _ := member.(map[string]any)
			if reference, ok := branch["$ref"].(string); ok && declareInPlace(strings.TrimPrefix(reference, SchemaPrefix)) {
				return schema, nil
			}
		}
	}
	for _, union := range []string{"anyOf", "oneOf"} {
		if choices, ok := schema[union].([]any); ok {
			extended := make([]any, 0, len(choices))
			for _, choice := range choices {
				branch, ok := choice.(map[string]any)
				if !ok {
					return nil, fmt.Errorf("write union %s has a non-schema branch", union)
				}
				answer, err := RecipientAnswer(branch, recipients, component, declareInPlace)
				if err != nil {
					return nil, err
				}
				extended = append(extended, answer)
			}
			copied := maps.Clone(schema)
			copied[union] = extended
			return copied, nil
		}
	}
	if own, ok := schema["properties"].(map[string]any); ok || schema["type"] == "object" && schema["additionalProperties"] == false {
		copied := maps.Clone(schema)
		properties := maps.Clone(own)
		if properties == nil {
			properties = make(map[string]any, 1)
		}
		properties["write_recipients"] = recipients
		copied["properties"] = properties
		return copied, nil
	}
	_, array := schema["items"]
	if array || schema["type"] == "null" {
		wrapper := map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{"value"},
			"properties": map[string]any{"value": schema, "write_recipients": recipients},
		}
		return map[string]any{"anyOf": []any{schema, wrapper}}, nil
	}
	return map[string]any{"allOf": []any{schema, map[string]any{
		"type": "object", "properties": map[string]any{"write_recipients": recipients},
	}}}, nil
}

// Policy is every fact of one route that the chain of layers around its handler reads and that is
// no part of its request and answer types: who may call it, what its write belongs to, what a
// limited credential may do there, how its body is bounded and keyed, its shape columns, its
// refusals and its command bindings. A route file's declaration and a row state these as flat
// fields (policy), and a module's defaults fill each field a declaration leaves at its zero value
// (WithDefaults).
type Policy struct {
	Caller                  Caller
	Authorities             []AuthorityRule
	Sight                   SightClass
	AdminsReach             bool
	AccessAccountsReach     bool
	PrivacyStoresReach      bool
	Read                    Read
	Scope                   WriteScope
	ProjectOf               ProjectPath
	SessionPath             string
	DocumentOwner           DocumentOwnerKind
	IDs                     *IDRoute
	ApproveOnly             bool
	ApproveState            string
	ApproveApprovalAsks     bool
	Delegation              DelegationWrite
	DelegationState         string
	DelegationRead          bool
	ResultsScope            bool
	DeploysScope            bool
	Judge                   *JudgeAdmission
	PublisherReads          bool
	CallerIntrospection     bool
	CreatesCredential       bool
	CreatesCredentialStates []string
	VariesOnAsks            bool
	BodyLimit               BodyLimit
	NoRequestKey            bool
	Resumes                 bool
	AnswerHoldsSecret       bool
	NoSession               bool
	Versions                Versions
	// Undecoded says the server's decoder does not read this operation's request; its module's
	// input reader does (Binding.WithInputReader).
	Undecoded bool
	// TestHook says the operation is a test hook: served only with the test-hooks flag, at its
	// path's twin under /api/v2/_test (TestHookV2Path), and read by its module, not the decoder.
	TestHook           bool
	Resource           string
	Kind               ResourceKind
	Key                string
	TimeFields         []string
	Position           PositionField
	CrossProject       bool
	OwnProjectOnly     bool
	CacheControl       string
	List               ListBounds
	Refusals           []apicode.Refusal
	CLI                []CLIBinding
	NoCommand          string
	DataChecks         []DataCheck
	Freshness          Freshness
	Deadline           Deadline
	StatusChangeForm   bool
	AnswersLatency     bool
	RefusesCut         bool
	RefusesClosedOwner bool
	AbsentFields       []absent.Field
}

// Freshness is how fresh a route's answer must be. Its zero value is every route's today.
type Freshness int

// Deadline is how long a route's request may run. Its zero value is every route's today.
type Deadline int

// JudgeAdmission admits the Dispatch judge's credential to a route: the judge's read-only,
// project-free credential calls only the GET routes that state one, and the limited-token gate
// answers it 401 on every other route.
type JudgeAdmission struct {
	// Slug, when set, admits the judge only where the request's {slug} is Slug.
	Slug string
}

// WithDefaults is p with each field it leaves at its zero value taken from defaults.
func (p Policy) WithDefaults(defaults Policy) Policy {
	filled := reflect.ValueOf(&p).Elem()
	source := reflect.ValueOf(defaults)
	for index := range filled.NumField() {
		if field := filled.Field(index); field.IsZero() {
			field.Set(source.Field(index))
		}
	}
	return p
}

type ReadWrites int

const (
	ReadWritesUnset ReadWrites = iota
	ReadWritesNothing
	ReadWritesState
)

type AsOfKind int

const (
	AsOfUnset AsOfKind = iota
	AsOfAnswers
	// kind, refuseLimitedToken refuses a read-only token that carries a cut with 403
	AsOfNoHistory
	// (refuseLimitedToken), and the as_of gate runs the row with no cut on its reads (asOfGate),
	AsOfCaller
	AsOfMemberReads
)

type Read struct {
	Writes         ReadWrites
	RefuseReadOnly bool
	WriteNote      string
	AsOf           AsOfKind
	AtACut         string
}

func AsOfDescription(read Read, fields []absent.Field) string {
	switch read.AsOf {
	case AsOfAnswers:
		return " " + strings.Join([]string{read.AtACut, asOfAnswersDescription, asOfAbsentDescription(fields), asOfCutErrorDescription}, " ")
	case AsOfCaller:
		return " " + asOfCallerDescription
	case AsOfNoHistory:
		if read.Writes == ReadWritesState {
			return " " + asOfNoHistoryWriteDescription
		}
		return " " + asOfNoHistoryDescription
	}
	return ""
}

const asOfAnswersDescription = "as_of is an RFC 3339 time with an offset, which Dispatch rounds down to the microsecond: the cut. " +
	"A malformed as_of, a cut later than the database's present time, and a second as_of are 400 " + contracts.DispatchInvalidAsOf + ". " +
	"A read-only token that carries a cut reads at its own cut, and Dispatch then reads no as_of of the request. " +
	"An answer at a cut names the cut in the " + contracts.DispatchAsOfHeader + " header, in UTC with six fractional digits."

const asOfCutErrorDescription = "Dispatch dates each write by the start of its transaction, and records no time at which a write committed. " +
	"So a write that began before the cut and committed after it reads as made at its start. " +
	"In a sample of production's access log, the write requests of 2026-11-16 to 2026-11-19, the longest took 47 s. " +
	"Production's event log held an event 249 s older than an event with a lower id."

func asOfAbsentDescription(fields []absent.Field) string {
	if len(fields) == 0 {
		return "At a cut the answer leaves out no member."
	}
	pointers := make([]string, len(fields))
	for index, field := range fields {
		pointers[index] = field.Pointer
	}
	return "At a cut the answer can leave out these members, because the records at the cut do not give them: " +
		strings.Join(pointers, ", ") + ". The answer names each member that it leaves out in the " + contracts.DispatchAsOfAbsentHeader +
		" header, as RFC 6901 JSON Pointers in which * stands for each member of an array. It never writes such a member as null."
}

// read-only token that carries a cut (asOfGate, refuseLimitedToken).
const asOfCallerDescription = "This route describes the caller now and keeps no history. " +
	"It refuses as_of with 400 " + contracts.DispatchAsOfNotServed + ", except from a read-only token that carries a cut, whose as_of Dispatch does not read. " +
	"It answers a read-only token that carries a cut, and its cut member names that cut. " +
	"A route that answers as_of answers such a token as of its cut. " +
	"GET /api/v1/whoami and GET /api/v2/me both report the caller's current identity for this token. " +
	"The reads of several records pass that token to each single read named. " +
	"Other GET reads that hold no history, except caller-introspection routes, refuse it with 403 " + contracts.DispatchAsOfTokenNotServed + ". " +
	"GET /ws/live and GET /ws/doc/{room} also return that refusal."

// refuseLimitedToken).
const asOfNoHistoryDescription = "This route keeps no history and answers the present only. " +
	"It refuses as_of with 400 " + contracts.DispatchAsOfNotServed + ", and a read-only token that carries a cut with 403 " +
	contracts.DispatchAsOfTokenNotServed + "."

// history (asOfNoHistory), says of as_of and of a read-only token (asOfGate, refuseLimitedToken).
const asOfNoHistoryWriteDescription = "This route keeps no history and answers the present only. " +
	"It refuses as_of with 400 " + contracts.DispatchAsOfNotServed + ". " +
	"As a GET that writes, it refuses every read-only token with 403 " + contracts.DispatchReadOnlyToken + ", a token that carries a cut too."

func PatternWildcards(pattern string) []string {
	var names []string
	for segment := range strings.SplitSeq(pattern, "/") {
		if len(segment) < 3 || segment[0] != '{' || segment[len(segment)-1] != '}' {
			continue
		}
		if name := strings.TrimSuffix(segment[1:len(segment)-1], "..."); name != "$" {
			names = append(names, name)
		}
	}
	return names
}

type CallerKind uint8

const (
	CallerUndeclared CallerKind = iota
	CallerNone
	CallerSignedIn
	CallerBearer
	CallerBrowser
	CallerPerson
	CallerPersonApprove
	CallerOwnSession
	CallerLegionDaemon
	CallerRoleHolderDaemon
	CallerResultsToken
	CallerAuthor
	CallerFollower
	CallerProjectRepositoryReader
	CallerAccessAccount
	CallerServiceAlone
	CallerSubscriptionRemover
	CallerUnscoped
	CallerProjectController
	CallerIssueCreator
	CallerStepWriter
	CallerProjectDaemon
	CallerPageOrBrokerToken
	CallerExclusionRosterReader
	CallerThePerson
	CallerPersonalCredential
	CallerAdmin
	CallerAdminApprove
	CallerSettings
	CallerSettingsOrController
	CallerBoxSession
	CallerSessionMoveConsumer
	CallerBrowserSignIn
	CallerProvenSession
	CallerPrivacyStore
	CallerSignInPerson
	CallerSignInApprove
	CallerReportSession
	CallerReportDaemon
)

// Name is the kind's name as this file declares it, from the one list of the kinds' names, and
// whether the list names the kind: a kind past its end or in a gap of it has none.
func (kind CallerKind) Name() (string, bool) {
	names := [...]string{
		CallerUndeclared: "callerUndeclared", CallerNone: "callerNone", CallerSignedIn: "callerSignedIn",
		CallerBearer: "callerBearer", CallerBrowser: "callerBrowser", CallerPerson: "callerPerson",
		CallerPersonApprove: "callerPersonApprove", CallerOwnSession: "callerOwnSession",
		CallerLegionDaemon: "callerLegionDaemon", CallerRoleHolderDaemon: "callerRoleHolderDaemon",
		CallerResultsToken: "callerResultsToken", CallerAuthor: "callerAuthor", CallerFollower: "callerFollower",
		CallerProjectRepositoryReader: "callerProjectRepositoryReader", CallerAccessAccount: "callerAccessAccount",
		CallerServiceAlone: "callerServiceAlone", CallerSubscriptionRemover: "callerSubscriptionRemover",
		CallerUnscoped: "callerUnscoped", CallerProjectController: "callerProjectController",
		CallerIssueCreator: "callerIssueCreator", CallerStepWriter: "callerStepWriter",
		CallerProjectDaemon: "callerProjectDaemon", CallerPageOrBrokerToken: "callerPageOrBrokerToken",
		CallerExclusionRosterReader: "callerExclusionRosterReader", CallerThePerson: "callerThePerson",
		CallerPersonalCredential: "callerPersonalCredential", CallerAdmin: "callerAdmin",
		CallerAdminApprove: "callerAdminApprove", CallerSettings: "callerSettings",
		CallerSettingsOrController: "callerSettingsOrController", CallerBoxSession: "callerBoxSession",
		CallerSessionMoveConsumer: "callerSessionMoveConsumer", CallerBrowserSignIn: "callerBrowserSignIn",
		CallerProvenSession: "callerProvenSession", CallerPrivacyStore: "callerPrivacyStore",
		CallerSignInPerson: "callerSignInPerson", CallerSignInApprove: "callerSignInApprove",
		CallerReportSession: "callerReportSession", CallerReportDaemon: "callerReportDaemon",
	}
	if int(kind) < len(names) && names[kind] != "" {
		return names[kind], true
	}
	return "", false
}

// String is the kind's name, and a numbered name for a kind that Name does not name.
func (kind CallerKind) String() string {
	if name, declared := kind.Name(); declared {
		return name
	}
	return "callerKind(" + strconv.Itoa(int(kind)) + ")"
}

type Caller struct {
	Kind CallerKind
	// Refusal is the code a callerBearer route answers a person at a browser with, since each
	// bearer route names its own (bearerRefusalMessage). Every other kind's code is its kind's
	// (callerRuleRefusalCode), and register refuses a rule of another kind that names one.
	Refusal apicode.Code
	// Record is the record a callerLegionDaemon or callerStepWriter route writes, as its refusal of
	// a writer that is no daemon of the issue names it: "a step record", "a plan"
	// (refuseNotTheDaemon).
	Record string
}

type StatusBody struct {
	Status      int
	Body        any
	Advice      any
	OtherAdvice []any
}

type WriteScope string

const (
	ScopeProject    WriteScope = "project"
	ScopeSession    WriteScope = "session"
	ScopeDeployment WriteScope = "deployment"
	// withinProjectScope passes the row through by this class rather than by a name it compares.
	ScopeProjectInBody WriteScope = "project-in-body"
	// answer belongs to, so the project check passes it through (withinProjectScope) and this
	ScopeNoWrite WriteScope = "no-write"
)

type IDRoute struct {
	Kind            string
	WithinIssue     bool
	Blocks          bool
	NotFound        apicode.Code
	NotFoundMessage string
	NoNotFound      bool
	BlockNotFound   apicode.Code
	Reason          string
}

type Scopes []string

// ScopeRule is the rule that admits a credential lacking the scopes of a route's caller kind: none
// (NoScopeRule), where the scopes alone decide, or the rule of a project's registered Legion
// controller (ControllerRule, controller_rule.go).
type ScopeRule uint8

const (
	NoScopeRule ScopeRule = iota
	ControllerRule
)

func (rule ScopeRule) String() string {
	if rule == ControllerRule {
		return "controller"
	}
	return ""
}

type Versions int

const (
	OnlyV2 Versions = iota + 1
)

type ResourceKind string

const (
	KindCollection  ResourceKind = "collection"
	KindLog         ResourceKind = "log"
	KindItem        ResourceKind = "item"
	KindSingleton   ResourceKind = "singleton"
	KindState       ResourceKind = "state"
	KindReport      ResourceKind = "report"
	KindComputation ResourceKind = "computation"
	KindBytes       ResourceKind = "bytes"
	KindStream      ResourceKind = "stream"
)

type PositionType string

const (
	PositionInteger   PositionType = "integer"
	PositionTimeAndID PositionType = "time,id"
)

type PositionField struct {
	Field string
	Type  PositionType
}

type ListBounds struct {
	Default int
	Max     int
	Whole   bool
	Counts  bool
}

func (bounds ListBounds) Limits() (least, fallback, most int) {
	least, fallback, most = 1, bounds.Default, bounds.Max
	if bounds.Counts {
		least = 0
	}
	if bounds == (ListBounds{}) {
		fallback, most = DefaultListLimit, MaxListLimit
	}
	return least, fallback, most
}

type BodyKind int

const (
	BodyNone BodyKind = iota
	BodyJSON
	BodyUpload
	BodyStateUnion
	BodyKindUnion
	BodyBytes
)

type RequestBody struct {
	Kind        BodyKind
	Type        any
	Arms        map[string]any
	Optional    bool
	Opaque      string
	TextChecked bool
	Sensitive   bool
	// WritesContent says an upload writes a document's content, which its stated form says.
	WritesContent bool
}

type BodyLimit struct {
	Bytes   int64
	Code    apicode.Code
	Message string
}

type RequestPart string

const (
	PartBody  RequestPart = "body"
	PartPath  RequestPart = "path"
	PartQuery RequestPart = "query"
)

type AuthorityWhere struct {
	In   RequestPart
	Name string
}

type AuthorityRule struct {
	Where       AuthorityWhere
	Value       string
	Absent      bool
	Scopes      Scopes
	Alternative ScopeRule
}

// resolver the project check calls (withinProjectScope, projectResolver): the project of the
type ProjectPath int

const (
	ProjectPathNone ProjectPath = iota
	ProjectPathIssue
	ProjectPathProject
	ProjectPathArtifact
	ProjectPathAsk
	ProjectPathComment
	ProjectPathMessage
	ProjectPathResult
	ProjectPathSession
	ProjectPathMarkedDocument
)

type DocumentOwnerKind int

const (
	DocumentOwnerNone DocumentOwnerKind = iota
	DocumentOwnerIssue
	DocumentOwnerProject
)

type SightClass int

const (
	SightUnset SightClass = iota
	SightPath
	SightFiltered
	SightUntilPrivate
	SightOpenOnly
	SightOwn
	SightDeployment
	SightProjectSettings
)

// String is the class as a route's declaration names it, for a refusal of the table and a test's
// message.
func (class SightClass) String() string {
	switch class {
	case SightPath:
		return "sightPath"
	case SightFiltered:
		return "sightFiltered"
	case SightUntilPrivate:
		return "sightUntilPrivate"
	case SightOpenOnly:
		return "sightOpenOnly"
	case SightOwn:
		return "sightOwn"
	case SightDeployment:
		return "sightDeployment"
	case SightProjectSettings:
		return "sightProjectSettings"
	}
	return "sightUnset"
}

type RouteIndexPosition struct {
	Field string `json:"field"`
	Type  string `json:"type"`
}

const RecipientPreference = `return=representation; include="dispatch-recipients"`

const WriteRecipientAnswerDescription = "The optional write_recipients member names receiving people, sessions and addressed roles. " +
	"It is a write-time routing snapshot, not a delivery receipt. For a limited member the snapshot names only people visible on items in the event's project. An inbox subscription alone does not make a person visible. " +
	"An event-bearing write by a limited member never claims the audience is complete. A known empty audience means nobody. " +
	"Unknown and absent audiences never mean nobody. Claims and routes can change before publication, whose record remains authoritative. " +
	"For an array or bodiless success, Prefer: " + RecipientPreference + " requests an object with value holding the original answer and optional write_recipients beside it. " +
	"A negotiated bodiless 204 becomes 200 with value null. Without that preference, the original array or 204 is unchanged. " +
	"Preference changes neither the write's idempotency identity nor its canonical recovery answer."
