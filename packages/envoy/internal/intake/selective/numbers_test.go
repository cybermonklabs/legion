package selective

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestCompactWorkflowNumbersMatchFullMapping(t *testing.T) {
	t.Parallel()
	for _, array := range []string{
		`[]`, `[{}]`, `[null,7,"ignored",{}]`,
		`[{"number":0},{"number":-0},{"number":1.25},{"number":true},{"number":false},{"number":null},{"number":""},{"number":","}]`,
		`[{"number":9007199254740993},{"number":9223372036854775808},{"number":1e308}]`,
		`[{"number":{"z":[true,null,"<&"],"a":1}},{"number":[1,2.5,"<&"]}]`,
		`[{"number":1,"number":"last"},{"number":"x","number":null},{"\u006eumber":"escaped"}]`,
	} {
		body := []byte(`{"action":"completed","workflow_run":{"path":".github/workflows/ci-results.yaml","pull_requests":` + array + `}}`)
		var full map[string]any
		if err := json.Unmarshal(body, &full); err != nil {
			t.Fatal(err)
		}
		got, err := Decode(body, "github", "workflow_run")
		if err != nil {
			t.Fatal(err)
		}
		oldItems := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "workflow_run", Body: full}, "@legion")
		newItems := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "workflow_run", Body: got}, "@legion")
		for i := range oldItems {
			oldItems[i].IssuedAt = 0
		}
		for i := range newItems {
			newItems[i].IssuedAt = 0
		}
		if !reflect.DeepEqual(oldItems, newItems) {
			t.Fatalf("array %s changed mapping\nold %#v\nnew %#v", array, oldItems, newItems)
		}
		fullRun := full["workflow_run"].(map[string]any)
		var parts []string
		for _, item := range fullRun["pull_requests"].([]any) {
			object, _ := item.(map[string]any)
			value := object["number"]
			if value == nil {
				continue
			}
			text := fmt.Sprintf("%v", value)
			if number, ok := value.(float64); ok && number == math.Trunc(number) {
				text = strconv.FormatFloat(number, 'f', -1, 64)
			}
			if text != "" {
				parts = append(parts, text)
			}
		}
		want := strings.Join(parts, ",")
		prs := got["workflow_run"].(map[string]any)["pull_requests"].([]any)
		actual := ""
		if len(prs) > 0 {
			actual, _ = prs[0].(map[string]any)["number"].(string)
		}
		if actual != want || (len(prs) > 0) != (len(fullRun["pull_requests"].([]any)) > 0) {
			t.Fatalf("array %s: compact value %q != %q, len=%d", array, actual, want, len(prs))
		}
	}
}

func TestNumberVisitorPreservesDuplicatesAndBorrowedLastMember(t *testing.T) {
	t.Parallel()
	body := []byte(`{"check_run":{"pull_requests":[{"number":9}]},"check_run":{"id":7,"name":"ci","head_sha":"abc","pull_requests":[{"number":8}],"\u0070ull_requests":[null,7,{}, {"number":-0},{"number":"0042"},{"number":2,"number":3},{"number":3},{"number":false},{"number":9007199254740993}]}}`)
	payload, err := Decode(body, "github", "check_run")
	if err != nil {
		t.Fatal(err)
	}
	array := PullRequestArray(body, "check_run")
	var got []string
	if err := VisitPullRequestNumbers(array, func(number string) error { got = append(got, number); return nil }); err != nil {
		t.Fatal(err)
	}
	want := []string{"-0", "0042", "3", "3", "9007199254740992"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("numbers=%q, want %q", got, want)
	}
	prs := payload["check_run"].(map[string]any)["pull_requests"].([]any)
	if len(prs) != 1 || contracts.GithubPRNumber(prs[0].(map[string]any)["number"]) != "-0" {
		t.Fatalf("representative lost original negative zero: %#v", prs)
	}
	// The span must borrow body, not allocate or retain a second array copy.
	found := false
	for i := range body {
		if &body[i] == &array[0] {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("array did not borrow the input")
	}
	for _, last := range []string{`null`, `false`, `{}`, `"wrong"`} {
		body := []byte(`{"check_suite":{"pull_requests":[{"number":1}]},"check_suite":` + last + `}`)
		if _, err := Decode(body, "github", "check_suite"); err != nil {
			t.Fatal(err)
		}
		if raw := PullRequestArray(body, "check_suite"); raw != nil {
			t.Fatalf("last object %s retained old array: %s", last, raw)
		}
	}
}
