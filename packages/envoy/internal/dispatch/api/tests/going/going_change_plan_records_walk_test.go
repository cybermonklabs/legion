//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

func realCatalogue(t *testing.T) goingapi.Catalogue {
	t.Helper()
	catalogue, err := api.BuildGoingAPI()
	if err != nil {
		t.Fatalf("build the catalogue of the served /api/v2 table: %v", err)
	}
	return catalogue
}

func TestEachKindOfRecordAWriteNamesIsFoundAmongTheRecordsOfAList(t *testing.T) {
	t.Parallel()
	catalogue := realCatalogue(t)
	listed := map[string]bool{}
	replies := 0
	for _, operation := range catalogue.Operations() {
		if !operation.Writes() {
			continue
		}
		segments := strings.Split(operation.Pattern, "/")
		for at, segment := range segments {
			name, placeholder := strings.CutPrefix(segment, "{")
			if !placeholder {
				continue
			}
			name = strings.TrimSuffix(name, "}")
			record := strings.Join(segments[:at+1], "/")
			found := len(catalogue.Lists(record)) != 0 || len(catalogue.ListsOf(operation.Words[name])) != 0
			listed[record] = listed[record] || found
		}
		var body map[string]any
		if json.Unmarshal(operation.Body, &body) != nil {
			continue
		}
		properties, _ := catalogue.Schema(body)["properties"].(map[string]any)
		for _, member := range []string{"reply_to", "in_reply_to"} {
			if properties[member] == nil {
				continue
			}
			replies++
			if _, read := catalogue.Named(operation.Records[member]); !read {
				t.Errorf("%s takes %s and names no read of the records it replies to", operation.Name, member)
			}
		}
	}
	for _, record := range []string{
		"/priorities/{id}", "/agents/{session_id}", "/members/{email}", "/issues/{key}/tasks/{task}", "/messages/{id}",
		"/asks/{id}/followers/{session_id}", "/projects/{key}/access/persons/{email}", "/issues/{key}/decisions/{block_id}",
		"/comments/{id}", "/artifacts/{id}", "/asks/{id}",
	} {
		found, named := listed["/api/v2"+record]
		switch {
		case !named:
			t.Errorf("no write of the catalogue names %s, so the walk cannot read how it is found", record)
		case !found:
			t.Errorf("a write names %s and no list of the catalogue holds such records, by its path or by the word its route gives it", record)
		}
	}
	if replies == 0 {
		t.Error("the walk read no write that replies to a record")
	}
}

var walkSlot = regexp.MustCompile(`\{[^}]+\}`)

func TestEveryQueryKeyThatTakesAListSendsEachValueAndEveryOtherKeySendsOne(t *testing.T) {
	t.Parallel()
	catalogue := realCatalogue(t)
	walked := map[bool]int{}
	lists, ones, reads, writes := 0, 0, 0, 0
	for _, operation := range catalogue.Operations() {
		path := walkSlot.ReplaceAllString(operation.Pattern, "W1")
		for _, parameter := range operation.Query {
			call := goingapi.Call{Method: operation.Method, Path: path, Query: map[string]goingapi.QueryValues{parameter.Name: {"1", "2"}}}
			if len(operation.Picks) != 0 {
				call.Body = operation.Picks
			}
			matched, _, err := catalogue.Resolve(call)
			named := err != nil && strings.Contains(err.Error(), `"`+parameter.Name+`"`)
			if err == nil && matched.Name != operation.Name || err != nil && strings.Contains(err.Error(), "is no operation") {
				t.Errorf("%s: the walk's call %s %s does not reach it: %v", operation.Name, call.Method, call.Path, err)
				continue
			}
			walked[operation.Writes()]++
			if !catalogue.TakesList(parameter) {
				ones++
				if !named || !strings.Contains(err.Error(), "takes one value of the query key") {
					t.Errorf("%s sent its query key %q twice and was resolved with %v, want a refusal", operation.Name, parameter.Name, err)
				}
				continue
			}
			lists++
			if operation.Writes() {
				writes++
			} else {
				reads++
			}
			if named {
				t.Errorf("%s refused two values of its list key %q: %v", operation.Name, parameter.Name, err)
			}
			if want := (url.Values{parameter.Name: {"1", "2"}}).Encode(); !strings.Contains(call.Target(operation), want) {
				t.Errorf("%s sends %s, want both values of %q (%s)", operation.Name, call.Target(operation), parameter.Name, want)
			}
			raw, err := call.Raw()
			again, parsed := goingapi.ParseCall(raw)
			if err != nil || parsed != nil || again.Target(operation) != call.Target(operation) {
				t.Errorf("%s: the stored call %s reads back as %v (%v, %v)", operation.Name, raw, again, err, parsed)
			}
			shown := false
			for _, value := range catalogue.Values(operation, call, nil, nil) {
				shown = shown || value.In == "query" && value.Name == parameter.Name && string(value.Value) == `["1","2"]`
			}
			if !shown {
				t.Errorf("%s: the row does not show both values of %q", operation.Name, parameter.Name)
			}
		}
	}
	if walked[false] == 0 || walked[true] == 0 || lists == 0 || ones == 0 {
		t.Fatalf("UNKNOWN: the walk met %d query keys of reads and %d of writes, %d list keys and %d keys of one value, so it judged no key of one kind", walked[false], walked[true], lists, ones)
	}
	t.Logf("%d query keys of reads and %d of writes: %d list keys (%d of reads, %d of writes) each sent two values, and %d keys of one value were refused two", walked[false], walked[true], lists, reads, writes, ones)
}
