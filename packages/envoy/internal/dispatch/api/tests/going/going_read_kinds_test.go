//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type recordKind struct{ kind, member, value, source string }

func TestEveryReadOfTheCommandBarRecordsEachRecordItAnswersAsASourceOfItsKind(t *testing.T) {
	t.Parallel()
	const addressed, answered = "11111111-1111-4111-8111-111111111111", "33333333-3333-4333-8333-333333333333"
	session := recordKind{core.SourceSessionForTest, "session_id", "legion-walk-1", "legion-walk-1"}
	document := recordKind{core.SourceDocumentForTest, "id", answered, answered}
	ask := recordKind{core.SourceAskForTest, "id", answered, answered}
	comment := recordKind{core.SourceCommentForTest, "id", answered, answered}
	message := recordKind{core.SourceMessageForTest, "id", answered, answered}
	issue := recordKind{core.SourceProjectForTest, "key", "VAULT-7", "VAULT"}
	kinds := map[string]recordKind{
		"AgentResponse": session, "ArtifactV2": document, "AskV2": ask,
		"ShapedComment": comment, "commentReadV2": comment,
		"agentMessageV2": message, "messageThreadV2": message, "messageReadV2": message,
		"issueReadV2": issue, "issueListItemV2": issue,
	}
	served := servedV2Routes()
	catalogue, err := api.BuildGoingAPIForTest(served)
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	mounts, sources := catalogue.Mounts(), api.GoingReadSourcesForTest()
	met := make(map[string]int)
	for _, route := range served {
		if route.Method != http.MethodGet || !mounts[[2]string{route.Method, route.Pattern}] {
			continue
		}
		record, paged := answeredRecord(reflect.TypeOf(route.ShapeForAPI().Response))
		if record == nil {
			continue
		}
		want, known := kinds[record.Name()]
		if !known {
			continue
		}
		met[record.Name()]++
		if _, holds := jsonMember(record, want.member); !holds {
			t.Errorf("%s answers %s records, which hold no member %s to name each by", route.Pattern, record.Name(), want.member)
			continue
		}
		var body any = map[string]any{want.member: want.value}
		if paged {
			body = map[string]any{"items": []any{body}, "total": 1}
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		made := make(core.GoingSourcesForTest)
		core.GoingSourcesReadFromForTest(made, sources, route.Pattern, filledPath(route.Pattern, addressed), raw)
		recorded, err := json.Marshal(made)
		if err != nil {
			t.Fatal(err)
		}
		var byKind map[string][]string
		if err := json.Unmarshal(recorded, &byKind); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(byKind[want.kind], want.source) {
			t.Errorf("%s answers a %s record and records %s, which holds no %s %s, so a person who loses that record keeps the answer",
				route.Pattern, record.Name(), recorded, want.kind, want.source)
		}
	}
	for name := range kinds {
		if met[name] == 0 {
			t.Errorf("no read of the command bar answers %s records, so the walk would pass without reading one", name)
		}
	}
}

func answeredRecord(answer reflect.Type) (reflect.Type, bool) {
	for answer != nil && answer.Kind() == reflect.Pointer {
		answer = answer.Elem()
	}
	if answer == nil || answer.Kind() != reflect.Struct {
		return answer, false
	}
	if items, holds := jsonMember(answer, "items"); holds && items.Type.Kind() == reflect.Slice {
		return items.Type.Elem(), true
	}
	return answer, false
}

func jsonMember(record reflect.Type, member string) (reflect.StructField, bool) {
	for _, field := range reflect.VisibleFields(record) {
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if field.Anonymous && name == "" || name == "-" {
			continue
		}
		if name == "" {
			name = field.Name
		}
		if name == member {
			return field, true
		}
	}
	return reflect.StructField{}, false
}

func filledPath(pattern, addressed string) string {
	segments := strings.Split(pattern, "/")
	for at, segment := range segments {
		switch {
		case !strings.HasPrefix(segment, "{"):
		case segment == "{key}" && segments[at-1] == "issues":
			segments[at] = "FERRY-1"
		case segment == "{key}":
			segments[at] = "FERRY"
		case segment == "{session_id}":
			segments[at] = "legion-ferry-1"
		case segment == "{number}":
			segments[at] = "1"
		default:
			segments[at] = addressed
		}
	}
	return strings.Join(segments, "/")
}
