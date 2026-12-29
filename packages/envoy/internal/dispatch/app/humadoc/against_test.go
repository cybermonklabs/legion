package humadoc

import (
	"slices"
	"strings"
	"testing"
)

// baseDocument is a document of /api/v2: a read of a note, whose schema refers to another one, a
// write, and a schema that no operation reaches.
const baseDocument = `{"openapi":"3.1.0","info":{"title":"Dispatch","version":"2"},"paths":{` +
	`"/api/v2/notes/{id}":{"get":{"description":"Read a note.","operationId":"getApiV2NotesById","parameters":[` +
	`{"name":"id","in":"path","required":true,"schema":{"type":"string"}},` +
	`{"name":"view","in":"query","schema":{"type":"string"}},` +
	`{"name":"session","in":"query","schema":{"type":"string","description":"the session"}}],` +
	`"responses":{"default":{"description":"Refused."},"200":{"description":"OK","content":{"application/json":{"schema":{"$ref":"#/components/schemas/Note"}}}}},` +
	`"x-auth":["person"]}},` +
	`"/api/v2/notes":{"post":{"description":"Write a note.","operationId":"postApiV2Notes","responses":{"201":{"description":"Created"}}}}},` +
	`"components":{"schemas":{` +
	`"Author":{"type":"object","properties":{"name":{"type":["null","string"]}}},` +
	`"Note":{"type":"object","properties":{"author":{"$ref":"#/components/schemas/Author"},"size":{"type":"integer"}}},` +
	`"Unread":{"type":"object"}},` +
	`"x-refusal-codes":{"NOT_FOUND":404}}}`

// TestTheComparisonNamesEachPlantedChange plants one change at a time in the head document.
func TestTheComparisonNamesEachPlantedChange(t *testing.T) {
	t.Parallel()
	const read, write = "GET /api/v2/notes/{id}", "POST /api/v2/notes"
	for _, test := range []struct {
		why, old, changed string
		places            []string
		want              []string
	}{
		{"nothing", `"openapi"`, `"openapi"`, nil, nil},
		{"the document's own description", `"title":"Dispatch"`, `"title":"Dispatch","description":"Made by hand."`, nil, nil},
		{"an operation ID", `"getApiV2NotesById"`, `"readNote"`, nil, []string{read + ` at /operationId: "getApiV2NotesById" against "readNote"`}},
		{"a parameter's name", `"name":"view"`, `"name":"form"`, nil, []string{read + ` at /parameters/1/name: "view" against "form"`}},
		{"a parameter's place", `{"name":"view","in":"query"`, `{"name":"view","in":"header"`, nil, []string{read + ` at /parameters/1/in: "query" against "header"`}},
		{"the parameters' order", `{"name":"view","in":"query","schema":{"type":"string"}},{"name":"session","in":"query","schema":{"type":"string","description":"the session"}}`,
			`{"name":"session","in":"query","schema":{"type":"string","description":"the session"}},{"name":"view","in":"query","schema":{"type":"string"}}`, nil, []string{
				read + ` at /parameters/1/name: "view" against "session"`, read + ` at /parameters/1/schema/description: absent against "the session"`,
				read + ` at /parameters/2/name: "session" against "view"`, read + ` at /parameters/2/schema/description: "the session" against absent`,
			}},
		{"what a parameter requires", `"required":true,`, ``, nil, []string{read + ` at /parameters/0/required: true against absent`}},
		{"the session parameter", `,{"name":"session","in":"query","schema":{"type":"string","description":"the session"}}`, ``, nil, []string{
			read + ` at /parameters/2: {"in":"query","name":"session","schema":{"description":"the session","type":"string"}} against absent`}},
		{"an extension", `"x-auth":["person"]`, `"x-auth":["session"]`, nil, []string{read + ` at /x-auth/0: "person" against "session"`}},
		{"an answer", `"201":{"description":"Created"}`, `"201":{"description":"Created"},"204":{"description":"Kept"}`, nil, []string{
			write + ` at /responses/204: absent against {"description":"Kept"}`}},
		{"an operation that is gone", `,"/api/v2/notes":{"post":{"description":"Write a note.","operationId":"postApiV2Notes","responses":{"201":{"description":"Created"}}}}`, ``, nil,
			[]string{write + `: only the base document states it`}},
		{"an operation more", `"/api/v2/notes":{`, `"/api/v2/notes":{"get":{"operationId":"getApiV2Notes"},`, nil, []string{`GET /api/v2/notes: only the head document states it`}},
		{"a schema's name", `Author"`, `Writer"`, nil, []string{
			`the schema Author: only the base document states it`,
			`the schema Note at Note/properties/author/$ref: "#/components/schemas/Author" against "#/components/schemas/Writer"`,
			`the schema Writer: only the head document states it`,
		}},
		{"a schema's shape", `"size":{"type":"integer"}`, `"size":{"type":"integer","format":"int64"}`, nil, []string{
			`the schema Note at Note/properties/size/format: absent against "int64"`}},
		{"a schema's shape at a listed place", `"size":{"type":"integer"}`, `"size":{"type":"integer","format":"int64"}`, []string{"Note/properties/size/format"}, nil},
		{"a listed place and another keyword of it", `"size":{"type":"integer"}`, `"size":{"type":"string","format":"int64"}`, []string{"Note/properties/size/format"}, []string{
			`the schema Note at Note/properties/size/type: "integer" against "string"`}},
		{"a schema's bytes, which no client reads", `["null","string"]`, `["string","null"]`, nil, nil},
		{"a schema that no operation reaches", `,"Unread":{"type":"object"}`, ``, nil, nil},
		{"another one", `"Unread":{`, `"Unseen":{"type":"string"},"Unread":{`, nil, nil},
		{"the shape of one that both hold", `"Unread":{"type":"object"}`, `"Unread":{"type":"string"}`, nil, []string{`the schema Unread at Unread/type: "object" against "string"`}},
		{"a refusal code", `"NOT_FOUND":404`, `"NOT_FOUND":410`, nil, []string{`the component x-refusal-codes/NOT_FOUND: 404 against 410`}},
	} {
		head := planted(t, baseDocument, test.old, test.changed)
		got, err := Against([]byte(baseDocument), []byte(head), test.places)
		if err != nil || !slices.Equal(got, test.want) {
			t.Errorf("a change of %s is named as\n%q, %v\nwant\n%q", test.why, got, err, test.want)
		}
	}
}

