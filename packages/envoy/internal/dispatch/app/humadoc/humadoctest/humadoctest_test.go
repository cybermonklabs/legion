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

type hiddenPointedHead struct {
	*head
	ID string `json:"id"`
}

type shownHead struct {
	Head
	ID string `json:"id"`
}

type pointedHead struct {
	*Head
	ID string `json:"id"`
}

type shelf struct {
	Lines  []hiddenHead          `json:"lines"`
	ByName map[string]*ghostNote `json:"by_name,omitempty"`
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

// owned holds each form of a member that an empty value writes as null, a list that its author says
// is never null, and pointers that an empty value leaves out. The pass after the build lets each be
// null that has to be.
type owned struct {
	Owner   *Head          `json:"owner"`
	Rank    *int           `json:"rank"`
	State   *string        `json:"state" enum:"open,closed"`
	Counts  map[string]int `json:"counts"`
	Tags    []string       `json:"tags"`
	Any     any            `json:"any"`
	Always  []string       `json:"always" nullable:"false"`
	Omitted *Head          `json:"omitted,omitempty"`
	Zeroed  *Head          `json:"zeroed,omitzero"`
	Inline  struct {
		Owner *Head `json:"owner"`
	} `json:"inline"`
}

// statedByHand states its own schema, which the pass leaves as it is, and forgets each null.
type statedByHand struct {
	Owner  *Head          `json:"owner"`
	Counts map[string]int `json:"counts"`
	Always *Head          `json:"always" nullable:"false"`
	Inline struct {
		Owner *Head `json:"owner"`
	} `json:"inline"`
}

func (statedByHand) Schema(r huma.Registry) *huma.Schema {
	head := r.Schema(reflect.TypeFor[Head](), true, "")
	return &huma.Schema{Type: huma.TypeObject, Properties: map[string]*huma.Schema{
		"owner": head, "counts": {Type: huma.TypeObject, AdditionalProperties: &huma.Schema{Type: huma.TypeInteger}}, "always": head,
		"inline": {Type: huma.TypeObject, Properties: map[string]*huma.Schema{"owner": head}},
	}}
}

// namesake is a struct that wants the schema name of Head.
type namesake struct {
	Owner *Head `json:"owner"`
}

func (namesake) SchemaName() (string, reflect.Type) { return "Head", reflect.TypeFor[namesake]() }

type lost struct {
	Held namesake `json:"held"`
}

// aboveALostNamesake has the namesake below a member that the document lacks, so the document holds
// one Head alone.
type aboveALostNamesake struct {
	lost
	Head Head `json:"head"`
}

// besideUnnamed points to a struct with no name, which the document states in place.
type besideUnnamed struct {
	Suggestion *struct {
		Owner *Head `json:"owner"`
	} `json:"suggestion"`
}

// unnamedByHand states such a struct itself, and forgets the null in it.
type unnamedByHand struct{ besideUnnamed }

func (unnamedByHand) Schema(r huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeObject, Properties: map[string]*huma.Schema{"suggestion": {
		Type: huma.TypeObject, Nullable: true, Properties: map[string]*huma.Schema{"owner": r.Schema(reflect.TypeFor[Head](), true, "")},
	}}}
}

type linesByHand struct {
	Lines []*statedByHand `json:"lines"`
}

// besideARefusalOfAll holds statedByHand in an answer that has no JSON at all.
type besideARefusalOfAll struct {
	Held   refusesAll   `json:"held"`
	Stated statedByHand `json:"stated"`
}

type aside struct {
	Aside string `json:"aside,omitempty"`
}

type hiddenAside struct {
	aside
	ID string `json:"id"`
}

// pickyNote refuses the filled value's kind, and its empty value leaves members out.
type pickyNote struct {
	Kind string      `json:"kind"`
	Held hiddenAside `json:"held"`
	Note string      `json:"note,omitempty"`
}

