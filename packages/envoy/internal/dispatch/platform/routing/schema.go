package routing

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"
)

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
	MediaType    string
	Problem      map[string]any
}

type UnionArm struct {
	Ref   map[string]any
	Picks []string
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

func AdvisedV1(payload, advice map[string]any) map[string]any {
	return map[string]any{"allOf": []any{
		payload,
		map[string]any{
			"type":       "object",
			"properties": map[string]any{"advice": advice},
		},
	}}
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

func NullableSchema(schema map[string]any) map[string]any {
	return map[string]any{"anyOf": []any{schema, map[string]any{"type": "null"}}}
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

func statusResponse(entry ResponseEntry, bodies []map[string]any, plain map[string]any) (map[string]any, error) {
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
	mediaType := cmp.Or(entry.MediaType, "application/json")
	switch {
	case len(schemas) == 1:
		content[mediaType] = map[string]any{"schema": schemas[0]}
	case len(schemas) > 1:
		shapes := make([]any, 0, len(schemas))
		for _, schema := range schemas {
			shapes = append(shapes, schema)
		}
		combinator := "oneOf"
		if entry.Plain {
			combinator = "anyOf"
		}
		content[mediaType] = map[string]any{"schema": map[string]any{combinator: shapes}}
	}
	if entry.Problem != nil {
		content[refusalform.ProblemContentType] = map[string]any{"schema": entry.Problem}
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
	response["headers"] = answerHeaders(entry.Headers)
	return response, nil
}

func answerHeaders(own map[string]string) map[string]any {
	described := map[string]string{CallerHeader: CallerHeaderDescription}
	maps.Copy(described, own)
	headers := make(map[string]any, len(described))
	for name, description := range described {
		headers[name] = map[string]any{"description": description, "style": "simple", "schema": map[string]any{"type": "string"}}
	}
	return headers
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

func openAPIQualifier() *regexp.Regexp {
	return regexp.MustCompile(`[\w./-]*\.(\w+)`)
}

// CallerHeader is the header in which each answer names the caller its request's credential resolved to.
const CallerHeader = "Dispatch-Caller"

// CallerHeaderDescription is what the published documents say of CallerHeader.
const CallerHeaderDescription = "The identity and cut GET /api/v2/me answers for the request's credential, every " +
	"member but member_kind and admin, as an RFC 9651 Dictionary; absent where no credential resolved."

const SchemaPrefix = "#/components/schemas/"

func UnionBody(body RequestBody, pattern string, arms []UnionArm, mapping map[string]any) map[string]any {
	key := "state"
	if body.Kind == BodyKindUnion {
		key = "kind"
	}
	return UnionSchema(arms, mapping, key, PatternNames(pattern, key))
}

const SessionParameterDescription = "the session the caller's credential acts for, where that " +
	"credential proved none; a credential that proved a session is refused a parameter naming " +
	"another (403 ACTOR_SESSION_MISMATCH)"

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
			"description": "Only an upload to an agent's conversation uses this field, for access log attribution. " +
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

// FormFields is each member of a JSON body that a form can give, and whether its field is plain text.
type FormFields map[string]bool

// FormFieldsOf is the one rule by which the server reads a form, a client writes it and the document states
// it: the field of a member is plain text where the member's schema is a string, as that of a time, an id or
// bytes is, and the member's JSON where it is anything else.
func FormFieldsOf(body reflect.Type) FormFields {
	fields := FormFields{}
	for name, member := range bodySchema(body).Properties {
		fields[name] = member.Type == huma.TypeString
	}
	return fields
}

// TakesText says that the field name is plain text, as one that the body does not declare is.
func (fields FormFields) TakesText(name string) bool {
	text, declared := fields[name]
	return text || !declared
}

func bodySchema(body reflect.Type) *huma.Schema {
	registry := huma.NewMapRegistry(SchemaPrefix, func(t reflect.Type, _ string) string {
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		return t.PkgPath() + " " + t.String()
	})
	schema := registry.Schema(body, true, "")
	if schema.Ref != "" {
		return registry.SchemaFromRef(schema.Ref)
	}
	return schema
}

// formFault says why a form cannot give what the JSON of body gives, or nil.
func formFault(body RequestBody) error {
	if body.Type == nil {
		return errors.New("its input has a File and no Body, whose members are the fields of the form")
	}
	if body.Sensitive {
		return errors.New("its body is Sensitive, which the server takes as JSON alone, and its input has a File")
	}
	schema := bodySchema(reflect.TypeOf(body.Type))
	if schema.Type != huma.TypeObject || len(schema.OneOf)+len(schema.AnyOf)+len(schema.AllOf) > 0 {
		return errors.New("the schema of its body is no plain list of members, but a oneOf or the like, and a form has a field for each member alone")
	}
	for _, part := range []string{"file", contracts.DispatchUploadSourceField} {
		if schema.Properties[part] != nil {
			return fmt.Errorf("its body has the member %s, and a form has a part of that name for its file: name the member otherwise", part)
		}
	}
	return nil
}

// FormSchema is the form of an upload whose fields Huma reads, where body is the schema of the JSON that the
// operation takes as well. Each member of body is a field. Text, a number and a boolean keep their schema,
// and the field of any other member takes the member's JSON.
func FormSchema(body map[string]any) map[string]any {
	fields := map[string]any{
		"file":                              map[string]any{"type": "string", "format": "binary", "description": "the uploaded bytes"},
		contracts.DispatchUploadSourceField: MultipartSchema(false)["properties"].(map[string]any)[contracts.DispatchUploadSourceField],
	}
	members, _ := body["properties"].(map[string]any)
	for name, member := range members {
		stated, _ := member.(map[string]any)
		fields[name] = formFieldSchema(stated)
	}
	form := map[string]any{"type": "object", "properties": fields}
	if required, ok := body["required"]; ok {
		form["required"] = required
	}
	return form
}

func formFieldSchema(member map[string]any) map[string]any {
	isNull := func(value any) bool { return value == nil || value == "null" }
	kinds, several := member["type"].([]any)
	if !several {
		kinds = []any{member["type"]}
	}
	kinds = slices.DeleteFunc(slices.Clone(kinds), isNull)
	if len(kinds) == 1 && kinds[0] != "object" && kinds[0] != "array" {
		field := maps.Clone(member)
		field["type"] = kinds[0]
		if values, listed := member["enum"].([]any); listed {
			field["enum"] = slices.DeleteFunc(slices.Clone(values), isNull)
		}
		return field
	}
	text, _ := member["description"].(string)
	return map[string]any{"type": "string", "description": strings.TrimSpace(text + " Send its JSON, as the JSON body holds it.")}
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
