//go:build testhooks

package going_test

import (
	"cmp"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
)

type recordKind struct{ kind, member, value, source string }

func TestEveryReadOfTheCommandBarRecordsEachRecordItAnswersAsASourceOfItsKind(t *testing.T) {
	t.Parallel()
	const addressed, answered = "11111111-1111-4111-8111-111111111111", "33333333-3333-4333-8333-333333333333"
	session := recordKind{going.SourceSessionForTest, "session_id", "legion-walk-1", "legion-walk-1"}
	document := recordKind{going.SourceDocumentForTest, "id", answered, answered}
	ask := recordKind{going.SourceAskForTest, "id", answered, answered}
	comment := recordKind{going.SourceCommentForTest, "id", answered, answered}
	message := recordKind{going.SourceMessageForTest, "id", answered, answered}
	issue := recordKind{going.SourceProjectForTest, "key", "VAULT-7", "VAULT"}
	kinds := map[string]recordKind{
		"AgentResponse": session, "agentStateRow": session, "KnownSession": session, "agentPodRow": session,
		"ArtifactV2": document, "AskV2": ask,
		"ShapedComment": comment, "commentReadV2": comment,
		"agentMessageV2": message, "messageThreadV2": message, "messageReadV2": message,
		"IssueReadV2": issue, "issueListItemV2": issue,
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
		made := make(going.GoingSourcesForTest)
		going.GoingSourcesReadFromForTest(made, sources, route.Pattern, filledPath(route.Pattern, addressed), raw)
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

const (
	readOfEveryCaller = "it answers every caller the same rows (SightDeployment), which belong to no project, so no reader can " +
		"lose what an answer from it holds"
	readOfThePerson = "it answers the caller's own rows, and the run records the read as that person's own (sourceOwn), so " +
		"an answer from it is withheld from every reader but that person; a record of a project the answer names is " +
		"recorded by its name all the same"
	readOfRepositories = "the merge bot's records of a repository's branches and pull requests, which belong to no project " +
		"and which every full member reads (open); an issue a branch names is recorded by its name"
	readOfPeople = "people, whom every full member reads (open): a person is no project's record"
	readOfCounts = "counts, which hold no words of any record"
)

var readsWithoutASource = map[string]string{
	"/api/v2/ci-reconcile-passes":                          "the CI reconciler's passes, their counts and states, which hold no words of any record",
	"/api/v2/credential-requests":                          "the deployment's pending credential requests, which belong to no project and which every full member reads (open); a project or issue their words name is recorded by its name",
	"/api/v2/lenses":                                       "the lenses of one node: the on or chain query and every address of the answer is a dispatch:// address that names the node's issue or project, which the read records by its name",
	"/api/v2/members":                                      readOfPeople,
	"/api/v2/users":                                        readOfPeople,
	"/api/v2/merge-bot/journal":                            readOfRepositories,
	"/api/v2/merge-bot/tree-checks":                        readOfRepositories,
	"/api/v2/merge-window/decisions":                       readOfRepositories,
	"/api/v2/merge-window/labels":                          readOfRepositories,
	"/api/v2/merge-window/tail":                            readOfRepositories,
	"/api/v2/repositories/{owner}/{repo}/forward-merge":    readOfRepositories,
	"/api/v2/repositories/{owner}/{repo}/app-installation": "whether the GitHub App is installed on one repository: " + readOfCounts,
	"/api/v2/projects":                                     "the list of projects, which the read's offer judges: it records each listed project its reader saw",
	"/api/v2/reference-reads":                              "single reads answered at once, each member made from what its single read is made from (TestEachMemberOfTheReadOfManyRecordsIsMadeFromWhatItsSingleReadIsMadeFrom): a built answer names no single read",
	"/api/v2/reference-row-count":                          "the number of links to one node: " + readOfCounts,
	"/api/v2/references":                                   "nodes, each recorded by its kind, which TestAReadSaysWhatAnAnswerFromItIsMadeFrom feeds one by one: a built answer names no node's kind",
	"/api/v2/related-check-stats":                          "related-check offers by outcome: " + readOfCounts,
	"/api/v2/search-coverage":                              "the search index by kind of record: " + readOfCounts,
	"/api/v2/words":                                        "the words one person asked about, which are that person's and no project's record",
}

func TestEveryReadOfTheCommandBarRecordsWhatItAnswersOrSaysWhyItNeedsNoSource(t *testing.T) {
	t.Parallel()
	served := servedV2Routes()
	catalogue, err := api.BuildGoingAPIForTest(served)
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	mounts, sources := catalogue.Mounts(), api.GoingReadSourcesForTest()
	held := map[string]bool{going.SourceProjectForTest: true, going.SourceDocumentForTest: true, going.SourceCommentForTest: true,
		going.SourceAskForTest: true, going.SourceMessageForTest: true, going.SourceSessionForTest: true, going.SourcePersonForTest: true, "unknown": true}
	walked := make(map[string]int)
	for _, route := range served {
		if route.Method != http.MethodGet || !mounts[[2]string{route.Method, route.Pattern}] {
			continue
		}
		rows := sources[route.Pattern]
		reason, excused := readsWithoutASource[route.Pattern]
		switch {
		case core.GoingReadRowsNothingForTest(&rows):
			walked[readOfEveryCaller]++
			continue
		case core.GoingReadRowsOwnForTest(&rows):
			walked[readOfThePerson]++
			continue
		}
		raw, err := json.Marshal(builtAnswer(reflect.TypeOf(route.ShapeForAPI().Response), "", 0, builtRow.text))
		if err != nil {
			t.Fatal(err)
		}
		made := make(going.GoingSourcesForTest)
		going.GoingSourcesReadFromForTest(made, sources, route.Pattern, filledPath(route.Pattern, "11111111-1111-4111-8111-111111111111"), raw)
		recorded, err := json.Marshal(made)
		if err != nil {
			t.Fatal(err)
		}
		var byKind map[string][]string
		if err := json.Unmarshal(recorded, &byKind); err != nil {
			t.Fatal(err)
		}
		holds := false
		for kind, ids := range byKind {
			holds = holds || held[kind] && len(ids) != 0
		}
		switch {
		case holds && excused:
			t.Errorf("%s records %s, so readsWithoutASource need not say %q", route.Pattern, recorded, reason)
		case !holds && !excused:
			t.Errorf("%s answers %s and records %s: a person who loses a record it answers keeps an answer made from it", route.Pattern, raw, recorded)
		case holds:
			walked["records"]++
		default:
			walked[route.Pattern]++
		}
	}
	for pattern := range readsWithoutASource {
		if walked[pattern] == 0 {
			t.Errorf("readsWithoutASource names %s, which is no read of the command bar that records nothing", pattern)
		}
	}
	for _, class := range []string{readOfEveryCaller, readOfThePerson, "records"} {
		if walked[class] == 0 {
			t.Errorf("the walk met no read of the class %q, so it read nothing it could judge", class)
		}
	}
}

func TestEachMemberOfTheReadOfManyRecordsIsMadeFromWhatItsSingleReadIsMadeFrom(t *testing.T) {
	t.Parallel()
	const one, two, three = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222", "33333333-3333-4333-8333-333333333333"
	sources := api.GoingReadSourcesForTest()
	madeFrom := func(members ...string) map[string][]string {
		t.Helper()
		query := url.Values{}
		for _, member := range members {
			var read struct {
				Read string `json:"read"`
			}
			if err := json.Unmarshal([]byte(member), &read); err != nil {
				t.Fatal(err)
			}
			query.Add("read", read.Read)
		}
		made := make(going.GoingSourcesForTest)
		going.GoingSourcesReadFromForTest(made, sources, "/api/v2/reference-reads", "/api/v2/reference-reads?"+query.Encode(),
			[]byte(`{"items":[`+strings.Join(members, ",")+`],"total":`+strconv.Itoa(len(members))+`,"limit":10,"offset":0}`))
		recorded, err := json.Marshal(made)
		if err != nil {
			t.Fatal(err)
		}
		var byKind map[string][]string
		if err := json.Unmarshal(recorded, &byKind); err != nil {
			t.Fatal(err)
		}
		return byKind
	}
	made := madeFrom(`{"read":"/api/v1/agents/legion-ferry-1/artifacts/notes","status":200,"body":{"id":"`+one+`","name":"notes"}}`,
		`{"read":"/api/v1/comments/`+two+`","status":200,"body":{"id":"`+two+`","body":"Tides"}}`,
		`{"read":"/api/v1/asks/`+three+`","status":404,"body":{"code":"NOT_FOUND","error":"no such ask"}}`)
	if !slices.Contains(made[going.SourceSessionForTest], "legion-ferry-1") || !slices.Contains(made[going.SourceCommentForTest], two) ||
		slices.Contains(made[going.SourceAskForTest], three) {
		t.Errorf("the members are made from %v, want the session whose file one reads and the comment another reads, and nothing of the refused ask", made)
	}
	for _, name := range graph.ReferenceReadRoutes {
		pattern := strings.TrimPrefix(name, http.MethodGet+" ")
		path := filledPath(pattern, one)
		if unknown := madeFrom(`{"read":"` + path + `","status":200,"body":{}}`)["unknown"]; len(unknown) != 0 {
			t.Errorf("a member that reads %s is made from what nobody can judge (%v): goingReadRowsOf decides nothing for %s", path, unknown, pattern)
		}
	}
}

func builtAnswer(kind reflect.Type, name string, depth int, text func(string) string) any {
	if kind == nil || depth > 6 {
		return nil
	}
	for kind.Kind() == reflect.Pointer {
		kind = kind.Elem()
	}
	switch {
	case kind == reflect.TypeFor[time.Time]():
		return "2026-12-31T09:00:00Z"
	case kind == reflect.TypeFor[json.RawMessage]():
		return map[string]any{"words": text("words")}
	}
	switch kind.Kind() {
	case reflect.Struct:
		object := make(map[string]any)
		for _, field := range reflect.VisibleFields(kind) {
			member, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if !field.IsExported() || field.Anonymous && member == "" || member == "-" {
				continue
			}
			object[cmp.Or(member, field.Name)] = builtAnswer(field.Type, cmp.Or(member, field.Name), depth+1, text)
		}
		return object
	case reflect.Slice, reflect.Array:
		if kind.Elem().Kind() == reflect.Uint8 {
			return text("words")
		}
		return []any{builtAnswer(kind.Elem(), name, depth+1, text)}
	case reflect.Map:
		return map[string]any{text("project"): builtAnswer(kind.Elem(), name, depth+1, text)}
	case reflect.Bool:
		return false
	case reflect.String:
		return text(strings.ToLower(name))
	case reflect.Interface:
		return text("words")
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32,
		reflect.Uint64, reflect.Float32, reflect.Float64:
		return 1
	}
	return nil
}

type rowValues struct{ project, issue, session, id, words string }

var builtRow = rowValues{"VAULT", "VAULT-1", "ses-vault", "33333333-3333-4333-8333-333333333333", "Harbour words of the vault"}

func (v rowValues) text(member string) string {
	switch {
	case member == "project" || member == "project_key" || member == "projects" || strings.HasSuffix(member, "_project"):
		return v.project
	case member == "key" || member == "keys" || member == "issue" || member == "parent" || member == "blocked_by" || member == "blocks" ||
		strings.HasSuffix(member, "_key") || strings.HasSuffix(member, "_keys"):
		return v.issue
	case member == "session_id" || member == "session" || strings.HasSuffix(member, "_session_id"):
		return v.session
	case member == "id" || member == "ids" || strings.HasSuffix(member, "_id"):
		return v.id
	case member == "address" || strings.HasSuffix(member, "_address"):
		return "dispatch://" + v.issue + "/spec#b-abcdefgh"
	}
	return v.words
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
