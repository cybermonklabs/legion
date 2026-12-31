package listenerwire

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestASessionsQueryReadsBackAsTheQueryItsValuesSend(t *testing.T) {
	t.Parallel()
	for _, query := range []SessionsQuery{
		{},
		{IDs: []string{}},
		{IDs: []string{"z", "a"}, IncludeUnresponsive: true, Dir: "/work/a b", Title: "rev&iew", Machine: "box-1",
			OmitSubagents: true, OmitUntitled: true, ExcludeIDs: []string{"self", "other"}, Limit: 25},
		{Limit: 1000},
		{ExcludeIDs: []string{"self"}},
	} {
		encoded := query.Values().Encode()
		parsed, err := ParseSessionsRawQuery(encoded)
		if err != nil {
			t.Fatalf("ParseSessionsRawQuery(%q) = %v, want %+v", encoded, err, query)
		}
		if !reflect.DeepEqual(parsed, query) {
			t.Errorf("ParseSessionsRawQuery(%q) = %#v, want %#v", encoded, parsed, query)
		}
	}
	if encoded := (SessionsQuery{}).Values().Encode(); encoded != "" {
		t.Errorf("the zero query sends %q, want no key", encoded)
	}
	negative := SessionsQuery{Limit: -1}.Values().Encode()
	var refusal *SessionsQueryError
	if _, err := ParseSessionsRawQuery(negative); negative != "limit=-1" || !errors.As(err, &refusal) || refusal.Key != "limit" {
		t.Errorf("Limit -1 sends %q, which reads as %v; want limit=-1, which the listener refuses naming limit", negative, err)
	}
}

func TestParseSessionsRawQueryReadsTheQueryClientsSendToday(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]SessionsQuery{
		"": {},
		"ids=+z+,,a,a,&include=unresponsive,other&dir=work&dir=ignored&title=rev&subagents=true&untitled=true": {IDs: []string{"z", "a"}, IncludeUnresponsive: true, Dir: "work", Title: "rev"},
		"page_token=abc&page_token=def&cursor=x&limit=2":                                                       {Limit: 2},
		"include=other&ids=+,+":               {IDs: []string{}},
		"title=%ZZ&dir=work":                  {Dir: "work"},
		"%ZZ=1&limit=2":                       {Limit: 2},
		"limit=%31%30":                        {Limit: 10},
		"dir=a;b&title=t":                     {Title: "t"},
		"machine=a%3Bb":                       {Machine: "a;b"},
		"page_token=%ZZ&machine=box-1":        {Machine: "box-1"},
		"limit=3" + strings.Repeat("&", 9999): {Limit: 3},
	} {
		parsed, err := ParseSessionsRawQuery(raw)
		if err != nil || !reflect.DeepEqual(parsed, want) {
			t.Errorf("ParseSessionsRawQuery(%.80q) = %#v, %v; want %#v", raw, parsed, err, want)
		}
	}
}

func TestParseSessionsRawQueryRefusesAKeyItCannotRead(t *testing.T) {
	t.Parallel()
	ids := make([]string, 201)
	for i := range ids {
		ids[i] = fmt.Sprintf("session-%d", i)
	}
	for _, refused := range []struct {
		raw string
		key string
	}{
		{"limit=0", "limit"},
		{"limit=1001", "limit"},
		{"limit=ten", "limit"},
		{"limit=", "limit"},
		{"limit=1&limit=2", "limit"},
		{"limit=%ZZ", "limit"},
		{"lim%69t=1%", "limit"},
		{"limit=1;2", "limit"},
		{"machine=a&machine=b", "machine"},
		{"machine=box;1", "machine"},
		{"dir=x;machine=box", "machine"},
		{"subagents=no", "subagents"},
		{"subagents=FALSE", "subagents"},
		{"subagents=false&subagents=false", "subagents"},
		{"subagents=fals%e", "subagents"},
		{"untitled=", "untitled"},
		{"untitled=true&untitled=false", "untitled"},
		{"untitled=%ZZ", "untitled"},
		{"ids=a&ids=b", "ids"},
		{"exclude_ids=a&exclude_ids=b", "exclude_ids"},
		{"exclude_ids=s1,%ZZ", "exclude_ids"},
		{"ids=" + strings.Join(ids, ","), "ids"},
		{"exclude_ids=" + strings.Join(ids, ","), "exclude_ids"},
	} {
		_, err := ParseSessionsRawQuery(refused.raw)
		var refusal *SessionsQueryError
		if !errors.As(err, &refusal) || refusal.Key != refused.key || !strings.Contains(refusal.Reason, refused.key) {
			t.Errorf("ParseSessionsRawQuery(%.60q) = %#v, want a refusal of %s that names it", refused.raw, err, refused.key)
		}
	}
	for _, refused := range []struct{ raw, key, reason string }{
		{"title=a;limit=5", "limit", "limit is not one query value: its escape does not decode, or a semicolon joins it to another pair"},
		{"machine=", "machine", "machine takes a host or machine_id, not an empty value"},
		{"machine=%ZZ", "machine", "machine is not one query value: its escape does not decode, or a semicolon joins it to another pair"},
		{"title=a;subagents=false", "subagents", "subagents is not one query value: its escape does not decode, or a semicolon joins it to another pair"},
		{"title=a;untitled=false", "untitled", "untitled is not one query value: its escape does not decode, or a semicolon joins it to another pair"},
		{"title=a;exclude_ids=s1", "exclude_ids", "exclude_ids is not one query value: its escape does not decode, or a semicolon joins it to another pair"},
		{"limit=1" + strings.Repeat("&", 10000), "", "the query holds more than 10000 parameters"},
	} {
		_, err := ParseSessionsRawQuery(refused.raw)
		var refusal *SessionsQueryError
		if !errors.As(err, &refusal) || refusal.Key != refused.key || refusal.Reason != refused.reason {
			t.Errorf("ParseSessionsRawQuery(%.60q) = %#v, want key %q and reason %q", refused.raw, err, refused.key, refused.reason)
		}
	}
	for _, kept := range []string{"limit=1", "limit=1000", "ids=" + strings.Join(ids[:200], ",") + ",session-0", "exclude_ids=" + strings.Join(ids[:200], ",")} {
		if _, err := ParseSessionsRawQuery(kept); err != nil {
			t.Errorf("ParseSessionsRawQuery(%.60q) = %v, want it read", kept, err)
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
			header.Add("Envoy-Total", value)
		}
		got, ok := SessionsTotal(header)
		if got != test.want || ok != test.wantOK {
			t.Errorf("SessionsTotal(Envoy-Total: %q) = %d, %v; want %d, %v", test.values, got, ok, test.want, test.wantOK)
		}
	}
}
