package routing

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sjawhar/envoy/internal/contracts"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"strings"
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

// SteppedName is the name of a refusal's schema with room for its invocation's steps.
func SteppedName(name string) string { return name + "WithInvocationSteps" }

// SteppedRefusal is a refusal of a keyed /api/v2 write with room for the steps of its invocation,
// each a step. component returns the name of the stepped copy of a named schema, which it makes with
// widen where the document has none yet.
func SteppedRefusal(schema, step map[string]any, component func(name string, widen func(map[string]any) (map[string]any, error)) (string, error)) (map[string]any, error) {
	widen := func(schema map[string]any) (map[string]any, error) { return SteppedRefusal(schema, step, component) }
	if reference, named := schema["$ref"].(string); named {
		stepped, err := component(strings.TrimPrefix(reference, SchemaPrefix), widen)
		return map[string]any{"$ref": SchemaPrefix + stepped}, err
	}
	for _, union := range []string{"anyOf", "oneOf"} {
		choices, held := schema[union].([]any)
		if !held {
			continue
		}
		extended := make([]any, 0, len(choices))
		for _, choice := range choices {
			branch, isSchema := choice.(map[string]any)
			if !isSchema {
				return nil, fmt.Errorf("a refusal's %s has a branch that is no schema", union)
			}
			stepped, err := widen(branch)
			if err != nil {
				return nil, err
			}
			extended = append(extended, stepped)
		}
		copied := maps.Clone(schema)
		copied[union] = extended
		return copied, nil
	}
	own, isObject := schema["properties"].(map[string]any)
	if !isObject {
		return nil, fmt.Errorf("a refusal of a keyed /api/v2 write is no object with room for its invocation steps: %v", schema)
	}
	if _, clash := own["steps"]; clash {
		return schema, nil
	}
	copied, properties := maps.Clone(schema), maps.Clone(own)
	properties["steps"] = map[string]any{"type": "array", "items": step}
	copied["properties"] = properties
	return copied, nil
}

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
	response["headers"] = answerHeaders(entry.Headers)
	return response, nil
}

// DefaultRefusal is the response object of each refusal that an operation does not state by its
// status, whose body is plain.
func DefaultRefusal(plain map[string]any) map[string]any {
	return map[string]any{
		"description": "A refusal: its code and its message, which every refusal this route does not give a richer body writes (writeError).",
		"headers":     answerHeaders(nil),
		"content":     map[string]any{"application/json": map[string]any{"schema": plain}},
	}
}

func answerHeaders(own map[string]string) map[string]any {
	described := map[string]string{CallerHeader: "The identity and cut GET /api/v2/me answers for the request's credential, every " +
		"member but member_kind and admin, as an RFC 9651 Dictionary; absent where no credential resolved."}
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

const (
	PartPath RequestPart = "path"
)
