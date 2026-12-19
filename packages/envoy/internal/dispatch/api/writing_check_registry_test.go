package api

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/writingcheck"
)

// mountedRequests is, for every route the table mounts with its test hooks in, by "<method>
// <pattern>", the zero value of each Go type its request may be: what the writing check's tests
// read a route's prose off. That is its shape's request (apiRoute.shape), or for a state or kind
// union, whose shape leaves the request out, each of its arms. It reads the server's own table at
// run time, not the package's source.
func mountedRequests() map[string][]any {
	requests := map[string][]any{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		name := route.Method + " " + route.Pattern
		switch route.Body.Kind {
		case bodyStateUnion, bodyKindUnion:
			for _, arm := range slices.Sorted(maps.Keys(route.Body.Arms)) {
				requests[name] = append(requests[name], route.Body.Arms[arm])
			}
		default:
			requests[name] = []any{route.shape().Request}
		}
	}
	return requests
}

// unmarkedProseMembers is every member of request that holds text and that the registry marks
// neither prose nor not prose: the members TestTheProseRegistryMarksEveryRequestStringField fails
// on.
func unmarkedProseMembers(request reflect.Type) []string {
	var missing []string
	walkProseMembers(request, func(member proseMember) {
		if member.leaf && !member.marked {
			missing = append(missing, member.path)
		}
	})
	return missing
}

// TestTheProseRegistryMarksEveryRequestStringField holds the registry (writing_check_fields.go) to
// every request type a mounted route takes, at both versions and in each arm of a union: each
// member that holds text is marked prose or not prose with a reason, and no mark names a member no
// mounted request carries.
func TestTheProseRegistryMarksEveryRequestStringField(t *testing.T) {
	t.Parallel()
	reached := map[reflect.Type]map[string]bool{}
	requests := mountedRequests()
	for _, name := range slices.Sorted(maps.Keys(requests)) {
		for _, request := range requests[name] {
			walkProseMembers(reflect.TypeOf(request), func(member proseMember) {
				if reached[member.owner] == nil {
					reached[member.owner] = map[string]bool{}
				}
				reached[member.owner][member.name] = true
				if member.leaf && (!member.marked || (!member.mark.prose && member.mark.why == "")) {
					t.Errorf("%s: %s has no prose mark or exclusion reason", name, member.path)
				}
			})
		}
	}
	for owner, marks := range proseRegistry {
		for member := range marks {
			if !reached[owner][member] {
				t.Errorf("proseRegistry marks %s.%s, which no mounted request carries", owner, member)
			}
		}
	}
}

// TestTheProseRegistryFindsAnUnmarkedField is the negative control of the registry test: a
// request type with a string member the registry does not mark, nested and plain, is found.
func TestTheProseRegistryFindsAnUnmarkedField(t *testing.T) {
	t.Parallel()
	type nested struct {
		Words string `json:"words"`
	}
	type probe struct {
		Plain  string            `json:"plain"`
		Nested []nested          `json:"nested"`
		Map    map[string]string `json:"map"`
		Raw    json.RawMessage   `json:"raw"`
		Any    any               `json:"any"`
		Count  int               `json:"count"`
	}
	want := []string{"plain", "nested[].words", "map", "raw", "any"}
	if got := unmarkedProseMembers(reflect.TypeFor[probe]()); !slices.Equal(got, want) {
		t.Errorf("unmarked members = %q, want %q", got, want)
	}
	if unmarked := unmarkedProseMembers(reflect.TypeFor[commentInput]()); len(unmarked) != 0 {
		t.Errorf("commentInput has unmarked members %q", unmarked)
	}
}

// TestTheProseRegistryReadsEveryProseFieldOfARequest pins the reading: nested members, lists by
// index, a raw member through its shape, and nothing the registry marks not prose.
func TestTheProseRegistryReadsEveryProseFieldOfARequest(t *testing.T) {
	t.Parallel()
	reason := "This issue has no part in the architecture."
	question := "Which port should the server use?"
	var ask createAskInput
	ask.Question = question
	ask.Options = []model.AskOption{{Label: "Port one", Description: "The old port."}, {Label: "Port two"}}
	quote := "a quote of the document"
	ask.Anchor = &model.AnchorInput{Artifact: "doc", Quote: &quote}
	want := []writingcheck.Field{
		{Name: "question", Text: question},
		{Name: "options[0].label", Text: "Port one"},
		{Name: "options[0].description", Text: "The old port."},
		{Name: "options[1].label", Text: "Port two"},
	}
	if got := proseFieldsOf(ask); !reflect.DeepEqual(got, want) {
		t.Errorf("ask fields = %+v, want %+v", got, want)
	}
	issue := createIssueInput{Title: "A title", Components: json.RawMessage(`{"mode":"none","reason":"` + reason + `"}`)}
	if got := proseFieldsOf(issue); !reflect.DeepEqual(got, []writingcheck.Field{
		{Name: "title", Text: "A title"}, {Name: "components.reason", Text: reason},
	}) {
		t.Errorf("issue fields = %+v", got)
	}
	edit := editArtifactInput{Ops: []model.EditOp{{Op: "replace", Find: "old words", With: "New words."}}}
	if got := proseFieldsOf(edit); !reflect.DeepEqual(got, []writingcheck.Field{{Name: "ops[0].with", Text: "New words."}}) {
		t.Errorf("edit fields = %+v, want the text the edit adds alone", got)
	}
}
