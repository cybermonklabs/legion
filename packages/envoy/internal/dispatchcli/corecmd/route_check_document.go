package corecmd

import (
	"encoding/json"
	"errors"
	"strings"
)

type routeDocument struct {
	Paths      map[string]map[string]json.RawMessage `json:"paths"`
	Components struct {
		Schemas map[string]*routeSchema `json:"schemas"`
	} `json:"components"`
}

type routeSchema struct {
	Ref        string                     `json:"$ref"`
	Properties map[string]json.RawMessage `json:"properties"`
	AllOf      []*routeSchema             `json:"allOf"`
	AnyOf      []*routeSchema             `json:"anyOf"`
	OneOf      []*routeSchema             `json:"oneOf"`
}

type routeParameter struct {
	In   string `json:"in"`
	Name string `json:"name"`
}

type routeOperation struct {
	QueryKeys   []string
	BodyMembers []string
}

func parseRouteDocument(body []byte) (routeDocument, error) {
	var document routeDocument
	if err := json.Unmarshal(body, &document); err != nil {
		return routeDocument{}, err
	}
	if document.Paths == nil {
		return routeDocument{}, errors.New("the OpenAPI document has no paths object")
	}
	return document, nil
}

func (d routeDocument) Operation(method, path string) (routeOperation, bool) {
	entry := d.Paths[path]
	data, found := entry[strings.ToLower(method)]
	if !found {
		return routeOperation{}, false
	}
	var op struct {
		Parameters  []routeParameter `json:"parameters"`
		RequestBody struct {
			Content map[string]struct {
				Schema *routeSchema `json:"schema"`
			} `json:"content"`
		} `json:"requestBody"`
	}
	if err := json.Unmarshal(data, &op); err != nil || string(data) == "null" {
		return routeOperation{}, false
	}
	var inherited []routeParameter
	if data, ok := entry["parameters"]; ok && json.Unmarshal(data, &inherited) != nil {
		return routeOperation{}, false
	}
	var result routeOperation
	for _, parameter := range append(inherited, op.Parameters...) {
		if parameter.In == "query" {
			result.QueryKeys = append(result.QueryKeys, parameter.Name)
		}
	}
	seen := make(map[*routeSchema]bool)
	for _, media := range op.RequestBody.Content {
		d.addBodyMembers(media.Schema, seen, &result.BodyMembers)
	}
	return result, true
}

func (d routeDocument) addBodyMembers(schema *routeSchema, seen map[*routeSchema]bool, members *[]string) {
	if schema == nil || seen[schema] {
		return
	}
	seen[schema] = true
	for key := range schema.Properties {
		*members = append(*members, key)
	}
	if name, ok := strings.CutPrefix(schema.Ref, "#/components/schemas/"); ok {
		name = strings.NewReplacer("~1", "/", "~0", "~").Replace(name)
		d.addBodyMembers(d.Components.Schemas[name], seen, members)
	}
	for _, alternatives := range [][]*routeSchema{schema.AllOf, schema.AnyOf, schema.OneOf} {
		for _, part := range alternatives {
			d.addBodyMembers(part, seen, members)
		}
	}
}