func (note pickyNote) MarshalJSON() ([]byte, error) {
	if note.Kind != "" {
		return nil, errors.New("the kind " + note.Kind + " is none")
	}
	type plain pickyNote
	return json.Marshal(plain(note))
}

type besideAPickyNote struct {
	Picky pickyNote   `json:"picky"`
	Plain hiddenAside `json:"plain"`
}

// besideItsNamesake holds a member that is never null, and an unexported field of the same name.
type besideItsNamesake struct {
	Guest *Head `json:"guest" nullable:"false"`
	guest string
}

// text writes a string where Huma states the object that its fields make.
type text struct {
	Words string `json:"words"`
}

func (value text) MarshalJSON() ([]byte, error) { return json.Marshal(value.Words) }

type besideAText struct {
	Text text `json:"text"`
}

// textOrObject writes one arm of the union that it states.
type textOrObject struct{ text }

func (textOrObject) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{OneOf: []*huma.Schema{
		{Type: huma.TypeString}, {Type: huma.TypeObject, Properties: map[string]*huma.Schema{"words": {Type: huma.TypeString}}},
	}}
}

// asItIs writes one of its strings as the JSON that it holds.
type asItIs struct {
	Minutes string `json:"minutes"`
	Kind    string `json:"kind"`
}

func (value asItIs) MarshalJSON() ([]byte, error) {
	if value.Minutes == "" {
		value.Minutes = "0"
	}
	return json.Marshal(map[string]any{"minutes": json.RawMessage(value.Minutes), "kind": value.Kind, "extra": true})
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

func TestAMemberThatTheDocumentStatesOtherwiseIsNamed(t *testing.T) {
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
		{"an embedded pointer to an unexported struct", read(hiddenPointedHead{}), []string{
			"GET /notes: humadoctest.hiddenPointedHead writes owner, and the schema HiddenPointedHead does not state it",
			"GET /notes: humadoctest.hiddenPointedHead writes title, and the schema HiddenPointedHead does not state it",
		}, nil},
		{"an embedded exported struct", read(shownHead{}), nil, nil},
		{"an embedded pointer to an exported struct", read(pointedHead{}), nil, nil},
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
			"GET /notes: humadoctest.besideARefusal at kind: humadoctest.refusesAKind writes its own JSON, and refuses a filled value: the kind 1 is none",
		}},
		{"a member that refuses every value", read(aroundARefusal{}), nil, []string{
			"GET /notes: humadoctest.aroundARefusal at held: humadoctest.refusesAll writes its own JSON, and refuses a filled value: it has no JSON",
			"GET /notes: humadoctest.aroundARefusal: no member of it is compared, since a type in it refuses its empty value too: it has no JSON",
		}},
		{"members that an empty value writes as null", read(owned{}), nil, nil},
		{"a schema that forgets a null", read(statedByHand{}), []string{
			"GET /notes: humadoctest.statedByHand at inline writes null for owner where it is empty, and its schema allows none",
			"GET /notes: humadoctest.statedByHand writes null for counts where it is empty, and its schema allows none",
			"GET /notes: humadoctest.statedByHand writes null for owner where it is empty, and its schema allows none",
		}, nil},
		{"one below a list of pointers", read(linesByHand{}), []string{
			"GET /notes: humadoctest.linesByHand at lines[] writes null for counts where it is empty, and its schema allows none",
			"GET /notes: humadoctest.linesByHand at lines[] writes null for owner where it is empty, and its schema allows none",
			"GET /notes: humadoctest.linesByHand at lines[].inline writes null for owner where it is empty, and its schema allows none",
		}, nil},
		{"a type below a member that the document lacks", read(aboveALostNamesake{}), []string{
			"GET /notes: humadoctest.aboveALostNamesake writes held, and the schema AboveALostNamesake does not state it",
		}, nil},
		{"a pointer to a struct with no name", read(besideUnnamed{}), nil, nil},
		{"an answer that is one", read([]struct {
			Owner *Head `json:"owner"`
		}{}), nil, nil},
		{"a null that is forgotten in one", read(unnamedByHand{}), []string{
			"GET /notes: humadoctest.unnamedByHand at suggestion writes null for owner where it is empty, and its schema allows none",
		}, nil},
		{"a struct that an earlier answer could not be compared for", append(read(besideARefusalOfAll{}), operationOf(http.MethodPost,
			routing.RequestBody{Kind: routing.BodyJSON, Type: statedByHand{}}, routing.AnswerSet{Status: http.StatusOK, Response: shownHead{}})...), []string{
			"POST /notes: humadoctest.statedByHand at inline writes null for owner where it is empty, and its schema allows none",
			"POST /notes: humadoctest.statedByHand writes null for counts where it is empty, and its schema allows none",
			"POST /notes: humadoctest.statedByHand writes null for owner where it is empty, and its schema allows none",
		}, []string{
			"GET /notes: humadoctest.besideARefusalOfAll at held: humadoctest.refusesAll writes its own JSON, and refuses a filled value: it has no JSON",
			"GET /notes: humadoctest.besideARefusalOfAll: no member of it is compared, since a type in it refuses its empty value too: it has no JSON",
		}},
		{"a struct below a type that refuses the filled value, and beside it", read(besideAPickyNote{}), []string{
			"GET /notes: humadoctest.besideAPickyNote at plain writes aside, and the schema HiddenAside does not state it",
		}, []string{
			"GET /notes: humadoctest.besideAPickyNote at picky: humadoctest.pickyNote writes its own JSON, and refuses a filled value: the kind 1 is none",
		}},
		{"a member beside an unexported field of its name", read(besideItsNamesake{guest: ""}), nil, nil},
		{"a type that writes a string for its object", read(besideAText{}), []string{
			"GET /notes: humadoctest.besideAText at text writes no object, and the schema Text states one",
		}, nil},
		{"a type that writes the string of its union", read(textOrObject{}), nil, []string{
			"GET /notes: humadoctest.textOrObject: a filled value writes no object, so the members that its schema states are not compared",
		}},
		{"a type that writes a string as the JSON it holds", read(asItIs{}), []string{
			"GET /notes: humadoctest.asItIs writes extra, and the schema AsItIs does not state it",
		}, nil},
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

