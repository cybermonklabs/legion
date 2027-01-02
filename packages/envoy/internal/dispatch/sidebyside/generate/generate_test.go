package generate

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

type sortValue struct {
	Field      string
	Descending bool
}

type filterValue[T any] struct {
	Set, None bool
	Value     T
}

type pageKeys struct {
	Limit  int `query:"limit"`
	Offset int `query:"offset"`
}

type threadQuery struct {
	pageKeys
	Project string               `query:"project" required:"true"`
	Author  filterValue[string]  `query:"author"`
	Status  []string             `query:"status"`
	Kind    []string             `query:"kind,comma" enum:"reply,agent"`
	Since   *time.Time           `query:"since"`
	Sort    sortValue            `query:"sort" enum:"seq,at" default:"-at"`
	Open    bool                 `query:"open"`
	AsOf    string               `query:"as_of"`
	Count   filterValue[int64]   `query:"count"`
	Named   filterValue[*string] `query:"named"`
}

type actorBody struct {
	Kind string `json:"kind" required:"true"`
	ID   string `json:"id" required:"true"`
}

type commentBody struct {
	Body    string          `json:"body" required:"true"`
	Actor   *actorBody      `json:"actor,omitempty"`
	Anchor  *anchorBody     `json:"anchor"`
	Edits   []editBody      `json:"edits"`
	At      time.Time       `json:"at"`
	Free    map[string]any  `json:"free"`
	Raw     json.RawMessage `json:"raw"`
	Skipped string          `json:"-"`
}

type anchorBody struct {
	Quote string `json:"quote"`
}

type editBody struct {
	Op   string     `json:"op" required:"true"`
	Next *editBody  `json:"next"`
	More []editBody `json:"more"`
}

const issueWritten = "11111111-2222-4333-8444-555555555555"

func writeRoute() Declared {
	return Declared{
		Pattern: "/api/v2/issues/{key}/comments/{id}", Body: BodyJSON, Members: ObjectOf(reflect.TypeFor[commentBody]()), BodyLimit: 1 << 20,
		Decoded: true, Keyed: true,
	}
}

func writeTemplate() Template {
	return Template{Method: http.MethodPost, Target: "/api/v2/issues/TOUR-3/comments/" + issueWritten,
		Header: http.Header{"Idempotency-Key": {"key-1"}},
		Type:   "application/json",
		Body:   []byte(`{"body":"Which way?","actor":{"kind":"session","id":"ses_1"},"edits":[{"op":"insert"}]}`)}
}

func readRoute() Declared {
	return Declared{
		Pattern: "/api/v1/projects/{key}/threads", Query: QueryKeys(reflect.TypeFor[threadQuery]()), Session: true, AnswersAsOf: true,
		Samples: map[string]string{"as_of": "2026-12-20T09:00:00Z", "author": "alice"},
		NoItem:  map[string]string{"author": "nobody@example.com"},
	}
}

func readTemplate() Template {
	return Template{Method: http.MethodGet, Target: "/api/v1/projects/TOUR/threads?open=true&project=TOUR"}
}

func made(t *testing.T, of Declared, valid Template, answered sidebyside.Answer, kind sidebyside.Kind) map[string]Template {
	t.Helper()
	generated, _ := Variants(of, valid, answered)
	requests := map[string]Template{}
	for _, g := range generated {
		if g.Kind != kind {
			continue
		}
		name := g.Detail
		if g.As != "" {
			name = strings.TrimSpace(name + " as " + g.As)
		}
		if _, twice := requests[name]; twice {
			t.Errorf("%s is made twice: %q", kind, name)
		}
		requests[name] = g.Make(valid)
	}
	return requests
}

func holdTargets(t *testing.T, kind sidebyside.Kind, got map[string]Template, want map[string]string) {
	t.Helper()
	for name, target := range want {
		request, held := got[name]
		if !held {
			t.Errorf("%s: no request %q; it makes %q", kind, name, names(got))
			continue
		}
		if request.Target != target {
			t.Errorf("%s %q goes to %s, want %s", kind, name, request.Target, target)
		}
	}
	if len(got) != len(want) {
		t.Errorf("%s makes %q, want %d requests", kind, names(got), len(want))
	}
}

func names(requests map[string]Template) []string {
	var named []string
	for name := range requests {
		named = append(named, name)
	}
	slices.Sort(named)
	return named
}

// Each kind the run lists is made for a route, or named with the reason it cannot be.
func TestEveryListedKindIsMadeOrNamedWithItsReason(t *testing.T) {
	t.Parallel()
	for name, route := range map[string]struct {
		of    Declared
		valid Template
	}{
		"a write with a body":          {writeRoute(), writeTemplate()},
		"a read with a query":          {readRoute(), readTemplate()},
		"a read that declares nothing": {Declared{Pattern: "/api/v1/limits"}, Template{Method: http.MethodGet, Target: "/api/v1/limits"}},
		"a write with no body":         {Declared{Pattern: "/api/v2/marks/{id}", Decoded: true, Keyed: true}, Template{Method: http.MethodDelete, Target: "/api/v2/marks/" + issueWritten}},
		"a socket":                     {Declared{Pattern: "/ws/live", Socket: true}, Template{Method: http.MethodGet, Target: "/ws/live"}},
	} {
		generated, unmade := Variants(route.of, route.valid, sidebyside.Answer{Status: http.StatusOK})
		seen := map[sidebyside.Kind]bool{}
		for _, g := range generated {
			seen[g.Kind] = true
		}
		for _, missing := range unmade {
			if missing.Reason == "" {
				t.Errorf("%s: %s %q is not made and names no reason", name, missing.Kind, missing.Detail)
			}
			seen[missing.Kind] = true
		}
		for _, kind := range sidebyside.DeclaredKinds {
			if !seen[kind] {
				t.Errorf("%s: the kind %q is neither made nor named", name, kind)
			}
		}
	}
}

