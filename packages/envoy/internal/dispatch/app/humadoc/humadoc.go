// Package humadoc builds the part of Dispatch's OpenAPI document that states the modules' Huma
// operations. It compiles no handler and no store: what only package api derives of an operation,
// its extensions and its answers, comes in as values (Inputs), which package app passes on.
package humadoc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operation is one operation of a module's set, with the facts of it that package api derives at
// the version built.
type Operation struct {
	Facts      routing.OperationFacts
	Extensions map[string]any
	Responses  []routing.ResponseEntry
}

// Inputs are what Build states.
type Inputs struct {
	Operations []Operation
	// Names are the schema names that a type's own name method and name do not give.
	Names map[reflect.Type]string
	// Sets are the schema sets of the version built. An answer that names its write's recipients says
	// so on its ResponseEntry, so Recipients stays empty.
	Sets routing.SchemaSets
}

// Part is the Huma part of one version's document: each operation by its path and its lower-case
// method, and each component schema by its name.
type Part struct {
	Paths   map[string]map[string]json.RawMessage
	Schemas map[string]json.RawMessage
}

// silent is an adapter that serves nothing: the document needs Huma's registration alone.
type silent struct{}

func (silent) Handle(*huma.Operation, func(huma.Context))   {}
func (silent) ServeHTTP(http.ResponseWriter, *http.Request) {}

// Build registers each operation that version serves on a Huma API that serves nothing, and states
// it: Huma's own operation, with today's request body and answers in place of the ones Huma would
// derive from the Go types, which hold neither the refusals nor a union's arms.
func Build(version int, inputs Inputs) (Part, error) {
	registry := routing.NewRegistry(inputs.Names)
	config := humaconfig.New(registry)
	config.AllowAdditionalPropertiesByDefault = version == 1
	document := huma.NewAPI(config, silent{})
	b := &builder{registry: registry, version: version}

	served := make([]Operation, 0, len(inputs.Operations))
	for _, operation := range inputs.Operations {
		registered, ok := operation.Facts.Registration(version)
		if !ok {
			continue
		}
		operation.Facts.Huma = registered
		if err := b.register(document, operation); err != nil {
			return Part{}, fmt.Errorf("%s %s: %w", registered.Method, registered.Path, err)
		}
		served = append(served, operation)
	}

	// The pass finishes the schemas that the registry holds when it runs, so the two that the document
	// itself names are in it first, and an advised answer copies a finished one.
	b.hold(routing.ErrorBody{})
	registry.Schema(inputs.Sets.WriteRecipients, true, "")
	routing.FinishSchemas(registry, version, inputs.Sets)
	if err := b.readComponents(inputs.Sets.WriteRecipients); err != nil {
		return Part{}, err
	}
	paths := map[string]map[string]json.RawMessage{}
	for _, operation := range served {
		registered := operation.Facts.Huma
		stated, err := b.state(document.OpenAPI().Paths[registered.Path], operation)
		if err != nil {
			return Part{}, fmt.Errorf("%s %s: %w", registered.Method, registered.Path, err)
		}
		if paths[registered.Path] == nil {
			paths[registered.Path] = map[string]json.RawMessage{}
		}
		paths[registered.Path][strings.ToLower(registered.Method)] = stated
	}
	schemas := make(map[string]json.RawMessage, len(b.components))
	for name, component := range b.components {
		encoded, err := encode(component)
		if err != nil {
			return Part{}, fmt.Errorf("write the schema %s: %w", name, err)
		}
		schemas[name] = encoded
	}
	return Part{Paths: paths, Schemas: schemas}, nil
}

type builder struct {
	version    int
	registry   huma.Registry
	components map[string]map[string]any
	recipients map[string]any
	plain      map[string]any
}

