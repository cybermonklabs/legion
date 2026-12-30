package listenerwire

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestASessionsQueryReadsBackAsTheQueryItsValuesSend(t *testing.T) {
	t.Parallel()
	for _, query := range []SessionsQuery{
		{},
		{IDs: []string{}},
		{IDs: []string{"z", "a"}, IncludeUnresponsive: true, Dir: "/work/a b", Title: "rev&iew", Machine: "box-1",
			OmitSubagents: true, OmitUntitled: true, ExcludeIDs: []string{"self", "other"}, Limit: 25, PageToken: "tok/en+="},
		{Limit: MaxSessionPageLimit},
		{ExcludeIDs: []string{"self"}, PageToken: "token"},
	} {
		encoded := query.Values().Encode()
		values, err := url.ParseQuery(encoded)
		if err != nil {
			t.Fatalf("%+v encodes %q, which does not parse: %v", query, encoded, err)
		}
		parsed, err := ParseSessionsQuery(values)
		if err != nil {
			t.Fatalf("ParseSessionsQuery(%q) = %v, want %+v", encoded, err, query)
		}
		if !reflect.DeepEqual(parsed, query) {
			t.Errorf("ParseSessionsQuery(%q) = %#v, want %#v", encoded, parsed, query)
		}
	}
	if encoded := (SessionsQuery{}).Values().Encode(); encoded != "" {
		t.Errorf("the zero query sends %q, want no key, as a client of every session sends today", encoded)
	}
}

func TestParseSessionsQueryReadsTheQueryClientsSendToday(t *testing.T) {
	t.Parallel()
	values, err := url.ParseQuery("ids=+z+,,a,a,&include=unresponsive,other&dir=work&dir=ignored&title=rev&subagents=true&untitled=true")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseSessionsQuery(values)
	if err != nil {
		t.Fatalf("ParseSessionsQuery = %v", err)
	}
	want := SessionsQuery{IDs: []string{"z", "a"}, IncludeUnresponsive: true, Dir: "work", Title: "rev"}
	if !reflect.DeepEqual(parsed, want) {
		t.Errorf("ParseSessionsQuery = %#v, want %#v", parsed, want)
	}
	absent, err := ParseSessionsQuery(url.Values{"include": {"other"}, "ids": {" , "}})
	if err != nil || absent.IncludeUnresponsive || absent.IDs == nil || len(absent.IDs) != 0 {
		t.Errorf("ParseSessionsQuery(include=other&ids= , ) = %#v, %v; want no unresponsive rows and an empty non-nil IDs", absent, err)
	}
}

func TestParseSessionsQueryRefusesAKeyItCannotRead(t *testing.T) {
	t.Parallel()
	ids := make([]string, MaxSessionQueryIDs+1)
	for i := range ids {
		ids[i] = fmt.Sprintf("session-%d", i)
	}
	for _, refused := range []struct {
		query string
		key   string
	}{
		{"limit=0", "limit"},
		{"limit=-1", "limit"},
		{"limit=" + strconv.Itoa(MaxSessionPageLimit+1), "limit"},
		{"limit=ten", "limit"},
		{"limit=2.5", "limit"},
		{"subagents=no", "subagents"},
		{"subagents=FALSE", "subagents"},
		{"untitled=", "untitled"},
		{"ids=a&ids=b", "ids"},
		{"exclude_ids=a&exclude_ids=b", "exclude_ids"},
		{"ids=" + strings.Join(ids, ","), "ids"},
		{"exclude_ids=" + strings.Join(ids, ","), "exclude_ids"},
	} {
		values, err := url.ParseQuery(refused.query)
		if err != nil {
			t.Fatal(err)
		}
		_, err = ParseSessionsQuery(values)
		var refusal *SessionsQueryError
		if !errors.As(err, &refusal) || refusal.Key != refused.key || !strings.Contains(refusal.Reason, refused.key) {
			t.Errorf("ParseSessionsQuery(%.60s) = %v, want a refusal of %s that names it", refused.query, err, refused.key)
		}
	}
	for _, kept := range []string{"limit=1", "limit=" + strconv.Itoa(MaxSessionPageLimit), "ids=" + strings.Join(ids[:MaxSessionQueryIDs], ",") + ",session-0"} {
		values, err := url.ParseQuery(kept)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ParseSessionsQuery(values); err != nil {
			t.Errorf("ParseSessionsQuery(%.60s) = %v, want it read", kept, err)
		}
	}
}

func TestSessionsNextPageReadsTheOneNextLink(t *testing.T) {
	t.Parallel()
	const target = "/v1/sessions?limit=2&page_token=abc"
	for _, test := range []struct {
		links  []string
		want   string
		wantOK bool
	}{
		{links: []string{"<" + target + `>; rel="next"`}, want: target, wantOK: true},
		{links: []string{`</api/v2/openapi.json>; rel="service-desc"`, "<" + target + ">; rel=next"}, want: target, wantOK: true},
		{links: []string{`</v1/sessions?limit=2>; rel="first", <` + target + `>; rel="next"`}, want: target, wantOK: true},
		{links: nil},
		{links: []string{`</v1/sessions?limit=2>; rel="last"`}},
		{links: []string{"<" + target + `>; rel="next"`, `</v1/sessions?page_token=other>; rel="next"`}},
	} {
		header := http.Header{}
		for _, link := range test.links {
			header.Add("Link", link)
		}
		got, ok := SessionsNextPage(header)
		if got != test.want || ok != test.wantOK {
			t.Errorf("SessionsNextPage(Link: %q) = %q, %v; want %q, %v", test.links, got, ok, test.want, test.wantOK)
		}
	}
}

func TestSessionsTotalReadsAWholeNumberAlone(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		values []string
		want   int
		wantOK bool
	}{
		{values: []string{"7"}, want: 7, wantOK: true},
		{values: []string{"0"}, want: 0, wantOK: true},
		{values: nil},
		{values: []string{"seven"}},
		{values: []string{"-1"}},
		{values: []string{"7", "8"}},
	} {
		header := http.Header{}
		for _, value := range test.values {
			header.Add(SessionsTotalHeader, value)
		}
		got, ok := SessionsTotal(header)
		if got != test.want || ok != test.wantOK {
			t.Errorf("SessionsTotal(%s: %q) = %d, %v; want %d, %v", SessionsTotalHeader, test.values, got, ok, test.want, test.wantOK)
		}
	}
}