func TestTheQueryIsVariedKeyByKey(t *testing.T) {
	t.Parallel()
	of, valid := readRoute(), readTemplate()
	const at = "/api/v1/projects/TOUR/threads?"
	answered := sidebyside.Answer{Status: http.StatusOK}
	const named = at + "open=true&project=TOUR&session=ses_side_by_side_0001"
	holdTargets(t, sidebyside.KindSession, made(t, of, valid, answered, sidebyside.KindSession), map[string]string{"": named, "another session's as " + sidebyside.CallerSession: named})
	holdTargets(t, sidebyside.KindUnknownKey, made(t, of, valid, answered, sidebyside.KindUnknownKey), map[string]string{
		"": at + "open=true&project=TOUR&zz_undeclared=1"})
	holdTargets(t, sidebyside.KindOptionalKey, made(t, of, valid, answered, sidebyside.KindOptionalKey), map[string]string{
		"limit present":  at + "limit=1&open=true&project=TOUR",
		"limit empty":    at + "limit=&open=true&project=TOUR",
		"offset present": at + "offset=1&open=true&project=TOUR",
		"offset empty":   at + "offset=&open=true&project=TOUR",
		"author present": at + "author=alice&open=true&project=TOUR",
		"author empty":   at + "author=&open=true&project=TOUR",
		"status present": at + "open=true&project=TOUR&status=zz-none",
		"status empty":   at + "open=true&project=TOUR&status=",
		"kind present":   at + "kind=reply&open=true&project=TOUR",
		"kind empty":     at + "kind=&open=true&project=TOUR",
		"since present":  at + "open=true&project=TOUR&since=2026-12-01T00%3A00%3A00Z",
		"since empty":    at + "open=true&project=TOUR&since=",
		"open absent":    at + "project=TOUR",
		"open empty":     at + "open=&project=TOUR",
		"as_of empty":    at + "as_of=&open=true&project=TOUR",
		"count present":  at + "count=1&open=true&project=TOUR",
		"count empty":    at + "count=&open=true&project=TOUR",
		"named present":  at + "named=zz-none&open=true&project=TOUR",
		"named empty":    at + "named=&open=true&project=TOUR",
		"session empty":  at + "open=true&project=TOUR&session=",
	})
	holdTargets(t, sidebyside.KindSort, made(t, of, valid, answered, sidebyside.KindSort), map[string]string{
		"sort=seq":  at + "open=true&project=TOUR&sort=seq",
		"sort=-seq": at + "open=true&project=TOUR&sort=-seq",
		"sort=at":   at + "open=true&project=TOUR&sort=at",
		"sort=-at":  at + "open=true&project=TOUR&sort=-at",
		"sort=":     at + "open=true&project=TOUR&sort=",
	})
	holdTargets(t, sidebyside.KindRepeatedKey, made(t, of, valid, answered, sidebyside.KindRepeatedKey), map[string]string{
		"session": at + "open=true&project=TOUR&session=ses_side_by_side_0001&session=ses_side_by_side_0001",
		"project": at + "open=true&project=TOUR&project=TOUR",
		"status":  at + "open=true&project=TOUR&status=zz-none&status=zz-none",
	})
	holdTargets(t, sidebyside.KindMissingMember, made(t, of, valid, answered, sidebyside.KindMissingMember), map[string]string{"?project": at + "open=true"})
	holdTargets(t, sidebyside.KindNoItem, made(t, of, valid, answered, sidebyside.KindNoItem), map[string]string{
		"author": at + "author=nobody%40example.com&open=true&project=TOUR"})
	holdTargets(t, sidebyside.KindPastTime, made(t, of, valid, answered, sidebyside.KindPastTime), map[string]string{
		"": at + "as_of=2026-12-20T09%3A00%3A00Z&open=true&project=TOUR"})
	malformed := at + "open=true&project=TOUR&zz=%zz"
	holdTargets(t, sidebyside.KindMalformedQuery, made(t, of, valid, answered, sidebyside.KindMalformedQuery), map[string]string{
		"as none":                           malformed,
		"as " + sidebyside.CallerElsewhere:  malformed,
		"for a project that does not exist": "/api/v1/projects/NOPE/threads?open=true&project=TOUR&zz=%zz",
	})
}

func TestABodyIsVariedMemberByMember(t *testing.T) {
	t.Parallel()
	of, valid := writeRoute(), writeTemplate()
	answered := sidebyside.Answer{Status: http.StatusCreated}
	for kind, want := range map[sidebyside.Kind]map[string]string{
		sidebyside.KindUnknownMember: {
			"/":        `{"actor":{"id":"ses_1","kind":"session"},"body":"Which way?","edits":[{"op":"insert"}],"zz_undeclared":{"deep":[1]}}`,
			"/actor":   `{"actor":{"id":"ses_1","kind":"session","zz_undeclared":{"deep":[1]}},"body":"Which way?","edits":[{"op":"insert"}]}`,
			"/anchor":  `{"actor":{"id":"ses_1","kind":"session"},"anchor":{"zz_undeclared":{"deep":[1]}},"body":"Which way?","edits":[{"op":"insert"}]}`,
			"/edits/0": `{"actor":{"id":"ses_1","kind":"session"},"body":"Which way?","edits":[{"op":"insert","zz_undeclared":{"deep":[1]}}]}`,
		},
		sidebyside.KindMissingMember: {
			"/body":       `{"actor":{"id":"ses_1","kind":"session"},"edits":[{"op":"insert"}]}`,
			"/actor/id":   `{"actor":{"kind":"session"},"body":"Which way?","edits":[{"op":"insert"}]}`,
			"/actor/kind": `{"actor":{"id":"ses_1"},"body":"Which way?","edits":[{"op":"insert"}]}`,
			"/edits/0/op": `{"actor":{"id":"ses_1","kind":"session"},"body":"Which way?","edits":[{}]}`,
		},
	} {
		got := made(t, of, valid, answered, kind)
		for at, body := range want {
			if string(got[at].Body) != body {
				t.Errorf("%s at %s sends %s, want %s", kind, at, got[at].Body, body)
			}
		}
		if len(got) != len(want) {
			t.Errorf("%s is made at %q, want %d places", kind, names(got), len(want))
		}
	}
	if string(valid.Body) != string(writeTemplate().Body) {
		t.Errorf("the valid request's own body became %s", valid.Body)
	}
}