// TestAnEntryOfV1KeepsItsBytes holds an operation of /api/v1 to its bytes, and each of its schemas
// at every place.
func TestAnEntryOfV1KeepsItsBytes(t *testing.T) {
	t.Parallel()
	const post = `"post":{"description":"Write a note.","operationId":"postApiV1Notes","responses":{"201":{"description":"Created"}}}`
	const remove = `"delete":{"operationId":"deleteApiV1Notes"}`
	base := strings.NewReplacer("/api/v2/", "/api/v1/", "ApiV2", "ApiV1", `"version":"2"`, `"version":"1"`).Replace(baseDocument)
	base = planted(t, base, post, post+","+remove)
	for _, test := range []struct {
		why, old, changed string
		want              []string
	}{
		{"white space between values", `"post":{`, "\"post\": {\n  ", nil},
		{"the order of an operation's keys", `"description":"Write a note.","operationId":"postApiV1Notes"`, `"operationId":"postApiV1Notes","description":"Write a note."`,
			[]string{"POST /api/v1/notes: its bytes differ, and its values do not"}},
		{"the order of a path's methods", post + "," + remove, remove + "," + post, []string{
			"/api/v1/notes: its operations stand in another order"}},
		{"a value", `"Write a note."`, `"Write notes."`, []string{`POST /api/v1/notes at /description: "Write a note." against "Write notes."`}},
		{"a schema's bytes", `["null","string"]`, `["string","null"]`, nil},
		{"a schema's shape at a listed place", `"size":{"type":"integer"}`, `"size":{"type":"integer","format":"int64"}`, []string{
			`the schema Note at Note/properties/size/format: absent against "int64"`}},
	} {
		got, err := Against([]byte(base), []byte(planted(t, base, test.old, test.changed)), []string{"Note/properties/size/format"})
		if err != nil || !slices.Equal(got, test.want) {
			t.Errorf("a change of %s is named as\n%q, %v\nwant\n%q", test.why, got, err, test.want)
		}
	}
}

func TestADocumentThatCannotBeComparedIsRefused(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ why, base, head, says string }{
		{"a base that is no JSON", `{`, baseDocument, "the base document: "},
		{"a head that is no OpenAPI document", baseDocument, `{}`, `the head document: its info names version "" of the API`},
		{"a head with no path", baseDocument, `{"info":{"version":"2"}}`, "the head document: it states no path"},
		{"two versions", baseDocument, planted(t, baseDocument, `"version":"2"`, `"version":"1"`), "the base document states version 2 of the API, and the head document version 1"},
	} {
		differences, err := Against([]byte(test.base), []byte(test.head), nil)
		if err == nil || !strings.HasPrefix(err.Error(), test.says) || differences != nil {
			t.Errorf("%s is answered %q, %v, want the refusal %q", test.why, differences, err, test.says)
		}
	}
}

func planted(t *testing.T, document, old, changed string) string {
	t.Helper()
	if !strings.Contains(document, old) {
		t.Fatalf("the document does not hold %s", old)
	}
	return strings.ReplaceAll(document, old, changed)
}
