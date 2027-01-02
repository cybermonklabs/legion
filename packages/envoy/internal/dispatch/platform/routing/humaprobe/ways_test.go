package humaprobe

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// servedWith is served with a layer of ours before Huma and the members optional or required.
func servedWith(t *testing.T, optional bool, before func(huma.API) func(http.Handler) http.Handler, bindings ...routing.Binding) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	config := humaconfig.New(routing.NewRegistry(nil))
	config.Formats["application/json"] = huma.Format{Marshal: config.Formats["application/json"].Marshal, Unmarshal: json.Unmarshal}
	config.FieldsOptionalByDefault, config.AllowAdditionalPropertiesByDefault = optional, true
	api := humaconfig.API(mux, config)
	layer := routing.Layer{
		Needs: func(routing.OperationFacts) routing.HookNeeds { return routing.HookNeeds{} },
		Chain: func(routing.OperationFacts) func(http.Handler) http.Handler {
			return func(h http.Handler) http.Handler { return h }
		},
		Request: func(r *http.Request) *routing.Request {
			return &routing.Request{PathValue: r.PathValue, Headers: r.Header}
		},
	}
	if err := routing.Compose(api, layer, bindings); err != nil {
		t.Fatal(err)
	}
	if before == nil {
		return mux
	}
	return before(api)(mux)
}

// joinedLists joins the values of a list that the document states without explode, which Huma reads
// from its first key alone.
func joinedLists(path string) func(huma.API) func(http.Handler) http.Handler {
	return func(api huma.API) func(http.Handler) http.Handler {
		lists := map[string]bool{}
		for _, parameter := range api.OpenAPI().Paths[path].Get.Parameters {
			if parameter.In == "query" && parameter.Schema.Type == huma.TypeArray && (parameter.Explode == nil || !*parameter.Explode) {
				lists[parameter.Name] = true
			}
		}
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if sent, err := url.ParseQuery(r.URL.RawQuery); err == nil {
					for key, values := range sent {
						if lists[key] && len(values) > 1 {
							sent[key] = []string{strings.Join(values, ",")}
							r.URL.RawQuery = sent.Encode()
						}
					}
				}
				next.ServeHTTP(w, r)
			})
		}
	}
}

type optionals struct {
	Sort  routing.Optional[string]    `query:"sort" enum:"id,-id"`
	Limit routing.Optional[int]       `query:"limit" minimum:"1" maximum:"200"`
	At    routing.Optional[time.Time] `query:"at"`
	Flag  routing.Optional[bool]      `query:"flag"`
	IDs   routing.Optional[[]int64]   `query:"ids" minimum:"1" maxItems:"3"`
	Name  routing.Optional[string]    `query:"name" maxLength:"3"`
	Plain int64                       `query:"plain"`
}

type optionalDefaultText struct {
	Sort routing.Optional[string] `query:"sort" enum:"id,-id" default:"id"`
}

type optionalDefaultNumber struct {
	Limit routing.Optional[int] `query:"limit" default:"50"`
}

type optionalRequired struct {
	Kind routing.Optional[string] `query:"kind" required:"true"`
}

type Middle struct{ Page }

type deep struct{ Middle }

type byPointer struct{ *Page }

type twice struct {
	Page
	Limit int `query:"limit" maximum:"5"`
}

type coded struct{ member, code string }

func (c *coded) Error() string { return c.code + " at " + c.member }

type codedPairs struct {
	Issue    routing.Optional[string] `query:"issue"`
	Artifact routing.Optional[string] `query:"artifact"`
}

func (in *codedPairs) Resolve(huma.Context) []error {
	if in.Issue.Set && in.Artifact.Set {
		return []error{&coded{"artifact", "INVALID_INPUT"}}
	}
	return nil
}

type cutInput struct {
	AsOf string `query:"as_of"`
}