// register puts operation on document with its parameters and extensions, and each type of its body
// and its answers in the registry.
func (b *builder) register(document huma.API, operation Operation) error {
	facts, registered := operation.Facts, operation.Facts.Huma
	registered.Parameters = routing.PathParameters(registered.Path)
	if facts.Query != nil {
		query, err := b.queryParameters(facts)
		if err != nil {
			return fmt.Errorf("its Query: %w", err)
		}
		registered.Parameters = append(registered.Parameters, query...)
	}
	if !facts.Policy.NoSession {
		registered.Parameters = append(registered.Parameters, routing.SessionParameter())
	}
	registered.Extensions = operation.Extensions
	facts.Register(document, registered)

	for _, value := range slices.Concat([]any{facts.Body.Type}, slices.Collect(maps.Values(facts.Body.Arms))) {
		b.hold(value)
	}
	for _, entry := range operation.Responses {
		for _, body := range entry.Bodies {
			for _, value := range slices.Concat([]any{body.Body, body.Advice}, body.OtherAdvice) {
				b.hold(value)
			}
		}
	}
	return nil
}

func (b *builder) queryParameters(facts routing.OperationFacts) ([]*huma.Param, error) {
	if !facts.Decoded() {
		return routing.UndecodedQueryParameters(b.registry, facts.Query)
	}
	query, err := routing.CompileQuery(reflect.TypeOf(facts.Query))
	if err != nil {
		return nil, err
	}
	return routing.QueryParameters(query, facts.Policy.List), nil
}

func (b *builder) hold(value any) {
	if value != nil {
		b.registry.Schema(reflect.TypeOf(value), true, "")
	}
}

// readComponents reads the finished component schemas as JSON, in which the compositions that both
// parts of the document share are written.
func (b *builder) readComponents(recipients reflect.Type) error {
	var err error
	if b.plain, err = b.schema(routing.ErrorBody{}); err != nil {
		return err
	}
	if b.recipients, err = jsonMap(b.registry.Schema(recipients, true, "")); err != nil {
		return err
	}
	b.components = map[string]map[string]any{}
	for name, schema := range b.registry.Map() {
		if b.components[name], err = jsonMap(schema); err != nil {
			return fmt.Errorf("read the schema %s: %w", name, err)
		}
	}
	if name, named := referenced(b.recipients); named {
		b.components[name]["description"] = routing.WriteRecipientAnswerDescription
	}
	return nil
}

func (b *builder) state(item *huma.PathItem, operation Operation) (json.RawMessage, error) {
	methods, err := jsonMap(item)
	if err != nil {
		return nil, err
	}
	stated := methods[strings.ToLower(operation.Facts.Huma.Method)].(map[string]any)
	delete(stated, "requestBody")
	body, err := b.requestBody(operation.Facts)
	if err != nil {
		return nil, fmt.Errorf("its Body: %w", err)
	}
	if body != nil {
		stated["requestBody"] = body
	}
	responses := map[string]any{"default": map[string]any{
		"description": routing.DefaultRefusalDescription,
		"content":     map[string]any{"application/json": map[string]any{"schema": b.plain}},
	}}
	for _, entry := range operation.Responses {
		if responses[fmt.Sprint(entry.Status)], err = b.response(entry); err != nil {
			return nil, fmt.Errorf("its answer %d: %w", entry.Status, err)
		}
	}
	stated["responses"] = responses
	return encodeEntry("", stated)
}

