package humadoc

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

const oldDocument = `{
  "openapi": "3.1.0",
  "info": {
    "title": "Dispatch",
    "version": "2"
  },
  "paths": {
    "/api/v2/asks": {
      "get": {
        "description": "Read asks \u003cof\u003e a person & their team.",
        "operationId": "getApiV2Asks"
      }
    },
    "/api/v2/notes/{id}": {
      "delete": {
        "operationId": "deleteApiV2NotesById"
      }
    }
  },
  "components": {
    "schemas": {
      "Ask": {
        "description": "An ask \u003ca\u003e",
        "type": "object"
      },
      "Note": {
        "properties": {
          "id": {
            "type": "string"
          },
          "tags": {
            "items": {
              "type": "string"
            },
            "type": [
              "null",
              "array"
            ]
          }
        },
        "type": "object"
      }
    },
    "x-refusal-codes": {
      "NOT_FOUND": 404
    }
  }
}
`

func notePart() Part {
	return Part{
		Paths: map[string]map[string]json.RawMessage{
			"/api/v2/notes/{id}": {"get": json.RawMessage(`{"operationId":"getApiV2NotesById"}`)},
			"/api/v2/labels":     {"get": json.RawMessage(`{"operationId":"getApiV2Labels"}`)},
		},
		Schemas: map[string]json.RawMessage{
			"Note":  json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"},"tags":{"type":["array","null"],"items":{"type":"string"}}}}`),
			"Label": json.RawMessage(`{"type":"string"}`),
		},
	}
}

func TestTheJoinKeepsTheOldDocumentsBytesWhereHumaStatesNothing(t *testing.T) {
	t.Parallel()
	joined, err := Join([]byte(oldDocument), Part{Schemas: notePart().Schemas}, nil)
	if err != nil || string(joined) != oldDocument {
		t.Errorf("the join of a part with no operation is %v and changed the document:\n%s", err, joined)
	}
}

