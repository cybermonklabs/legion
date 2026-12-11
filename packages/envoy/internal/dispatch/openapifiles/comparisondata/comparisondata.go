// Package comparisondata holds the shared corpus types and deterministic generator for R44 row
// N-7112-4, outside the sameoutput directories so every declaration inside sameoutput is an old
// copy or a comparison test.
package comparisondata

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"

	"github.com/swaggest/openapi-go/openapi31"
)

// Seed is the fixed seed required by R44 row N-7112-4.
const Seed uint64 = 6472

// GeneratedCount is the number of seeded random documents required by R44 row N-7112-4, beside
// the fixed boundary cases that GenerateSpecs puts first.
const GeneratedCount = 1000

// RecordedMeta holds the openapi version and info extracted from one recorded Dispatch document.
type RecordedMeta struct {
	OpenAPI string         `json:"openapi"`
	Info    openapi31.Info `json:"info"`
}

// NamedSpec is one generated OpenAPI specification and its stable replayable name.
type NamedSpec struct {
	Name string
	Spec *openapi31.Spec
}

// GeneratedDocument is one entry of the shared inputs file that the Go comparison writes and the
// TypeScript comparison reads: the generated document as the new whole-document writer emits it,
// and the per-entry files that the retained old Go Split produces from it.
type GeneratedDocument struct {
	Name     string            `json:"name"`
	Document string            `json:"document"`
	Files    map[string]string `json:"files"`
}

// GeneratedCorpus is the shared JSON file of row N-7112-4's fixed boundary cases and 1,000 seeded
// documents.
type GeneratedCorpus struct {
	Comment   string              `json:"//"`
	Seed      uint64              `json:"seed"`
	Documents []GeneratedDocument `json:"documents"`
}

// ExtractRecordedMeta decodes the openapi and info fields of one recorded OpenAPI JSON document.
func ExtractRecordedMeta(raw []byte) (RecordedMeta, error) {
	var meta RecordedMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return RecordedMeta{}, fmt.Errorf("decode recorded OpenAPI metadata: %w", err)
	}
	return meta, nil
}

