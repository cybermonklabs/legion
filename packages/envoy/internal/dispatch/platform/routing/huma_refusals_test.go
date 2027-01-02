package routing

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/logtest"
)

type shelfPlace struct {
	Row int `json:"row" required:"true" minimum:"1"`
}

type shelfChange struct {
	Title  string     `json:"title" required:"true"`
	Action string     `json:"action" enum:"add,take"`
	Count  int        `json:"count" minimum:"0" maximum:"50"`
	Place  shelfPlace `json:"place"`
}

type shelfLabel struct {
	Words string `json:"words" required:"true" maxLength:"20"`
}

type shelfSize struct{ Wide, High int }

func (size *shelfSize) UnmarshalText(written []byte) error {
	if _, err := fmt.Sscanf(string(written), "%dx%d", &size.Wide, &size.High); err != nil {
		return fmt.Errorf("read %q into a %T: %w", written, *size, err)
	}
	return nil
}

func (shelfSize) Schema(huma.Registry) *huma.Schema { return &huma.Schema{Type: huma.TypeString} }

type shelfChanges struct {
	Operations []shelfChange         `json:"operations" required:"true" maxItems:"3"`
	Labels     map[string]shelfLabel `json:"labels" maxProperties:"9"`
	Note       string                `json:"note" maxLength:"20"`
	Open       bool                  `json:"open"`
	Since      time.Time             `json:"since"`
	Picture    []byte                `json:"picture"`
	Size       shelfSize             `json:"size"`
}

type changeShelfInput struct {
	Room    string           `query:"room" required:"true"`
	Limit   int              `query:"limit" minimum:"1" maximum:"200" default:"50"`
	Order   string           `query:"order" enum:"name,age" default:"name"`
	Colours []string         `query:"colours" enum:"red,blue,green" maxItems:"2"`
	Hint    Optional[string] `query:"hint" maxLength:"10"`
	Size    shelfSize        `query:"size"`
	Tries   int              `header:"Scratch-Tries" minimum:"0" maximum:"5"`
	Body    shelfChanges
}

const (
	shelfAt   = "/api/v2/shelf?room=east"
	fitsShelf = `{"operations":[{"title":"a"}]}`
)

func serveShelf(t *testing.T) (handler http.Handler, reached *int) {
	t.Helper()
	reached = new(int)
	return serveRead(t, false, Bind(Operation[changeShelfInput, struct{}]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/shelf"}, Policy: Policy{Versions: OnlyV2},
	}, func(context.Context, *changeShelfInput) (*struct{}, error) {
		*reached++
		return &struct{}{}, nil
	}, Hooks{})), reached
}

type shelfRefusal struct{ Code, Error, Input string }

var namesOfGo = []string{"Go struct", "Go value", "cannot unmarshal", "json:", "uint8", "shelfSize", "routing.", "huma.", "sjawhar"}

func refuseShelf(t *testing.T, handler http.Handler, target, body string, header http.Header) shelfRefusal {
	t.Helper()
	answer := sendRead(handler, target, body, header)
	for _, name := range namesOfGo {
		if strings.Contains(answer.Body.String(), name) {
			t.Errorf("answered %s, which holds %q", answer.Body, name)
		}
	}
	var refusal shelfRefusal
	if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil || answer.Code != http.StatusBadRequest {
		t.Errorf("answered %d %q, want a refusal with the status 400: %v", answer.Code, answer.Body, err)
	}
	return refusal
}