func TestTheJoinedDocumentHoldsBothParts(t *testing.T) {
	t.Parallel()
	joined, err := Join([]byte(oldDocument), notePart(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, kept := range []string{
		`    "/api/v2/asks": {
      "get": {
        "description": "Read asks \u003cof\u003e a person & their team.",
        "operationId": "getApiV2Asks"
      }
    },
`, `      "Ask": {
        "description": "An ask \u003ca\u003e",
        "type": "object"
      },
`, `    "x-refusal-codes": {
      "NOT_FOUND": 404
    }
`} {
		if !strings.Contains(string(joined), kept) {
			t.Errorf("the joined document lost these bytes of the old one:\n%s", kept)
		}
	}
	var read struct {
		Paths map[string]map[string]struct {
			ID string `json:"operationId"`
		} `json:"paths"`
		Components struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(joined, &read); err != nil {
		t.Fatal(err)
	}
	var stated []string
	for path, methods := range read.Paths {
		for method, operation := range methods {
			stated = append(stated, method+" "+path+" "+operation.ID)
		}
	}
	slices.Sort(stated)
	if want := []string{
		"delete /api/v2/notes/{id} deleteApiV2NotesById", "get /api/v2/asks getApiV2Asks",
		"get /api/v2/labels getApiV2Labels", "get /api/v2/notes/{id} getApiV2NotesById",
	}; !slices.Equal(stated, want) {
		t.Errorf("the joined document states %q, want each operation of both parts once, %q", stated, want)
	}
	if strings.Count(string(joined), `"Note": {`) != 1 || strings.Index(string(read.Components.Schemas["Note"]), `"array"`) < strings.Index(string(read.Components.Schemas["Note"]), `"null"`) {
		t.Errorf("the schema both parts hold is %s, want it once, as the rows wrote it", read.Components.Schemas["Note"])
	}
	if read.Components.Schemas["Label"] == nil || !strings.HasSuffix(string(joined), "}\n") {
		t.Errorf("the joined document holds no Label or does not end as the old one does:\n%s", joined)
	}
}

func TestTheJoinRefusesWhatThePartsDisagreeOn(t *testing.T) {
	t.Parallel()
	both := notePart()
	both.Paths["/api/v2/asks"] = map[string]json.RawMessage{"get": json.RawMessage(`{"operationId":"getApiV2Asks"}`)}
	sameID := notePart()
	sameID.Paths["/api/v2/labels"]["get"] = json.RawMessage(`{"operationId":"getApiV2Asks"}`)
	changed := func(note string) Part {
		part := notePart()
		part.Schemas["Note"] = json.RawMessage(note)
		return part
	}
	notNull := changed(`{"type":"object","properties":{"id":{"type":"string"},"tags":{"type":"array","items":{"type":"string"}}}}`)
	andMore := changed(`{"type":"object","properties":{"id":{"type":"integer"},"tags":{"type":"array","items":{"type":"string"}}}}`)
	place := []string{"Note/properties/tags/type"}
	for _, test := range []struct {
		name   string
		part   Part
		places []string
		says   []string
	}{
		{"an operation both state", both, nil, []string{"get /api/v2/asks"}},
		{"an operation with the id of another one", sameID, nil, []string{"get /api/v2/labels has the operation id getApiV2Asks", "which get /api/v2/asks has"}},
		{"a schema with another shape", notNull, nil, []string{"Note/properties/tags/type"}},
		{"that schema where its place is listed", notNull, place, nil},
		{"another place of that schema", andMore, place, []string{"Note/properties/id/type"}},
	} {
		_, err := Join([]byte(oldDocument), test.part, test.places)
		if (err != nil) != (test.says != nil) {
			t.Errorf("%s: the join answered %v, want a refusal: %t", test.name, err, test.says != nil)
			continue
		}
		for _, words := range test.says {
			if !strings.Contains(err.Error(), words) {
				t.Errorf("%s: the refusal %q does not name %s", test.name, err, words)
			}
		}
	}
}

// TestTheJoinKeepsTheRecipientsThatOnePartStates joins parts of which one writes a note and the
// other reads it, so that the server's member stands in the schema of one alone.
func TestTheJoinKeepsTheRecipientsThatOnePartStates(t *testing.T) {
	t.Parallel()
	const member = `"write_recipients":{"$ref":"#/components/schemas/WriteRecipients"}`
	old := func(more string) string {
		return `{"paths":{"/api/v2/notes":{"get":{}}},"components":{"schemas":{"Note":{"type":"object","properties":{"id":{"type":"string"}` + more + `}}}}}`
	}
	huma := func(id, more string) Part {
		return Part{
			Paths:   map[string]map[string]json.RawMessage{"/api/v2/notes/{id}": {"get": json.RawMessage(`{}`)}},
			Schemas: map[string]json.RawMessage{"Note": json.RawMessage(`{"type":"object","properties":{"id":{"type":"` + id + `"}` + more + `}}`)},
		}
	}
	for _, test := range []struct {
		why, document string
		part          Part
		refusal       string
	}{
		{"the write has moved", old(""), huma("string", ","+member), ""},
		{"the read has moved", old("," + member), huma("string", ""), ""},
		{"both state it", old("," + member), huma("string", ","+member), ""},
		{"the write has moved with another shape", old(""), huma("integer", ","+member), "Note/properties/id/type"},
		{"the read has moved with another shape", old("," + member), huma("integer", ""), "Note/properties/id/type"},
		{"each states another one", old(`,"write_recipients":{"type":"object"}`), huma("string", ","+member), "Note/properties/write_recipients/"},
	} {
		joined, err := Join([]byte(test.document), test.part, nil)
		if test.refusal != "" {
			if err == nil || !strings.Contains(err.Error(), test.refusal) {
				t.Errorf("where %s, the join answers %v, want a refusal that names %s", test.why, err, test.refusal)
			}
			continue
		}
		var read struct {
			Components struct {
				Schemas map[string]json.RawMessage `json:"schemas"`
			} `json:"components"`
		}
		if err != nil {
			t.Errorf("where %s: %v", test.why, err)
		} else if err := json.Unmarshal(joined, &read); err != nil || !strings.Contains(string(compact(read.Components.Schemas["Note"])), member) {
			t.Errorf("where %s, the document states a note as %s, %v, want it with %s", test.why, read.Components.Schemas["Note"], err, member)
		}
	}
}

// TestTheJoinListsTheCodesOfItsPart joins a part that names codes, as the document of /api/internal
// lists those of its own operations: the list holds the codes of both parts once, by name.
func TestTheJoinListsTheCodesOfItsPart(t *testing.T) {
	part := notePart()
	part.RefusalCodes = map[string]any{"NOT_FOUND": 404, "CONFLICT": 409, "RELAYED": "*"}
	joined, err := Join([]byte(oldDocument), part, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := `    "x-refusal-codes": {
      "CONFLICT": 409,
      "NOT_FOUND": 404,
      "RELAYED": "*"
    }
`; !strings.Contains(string(joined), want) {
		t.Errorf("the joined document lists other codes than\n%s\n%s", want, joined)
	}
}

// TestAPathKeepsTheOrderOfItsMethods moves one operation of a path, whose others stay rows.
func TestAPathKeepsTheOrderOfItsMethods(t *testing.T) {
	t.Parallel()
	const document = `{"paths":{"/notes":{"get":{},"post":{},"patch":{}}},"components":{"schemas":{}}}`
	joined, err := Join([]byte(document), Part{Paths: map[string]map[string]json.RawMessage{
		"/notes": {"delete": json.RawMessage(`{}`), "put": json.RawMessage(`{}`)},
	}}, nil)
	const want = `{"paths":{"/notes":{"get":{},"put":{},"post":{},"delete":{},"patch":{}}},"components":{"schemas":{}}}`
	if err != nil || string(compact(joined)) != want {
		t.Errorf("the joined document is\n%s, %v\nwant\n%s", joined, err, want)
	}
}
