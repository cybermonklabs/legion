package routing

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

type listedPage struct {
	Limit  int `query:"limit"`
	Offset int `query:"offset"`
}

// paintsQuery holds a key of each kind the decoder reads, in an order that is not its keys'.
type paintsQuery struct {
	State string `query:"state" enum:"open,closed" default:"open"`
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
	limited, err := json.Marshal(IncludedPageText(list, []string{"body"}) + RendersEachRowText([]string{"body"}) + ".")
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
			`{"name":"state","in":"query","schema":{"type":"string","enum":["open","closed"],"default":"open"}}`,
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
			`{"name":"limit","in":"query","schema":{"type":"integer","minimum":1}}`,
			`{"name":"offset","in":"query","schema":{"type":"integer","minimum":0,"default":0}}`,
		}},
		{"the session", []*huma.Param{SessionParameter()}, []string{session}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if len(test.parameters) != len(test.want) {
				t.Fatalf("%d parameters, want %d", len(test.parameters), len(test.want))
			}
			for index, parameter := range test.parameters {
				written, err := json.Marshal(parameter)
				if err != nil {
					t.Fatal(err)
				}
				var got, want any
				if err := json.Unmarshal(written, &got); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal([]byte(test.want[index]), &want); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("parameter %d is %s, want %s", index, written, test.want[index])
				}
			}
		})
	}
}
