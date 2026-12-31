package changeplan_test

import (
	"encoding/json"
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