func TestASchemaAllowsNullWhereEachPartOfItDoes(t *testing.T) {
	schemas := map[string]json.RawMessage{
		"Closed": json.RawMessage(`{"type":"object"}`), "Open": json.RawMessage(`{"type":["object","null"]}`),
	}
	for schema, allowed := range map[string]bool{
		`{}`:                         true,
		`{"type":"string"}`:          false,
		`{"type":["string","null"]}`: true,
		`{"type":["string","null"],"enum":["a"]}`:      false,
		`{"type":["string","null"],"enum":["a",null]}`: true,
		`{"enum":["a"]}`:                         false,
		`{"const":"a"}`:                          false,
		`{"$ref":"#/components/schemas/Closed"}`: false,
		`{"$ref":"#/components/schemas/Open"}`:   true,
		`{"anyOf":[{"$ref":"#/components/schemas/Closed"},{"type":"null"}]}`:          true,
		`{"oneOf":[{"type":"string"},{"$ref":"#/components/schemas/Closed"}]}`:        false,
		`{"allOf":[{"$ref":"#/components/schemas/Open"},{"type":["object","null"]}]}`: true,
		`{"allOf":[{"$ref":"#/components/schemas/Open"},{"type":"object"}]}`:          false,
	} {
		var read map[string]any
		if err := json.Unmarshal([]byte(schema), &read); err != nil {
			t.Fatal(err)
		}
		if got := AllowsNull(read, schemas); got != allowed {
			t.Errorf("%s allows null: %t, want %t", schema, got, allowed)
		}
	}
}
