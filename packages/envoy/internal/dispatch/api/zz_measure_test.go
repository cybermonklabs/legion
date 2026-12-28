package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc"
	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc/humadoctest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// This file prints numbers for a table. No commit that lands holds it.

func measuredValues() []any {
	var named []any
	hooks := openAPIHookRoutes(apiV2)
	for _, route := range openAPIRoutes(apiV2) {
		if !route.columns || hooks[route.Method+" "+route.Pattern] {
			continue
		}
		shape := route.shape()
		named = append(append(named, shape.Request, shape.Response, shape.Advice), shape.OtherAdvice...)
		named = append(named, openAPIUnionArms(route)...)
		for _, answer := range slices.Concat(shape.Also, shape.Refusals) {
			named = append(append(named, answer.Body, answer.Advice), answer.OtherAdvice...)
		}
	}
	return slices.DeleteFunc(named, func(value any) bool { return value == nil })
}

func TestMeasureSchemas(t *testing.T) {
	registry := routing.NewRegistry(SchemaNames())
	for _, value := range measuredValues() {
		registry.Schema(reflect.TypeOf(value), true, "")
	}
	sets, err := SchemaSets(2, nil)
	if err != nil {
		t.Fatal(err)
	}
	routing.FinishSchemas(registry, 2, sets)
	files, err := RenderOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	var today struct {
		Components struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(files[1].Bytes, &today); err != nil {
		t.Fatal(err)
	}
	var revised map[string]any
	if err := json.Unmarshal(files[1].Bytes, &revised); err != nil {
		t.Fatal(err)
	}
	formats := 0
	var placed []map[string]any
	for _, name := range slices.Sorted(maps.Keys(registry.Map())) {
		committed, held := today.Components.Schemas[name]
		if !held {
			continue
		}
		if built := registry.TypeFromRef(routing.SchemaPrefix + name); built != nil && built.Kind() == reflect.Struct {
			for _, field := range reflect.VisibleFields(built) {
				tag := field.Tag.Get("json")
				member, _, _ := strings.Cut(tag, ",")
				if member == "" {
					member = field.Name
				}
				fmt.Printf("M-FIELD %s %s %s.%s %s json:%q nullable:%q\n", name, member, built, field.Name, strings.ReplaceAll(field.Type.String(), " ", ""), tag, field.Tag.Get("nullable"))
			}
		}
		built, err := json.Marshal(registry.Map()[name])
		if err != nil {
			t.Fatal(err)
		}
		for _, difference := range routing.ClientShapeDiff(committed, built) {
			fmt.Printf("M-PLACE %s%s\n", name, difference)
			pointer, how, _ := strings.Cut(difference, ": ")
			if strings.HasPrefix(how, "absent against ") && (strings.HasSuffix(pointer, "/format") || strings.HasSuffix(pointer, "/maximum")) {
				node := revised["components"].(map[string]any)["schemas"].(map[string]any)[name]
				parts := strings.Split(strings.TrimPrefix(pointer, "/"), "/")
				for _, part := range parts[:len(parts)-1] {
					node, _ = node.(map[string]any)[part]
				}
				var value any
				if object, ok := node.(map[string]any); ok && json.Unmarshal([]byte(strings.TrimPrefix(how, "absent against ")), &value) == nil {
					object[parts[len(parts)-1]] = value
					formats++
					placed = append(placed, object)
				}
			}
		}
	}
	fmt.Printf("M-FORMATS %d keywords set in the revised document\n", formats)
	if err := os.WriteFile("/tmp/kf-base.json", files[1].Bytes, 0o600); err != nil {
		t.Fatal(err)
	}
	var written bytes.Buffer
	encoder := json.NewEncoder(&written)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(revised); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("/tmp/kf-revised.json", written.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	// A document that no answer with one of these numbers holds to, for the tour to refuse.
	for _, place := range placed {
		place["type"] = "string"
	}
	written.Reset()
	if err := encoder.Encode(revised); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("/tmp/kf-control.json", written.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMeasureGuard(t *testing.T) {
	hooks := openAPIHookRoutes(apiV2)
	var operations []StampedOperation
	var facts []routing.OperationFacts
	for _, route := range openAPIRoutes(apiV2) {
		if !route.columns || hooks[route.Method+" "+route.Pattern] {
			continue
		}
		body := route.Body
		body.WritesContent = route.WritesContent
		stated := routing.Operation[struct{}, struct{}]{
			Huma:   huma.Operation{Method: route.Method, Path: strings.TrimPrefix(route.Pattern, versionPrefix(apiV2)), Description: route.Description},
			Policy: route.policy(), Query: route.Query, Body: body, Answers: answerSetOf(route.Shape),
		}.Facts()
		facts = append(facts, stated)
		operations = append(operations, StampedOperation{ApproveStates: route.ApproveStates, Facts: stated})
	}
	sets, err := SchemaSets(2, operations)
	if err != nil {
		t.Fatal(err)
	}
	inputs := humadoc.Inputs{Names: SchemaNames(), Sets: sets}
	for _, operation := range operations {
		extensions, answers := operation.Document(2)
		inputs.Operations = append(inputs.Operations, humadoc.Operation{Facts: operation.Facts, Extensions: extensions, Responses: answers})
	}
	part, err := humadoc.Build(2, inputs)
	if err != nil {
		t.Fatal(err)
	}
	faults, uncompared := humadoctest.MemberFaults(2, facts, part.Schemas, SchemaNames())
	for _, fault := range faults {
		fmt.Println("G-FAULT", fault)
	}
	for _, left := range uncompared {
		fmt.Println("G-LEFT", left)
	}
	fmt.Printf("G-TOTAL %d faults, %d uncompared, %d operations\n", len(faults), len(uncompared), len(facts))
}