func TestEachPathIDIsReplacedByOneNoRowHolds(t *testing.T) {
	t.Parallel()
	of, valid := writeRoute(), writeTemplate()
	holdTargets(t, sidebyside.KindMissingRecord, made(t, of, valid, sidebyside.Answer{Status: http.StatusOK}, sidebyside.KindMissingRecord), map[string]string{
		"{key}": "/api/v2/issues/NOPE-9/comments/" + issueWritten,
		"{id}":  "/api/v2/issues/TOUR-3/comments/" + MissingID,
	})
	of = Declared{Pattern: "/api/v1/repositories/{owner}/{repo}/versions/{number}/{path...}"}
	valid = Template{Method: http.MethodGet, Target: "/api/v1/repositories/acme/wid%2Fgets/versions/3/a/b?x=1"}
	holdTargets(t, sidebyside.KindMissingRecord, made(t, of, valid, sidebyside.Answer{Status: http.StatusOK}, sidebyside.KindMissingRecord), map[string]string{
		"{owner}":  "/api/v1/repositories/zz-none/wid%2Fgets/versions/3/a/b?x=1",
		"{repo}":   "/api/v1/repositories/acme/zz-none/versions/3/a/b?x=1",
		"{number}": "/api/v1/repositories/acme/wid%2Fgets/versions/999999/a/b?x=1",
		"{path}":   "/api/v1/repositories/acme/wid%2Fgets/versions/3/zz-none?x=1",
	})
}

func arrivals(t *testing.T, of Declared, valid Template, kind sidebyside.Kind, read func(*http.Request) string) []string {
	t.Helper()
	got := make(chan string, 1)
	mux := http.NewServeMux()
	mux.HandleFunc(valid.Method+" "+of.Pattern, func(_ http.ResponseWriter, r *http.Request) { got <- read(r) })
	server := httptest.NewServer(mux)
	defer server.Close()
	var arrived []string
	generated, _ := Variants(of, valid, sidebyside.Answer{Status: http.StatusOK})
	for _, g := range generated {
		if g.Kind != kind {
			continue
		}
		request := g.Make(valid)
		sent, err := http.NewRequest(request.Method, server.URL+request.Form.Of(request.Target), nil)
		if err != nil {
			t.Fatalf("%s %q makes no request: %v", kind, g.Detail, err)
		}
		answer, err := server.Client().Do(sent)
		if err != nil {
			t.Fatalf("send %s %q: %v", kind, g.Detail, err)
		}
		answer.Body.Close()
		if answer.StatusCode != http.StatusOK {
			t.Errorf("%s %q reaches no handler of %s: %d", kind, g.Detail, of.Pattern, answer.StatusCode)
			continue
		}
		arrived = append(arrived, <-got)
	}
	return arrived
}

func holdArrivals(t *testing.T, of string, got, want []string) {
	t.Helper()
	short := func(values []string) []string {
		var cut []string
		for _, value := range values {
			if len(value) > 100 {
				value = value[:50] + "... of " + strconv.Itoa(len(value))
			}
			cut = append(cut, value)
		}
		return cut
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s arrives as\n%q, want\n%q", of, short(got), short(want))
	}
}

// The values are held as a server decodes them: a target alone does not show that a blank, a plus sign or
// a NUL character reaches the handler. Many keys that take a time or a date are declared as text: the value that
// the valid request or the run's sample holds tells them, and a text with neither is named.
func TestAQueryKeyIsSentEachWrongValueOfItsType(t *testing.T) {
	t.Parallel()
	integers := []string{"x", "-1", "0", "1.5", "+1", "01", " 1", "1e2", "0x1", "99999999999999999999", "10000"}
	times := []string{"x", "2026-12-01", "2026-12-01 00:00:00", "2026-12-01T00:00:00", "2026-12-01T01:00:00+01:00", "2026-02-30T00:00:00Z"}
	dates := []string{"x", "2026-2-1", "20260201", "2026-02-30", "2026-02-01T00:00:00Z"}
	texts := []string{"\x00", "\xff", strings.Repeat("x", 70_000)}
	for name, held := range map[string]struct {
		key  QueryKey
		want []string
	}{
		"an integer":                       {QueryKey{Name: "limit", Type: "integer"}, integers},
		"an integer it requires":           {QueryKey{Name: "limit", Type: "integer", Required: true}, integers},
		"a boolean":                        {QueryKey{Name: "open", Type: "boolean"}, []string{"TRUE", "1", "0", "yes", "x"}},
		"a time":                           {QueryKey{Name: "since", Type: "time"}, times},
		"one of a list of words":           {QueryKey{Name: "status", Type: "string", Enum: []string{"open", "closed"}}, []string{"zz-none", "OPEN", "open "}},
		"a sort":                           {QueryKey{Name: "sort", Type: "sort", Enum: []string{"seq", "at"}}, []string{"zz-none", "SEQ", "seq "}},
		"text":                             {QueryKey{Name: "author", Type: "string"}, texts},
		"text whose sample is a time":      {QueryKey{Name: "until", Type: "string"}, slices.Concat(times, texts)},
		"text whose valid value is a date": {QueryKey{Name: "day", Type: "string", Required: true}, slices.Concat(dates, texts)},
		"text whose sample is no time":     {QueryKey{Name: "q", Type: "string"}, texts},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			of := Declared{Pattern: "/api/v1/threads", Query: []QueryKey{held.key}, Samples: map[string]string{"until": "2026-12-20T09:00:00Z", "q": "release"}}
			valid := Template{Method: http.MethodGet, Target: "/api/v1/threads?day=2026-12-01&project=TOUR"}
			got := arrivals(t, of, valid, sidebyside.KindWrongValue, func(r *http.Request) string {
				if r.URL.Query().Get("project") != "TOUR" {
					t.Errorf("a wrong value leaves the query %q", r.URL.RawQuery)
				}
				if r.URL.Query().Has("session") {
					return ""
				}
				return r.URL.Query().Get(held.key.Name)
			})
			holdArrivals(t, name, slices.DeleteFunc(got, func(value string) bool { return value == "" }), held.want)
			_, unmade := Variants(of, valid, sidebyside.Answer{Status: http.StatusOK})
			if named := slices.ContainsFunc(unmade, func(missing sidebyside.Unmade) bool {
				return missing.Kind == sidebyside.KindWrongValue && missing.Detail == held.key.Name
			}); named != (name == "text") {
				t.Errorf("%s is named as a key that got no wrong time or date: %t", name, named)
			}
		})
	}
	t.Run("session", func(t *testing.T) {
		t.Parallel()
		for _, declared := range []bool{true, false} {
			of := Declared{Pattern: "/api/v1/threads", Session: declared}
			holdArrivals(t, "session", arrivals(t, of, Template{Method: http.MethodGet, Target: "/api/v1/threads"}, sidebyside.KindWrongValue,
				func(r *http.Request) string { return r.URL.Query().Get("session") }), texts)
		}
	})
}

