package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type censusLevel int

type censusInts struct {
	Plain     int         `json:"plain"`
	Maybe     *int        `json:"maybe" nullable:"true"`
	Untagged  *int        `json:"untagged"`
	Omitted   *int        `json:"omitted,omitempty"`
	List      []int       `json:"list"`
	Wide      int64       `json:"wide"`
	WideList  []int64     `json:"wide_list"`
	MaybeWide *int64      `json:"maybe_wide"`
	Level     censusLevel `json:"level"`
}

// TestSchemaCensus prints; it is in no commit that lands.
func TestSchemaCensus(t *testing.T) {
	reached := map[reflect.Type]bool{}
	var named []any
	hooks := openAPIHookRoutes(apiV2)
	for _, route := range openAPIRoutes(apiV2) {
		if !route.columns || hooks[route.Method+" "+route.Pattern] {
			continue
		}
		shape := route.shape()
		named = append(named, shape.Request, shape.Response, shape.Advice)
		named = append(named, shape.OtherAdvice...)
		named = append(named, openAPIUnionArms(route)...)
		for _, answer := range slices.Concat(shape.Also, shape.Refusals) {
			named = append(named, answer.Body, answer.Advice)
			named = append(named, answer.OtherAdvice...)
		}
	}
	registry := routing.NewRegistry(SchemaNames())
	for _, value := range named {
		if value == nil {
			continue
		}
		of := reflect.TypeOf(value)
		openAPIReach(of, reached, nil)
		func() {
			defer func() {
				if fault := recover(); fault != nil {
					fmt.Printf("CENSUS-PANIC %s: %v\n", of, fault)
				}
			}()
			registry.Schema(of, true, "")
		}()
	}
	sets, err := SchemaSets(2, nil)
	if err != nil {
		t.Fatal(err)
	}
	routing.FinishSchemas(registry, 2, sets)

	members := map[string]int{}
	holders := map[string]map[string]bool{}
	for of := range reached {
		for _, field := range openAPIObjectFields(of) {
			kind := field.Type.String()
			switch {
			case strings.TrimLeft(kind, "*[]") == "int" || strings.TrimLeft(kind, "*[]") == "int64":
			case field.Type.Kind() == reflect.Int, field.Type.Kind() == reflect.Pointer && field.Type.Elem().Kind() == reflect.Int:
				kind = "defined int " + kind
			default:
				continue
			}
			if openAPIOmitsEmpty(field.Tag.Get("json")) {
				kind += " omitempty"
			}
			members[kind]++
			if holders[kind] == nil {
				holders[kind] = map[string]bool{}
			}
			holders[kind][of.String()] = true
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(members)) {
		fmt.Printf("CENSUS-INT %s: %d members in %d types\n", kind, members[kind], len(holders[kind]))
	}

	emitter, _ := newOpenAPIEmitter(apiV1, nil)
	if _, err := emitter.schema(censusInts{}); err != nil {
		t.Fatal(err)
	}
	old, err := json.Marshal(emitter.reflector.SpecEns().ComponentsEns().Schemas["CensusInts"])
	fmt.Printf("CENSUS-OLD %s %v\n", old, err)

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
	place := regexp.MustCompile(`/(properties|items|anyOf|oneOf|allOf|additionalProperties)/[^/]+`)
	kinds := map[string]int{}
	compared, differing := 0, 0
	for _, name := range slices.Sorted(maps.Keys(registry.Map())) {
		committed, held := today.Components.Schemas[name]
		if !held {
			fmt.Printf("CENSUS-ABSENT %s\n", name)
			continue
		}
		compared++
		built, err := json.Marshal(registry.Map()[name])
		if err != nil {
			t.Fatal(err)
		}
		differences := routing.ClientShapeDiff(committed, built)
		if len(differences) > 0 {
			differing++
		}
		for _, difference := range differences {
			pointer, how, _ := strings.Cut(difference, ": ")
			keyword := place.ReplaceAllString(pointer, "")
			kinds[keyword+" "+how]++
			fmt.Printf("CENSUS-PLACE %s%s\n", name, difference)
		}
	}
	fmt.Printf("CENSUS %d components compared, %d differ\n", compared, differing)
	for _, kind := range slices.SortedFunc(maps.Keys(kinds), func(a, b string) int { return kinds[b] - kinds[a] }) {
		fmt.Printf("CENSUS-KIND %d %.300s\n", kinds[kind], kind)
	}
}
