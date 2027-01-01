package main

const fixtureModule = "module example.test/app\n\ngo 1.27\n"

const fixtureInput = `{
  "packages": {"kit": "example.test/app/kit"},
  "routes": [
    "GET /api/v1/books/{book}/notes",
    "POST /api/v1/books/{book}/notes",
    "GET /api/v2/books/{book}/notes",
    "POST /api/v2/books/{book}/notes",
    "GET /api/v1/notes/{id}",
    "PATCH /api/v1/notes/{id}",
    "DELETE /api/v1/notes/{id}",
    "POST /api/v1/notes/{id}/takes/{attempt}",
    "POST /api/v1/shelves/{shelf}/notes"
  ],
  "senders": [
    {"func": "kit.Do", "method": "method", "target": "target"},
    {"func": "kit.DoAgent", "method": "method", "target": "target"},
    {"func": "kit.DoKeyed", "method": "method", "target": "target", "header": "key"},
    {"func": "kit.SeedPair", "sends": "POST", "target": "path"}
  ],
  "decoders": ["kit.Decode"],
  "helpers": ["kit.AddNote", "kit.EditNote", "kit.RemoveNote", "kit.SendShelfNote", "kit.TakeNote", "kit.SeedBookPair", "kit.ReadNote", "kit.SendAgentShelfNote"],
  "leave": ["shelf/StandsInAFileToLeave_test.go"]
}
`