// A form is written from the value that the valid request names, which the target of the request keeps.
func TestAPathValueIsSentInEachForm(t *testing.T) {
	t.Parallel()
	const held = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	for name, route := range map[string]struct {
		pattern, target string
		want            map[string][]string
	}{
		"an issue key and an id": {"/api/v2/issues/{key}/comments/{id}", "/api/v2/issues/TOUR-3/comments/" + held + "?project=TOUR", map[string][]string{
			"key": {"TOUR-3 ", "TOU/R-3", "TOU\x00R-3", "TOU\xffR-3", "TOUR-3" + strings.Repeat("x", 69_994)},
			"id": {
				"0A1B2C3D-4E5F-4A6B-8C7D-9E0F1A2B3C4D",
				"0a1b2c3d4e5f4a6b8c7d9e0f1a2b3c4d",
				"{0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d}",
				"urn:uuid:0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d",
				"0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4",
				"0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d0",
				"0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d ",
				"0a1b2c3d-4e5f-4a6b/-8c7d-9e0f1a2b3c4d",
				"0a1b2c3d-4e5f-4a6b\x00-8c7d-9e0f1a2b3c4d",
				"0a1b2c3d-4e5f-4a6b\xff-8c7d-9e0f1a2b3c4d",
				held + strings.Repeat("x", 69_964),
			}}},
		"a run and a number": {"/api/v2/runs/{run}/launches/{number}", "/api/v2/runs/r-1/launches/12", map[string][]string{
			"run": {"r-1 ", "r/-1", "r\x00-1", "r\xff-1", "r-1" + strings.Repeat("x", 69_997)},
			"number": {"+12", "012", "12.5", "0xc", "-12", "0", "99999999999999999999",
				"12 ", "1/2", "1\x002", "1\xff2", "12" + strings.Repeat("x", 69_998)}}},
		"a repository and a path": {"/api/v1/repositories/{repo}/files/{path...}", "/api/v1/repositories/wid%2Fgets/files/docs/plan.md", map[string][]string{
			"repo": {"wid/gets ", "wid//gets", "wid/\x00gets", "wid/\xffgets", "wid/gets" + strings.Repeat("x", 69_992)},
			"path": {"docs/plan.md ", "docs/pla/n.md", "docs/pla\x00n.md", "docs/pla\xffn.md", "docs/plan.md" + strings.Repeat("x", 69_993)}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			of, valid := Declared{Pattern: route.pattern}, Template{Method: http.MethodGet, Target: route.target}
			for _, of := range slices.Collect(maps.Values(made(t, of, valid, sidebyside.Answer{Status: http.StatusOK}, sidebyside.KindPathForm))) {
				if of.Target != route.target {
					t.Errorf("the record of a form holds the target %s, want %s", of.Target, route.target)
				}
			}
			plain := map[string]string{}
			mux := http.NewServeMux()
			mux.HandleFunc(route.pattern, func(_ http.ResponseWriter, r *http.Request) {
				for name := range route.want {
					plain[name] = r.PathValue(name)
				}
			})
			mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, route.target, nil))
			got := map[string][]string{}
			arrivals(t, of, valid, sidebyside.KindPathForm, func(r *http.Request) string {
				for name := range route.want {
					if value := r.PathValue(name); value != plain[name] {
						got[name] = append(got[name], value)
					}
				}
				return ""
			})
			for name, want := range route.want {
				holdArrivals(t, "{"+name+"}", got[name], want)
			}
		})
	}
}

// A body past its limit is recorded as the valid body, a place and a count, and sent longer than
// the limit: a JSON body with spaces inside its first object, an upload with a longer file.
func TestABodyPastItsLimitIsKeptShortAndSentLong(t *testing.T) {
	t.Parallel()
	of, valid := writeRoute(), writeTemplate()
	long := made(t, of, valid, sidebyside.Answer{Status: http.StatusOK}, sidebyside.KindPastLimit)[""]
	if len(long.Body) > 200 || long.Pad == nil {
		t.Fatalf("the request holds %d bytes and the pad %+v, want the valid body and a pad", len(long.Body), long.Pad)
	}
	sent := long.Pad.Of(long.Body)
	if int64(len(sent)) <= of.BodyLimit || !json.Valid(sent) || !strings.HasPrefix(string(sent), "{ ") {
		t.Errorf("it is sent as %d bytes that start %q, valid JSON: %v; want more than %d bytes of the same JSON", len(sent), sent[:4], json.Valid(sent), of.BodyLimit)
	}
	of.Body = BodyForm
	valid = formTemplate(t, map[string]string{"name": "a.txt"}, "a.txt", "the file")
	long = made(t, of, valid, sidebyside.Answer{Status: http.StatusOK}, sidebyside.KindPastLimit)[""]
	fields, file := readForm(t, Template{Type: long.Type, Body: long.Pad.Of(long.Body)})
	if fields["name"] != "a.txt" || int64(len(file)) <= of.BodyLimit-100 || !strings.HasSuffix(file, "the file") {
		t.Errorf("the upload is sent with the fields %v and a file of %d bytes, want the same fields and a file past the limit", fields, len(file))
	}
	if (*sidebyside.Pad)(nil).Of([]byte("x"))[0] != 'x' {
		t.Error("no pad changes the body")
	}
}

