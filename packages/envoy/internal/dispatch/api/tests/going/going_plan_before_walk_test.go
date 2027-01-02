package going_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

// labelsAreWords names, for each read that lists records and calls them by a label, the members of
// each record that are its own words (Content), or none where the label is a name.
var labelsAreWords = map[string][]string{
	"GET /api/v2/asks":                       {"question"},
	"GET /api/v2/artifacts/{id}/asks":        {"question"},
	"GET /api/v2/issues/{key}/asks":          {"question"},
	"GET /api/v2/artifacts/{id}/comments":    {"body", "suggestion"},
	"GET /api/v2/issues/{key}/comments":      {"body", "suggestion"},
	"GET /api/v2/issues/{key}/messages":      {"body"},
	"GET /api/v2/issues/{key}/decisions":     {"heading"},
	"GET /api/v2/agents":                     nil,
	"GET /api/v2/artifacts/{id}/subscribers": nil,
	"GET /api/v2/issues/{key}/artifacts":     nil,
	"GET /api/v2/issues/{key}/step-tasks":    nil,
	"GET /api/v2/issues/{key}/steps":         nil,
	"GET /api/v2/issues/{key}/subscribers":   nil,
	"GET /api/v2/lenses":                     nil,
	"GET /api/v2/me/marks":                   nil,
	"GET /api/v2/members":                    nil,
	"GET /api/v2/priorities":                 nil,
	"GET /api/v2/projects":                   nil,
	"GET /api/v2/projects/{key}/artifacts":   nil,
}

const (
	beforeKept       = "its row keeps what it changes, the issue's fields or its claim, and compares that"
	beforeWrapped    = "its read answers the record inside one member"
	beforeNoRecord   = "no read answers it and no list names it: it is one string of a member of the record above it"
	beforeTwoValues  = "two path values name its record, where a list names its records by one"
	beforeNoRead     = "no read at or above its path answers its record, and no list names it"
	beforeManyAtOnce = "it changes many records at once, and its path names none of them"
	beforeMade       = "it makes its record under a new id that the bar fills in, so no record stands at its path before it"
)

// showsNothingNow is each PUT, PATCH and DELETE whose row shows no value of its record now, with why.
var showsNothingNow = map[string]string{
	"PATCH /api/v2/issues/{key}":                                        beforeKept,
	"PUT /api/v2/issues/{key}/claim":                                    beforeKept,
	"DELETE /api/v2/issues/{key}/claim":                                 beforeKept,
	"PUT /api/v2/projects/{key}/access/persons/{email}":                 beforeNoRecord,
	"DELETE /api/v2/projects/{key}/access/persons/{email}":              beforeNoRecord,
	"PUT /api/v2/projects/{key}/architecture-sources/{owner}/{repo}":    beforeTwoValues,
	"DELETE /api/v2/projects/{key}/architecture-sources/{owner}/{repo}": beforeTwoValues,
	"PUT /api/v2/projects/{key}/spec-sources/{owner}/{repo}":            beforeTwoValues,
	"DELETE /api/v2/projects/{key}/spec-sources/{owner}/{repo}":         beforeTwoValues,
	"PUT /api/v2/results/{id}/state state=retracted":                    beforeNoRead,
	"PUT /api/v2/results/{id}/supersession":                             beforeNoRead,
	"PATCH /api/v2/me/marks":                                            beforeManyAtOnce,
	"PUT /api/v2/issues/{key}/steps/{id}":                               beforeMade,
}

// beforeWorld is a walkedWorld whose calls send every member of their body that the bar fills; a
// call the bar would not make so is walked with its required members alone.
type beforeWorld struct {
	*walkedWorld
}

func (w *beforeWorld) call(operation goingapi.Operation) (goingapi.Call, error) {
	call, err := w.walkedWorld.call(operation)
	var schema map[string]any
	if err != nil || len(operation.Body) == 0 || json.Unmarshal(operation.Body, &schema) != nil {
		return call, err
	}
	properties, _ := w.catalogue.Schema(schema)["properties"].(map[string]any)
	full := goingapi.Call{Method: call.Method, Path: call.Path, Body: map[string]any{}}
	maps.Copy(full.Body, call.Body)
	for member, inner := range properties {
		if _, unfilled := operation.Unfilled[member]; unfilled {
			continue
		}
		if inner, isSchema := inner.(map[string]any); isSchema && full.Body[member] == nil {
			full.Body[member] = w.instance(inner, member, walkedID, nil, false, 1)
		}
	}
	raw, err := full.Raw()
	if err != nil {
		return call, nil
	}
	if full, err = goingapi.ParseCall(raw); err != nil {
		return call, nil
	}
	if resolved, _, err := w.catalogue.Resolve(full); err != nil || resolved.Name != operation.Name {
		return call, nil
	}
	return full, nil
}

