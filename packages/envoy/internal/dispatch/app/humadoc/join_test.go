package humadoc

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// oldDocument is a document as the old emitter writes it: two spaces to the level, a newline at its
// end, and an escape that a second encoding would drop.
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
	joined, err := Join([]byte(oldDocument), Part{Schemas: notePart().Schemas}, nil)
	if err != nil || string(joined) != oldDocument {
		t.Errorf("the join of a part with no operation is %v and changed the document:\n%s", err, joined)
	}
}

func TestTheJoinedDocumentHoldsBothParts(t *testing.T) {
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
	if strings.Count(string(joined), `"Note": {`) != 1 || strings.Index(string(read.Components.Schemas["Note"]), `"array"`) > strings.Index(string(read.Components.Schemas["Note"]), `"null"`) {
		t.Errorf("the schema both parts hold is %s, want it once, from Huma's part", read.Components.Schemas["Note"])
	}
	if read.Components.Schemas["Label"] == nil || !strings.HasSuffix(string(joined), "}\n") {
		t.Errorf("the joined document holds no Label or does not end as the old one does:\n%s", joined)
	}
}

func TestTheJoinRefusesWhatThePartsDisagreeOn(t *testing.T) {
	both := notePart()
	both.Paths["/api/v2/asks"] = map[string]json.RawMessage{"get": json.RawMessage(`{"operationId":"getApiV2Asks"}`)}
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

// TestAPathKeepsTheOrderOfItsMethods moves one operation of a path, whose others stay rows.
func TestAPathKeepsTheOrderOfItsMethods(t *testing.T) {
	const document = `{"paths":{"/notes":{"get":{},"post":{},"patch":{}}},"components":{"schemas":{}}}`
	joined, err := Join([]byte(document), Part{Paths: map[string]map[string]json.RawMessage{
		"/notes": {"delete": json.RawMessage(`{}`), "put": json.RawMessage(`{}`)},
	}}, nil)
	const want = `{"paths":{"/notes":{"get":{},"put":{},"post":{},"delete":{},"patch":{}}},"components":{"schemas":{}}}`
	if err != nil || string(compact(joined)) != want {
		t.Errorf("the joined document is\n%s, %v\nwant\n%s", joined, err, want)
	}
}
