package routing

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

type listedPage struct {
	Limit  int `query:"limit" doc:"The most paints on the page."`
	Offset int `query:"offset"`
}

type paintsQuery struct {
	State string `query:"state" enum:"open,closed" default:"open" doc:"The paints in this state."`
	listedPage
	Sort    QuerySort           `query:"sort" enum:"name,updated_at" default:"-updated_at"`
	Labels  []string            `query:"labels,comma"`
	IDs     []string            `query:"id" required:"true"`
	Parent  QueryFilter[string] `query:"parent"`
	Since   *time.Time          `query:"since"`
	Depth   *int                `query:"depth" min:"1" max:"2147483647"`
	Pending *bool               `query:"pending"`
	Include []string            `query:"include" enum:"body,text" renders:"body"`
}

func TestTheParametersStateWhatTheDecoderReads(t *testing.T) {
	compiled := func(query any) QuerySchema {
		schema, err := CompileQuery(reflect.TypeOf(query))
		if err != nil {
			t.Fatal(err)
		}
		return schema
	}
	const session = `{"name":"session","in":"query","description":"the session the caller's credential acts for, where that credential proved none; a credential that proved a session is refused a parameter naming another (403 ACTOR_SESSION_MISMATCH)","schema":{"type":"string"}}`
	list := ListBounds{Default: 20, Max: 100}
	limited, err := json.Marshal("The most paints on the page. " + IncludedPageText(list, []string{"body"}) + RendersEachRowText([]string{"body"}) + ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name       string
		parameters []*huma.Param
		want       []string
	}{
		{"path values in the pattern's order", PathParameters("/api/v2/projects/{key}/paints/{id}"), []string{
			`{"name":"key","in":"path","required":true,"schema":{"type":"string"}}`,
			`{"name":"id","in":"path","required":true,"schema":{"type":"string"}}`,
		}},
		{"a query of every kind in its struct's order", QueryParameters(compiled(paintsQuery{}), list), []string{
			`{"name":"state","in":"query","description":"The paints in this state.","schema":{"type":"string","enum":["open","closed"],"default":"open"}}`,
			`{"name":"limit","in":"query","description":` + string(limited) + `,"schema":{"type":"integer","minimum":1,"maximum":100,"default":20}}`,
			`{"name":"offset","in":"query","schema":{"type":"integer","minimum":0,"default":0}}`,
			`{"name":"sort","in":"query","schema":{"type":"string","enum":["name","-name","updated_at","-updated_at"],"default":"-updated_at"}}`,
			`{"name":"labels","in":"query","schema":{"type":"array","items":{"type":"string"}},"x-comma-list":true}`,
			`{"name":"id","in":"query","required":true,"schema":{"type":"array","items":{"type":"string"}}}`,
			`{"name":"parent","in":"query","schema":{"anyOf":[{"type":"string"},{"const":"none"}]}}`,
			`{"name":"since","in":"query","schema":{"type":"string","format":"date-time"}}`,
			`{"name":"depth","in":"query","schema":{"type":"integer","minimum":1,"maximum":2147483647}}`,
			`{"name":"pending","in":"query","schema":{"type":"boolean"}}`,
			`{"name":"include","in":"query","schema":{"type":"array","items":{"type":"string","enum":["body","text"]}}}`,
		}},
		{"a list that answers whole", QueryParameters(compiled(listedPage{}), ListBounds{Whole: true}), []string{
			`{"name":"limit","in":"query","description":"The most paints on the page.","schema":{"type":"integer","minimum":1}}`,
			`{"name":"offset","in":"query","schema":{"type":"integer","minimum":0,"default":0}}`,
		}},
		{"the session of an operation that lists no codes", []*huma.Param{SessionParameter(map[string]any{"x-auth": "any"})}, []string{session}},
		{"the session where another is refused", []*huma.Param{SessionParameter(map[string]any{"x-refusal-codes": map[string]any{"ACTOR_SESSION_MISMATCH": 403}})}, []string{session}},
		{"the session where another is not refused", []*huma.Param{SessionParameter(map[string]any{"x-refusal-codes": map[string]any{"NOT_FOUND": 404}})}, []string{
			`{"name":"session","in":"query","description":"the session the caller's credential acts for, where that credential proved none","schema":{"type":"string"}}`,
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			requireParameters(t, test.parameters, test.want)
		})
	}
}

type windowQueryParams struct {
	Window int64    `query:"window" min:"1" max:"720" default:"24"`
	State  string   `query:"state" enum:"open,closed" required:"true"`
	Before *int     `query:"before"`
	Labels []string `query:"labels" enum:"a,b"`
}

func TestTheParametersOfAnUndecodedOperationAreItsStructs(t *testing.T) {
	registry := NewRegistry(nil)
	stated, err := UndecodedQueryParameters(registry, windowQueryParams{})
	if err != nil {
		t.Fatal(err)
	}
	requireParameters(t, stated, []string{
		`{"name":"window","in":"query","schema":{"type":"integer","minimum":1,"maximum":720,"default":24}}`,
		`{"name":"state","in":"query","required":true,"schema":{"type":"string","enum":["open","closed"]}}`,
		`{"name":"before","in":"query","schema":{"type":"integer"}}`,
		`{"name":"labels","in":"query","schema":{"type":"array","items":{"type":"string","enum":["a","b"]}}}`,
	})
	for name, params := range map[string]any{
		"no struct":           "window",
		"a field with no key": struct{ Window int }{},
		"a bound that is no integer": struct {
			Window int `query:"window" min:"one"`
		}{},
		"a bound on a string": struct {
			State string `query:"state" max:"3"`
		}{},
		"a default on a string": struct {
			State string `query:"state" default:"open"`
		}{},
	} {
		if _, err := UndecodedQueryParameters(registry, params); err == nil {
			t.Errorf("%s is stated, want it refused", name)
		}
	}
}

func requireParameters(t *testing.T, parameters []*huma.Param, stated []string) {
	t.Helper()
	if len(parameters) != len(stated) {
		t.Fatalf("%d parameters, want %d", len(parameters), len(stated))
	}
	for index, parameter := range parameters {
		written, err := json.Marshal(parameter)
		if err != nil {
			t.Fatal(err)
		}
		var got, want any
		if err := json.Unmarshal(written, &got); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(stated[index]), &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("parameter %d is %s, want %s", index, written, stated[index])
		}
	}
}