// TestEveryChangeToARecordShowsItsValueNowOrSaysWhyNot: each PUT, PATCH and DELETE of the catalogue,
// with every member of its body that the bar fills, is observed in a world whose reads answer every
// record they name. Its row shows the value of the record now (Before), or it stands in
// showsNothingNow with the reason, which the test checks against the catalogue. Each read that
// calls its records by a label says which members of its records are their own words.
func TestEveryChangeToARecordShowsItsValueNowOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	catalogue, err := api.BuildGoingAPI()
	if err != nil {
		t.Fatalf("build the catalogue of the served /api/v2 table: %v", err)
	}
	world := &beforeWorld{walkedWorld: &walkedWorld{catalogue: catalogue}}
	lookups := goingplan.Lookups{
		Person: goingplan.Holder{Kind: "user", ID: "sam@d.example"}, Catalogue: &catalogue, Get: world.get, Read: world.read,
		ListOf: question.ListOf, ReadList: question.ReadList[map[string]any], FindListed: question.FindListed[map[string]any],
	}
	labelled := 0
	for _, read := range catalogue.Operations() {
		if read.Writes() || read.Label == "" && len(read.Content) == 0 {
			continue
		}
		labelled++
		words, said := labelsAreWords[read.Name]
		switch {
		case !said:
			t.Errorf("%s calls its records by %q, and the walk does not say which of its members are their own words", read.Name, read.Label)
		case !slices.Equal(read.Content, words):
			t.Errorf("%s declares Content %v beside its label %q, want %v", read.Name, read.Content, read.Label, words)
		}
	}
	if labelled != len(labelsAreWords) {
		t.Errorf("%d reads call their records by a label, and the walk says what %d labels are", labelled, len(labelsAreWords))
	}
	walked := 0
	for _, operation := range catalogue.Operations() {
		if operation.Method != http.MethodPut && operation.Method != http.MethodPatch && operation.Method != http.MethodDelete {
			continue
		}
		walked++
		call, err := world.call(operation)
		if err != nil {
			t.Errorf("build a call of %s: %v", operation.Name, err)
			continue
		}
		arguments, err := call.Raw()
		if err != nil {
			t.Fatal(err)
		}
		shown, err := goingplan.Observe(context.Background(), lookups, goingplan.Row{Tool: agentwire.ToolDispatch, Arguments: arguments})
		if err != nil {
			if call, err = world.walkedWorld.call(operation); err == nil {
				arguments, err = call.Raw()
			}
			if err == nil {
				shown, err = goingplan.Observe(context.Background(), lookups, goingplan.Row{Tool: agentwire.ToolDispatch, Arguments: arguments})
			}
		}
		if err != nil {
			t.Errorf("observe a row of %s: %v", operation.Name, err)
			continue
		}
		var before map[string]any
		now := json.Unmarshal(shown.Before, &before) == nil && len(before) != 0
		why, alone := showsNothingNow[operation.Name]
		switch {
		case now && alone:
			t.Errorf("%s shows %s now, and stands among the writes that show nothing (%s)", operation.Name, shown.Before, why)
		case !now && !alone:
			t.Errorf("%s shows no value of its record now (Before %s), and gives no reason", operation.Name, shown.Before)
		case alone:
			if fault := beforeReasonFault(catalogue, operation, why); fault != "" {
				t.Errorf("%s shows nothing now because %s, and %s", operation.Name, why, fault)
			}
		}
	}
	for name := range showsNothingNow {
		if _, held := catalogue.Named(name); !held {
			t.Errorf("%s is said to show nothing now, and the catalogue holds no such write", name)
		}
	}
	if walked == 0 {
		t.Fatal("the walk observed no PUT, PATCH or DELETE: it read nothing")
	}
	t.Logf("walked %d writes, %d of them show nothing now", walked, len(showsNothingNow))
}

// beforeReasonFault checks a reason of showsNothingNow against the catalogue, and says what it finds
// false, or "".
func beforeReasonFault(catalogue goingapi.Catalogue, operation goingapi.Operation, why string) string {
	segments := strings.Split(operation.Pattern, "/")
	reads := func(pattern string) bool {
		_, held := catalogue.Named(http.MethodGet + " " + pattern)
		return held || len(catalogue.Lists(pattern)) != 0
	}
	above := slices.ContainsFunc(catalogue.Operations(), func(read goingapi.Operation) bool {
		return !read.Writes() && strings.HasSuffix(read.Pattern, "}") && strings.HasPrefix(operation.Pattern+"/", read.Pattern+"/")
	})
	for at := 1; at < len(segments); at++ {
		above = above || len(catalogue.Lists(strings.Join(segments[:at+1], "/"))) != 0
	}
	switch why {
	case beforeKept:
		if operation.Kept == "" {
			return "it keeps nothing"
		}
	case beforeWrapped:
		var schema map[string]any
		read, held := catalogue.Named(http.MethodGet + " " + operation.Pattern)
		if !held || json.Unmarshal(read.Answer, &schema) != nil {
			return "no read answers its path"
		}
		if properties, _ := catalogue.Schema(schema)["properties"].(map[string]any); len(properties) != 1 {
			return "its read answers " + strings.Join(slices.Sorted(maps.Keys(properties)), ", ")
		}
	case beforeNoRecord:
		if reads(operation.Pattern) {
			return "a read answers it or a list names it"
		}
		if _, held := catalogue.Named(http.MethodGet + " " + strings.Join(segments[:len(segments)-2], "/")); !held {
			return "no read answers the record above it"
		}
	case beforeTwoValues:
		if reads(operation.Pattern) || !strings.HasPrefix(segments[len(segments)-1], "{") || !strings.HasPrefix(segments[len(segments)-2], "{") {
			return "its path does not end in two values, or a read answers it"
		}
	case beforeNoRead:
		if above {
			return "a read at or above its path answers a record, or a list names one"
		}
	case beforeMade:
		if !operation.Makes() {
			return "it makes no record under a new id"
		}
	case beforeManyAtOnce:
		if strings.Contains(operation.Pattern, "{") {
			return "its path names a record"
		}
	default:
		return "the walk knows no such reason"
	}
	return ""
}
