package routing

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
)

func startsWith[I any](policy Policy, form BodyForm, change func(*Operation[I, struct{}])) Binding {
	op := Operation[I, struct{}]{Huma: huma.Operation{Method: http.MethodPost, Path: "/started"}, Policy: policy, Body: form}
	op.Policy.Versions = OnlyV2
	if change != nil {
		change(&op)
	}
	return Bind(op, func(context.Context, *I) (*struct{}, error) { return nil, nil }, Hooks{})
}

type checkedFlag string

func (*checkedFlag) Resolve(huma.Context) []error { return nil }

type PageKeys struct {
	Limit     int              `query:"limit" minimum:"1" maximum:"200" default:"50"`
	PageToken Optional[string] `query:"page_token"`
}

type eitherBody struct {
	Name string `json:"name"`
}

func (eitherBody) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeObject, OneOf: []*huma.Schema{{Type: huma.TypeObject}, {Type: huma.TypeObject, MinProperties: new(1)}}}
}

func TestTheServerRefusesAtTheStartAnInputThatItsReaderCannotRead(t *testing.T) {
	union := BodyForm{Kind: BodyKindUnion, Arms: map[string]reflect.Type{"a": reflect.TypeFor[boundBody]()}}
	orders := func(names ...string) Policy {
		var policy Policy
		for _, name := range names {
			policy.Orders = append(policy.Orders, keyset.Order{Name: name, Columns: []keyset.Column{{SQL: "t.id"}}})
		}
		return policy
	}
	ofOneIssue := Policy{Owner: OwnerKeys{In: PartQuery, Keys: []OwnerKey{{Name: "issue", Of: ProjectPathIssue}}}}
	type sorted struct {
		PageKeys
		Sort string `query:"sort" enum:"name,-name" default:"name"`
	}
	for _, test := range []struct {
		name    string
		binding Binding
		byHuma  string
		decoded string
	}{
		{"an address that /api/v1 has too", startsWith(Policy{}, BodyForm{}, func(op *Operation[struct{}, struct{}]) { op.Policy.Versions = 0 }), "neither OnlyV2 nor OnlyInternal", ""},
		{"an address of /api/v2 alone", startsWith[struct{}](Policy{}, BodyForm{}, nil), "", ""},
		{"an address of /api/internal alone", startsWith(Policy{}, BodyForm{}, func(op *Operation[struct{}, struct{}]) { op.Policy.Versions = OnlyInternal }), "", ""},
		{"a union", startsWith[struct{ Body any }](Policy{}, union, nil), "one of several types", ""},
		{"an upload", startsWith[struct {
			Body boundBody
			File UploadFile
		}](Policy{}, BodyForm{}, nil), "", ""},
		{"an upload whose body is a oneOf", startsWith[struct {
			Body eitherBody
			File UploadFile
		}](Policy{}, BodyForm{}, nil), "a oneOf", ""},
		{"an upload whose body is a list", startsWith[struct {
			Body []string
			File UploadFile
		}](Policy{}, BodyForm{}, nil), "a list", ""},
		{"an upload whose body has a member file", startsWith[struct {
			Body struct {
				File string `json:"file"`
			}
			File UploadFile
		}](Policy{}, BodyForm{}, nil), "the member file", ""},
		{"an upload whose body has a member upload_source", startsWith[struct {
			Body struct {
				Source string `json:"upload_source"`
			}
			File UploadFile
		}](Policy{}, BodyForm{}, nil), "the member upload_source", ""},
		{"an upload whose body is sensitive", startsWith[struct {
			Body boundBody
			File UploadFile
		}](Policy{}, BodyForm{Sensitive: true}, nil), "Sensitive", ""},
		{"an upload with no body", startsWith[struct{ File UploadFile }](Policy{}, BodyForm{}, nil), "no Body", ""},
		{"a request that its module reads", startsWith[struct{}](Policy{Undecoded: true}, BodyForm{}, nil).WithInputReader(func(*http.Request) (any, error) { return nil, nil }), "Undecoded", ""},
		{"a judge", startsWith[struct{}](Policy{Judge: &JudgeAdmission{Queries: []url.Values{{}}}}, BodyForm{}, nil), "", ""},
		{"a body that the operation states by hand", startsWith(Policy{}, BodyForm{}, func(op *Operation[struct{ Body boundBody }, struct{}]) {
			op.Huma.RequestBody = &huma.RequestBody{}
		}), "beside its input's", ""},
		{"a pointer for a key", startsWith[struct {
			Issue *string `query:"issue"`
		}](Policy{}, BodyForm{}, nil), "routing.Optional", ""},
		{"a default for an Optional", startsWith[struct {
			Issue Optional[string] `query:"issue" default:"x"`
		}](Policy{}, BodyForm{}, nil), "never be absent", "never be absent"},
		{"a limit that its List does not bound", startsWith[struct {
			Limit int `query:"limit" minimum:"1" maximum:"100" default:"50"`
		}](Policy{}, BodyForm{}, nil), `maximum "100"`, `maximum "100"`},
		{"a list that counts, and a limit of 1", startsWith[struct{ PageKeys }](Policy{List: ListBounds{Default: 50, Max: 200, Counts: true}, OwnPage: func(url.Values) bool { return true }}, BodyForm{}, nil), `minimum "1"`, `minimum "1"`},
		{"a page token with no order", startsWith[struct{ PageKeys }](Policy{}, BodyForm{}, nil), "no order", "no order"},
		{"a read at a past time with no as_of", startsWith[struct{}](Policy{Read: Read{AsOf: AsOfAnswers}}, BodyForm{}, nil), "takes as_of: false", "takes as_of: false"},
		{"an as_of that no policy answers", startsWith[struct{ PastTime }](Policy{}, BodyForm{}, nil), "takes as_of: true", "takes as_of: true"},
		{"an order with no page token", startsWith[struct{}](orders("name"), BodyForm{}, nil), "declares no limit", ""},
		{"a sort of an order that it does not declare", startsWith[sorted](orders("made"), BodyForm{}, nil), "its sort takes name", "its sort takes name"},
		{"an order that its sort does not take", startsWith[sorted](orders("name", "made"), BodyForm{}, nil), "the order made", "the order made"},
		{"several orders and no sort", startsWith[struct{ PageKeys }](orders("name", "made"), BodyForm{}, nil), "no sort", "no sort"},
		{"a Resolve", startsWith[ExclusiveFilters](Policy{}, BodyForm{}, nil), "", "has a Resolve"},
		{"a Resolve inside the body", startsWith[struct {
			Body *struct{ Filters []ExclusiveFilters }
		}](Policy{}, BodyForm{}, nil), "", "has a Resolve"},
		{"a Resolve of a parameter's own type", startsWith[struct {
			Flag checkedFlag `query:"flag"`
		}](Policy{}, BodyForm{}, nil), "", "checkedFlag has a Resolve"},
		{"a Resolve of a list's member", startsWith[struct {
			Flags []checkedFlag `query:"flags"`
		}](Policy{}, BodyForm{}, nil), "", "checkedFlag has a Resolve"},
		{"a Resolve of a parameter's own type beside its default and a body", startsWith[struct {
			Flag checkedFlag `query:"flag" default:"yes"`
			Body *boundBody
		}](Policy{}, BodyForm{}, nil), "sees the default", "checkedFlag has a Resolve"},
		{"a list of booleans", startsWith[struct {
			Ready []bool `query:"ready"`
		}](Policy{}, BodyForm{}, nil), "no value", "no value"},
		{"the header Accept", startsWith[struct {
			Accept string `header:"Accept"`
		}](Policy{}, BodyForm{}, nil), "Accept", "Accept"},
		{"a Resolve beside a default and a body", startsWith[struct {
			ExclusiveFilters
			Whole bool `query:"whole" default:"true"`
			Body  *boundBody
		}](Policy{}, BodyForm{}, nil), "sees the default", "has a Resolve"},
		{"a sort with no default", startsWith[struct {
			PageKeys
			Sort string `query:"sort" enum:"name,-name"`
		}](orders("name"), BodyForm{}, nil), "its sort has no default", "its sort has no default"},
		{"a sort with a default that it does not take", startsWith[struct {
			PageKeys
			Sort string `query:"sort" enum:"name,-name" default:"made"`
		}](orders("name"), BodyForm{}, nil), `the default "made"`, `the default "made"`},
		{"a sort that can be absent", startsWith[struct {
			PageKeys
			Sort Optional[string] `query:"sort" enum:"name"`
		}](orders("name"), BodyForm{}, nil), "its sort is a", "its sort is a"},
		{"a page whose limit can be absent", startsWith[struct {
			Limit     Optional[int]    `query:"limit" minimum:"1"`
			PageToken Optional[string] `query:"page_token"`
		}](Policy{List: ListBounds{Default: 50, Whole: true}, Orders: orders("name").Orders}, BodyForm{}, nil), "its limit is a", "its limit is a"},
		{"a default for the offset", startsWith[struct {
			Offset int `query:"offset" minimum:"0" default:"5"`
		}](Policy{}, BodyForm{}, nil), `its offset has the default "5"`, `its offset has the default "5"`},
		{"a number in the path of a request that its module reads", startsWith(Policy{Undecoded: true}, BodyForm{}, func(op *Operation[struct {
			Row int `path:"row"`
		}, struct{}]) {
			op.Huma.Path = "/started/{row}"
		}).WithInputReader(func(*http.Request) (any, error) { return nil, nil }), "Undecoded", "text alone"},
		{"a header that is a number", startsWith[struct {
			Depth int `header:"Depth"`
		}](Policy{}, BodyForm{}, nil), "", "text alone"},
		{"an owner key that its query does not take", startsWith[struct {
			Project Optional[string] `query:"project"`
		}](ofOneIssue, BodyForm{}, nil), "its owner key issue is no field of its query", "its owner key issue is no field of its query"},
		{"an owner key that is a number", startsWith[struct {
			Issue int `query:"issue"`
		}](ofOneIssue, BodyForm{}, nil), "issue holds no single text", "issue holds no single text"},
		{"an owner key with a default", startsWith[struct {
			Issue string `query:"issue" default:"CORE-1"`
		}](ofOneIssue, BodyForm{}, nil), "its owner key issue has a default", "its owner key issue has a default"},
		{"an owner key that the request can leave out", startsWith[struct {
			Issue Optional[string] `query:"issue"`
		}](ofOneIssue, BodyForm{}, nil), "", ""},
		{"text, a list, a page and a body", startsWith[struct {
			PageKeys
			PastTime
			Issue  Optional[string] `query:"issue"`
			Labels []string         `query:"labels"`
			Body   *boundBody
		}](Policy{Read: Read{AsOf: AsOfAnswers}, OwnPage: func(url.Values) bool { return true }}, BodyForm{}, nil), "", ""},
	} {
		for reader, want := range map[string]string{"Huma": test.byHuma, "the decoder": test.decoded} {
			binding := test.binding
			if reader == "the decoder" {
				binding = binding.AtServedAddress()
			}
			err := Compose(humago.New(http.NewServeMux(), readConfig()), testLayer(nil, func(*http.Request) *Request { return &Request{} }, nil), []Binding{binding})
			if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "POST /started")) {
				t.Errorf("%s, which %s reads: the composition answered %v, want a refusal that says %q", test.name, reader, err, want)
			}
		}
	}
	both := startsWith(Policy{}, BodyForm{}, func(op *Operation[struct {
		Issue *string `query:"issue"`
	}, struct{}]) {
		op.Policy.Versions = 0
	}).HumaReadsV2()
	err := Compose(humago.New(http.NewServeMux(), readConfig()), testLayer(nil, func(*http.Request) *Request { return &Request{} }, nil), []Binding{both})
	if err == nil || !strings.Contains(err.Error(), "at /api/v2/started") || !strings.Contains(err.Error(), "routing.Optional") {
		t.Errorf("a pointer for a key that Huma reads at /api/v2 alone: the composition answered %v, want a refusal that names that address", err)
	}
}
