// Package humaprobe sends real requests to the lists of events and of a priority's acts, and to the
// change of a priority, each declared with an ordinary Huma input, and prints what Huma reads.
package humaprobe

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type EventsInput struct {
	routing.Chain
	Issue        routing.Optional[string]    `query:"issue"`
	Artifact     routing.Optional[string]    `query:"artifact"`
	After        routing.Optional[int64]     `query:"after" minimum:"0"`
	Before       routing.Optional[int64]     `query:"before" minimum:"0"`
	AfterSeq     routing.Optional[int64]     `query:"after_seq" minimum:"0"`
	IDs          []int64                     `query:"ids" minimum:"1" maxItems:"50"`
	Types        []string                    `query:"types" maxItems:"50"`
	ExcludeTypes []string                    `query:"exclude_types" maxItems:"50"`
	Sort         string                      `query:"sort" enum:"id,-id" default:"id"`
	Limit        int                         `query:"limit" minimum:"1" maximum:"1000" default:"1000"`
	Offset       int                         `query:"offset" minimum:"0"`
	AsOf         routing.Optional[time.Time] `query:"as_of"`
}

type ActsInput struct {
	routing.Chain
	ID        string                   `path:"id"`
	Limit     int                      `query:"limit" minimum:"1" maximum:"200" default:"50"`
	PageToken routing.Optional[string] `query:"page_token"`
	Sort      string                   `query:"sort" enum:"at,-at" default:"-at"`
}

type Rank struct {
	Before *string `json:"before"`
	After  *string `json:"after"`
}

type Expected struct {
	Title       json.RawMessage `json:"title"`
	Description json.RawMessage `json:"description"`
}

type Writer struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type Change struct {
	Title       *string   `json:"title" maxLength:"200"`
	Description *string   `json:"description"`
	Owner       *string   `json:"owner"`
	Rank        *Rank     `json:"rank"`
	Expected    *Expected `json:"expected"`
	Actor       *Writer   `json:"actor"`
}

type ChangeInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body Change
}

type Answer struct {
	Body struct {
		Read string `json:"read"`
	}
}

// refusal is every fault that Huma found, as it found it.
type refusal struct {
	status int
	text   string
}

func (r *refusal) Error() string  { return r.text }
func (r *refusal) GetStatus() int { return r.status }

func init() {
	humaconfig.SetErrors(func(_ huma.Context, status int, message string, errs ...error) huma.StatusError {
		text := message
		for _, err := range errs {
			if detail, ok := errors.AsType[*huma.ErrorDetail](err); ok {
				text += fmt.Sprintf(" | %s: %s", detail.Location, detail.Message)
				continue
			}
			text += " | " + err.Error()
		}
		return &refusal{status: status, text: text}
	})
}

func (r *refusal) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]string{"refused": r.text})
}

func shown(value reflect.Value) string {
	var parts []string
	for index := range value.NumField() {
		field, held := value.Type().Field(index), value.Field(index)
		if field.Type == reflect.TypeFor[routing.Chain]() {
			continue
		}
		if field.Anonymous {
			parts = append(parts, shown(held))
			continue
		}
		text := fmt.Sprintf("%v", held.Interface())
		switch held.Kind() {
		case reflect.Slice:
			text = fmt.Sprintf("%q", held.Interface())
			if held.Type().Elem().Kind() != reflect.String {
				text = fmt.Sprint(held.Interface())
			}
			if held.IsNil() {
				text = "nil"
			}
		case reflect.Struct:
			if set := held.FieldByName("Set"); set.IsValid() {
				if !set.Bool() {
					continue
				}
				text = fmt.Sprintf("set(%v)", held.FieldByName("Value").Interface())
			}
		}
		if field.Name == "Body" {
			raw, _ := json.Marshal(held.Interface())
			text = string(raw)
		}
		if text == "nil" || held.IsZero() {
			continue
		}
		parts = append(parts, field.Name+"="+text)
	}
	return strings.Join(parts, " ")
}

func bound[I any](method, path string) routing.Binding {
	op := routing.DeclarePlain(routing.NewSet("probe", routing.Policy{}), routing.Operation[I, Answer]{Huma: huma.Operation{Method: method, Path: path}})
	return routing.BindPlain(op, func(_ context.Context, in *I) (*Answer, error) {
		answer := &Answer{}
		answer.Body.Read = shown(reflect.ValueOf(in).Elem())
		return answer, nil
	}, routing.Hooks{})
}