const fixtureKit = `package kit

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type Note struct {
	ID   string ` + "`json:\"id\"`" + `
	Body string ` + "`json:\"body\"`" + `
}

type Record struct {
	ID string ` + "`json:\"id\"`" + `
}

type Page struct {
	Total int ` + "`json:\"total\"`" + `
}

func send(h http.Handler, method, target string, body any, head map[string]string) *httptest.ResponseRecorder {
	data, _ := json.Marshal(body)
	request := httptest.NewRequest(method, target, strings.NewReader(string(data)))
	for name, value := range head {
		request.Header.Set(name, value)
	}
	response := httptest.NewRecorder()
	h.ServeHTTP(response, request)
	return response
}

func Do(t testing.TB, h http.Handler, method, target string, body any, login string) *httptest.ResponseRecorder {
	return send(h, method, target, body, map[string]string{"User": login})
}

func DoAgent(t testing.TB, h http.Handler, method, target string, body any) *httptest.ResponseRecorder {
	return send(h, method, target, body, map[string]string{"Agent": "yes"})
}

func DoKeyed(t testing.TB, h http.Handler, method, target string, body any, login, key string) *httptest.ResponseRecorder {
	return send(h, method, target, body, map[string]string{"User": login, "Key": key})
}

func Decode[T any](t testing.TB, response *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return value
}

func Created(t *testing.T, what string, response *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("%s: status=%d", what, response.Code)
	}
	return response
}

func Want(t *testing.T, what string, response *httptest.ResponseRecorder, status int) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("%s: status=%d", what, response.Code)
	}
}

func Actor() map[string]any { return map[string]any{"kind": "agent"} }

func AgentNote(t *testing.T, h http.Handler, path string, input map[string]any) Note {
	t.Helper()
	input["actor"] = Actor()
	response := DoAgent(t, h, http.MethodPost, path, input)
	if response.Code != http.StatusCreated {
		t.Fatalf("agent note: status=%d", response.Code)
	}
	return Decode[Note](t, response)
}

func SeedPair(t *testing.T, h http.Handler, path, body string) string {
	return TwoNotes(t, h, path, body)
}

func SeedBookPair(t *testing.T, h http.Handler, book, body string) string {
	return SeedPair(t, h, "/api/v1/books/"+book+"/notes", body)
}

func ReadNote(t *testing.T, h http.Handler, what, id string) Note {
	t.Helper()
	response := Do(t, h, http.MethodGet, "/api/v1/notes/"+id, nil, "ann")
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d", what, response.Code)
	}
	return Decode[Note](t, response)
}

func CountNotes(t *testing.T, h http.Handler, path string) int {
	return 1 + Decode[Page](t, Do(t, h, http.MethodGet, path, nil, "ann")).Total
}

func EachNote(t *testing.T, h http.Handler, path string) {
	for range 2 {
		Do(t, h, http.MethodGet, path, nil, "ann")
	}
}

func NoteAndPath(t *testing.T, h http.Handler, path string) (*httptest.ResponseRecorder, string) {
	return Do(t, h, http.MethodGet, path, nil, "ann"), path
}

func WarnNote(t *testing.T, h http.Handler, path string) Note {
	response := Do(t, h, http.MethodGet, path, nil, "ann")
	if response.Code != http.StatusOK {
		t.Errorf("status=%d", response.Code)
	}
	return Decode[Note](t, response)
}

func SendByBody(t *testing.T, h http.Handler, path, body string) *httptest.ResponseRecorder {
	if strings.HasPrefix(body, "a") {
		return DoAgent(t, h, http.MethodPost, path, map[string]any{"body": body})
	}
	return Do(t, h, http.MethodPost, path, map[string]any{"body": body}, "ann")
}

func AgentNoteID(t *testing.T, h http.Handler, path string) string {
	return AgentNote(t, h, path, map[string]any{"body": "one"}).ID
}

func LoudNote(t *testing.T, h http.Handler, path, body string) Note {
	return Decode[Note](t, Created(t, "loud", Do(t, h, http.MethodPost, path, map[string]any{"body": body + "!"}, "ann")))
}

var draft = map[string]any{"body": "one"}

func DraftNote(t *testing.T, h http.Handler, path string) Note {
	return Decode[Note](t, Created(t, "draft", Do(t, h, http.MethodPost, path, draft, "ann")))
}

func SendWrappedTwice(t *testing.T, h http.Handler, path string, body any) *httptest.ResponseRecorder {
	body = map[string]any{"inner": body}
	body = map[string]any{"outer": body}
	return Do(t, h, http.MethodPost, path, body, "ann")
}

func NoteEach(t *testing.T, h http.Handler, path string, bodies ...string) *httptest.ResponseRecorder {
	return Do(t, h, http.MethodPost, path, map[string]any{"bodies": bodies}, "ann")
}

var NoteArgs = func(t testing.TB, h http.Handler, path string) (testing.TB, http.Handler, string, string, any, string) {
	return t, h, http.MethodPost, path, map[string]any{"body": "one"}, "ann"
}

func SpreadNote(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	return Do(NoteArgs(t, h, path))
}

var PathArgs = func(t *testing.T, h http.Handler, path string) (*testing.T, http.Handler, string) { return t, h, path }

func SpreadDraft(t *testing.T, h http.Handler, path string) Note { return DraftNote(PathArgs(t, h, path)) }

func NoteAs(t *testing.T, h http.Handler, path, login string) *httptest.ResponseRecorder {
	if login == "" {
		return DoAgent(t, h, http.MethodPost, path, nil)
	}
	return Do(t, h, http.MethodPost, path, nil, login)
}

func EmptyNote(t *testing.T, h http.Handler, path string) (input map[string]any) {
	Created(t, "empty", Do(t, h, http.MethodPost, path, input, "ann"))
	return input
}

var Drafts = struct{ input map[string]any }{map[string]any{"body": "one"}}

func HiddenDraftNote(t *testing.T, h http.Handler, path string) Note {
	return Decode[Note](t, Created(t, "draft", Do(t, h, http.MethodPost, path, Drafts.input, "ann")))
}

func TwoNotes(t *testing.T, h http.Handler, path, body string) string {
	t.Helper()
	first := Do(t, h, http.MethodPost, path, map[string]any{"body": body}, "ann")
	if first.Code != http.StatusCreated {
		t.Fatalf("first note: status=%d", first.Code)
	}
	AgentNote(t, h, path, map[string]any{"body": "second"})
	return Decode[Note](t, first).ID
}

func AddNote(t testing.TB, h http.Handler, book string, input map[string]any, login string) Note {
	t.Helper()
	var response *httptest.ResponseRecorder
	if login == "" {
		response = DoAgent(t, h, http.MethodPost, "/api/v1/books/"+book+"/notes", input)
	} else {
		response = Do(t, h, http.MethodPost, "/api/v1/books/"+book+"/notes", input, login)
	}
	if response.Code != http.StatusCreated {
		t.Fatalf("add a note: status=%d", response.Code)
	}
	return Decode[Note](t, response)
}

func EditNote(t *testing.T, h http.Handler, id, body, login string) time.Time {
	t.Helper()
	response := Do(t, h, http.MethodPatch, "/api/v1/notes/"+id, map[string]any{"body": body}, login)
	if response.Code != http.StatusOK {
		t.Fatalf("edit note %s: status=%d", id, response.Code)
	}
	edited := Decode[Note](t, response)
	at, err := time.Parse(time.RFC3339, edited.Body)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return at
}

func RemoveNote(t *testing.T, h http.Handler, id, login string) Note {
	t.Helper()
	response := Do(t, h, http.MethodDelete, "/api/v1/notes/"+id, nil, login)
	if login == "" {
		response = DoAgent(t, h, http.MethodDelete, "/api/v1/notes/"+id, map[string]any{"actor": Actor()})
	}
	if response.Code != http.StatusOK {
		t.Fatalf("remove note %s: status=%d", id, response.Code)
	}
	return Decode[Note](t, response)
}

func SendShelfNote(t *testing.T, h http.Handler, shelf string, input map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return Do(t, h, http.MethodPost, "/api/v1/shelves/"+shelf+"/notes", input, "ann")
}

func SendAgentShelfNote(t *testing.T, h http.Handler, shelf string, input map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	input["actor"] = Actor()
	return DoAgent(t, h, http.MethodPost, "/api/v1/shelves/"+shelf+"/notes", input)
}

func TakeNote(t *testing.T, h http.Handler, id string, attempt int) *httptest.ResponseRecorder {
	t.Helper()
	return DoAgent(t, h, http.MethodPost, fmt.Sprintf("/api/v1/notes/%s/takes/%d", id, attempt), map[string]any{"actor": Actor()})
}
`