func formTemplate(t *testing.T, fields map[string]string, filename, content string) Template {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for name, value := range fields {
		if err := form.WriteField(name, value); err != nil {
			t.Fatal(err)
		}
	}
	file, err := form.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(file, content); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	return Template{Method: http.MethodPost, Target: "/api/v2/issues/TOUR-3/comments/" + issueWritten, Type: form.FormDataContentType(), Body: body.Bytes()}
}

func readForm(t *testing.T, request Template) (map[string]string, string) {
	t.Helper()
	_, params, err := mime.ParseMediaType(request.Type)
	if err != nil {
		t.Fatalf("the content type %q: %v", request.Type, err)
	}
	form, err := multipart.NewReader(bytes.NewReader(request.Body), params["boundary"]).ReadForm(8 << 20)
	if err != nil {
		t.Fatalf("read the form: %v", err)
	}
	fields := map[string]string{}
	for name, values := range form.Value {
		fields[name] = strings.Join(values, "|")
	}
	if len(form.File["file"]) == 0 {
		return fields, ""
	}
	opened, err := form.File["file"][0].Open()
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	content, err := io.ReadAll(opened)
	if err != nil {
		t.Fatal(err)
	}
	return fields, string(content)
}

func TestAnUploadIsVariedFieldByField(t *testing.T) {
	t.Parallel()
	type upload struct {
		Name string `json:"name" required:"true"`
		Note string `json:"note"`
	}
	of := writeRoute()
	of.Body, of.Members = BodyForm, ObjectOf(reflect.TypeFor[upload]())
	valid := formTemplate(t, map[string]string{"name": "a.txt", "note": "n"}, "a.txt", "the file")
	fields, file := readForm(t, made(t, of, valid, sidebyside.Answer{Status: http.StatusOK}, sidebyside.KindUnknownMember)["/"])
	if fields["zz_undeclared"] != "1" || fields["name"] != "a.txt" || file != "the file" {
		t.Errorf("with an unknown field the upload holds %v and the file %q, want the valid ones and zz_undeclared", fields, file)
	}
	fields, file = readForm(t, made(t, of, valid, sidebyside.Answer{Status: http.StatusOK}, sidebyside.KindMissingMember)["/name"])
	if _, held := fields["name"]; held || fields["note"] != "n" || file != "the file" {
		t.Errorf("without its name the upload holds %v and the file %q, want the note and the file alone", fields, file)
	}
}

// The same key goes with the same request twice, then with another body: the last two follow the
// first on the same target, and every other request takes a key of its own. A key of no form the
// layer takes is refused.
func TestAKeyIsSentAgainAndWithAnotherBody(t *testing.T) {
	t.Parallel()
	generated, _ := Variants(writeRoute(), writeTemplate(), sidebyside.Answer{Status: http.StatusCreated})
	var keyed []Variant
	for _, g := range generated {
		if g.Kind == sidebyside.KindKeyRepeated || g.Kind == sidebyside.KindKeyReused {
			keyed = append(keyed, g)
		} else if g.Follows && g.Kind != sidebyside.KindTwoRefusals {
			t.Errorf("%s %q follows the request before it", g.Kind, g.Detail)
		}
	}
	if len(keyed) != 3 || keyed[0].Follows || !keyed[1].Follows || !keyed[2].Follows {
		t.Fatalf("the key's requests are %+v, want the first, the same again and another body, the last two following", keyed)
	}
	first, again, other := keyed[0].Make(writeTemplate()), keyed[1].Make(writeTemplate()), keyed[2].Make(writeTemplate())
	if refused := made(t, writeRoute(), writeTemplate(), sidebyside.Answer{Status: http.StatusCreated}, sidebyside.KindKeyInvalid)[""]; refused.Header.Get("Idempotency-Key") == "key-1" || len(refused.Header["Idempotency-Key"]) != 2 {
		t.Errorf("the refused key is %q, want two keys on one request", refused.Header["Idempotency-Key"])
	}
	if string(first.Body) != string(again.Body) || string(other.Body) == string(first.Body) || !json.Valid(other.Body) {
		t.Errorf("the bodies are %s, %s and %s, want the first twice and then another", first.Body, again.Body, other.Body)
	}
	_, unmade := Variants(Declared{Pattern: "/api/v1/asks/{id}"}, Template{Method: http.MethodPost, Target: "/api/v1/asks/1"}, sidebyside.Answer{Status: http.StatusOK})
	if !slices.ContainsFunc(unmade, func(u sidebyside.Unmade) bool {
		return u.Kind == sidebyside.KindKeyRepeated && strings.Contains(u.Reason, "Idempotency-Key")
	}) {
		t.Errorf("a write that takes no key names %+v, want the reason it takes none", unmade)
	}
}

