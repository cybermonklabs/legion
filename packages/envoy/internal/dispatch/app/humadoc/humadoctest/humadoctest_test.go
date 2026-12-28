package humadoctest

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func init() {
	humaconfig.SetErrors(func(_ huma.Context, status int, message string, _ ...error) huma.StatusError {
		return routing.NewProblem(status, "", message, nil, nil)
	})
}

type head struct {
	Title string `json:"title"`
	Owner string `json:"owner,omitempty"`
}

type Head struct {
	Title string `json:"title"`
	Owner string `json:"owner,omitempty"`
}

type hiddenHead struct {
	head
	ID string `json:"id"`
}

type shownHead struct {
	Head
	ID string `json:"id"`
}

type shelf struct {
	Lines  []hiddenHead          `json:"lines"`
	ByName map[string]*ghostNote `json:"by_name"`
}

type ghostNote struct {
	Text string `json:"text"`
}

func (ghostNote) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["ghost"] = &huma.Schema{Type: huma.TypeString}
	return s
}

type tree struct {
	Name     string  `json:"name"`
	Parent   *tree   `json:"parent,omitempty"`
	Children []*tree `json:"children,omitempty"`
}

type everyForm struct {
	Count   int             `json:"count,omitempty"`
	Ratio   *float64        `json:"ratio,omitempty"`
	Done    bool            `json:"done,omitempty"`
	At      time.Time       `json:"at,omitzero"`
	Labels  map[string]int  `json:"labels,omitempty"`
	Pair    [2]string       `json:"pair"`
	Raw     json.RawMessage `json:"raw,omitempty"`
	Any     any             `json:"any"`
	Skipped string          `json:"-"`
	inner   string
}

type ownJSON struct{ kind string }

func (ownJSON) MarshalJSON() ([]byte, error) { return []byte(`{"kind":"x","extra":1}`), nil }

func (ownJSON) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeObject, Properties: map[string]*huma.Schema{"kind": {Type: huma.TypeString}}}
}

// refusesAKind writes only the kinds it knows, and the filled value's is none of them.
type refusesAKind string

func (value refusesAKind) MarshalJSON() ([]byte, error) {
	if value != "" {
		return nil, errors.New("the kind " + string(value) + " is none")
	}
	return []byte(`""`), nil
}

type besideARefusal struct {
	head
	Kind refusesAKind `json:"kind"`
}

type refusesAll struct{}

func (refusesAll) MarshalJSON() ([]byte, error) { return nil, errors.New("it has no JSON") }

type aroundARefusal struct {
	head
	Held refusesAll `json:"held"`
}

type recipients struct {
	Known bool `json:"known"`
}

func operationOf(method string, body routing.RequestBody, answers routing.AnswerSet) []routing.OperationFacts {
	set := routing.NewSet("notes", routing.Policy{NoSession: true})
	routing.Declare(set, routing.Operation[struct{}, struct{}]{
		Huma: huma.Operation{Method: method, Path: "/notes", Description: "Notes."}, Body: body, Answers: answers,
	})
	return set.Operations()
}