func served(t *testing.T, bindings ...routing.Binding) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	config := humaconfig.New(routing.NewRegistry(nil))
	config.Formats["application/json"] = huma.Format{Marshal: config.Formats["application/json"].Marshal, Unmarshal: json.Unmarshal}
	config.FieldsOptionalByDefault, config.AllowAdditionalPropertiesByDefault = true, true
	layer := routing.Layer{
		Needs: func(routing.OperationFacts) routing.HookNeeds { return routing.HookNeeds{} },
		Chain: func(routing.OperationFacts) func(http.Handler) http.Handler {
			return func(h http.Handler) http.Handler { return h }
		},
		Request: func(r *http.Request) *routing.Request {
			return &routing.Request{PathValue: r.PathValue, Headers: r.Header}
		},
	}
	if err := routing.Compose(humaconfig.API(mux, config), layer, bindings); err != nil {
		t.Fatal(err)
	}
	return mux
}

func send(handler http.Handler, method, target, kind, body string) string {
	r := httptest.NewRequest(method, "/", strings.NewReader(body))
	r.URL.Path, r.URL.RawQuery, _ = strings.Cut(target, "?")
	if kind != "" {
		r.Header.Set("Content-Type", kind)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	var answer struct{ Read, Refused string }
	raw, _ := io.ReadAll(w.Body)
	if err := json.Unmarshal(raw, &answer); err != nil {
		return fmt.Sprintf("%d %s", w.Code, raw)
	}
	return fmt.Sprintf("%d %s", w.Code, cmp.Or(answer.Refused, answer.Read, "(nothing set)"))
}

const many = "1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17,18,19,20,21,22,23,24,25,26,27,28,29,30,31,32,33,34,35,36,37,38,39,40,41,42,43,44,45,46,47,48,49,50,51"

var eventQueries = []string{
	"", "issue=KEY-1", "issue=", "issue", "issue=KEY-1&issue=KEY-2", "issue=&issue=KEY-1", "artifact=", "issue=KEY-1&artifact=DOC",
	"issue=KEY-1&types=", "issue=KEY-1&types", "issue=KEY-1&types=issue.created,comment.created", "issue=KEY-1&types=issue.created&types=comment.created",
	"issue=KEY-1&types=issue.created,", "issue=KEY-1&types=not.a.type",
	"ids=1,2", "ids=1&ids=2", "ids=", "ids=0", "ids=1,,2", "ids=1,%202", "ids=x", "ids=9223372036854775808", "ids=" + many,
	"limit=0", "limit=1001", "issue=KEY-1&limit=201", "limit=", "limit", "limit=x", "limit=5&limit=6", "limit=%2B5", "limit=+5", "limit=05", "limit=5.0", "limit=1e1",
	"offset=-1", "offset=",
	"after=0", "after=-1", "after=", "after", "after=x", "after=9223372036854775807", "after=9223372036854775808", "after=1&after=2", "issue=KEY-1&after=1&after_seq=1",
	"sort=id", "sort=-id", "sort=", "sort=seq", "sort=id&sort=-id", "sort=-id,id",
	"as_of=2027-01-01T00:00:00Z", "as_of=2027-01-01T00:00:00.5Z", "as_of=2027-01-01T00:00:00.123456789Z", "as_of=2027-01-01T02:00:00%2B02:00", "as_of=2027-01-01T02:00:00+02:00",
	"as_of=2027-01-01T00:00:00", "as_of=2027-01-01", "as_of=2027-01-01t00:00:00z", "as_of=2027-01-01T00:00:00,5Z", "as_of=2027-01-01%2000:00:00Z", "as_of=", "as_of=0000-06-01T00:00:00Z",
	"as_of=2027-01-01T00:00:00Z&as_of=2026-12-31T00:00:00Z", "as_of=1798761600",
	"nope=1", "nope", "zope=1&nope=2&mope=3", "Limit=5", "session=s-1", "session=s-1&session=s-2", "page_token=x",
	"issue=%zz", "limit=%zz", "nope=%zz", "after=1;limit=2", "%69ssue=KEY-1", "limit=0&after=x", "sort=x&after=x&limit=0",
}

var actQueries = []string{
	"", "limit=0", "limit=201", "limit=200", "limit=", "sort=at", "sort=-at", "sort=", "sort=rank", "offset=1", "page_token=", "page_token=x", "page_token=a&page_token=b", "nope=1",
}

var changes = []string{
	`{"title":"New"}`, `{"title":null}`, `{"title":null,"owner":"ann"}`, `{"owner":null,"title":"New"}`, `{"description":null,"title":"New"}`,
	`{"rank":null,"title":"New"}`, `{"rank":{"before":null,"after":"PRIO-2"}}`, `{"rank":{"before":null,"after":null}}`, `{"rank":{}}`,
	`{"expected":null,"title":"New"}`, `{"expected":{"title":"Old"},"title":"New"}`, `{"expected":{"title":["Old","Older"]},"title":"New"}`, `{"expected":{"title":null},"title":"New"}`, `{"expected":{"title":5},"title":"New"}`,
	`{"actor":null,"title":"New"}`, `{}`, `null`, ``, ` `, `[]`, `"text"`, `{`, `{"title":"New"} {"title":"Newer"}`, `{"title":"New"} x`, `{"title":"One","title":"Two"}`,
	`{"Title":"New"}`, `{"TITLE":5}`, `{"title":5}`, `{"title":["New"]}`, `{"nope":1,"title":"New"}`, `{"title":"a\u0000b"}`, `{"title":"a\ud800b"}`, `{"title":""}`,
	`{"title":"` + strings.Repeat("a", 201) + `"}`, `{"description":"` + strings.Repeat("a", 2<<20) + `"}`,
}

func clipped(text string) string {
	if len(text) > 170 {
		return text[:170] + "…"
	}
	return text
}

func TestHumaReads(t *testing.T) {
	handler := served(t, bound[EventsInput](http.MethodGet, "/events"), bound[ActsInput](http.MethodGet, "/priorities/{id}/acts"), bound[ChangeInput](http.MethodPatch, "/priorities/{id}"))
	for _, query := range eventQueries {
		fmt.Printf("EV events ?%s => %s\n", clipped(query), clipped(send(handler, http.MethodGet, "/api/v2/events?"+query, "", "")))
	}
	for _, query := range actQueries {
		fmt.Printf("EV acts ?%s => %s\n", query, clipped(send(handler, http.MethodGet, "/api/v2/priorities/PRIO-1/acts?"+query, "", "")))
	}
	for _, body := range changes {
		fmt.Printf("EV patch %s => %s\n", clipped(body), clipped(send(handler, http.MethodPatch, "/api/v2/priorities/PRIO-1", "application/json", body)))
	}
	for _, kind := range []string{"", "text/plain", "application/json; charset=utf-8", "application/merge-patch+json"} {
		fmt.Printf("EV patch as %q => %s\n", kind, clipped(send(handler, http.MethodPatch, "/api/v2/priorities/PRIO-1", kind, `{"title":"New"}`)))
	}
}

type page struct {
	Limit  int                      `query:"limit" minimum:"1" maximum:"200" default:"50"`
	Filter routing.Optional[string] `query:"filter"`
}

type Page page

type hiddenEmbed struct{ page }

type shownEmbed struct{ Page }

type exploded struct {
	Comma   []string `query:"comma"`
	Each    []string `query:"each,explode"`
	Numbers []int    `query:"numbers,explode" minimum:"1"`
}

type scalars struct {
	Flag bool                     `query:"flag"`
	Yes  routing.Optional[bool]   `query:"yes" default:"true"`
	At   time.Time                `query:"at"`
	Kind routing.Optional[string] `query:"kind" enum:"a,b"`
	None routing.Optional[string] `query:"none" required:"true"`
}

type pointer struct {
	Issue *string `query:"issue"`
}

type ordered struct {
	Sort routing.QuerySort `query:"sort" enum:"id" default:"id"`
}

type orderedPlain struct {
	Sort routing.QuerySort `query:"sort"`
}

type filtered struct {
	Owner routing.QueryFilter[string] `query:"owner"`
}

func TestHumaForms(t *testing.T) {
	try := func(name string, make func() routing.Binding, queries ...string) {
		defer func() {
			if fault := recover(); fault != nil {
				fmt.Printf("EV form %s => panics when it is registered: %v\n", name, fault)
			}
		}()
		handler := served(t, make())
		for _, query := range queries {
			fmt.Printf("EV form %s ?%s => %s\n", name, query, clipped(send(handler, http.MethodGet, "/api/v2/form?"+query, "", "")))
		}
	}
	const at = "/form"
	try("an embedded struct that is not exported", func() routing.Binding { return bound[hiddenEmbed](http.MethodGet, at) }, "", "limit=7&filter=a", "limit=201", "nope=1")
	try("an embedded struct that is exported", func() routing.Binding { return bound[shownEmbed](http.MethodGet, at) }, "", "limit=7&filter=a", "limit=201")
	try("lists", func() routing.Binding { return bound[exploded](http.MethodGet, at) },
		"comma=a,b", "comma=a&comma=b", "comma=a,b&comma=c", "each=a,b", "each=a&each=b", "each=a,b&each=c", "each=", "each=&each=b", "each=a&each=", "numbers=1&numbers=2", "numbers=1,2", "numbers=0")
	try("scalars", func() routing.Binding { return bound[scalars](http.MethodGet, at) },
		"none=x", "", "none=", "none=x&flag=true", "none=x&flag=1", "none=x&flag=T", "none=x&flag=yes", "none=x&flag", "none=x&flag=", "none=x&yes=false", "none=x&kind=c", "none=x&kind=b",
		"none=x&at=2027-01-01T00:00:00Z", "none=x&at=2027-01-01T02:00:00.5%2B02:00", "none=x&at=2027-01-01T00:00:00", "none=x&at=0000-01-01T00:00:00%2B01:00")
	try("a pointer", func() routing.Binding { return bound[pointer](http.MethodGet, at) }, "issue=a")
	try("QuerySort with an enum", func() routing.Binding { return bound[ordered](http.MethodGet, at) }, "", "sort=-id")
	try("QuerySort with no tag", func() routing.Binding { return bound[orderedPlain](http.MethodGet, at) }, "", "sort=-id")
	try("QueryFilter", func() routing.Binding { return bound[filtered](http.MethodGet, at) }, "", "owner=ann", "owner=none")
}

// TestTodaysDecoderTakesTheInputs compiles each input for the decoder that fills it at a served
// address, and each of its fields alone, to name the ones that it does not take.
func TestTodaysDecoderTakesTheInputs(t *testing.T) {
	for _, input := range []struct {
		name  string
		whole reflect.Type
	}{
		{"events", routing.QueryOf[EventsInput]()}, {"acts", routing.QueryOf[ActsInput]()}, {"embedded", routing.QueryOf[shownEmbed]()}, {"lists", routing.QueryOf[exploded]()}, {"scalars", routing.QueryOf[scalars]()},
	} {
		_, err := routing.CompileQuery(input.whole)
		fmt.Printf("EV decoder %s => %v\n", input.name, err)
		for index := range input.whole.NumField() {
			field := input.whole.Field(index)
			field.Index, field.Offset = nil, 0
			if _, err := routing.CompileQuery(reflect.StructOf([]reflect.StructField{field})); err != nil {
				_, why, _ := strings.Cut(err.Error(), "}: ")
				fmt.Printf("EV decoder %s.%s `%s` => %s\n", input.name, field.Name, field.Tag, clipped(cmp.Or(why, err.Error())))
			}
		}
	}
}

type today struct {
	Flag bool      `query:"flag"`
	Text *string   `query:"text"`
	List []string  `query:"list"`
	Pair []string  `query:"pair,comma"`
	IDs  []int64   `query:"ids,comma" min:"1"`
	Num  *int64    `query:"num" min:"0"`
	At   time.Time `query:"at"`
}

func TestTodaysDecoderReads(t *testing.T) {
	schema, err := routing.CompileQuery(reflect.TypeFor[today]())
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"flag=1", "flag=T", "flag=true", "flag=", "flag", "text=", "text", "text=a&text=b", "list=a,b", "list=a&list=b", "list=", "list=a&list=", "pair=a,b&pair=c", "pair=a&pair=b", "pair=", "pair=a,",
		"ids=1,,2", "ids=", "ids=0", "num=%2B5", "num=05", "num=", "num=9223372036854775808",
		"at=2027-01-01T02:00:00.5%2B02:00", "at=2027-01-01T00:00:00,5Z", "at=2027-01-01t00:00:00z", "at=2027-01-01T00:00:00", "at=0000-01-01T00:00:00%2B01:00", "at=",
	} {
		given, err := url.ParseQuery(query)
		if err != nil {
			t.Fatal(err)
		}
		value, answer := reflect.New(schema.Type).Elem(), ""
		for _, field := range schema.Fields {
			values, present := given[field.Key]
			if _, refusal := field.Decode(values, present, value.FieldByIndex(field.Index), routing.ListBounds{}); refusal != nil {
				answer = fmt.Sprintf("refused %s: %s", refusal.Code, refusal.Message)
				break
			}
		}
		if answer == "" {
			raw, _ := json.Marshal(value.Interface())
			answer = string(raw)
		}
		fmt.Printf("EV today ?%s => %s\n", query, clipped(answer))
	}
}
