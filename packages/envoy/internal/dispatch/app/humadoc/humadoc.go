// Package humadoc builds the part of Dispatch's OpenAPI document that states the modules' Huma
// operations. It compiles no handler and no store: what only package api derives of an operation,
// its extensions and its answers, comes in as values (Inputs), which package app passes on.
package humadoc

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/invocations"
	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operation is one operation of a module's set at one version of the API, with the facts of it that
// package api derives there.
type Operation struct {
	Facts        routing.OperationFacts
	Version      int
	Extensions   map[string]any
	Responses    []routing.ResponseEntry
	KeptRefusals map[int][]any
	Form         refusalform.Form
	Keyed        bool
}

// Inputs are what Build states. Names are the schema names that a type's own name method and name do
// not give, and Sets the schema sets of the document built.
type Inputs struct {
	Operations []Operation
	Names      map[reflect.Type]string
	Sets       routing.SchemaSets
}

// Part is the Huma part of one document: each operation by its path and its lower-case
// method, and each component schema by its name. RefusalCodes are the codes with their statuses that
// its operations add to a document that lists the codes of its own operations alone.
type Part struct {
	Paths        map[string]map[string]json.RawMessage
	Schemas      map[string]json.RawMessage
	RefusalCodes map[string]any
}

type silent struct{}

func (silent) Handle(*huma.Operation, func(huma.Context))   {}
func (silent) ServeHTTP(http.ResponseWriter, *http.Request) {}

// Build registers each operation that is served at its Version on a Huma API that serves nothing, and
// states it: Huma's own operation, with the request body and the answers that the route table's
// emitter states in place of the ones Huma would derive from the Go types, which hold neither the
// refusals nor a union's arms. The schemas have the form of version's document.
//
// An explicit schema in an operation's RequestBody replaces the generated schema for that media
// type; the other media types keep theirs.
//
// routing.FinishSchemas finishes the schemas that the registry holds when it runs, so the two that
// the document itself names, the plain refusal and the recipients of a write, are in it before.
func Build(version int, inputs Inputs) (Part, error) {
	registry := routing.NewRegistry(inputs.Names)
	config := humaconfig.New(registry)
	config.FieldsOptionalByDefault = false
	config.AllowAdditionalPropertiesByDefault = version == 1
	document := huma.NewAPI(config, silent{})
	b := &builder{registry: registry, version: version}

	served := make([]Operation, 0, len(inputs.Operations))
	for _, operation := range inputs.Operations {
		facts, ok := operation.Facts.At(operation.Version)
		if !ok {
			continue
		}
		operation.Facts = facts
		if err := b.register(document, operation); err != nil {
			return Part{}, fmt.Errorf("%s %s: %w", facts.Huma.Method, facts.Huma.Path, err)
		}
		served = append(served, operation)
	}

	b.hold(refusalform.ErrorBody{})
	if slices.ContainsFunc(served, func(operation Operation) bool { return operation.Form == refusalform.V2Problem }) {
		b.hold(dispatchwire.Problem{})
	}
	if slices.ContainsFunc(served, func(operation Operation) bool { return operation.Keyed }) {
		b.hold(invocations.Step{})
	}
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
		if routing.IsUnnamed(name) {
			continue
		}
		encoded, err := json.Marshal(component)
		if err != nil {
			return Part{}, fmt.Errorf("write the schema %s: %w", name, err)
		}
		schemas[name] = encoded
	}
	part := Part{Paths: paths, Schemas: schemas}
	if missing := part.missingSchemas(); len(missing) > 0 {
		return Part{}, fmt.Errorf("the document refers to the schemas %s and holds none of that name", strings.Join(missing, ", "))
	}
	return part, nil
}

var schemaReference = regexp.MustCompile(`"\$ref": *"` + regexp.QuoteMeta(routing.SchemaPrefix) + `([^"]+)"`)

func (part Part) missingSchemas() []string {
	missing := map[string]bool{}
	read := func(stated json.RawMessage) {
		for _, reference := range schemaReference.FindAllSubmatch(stated, -1) {
			if name := string(reference[1]); part.Schemas[name] == nil {
				missing[name] = true
			}
		}
	}
	for _, methods := range part.Paths {
		for _, operation := range methods {
			read(operation)
		}
	}
	for _, schema := range part.Schemas {
		read(schema)
	}
	return slices.Sorted(maps.Keys(missing))
}

type builder struct {
	version    int
	registry   huma.Registry
	components map[string]map[string]any
	recipients map[string]any
	plain      map[string]any
}