func TestTheHeadersAnAnswerVariesOnAreSent(t *testing.T) {
	t.Parallel()
	of, valid := readRoute(), readTemplate()
	of.Headers = map[string][]string{"Dispatch-Agent-History-Probe": {"true"}}
	answered := sidebyside.Answer{Status: http.StatusOK, Header: http.Header{"Etag": {`"abc"`}, "Vary": {"Dispatch-Trees, Accept-Encoding", "Dispatch-Asks", "Prefer"}}}
	got := map[string]http.Header{}
	for name, request := range made(t, of, valid, answered, sidebyside.KindHeader) {
		got[name] = request.Header
	}
	want := map[string]http.Header{
		"If-None-Match, matching": {"If-None-Match": {`"abc"`}},
		"If-None-Match, stale":    {"If-None-Match": {`"` + strings.Repeat("0", 64) + `"`}},
		"Dispatch-Trees: 1":       {"Dispatch-Trees": {"1"}},
		"Dispatch-Asks: 1":        {"Dispatch-Asks": {"1"}},
		"Accept-Encoding: gzip":   {"Accept-Encoding": {"gzip"}},
		`Prefer: return=representation; include="dispatch-recipients"`: {"Prefer": {`return=representation; include="dispatch-recipients"`}},
		"Dispatch-Agent-History-Probe: true":                           {"Dispatch-Agent-History-Probe": {"true"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the headers sent are %v, want %v", got, want)
	}
	of.NoMatchReason = "its tag changes each second"
	requests, unmade := Variants(of, valid, answered)
	if slices.ContainsFunc(requests, func(v Variant) bool { return v.Detail == "If-None-Match, matching" }) ||
		!slices.Contains(unmade, sidebyside.Unmade{Kind: sidebyside.KindHeader, Detail: "If-None-Match, matching", Reason: of.NoMatchReason}) {
		t.Errorf("a read whose tag changes each second is sent that tag, or names %+v, want the reason that it is not", unmade)
	}
	stream := sidebyside.Answer{Status: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream; charset=utf-8"}}}
	if got := names(made(t, Declared{Pattern: "/api/v2/runs"}, Template{Method: http.MethodGet, Target: "/api/v2/runs"}, stream, sidebyside.KindHeader)); !slices.Equal(got, []string{"Last-Event-ID: 1"}) {
		t.Errorf("a stream is sent the headers %q, want Last-Event-ID", got)
	}
	saved := writeTemplate()
	saved.Header.Set("If-Match", `"v1"`)
	matched := made(t, writeRoute(), saved, sidebyside.Answer{Status: http.StatusOK}, sidebyside.KindHeader)
	if got := names(matched); !slices.Equal(got, []string{"If-Match, absent", "If-Match, stale"}) {
		t.Errorf("a write whose valid request names If-Match is sent %q, want it stale and absent", got)
	}
	if held := matched["If-Match, absent"].Header.Get("If-Match"); held != "" {
		t.Errorf("If-Match, absent sends %q", held)
	}
}

// A write of text names the count of its document's deletes that the text was read at. The seed's
// documents were never deleted, so one names a later count, as a caller that names no page and as a
// page whose build knows no such count.
func TestTextReadBeforeADeleteIsSentAsEachCallerItIsToldApartBy(t *testing.T) {
	t.Parallel()
	of := writeRoute()
	of.Members.Members = append(of.Members.Members, Member{Name: "delete_count"})
	got := made(t, of, writeTemplate(), sidebyside.Answer{}, sidebyside.KindStale)
	plain, paged := got["from a caller that names no page"], got["from an earlier page"]
	for name, request := range map[string]Template{"no page": plain, "an earlier page": paged} {
		var body struct {
			Body  string
			Count int `json:"delete_count"`
		}
		if err := json.Unmarshal(request.Body, &body); err != nil || body.Body != "Which way?" || body.Count != 1 {
			t.Errorf("%s sends %s (%v), want the valid body at one delete", name, request.Body, err)
		}
	}
	if plain.Header.Get("Dispatch-Web-Build") != "" || paged.Header.Get("Dispatch-Web-Build") == "" {
		t.Errorf("the page's build is named %q and %q, want it on the second alone", plain.Header.Get("Dispatch-Web-Build"), paged.Header.Get("Dispatch-Web-Build"))
	}
	of.Body, of.Members = BodyForm, &Object{Members: []Member{{Name: "file"}, {Name: "delete_count"}}}
	form := formTemplate(t, map[string]string{"name": "notes.md"}, "notes.md", "Notes.")
	fields, _ := readForm(t, made(t, of, form, sidebyside.Answer{}, sidebyside.KindStale)["from an earlier page"])
	if fields["delete_count"] != "1" || fields["name"] != "notes.md" {
		t.Errorf("the form holds %v, want its own fields at one delete", fields)
	}
}

// A body that names its writer is sent naming two others than the session whose token it goes with, and
// a request of every route names another session than its token's.
func TestARequestNamesAnotherWriterThanItsToken(t *testing.T) {
	t.Parallel()
	got := made(t, writeRoute(), writeTemplate(), sidebyside.Answer{}, sidebyside.KindOtherWriter)
	for name, want := range map[string]string{
		"another session as " + sidebyside.CallerSession: `{"id":"` + generatedSession + `","kind":"session"}`,
		"a person as " + sidebyside.CallerSession:        `{"id":"alice","kind":"user"}`,
	} {
		var body map[string]json.RawMessage
		if err := json.Unmarshal(got[name].Body, &body); err != nil || string(body["actor"]) != want || string(body["body"]) != `"Which way?"` {
			t.Errorf("%q sends %s (%v), want the valid body with the actor %s", name, got[name].Body, err, want)
		}
	}
	if named := made(t, readRoute(), readTemplate(), sidebyside.Answer{}, sidebyside.KindSession)["another session's as "+sidebyside.CallerSession]; !strings.Contains(named.Target, "session="+generatedSession) {
		t.Errorf("a session's read names %q, want another session", named.Target)
	}
}

// The longest text of a valid body is sent past every cap a text has, short of the body's limit: the
// record keeps the short body.
func TestATextIsSentPastItsCap(t *testing.T) {
	t.Parallel()
	valid := writeTemplate()
	valid.Body = []byte(`{"title":"One","body":"Which way?","actor":{"kind":"session","id":"a-longer-text-than-the-body"}}`)
	got := made(t, writeRoute(), valid, sidebyside.Answer{}, sidebyside.KindLongText)["/body"]
	if len(got.Body) > 200 || got.Pad == nil {
		t.Fatalf("the record holds %d bytes and the pad %v, want the short body and a pad", len(got.Body), got.Pad)
	}
	var body struct {
		Title, Body string
		Actor       actorBody
	}
	if err := json.Unmarshal(got.Pad.Of(got.Body), &body); err != nil {
		t.Fatalf("the long body is no JSON: %v", err)
	}
	if body.Title != "One" || body.Actor.ID != "a-longer-text-than-the-body" || len(body.Body) <= 65_536 || !strings.HasPrefix(body.Body, "Which way?") {
		t.Errorf("the long body holds the title %q, the actor %q and %d characters of text, want its text alone made long", body.Title, body.Actor.ID, len(body.Body))
	}
}

// Each member of the valid body is given a value of its own type that few rules admit, one at a time.
func TestEachBodyMemberIsGivenAnOddValue(t *testing.T) {
	t.Parallel()
	of := writeRoute()
	of.Members = ObjectOf(reflect.TypeFor[struct {
		Title  string     `json:"title"`
		Rank   int        `json:"rank"`
		Draft  bool       `json:"draft"`
		Labels []string   `json:"labels"`
		Edits  []editBody `json:"edits"`
		Actor  *actorBody `json:"actor"`
		Anchor anchorBody `json:"anchor"`
	}]())
	of.OddTexts = map[string]string{"no document": "<details>"}
	valid := writeTemplate()
	valid.Body = []byte(`{"title":"One","actor":{"kind":"session","id":"ses_1"},"state":"open"}`)
	got := made(t, of, valid, sidebyside.Answer{}, sidebyside.KindOddValue)
	for name, want := range map[string]string{
		`/title " "`:            `{"actor":{"id":"ses_1","kind":"session"},"state":"open","title":" "}`,
		`/title "zz none"`:      `{"actor":{"id":"ses_1","kind":"session"},"state":"open","title":"zz none"}`,
		`/rank -1`:              `{"actor":{"id":"ses_1","kind":"session"},"rank":-1,"state":"open","title":"One"}`,
		`/labels ["zz none"]`:   `{"actor":{"id":"ses_1","kind":"session"},"labels":["zz none"],"state":"open","title":"One"}`,
		`/edits [{}]`:           `{"actor":{"id":"ses_1","kind":"session"},"edits":[{}],"state":"open","title":"One"}`,
		`/actor {}`:             `{"actor":{},"state":"open","title":"One"}`,
		`/actor/kind " "`:       `{"actor":{"id":"ses_1","kind":" "},"state":"open","title":"One"}`,
		`/actor/kind "zz none"`: `{"actor":{"id":"ses_1","kind":"zz none"},"state":"open","title":"One"}`,
		`/actor/id " "`:         `{"actor":{"id":" ","kind":"session"},"state":"open","title":"One"}`,
		`/actor/id "zz none"`:   `{"actor":{"id":"zz none","kind":"session"},"state":"open","title":"One"}`,
		`/state " "`:            `{"actor":{"id":"ses_1","kind":"session"},"state":" ","title":"One"}`,
		`/state "zz none"`:      `{"actor":{"id":"ses_1","kind":"session"},"state":"zz none","title":"One"}`,
		`/state (no document)`:  `{"actor":{"id":"ses_1","kind":"session"},"state":"<details>","title":"One"}`,
		`/anchor {}`:            `{"actor":{"id":"ses_1","kind":"session"},"anchor":{},"state":"open","title":"One"}`,
	} {
		if string(got[name].Body) != want {
			t.Errorf("%s sends %s, want %s", name, got[name].Body, want)
		}
	}
	if len(got) != 14 {
		t.Errorf("the odd values are %q, want 14 with none of a boolean and none inside the anchor the body lacks", names(got))
	}
}

func TestABodyOfTrueAndFalseAloneSaysWhyItHasNoOddValue(t *testing.T) {
	t.Parallel()
	of, valid := writeRoute(), writeTemplate()
	of.Members = ObjectOf(reflect.TypeFor[struct {
		On bool `json:"on"`
	}]())
	valid.Body = []byte(`{"on":false}`)
	_, unmade := Variants(of, valid, sidebyside.Answer{Status: http.StatusOK})
	if !slices.ContainsFunc(unmade, func(missing sidebyside.Unmade) bool {
		return missing.Kind == sidebyside.KindOddValue && missing.Reason != ""
	}) {
		t.Errorf("a body with no odd value names %+v, want the reason it has none", unmade)
	}
}

// The text made long is the longest of several words, wherever a declared object holds it, and never an
// id beside it.
func TestTheLongestTextIsFoundInsideADeclaredObject(t *testing.T) {
	t.Parallel()
	valid := writeTemplate()
	valid.Body = []byte(`{"body":"Short","actor":{"kind":"session","id":"a-very-long-session-id-indeed"},"anchor":{"quote":"two words"}}`)
	if got := made(t, writeRoute(), valid, sidebyside.Answer{}, sidebyside.KindLongText); got["/anchor/quote"].Pad == nil || len(got) != 1 {
		t.Errorf("the texts made long are %q, want the anchor's quote alone", names(got))
	}
}

// A write that takes no body is sent one, and one past the limit it would hold a body to. A read is sent
// none.
func TestAWriteThatTakesNoBodyIsSentOne(t *testing.T) {
	t.Parallel()
	of := writeRoute()
	of.Body, of.Members, of.Keyed = BodyNone, nil, false
	valid := Template{Method: http.MethodDelete, Target: writeTemplate().Target}
	if got := made(t, of, valid, sidebyside.Answer{}, sidebyside.KindRefusedBody)["a body where it takes none"]; !json.Valid(got.Body) || got.Type != "application/json" {
		t.Errorf("the write is sent %q of the type %q, want a JSON body", got.Body, got.Type)
	}
	if got := made(t, of, valid, sidebyside.Answer{}, sidebyside.KindPastLimit)[""]; int64(len(got.Pad.Of(got.Body))) <= of.BodyLimit {
		t.Errorf("the write's long body holds %d bytes, want more than its limit", len(got.Pad.Of(got.Body)))
	}
	valid.Method = http.MethodGet
	for _, kind := range []sidebyside.Kind{sidebyside.KindRefusedBody, sidebyside.KindPastLimit} {
		if got := made(t, of, valid, sidebyside.Answer{}, kind); len(got) != 0 {
			t.Errorf("a read is sent %q of the kind %q, want none", names(got), kind)
		}
	}
}

// A read with no key that narrows its list has no item to miss, which is a fact of the route. A key that
// does and has no value in the run is a gap, and the reason says so.
func TestAReadWithNoItemToMissSaysWhetherThatIsAGap(t *testing.T) {
	t.Parallel()
	for want, query := range map[string]reflect.Type{
		"it declares no query key but session": reflect.TypeFor[struct{}](),
		"none of its query keys narrows a list: as_of, include": reflect.TypeFor[struct {
			AsOf    string `query:"as_of"`
			Include string `query:"include"`
		}](),
		"a gap: the run holds no value that every item misses for colour": reflect.TypeFor[struct {
			AsOf   string `query:"as_of"`
			Colour string `query:"colour"`
		}](),
	} {
		of := readRoute()
		of.Query = QueryKeys(query)
		_, unmade := Variants(of, Template{Method: http.MethodGet, Target: "/api/v1/projects/TOUR/threads"}, sidebyside.Answer{Status: http.StatusOK})
		var said []string
		for _, missing := range unmade {
			if missing.Kind == sidebyside.KindNoItem {
				said = append(said, missing.Reason)
			}
		}
		if !slices.Equal(said, []string{want}) {
			t.Errorf("the read says %q, want %q", said, want)
		}
	}
}

// A request that two layers each refuse shows which refuses first; a refused body claims no key, so
// the valid body under the same key follows it.
func TestARequestTwoLayersRefuseIsMadeForEachPair(t *testing.T) {
	t.Parallel()
	of, valid := writeRoute(), writeTemplate()
	generated, _ := Variants(of, valid, sidebyside.Answer{Status: http.StatusCreated})
	const at = "/api/v2/issues/TOUR-3/comments/" + issueWritten
	var got []string
	for _, g := range generated {
		if g.Kind == sidebyside.KindTwoRefusals {
			request := g.Make(valid)
			follows := ""
			if g.Follows {
				follows = " follows"
			}
			got = append(got, g.As+" "+request.Target+" "+string(request.Body)+follows)
		}
	}
	want := []string{
		sidebyside.CallerElsewhere + " " + at + "?zz_undeclared=1 " + string(valid.Body),
		sidebyside.CallerReadOnly + " " + at + "?zz_undeclared=1 " + string(valid.Body),
		" " + at + ` {"`,
		" " + at + " " + string(valid.Body) + " follows",
		sidebyside.CallerElsewhere + " " + at + ` {"`,
		" /api/v2/issues/NOPE-9/comments/" + issueWritten + ` {"`,
		" /api/v2/issues/TOUR-3/comments/" + MissingID + ` {"`,
		sidebyside.CallerOtherSession + " " + at + ` {"`,
		sidebyside.CallerOutsider + " " + at + ` {"`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("the pairs are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The shared decoder refuses a body it cannot read before a handler does; a row it does not read is
// sent one for each check that stands before its handler.
func TestARefusedBodyIsSentPastEachCheckOfARowTheDecoderDoesNotRead(t *testing.T) {
	t.Parallel()
	of, valid := writeRoute(), writeTemplate()
	refused := made(t, of, valid, sidebyside.Answer{Status: http.StatusOK}, sidebyside.KindRefusedBody)
	if got := names(refused); !slices.Equal(got, []string{"", "a content type that is not JSON"}) {
		t.Errorf("a row the decoder reads is sent refused bodies %q, want two as the valid caller", got)
	}
	if other := refused["a content type that is not JSON"]; other.Type != "text/plain" || string(other.Body) != string(valid.Body) {
		t.Errorf("the body of another content type is %s %s, want the valid body as text/plain", other.Type, other.Body)
	}
	of.Decoded = false
	got := made(t, of, valid, sidebyside.Answer{Status: http.StatusOK}, sidebyside.KindRefusedBody)
	if want := []string{"", "a content type that is not JSON", "as none", "as " + sidebyside.CallerElsewhere, "for a project that does not exist"}; !slices.Equal(names(got), want) {
		t.Errorf("a row the decoder does not read is sent refused bodies %q, want %q", names(got), want)
	}
	if target := got["for a project that does not exist"].Target; target != "/api/v2/issues/NOPE-9/comments/"+issueWritten {
		t.Errorf("the project that does not exist is named by %s", target)
	}
	create := Declared{Pattern: "/api/v1/issues", Body: BodyJSON, Members: ObjectOf(reflect.TypeFor[commentBody]()), BodyLimit: 1 << 20}
	inBody := Template{Method: http.MethodPost, Target: "/api/v1/issues", Type: "application/json", Body: []byte(`{"project":"TOUR"}`)}
	if want := []string{"", "a content type that is not JSON", "as none", "as " + sidebyside.CallerElsewhere}; !slices.Equal(names(made(t, create, inBody, sidebyside.Answer{Status: http.StatusOK}, sidebyside.KindRefusedBody)), want) {
		t.Errorf("a row whose body names the project is sent refused bodies %q, want %q: a refused body names no project",
			names(made(t, create, inBody, sidebyside.Answer{Status: http.StatusOK}, sidebyside.KindRefusedBody)), want)
	}
	_, unmade := Variants(create, inBody, sidebyside.Answer{Status: http.StatusOK})
	if !slices.ContainsFunc(unmade, func(missing sidebyside.Unmade) bool {
		return missing.Kind == sidebyside.KindRefusedBody && missing.Detail == "for a project that does not exist" && strings.Contains(missing.Reason, "body")
	}) {
		t.Errorf("a refused body for a project that only the body names is not named with its reason: %+v", unmade)
	}
	if query := made(t, create, inBody, sidebyside.Answer{Status: http.StatusOK}, sidebyside.KindMalformedQuery)["for a project that does not exist"]; string(query.Body) != `{"project":"NOPE"}` {
		t.Errorf("the malformed query for a project that does not exist carries the body %s, want the body to name that project", query.Body)
	}
}

// A request names its project in its path, its query or its body, and a route that names none says so.
func TestAProjectThatDoesNotExistIsNamedWhereTheRequestNamesOne(t *testing.T) {
	t.Parallel()
	for _, given := range []struct{ target, body, wantTarget, wantBody string }{
		{"/api/v1/issues?project=TOUR", "", "/api/v1/issues?project=NOPE", ""},
		{"/api/v1/issues", `{"project":"TOUR"}`, "/api/v1/issues", `{"project":"NOPE"}`},
		{"/api/v1/issues", `{"project":["TOUR"]}`, "/api/v1/issues", `{"project":["NOPE"]}`},
	} {
		got, named := ofNoProject(Declared{Pattern: "/api/v1/issues"}, Template{Target: given.target, Body: []byte(given.body), Type: "application/json"})
		if !named || got.Target != given.wantTarget || string(got.Body) != given.wantBody {
			t.Errorf("%s %s becomes %s %s (%v), want %s %s", given.target, given.body, got.Target, got.Body, named, given.wantTarget, given.wantBody)
		}
	}
	if _, named := ofNoProject(Declared{Pattern: "/api/v1/limits"}, Template{Target: "/api/v1/limits"}); named {
		t.Error("a request that names no project is changed to name one that does not exist")
	}
}