func TestAMemberThatOneSideLacksIsNamed(t *testing.T) {
	read := func(answer any) []routing.OperationFacts {
		return operationOf(http.MethodGet, routing.RequestBody{}, routing.AnswerSet{Status: http.StatusOK, Response: answer})
	}
	for _, test := range []struct {
		why                string
		operations         []routing.OperationFacts
		faults, uncompared []string
	}{
		{"an embedded unexported struct", read(hiddenHead{}), []string{
			"GET /notes: humadoctest.hiddenHead writes owner, and the schema HiddenHead does not state it",
			"GET /notes: humadoctest.hiddenHead writes title, and the schema HiddenHead does not state it",
		}, nil},
		{"an embedded exported struct", read(shownHead{}), nil, nil},
		{"members below a list and a map", read(shelf{}), []string{
			"GET /notes: humadoctest.shelf at by_name.* never writes ghost, which the schema GhostNote states",
			"GET /notes: humadoctest.shelf at lines[] writes owner, and the schema HiddenHead does not state it",
			"GET /notes: humadoctest.shelf at lines[] writes title, and the schema HiddenHead does not state it",
		}, nil},
		{"a list answer", read([]hiddenHead{}), []string{
			"GET /notes: []humadoctest.hiddenHead at [] writes owner, and the schema HiddenHead does not state it",
			"GET /notes: []humadoctest.hiddenHead at [] writes title, and the schema HiddenHead does not state it",
		}, nil},
		{"a type that holds itself", read(tree{}), nil, nil},
		{"each form of a member", read(everyForm{inner: ""}), nil, nil},
		{"a type that writes its own JSON", read(ownJSON{}), []string{
			"GET /notes: humadoctest.ownJSON writes extra, and its schema does not state it",
		}, nil},
		{"a member that refuses the filled value", read(besideARefusal{}), []string{
			"GET /notes: humadoctest.besideARefusal writes owner, and the schema BesideARefusal does not state it",
			"GET /notes: humadoctest.besideARefusal writes title, and the schema BesideARefusal does not state it",
		}, []string{
			"GET /notes: humadoctest.besideARefusal at kind: humadoctest.refusesAKind writes its own JSON, and refuses a filled value: the kind x is none",
		}},
		{"a member that refuses every value", read(aroundARefusal{}), nil, []string{
			"GET /notes: humadoctest.aroundARefusal at held: humadoctest.refusesAll writes its own JSON, and refuses a filled value: it has no JSON",
			"GET /notes: humadoctest.aroundARefusal: no member of it is compared, since a type in it refuses its empty value too: it has no JSON",
		}},
		{"a request body", operationOf(http.MethodPost, routing.RequestBody{Kind: routing.BodyJSON, Type: hiddenHead{}},
			routing.AnswerSet{Status: http.StatusOK, Response: shownHead{}}), []string{
			"POST /notes: humadoctest.hiddenHead writes owner, and the schema HiddenHead does not state it",
			"POST /notes: humadoctest.hiddenHead writes title, and the schema HiddenHead does not state it",
		}, nil},
		{"an arm of a union", operationOf(http.MethodPost, routing.RequestBody{Kind: routing.BodyKindUnion, Arms: map[string]any{"a": shownHead{}, "b": hiddenHead{}}},
			routing.AnswerSet{Status: http.StatusOK, Response: shownHead{}}), []string{
			"POST /notes: humadoctest.hiddenHead writes owner, and the schema HiddenHead does not state it",
			"POST /notes: humadoctest.hiddenHead writes title, and the schema HiddenHead does not state it",
		}, nil},
		{"a refusal's body", operationOf(http.MethodGet, routing.RequestBody{}, routing.AnswerSet{Status: http.StatusOK, Response: shownHead{},
			Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: hiddenHead{}}}}), []string{
			"GET /notes: humadoctest.hiddenHead writes owner, and the schema HiddenHead does not state it",
			"GET /notes: humadoctest.hiddenHead writes title, and the schema HiddenHead does not state it",
		}, nil},
	} {
		for _, version := range []int{1, 2} {
			inputs := humadoc.Inputs{Sets: routing.SchemaSets{WriteRecipients: reflect.TypeFor[recipients]()}}
			for _, facts := range test.operations {
				answers := []routing.ResponseEntry{{Status: facts.Answers.Status, Bodies: []routing.StatusBody{{Body: facts.Answers.Response}}, Recipients: true}}
				for _, refusal := range facts.Answers.Refusals {
					answers = append(answers, routing.ResponseEntry{Status: refusal.Status, Bodies: []routing.StatusBody{refusal}})
				}
				inputs.Operations = append(inputs.Operations, humadoc.Operation{Facts: facts, Responses: answers})
			}
			part, err := humadoc.Build(version, inputs)
			if err != nil {
				t.Fatalf("%s: %v", test.why, err)
			}
			faults, uncompared := MemberFaults(version, test.operations, part.Schemas, nil)
			if !slices.Equal(faults, test.faults) {
				t.Errorf("%s at /api/v%d has the faults\n%q\nwant\n%q", test.why, version, faults, test.faults)
			}
			if !slices.Equal(uncompared, test.uncompared) {
				t.Errorf("%s at /api/v%d leaves uncompared\n%q\nwant\n%q", test.why, version, uncompared, test.uncompared)
			}
		}
	}
}