// register states the parameters of a request that Huma reads from the operation's input, as Huma
// registers it, and those of any other from the decoder's read of the same input.
func (b *builder) register(document huma.API, operation Operation) error {
	facts, registered := operation.Facts, operation.Facts.Huma
	byHuma := facts.Reader == routing.ReadByHuma
	registered.Parameters = nil
	if !byHuma {
		registered.Parameters = routing.PathParameters(registered.Path)
	}
	if facts.Query != nil && !byHuma {
		query, err := b.queryParameters(facts)
		if err != nil {
			return fmt.Errorf("its Query: %w", err)
		}
		registered.Parameters = append(registered.Parameters, query...)
	}
	registered.Extensions = operation.Extensions
	registered.RequestBody = nil
	facts.Huma = registered
	facts.Register(document, facts)
	stated := routing.RegisteredOperation(document, registered)
	if operation.Keyed {
		stated.Parameters = append(stated.Parameters, routing.KeyedWriteParameters(facts.Policy.RequiresRequestKey)...)
	}
	if !facts.Policy.NoSession {
		stated.Parameters = append(stated.Parameters, routing.SessionParameter())
	}

	b.hold(facts.Body.Type)
	for _, arm := range facts.Body.Arms {
		b.hold(reflect.Zero(arm).Interface())
	}
	for _, entry := range operation.Responses {
		for _, body := range entry.Bodies {
			for _, value := range slices.Concat([]any{body.Body, body.Advice}, body.OtherAdvice) {
				b.hold(value)
			}
		}
	}
	for _, refusals := range operation.KeptRefusals {
		for _, body := range refusals {
			b.hold(body)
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

func (b *builder) readComponents(recipients reflect.Type) error {
	var err error
	if b.plain, err = b.schema(refusalform.ErrorBody{}); err != nil {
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
	if name, named := routing.ComponentName(b.recipients); named {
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
	refusals := routing.RefusalSchemas{Components: b, Form: operation.Form, Plain: b.plain}
	if operation.Form == refusalform.V2Problem {
		if refusals.Problem, err = b.schema(dispatchwire.Problem{}); err != nil {
			return nil, err
		}
	}
	if operation.Keyed {
		if refusals.Step, err = b.schema(invocations.Step{}); err != nil {
			return nil, err
		}
	}
	answers, err := refusals.Answers(operation.Responses, operation.KeptRefusals, b.schema, b.bodies)
	if err != nil {
		return nil, err
	}
	if stated["responses"], err = jsonMap(answers); err != nil {
		return nil, err
	}
	return encodeEntry("", stated)
}

func (b *builder) requestBody(facts routing.OperationFacts) (map[string]any, error) {
	body := facts.Body
	content := map[string]any{}
	switch body.Kind {
	case routing.BodyNone:
		return nil, nil
	case routing.BodyStateUnion, routing.BodyKindUnion:
		arms, mapping, err := routing.GroupArms(slices.Sorted(maps.Keys(body.Arms)),
			func(value string) reflect.Type { return body.Arms[value] },
			func(value string) (map[string]any, error) {
				return b.schema(reflect.Zero(body.Arms[value]).Interface())
			})
		if err != nil {
			return nil, err
		}
		content["application/json"] = map[string]any{"schema": routing.UnionBody(body, facts.Huma.Path, arms, mapping)}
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
	if facts.Huma.RequestBody != nil {
		if text := facts.Huma.RequestBody.Description; text != "" {
			stated["description"] = text
		}
		for media, stated := range facts.Huma.RequestBody.Content {
			if stated == nil || stated.Schema == nil {
				continue
			}
			schema, err := jsonMap(stated.Schema)
			if err != nil {
				return nil, fmt.Errorf("its %s schema: %w", media, err)
			}
			content[media] = map[string]any{"schema": schema}
		}
	}
	if !body.Optional {
		stated["required"] = true
	}
	return stated, nil
}

func (b *builder) bodies(entry routing.ResponseEntry) ([]map[string]any, error) {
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
	return bodies, nil
}

// Component answers the schema itself, which no caller changes.
func (b *builder) Component(name string) (map[string]any, error) { return b.components[name], nil }

// Declare gives name to the schema that derive makes, where the document states none under it yet.
func (b *builder) Declare(name string, derive func() (map[string]any, error)) error {
	if b.registry.Map()[name] != nil {
		return fmt.Errorf("the schema %s is a name a type already takes", name)
	}
	if b.components[name] != nil {
		return nil
	}
	schema, err := derive()
	if err != nil {
		return err
	}
	b.components[name] = schema
	return nil
}

func (b *builder) nameRecipients(name string) bool {
	properties, ok := b.components[name]["properties"].(map[string]any)
	if ok {
		properties[routing.RecipientsMember] = b.recipients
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
		name, named := routing.ComponentName(schema)
		if !named {
			return nil, fmt.Errorf("the advice %T is no named struct: each advice shape is a schema of its own", advice)
		}
		advices, names = append(advices, schema), append(names, name)
	}
	if b.version == 1 {
		return routing.AdvisedV1(payload, routing.AdviceSchema(advices)), nil
	}
	of, named := routing.ComponentName(payload)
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
	return jsonMap(routing.InPlace(b.registry, b.registry.Schema(reflect.TypeOf(value), true, "")))
}

func jsonMap(value any) (map[string]any, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var read map[string]any
	err = json.Unmarshal(encoded, &read)
	nullFirst(read)
	return read, err
}

func nullFirst(stated any) {
	switch stated := stated.(type) {
	case map[string]any:
		if types, several := stated["type"].([]any); several && len(types) == 2 && types[1] == "null" && types[0] != "array" && types[0] != "object" {
			slices.Reverse(types)
		}
		for _, member := range stated {
			nullFirst(member)
		}
	case []any:
		for _, item := range stated {
			nullFirst(item)
		}
	}
}