// GenerateSpecs deterministically constructs the fixed boundary cases, then count OpenAPI 3.1
// specifications drawn from seed, using the recorded documents' openapi and info. The fixed cases
// take none of count. Together they cover every edge case named in R44 row N-7112-4: unusual key
// characters (/, {, }, %, ~, ., spaces, <, >, &, U+2028 and non-ASCII text), numeric response
// codes beside default, component sections beside schemas, and empty paths and components.
func GenerateSpecs(seed uint64, count int, metas []RecordedMeta) ([]NamedSpec, error) {
	if len(metas) == 0 {
		return nil, fmt.Errorf("at least one recorded OpenAPI metadata entry is required")
	}
	rng := rand.New(rand.NewPCG(seed, 0))

	pathSegments := []string{
		"items",
		"{id}",
		"{key}",
		"a%20b",
		"50%off",
		"v1~beta",
		"file.v2",
		"with space",
		"a<b&c>d",
		"line\u2028sep",
		"café",
		"日本語",
		"Ελληνικά",
		"тест",
		"naïve~1.0",
	}
	componentTokens := []string{
		"Item",
		"Path/Like",
		"{Braced}",
		"Pct%Name",
		"Tilde~One",
		"Dot.Name",
		"Space Name",
		"Html<Tag>&Value>",
		"Line\u2028Break",
		"CaféSchema",
		"日本語型",
		"Ελληνικό",
		"Кириллица",
	}
	componentSections := []string{
		"headers",
		"parameters",
		"responses",
		"schemas",
		"securitySchemes",
		"x-refusal-codes",
	}
	responseCodes := []string{"200", "201", "204", "400", "404", "409", "500"}

	makeOp := func(id string, includeDefault bool, codes []string, desc string) *openapi31.Operation {
		opID := id
		opDesc := desc
		respMap := map[string]openapi31.ResponseOrReference{}
		for _, code := range codes {
			respMap[code] = openapi31.ResponseOrReference{
				Response: &openapi31.Response{
					Description: fmt.Sprintf("status %s for %s", code, desc),
				},
			}
		}
		responses := &openapi31.Responses{
			MapOfResponseOrReferenceValues: respMap,
		}
		if includeDefault {
			responses.Default = &openapi31.ResponseOrReference{
				Response: &openapi31.Response{
					Description: fmt.Sprintf("default error for %s", desc),
				},
			}
		}
		return &openapi31.Operation{
			ID:          &opID,
			Description: &opDesc,
			Responses:   responses,
		}
	}

	makeSpec := func(meta RecordedMeta, pathItems map[string]openapi31.PathItem, components map[string]any) *openapi31.Spec {
		spec := &openapi31.Spec{
			Openapi: meta.OpenAPI,
			Info:    meta.Info,
			Paths:   &openapi31.Paths{},
		}
		if len(pathItems) > 0 {
			spec.Paths.MapOfPathItemValues = pathItems
		}
		if len(components) == 0 {
			spec.Components = &openapi31.Components{}
		} else {
			spec.WithMapOfAnythingItem("components", components)
		}
		return spec
	}

	// Deterministic boundary cases first so every required edge case is guaranteed present.
	fixed := [...]NamedSpec{
		NamedSpec{
			Name: fmt.Sprintf("generated 0 (seed %d): empty paths and empty components", seed),
			Spec: makeSpec(metas[0], nil, nil),
		},
		NamedSpec{
			Name: fmt.Sprintf("generated 1 (seed %d): empty paths with populated components", seed),
			Spec: makeSpec(metas[len(metas)-1], nil, map[string]any{
				"schemas": map[string]any{
					"Dot.Name/{Braced}%~ <a&b>\u2028日本語": map[string]any{
						"type":        "object",
						"description": "edge <chars> & \u2028 café",
					},
				},
				"x-refusal-codes": map[string]any{
					"NOT_FOUND": 404,
				},
			}),
		},
		NamedSpec{
			Name: fmt.Sprintf("generated 2 (seed %d): populated paths with empty components", seed),
			Spec: makeSpec(metas[0], map[string]openapi31.PathItem{
				"/api/{id}/a%b~c.d e<f>&g\u2028café/日本語": {
					Get: makeOp("getAllChars", true, []string{"200", "400", "500"}, "a<b&c>\u2028日本語"),
				},
			}, nil),
		},
		NamedSpec{
			Name: fmt.Sprintf("generated 3 (seed %d): multiple component sections beside schemas and default with numeric codes", seed),
			Spec: makeSpec(metas[len(metas)-1], map[string]openapi31.PathItem{
				"/api/v2/{key}/items": {
					Get:  makeOp("getItems", true, []string{"200", "404"}, "default before numeric"),
					Post: makeOp("postItems", true, []string{"201", "400", "409"}, "create <item> & verify"),
				},
			}, map[string]any{
				"headers": map[string]any{
					"X-Rate~Limit.1": map[string]any{"description": "rate limit <remaining>"},
				},
				"parameters": map[string]any{
					"Page%Param": map[string]any{"name": "page", "in": "query"},
				},
				"responses": map[string]any{
					"Empty Section": map[string]any{"description": "shared \u2028 response"},
				},
				"schemas": map[string]any{
					"ErrorBody": map[string]any{"type": "object"},
				},
				"securitySchemes": map[string]any{},
				"x-refusal-codes": map[string]any{
					"BAD_INPUT": 400,
				},
			}),
		},
		NamedSpec{
			Name: fmt.Sprintf("generated 4 (seed %d): paths U+E000 beside U+10000", seed),
			Spec: makeSpec(metas[0], map[string]openapi31.PathItem{
				"/\ue000":     {Get: makeOp("getBMP", true, []string{"200"}, "U+E000")},
				"/\U00010000": {Get: makeOp("getSupplementary", true, []string{"200"}, "U+10000")},
			}, nil),
		},
		NamedSpec{
			Name: fmt.Sprintf("generated 5 (seed %d): components.schemas U+E000 beside U+10000", seed),
			Spec: makeSpec(metas[0], nil, map[string]any{
				"schemas": map[string]any{
					"\ue000":     map[string]any{"type": "string"},
					"\U00010000": map[string]any{"type": "string"},
				},
			}),
		},
		NamedSpec{
			Name: fmt.Sprintf("generated 6 (seed %d): combined paths and components U+E000 beside U+10000", seed),
			Spec: makeSpec(metas[0], map[string]openapi31.PathItem{
				"/\ue000":     {Get: makeOp("getBMP", true, []string{"200"}, "U+E000")},
				"/\U00010000": {Get: makeOp("getSupplementary", true, []string{"200"}, "U+10000")},
			}, map[string]any{
				"schemas": map[string]any{
					"\ue000":     map[string]any{"type": "string"},
					"\U00010000": map[string]any{"type": "string"},
				},
			}),
		},
	}

	specs := append(make([]NamedSpec, 0, len(fixed)+count), fixed[:]...)
	for i := len(fixed); i < len(fixed)+count; i++ {
		meta := metas[rng.IntN(len(metas))]

		var pathItems map[string]openapi31.PathItem
		// ~10% empty paths.
		if rng.IntN(10) != 0 {
			numPaths := 1 + rng.IntN(3)
			pathItems = make(map[string]openapi31.PathItem, numPaths)
			for p := range numPaths {
				segs := 1 + rng.IntN(3)
				parts := make([]string, segs)
				for s := range segs {
					parts[s] = pathSegments[rng.IntN(len(pathSegments))]
				}
				key := "/" + strings.Join(parts, "/")
				includeDefault := rng.IntN(4) != 0
				numCodes := 1 + rng.IntN(3)
				codes := make([]string, 0, numCodes)
				for range numCodes {
					codes = append(codes, responseCodes[rng.IntN(len(responseCodes))])
				}
				desc := pathSegments[rng.IntN(len(pathSegments))]
				item := openapi31.PathItem{
					Get: makeOp(fmt.Sprintf("opGet%d_%d", i, p), includeDefault, codes, desc),
				}
				if rng.IntN(3) == 0 {
					item.Post = makeOp(fmt.Sprintf("opPost%d_%d", i, p), rng.IntN(2) == 0, []string{"201", "400"}, desc)
				}
				pathItems[key] = item
			}
		}

		var components map[string]any
		// ~10% empty components.
		if rng.IntN(10) != 0 {
			numSections := 1 + rng.IntN(3)
			components = make(map[string]any, numSections)
			for range numSections {
				section := componentSections[rng.IntN(len(componentSections))]
				if section == "x-refusal-codes" {
					entries := map[string]any{}
					if rng.IntN(5) != 0 {
						entries[fmt.Sprintf("CODE_%d", rng.IntN(20))] = 400 + rng.IntN(100)
					}
					components[section] = entries
					continue
				}
				numEntries := rng.IntN(3)
				entries := make(map[string]any, numEntries)
				for range numEntries {
					name := componentTokens[rng.IntN(len(componentTokens))]
					if rng.IntN(2) == 0 {
						name += "_" + componentTokens[rng.IntN(len(componentTokens))]
					}
					entries[name] = map[string]any{
						"type":        "string",
						"description": fmt.Sprintf("%s %s", section, name),
					}
				}
				components[section] = entries
			}
		}

		specs = append(specs, NamedSpec{
			Name: fmt.Sprintf("generated %d (seed %d)", i, seed),
			Spec: makeSpec(meta, pathItems, components),
		})
	}

	return specs, nil
}