// TestARequestThatHumaRefusesIsAnsweredInTheServersCodes sends one wrong request for each rule that a type
// states. Input names the value as the caller wrote it, and is empty where the refusal is about no one
// value, or its code is not INVALID_INPUT.
func TestARequestThatHumaRefusesIsAnsweredInTheServersCodes(t *testing.T) {
	handler, reached := serveShelf(t)
	const invalid, capped = "INVALID_INPUT", "CAP_EXCEEDED"
	for _, test := range []struct{ name, target, body, code, input, words string }{
		{"a query key that is missing", "/api/v2/shelf?limit=3", fitsShelf, invalid, "room", "room is missing"},
		{"a query value that is no number", shelfAt + "&limit=x", fitsShelf, invalid, "limit", "limit: expected integer"},
		{"a query value under its bound", shelfAt + "&limit=-1", fitsShelf, invalid, "limit", "limit: expected number >= 1"},
		{"a query value past its bound", shelfAt + "&limit=201", fitsShelf, invalid, "limit", "limit: expected number <= 200"},
		{"a query value that is not in its list", shelfAt + "&order=size", fitsShelf, invalid, "order", "order: expected value to be one of "},
		{"an item of a query value that is not in its list", shelfAt + "&colours=red,pink", fitsShelf, invalid, "colours", "colours: expected value to be one of "},
		{"a query value that its own reader refuses", shelfAt + "&size=wide", fitsShelf, invalid, "size", "size does not fit its type"},
		{"a query list that is too long", shelfAt + "&colours=red,blue,green", fitsShelf, capped, "", "colours is 1 over the 2-item limit (3/2)"},
		{"a query text that is too long", shelfAt + "&hint=abcdefghijk", fitsShelf, capped, "", "hint is 1 characters over the 10-character limit (11/10)"},

		{"a member of another type", shelfAt, `{"operations":[{"title":7}]}`, invalid, "operations[0].title", "operations[0].title: expected string"},
		{"a member of another type two levels deep", shelfAt, `{"operations":[{"title":"a"},{"title":"b","place":{"row":"x"}}]}`, invalid, "operations[1].place.row", "operations[1].place.row: expected integer"},
		{"a member past its bound", shelfAt, `{"operations":[{"title":"a"},{"title":"b","count":51}]}`, invalid, "operations[1].count", "operations[1].count: expected number <= 50"},
		{"a member that is not in its list", shelfAt, `{"operations":[{"title":"a","action":"burn"}]}`, invalid, "operations[0].action", "operations[0].action: expected value to be one of "},
		{"a member that is no true or false", shelfAt, `{"operations":[],"open":"yes"}`, invalid, "open", "open takes true or false"},
		{"a member that is no time", shelfAt, `{"operations":[],"since":"noon"}`, invalid, "since", "since must be an RFC3339 time, such as 2026-11-17T09:00:00Z"},
		{"a fraction of zero for a whole number", shelfAt, `{"operations":[{"title":"a"},{"title":"b","place":{"row":1.0}}]}`, invalid, "operations[1].place.row", "operations[1].place.row: expected integer in its range, with no fraction and no exponent"},
		{"base64 text without its padding", shelfAt, `{"operations":[],"picture":"YQ"}`, invalid, "picture", "picture takes base64 text"},
		{"a number for base64 text", shelfAt, `{"operations":[],"picture":5}`, invalid, "picture", "picture takes base64 text"},
		{"a member that its own reader refuses", shelfAt, `{"operations":[],"size":"wide"}`, invalid, "size", "size does not fit its type"},
		{"a member with a NUL", shelfAt, `{"operations":[{"title":"a\u0000"}]}`, invalid, "operations[0].title", "operations[0].title holds a NUL character"},
		{"a missing member at the top", shelfAt, `{"note":"a"}`, invalid, "operations", "operations is missing"},
		{"a missing member inside an object", shelfAt, `{"operations":[{"title":"a","place":{}}]}`, invalid, "operations[0].place.row", "operations[0].place.row is missing"},
		{"a missing member inside a list", shelfAt, `{"operations":[{"title":"a"},{"title":"b"},{"count":1}]}`, invalid, "operations[2].title", "operations[2].title is missing"},
		{"a missing member inside a map", shelfAt, `{"operations":[],"labels":{"front":{}}}`, invalid, "labels.front.words", "labels.front.words is missing"},
		{"a body of another type", shelfAt, `[]`, invalid, "", "the request body: expected object"},
		{"a text for the body", shelfAt, `"operations"`, invalid, "", "the request body: expected object"},
		{"a body that is no JSON", shelfAt, `{`, invalid, "", "invalid JSON body: "},
		{"no body", shelfAt, "", invalid, "", "request body is required"},
		{"a text that is too long", shelfAt, `{"operations":[],"note":"` + strings.Repeat("é", 21) + `"}`, capped, "", "note is 1 characters over the 20-character limit (21/20)"},
		{"a list that is too long", shelfAt, `{"operations":[{"title":"a"},{"title":"b"},{"title":"c"},{"title":"d"}]}`, capped, "", "operations is 1 over the 3-item limit (4/3)"},
		{"a map that is too long", shelfAt, `{"operations":[],"labels":` + labelsWith(10, `"a"`) + `}`, capped, "", "labels is 1 over the 9-item limit (10/9)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if refusal := refuseShelf(t, handler, test.target, test.body, nil); refusal.Code != test.code || refusal.Input != test.input || !strings.HasPrefix(refusal.Error, test.words) {
				t.Errorf("answered %+v, want %s of the input %q in the words %q", refusal, test.code, test.input, test.words)
			}
		})
	}
	if refusal := refuseShelf(t, handler, shelfAt, fitsShelf, http.Header{"Scratch-Tries": {"6"}}); refusal.Code != invalid || refusal.Input != "Scratch-Tries" {
		t.Errorf("a header past its bound: answered %+v, want %s of the input Scratch-Tries", refusal, invalid)
	}
	if *reached != 0 {
		t.Errorf("the handler ran for %d refused requests, want none", *reached)
	}
	atLimits := `{"operations":[{"title":"a"},{"title":"b"},{"title":"c"}],"note":"` + strings.Repeat("é", 20) + `","labels":` + labelsWith(9, `"a"`) + `,"picture":"YQ==","size":"2x3"}`
	if answer := sendRead(handler, shelfAt+"&limit=200&colours=red,blue&hint=abcdefghij&size=2x3", atLimits, nil); answer.Code != http.StatusNoContent || *reached != 1 {
		t.Errorf("a request at its limits: answered %d %s, want 204 from the handler", answer.Code, answer.Body)
	}
}