func (b *builder) requestBody(facts routing.OperationFacts) (map[string]any, error) {
	body := facts.Body
	content := map[string]any{}
	switch body.Kind {
	case routing.BodyNone:
		return nil, nil
	case routing.BodyBytes:
		return map[string]any{"description": body.Opaque, "content": map[string]any{"application/json": map[string]any{
			"schema": map[string]any{"type": "object", "additionalProperties": map[string]any{}},
		}}}, nil
	case routing.BodyStateUnion, routing.BodyKindUnion:
		arms, mapping, err := routing.GroupArms(slices.Sorted(maps.Keys(body.Arms)),
			func(value string) reflect.Type { return reflect.TypeOf(body.Arms[value]) },
			func(value string) (map[string]any, error) { return b.schema(body.Arms[value]) })
		if err != nil {
			return nil, err
		}
		key := "state"
		if body.Kind == routing.BodyKindUnion {
			key = "kind"
		}
		content["application/json"] = map[string]any{"schema": routing.UnionSchema(arms, mapping, key, routing.PatternNames(facts.Huma.Path, key))}
	default:
		if body.Type != nil {
			schema, err := b.schema(body.Type)
			if err != nil {
				return nil, err
			}
			content["application/json"] = map[string]any{"schema": schema}
		}
		if body.Kind == routing.BodyUpload {
			content["multipart/form-data"] = map[string]any{"schema": routing.MultipartSchema(body.WritesContent)}
		}
	}
	stated := map[string]any{"content": content}
	if !body.Optional {
		stated["required"] = true
	}
	return stated, nil
}

func (b *builder) response(entry routing.ResponseEntry) (map[string]any, error) {
	bodies := make([]map[string]any, 0, len(entry.Bodies))
	for index, body := range entry.Bodies {
		schema, err := b.answer(body)
		if err != nil {
			return nil, err
		}
		if entry.Nullable && index == 0 {
			schema = routing.NullableSchema(schema)
		}
		if entry.Recipients {
			schema, err = routing.RecipientAnswer(schema, b.recipients,
				func(name string) map[string]any { return b.components[name] }, b.nameRecipients)
			if err != nil {
				return nil, err
			}
		}
		bodies = append(bodies, schema)
	}
	return routing.StatusResponse(entry, bodies, b.plain)
}

// nameRecipients gives the object component name its write_recipients member, and reports whether
// it is one.
func (b *builder) nameRecipients(name string) bool {
	properties, ok := b.components[name]["properties"].(map[string]any)
	if ok {
		properties["write_recipients"] = b.recipients
	}
	return ok
}

func (b *builder) answer(body routing.StatusBody) (map[string]any, error) {
	payload, err := b.schema(body.Body)
	if err != nil || body.Advice == nil {
		return payload, err
	}
	var advices []map[string]any
	var names []string
	for _, advice := range slices.Concat([]any{body.Advice}, body.OtherAdvice) {
		schema, err := b.schema(advice)
		if err != nil {
			return nil, err
		}
		name, named := referenced(schema)
		if !named {
			return nil, fmt.Errorf("the advice %T is no named struct: each advice shape is a schema of its own", advice)
		}
		advices, names = append(advices, schema), append(names, name)
	}
	if b.version == 1 {
		return routing.AdvisedV1(payload, routing.AdviceSchema(advices)), nil
	}
	of, named := referenced(payload)
	if !named {
		return nil, fmt.Errorf("%T is advised and no named struct: an advised answer's payload is a schema of its own", body.Body)
	}
	name := routing.AdvisedName(of, names)
	if taken := b.registry.Map()[name]; taken != nil {
		return nil, fmt.Errorf("the advised answer %s is a name a type already takes", name)
	}
	if b.components[name] == nil {
		if b.components[name], err = routing.AdvisedV2(b.components[of], routing.AdviceSchema(advices)); err != nil {
			return nil, fmt.Errorf("%s: %w", of, err)
		}
	}
	return map[string]any{"$ref": routing.SchemaPrefix + name}, nil
}

func (b *builder) schema(value any) (map[string]any, error) {
	return jsonMap(b.registry.Schema(reflect.TypeOf(value), true, ""))
}

func referenced(schema map[string]any) (name string, named bool) {
	reference, _ := schema["$ref"].(string)
	return strings.CutPrefix(reference, routing.SchemaPrefix)
}

func jsonMap(value any) (map[string]any, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var read map[string]any
	return read, json.Unmarshal(encoded, &read)
}

// encode writes value with no HTML escape, as the old emitter writes its document.
func encode(value any) (json.RawMessage, error) {
	var written bytes.Buffer
	encoder := json.NewEncoder(&written)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSpace(written.Bytes()), nil
}