func TestWays(t *testing.T) {
	try := func(name string, make func() routing.Binding, before func(huma.API) func(http.Handler) http.Handler, queries ...string) {
		defer func() {
			if fault := recover(); fault != nil {
				fmt.Printf("EV way %s => panics when it is registered: %v\n", name, fault)
			}
		}()
		handler := servedWith(t, true, before, make())
		for _, query := range queries {
			fmt.Printf("EV way %s ?%s => %s\n", name, clipped(query), clipped(send(handler, http.MethodGet, "/api/v2/form?"+query, "", "")))
		}
	}
	const at = "/form"
	try("lists joined before Huma", func() routing.Binding { return bound[EventsInput](http.MethodGet, at) }, joinedLists("/api/v2/form"),
		"types=a&types=b", "types=a,b&types=c", "types=a,b", "types=&types=a", "ids=1&ids=2", "ids=1,2&ids=3", "ids=1&ids=0", "ids=1&ids="+many, "issue=a&issue=b")
	try("Optional", func() routing.Binding { return bound[optionals](http.MethodGet, at) }, nil,
		"", "sort=-id", "sort=x", "limit=0", "limit=201", "limit=5", "at=2027-01-01T00:00:00Z", "at=x", "flag=false", "flag=0", "ids=1,2", "ids=0", "ids=1,2,3,4", "name=abcd", "plain=0")
	try("Optional text with a default", func() routing.Binding { return bound[optionalDefaultText](http.MethodGet, at) }, nil, "", "sort=id")
	try("Optional number with a default", func() routing.Binding { return bound[optionalDefaultNumber](http.MethodGet, at) }, nil, "", "limit=50")
	try("Optional that is required", func() routing.Binding { return bound[optionalRequired](http.MethodGet, at) }, nil, "", "kind=", "kind=a")
	try("embedded two deep", func() routing.Binding { return bound[deep](http.MethodGet, at) }, nil, "", "limit=7&filter=a", "limit=201")
	try("embedded by pointer", func() routing.Binding { return bound[byPointer](http.MethodGet, at) }, nil, "", "limit=7&filter=a", "limit=201")
	try("one key in two places", func() routing.Binding { return bound[twice](http.MethodGet, at) }, nil, "", "limit=4", "limit=7", "limit=201")
	try("a code from Resolve", func() routing.Binding { return bound[codedPairs](http.MethodGet, at) }, nil, "issue=a", "issue=a&artifact=b")
	try("as_of as a text", func() routing.Binding { return bound[cutInput](http.MethodGet, at) }, nil, "as_of=2027-01-01T00:00:00,5Z", "as_of=2027-01-01", "as_of=")
	for _, optional := range []bool{true, false} {
		handler := servedWith(t, optional, nil, bound[ChangeInput](http.MethodPatch, "/priorities/{id}"))
		for _, body := range []string{`{"title":"New"}`, `{"title":null,"description":null,"owner":"a","rank":null,"expected":null,"actor":null}`} {
			fmt.Printf("EV way members optional by default %t %s => %s\n", optional, body, clipped(send(handler, http.MethodPatch, "/api/v2/priorities/PRIO-1", "application/json", body)))
		}
	}
}

type ServedFilters struct {
	Kind string `query:"kind"`
}

type servedInput struct {
	routing.Chain
	ServedFilters
	Name  string `query:"name"`
	Trees string `header:"Trees"`
}

// TestFill sends a request to an address where today's decoder reads and fill copies.
func TestFill(t *testing.T) {
	schema, err := routing.CompileQuery(routing.QueryOf[servedInput]())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	layer := routing.Layer{
		Needs: func(routing.OperationFacts) routing.HookNeeds { return routing.HookNeeds{} },
		Chain: func(routing.OperationFacts) func(http.Handler) http.Handler {
			return func(h http.Handler) http.Handler { return h }
		},
		Request: func(r *http.Request) *routing.Request {
			value := reflect.New(schema.Type).Elem()
			for _, field := range schema.Fields {
				values, present := r.URL.Query()[field.Key]
				if _, refusal := field.Decode(values, present, value.FieldByIndex(field.Index), routing.ListBounds{}); refusal != nil {
					t.Fatal(refusal)
				}
			}
			return &routing.Request{Query: value.Interface(), PathValue: r.PathValue, Headers: r.Header}
		},
	}
	op := routing.DeclarePlain(routing.NewSet("probe", routing.Policy{}), routing.Operation[servedInput, Answer]{Huma: huma.Operation{Method: http.MethodGet, Path: "/form"}})
	binding := routing.BindDecoded(op, func(_ context.Context, in *servedInput) (*Answer, error) {
		answer := &Answer{}
		answer.Body.Read = fmt.Sprintf("name=%q kind=%q header=%q", in.Name, in.Kind, in.Trees)
		return answer, nil
	}, routing.Hooks{})
	if err := routing.Compose(humaconfig.API(mux, humaconfig.New(routing.NewRegistry(nil))), layer, []routing.Binding{binding}); err != nil {
		t.Fatal(err)
	}
	withHeader := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Trees", "1")
		mux.ServeHTTP(w, r)
	})
	fmt.Printf("EV fill ?name=a&kind=b with the header Trees: 1 => %s\n", send(withHeader, http.MethodGet, "/api/v2/form?name=a&kind=b", "", ""))
}