func labelsWith(count int, words string) string {
	labels := make([]string, count)
	for index := range labels {
		labels[index] = fmt.Sprintf(`"label%d":{"words":%s}`, index, words)
	}
	return "{" + strings.Join(labels, ",") + "}"
}

// TestOneFaultIsAnsweredAndTheSameOneEachTime sends several faults in one request. The faults of the labels
// are in a map, which Huma walks in another order each time.
func TestOneFaultIsAnsweredAndTheSameOneEachTime(t *testing.T) {
	handler, _ := serveShelf(t)
	many := `{"labels":` + labelsWith(9, "5") + `,"note":5,"operations":[{"count":51},{"title":7}]}`
	for _, test := range []struct{ name, target, body, input string }{
		{"two members of one object", shelfAt, `{"operations":[{"count":51,"title":7}]}`, "operations[0].count"},
		{"a missing member after a wrong one", shelfAt, `{"note":5}`, "note"},
		{"a missing member before a wrong one", shelfAt, `{"operations":[{"action":"add"},{"title":7}]}`, "operations[0].title"},
		{"the keys of a map", shelfAt, many, "labels.label0.words"},
		{"a parameter and a member", shelfAt + "&limit=x", many, "limit"},
		{"two parameters", shelfAt + "&order=size&limit=x", fitsShelf, "limit"},
	} {
		t.Run(test.name, func(t *testing.T) {
			for range 50 {
				if refusal := refuseShelf(t, handler, test.target, test.body, nil); refusal.Code != apicode.InvalidInput.Name() || refusal.Input != test.input {
					t.Fatalf("answered %+v, want %s of the input %s", refusal, apicode.InvalidInput.Name(), test.input)
				}
			}
		})
	}
}

func TestTheItemsOfAListAreOrderedByTheirIndex(t *testing.T) {
	paths := []string{"rows[10].name", "rows[9].name", "rows[9]", "alpha.beta"}
	slices.SortFunc(paths, func(left, right string) int {
		return humaFault{path: stepsOf(left)}.compare(humaFault{path: stepsOf(right)})
	})
	if want := []string{"alpha.beta", "rows[9]", "rows[9].name", "rows[10].name"}; !slices.Equal(paths, want) {
		t.Errorf("the faults are ordered %v, want %v", paths, want)
	}
}

// TestAValueThatOnlyADecoderHasWordsForIsInNoLogLine sends a value whose reader gives an error that quotes it.
func TestAValueThatOnlyADecoderHasWordsForIsInNoLogLine(t *testing.T) {
	var logs logtest.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(before)
	handler, _ := serveShelf(t)
	for _, test := range []struct{ name, target, body, errorType string }{
		{"in the query", shelfAt + "&size=wide", fitsShelf, "*huma.ErrorDetail"},
		{"in the body", shelfAt, `{"operations":[],"size":"wide"}`, "*errors.errorString"},
	} {
		already := len(logs.String())
		refuseShelf(t, handler, test.target, test.body, nil)
		written := logs.String()[already:]
		var line struct {
			Operation string `json:"operation"`
			Input     string `json:"input"`
			ErrorType string `json:"error_type"`
		}
		if err := json.Unmarshal([]byte(written), &line); err != nil {
			t.Errorf("%s: the log holds %q, want one line: %v", test.name, written, err)
		}
		if strings.Contains(written, "wide") {
			t.Errorf("%s: the log holds the value: %s", test.name, written)
		}
		if want := OperationID(http.MethodPost, "/api/v2/shelf"); line.Operation != want || line.Input != "size" || line.ErrorType != test.errorType {
			t.Errorf("%s: the log holds %s, want the operation %s, the input size and the type %s", test.name, written, want, test.errorType)
		}
	}
}
